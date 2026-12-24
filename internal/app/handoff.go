package app

// Handing the sessions to a newer server (see server.go). The old server
// first lets every request that changes something finish, and refuses new
// ones as busy (clients ask again, and the new server answers). It hangs up
// on attached clients, which attach again, and lets each one finish sending
// what was typed; it writes all pending input to the pty and stops reading
// it, so what the program prints meanwhile waits in the pty. Then it sends
// each session's pty, process and screen with its scrollback, with the
// listening sockets (the server's and report.go's), and exits once the new
// server says it has them. If anything fails before that, every session
// simply goes on in the old server: nothing it had was given away.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

type handoffState struct {
	Version  int              `json:"version"`
	Error    string           `json:"error,omitempty"`
	ServerFD int              `json:"serverFd"`
	ReportFD int              `json:"reportFd,omitempty"` // the report socket's; 0 when the server had none
	FDs      int              `json:"fds"`
	Sessions []handoffSession `json:"sessions"`
}

type handoffSession struct {
	Meta         sessionMeta  `json:"meta"`
	Cols         int          `json:"cols"`
	Rows         int          `json:"rows"`
	Screen       string       `json:"screen"` // scrollback and screen as VT, with modes and cursor
	PTY          int          `json:"pty"`
	Unread       bool         `json:"unread,omitempty"`
	RawTitle     *string      `json:"rawTitle,omitempty"`
	Progress     *string      `json:"progress,omitempty"`
	Notice       *hostNotice  `json:"notice,omitempty"`
	Reading      *paneReading `json:"reading,omitempty"`
	LastBell     int64        `json:"lastBell,omitempty"`
	LastOutputAt int64        `json:"lastOutputAt,omitempty"`
	LastInputAt  int64        `json:"lastInputAt,omitempty"`
	AgentSeq     uint64       `json:"agentSeq,omitempty"`
	WaitingSince int64        `json:"waitingSince,omitempty"`

	Statuses    []statusRecord `json:"statuses,omitempty"`
	ResumeToken string         `json:"resumeToken,omitempty"`
	ResumedPID  int            `json:"resumedPid,omitempty"`
	ResumedAt   int64          `json:"resumedAt,omitempty"`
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
	stateSent, err := s.sendSessions(conn, list, &fds)
	if err != nil {
		logEvent("server %d keeps its sessions: %v", os.Getpid(), err)
		if !stateSent {
			refuse(err)
		}
		// Close conn before resuming so the new server cannot see a commit
		// frame after we decide to keep the sessions.
		_ = conn.Close()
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
	// The new server has everything: commit, stop accepting, tell it to
	// activate, let sessions that were ending finish their cleanup, and go
	// without touching anything else.
	logEvent("server %d handed %d sessions over", os.Getpid(), len(list))
	s.mu.Lock()
	s.phase = serverHanded
	s.mu.Unlock()
	s.ln.SetUnlinkOnClose(false)
	_ = s.ln.SetDeadline(time.Now())
	if s.reports != nil {
		s.reports.SetUnlinkOnClose(false) // the socket file is the new server's now
		_ = s.reports.SetDeadline(time.Now())
	}
	_ = conn.SetWriteDeadline(time.Now().Add(handoffTimeout))
	_ = writeFrame(conn, answerAck, nil)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if !s.anyEnding() {
			break
		}
	}
	s.awake.Release()
	manifestFlush() // what the sessions queued, before the process goes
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
// confirm it has adopted them. It reports whether answerState was already
// written on conn.
func (s *lamServer) sendSessions(conn *net.UnixConn, list []*hostSession, fds *[]int) (bool, error) {
	st := handoffState{Version: handoffVersion} // ServerFD 0: the listener goes first
	fd, err := dupFD(s.ln)
	if err != nil {
		return false, err
	}
	*fds = append(*fds, fd)
	if s.reports != nil {
		if fd, err = dupFD(s.reports); err != nil {
			return false, err
		}
		st.ReportFD = len(*fds)
		*fds = append(*fds, fd)
	}
	for _, h := range list {
		hs, err := h.handOver(fds)
		if err != nil {
			return false, fmt.Errorf("session %s: %w", h.currentName(), err)
		}
		st.Sessions = append(st.Sessions, hs)
	}
	st.FDs = len(*fds)
	data, err := json.Marshal(st)
	if err != nil {
		return false, err
	}
	if err := writeFrame(conn, answerState, data); err != nil {
		return true, err
	}
	if err := sendFDs(conn, *fds); err != nil {
		return true, err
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
	return true, err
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
	if err := h.ptyOut.stop(); err != nil {
		return handoffSession{}, fmt.Errorf("stop reading the pty: %w", err)
	}
	var late <-chan time.Time
	if selectPTY { // its reader can be told to go on after all
		late = time.After(handoffWait)
	}
	select { // what the program prints from now on waits in the pty
	case <-h.ptyDone:
	case <-late:
		return handoffSession{}, errors.New("its output does not stop")
	}
	if err := h.flushInput(); err != nil {
		return handoffSession{}, err
	}
	pfd, err := dupFD(h.ptmx)
	if err != nil {
		return handoffSession{}, err
	}
	h.metaMu.Lock()
	meta, seq := h.meta, h.agentSeq
	h.metaMu.Unlock()
	hs := handoffSession{
		Meta:         meta,
		AgentSeq:     seq,
		PTY:          len(*fds),
		Unread:       h.unread.Load(),
		RawTitle:     h.rawTitle.Load(),
		Progress:     h.progress.Load(),
		Notice:       h.notice.Load(),
		Reading:      h.reading.Load(),
		LastBell:     h.lastBell.Load(),
		LastOutputAt: h.lastOutputAt.Load(),
		LastInputAt:  h.lastInputAt.Load(),
		WaitingSince: h.waitingSince.Load(),
		ResumeToken:  h.resumeToken,
	}
	h.statusMu.Lock()
	hs.Statuses = slices.Clone(h.statuses)
	hs.ResumedPID, hs.ResumedAt = h.resumed.pid, h.resumed.time
	h.statusMu.Unlock()
	*fds = append(*fds, pfd)
	h.mu.Lock()
	hs.Cols, hs.Rows = h.cols, h.rows
	hs.Screen = h.formatLocked(true, false)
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
	if h.ptyOut.again() {
		<-h.ptyDone
	}
	select {
	case <-h.ptyDone:
		h.ptyDone = make(chan struct{})
		go h.readPty()
	default: // its reader was never stopped
	}
	h.setState(hostHandingOff, hostLive)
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
	if hello.Built >= s.built {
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
	var ln, reports *net.UnixListener
	for i := 0; err == nil && i < len(st.Sessions); i++ {
		var h *hostSession
		if h, err = adopt(st.Sessions[i], fds); err != nil {
			err = fmt.Errorf("session %s: %w", st.Sessions[i].Meta.Name, err)
		} else {
			adopted = append(adopted, h)
		}
	}
	if err == nil {
		ln, reports, err = handedListeners(st, fds)
	}
	var refusal []byte
	if err != nil {
		refusal = []byte(err.Error())
	}
	if werr := writeFrame(conn, answerAck, refusal); err == nil {
		err = werr
	}
	if err == nil {
		// Wait for the old server's final commit frame before activating
		// adopted sessions: if it timed out or aborted, it closes conn
		// without committing and resumes the sessions itself.
		_ = conn.SetReadDeadline(time.Now().Add(handoffTimeout))
		typ, commit, rerr := readRawFrame(conn)
		switch {
		case rerr != nil:
			err = fmt.Errorf("the running server did not commit handoff: %w", rerr)
		case answer(typ) != answerAck || len(commit) > 0:
			err = fmt.Errorf("the running server aborted handoff: %s", commit)
		}
	}
	if err != nil {
		for _, h := range adopted {
			h.ptyOut.Close()
			h.closeTerminal()
		}
		if ln != nil {
			ln.Close()
			closeIf(reports)
		}
		return err
	}
	ln.SetUnlinkOnClose(true)
	s.ln = ln
	if reports != nil {
		reports.SetUnlinkOnClose(true)
		s.reports = reports
	}
	s.mu.Lock()
	for _, h := range adopted {
		watchExit(h.meta.PID, func() {
			h.setReason("command exited")
			close(h.exited)
		})
		s.addLocked(h)
	}
	s.mu.Unlock()
	return nil
}

// handedListeners are the server socket and the report socket, if the old
// server had one, from what it sent.
func handedListeners(st handoffState, fds []int) (ln, reports *net.UnixListener, err error) {
	if ln, err = fdListener(fds, st.ServerFD); err != nil || st.ReportFD == 0 {
		return ln, nil, err
	}
	if reports, err = fdListener(fds, st.ReportFD); err != nil {
		ln.Close()
		return nil, nil, err
	}
	return ln, reports, nil
}

func closeIf(l *net.UnixListener) {
	if l != nil {
		l.Close()
	}
}

// readHandoffState reads what the old server sends: the state, then the
// descriptors it names.
func readHandoffState(conn *net.UnixConn) (handoffState, []int, error) {
	_ = conn.SetReadDeadline(time.Now().Add(handoffTimeout))
	var st handoffState
	typ, payload, err := readRawFrameLimit(conn, maxHandoffPayload)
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
	ptmx, err := fdPTY(fds, hs.PTY)
	if err != nil {
		return nil, err
	}
	h := newHostSessionState(hs.Meta, ptmx, max(1, hs.Cols), max(1, hs.Rows))
	h.unread.Store(hs.Unread)
	storeIf(&h.rawTitle, hs.RawTitle)
	storeIf(&h.progress, hs.Progress)
	storeIf(&h.notice, hs.Notice)
	storeIf(&h.reading, hs.Reading)
	h.agentSeq = hs.AgentSeq
	h.lastBell.Store(hs.LastBell)
	h.lastOutputAt.Store(hs.LastOutputAt)
	h.lastInputAt.Store(hs.LastInputAt)
	h.waitingSince.Store(hs.WaitingSince)
	h.statuses, h.resumeToken = hs.Statuses, hs.ResumeToken
	h.resumed = resumeReport{pid: hs.ResumedPID, time: hs.ResumedAt}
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

// fdPTY is a session's pty. One read with select stays in blocking mode, a
// mode it shares with the old server's descriptor.
func fdPTY(fds []int, i int) (*os.File, error) {
	const name = "/dev/ptmx"
	if !selectPTY {
		return fdFile(fds, i, name)
	}
	if i < 0 || i >= len(fds) {
		return nil, fmt.Errorf("descriptor %d missing", i)
	}
	fd, err := unix.FcntlInt(uintptr(fds[i]), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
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
