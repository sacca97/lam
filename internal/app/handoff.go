package app

// Handing the sessions to a newer server (see server.go). The old server
// first lets every request that changes something finish, and refuses new
// ones as busy (clients ask again, and the new server answers). It hangs up
// on attached clients, which attach again, and lets each one finish sending
// what was typed; it writes all pending input to the pty and stops reading
// it, so what the program prints meanwhile waits in the pty. Then it sends
// each session's pty, process and screen with its scrollback, with the
// listening socket, and exits once the new server says it has them. If
// anything fails before that, every session simply goes on in the old
// server: nothing it had was given away.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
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
	PTY          int             `json:"pty"`
	Unread       bool            `json:"unread,omitempty"`
	Title        *string         `json:"title,omitempty"`
	RawTitle     *string         `json:"rawTitle,omitempty"`
	Progress     *string         `json:"progress,omitempty"`
	Program      *string         `json:"program,omitempty"`
	Notice       *hostNotice     `json:"notice,omitempty"`
	Agent        *paneAgentState `json:"agent,omitempty"`
	LastBell     int64           `json:"lastBell,omitempty"`
	LastOutputAt int64           `json:"lastOutputAt,omitempty"`
}

// handoffWait bounds each wait of a handoff on a session: for its clients to
// finish sending, and for its program to take the input queued for it.
const handoffWait = 2 * time.Second

// handOff gives every session to the server on conn, or keeps them all.
func (s *lamServer) handOff(conn *net.UnixConn) {
	refuse := func(err error) {
		data, _ := json.Marshal(handoffState{Version: handoffVersion, Error: err.Error()})
		_ = writeFrame(conn, answerState, data)
	}
	if !handoffSupported {
		refuse(errors.New("this server cannot hand its sessions over"))
		return
	}
	list, ok := s.beginHandoff()
	if !ok {
		refuse(errServerBusy)
		return
	}
	var fds []int
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}()
	err := s.sendSessions(conn, list, &fds)
	if err != nil {
		logEvent("server %d keeps its sessions: %v", os.Getpid(), err)
		refuse(err)
		for _, h := range list {
			h.resume()
		}
		s.mu.Lock()
		if s.phase == serverHandingOff {
			s.phase = serverServing
		}
		s.checkIdleLocked()
		s.mu.Unlock()
		return
	}
	// The new server has everything: stop accepting, so what comes now waits
	// for it, let sessions that were ending finish their cleanup, and go
	// without touching anything else.
	logEvent("server %d handed %d sessions over", os.Getpid(), len(list))
	s.mu.Lock()
	s.phase = serverHanded
	s.mu.Unlock()
	_ = s.ln.SetDeadline(time.Now())
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if !s.anyEnding() {
			break
		}
	}
	s.exit(0)
}

// beginHandoff refuses requests that change sessions from now on, waits for
// those being answered, and returns the sessions to hand over.
func (s *lamServer) beginHandoff() ([]*hostSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase != serverServing {
		return nil, false
	}
	s.phase = serverHandingOff
	s.checkIdleLocked()
	for s.answering > 0 {
		s.answered.Wait()
	}
	var list []*hostSession
	for h := range s.sessions {
		if h.setState(hostLive, hostHandingOff) {
			list = append(list, h)
		}
	}
	return list, true
}

// sendSessions sends list to the new server on conn and waits for it to
// take them.
func (s *lamServer) sendSessions(conn *net.UnixConn, list []*hostSession, fds *[]int) error {
	st := handoffState{Version: handoffVersion} // ServerFD 0: the listener goes first
	fd, err := dupFD(s.ln)
	if err != nil {
		return err
	}
	*fds = append(*fds, fd)
	for _, h := range list {
		hs, err := h.handOver(fds)
		if err != nil {
			return fmt.Errorf("session %s: %w", h.currentName(), err)
		}
		st.Sessions = append(st.Sessions, hs)
	}
	st.FDs = len(*fds)
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := writeFrame(conn, answerState, data); err != nil {
		return err
	}
	if err := sendFDs(conn, *fds); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(handoffTimeout))
	typ, ack, err := readRawFrame(conn)
	if err == nil && (answer(typ) != answerAck || len(ack) > 0) {
		err = fmt.Errorf("the new server refused: %s", ack)
	}
	if err == nil {
		for _, h := range list {
			h.setState(hostHandingOff, hostHanded)
		}
	}
	return err
}

func (s *lamServer) anyEnding() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for h := range s.sessions {
		if h.currentState() == hostEnding {
			return true
		}
	}
	return false
}

// handOver quiets the session and describes it for the next server, with a
// duplicate of its pty added to fds. The session's own state is left as it
// was, but for its clients, which attach again, and its pty reader, which
// resume starts again.
func (h *hostSession) handOver(fds *[]int) (handoffSession, error) {
	h.hangUpClients()
	if err := h.ptmx.SetReadDeadline(time.Now()); err != nil {
		return handoffSession{}, fmt.Errorf("stop reading the pty: %w", err)
	}
	<-h.ptyDone // what the program prints from now on waits in the pty
	if err := h.flushInput(); err != nil {
		return handoffSession{}, err
	}
	pfd, err := dupFD(h.ptmx)
	if err != nil {
		return handoffSession{}, err
	}
	hs := handoffSession{
		Meta:         h.metaSnapshot(),
		PTY:          len(*fds),
		Unread:       h.unread.Load(),
		Title:        h.title.Load(),
		RawTitle:     h.rawTitle.Load(),
		Progress:     h.progress.Load(),
		Program:      h.program.Load(),
		Notice:       h.notice.Load(),
		Agent:        h.paneAgent.Load(),
		LastBell:     h.lastBell.Load(),
		LastOutputAt: h.lastOutputAt.Load(),
	}
	*fds = append(*fds, pfd)
	h.mu.Lock()
	hs.Cols, hs.Rows = h.cols, h.rows
	hs.Screen = string(h.dumpLocked())
	h.mu.Unlock()
	return hs, nil
}

