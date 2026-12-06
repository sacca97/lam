package app

// Handing the sessions to a newer server (see server.go). The old server
// freezes each session: it stops accepting, stops reading the pty (what the
// program writes meanwhile waits in the pty for the new server), stops
// reading and writing its clients between frames, and renders the screen with
// its scrollback. It sends that, with a duplicate of every descriptor, and
// exits once the new server says it has them; if anything goes wrong it takes
// its own sessions back the same way, so a failed upgrade loses nothing.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	gh "go.mitchellh.com/libghostty"
	"golang.org/x/sys/unix"
)

type handoffState struct {
	Version  int              `json:"version"`
	Error    string           `json:"error,omitempty"`
	ServerFD int              `json:"serverFd"`
	FDs      int              `json:"fds"`
	Sessions []handoffSession `json:"sessions"`
}

type handoffSession struct {
	Meta         sessionMeta     `json:"meta"`
	Cols         int             `json:"cols"`
	Rows         int             `json:"rows"`
	Screen       string          `json:"screen"` // scrollback and screen as VT, with modes and cursor
	Input        []byte          `json:"input,omitempty"`
	PTY          int             `json:"pty"`
	Listener     int             `json:"listener"`
	Clients      []handoffClient `json:"clients,omitempty"`
	Title        *string         `json:"title,omitempty"`
	RawTitle     *string         `json:"rawTitle,omitempty"`
	Progress     *string         `json:"progress,omitempty"`
	Program      *string         `json:"program,omitempty"`
	Notice       *hostNotice     `json:"notice,omitempty"`
	Agent        *paneAgentState `json:"agent,omitempty"`
	LastBell     int64           `json:"lastBell,omitempty"`
	LastOutputAt int64           `json:"lastOutputAt,omitempty"`
}

type handoffClient struct {
	FD     int    `json:"fd"`
	Unread []byte `json:"unread,omitempty"` // the start of a frame it had not finished sending
}

const freezeWait = 2 * time.Second

var errSessionEnding = errors.New("session is ending")

// handOff gives every session to the server on conn, or keeps them all.
func (s *lamServer) handOff(conn *net.UnixConn) {
	s.mu.Lock()
	if !handoffSupported {
		s.mu.Unlock()
		data, _ := json.Marshal(handoffState{Version: handoffVersion, Error: "this server cannot hand its sessions over"})
		_ = writeFrame(conn, frameServerState, data)
		return
	}
	if s.handing || s.stopping {
		s.mu.Unlock()
		data, _ := json.Marshal(handoffState{Version: handoffVersion, Error: errServerBusy})
		_ = writeFrame(conn, frameServerState, data)
		return
	}
	s.handing = true
	s.checkIdleLocked()
	for s.starting > 0 {
		if s.startCond == nil {
			s.startCond = sync.NewCond(&s.mu)
		}
		s.startCond.Wait()
	}
	list := make([]*hostSession, 0, len(s.sessions))
	for h := range s.sessions {
		list = append(list, h)
	}
	s.mu.Unlock()

	st := handoffState{Version: handoffVersion}
	var fds []int
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}()
	fd, err := dupFD(s.ln)
	if err != nil {
		s.abortHandoff(conn, nil, err)
		return
	}
	st.ServerFD, fds = len(fds), append(fds, fd)
	var frozen []*hostSession
	for _, h := range list {
		hs, err := h.freeze(&fds)
		if errors.Is(err, errSessionEnding) {
			continue // it ends here: its own run cleans it up before we exit
		}
		if err != nil {
			frozen = append(frozen, h)
			s.abortHandoff(conn, frozen, fmt.Errorf("session %s: %w", h.name, err))
			return
		}
		frozen = append(frozen, h)
		st.Sessions = append(st.Sessions, hs)
	}
	st.FDs = len(fds)

	data, err := json.Marshal(st)
	if err == nil {
		err = writeFrame(conn, frameServerState, data)
	}
	if err == nil {
		err = sendFDs(conn, fds)
	}
	if err == nil {
		_ = conn.SetReadDeadline(time.Now().Add(handoffTimeout))
		var typ byte
		var ack []byte
		typ, ack, err = readFrame(conn)
		if err == nil && (typ != frameServerAck || len(ack) > 0) {
			err = fmt.Errorf("the new server refused: %s", ack)
		}
	}
	if err != nil {
		s.abortHandoff(conn, frozen, err)
		return
	}
	// The new server has everything. Let sessions that were ending finish
	// their cleanup, then go without touching anything else.
	logEvent("server %d handed %d sessions over", os.Getpid(), len(frozen))
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		left := 0
		for h := range s.sessions {
			if h.state.Load() == hostEnding {
				left++
			}
		}
		s.mu.Unlock()
		if left == 0 {
			break
		}
	}
	os.Exit(0)
}

