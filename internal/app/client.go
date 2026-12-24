package app

// A lam client asks one lam server for everything on its socket, a
// connection per request (native.go). This machine's server listens at
// serverSocket(); a remote host's is reached at a socket ssh forwards to
// this machine (remote.go), or over the phone's own ssh connection
// (mobile.go). Local and remote sessions are reached the same way.

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

type sessionInfo struct {
	Name     string
	Identity string
	PanePID  string
	Command  string // the program in its foreground, which makes it an agent or a terminal (agent)
	CWD      string
	Branch   string `json:"branch,omitempty"` // the git branch checked out there
	Unread   bool
	Activity agentState `json:"activity,omitempty"`
	Created  time.Time  `json:"created"`
	Clients  int        `json:"clients,omitempty"`
	Title    string     `json:"title,omitempty"`  // what the program says it is doing (its terminal title)
	Notice   string     `json:"notice,omitempty"` // the last desktop notification it sent
	NoticeAt time.Time  `json:"noticeAt"`         // when
	// LastInput is when someone last typed, pasted or sent text to it;
	// zero if nobody has since it started (or its server predates it).
	LastInput time.Time `json:"lastInput"`
	Host      string    `json:"-"`                 // the remote machine it runs on; empty for this one
	HostPID   int       `json:"hostPid,omitempty"` // the process hosting it, on its machine
	Named     bool      `json:"named,omitempty"`   // someone gave it its name: it keeps it
	// WaitingSince is when it began waiting for someone, blocked or done;
	// zero while it does not (or its server predates it).
	WaitingSince time.Time `json:"waitingSince"`
	Label        string    `json:"-"` // what it is called on screen (see labelSessions)
}

// sessionRef names a session: the machine it runs on ("" for this one) and
// its name there.
type sessionRef struct {
	Host string `json:"host,omitempty"`
	Name string `json:"name,omitempty"`
}

func (s sessionInfo) ref() sessionRef { return sessionRef{Host: s.Host, Name: s.Name} }

func refLess(a, b sessionRef) bool { return a.Host < b.Host || a.Host == b.Host && a.Name < b.Name }

// lamClient talks to one lam server.
type lamClient struct {
	host string // the machine it runs on; "" for this one
	dial func(timeout time.Duration) (net.Conn, error)
}

// localClient is this machine's server.
var localClient = &lamClient{dial: func(timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", serverSocket(), timeout)
}}

func (c *lamClient) local() bool { return c.host == "" }