// hangUpClients ends every attached client's stream and waits, a while, for
// each to finish sending what was typed: it attaches again by itself.
func (h *hostSession) hangUpClients() {
	h.mu.Lock()
	clients := make([]*hostClient, 0, len(h.clients))
	for cl := range h.clients {
		clients = append(clients, cl)
	}
	h.mu.Unlock()
	for _, cl := range clients {
		cl.hangUp()
	}
	deadline := time.After(handoffWait)
	for _, cl := range clients {
		select {
		case <-cl.done:
		case <-deadline:
			cl.close()
		}
	}
}

// flushInput waits until the input queued for the program is in the pty.
func (h *hostSession) flushInput() error {
	for deadline := time.Now().Add(handoffWait); ; time.Sleep(time.Millisecond) {
		h.inMu.Lock()
		busy := h.inWake
		h.inMu.Unlock()
		if !busy {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("the program does not read its input")
		}
	}
}

// resume serves a session again after a handoff that failed, whatever step
// it got to.
func (h *hostSession) resume() {
	_ = h.ptmx.SetReadDeadline(time.Time{})
	select {
	case <-h.ptyDone:
		h.ptyDone = make(chan struct{})
		go h.readPty()
	default: // its reader was never stopped
	}
	h.setState(hostHandingOff, hostLive)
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
	hello, err := localClient.hello(300 * time.Millisecond)
	if err != nil {
		return false, nil
	}
	if !handoffSupported || hello.Built >= s.built {
		return false, errServerCurrent // the running one serves on
	}
	if hello.Version != handoffVersion {
		return false, fmt.Errorf("the running server speaks handoff version %d", hello.Version)
	}
	c, err := net.DialTimeout("unix", serverSocket(), time.Second)
	if err != nil {
		return false, err
	}
	conn, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return false, errors.New("not a unix socket")
	}
	defer conn.Close()
	if err := writeFrame(conn, reqHandoff, nil); err != nil {
		return false, err
	}
	return true, s.receive(conn)
}

// receive takes the sessions the old server sends on conn. Nothing runs
// until the old server has been told they are taken: if that fails, it
// keeps them, and this server lets go of its copies.
func (s *lamServer) receive(conn *net.UnixConn) error {
	st, fds, err := readHandoffState(conn)
	defer func() {
		for _, fd := range fds {
			unix.Close(fd) // every one in use was duplicated
		}
	}()
	var adopted []*hostSession
	var ln *net.UnixListener
	for i := 0; err == nil && i < len(st.Sessions); i++ {
		var h *hostSession
		if h, err = adopt(st.Sessions[i], fds); err != nil {
			err = fmt.Errorf("session %s: %w", st.Sessions[i].Meta.Name, err)
		} else {
			adopted = append(adopted, h)
		}
	}
	if err == nil {
		ln, err = fdListener(fds, st.ServerFD)
	}
	var refusal []byte
	if err != nil {
		refusal = []byte(err.Error())
	}
	if werr := writeFrame(conn, answerAck, refusal); err == nil {
		err = werr
	}
	if err != nil {
		for _, h := range adopted {
			h.ptmx.Close()
			h.closeTerminal()
		}
		if ln != nil {
			ln.Close()
		}
		return err
	}
	ln.SetUnlinkOnClose(true)
	s.ln = ln
	s.mu.Lock()
	for _, h := range adopted {
		watchExit(h.pid, func() {
			h.setReason("command exited")
			close(h.exited)
		})
		h.startLoops()
		s.addLocked(h)
	}
	s.mu.Unlock()
	return nil
}

// readHandoffState reads what the old server sends: the state, then the
// descriptors it names.
func readHandoffState(conn *net.UnixConn) (handoffState, []int, error) {
	_ = conn.SetReadDeadline(time.Now().Add(handoffTimeout))
	var st handoffState
	typ, payload, err := readRawFrame(conn)
	if err != nil {
		return st, nil, err
	}
	switch {
	case answer(typ) != answerState || json.Unmarshal(payload, &st) != nil:
		return st, nil, errors.New("the running server sent no sessions")
	case st.Error != "":
		return st, nil, errors.New(st.Error)
	case st.Version != handoffVersion:
		return st, nil, fmt.Errorf("handoff version %d", st.Version)
	}
	fds, err := receiveFDs(conn, st.FDs)
	return st, fds, err
}

// adopt builds a handed-over session, its pty open and its emulator showing
// what the old server saw, without starting it.
func adopt(hs handoffSession, fds []int) (*hostSession, error) {
	ptmx, err := fdFile(fds, hs.PTY, "/dev/ptmx")
	if err != nil {
		return nil, err
	}
	h := newHostSessionState(hs.Meta, ptmx, max(1, hs.Cols), max(1, hs.Rows))
	h.unread.Store(hs.Unread)
	storeIf(&h.title, hs.Title)
	storeIf(&h.rawTitle, hs.RawTitle)
	storeIf(&h.progress, hs.Progress)
	storeIf(&h.program, hs.Program)
	storeIf(&h.notice, hs.Notice)
	storeIf(&h.paneAgent, hs.Agent)
	h.lastBell.Store(hs.LastBell)
	h.lastOutputAt.Store(hs.LastOutputAt)
	if err := h.openTerminal(hs.Screen); err != nil {
		ptmx.Close()
		return nil, err
	}
	return h, nil
}

func storeIf[T any](p *atomic.Pointer[T], v *T) {
	if v != nil {
		p.Store(v)
	}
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