// abortHandoff takes back the sessions frozen for a handoff that failed.
// Each is adopted again from duplicates of its own descriptors, exactly as
// the new server would have, so there is one way back to a live session.
func (s *lamServer) abortHandoff(conn *net.UnixConn, frozen []*hostSession, cause error) {
	logEvent("server %d keeps its sessions: %v", os.Getpid(), cause)
	data, _ := json.Marshal(handoffState{Version: handoffVersion, Error: cause.Error()})
	_ = writeFrame(conn, frameServerState, data)
	for _, h := range frozen {
		var fds []int
		hs, err := h.collect(&fds)
		var a *adoption
		if err == nil {
			a, err = prepareAdoption(hs, fds)
		}
		for _, fd := range fds {
			unix.Close(fd)
		}
		s.mu.Lock()
		delete(s.sessions, h)
		if err == nil {
			a.start()
			s.addLocked(a.h)
		} else {
			logEvent("server %d lost session %s taking it back: %v", os.Getpid(), h.name, err)
		}
		s.mu.Unlock()
		h.releaseFrozen()
	}
	s.mu.Lock()
	s.handing = false
	s.checkIdleLocked()
	s.mu.Unlock()
}

// Lifecycle of a hosted session, so a session that is ending is not handed
// over and one handed over is not cleaned up.
const (
	hostLive int32 = iota
	hostEnding
	hostHanded
)

// freeze stops the session and adds what the next server needs to fds.
func (h *hostSession) freeze(fds *[]int) (handoffSession, error) {
	if !h.state.CompareAndSwap(hostLive, hostHanded) {
		return handoffSession{}, errSessionEnding
	}
	if err := h.stop(); err != nil {
		return handoffSession{}, err
	}
	return h.collect(fds)
}

// stop ends every loop of the session between two steps, leaving its
// descriptors open.
func (h *hostSession) stop() error {
	h.frozen.Store(true)
	close(h.handed)
	_ = h.ln.(*net.UnixListener).SetDeadline(time.Now())
	if err := h.ptmx.SetReadDeadline(time.Now()); err != nil {
		return fmt.Errorf("stop reading the pty: %w", err)
	}
	select {
	case <-h.ptyDone:
	case <-time.After(freezeWait):
		return errors.New("the pty reader did not stop")
	}

	h.mu.Lock()
	if h.floodTimer != nil {
		h.floodTimer.Stop()
		h.floodTimer = nil
	}
	clients := make([]*hostClient, 0, len(h.clients))
	for cl := range h.clients {
		clients = append(clients, cl)
	}
	h.mu.Unlock()
	for _, cl := range clients {
		_ = cl.conn.SetReadDeadline(time.Now())
		close(cl.pause)
	}
	readers := make(chan struct{})
	go func() { h.readers.Wait(); close(readers) }()
	select {
	case <-readers:
	case <-time.After(freezeWait):
		return errors.New("a client reader did not stop")
	}
	for _, cl := range clients {
		select {
		case <-cl.writerDone:
		case <-time.After(freezeWait):
			// Stuck mid-frame: not handed over, and it reconnects.
		}
	}

	h.inMu.Lock()
	h.inFrozen = true
	h.inMu.Unlock()
	for deadline := time.Now().Add(freezeWait); ; time.Sleep(time.Millisecond) {
		h.inMu.Lock()
		busy := h.inWake
		h.inMu.Unlock()
		if !busy {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("input writer did not stop")
		}
	}
}

