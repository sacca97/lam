package app

// Session host. Each session in the lam server (server.go) has one: it starts
// the command on a pty, keeps a terminal emulator in sync with the pty output
// (so a reattaching client can be given the current screen), and serves any
// number of attached clients. It ends when the command exits or is killed.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	gh "go.mitchellh.com/libghostty"
	"golang.org/x/sys/unix"
)

const (
	hostDefaultCols = 80
	hostDefaultRows = 24
	// Scrollback kept per session, bounded by bytes and not by a line count:
	// libghostty prunes by lines about five times slower, which made a session
	// that prints a lot cost a core on the host. 4 MiB keeps well over 1000 rows
	// at every terminal width from 60 to 300 columns (see the test) and about
	// 2000 at 200; the library's own default (about 1 MB) would keep only ~220
	// rows of a 200-column terminal.
	hostScrollbackBytes = 4 << 20
	hostOutQueue        = 512 // frames queued per client before it is dropped
	// A client that has this many bytes waiting has fallen behind (a slow link,
	// a flood of output). It is not made to replay the backlog: what it has not
	// received is dropped and it gets the current screen, so what it shows is
	// never far out of date and its own keystrokes are not stuck behind output
	// it will never need to see.
	hostLagBytes = 64 << 10
	// The socket buffer toward a client is kept small: bytes sitting in it
	// cannot be skipped, so a large one hides the backlog the limit above
	// is meant to bound.
	hostSendBuffer = 32 << 10
	// A client that receives more than hostFloodBytes within hostFloodInterval
	// (over 10 MB/s: a program printing as fast as it can, far beyond what any
	// build log does) is not sent that output. A screen can only show the latest
	// of it, and parsing every byte would cost the interface a whole core, so it
	// gets a fresh snapshot at most hostFloodRefresh apart until the flood ends.
	hostFloodBytes    = 1 << 20
	hostFloodInterval = 100 * time.Millisecond
	hostFloodRefresh  = time.Second / 60
)

// hostFrame is a frame queued for a client's writer goroutine.
type hostFrame struct {
	typ     frameType
	payload []byte
}

// hostClient is one attached lam attach process.
type hostClient struct {
	conn    net.Conn
	out     chan hostFrame
	pending atomic.Int64  // bytes queued in out and not yet taken by the writer
	done    chan struct{} // closed once the client is gone
	once    sync.Once
	bye     chan struct{} // closed to end the stream for a handoff
	byeOnce sync.Once

	// Guarded by the session's mu.
	rateStart time.Time // start of the current flood-measuring interval
	rateBytes int       // output offered to the client in it
	stale     bool      // output was withheld; the client needs a snapshot
}

func frameSize(f hostFrame) int64 { return int64(5 + len(f.payload)) }

// send queues a frame without blocking. It reports false if the queue is full.
func (c *hostClient) send(f hostFrame) bool {
	select {
	case c.out <- f:
		c.pending.Add(frameSize(f))
		return true
	default:
		return false
	}
}

// drain drops everything queued and not yet being written.
func (c *hostClient) drain() {
	for {
		select {
		case f := <-c.out:
			c.pending.Add(-frameSize(f))
		default:
			return
		}
	}
}

func (c *hostClient) close() {
	c.once.Do(func() {
		close(c.done)
		c.conn.Close()
	})
}

// hangUp ends the stream toward the client, for a handoff. The client then
// stops sending and closes the connection, and attaches again; its reader
// goes on until it has passed on everything the client sent.
func (c *hostClient) hangUp() {
	c.byeOnce.Do(func() { close(c.bye) })
	_ = c.conn.SetWriteDeadline(time.Now()) // a write stuck on a slow client gives up
}