func (c *lamClient) askOnce(req request, payload []byte, timeout time.Duration) ([]byte, error) {
	conn, err := c.dial(timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	d := max(timeout, 10*time.Second)
	if err := conn.SetDeadline(time.Now().Add(d)); err != nil {
		timer := time.AfterFunc(d, func() { _ = conn.Close() })
		defer timer.Stop()
	}
	if err := writeFrame(conn, req, payload); err != nil {
		return nil, err
	}
	return readAnswer(conn)
}

// ask sends one request and returns the answer. This machine's server
// hanging up without one is older than this lam and does not know the
// request: it is taken over, and asked again. One that cannot be taken over
// is a staleServerError.
func (c *lamClient) ask(req request, payload []byte, timeout time.Duration) ([]byte, error) {
	try := func() ([]byte, error) { return c.askOnce(req, payload, timeout) }
	resp, err := whileBusy(try)
	if c.local() && errors.Is(err, io.EOF) && req != reqHello {
		if stale := upgradeServerIfOlder(); stale != nil {
			return nil, stale
		}
		resp, err = whileBusy(try)
	}
	return resp, err
}

// whileBusy calls try again while the server is busy handing its sessions
// to a newer one, for as long as that may take: the newer one answers.
func whileBusy[T any](try func() (T, error)) (T, error) {
	deadline := time.Now().Add(handoffTimeout)
	for {
		v, err := try()
		if !errors.Is(err, errServerBusy) || time.Now().After(deadline) {
			return v, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// askAbout sends a request about the named session. With no server running
// here there is no such session.
func (c *lamClient) askAbout(req request, name string, payload []byte, timeout time.Duration) ([]byte, error) {
	resp, err := c.ask(req, payload, timeout)
	if c.local() && noServer(err) || errors.Is(err, errNoSession) {
		return nil, noSession(name)
	}
	return resp, err
}

func (c *lamClient) hello(timeout time.Duration) (serverHello, error) {
	var hello serverHello
	resp, err := c.ask(reqHello, nil, timeout)
	if err == nil {
		err = json.Unmarshal(resp, &hello)
	}
	return hello, err
}

// List returns the live sessions, as the server knows them, in the order
// they are shown.
func (c *lamClient) List() ([]sessionInfo, error) {
	timeout := time.Second
	if !c.local() {
		timeout = 5 * time.Second // each request crosses ssh
	}
	resp, err := c.ask(reqList, nil, timeout)
	if c.local() && noServer(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sessions []sessionInfo
	if err := json.Unmarshal(resp, &sessions); err != nil {
		return nil, err
	}
	return c.listed(sessions), nil
}

// listed is a list of sessions from the server, made ready to show.
func (c *lamClient) listed(sessions []sessionInfo) []sessionInfo {
	if !c.local() {
		sessions = cleanRemoteSessions(sessions)
	}
	for i := range sessions {
		sessions[i].Host = c.host
	}
	sort.Slice(sessions, func(i, j int) bool { return sessionLess(sessions[i], sessions[j]) })
	return sessions
}

// cleanRemoteSessions drops sessions whose name carries control characters and
// strips them from the rest of what a host reports, as it is drawn as text in a
// terminal: an escape sequence in a name or a folder must not reach it.
func cleanRemoteSessions(list []sessionInfo) []sessionInfo {
	isCtl := unicode.IsControl
	out := list[:0]
	for _, s := range list {
		if strings.IndexFunc(s.Name, isCtl) >= 0 {
			continue
		}
		s.CWD = strings.Map(func(r rune) rune {
			if isCtl(r) {
				return -1
			}
			return r
		}, s.CWD)
		s.Title, s.Notice, s.Command = cleanSignalText(s.Title), cleanSignalText(s.Notice), cleanSignalText(s.Command)
		out = append(out, s)
	}
	return out
}

// Create starts a detached session running the shell command in cwd. Here
// the server is started if none runs, and the session gets this lam's
// environment; a host's server starts it with its own, in its home folder
// when cwd is empty.
func (c *lamClient) Create(name, cwd, command string) error {
	if !c.local() {
		if err := validSessionName(name); err != nil {
			return err
		}
		req, _ := json.Marshal(createRequest{Name: name, CWD: cwd, Command: command})
		_, err := c.ask(reqCreate, req, 5*time.Second)
		return err
	}
	return serverCreate(name, cwd, command)
}

func (c *lamClient) Kill(name string) error {
	logEvent("stop requested for %s by %s", name, callerNames(1, 5))
	_, err := c.askAbout(reqKill, name, []byte(name), 5*time.Second)
	return err
}

func (c *lamClient) Rename(name, newName string) error {
	if err := validSessionName(name); err != nil {
		return err
	}
	if err := validSessionName(newName); err != nil {
		return err
	}
	req, _ := json.Marshal(renameRequest{Name: name, NewName: newName})
	_, err := c.askAbout(reqRename, name, req, 5*time.Second)
	return err
}

// History returns the session's scrollback and screen as plain text.
func (c *lamClient) History(name string) (string, error) {
	resp, err := c.askAbout(reqHistory, name, []byte(name), 5*time.Second)
	return string(resp), err
}

func (c *lamClient) followHistory(name, version string) (text, next string, err error) {
	payload, _ := json.Marshal(historyRequest{Name: name, Version: version})
	resp, err := c.askAbout(reqFollowHistory, name, payload, 5*time.Second)
	if err != nil {
		return "", "", err
	}
	if len(resp) == 0 {
		return "", version, nil
	}
	next, text, ok := strings.Cut(string(resp), "\n")
	if !ok || next == "" {
		return "", "", errors.New("invalid history response")
	}
	return text, next, nil
}

// Send types text into the session followed by Enter.
func (c *lamClient) Send(name, text string) error {
	req, _ := json.Marshal(sendRequest{Name: name, Text: text + "\r"})
	_, err := c.askAbout(reqSend, name, req, 5*time.Second)
	return err
}

// Status reports whether the session's shell has live work, how many
// clients are attached (so one window does not remove an idle shell another
// terminal uses) and its working directory now.
func (c *lamClient) Status(name string) (sessionStatus, error) {
	var st sessionStatus
	resp, err := c.askAbout(reqStatus, name, []byte(name), time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &st)
	}
	return st, err
}

// ClearUnread takes the session's unread mark away.
func (c *lamClient) ClearUnread(name string) error {
	_, err := c.askAbout(reqClearUnread, name, []byte(name), 5*time.Second)
	return err
}

// Attach connects to a session: the connection then carries its stream.
// With history the first frame holds the scrollback too, so a pane shows
// the session's history however long it was away.
func (c *lamClient) Attach(name string, cols, rows int, history bool) (net.Conn, error) {
	return c.attach(attachRequest{Name: name, Cols: cols, Rows: rows, History: history})
}

func (c *lamClient) attach(r attachRequest) (net.Conn, error) {
	r.Cols, r.Rows = max(1, r.Cols), max(1, r.Rows)
	try := func() (net.Conn, error) { return c.attachOnce(r) }
	conn, err := whileBusy(try)
	if c.local() && errors.Is(err, io.EOF) {
		if stale := upgradeServerIfOlder(); stale != nil {
			return nil, stale
		}
		conn, err = whileBusy(try)
	}
	return conn, err
}

func (c *lamClient) attachOnce(r attachRequest) (net.Conn, error) {
	conn, err := c.dial(5 * time.Second)
	if err != nil {
		if c.local() {
			return nil, noSession(r.Name)
		}
		return nil, err
	}
	req, _ := json.Marshal(r)
	const attachDeadline = 10 * time.Second
	if err := conn.SetDeadline(time.Now().Add(attachDeadline)); err != nil {
		timer := time.AfterFunc(attachDeadline, func() { _ = conn.Close() })
		defer timer.Stop()
	}
	if err = writeFrame(conn, reqAttach, req); err == nil {
		_, err = readAnswer(conn)
	}
	if err != nil {
		conn.Close()
		if errors.Is(err, errNoSession) {
			err = noSession(r.Name)
		}
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// attachment is a session's stream that outlives its server: when the server
// hangs up (a newer lam takes it over), it attaches again, and the next
// frame is the screen. One goroutine reads frames all along (it is the one
// that notices the server hung up); any writes them.
type attachment struct {
	c     *lamClient
	name  string
	r     *bufio.Reader // the reading goroutine's own
	tries int           // attached again with no frame since, the reader's own

	wmu sync.Mutex // held while writing a frame or a whole multipart paste

	mu         sync.Mutex // guards what follows; never held while waiting on the link
	ready      sync.Cond  // signaled when conn is set again or the attachment closed
	conn       net.Conn   // nil while attaching again
	cols, rows int        // the size last asked for
	closed     bool
	received   int64 // bytes of conn's stream read
	acked      int64 // and told to the server

	ackDue chan struct{} // nil on this machine, where nothing queues
}

// attachStream attaches to a session with its history, to stay attached.
func (c *lamClient) attachStream(name string, cols, rows int) (*attachment, error) {
	conn, err := c.attach(attachRequest{Name: name, Cols: cols, Rows: rows, History: true, Zip: !c.local(), Acks: !c.local()})
	if err != nil {
		return nil, err
	}
	a := newAttachment(c, name, conn, cols, rows)
	if !c.local() {
		a.ackDue = make(chan struct{}, 1)
		go a.sendAcks()
	}
	return a, nil
}

func newAttachment(c *lamClient, name string, conn net.Conn, cols, rows int) *attachment {
	a := &attachment{c: c, name: name, r: bufio.NewReaderSize(conn, 64<<10), conn: conn, cols: cols, rows: rows}
	a.ready.L = &a.mu
	return a
}

// readFrame returns the next frame from the session. Its error means the
// session ended, its machine cannot be reached or the attachment was closed.
func (a *attachment) readFrame() (frameType, []byte, error) {
	return a.readFrameInto(nil)
}

func (a *attachment) readFrameInto(buf *frameBuffer) (frameType, []byte, error) {
	for {
		var typ byte
		var payload []byte
		var err error
		if buf == nil {
			typ, payload, err = readRawFrame(a.r)
		} else {
			typ, payload, err = readRawFrameInto(a.r, &buf.header, buf.data)
		}
		if err == nil {
			a.noteReceived(5 + len(payload))
		}
		if err == nil && frameType(typ) == frameZipped {
			var into []byte
			if buf != nil {
				if cap(payload) <= maxReusableFramePayload {
					buf.data, buf.zipped = buf.zipped, payload
				}
				into = buf.data
			}
			var inner frameType
			inner, payload, err = unzipFrame(payload, into)
			typ = byte(inner)
		}
		if err == nil {
			if buf != nil && cap(payload) <= maxReusableFramePayload {
				buf.data = payload
			}
			a.tries = 0
			return frameType(typ), payload, nil
		}
		a.tries++
		if a.tries > 3 {
			a.close()
			return 0, nil, err
		}
		if err := a.reattach(); err != nil {
			return 0, nil, err
		}
	}
}

// noteReceived counts a frame read, and has it acknowledged when enough is
// due. The reader never waits for that: a paste may be holding the writer.
func (a *attachment) noteReceived(n int) {
	if a.ackDue == nil {
		return
	}
	a.mu.Lock()
	a.received += int64(n)
	due := a.received-a.acked >= ackEvery
	a.mu.Unlock()
	if due {
		select {
		case a.ackDue <- struct{}{}:
		default:
		}
	}
}

// sendAcks tells the server how much of the stream has arrived, until the
// attachment is closed.
func (a *attachment) sendAcks() {
	for range a.ackDue {
		a.wmu.Lock()
		conn := a.waitForConn()
		if conn == nil {
			a.wmu.Unlock()
			return
		}
		a.mu.Lock()
		n := a.received
		stale := a.conn != conn || n == a.acked
		a.acked = n
		a.mu.Unlock()
		if !stale {
			_ = writeFrame(conn, frameAck, ackPayload(n)) // a lost connection is the reader's to notice
		}
		a.wmu.Unlock()
	}
}

// reattach closes the connection the server hung up on after the active
// write finishes, and attaches again. Writes wait meanwhile.
func (a *attachment) reattach() error {
	a.wmu.Lock()
	a.mu.Lock()
	old, cols, rows := a.conn, a.cols, a.rows
	a.conn = nil
	closed := a.closed
	a.mu.Unlock()
	a.wmu.Unlock()
	if old != nil {
		old.Close()
	}
	if closed {
		return net.ErrClosed
	}
	conn, err := a.c.attach(attachRequest{Name: a.name, Cols: cols, Rows: rows, Zip: !a.c.local(), Acks: a.ackDue != nil})
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil && a.closed {
		conn.Close()
		err = net.ErrClosed
	}
	if err != nil {
		a.closed = true
	} else {
		a.conn = conn
		a.received, a.acked = 0, 0
		a.r.Reset(conn)
	}
	a.ready.Broadcast()
	return err
}

const inputChunkSize = 4096

// writeInput sends one batch of input in frames small enough for the server.
func (a *attachment) writeInput(data []byte) error {
	for len(data) > 0 {
		n := min(len(data), inputChunkSize)
		if err := a.writeFrame(frameInput, data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

var errPasteInterrupted = errors.New("paste interrupted by a connection loss")

func (a *attachment) writePaste(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if len(data) <= maxFramePayload {
		return a.writeFrame(frameInput, data)
	}

	// Keep the start and every chunk on the same connection. A failed
	// write may have reached the server, so never replay the paste.
	a.wmu.Lock()
	defer a.wmu.Unlock()
	conn := a.waitForConn()
	if conn == nil {
		return net.ErrClosed
	}
	if err := writeMultipartPaste(conn, data); err != nil {
		// The stream may have ended in the middle of a frame.
		_ = conn.Close()
		return errPasteInterrupted
	}
	return nil
}

func writeMultipartPaste(conn net.Conn, data []byte) error {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(data)))
	if err := writeFrame(conn, framePasteStart, size[:]); err != nil {
		return err
	}
	for len(data) > 0 {
		n := min(len(data), inputChunkSize)
		if err := writeFrame(conn, framePasteChunk, data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

// waitForConn returns the current connection with wmu held by the caller.
func (a *attachment) waitForConn() net.Conn {
	a.mu.Lock()
	defer a.mu.Unlock()
	for a.conn == nil && !a.closed {
		a.ready.Wait()
	}
	if a.closed {
		return nil
	}
	return a.conn
}

// writeFrame sends a frame to the session. One the server did not take,
// because it hung up, goes again once the reader has attached again.
func (a *attachment) writeFrame(typ frameType, payload []byte) error {
	for {
		a.wmu.Lock()
		conn := a.waitForConn()
		if conn == nil {
			a.wmu.Unlock()
			return net.ErrClosed
		}
		if cols, rows, ok := parseResize(payload); ok && typ == frameResize {
			a.mu.Lock()
			a.cols, a.rows = cols, rows
			a.mu.Unlock()
		}
		err := writeFrame(conn, typ, payload)
		a.wmu.Unlock()
		if err == nil {
			return nil
		}
		a.mu.Lock()
		for a.conn == conn && !a.closed {
			a.ready.Wait()
		}
		a.mu.Unlock()
	}
}

// close detaches.
func (a *attachment) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.conn != nil {
		a.conn.Close()
	}
	a.ready.Broadcast()
	if a.ackDue != nil {
		select {
		case a.ackDue <- struct{}{}: // sendAcks ends
		default:
		}
	}
}

// watch has the server say when its sessions change: event gets the
// server's process ID after each change, the first time as soon as the
// watch is set up. Another machine's server sends its state along; state is
// nil when it did not, and is to be asked for. It returns why the watch
// ended, or nil once until is closed.
func (c *lamClient) watch(until <-chan struct{}, event func(pid int, state *pushedState)) error {
	hello, err := c.hello(time.Second)
	if err != nil {
		return err
	}
	conn, err := c.dial(time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	var req []byte
	if !c.local() {
		req, _ = json.Marshal(watchRequest{Push: true})
	}
	if err := writeFrame(conn, reqWatch, req); err != nil {
		return err
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() { // a finished watch closes the connection to end the read
		select {
		case <-until:
			conn.Close()
		case <-stop:
		}
	}()
	for {
		typ, payload, err := readRawFrame(conn)
		select {
		case <-until:
			return nil
		default:
		}
		if err != nil {
			return fmt.Errorf("lost the lam server: %w", err)
		}
		if answer(typ) != answerEvent {
			return fmt.Errorf("unexpected frame %d from the lam server", typ)
		}
		event(hello.PID, c.readPushed(payload))
	}
}

// readPushed reads the state that came with an event; nil when none did, or not
// one this lam can read.
func (c *lamClient) readPushed(payload []byte) *pushedState {
	if len(payload) == 0 {
		return nil
	}
	data, err := unzip(payload, nil, maxFramePayload)
	if err != nil {
		return nil
	}
	var st pushedState
	if json.Unmarshal(data, &st) != nil {
		return nil
	}
	st.Sessions = c.listed(st.Sessions)
	return &st
}

// Home is the home folder of the server's machine.
func (c *lamClient) Home() (string, error) {
	hello, err := c.hello(5 * time.Second)
	return hello.Home, err
}

// ResolveDir is the folder input names on the server's machine, relative to
// base.
func (c *lamClient) ResolveDir(input, base string) (string, error) {
	req, _ := json.Marshal(dirRequest{Input: input, Base: base})
	resp, err := c.ask(reqResolveDir, req, 5*time.Second)
	return string(resp), err
}

// CompleteDir lists the folders that continue input there.
func (c *lamClient) CompleteDir(input, base string) ([]string, error) {
	req, _ := json.Marshal(dirRequest{Input: input, Base: base})
	var dirs []string
	resp, err := c.ask(reqCompleteDir, req, 5*time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &dirs)
	}
	return dirs, err
}

// Launchers lists the agents installed there.
func (c *lamClient) Launchers() ([]string, error) {
	var launchers []string
	resp, err := c.ask(reqLaunchers, nil, 10*time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &launchers)
	}
	return launchers, err
}

// Restorable lists the sessions that ended with a reboot or crash. This
// machine's are read here: after a reboot no server runs yet.
func (c *lamClient) Restorable() ([]manifestEntry, error) {
	if c.local() {
		return restorableSessions(), nil
	}
	var entries []manifestEntry
	resp, err := c.ask(reqRestorable, nil, 5*time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &entries)
	}
	return entries, err
}

// Restore reopens the restorable sessions called names, resuming their
// agents. The commands come from the machine's own list, never from here.
func (c *lamClient) Restore(names []string) (restored int, failures []string, err error) {
	if c.local() {
		restored, failures = restoreNamed(names)
		return restored, failures, nil
	}
	req, _ := json.Marshal(names)
	var res restoreResult
	resp, err := c.ask(reqRestore, req, 2*time.Minute)
	if err == nil {
		err = json.Unmarshal(resp, &res)
	}
	return res.Restored, res.Failures, err
}

// DiscardRestorable stops offering to restore the sessions called names.
func (c *lamClient) DiscardRestorable(names []string) error {
	if c.local() {
		manifestForget(names...)
		return nil
	}
	req, _ := json.Marshal(names)
	_, err := c.ask(reqDiscardRestorable, req, 5*time.Second)
	return err
}

// killIdentity verifies the session selected when a confirmation began
// still exists before stopping it. A row that moved or was replaced during a
// list refresh can never redirect the confirmation to another target.
func (c *lamClient) killIdentity(target sessionInfo) error {
	sessions, err := c.List()
	if err != nil {
		return err
	}
	want := sessionIdentity(target)
	for _, s := range sessions {
		if sessionIdentity(s) == want {
			return c.Kill(s.Name)
		}
	}
	return fmt.Errorf("session %q is no longer active", target.Name)
}

// listSessionsWithError lists this machine's sessions.
func listSessionsWithError() ([]sessionInfo, error) { return localClient.List() }

// newSession starts a session on this machine.
func newSession(name, cwd, command string) error { return localClient.Create(name, cwd, command) }

func lastSelectedSession() string {
	data, err := os.ReadFile(selectedSessionPath())
	if err != nil {
		return ""
	}
	name := strings.TrimSuffix(string(data), "\n")
	return strings.TrimSuffix(name, "\r")
}

func rememberSelectedSession(name string) {
	if name == "" {
		return
	}
	dir := stateDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	_ = writeFileAtomic(selectedSessionPath(), []byte(name+"\n"), 0o600)
}

// selectedWriter writes the selected session aside from the interface, which
// must not wait for the disk on every click: the latest name wins.
var selectedWriter struct {
	sync.Mutex
	next    string
	running bool
}

func rememberSelectedSessionAsync(name string) {
	selectedWriter.Lock()
	selectedWriter.next = name
	if selectedWriter.running {
		selectedWriter.Unlock()
		return
	}
	selectedWriter.running = true
	selectedWriter.Unlock()
	go func() {
		for {
			selectedWriter.Lock()
			n := selectedWriter.next
			selectedWriter.next = ""
			if n == "" {
				selectedWriter.running = false
				selectedWriter.Unlock()
				return
			}
			selectedWriter.Unlock()
			rememberSelectedSession(n)
		}
	}()
}

func selectedSessionPath() string { return filepath.Join(stateDir(), "last-session") }

// envFilter returns env minus the given variable names.
func envFilter(env []string, names ...string) []string {
	var out []string
	for _, kv := range env {
		skip := false
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				skip = true
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

// commandName extracts the program name from a session command line,
// looking through the `sh -c '<command>'` wrapper LAM adds.
func commandName(cmdline string) string {
	cmdline = strings.TrimSpace(cmdline)
	if rest, ok := strings.CutPrefix(cmdline, "sh -c "); ok {
		cmdline = stripOuterQuotes(strings.TrimSpace(rest))
	}
	fields := strings.Fields(cmdline)
	if len(fields) == 0 {
		return ""
	}
	cmd := stripOuterQuotes(fields[0])
	if cmd == "" {
		return ""
	}
	return filepath.Base(cmd)
}

func stripOuterQuotes(s string) string {
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}