// collect is the stopped session as the next server takes it, with
// duplicates of its descriptors added to fds.
func (h *hostSession) collect(fds *[]int) (handoffSession, error) {
	h.renameMu.Lock()
	meta := h.meta
	h.renameMu.Unlock()
	hs := handoffSession{
		Meta:         meta,
		Title:        h.title.Load(),
		RawTitle:     h.rawTitle.Load(),
		Progress:     h.progress.Load(),
		Program:      h.program.Load(),
		Notice:       h.notice.Load(),
		Agent:        h.paneAgent.Load(),
		LastBell:     h.lastBell.Load(),
		LastOutputAt: h.lastOutputAt.Load(),
	}
	pfd, err := dupFD(h.ptmx)
	if err != nil {
		return hs, err
	}
	hs.PTY, *fds = len(*fds), append(*fds, pfd)
	lfd, err := dupFD(h.ln.(*net.UnixListener))
	if err != nil {
		return hs, err
	}
	hs.Listener, *fds = len(*fds), append(*fds, lfd)

	h.mu.Lock()
	defer h.mu.Unlock()
	hs.Cols, hs.Rows = h.cols, h.rows
	hs.Screen = string(h.dumpLocked())
	for cl := range h.clients {
		if !cl.handable() {
			continue
		}
		cfd, err := dupFD(cl.conn.(*net.UnixConn))
		if err != nil {
			continue
		}
		hs.Clients = append(hs.Clients, handoffClient{FD: len(*fds), Unread: cl.reader.buf})
		*fds = append(*fds, cfd)
	}
	hs.Input = h.takeFrozenInput()
	return hs, nil
}

// handable reports whether the client stopped cleanly between two frames
// both ways and is still connected.
func (c *hostClient) handable() bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case <-c.writerDone:
	default:
		return false
	}
	return c.stopped.Load() && c.reader != nil
}

func (h *hostSession) takeFrozenInput() []byte {
	h.inMu.Lock()
	defer h.inMu.Unlock()
	if len(h.inBuf) == 0 {
		return nil
	}
	return append([]byte(nil), h.inBuf...)
}

// releaseFrozen lets go of a frozen session's descriptors once another
// session object owns duplicates of them. Nothing is unlinked.
func (h *hostSession) releaseFrozen() {
	if ul, ok := h.ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	_ = h.ln.Close()
	h.mu.Lock()
	for cl := range h.clients {
		cl.close()
	}
	h.clients = nil
	h.mu.Unlock()
	_ = h.ptmx.Close()
	h.closeTerminal()
}

// dumpLocked renders the scrollback and the screen as VT output that, written
// to a new emulator of the same size, rebuilds them. h.mu must be held.
func (h *hostSession) dumpLocked() []byte {
	if h.termClosed {
		return nil
	}
	f, err := gh.NewFormatter(h.term, hostVTFormatterOpts...)
	if err != nil {
		return nil
	}
	defer f.Close()
	s, err := f.FormatString()
	if err != nil {
		return nil
	}
	var b bytes.Buffer
	b.WriteString(s)
	if visible, err := h.term.CursorVisible(); err == nil && !visible {
		b.WriteString("\x1b[?25l")
	}
	return b.Bytes()
}

// historySnapshotLocked is the first frame for a client whose emulator
// starts empty: what a snapshot resets, then the scrollback and the screen.
func (h *hostSession) historySnapshotLocked() []byte {
	dump := h.dumpLocked()
	if len(dump) == 0 {
		return h.snapshotLocked()
	}
	out := make([]byte, len(hostSnapshotReset)+len(dump))
	copy(out, hostSnapshotReset)
	copy(out[len(hostSnapshotReset):], dump)
	return out
}