// writeLoop is the only writer on the client connection, so a slow client
// stalls only its own queue. When it stops, the client is told the stream
// ended; a client that is gone makes its reader stop too.
func (c *hostClient) writeLoop() {
	defer func() {
		if cw, ok := c.conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	for {
		select {
		case <-c.bye:
			return
		case f := <-c.out:
			c.pending.Add(-frameSize(f))
			if writeFrame(c.conn, f.typ, f.payload) != nil {
				return
			}
		case <-c.done:
			return
		}
	}
}

func newHostClient(conn net.Conn) *hostClient {
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.SetWriteBuffer(hostSendBuffer)
	}
	return &hostClient{conn: conn, out: make(chan hostFrame, hostOutQueue), done: make(chan struct{}), bye: make(chan struct{})}
}

type hostSession struct {
	termClosed bool // set under mu when the emulator is freed; nothing may touch it after
	awake      *keepAwake
	meter      outputMeter
	// resizeUntil is when the redraw a resize causes is over (unix nanoseconds).
	resizeUntil atomic.Int64
	snapMu      sync.Mutex // guards snap and snapAt
	snap        sessionActivitySnapshot
	snapAt      time.Time
	cpu         cpuSampler
	metaMu      sync.Mutex  // guards meta and state
	meta        sessionMeta // meta.Name is the session's name
	state       hostState
	stateCond   sync.Cond   // signaled on every change of state, with metaMu
	unread      atomic.Bool // it finished something nobody has looked at yet
	ptmx        *os.File
	inMu        sync.Mutex // guards inBuf and inWake
	inBuf       []byte
	inWake      bool
	pid         int // the session command, also its process group

	onChange atomic.Pointer[func()] // set by the server: tells watching clients
	fg       foregroundCache

	// mu guards the emulator, the pty size and the client set. Pty output is
	// written to the emulator and broadcast under it, so a client's snapshot
	// is always followed by exactly the output produced after it.
	mu           sync.Mutex
	term         *gh.Terminal // libghostty; not thread-safe, only touched under mu
	termGen      atomic.Uint64
	cols         int
	rows         int
	clients      map[*hostClient]struct{}
	lastOutputAt atomic.Int64
	title        atomic.Pointer[string]     // the program's terminal title, as programTitle keeps it
	notice       atomic.Pointer[hostNotice] // the last desktop notification it sent
	lastBell     atomic.Int64               // unix nanoseconds
	program      atomic.Pointer[string]     // the program in the foreground, as last read
	rawTitle     atomic.Pointer[string]     // the terminal title as the program set it, for the agent rules
	progress     atomic.Pointer[string]     // the last OSC 9;4 progress report, for the agent rules
	paneAgent    atomic.Pointer[paneAgentState]

	floodTimer *time.Timer // pending snapshot for clients withheld output; guarded by mu

	exited   chan struct{} // closed when the session command has exited
	ptyDone  chan struct{} // closed when the pty output reaches EOF
	killOnce sync.Once
	signaled atomic.Bool  // the host was told to stop by a signal, not by a kill request or the command exiting
	reason   atomic.Value // string: why the session is ending, for the event log
}

// hostState is where a session is in its life.
type hostState uint8

const (
	hostLive       hostState = iota // served by this server
	hostHandingOff                  // being handed to a newer server, which may fail
	hostHanded                      // another server has it: this one touches nothing
	hostEnding                      // its command exited or was killed: being cleaned up
)

// setState moves the session from one state to another, and reports
// whether it was in from.
func (h *hostSession) setState(from, to hostState) bool {
	h.metaMu.Lock()
	defer h.metaMu.Unlock()
	if h.state != from {
		return false
	}
	h.state = to
	h.stateCond.Broadcast()
	return true
}

func (h *hostSession) currentState() hostState {
	h.metaMu.Lock()
	defer h.metaMu.Unlock()
	return h.state
}

// setReason records why the session is ending; the first reason wins.
func (h *hostSession) setReason(reason string) {
	h.reason.CompareAndSwap(nil, reason)
}

// hostEnv is the environment for the session command: base, the environment
// of the lam that asked for the session (this process's when nil). TMUX is
// dropped because it would point at a server that is not the session's.
func hostEnv(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	env := envFilter(base, "TMUX", "TMUX_PANE", "TERM", "COLORTERM", "PI_CLIPBOARD_OSC52")
	// Pi sends a copy to the terminal (OSC 52) only when it sees an SSH
	// session or this variable, which it documents for multiplexers. The
	// window or terminal that shows the session may be on another machine, and
	// writes the clipboard from that sequence.
	return append(env, "TERM=xterm-256color", "COLORTERM=truecolor", "PI_CLIPBOARD_OSC52=1")
}

// Default colors reported to programs that ask what the terminal looks like
// (OSC 10 and 11). Programs use them to pick a light or dark theme; the host
// cannot see the real terminal, so it reports a dark one, which is what the
// interface's own emulator did before.
var (
	hostDefaultForeground = gh.ColorRGB{R: 0xe5, G: 0xe5, B: 0xe5}
	hostDefaultBackground = gh.ColorRGB{R: 0x00, G: 0x00, B: 0x00}
)

// newHostTerminal creates the emulator that holds a session's screen.
// writePty receives the terminal's replies to the program's queries.
func newHostTerminal(cols, rows int, writePty func([]byte), extra ...gh.TerminalOption) (*gh.Terminal, error) {
	term, err := gh.NewTerminal(append([]gh.TerminalOption{gh.WithSize(uint16(cols), uint16(rows)),
		gh.WithMaxScrollbackBytes(hostScrollbackBytes),
		// Measure emoji sequences as one wide glyph, like the terminals that
		// display them, so the screen's cell widths match the layout.
		gh.WithModeDefault(gh.ModeGraphemeCluster, true),
		gh.WithWritePty(func(_ *gh.Terminal, data []byte) { writePty(data) })}, extra...)...)
	if err != nil {
		return nil, err
	}
	fg, bg := hostDefaultForeground, hostDefaultBackground
	_ = term.SetColorForeground(&fg)
	_ = term.SetColorBackground(&bg)
	return term, nil
}

// paneCommand is what a session's shell runs. Every session is a terminal:
// when an agent started with it exits, the pane goes on as a shell in the
// same folder, as it would in any terminal.
func paneCommand(command string) string {
	if isAgentCommand(command) {
		return command + "\n" + fallbackShellCommand
	}
	return command
}

// stopBySignal ends the session because its host was told to stop: it stays
// in the restore list.
func (h *hostSession) stopBySignal(sig os.Signal) {
	h.setReason("signal " + sig.String())
	h.signaled.Store(true)
	h.kill()
}

// startHostSession starts a session in this process: its command on a pty,
// and the emulator. run then serves it until it ends.
func startHostSession(name, cwd, command string, env []string) (*hostSession, error) {
	cmd := exec.Command("sh", "-c", paneCommand(command))
	cmd.Dir = cwd
	cmd.Env = hostEnv(env)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: hostDefaultRows, Cols: hostDefaultCols})
	if err == nil {
		ptmx, err = pollablePTY(ptmx)
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	if err != nil {
		return nil, err
	}

	if cwd == "" {
		cwd, _ = startDirectory()
	}
	meta := sessionMeta{Name: name, PID: cmd.Process.Pid, CWD: cwd, Command: command, Created: time.Now()}
	h := newHostSessionState(meta, ptmx, hostDefaultCols, hostDefaultRows)
	if err := h.openTerminal(""); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		ptmx.Close()
		return nil, err
	}
	manifestRecord(manifestEntry{Name: name, CWD: cwd, Command: command, Created: meta.Created})

	go func() {
		waitErr := cmd.Wait()
		h.setReason(fmt.Sprintf("command exited (%v)", describeExit(cmd, waitErr)))
		close(h.exited)
	}()
	h.startLoops()
	return h, nil
}