// --- The new server ---

var errServerCurrent = errors.New("the running server is as new as this one")

// takeOver asks the running server for its sessions. It reports false when
// there is none, and errServerCurrent when it is not older than this lam.
func (s *lamServer) takeOver() (bool, error) {
	hello, err := askServerHello(300 * time.Millisecond)
	if err != nil {
		return false, nil
	}
	if !handoffSupported {
		return false, errServerCurrent // the running one serves on
	}
	if hello.Built >= s.built {
		return false, errServerCurrent
	}
	if hello.Version != handoffVersion {
		return false, fmt.Errorf("the running server speaks handoff version %d", hello.Version)
	}
	c, err := net.DialTimeout("unix", serverSocket(), time.Second)
	if err != nil {
		return false, err
	}
	conn := c.(*net.UnixConn)
	defer conn.Close()
	if err := writeFrame(conn, frameServerHandoff, nil); err != nil {
		return false, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(handoffTimeout))
	typ, payload, err := readFrame(conn)
	if err != nil {
		return false, err
	}
	var st handoffState
	if typ != frameServerState || json.Unmarshal(payload, &st) != nil {
		return false, errors.New("the running server sent no sessions")
	}
	if st.Error != "" {
		return false, errors.New(st.Error)
	}
	if st.Version != handoffVersion {
		return false, fmt.Errorf("handoff version %d", st.Version)
	}
	fds, err := receiveFDs(conn, st.FDs)
	refuse := func(err error) (bool, error) {
		for _, fd := range fds {
			unix.Close(fd)
		}
		_ = writeFrame(conn, frameServerAck, []byte(err.Error()))
		return false, err
	}
	if err != nil {
		return refuse(err)
	}
	var adopted []*adoption
	fail := func(err error) (bool, error) {
		for _, a := range adopted {
			a.discard()
		}
		return refuse(err)
	}
	for _, hs := range st.Sessions {
		a, err := prepareAdoption(hs, fds)
		if err != nil {
			return fail(fmt.Errorf("session %s: %w", hs.Meta.Name, err))
		}
		adopted = append(adopted, a)
	}
	ln, err := fdListener(fds, st.ServerFD)
	if err != nil {
		return fail(err)
	}
	ln.SetUnlinkOnClose(true)
	for _, fd := range fds {
		unix.Close(fd) // every one in use was duplicated
	}
	fds = nil
	s.ln = ln
	s.mu.Lock()
	for _, a := range adopted {
		a.start()
		s.addLocked(a.h)
	}
	s.mu.Unlock()
	if err := writeFrame(conn, frameServerAck, nil); err != nil {
		// The old server will take the sessions back; it must be the only one
		// serving them, so this one goes without touching anything.
		logEvent("server takeover lost the old server: %v", err)
		os.Exit(1)
	}
	return true, nil
}

// adoption is a handed-over session whose descriptors are open and emulator
// is built, before anything outside this process is changed.
type adoption struct {
	h       *hostSession
	clients []*hostClient
	unread  [][]byte
	input   []byte
}

func prepareAdoption(hs handoffSession, fds []int) (*adoption, error) {
	ptmx, err := fdFile(fds, hs.PTY, "/dev/ptmx")
	if err != nil {
		return nil, err
	}
	ln, err := fdListener(fds, hs.Listener)
	if err != nil {
		ptmx.Close()
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	h := newHostSessionState(hs.Meta.Name, ptmx, hs.Meta.PID, ln, max(1, hs.Cols), max(1, hs.Rows))
	h.meta = hs.Meta
	h.meta.HostPID = os.Getpid()
	h.cpu.pid = hs.Meta.PID
	if hs.Title != nil {
		h.title.Store(hs.Title)
	}
	if hs.RawTitle != nil {
		h.rawTitle.Store(hs.RawTitle)
	}
	if hs.Progress != nil {
		h.progress.Store(hs.Progress)
	}
	if hs.Program != nil {
		h.program.Store(hs.Program)
	}
	if hs.Notice != nil {
		h.notice.Store(hs.Notice)
	}
	if hs.Agent != nil {
		h.paneAgent.Store(hs.Agent)
	}
	h.lastBell.Store(hs.LastBell)
	h.lastOutputAt.Store(hs.LastOutputAt)
	if err := h.openTerminal(hs.Screen); err != nil {
		ptmx.Close()
		ln.Close()
		return nil, err
	}
	a := &adoption{h: h, input: hs.Input}
	for _, c := range hs.Clients {
		conn, err := fdConn(fds, c.FD)
		if err != nil {
			continue // that window reconnects
		}
		a.clients = append(a.clients, newHostClient(conn))
		a.unread = append(a.unread, c.Unread)
	}
	return a, nil
}

// start makes the adopted session live: its metadata names this server, and
// its loops and clients run.
func (a *adoption) start() {
	h := a.h
	if err := writeSessionMeta(h.meta); err != nil {
		logEvent("server: metadata for %s: %v", h.meta.Name, err)
	}
	watchExit(h.pid, func() {
		h.setReason("command exited")
		close(h.exited)
	})
	for i, cl := range a.clients {
		fr := &frameReader{r: cl.conn, buf: a.unread[i]}
		go func() {
			h.mu.Lock()
			h.serveClient(cl, fr, false) // it has its screen and history already
		}()
	}
	if len(a.input) > 0 {
		h.writeInput(a.input)
	}
	h.startLoops()
}

// discard closes what prepareAdoption opened, for a takeover that failed.
func (a *adoption) discard() {
	for _, cl := range a.clients {
		cl.conn.Close()
	}
	a.h.ln.Close()
	a.h.ptmx.Close()
	a.h.closeTerminal()
}

func fdAt(fds []int, i int) (int, error) {
	if i < 0 || i >= len(fds) {
		return -1, fmt.Errorf("descriptor %d missing", i)
	}
	fd, err := unix.FcntlInt(uintptr(fds[i]), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	_ = unix.SetNonblock(fd, true)
	return fd, nil
}

func fdFile(fds []int, i int, name string) (*os.File, error) {
	fd, err := fdAt(fds, i)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func fdListener(fds []int, i int) (*net.UnixListener, error) {
	f, err := fdFile(fds, i, "listener")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		ln.Close()
		return nil, errors.New("not a unix socket")
	}
	return ul, nil
}

func fdConn(fds []int, i int) (net.Conn, error) {
	f, err := fdFile(fds, i, "client")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return net.FileConn(f)
}

// sendFDs passes descriptors in batches, each with one byte of data.
func sendFDs(conn *net.UnixConn, fds []int) error {
	for len(fds) > 0 {
		n := min(len(fds), handoffFDsPerMsg)
		if _, _, err := conn.WriteMsgUnix([]byte{0}, unix.UnixRights(fds[:n]...), nil); err != nil {
			return err
		}
		fds = fds[n:]
	}
	return nil
}

func receiveFDs(conn *net.UnixConn, want int) ([]int, error) {
	var fds []int
	oob := make([]byte, unix.CmsgSpace(handoffFDsPerMsg*4))
	for len(fds) < want {
		var b [1]byte
		_, oobn, _, _, err := conn.ReadMsgUnix(b[:], oob)
		if err != nil {
			return fds, err
		}
		msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			return fds, err
		}
		got := 0
		for _, m := range msgs {
			rights, err := unix.ParseUnixRights(&m)
			if err != nil {
				continue
			}
			for _, fd := range rights {
				unix.CloseOnExec(fd)
			}
			fds = append(fds, rights...)
			got += len(rights)
		}
		if got == 0 {
			return fds, errors.New("a descriptor batch arrived empty")
		}
	}
	return fds, nil
}