func newHostSessionState(meta sessionMeta, ptmx *os.File, cols, rows int) *hostSession {
	h := &hostSession{
		awake:   newKeepAwake(),
		meta:    meta,
		ptmx:    ptmx,
		pid:     meta.PID,
		cols:    cols,
		rows:    rows,
		clients: make(map[*hostClient]struct{}),
		exited:  make(chan struct{}),
		ptyDone: make(chan struct{}),
	}
	h.stateCond.L = &h.metaMu
	h.cpu.pid = meta.PID
	h.awake.still = func() bool { return h.activitySnapshot().State == activityActive }
	return h
}

// openTerminal creates the emulator, with screen, if given, written to it
// first: what a server handing the session over saw.
func (h *hostSession) openTerminal(screen string) error {
	// The terminal answers the program's queries (cursor position, device
	// attributes, colors, ...) through this callback; it runs inside VTWrite,
	// under mu. Every attached client sees the same stream but must not answer
	// it again, so this is the one place queries are answered. The old screen
	// written first asks nothing a program waits on: h.term is set after it.
	term, err := newHostTerminal(h.cols, h.rows, func(data []byte) {
		if h.term != nil {
			h.writeInput(append([]byte(nil), data...))
		}
	}, h.signalOptions()...)
	if err != nil {
		return err
	}
	if screen != "" {
		term.VTWrite([]byte(screen))
		h.termGen.Add(1)
	}
	h.term = term
	return nil
}

func (h *hostSession) closeTerminal() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.termClosed && h.term != nil {
		h.termClosed = true
		h.term.Close()
	}
}

func (h *hostSession) startLoops() {
	go h.readPty()
	go h.watchPane()
}

// run waits for the session's command to exit, then cleans up, unless the
// session was handed to another server: that one cleans up.
func (h *hostSession) run() {
	<-h.exited
	h.metaMu.Lock()
	for h.state == hostHandingOff {
		h.stateCond.Wait()
	}
	if h.state == hostHanded {
		h.metaMu.Unlock()
		return
	}
	h.state = hostEnding
	h.stateCond.Broadcast()
	name := h.meta.Name
	ptyDone := h.ptyDone
	h.metaMu.Unlock()
	select { // let the output reader drain what the command wrote before exiting
	case <-ptyDone:
	case <-time.After(time.Second):
	}
	reason, _ := h.reason.Load().(string)
	logEvent("host %s ended: %s", name, reason)
	if !h.signaled.Load() {
		manifestForget(name)
	}
	// A stale report from Claude's hooks would also mark a later session of
	// the same name.
	os.Remove(claudeStatusPath(name))
	h.mu.Lock()
	if h.floodTimer != nil {
		h.floodTimer.Stop()
		h.floodTimer = nil
	}
	for cl := range h.clients {
		cl.close()
	}
	h.clients = nil
	h.mu.Unlock()
	h.ptmx.Close()
	select { // the reader stops once the pty is closed; free the emulator after it
	case <-ptyDone:
	case <-time.After(2 * time.Second):
	}
	h.closeTerminal()
}

// readPty feeds pty output to the emulator and to every attached client.
func (h *hostSession) readPty() {
	defer close(h.ptyDone)
	buf := make([]byte, 32*1024)
	// A deadline stops the reader for a handoff; the output it has not read
	// stays in the pty for the next server.
	for {
		n, err := h.ptmx.Read(buf)
		if n > 0 {
			h.output(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (h *hostSession) output(data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.lastOutputAt.Store(now.UnixNano())
	// The redraw a program makes after a resize is not work.
	if now.UnixNano() >= h.resizeUntil.Load() {
		if h.meter.add(len(data), now) >= activityOutputBytes && !h.screenJudged() {
			h.awake.Touch()
		}
	}
	if h.termClosed {
		return
	}
	h.term.VTWrite(data)
	h.termGen.Add(1)
	if len(h.clients) == 0 {
		return
	}
	h.broadcastLocked(data)
}

// armSnapshotLocked makes sure clients that were sent no output because of a
// flood get a snapshot soon.
func (h *hostSession) armSnapshotLocked() {
	if h.floodTimer == nil {
		h.floodTimer = time.AfterFunc(hostFloodRefresh, h.flushStale)
	}
}

// flushStale brings every client that was withheld output up to date.
func (h *hostSession) flushStale() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.floodTimer = nil
	var snapshot *hostFrame
	for cl := range h.clients {
		if !cl.stale {
			continue
		}
		if snapshot == nil {
			snapshot = &hostFrame{typ: frameSnapshot, payload: h.snapshotLocked()}
		}
		cl.drain()
		cl.stale = false
		if !cl.send(*snapshot) {
			cl.close()
			delete(h.clients, cl)
		}
	}
}

// broadcastLocked sends output to every attached client. A client that has
// fallen too far behind gets the current screen instead of the output: the
// terminal has already processed this output, so the snapshot includes it.
//
// The PTY reader reuses data's buffer, so it is copied only if some client is
// actually sent it: a detached session, or a client being withheld a flood,
// allocates nothing per chunk beyond the terminal emulator's own work.
func (h *hostSession) broadcastLocked(data []byte) {
	var snapshot, output *hostFrame
	frame := func() hostFrame {
		if output == nil {
			output = &hostFrame{typ: frameOutput, payload: append([]byte(nil), data...)}
		}
		return *output
	}
	now := time.Now()
	for cl := range h.clients {
		if cl.pending.Load() > hostLagBytes {
			if snapshot == nil {
				snapshot = &hostFrame{typ: frameSnapshot, payload: []byte(h.snapshotLocked())}
			}
			cl.drain()
			cl.stale = false
			if !cl.send(*snapshot) {
				cl.close()
				delete(h.clients, cl)
			}
			continue
		}
		// A flood is not forwarded; once one starts, nothing is until the
		// snapshot goes out, because output sent after the withheld part would
		// land on a screen that never saw it.
		if now.Sub(cl.rateStart) > hostFloodInterval {
			cl.rateStart, cl.rateBytes = now, 0
		}
		cl.rateBytes += len(data)
		if cl.stale || cl.rateBytes > hostFloodBytes {
			cl.stale = true
			h.armSnapshotLocked()
			continue
		}
		if !cl.send(frame()) {
			// Many small frames (the echo of a large paste) can fill the queue
			// while few bytes are pending. Treat it as lag, not as a dead client:
			// the snapshot that follows includes this output.
			cl.stale = true
			h.armSnapshotLocked()
		}
	}
}

// answer serves a one-shot request about the session (server.go).
func (h *hostSession) answer(req request) ([]byte, error) {
	switch req {
	case reqKill:
		manifestForget(h.currentName()) // stopped on purpose: not offered for restore
		h.setReason("kill request")
		h.kill()
	case reqHistory:
		return []byte(h.history()), nil
	case reqStatus:
		st, err := h.status()
		if err != nil {
			return nil, err
		}
		return json.Marshal(st)
	case reqClearUnread:
		h.unread.Store(false)
	case reqHello, reqHandoff, reqWatch, reqCreate, reqList, reqAttach, reqRename, reqSend,
		reqResolveDir, reqCompleteDir, reqLaunchers, reqRestorable, reqRestore, reqDiscardRestorable:
		return nil, fmt.Errorf("request %d is not about one session", req)
	}
	return nil, nil
}

func (h *hostSession) status() (sessionStatus, error) {
	meta := h.metaSnapshot()
	busy, err := processHasLiveChildren(meta.PID)
	if err != nil {
		return sessionStatus{}, err
	}
	h.mu.Lock()
	clients := len(h.clients)
	h.mu.Unlock()
	cwd := processWorkingDirectory(meta.PID)
	if cwd == "" {
		cwd = meta.CWD
	}
	return sessionStatus{Busy: busy, Clients: clients, CWD: cwd}, nil
}

// info is the session as clients list it.
func (h *hostSession) info() sessionInfo {
	snap := h.activitySnapshot()
	if snap.State == activityActive {
		h.awake.Touch() // work that prints nothing still keeps the machine up
	}
	h.signals(&snap)
	h.mu.Lock()
	clients := len(h.clients)
	h.mu.Unlock()
	meta := h.metaSnapshot()
	command := commandName(meta.Command)
	if snap.Program != "" {
		command = snap.Program
	}
	title := snap.Title
	if isShellProgram(snap.Program) || snap.Program == "" && isFallbackShellCommand(meta.Command) {
		title = "" // a shell's title is its prompt's user@host:dir
	}
	return sessionInfo{
		Title:    title,
		Notice:   snap.Notice,
		NoticeAt: snap.NoticeAt,
		Name:     meta.Name,
		Identity: fmt.Sprintf("%s\x00%d\x00%d", meta.Name, meta.PID, meta.Created.UnixNano()), // not the server's: a new server takes sessions over
		PanePID:  strconv.Itoa(meta.PID),
		Command:  command,
		CWD:      meta.CWD,
		Unread:   h.unread.Load(),
		Activity: snap.State,
		Agent:    snap.Agent,
		Shell:    paneAgent(snap.Program, meta.Command) == "", // a terminal with no agent in front
		Created:  meta.Created,
		Clients:  clients,
		HostPID:  os.Getpid(),
		Named:    meta.Named,
	}
}

func (h *hostSession) currentName() string {
	h.metaMu.Lock()
	defer h.metaMu.Unlock()
	return h.meta.Name
}

// rename changes the session's name; the server makes sure no other session
// has it.
func (h *hostSession) rename(newName string) error {
	h.metaMu.Lock()
	defer h.metaMu.Unlock()
	if h.state == hostEnding {
		return fmt.Errorf("session is shutting down")
	}
	oldName := h.meta.Name
	if newName == oldName {
		return nil
	}
	h.meta.Name = newName
	h.meta.Named = true
	manifestRename(oldName, newName)
	// What Claude's hooks report follows the session, unless a report for
	// the new name is there already.
	if _, err := os.Lstat(claudeStatusPath(newName)); os.IsNotExist(err) {
		_ = os.Rename(claudeStatusPath(oldName), claudeStatusPath(newName))
	}
	go h.changed()
	return nil
}

// register adds a client and queues the screen for it, the scrollback too
// with history. It returns nil when the session is ending.
func (h *hostSession) register(conn net.Conn, cols, rows int, history bool) *hostClient {
	_ = conn.SetDeadline(time.Time{})
	cl := newHostClient(conn)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.termClosed || h.clients == nil {
		cl.close()
		return nil
	}
	if cols > 0 && rows > 0 {
		h.resizeLocked(cols, rows)
	}
	var first []byte
	if history {
		first = h.historySnapshotLocked()
	} else {
		first = h.snapshotLocked()
	}
	cl.send(hostFrame{typ: frameSnapshot, payload: first})
	h.clients[cl] = struct{}{}
	return cl
}

// serve sends the client what the session prints and passes on its input
// until it goes.
func (h *hostSession) serve(cl *hostClient) {
	go cl.writeLoop()
	r := bufio.NewReaderSize(cl.conn, 32<<10)
	for {
		typ, payload, err := readFrame(r)
		if err != nil {
			break
		}
		switch typ {
		case frameInput:
			h.writeInput(payload)
		case frameResize:
			if cols, rows, ok := parseResize(payload); ok {
				h.mu.Lock()
				h.resizeLocked(cols, rows)
				h.mu.Unlock()
			}
		case frameOutput, frameSnapshot: // only the server sends these
		}
	}
	h.mu.Lock()
	delete(h.clients, cl)
	h.mu.Unlock()
	cl.close()
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout() || errors.Is(err, os.ErrDeadlineExceeded)
}

// resizeLocked resizes the pty and the emulator. h.mu must be held.
func (h *hostSession) resizeLocked(cols, rows int) {
	if cols != h.cols || rows != h.rows {
		h.resizeUntil.Store(time.Now().Add(resizeRedrawQuiet).UnixNano())
	}
	h.cols, h.rows = cols, rows
	if h.termClosed {
		return
	}
	h.term.Resize(uint16(cols), uint16(rows), 8, 16)
	h.termGen.Add(1)
	setPTYSize(h.ptmx, cols, rows)
}

// kill terminates the session's process group: SIGHUP and SIGTERM, then
// SIGKILL after 2s. An interactive shell ignores SIGTERM but exits on SIGHUP,
// which a closed terminal sends anyway; without it every shell waited out the
// two seconds.
func (h *hostSession) kill() {
	h.killOnce.Do(func() {
		pgid := h.pid
		syscall.Kill(-pgid, syscall.SIGHUP)
		syscall.Kill(-pgid, syscall.SIGTERM)
		go func() {
			select {
			case <-h.exited:
			case <-time.After(2 * time.Second):
				syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}()
	})
}

// hostSnapshotReset resets what a previous program may have left on a client's terminal.
const hostSnapshotReset = "\x1b[0m\x1b[?1049l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?2004l\x1b[H\x1b[2J"

// hostVTFormatterOpts are the libghostty VT formatter options shared by screen snapshots and dumps.
var hostVTFormatterOpts = []gh.FormatterOption{
	gh.WithFormatterFormat(gh.FormatterFormatVT),
	gh.WithFormatterTrim(false),
	gh.WithFormatterExtraModes(true),
	gh.WithFormatterExtraCursor(true),
	gh.WithFormatterExtraStyle(true),
	gh.WithFormatterExtraScrollingRegion(true),
	gh.WithFormatterExtraTabstops(true),
	gh.WithFormatterExtraCharsets(true),
}

// snapshotLocked renders the visible screen as VT output that redraws it on
// an attaching terminal, including modes (alt screen, mouse, bracketed paste),
// styles, tab stops and the cursor. h.mu must be held.
func (h *hostSession) snapshotLocked() []byte {
	if h.termClosed {
		return nil
	}
	var b bytes.Buffer
	b.WriteString(hostSnapshotReset)
	start, err1 := h.term.GridRef(gh.Point{Tag: gh.PointTagActive, X: 0, Y: 0})
	end, err2 := h.term.GridRef(gh.Point{Tag: gh.PointTagActive, X: uint16(h.cols - 1), Y: uint32(h.rows - 1)})
	if err1 != nil || err2 != nil {
		return b.Bytes()
	}
	opts := make([]gh.FormatterOption, len(hostVTFormatterOpts), len(hostVTFormatterOpts)+1)
	copy(opts, hostVTFormatterOpts)
	opts = append(opts, gh.WithFormatterSelection(&gh.Selection{Start: *start, End: *end}))
	f, err := gh.NewFormatter(h.term, opts...)
	if err != nil {
		return b.Bytes()
	}
	defer f.Close()
	if s, err := f.FormatString(); err == nil {
		b.WriteString(s)
	}
	if visible, err := h.term.CursorVisible(); err == nil && !visible {
		b.WriteString("\x1b[?25l")
	} else {
		b.WriteString("\x1b[?25h")
	}
	return b.Bytes()
}

// history returns the scrollback followed by the screen, as plain text.
func (h *hostSession) history() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.termClosed {
		return ""
	}
	f, err := gh.NewFormatter(h.term, gh.WithFormatterFormat(gh.FormatterFormatPlain))
	if err != nil {
		return ""
	}
	defer f.Close()
	s, err := f.FormatString()
	if err != nil {
		return ""
	}
	return strings.TrimRight(s, "\n ") + "\n"
}

// describeExit says how the session's command ended.
func describeExit(cmd *exec.Cmd, waitErr error) string {
	if cmd.ProcessState == nil {
		return fmt.Sprint(waitErr)
	}
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return "killed by signal " + status.Signal().String()
	}
	return fmt.Sprintf("exit status %d", cmd.ProcessState.ExitCode())
}

// activitySnapshotTTL is how long a judged state is reused, so several clients
// polling the same session share the /proc reads.
const activitySnapshotTTL = time.Second

// activitySnapshot reports when the session last printed and, from the signals
// only the host can see, whether it is doing something right now.
func (h *hostSession) activitySnapshot() sessionActivitySnapshot {
	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	ttl := activitySnapshotTTL
	if d, ok := watchIntervalOverride(); ok && d < ttl {
		ttl = d
	}
	if now := time.Now(); now.Sub(h.snapAt) >= ttl {
		h.snap, h.snapAt = h.computeActivity(now), now
	}
	return h.snap
}

func (h *hostSession) computeActivity(now time.Time) sessionActivitySnapshot {
	var snapshot sessionActivitySnapshot
	if timestamp := h.lastOutputAt.Load(); timestamp != 0 {
		snapshot.LastOutputAt = time.Unix(0, timestamp)
	}
	meta := h.metaSnapshot()
	fg, program := h.foreground()
	h.program.Store(&program)
	snapshot.Program = program
	agent := paneAgent(program, meta.Command)
	idle := false
	switch {
	case fg != 0:
		// The shell itself in front: at its prompt, whatever it redraws.
		idle = isShellProgram(program) && fg == meta.PID
	case isFallbackShellCommand(meta.Command):
		busy, err := processHasLiveChildren(meta.PID)
		idle = err == nil && !busy
	}
	status := agentStatus(meta.Name, agent, meta.Created)
	snapshot.State = classifyActivity(activitySignals{
		Now:          now,
		LastOutputAt: snapshot.LastOutputAt,
		RecentBytes:  h.meter.recent(now),
		IdlePrompt:   idle,
		CPUBusy:      h.cpu.Busy(now),
		Agent:        agent != "",
		AgentStatus:  status,
	})
	// An agent whose screen lam can read is judged from it, as herdr does;
	// what the agent reports through a hook still comes first.
	if st := h.paneAgent.Load(); st != nil && st.Agent == agent && status == "" {
		snapshot.Agent = st.Agent
		switch st.State {
		case agentWorking:
			snapshot.State = activityActive
		case agentIdle:
			snapshot.State = activityQuiet
		case agentBlocked:
			snapshot.State = activityBlocked
		}
	}
	return snapshot
}

// maxPendingInput bounds the input waiting for a program that is not reading.
const maxPendingInput = 64 << 20

// writeInput hands input to the pty without waiting for the program to read it,
// so a connection loop that also carries resize and detach is never held up.
func (h *hostSession) writeInput(data []byte) {
	h.inMu.Lock()
	if len(h.inBuf)+len(data) > maxPendingInput {
		h.inMu.Unlock()
		return
	}
	h.inBuf = append(h.inBuf, data...)
	start := !h.inWake
	h.inWake = true
	h.inMu.Unlock()
	if start {
		go h.drainInput()
	}
}

func (h *hostSession) drainInput() {
	for {
		h.inMu.Lock()
		data := h.inBuf
		h.inBuf = nil
		if len(data) == 0 {
			h.inWake = false
			h.inMu.Unlock()
			return
		}
		h.inMu.Unlock()
		if writePTY(h.ptmx, data) != nil {
			h.inMu.Lock()
			h.inBuf, h.inWake = nil, false
			h.inMu.Unlock()
			return
		}
	}
}

// setPTYSize sets the pty's window size without making it blocking.
func setPTYSize(f *os.File, cols, rows int) {
	raw, err := f.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)})
	})
}

// ensurePrivateDir creates dir for this user only. A directory that exists must
// be a real directory (not a link) owned by this user; its mode is tightened.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", dir)
	}
	if fi.Mode().Perm() != 0700 {
		return os.Chmod(dir, 0700)
	}
	return nil
}
