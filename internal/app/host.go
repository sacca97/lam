package app

// Session host. Each session in the lam server (server.go) has one: it starts
// the command on a pty, keeps a terminal emulator in sync with the pty output
// (so a reattaching client can be given the current screen), and serves any
// number of attached clients. It ends when the command exits or is killed.

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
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
	"unsafe"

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
	hostOutQueue        = 4096     // frames queued per client before it has fallen behind
	hostMergeBytes      = 32 << 10 // output waiting for a slow client goes in frames up to this
	// A client that has this many bytes waiting has fallen behind (a slow link,
	// a flood of output), and so has one that is offered more than
	// hostFloodBytes within hostFloodInterval (over 10 MB/s: a program printing
	// as fast as it can, far beyond what any build log does). It is not made to
	// replay the backlog: what it has not received is dropped and it gets the
	// current screen, at most hostFloodRefresh apart until it catches up. So
	// what it shows is never far out of date, its own keystrokes are not stuck
	// behind output it will never need to see, and the interface does not
	// spend a core parsing output only the latest of which a screen can show.
	hostLagBytes = 64 << 10
	// The socket buffer toward a client is kept small: bytes sitting in it
	// cannot be skipped, so a large one hides the backlog the limit above
	// is meant to bound.
	hostSendBuffer    = 32 << 10
	hostFloodBytes    = 1 << 20
	hostFloodInterval = 100 * time.Millisecond
	hostFloodRefresh  = time.Second / 60
)

// hostFrame is a frame queued for a client's writer goroutine.
type hostFrame struct {
	typ     frameType
	payload []byte
	buf     *outputBuf // payload's pooled buffer, for output; nil otherwise
}

// outputBuf is a pooled copy of a chunk of output, shared by the clients it
// is sent to and returned to the pool when the last one has written or
// dropped it.
type outputBuf struct {
	b    []byte
	refs atomic.Int32
}

var outputBufs = sync.Pool{New: func() any { return &outputBuf{b: make([]byte, 0, 32<<10)} }}

func newOutputBuf(data []byte) *outputBuf {
	ob := outputBufs.Get().(*outputBuf)
	ob.b = append(ob.b[:0], data...)
	ob.refs.Store(1) // the sender's, until it has offered it to every client
	return ob
}

func (ob *outputBuf) release() {
	if ob != nil && ob.refs.Add(-1) == 0 {
		if cap(ob.b) <= 64<<10 { // an unusually large chunk is not kept
			outputBufs.Put(ob)
		}
	}
}

// hostClient is one attached lam attach process.
type hostClient struct {
	conn          net.Conn
	out           chan hostFrame
	pending       atomic.Int64  // bytes queued in out and not yet taken by the writer
	done          chan struct{} // closed once the client is gone
	once          sync.Once
	bye           chan struct{} // closed to end the stream for a handoff
	byeOnce       sync.Once
	inputRejected chan struct{}
	zip           bool  // it reads frameZipped; set before the writer starts
	flow          *flow // nil for a client that does not acknowledge; set before the writer starts

	// Guarded by the session's mu.
	rateStart time.Time // start of the current flood-measuring interval
	rateBytes int       // output offered to the client in it
	stale     bool      // output was withheld: the client is owed a snapshot
}

// lagBytes is how much may wait for the client before it has fallen behind.
func (c *hostClient) lagBytes() int64 {
	if c.flow != nil {
		return ackedLagBytes
	}
	return hostLagBytes
}

func frameSize(f hostFrame) int64 { return int64(5 + len(f.payload)) }

// send queues a frame without blocking. It reports false if the queue is full.
func (c *hostClient) send(f hostFrame) bool {
	if f.buf != nil {
		f.buf.refs.Add(1)
	}
	select {
	case c.out <- f:
		c.pending.Add(frameSize(f))
		return true
	default:
		f.buf.release()
		return false
	}
}

// drain drops everything queued and not yet being written.
func (c *hostClient) drain() {
	for {
		select {
		case f := <-c.out:
			c.pending.Add(-frameSize(f))
			f.buf.release()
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
	var rejected <-chan struct{}
	var next *hostFrame // taken while merging, to go by itself
	var merged []byte
	for {
		out := c.out
		if c.flow.full() {
			out = nil
		}
		if next != nil && out != nil {
			f := *next
			next = nil
			if c.write(f) != nil {
				return
			}
			continue
		}
		select {
		case <-c.bye:
			return
		case <-c.flow.woken():
		case <-rejected:
			c.flow.wrote(5, time.Now())
			if writeFrame(c.conn, frameInputRejected, nil) != nil {
				return
			}
		case f := <-out:
			c.pending.Add(-frameSize(f))
			if c.zip && f.typ == frameOutput {
				f, next, merged = c.merge(f, merged)
			}
			if c.write(f) != nil {
				return
			}
			rejected = c.inputRejected // the initial screen goes first
		case <-c.done:
			return
		}
	}
}

func (c *hostClient) write(f hostFrame) error {
	defer f.buf.release()
	typ, payload := f.typ, f.payload
	if c.zip {
		if z, ok := zippedFrame(typ, payload); ok {
			typ, payload = frameZipped, z
		}
	}
	c.flow.wrote(5+len(payload), time.Now())
	return writeFrame(c.conn, typ, payload)
}

// merge joins f, output, with the output waiting behind it: many small
// frames compress badly. It returns the frame to write, the one of another
// kind it came upon, if any, and the buffer to pass again.
func (c *hostClient) merge(f hostFrame, buf []byte) (hostFrame, *hostFrame, []byte) {
	joined := false
	for len(f.payload) < hostMergeBytes {
		select {
		case more := <-c.out:
			c.pending.Add(-frameSize(more))
			if more.typ != frameOutput {
				return f, &more, buf
			}
			if !joined {
				joined = true
				buf = append(buf[:0], f.payload...)
				f.buf.release()
				f.buf = nil
			}
			buf = append(buf, more.payload...)
			more.buf.release()
			f.payload = buf
		default:
			return f, nil, buf
		}
	}
	return f, nil, buf
}

func newHostClient(conn net.Conn) *hostClient {
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.SetWriteBuffer(hostSendBuffer)
	}
	return &hostClient{
		conn: conn, out: make(chan hostFrame, hostOutQueue), done: make(chan struct{}),
		bye: make(chan struct{}), inputRejected: make(chan struct{}, 1),
	}
}

type hostSession struct {
	termClosed bool // set under mu when the emulator is freed; nothing may touch it after
	awake      *keepAwake
	meter      outputMeter
	// resizeUntil is when the redraw a resize causes is over (unix nanoseconds).
	resizeUntil   atomic.Int64
	metaMu        sync.Mutex  // guards meta and state
	meta          sessionMeta // meta.Name is the session's name; meta.PID, the command's process group, never changes
	state         hostState
	agentSeq      uint64      // the seq of the newest report of its agent's conversation, with metaMu
	stateCond     sync.Cond   // signaled on every change of state, with metaMu
	unread        atomic.Bool // it finished something nobody has looked at yet
	ptmx          *os.File
	ptyOut        *ptyReader // reads ptmx
	inMu          sync.Mutex // guards inBuf, inWake and pasteReserved
	inBuf         []byte
	inWake        bool
	pasteReserved int

	onChange atomic.Pointer[func()]      // set by the server: tells watching clients
	reading  atomic.Pointer[paneReading] // the last look at the pane (host_detect.go)

	// mu guards the emulator, the pty size and the client set. Pty output is
	// written to the emulator and broadcast under it, so a client's snapshot
	// is always followed by exactly the output produced after it.
	mu           sync.Mutex
	term         *gh.Terminal // libghostty; not thread-safe, only touched under mu
	termGen      atomic.Uint64
	historyID    string // assigned on first follow, unique even after handoff
	cols         int
	rows         int
	clients      map[*hostClient]struct{}
	lastOutputAt atomic.Int64
	lastInputAt  atomic.Int64               // unix nanoseconds: when someone last typed, pasted or sent text to it
	branch       atomic.Pointer[string]     // the git branch of its folder
	notice       atomic.Pointer[hostNotice] // the last desktop notification it sent
	lastBell     atomic.Int64               // unix nanoseconds
	rawTitle     atomic.Pointer[string]     // the terminal title as the program set it
	progress     atomic.Pointer[string]     // the last OSC 9;4 progress report, for the agent rules

	waitingSince atomic.Int64 // unix nanoseconds: when it began waiting for someone; 0 while it does not

	saveMu        sync.Mutex // held while the screen is saved; guards the two below
	savedGen      uint64     // termGen of the screen last saved
	screenDropped bool       // the session ended for good: its screen is not saved again

	resumeToken   string         // signs its programs' resume reports (program_resume.go); never changes
	statusMu      sync.Mutex     // guards what programs reported, below; taken last
	statuses      []statusRecord // program_status.go
	resumeReports []resumeReport // not looked at yet
	resumed       resumeReport   // the last one used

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
// The HERDR_ variables let the agents' herdr integrations report their
// conversation to the pane called pane (report.go).
// token signs the resume reports of its programs (program_resume.go).
func hostEnv(base []string, pane, token string) []string {
	if base == nil {
		base = os.Environ()
	}
	env := envFilter(base, "TMUX", "TMUX_PANE", "TERM", "COLORTERM", "PI_CLIPBOARD_OSC52", "HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID", resumeTokenVar)
	env = append(env, "HERDR_ENV=1", "HERDR_SOCKET_PATH="+reportSocket(), "HERDR_PANE_ID="+pane, resumeTokenVar+"="+token)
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
	term, err := gh.NewTerminal(append([]gh.TerminalOption{
		gh.WithSize(uint16(cols), uint16(rows)),
		gh.WithMaxScrollbackBytes(hostScrollbackBytes),
		// Measure emoji sequences as one wide glyph, like the terminals that
		// display them, so the screen's cell widths match the layout.
		gh.WithModeDefault(gh.ModeGraphemeCluster, true),
		gh.WithWritePty(func(_ *gh.Terminal, data []byte) { writePty(data) }),
		gh.WithSizeReport(func(t *gh.Terminal) (gh.SizeReportSize, bool) {
			c, err1 := t.Cols()
			r, err2 := t.Rows()
			return gh.SizeReportSize{Rows: r, Columns: c, CellWidth: cellPixelsX, CellHeight: cellPixelsY}, err1 == nil && err2 == nil
		}),
	}, extra...)...)
	if err != nil {
		return nil, err
	}
	fg, bg := hostDefaultForeground, hostDefaultBackground
	_ = term.SetColorForeground(&fg)
	_ = term.SetColorBackground(&bg)
	enableImages(term, cols, rows)
	return term, nil
}

// paneCommand is what a session's shell runs. Every session is a terminal:
// when an agent started with it exits, the pane goes on as a shell in the
// same folder, as it would in any terminal.
func paneCommand(command string) string {
	if paneAgent("", command) != noAgent {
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
// and the emulator, holding what the session showed before when it is
// restored. run then serves it until it ends.
func startHostSession(req createRequest) (*hostSession, error) {
	name, cwd, command := req.Name, req.CWD, req.Command
	cols, rows, screen := hostDefaultCols, hostDefaultRows, ""
	var old savedScreen
	if req.Restore {
		if s, ok := screenToRestore(name); ok {
			old = s
			cols, rows, screen = s.Cols, s.Rows, s.restored()
		}
	}
	cmd := exec.Command("sh", "-c", paneCommand(command))
	cmd.Dir = cwd
	pane, token := rand.Text(), rand.Text()
	cmd.Env = hostEnv(req.Env, pane, token)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols), X: uint16(cols * cellPixelsX), Y: uint16(rows * cellPixelsY)})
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
	meta := sessionMeta{Name: name, PID: cmd.Process.Pid, CWD: cwd, Command: command, Created: time.Now(), Named: req.Named, Pane: pane}
	h := newHostSessionState(meta, ptmx, cols, rows)
	h.resumeToken = token
	if err := h.openTerminal(screen); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		ptmx.Close()
		return nil, err
	}
	entry := manifestEntry{Name: name, CWD: cwd, Command: command, Created: meta.Created}
	if screen != "" && writeScreen(pane, old) == nil {
		entry.Screen = pane // saved again before its old file goes with the old entry
	}
	manifestRecord(entry)

	go func() {
		waitErr := cmd.Wait()
		h.setReason(fmt.Sprintf("command exited (%v)", describeExit(cmd, waitErr)))
		close(h.exited)
	}()
	return h, nil
}

func newHostSessionState(meta sessionMeta, ptmx *os.File, cols, rows int) *hostSession {
	h := &hostSession{
		meta:    meta,
		ptmx:    ptmx,
		ptyOut:  newPTYReader(ptmx),
		cols:    cols,
		rows:    rows,
		clients: make(map[*hostClient]struct{}),
		exited:  make(chan struct{}),
		ptyDone: make(chan struct{}),
	}
	h.stateCond.L = &h.metaMu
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
			_ = h.writeInput(append([]byte(nil), data...))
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
	go h.saveScreens()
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
	if h.signaled.Load() {
		h.saveScreen()
	} else {
		manifestForget(name)
		h.dropScreen()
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
	h.ptyOut.Close()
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
	// The reader is stopped for a handoff; the output it has not read
	// stays in the pty for the next server.
	for {
		n, err := h.ptyOut.Read(buf)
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
// fallen behind or is flooded (hostLagBytes) is sent nothing more until the
// snapshot it is owed goes out: output sent after a withheld part would land
// on a screen that never saw it. The terminal has already processed this
// output, so the snapshot includes it.
//
// The PTY reader reuses data's buffer, so it is copied only if some client is
// actually sent it: a detached session, or a client being withheld a flood,
// allocates nothing per chunk beyond the terminal emulator's own work.
func (h *hostSession) broadcastLocked(data []byte) {
	var output *hostFrame
	now := time.Now()
	for cl := range h.clients {
		if now.Sub(cl.rateStart) > hostFloodInterval {
			cl.rateStart, cl.rateBytes = now, 0
		}
		cl.rateBytes += len(data)
		if !cl.stale && cl.pending.Load() <= cl.lagBytes() && cl.rateBytes <= hostFloodBytes {
			if output == nil {
				ob := newOutputBuf(data)
				defer ob.release() // the sender's hold
				output = &hostFrame{typ: frameOutput, payload: ob.b, buf: ob}
			}
			// Many small frames (the echo of a large paste) can fill the queue
			// while few bytes are pending: that is lag too, not a dead client.
			if cl.send(*output) {
				continue
			}
		}
		cl.stale = true
		if h.floodTimer == nil {
			h.floodTimer = time.AfterFunc(hostFloodRefresh, h.flushStale)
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
	case reqHello, reqHandoff, reqWatch, reqCreate, reqList, reqAttach, reqRename, reqSend, reqFollowHistory,
		reqResolveDir, reqCompleteDir, reqLaunchers, reqRestorable, reqRestore, reqDiscardRestorable,
		reqLayouts, reqSetLayouts:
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
	r := h.currentReading()
	h.mu.Lock()
	clients := len(h.clients)
	h.mu.Unlock()
	meta := h.metaSnapshot()
	command := r.Program
	if command == "" {
		command = commandName(meta.Command)
	}
	s := sessionInfo{
		Title:    h.shownTitle(r),
		Name:     meta.Name,
		Identity: fmt.Sprintf("%s\x00%d\x00%d", meta.Name, meta.PID, meta.Created.UnixNano()), // not the server's: a new server takes sessions over
		PanePID:  strconv.Itoa(meta.PID),
		Command:  command,
		CWD:      meta.CWD,
		Unread:   h.unread.Load(),
		Activity: r.State,
		Created:  meta.Created,
		Clients:  clients,
		HostPID:  os.Getpid(),
		Named:    meta.Named,
	}
	if b := h.branch.Load(); b != nil {
		s.Branch = *b
	}
	if n := h.notice.Load(); n != nil {
		s.Notice, s.NoticeAt = n.Text, n.At
	}
	if at := h.lastInputAt.Load(); at > 0 {
		s.LastInput = time.Unix(0, at)
	}
	if at := h.waitingSince.Load(); at > 0 {
		s.WaitingSince = time.Unix(0, at)
	}
	return s
}

// inputNoticeGap is how long a session goes without input before its next
// input tells the watching clients: the first key after a pause reorders a
// list sorted by recent use, the keys of a burst do not each go out.
const inputNoticeGap = 2 * time.Second

// isUse says whether input from a client is someone using the session, not
// what a window sends on its own while it is only looked at: focus reports
// (on selecting it or switching windows), mouse reports, and the cursor keys
// a wheel sends in a full-screen program. A cursor key typed alone is not
// told from those, and is not counted either.
func isUse(b []byte) bool {
	for len(b) > 0 {
		n := passiveInputLen(b)
		if n == 0 {
			return true
		}
		b = b[n:]
	}
	return false
}

// passiveInputLen is the length of the passive sequence b starts with, 0 if
// it does not start with one.
func passiveInputLen(b []byte) int {
	isArrow := func(c byte) bool { return c >= 'A' && c <= 'D' }
	switch {
	case len(b) >= 3 && b[0] == 0x1b && b[1] == '[' && (b[2] == 'I' || b[2] == 'O'): // focus in, out
		return 3
	case len(b) >= 3 && b[0] == 0x1b && (b[1] == '[' || b[1] == 'O') && isArrow(b[2]): // cursor key
		return 3
	case len(b) >= 6 && b[0] == 0x1b && b[1] == '[' && b[2] == '1' && b[3] == ';' && isArrow(b[5]): // cursor key with modifiers
		return 6
	case len(b) >= 6 && b[0] == 0x1b && b[1] == '[' && b[2] == 'M': // X10 mouse report
		return 6
	case len(b) >= 3 && b[0] == 0x1b && b[1] == '[' && b[2] == '<': // SGR mouse report
		for i := 3; i < len(b); i++ {
			if b[i] == 'M' || b[i] == 'm' {
				return i + 1
			}
		}
	}
	return 0
}

// noteInput records that someone gave the session input: typed, pasted or
// sent. Answers the terminal gives a program's queries are not input.
func (h *hostSession) noteInput() {
	now := time.Now().UnixNano()
	if prev := h.lastInputAt.Swap(now); now-prev >= int64(inputNoticeGap) {
		h.changed()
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
func (h *hostSession) register(conn net.Conn, r attachRequest) *hostClient {
	_ = conn.SetDeadline(time.Time{})
	cl := newHostClient(conn)
	cl.zip = r.Zip
	if r.Acks {
		cl.flow = newFlow()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.termClosed || h.clients == nil {
		cl.close()
		return nil
	}
	if r.Cols > 0 && r.Rows > 0 {
		h.resizeLocked(r.Cols, r.Rows)
	}
	// A client whose emulator starts empty gets the scrollback too.
	first := h.appendFormatLocked(hostSnapshotReset, true, !r.History)
	cl.send(hostFrame{typ: frameSnapshot, payload: first})
	h.clients[cl] = struct{}{}
	return cl
}

// serve sends the client what the session prints and passes on its input
// until it goes.
func (h *hostSession) serve(cl *hostClient) {
	go cl.writeLoop()
	r := bufio.NewReaderSize(cl.conn, 32<<10)
	paste := incomingPaste{host: h}
	var lastRejection time.Time
	for {
		typ, payload, err := readFrame(r)
		if err != nil {
			break
		}
		switch typ {
		case frameInput:
			if isUse(payload) {
				h.noteInput()
			}
			if h.writeInput(payload) != nil {
				cl.rejectInput(&lastRejection)
			}
		case framePasteStart:
			h.noteInput()
			if !paste.start(payload) {
				cl.rejectInput(&lastRejection)
			}
		case framePasteChunk:
			if !paste.appendChunk(payload) {
				cl.rejectInput(&lastRejection)
			}
		case frameResize:
			if cols, rows, ok := parseResize(payload); ok {
				h.mu.Lock()
				h.resizeLocked(cols, rows)
				h.mu.Unlock()
			}
		case frameAck:
			cl.flow.ack(parseAck(payload))
		case frameOutput, frameSnapshot, frameInputRejected, frameZipped: // only the server sends these
		}
	}
	paste.cancel()
	h.mu.Lock()
	delete(h.clients, cl)
	h.mu.Unlock()
	cl.close()
}

func (cl *hostClient) rejectInput(last *time.Time) {
	if time.Since(*last) < time.Second {
		return
	}
	*last = time.Now()
	select {
	case cl.inputRejected <- struct{}{}:
	default:
	}
}

// incomingPaste holds one attachment's incomplete paste and its reservation.
type incomingPaste struct {
	host *hostSession
	data []byte
}

func (p *incomingPaste) start(payload []byte) bool {
	p.cancel()
	if len(payload) != 4 {
		return false
	}
	size := binary.BigEndian.Uint32(payload)
	if size == 0 || size > maxPendingInput || !p.host.reservePaste(int(size)) {
		return false
	}
	p.data = make([]byte, 0, int(size))
	return true
}

func (p *incomingPaste) appendChunk(payload []byte) bool {
	if p.data == nil || len(payload) > cap(p.data)-len(p.data) {
		p.cancel()
		return false
	}
	p.data = append(p.data, payload...)
	if len(p.data) == cap(p.data) {
		p.host.inMu.Lock()
		p.host.pasteReserved -= cap(p.data)
		p.host.queueInputLocked(p.data)
		p.host.inMu.Unlock()
		p.data = nil
	}
	return true
}

func (p *incomingPaste) cancel() {
	if p.data != nil {
		p.host.inMu.Lock()
		p.host.pasteReserved -= cap(p.data)
		p.host.inMu.Unlock()
		p.data = nil
	}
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
	_ = h.term.Resize(uint16(cols), uint16(rows), cellPixelsX, cellPixelsY)
	h.termGen.Add(1)
	setPTYSize(h.ptmx, cols, rows)
}

// kill terminates the session's process group: SIGHUP and SIGTERM, then
// SIGKILL after 2s. An interactive shell ignores SIGTERM but exits on SIGHUP,
// which a closed terminal sends anyway; without it every shell waited out the
// two seconds.
func (h *hostSession) kill() {
	h.killOnce.Do(func() {
		pgid := h.meta.PID
		_ = syscall.Kill(-pgid, syscall.SIGHUP) // the group may be gone already
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		go func() {
			select {
			case <-h.exited:
			case <-time.After(2 * time.Second):
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}()
	})
}

// hostSnapshotReset resets what a previous program may have left on a client's terminal.
const hostSnapshotReset = "\x1b[0m\x1b[?1049l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?2004l\x1b[H\x1b[2J"

// snapshotLocked renders the visible screen as VT output that redraws it on
// an attaching terminal. h.mu must be held.
func (h *hostSession) snapshotLocked() []byte {
	return h.appendFormatLocked(hostSnapshotReset, true, true)
}

// formatLocked renders the emulator with libghostty's formatter: the screen
// alone or the scrollback too, as plain text or as VT output that rebuilds it
// on another terminal, with modes (alt screen, mouse, bracketed paste),
// styles, tab stops and the cursor. h.mu must be held.
func (h *hostSession) formatLocked(vt, screenOnly bool) string {
	return textOf(h.appendFormatLocked("", vt, screenOnly))
}

// textOf is b as a string, not copied: nothing may write to b any more.
func textOf(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }

// appendFormatLocked is formatLocked after before, made in one piece: a
// history is megabytes, and each copy of it is memory the server keeps.
func (h *hostSession) appendFormatLocked(before string, vt, screenOnly bool) []byte {
	if h.termClosed {
		return []byte(before)
	}
	opts := []gh.FormatterOption{gh.WithFormatterFormat(gh.FormatterFormatPlain), gh.WithFormatterTrim(true)}
	if vt {
		opts = []gh.FormatterOption{
			gh.WithFormatterFormat(gh.FormatterFormatVT),
			gh.WithFormatterTrim(false),
			gh.WithFormatterExtraModes(true),
			gh.WithFormatterExtraCursor(true),
			gh.WithFormatterExtraStyle(true),
			gh.WithFormatterExtraScrollingRegion(true),
			gh.WithFormatterExtraTabstops(true),
			gh.WithFormatterExtraCharsets(true),
		}
	}
	if screenOnly {
		start, err1 := h.term.GridRef(gh.Point{Tag: gh.PointTagActive, X: 0, Y: 0})
		end, err2 := h.term.GridRef(gh.Point{Tag: gh.PointTagActive, X: uint16(h.cols - 1), Y: uint32(h.rows - 1)})
		if err1 != nil || err2 != nil {
			return []byte(before)
		}
		opts = append(opts, gh.WithFormatterSelection(&gh.Selection{Start: *start, End: *end}))
	}
	f, err := gh.NewFormatter(h.term, opts...)
	if err != nil {
		return []byte(before)
	}
	defer f.Close()
	raw, err := f.Format()
	if err != nil {
		return []byte(before)
	}
	if !vt {
		if before == "" {
			return raw
		}
		return append([]byte(before), raw...)
	}
	s := make([]byte, 0, len(before)+len(raw)+64)
	s = h.joinWrapped(append(s, before...), raw, screenOnly)
	// These change how the text above would be drawn (with the wrapping off,
	// lines are cut at the end of the row): they go after it.
	for _, m := range []struct {
		mode  gh.Mode
		seq   string
		drawn bool // how it has to be for the text
	}{{gh.ModeWraparound, "\x1b[?7l", true}, {gh.ModeInsert, "\x1b[4h", false}} {
		if on, err := h.term.Mode(m.mode); err == nil && on != m.drawn {
			if at := bytes.Index(s[len(before):], []byte(m.seq)); at >= 0 {
				at += len(before)
				s = append(s[:at], s[at+len(m.seq):]...)
			}
			s = append(s, m.seq...)
		}
	}
	s = append(s, h.snapshotImages()...)
	if visible, err := h.term.CursorVisible(); err == nil && !visible {
		return append(s, "\x1b[?25l"...)
	}
	return append(s, "\x1b[?25h"...)
}

// joinWrapped takes out of the rows of formatLocked the line ends that are
// only the end of a row, so that a long line is one again where it is drawn:
// it wraps anew when the size changes, and is copied and found whole.
//
// The formatter's own unwrapping trusts each row's mark, which stays behind
// when a program inserts or erases rows, and then draws other rows than there
// are. Here a line goes on only from a full row into one that begins with a
// character, which draws the same.
func (h *hostSession) joinWrapped(to, s []byte, screenOnly bool) []byte {
	const end = "\r\n"
	tag := gh.PointTagScreen
	if screenOnly {
		tag = gh.PointTagActive
	}
	for y := uint32(0); ; y++ {
		i := bytes.Index(s, []byte(end))
		if i < 0 {
			return append(to, s...)
		}
		to = append(to, s[:i]...)
		if !mayFill(s[:i], h.cols) || !h.goesOn(tag, y) {
			to = append(to, end...)
		}
		s = s[i+len(end):]
	}
}

// mayFill is whether a row the formatter wrote as line can have text up to its
// last cell but one: only then can it go on. It saves asking the terminal
// about every short line of the history.
func mayFill(line []byte, cols int) bool {
	room := len(line) // a cell takes a byte or more, but for the blanks
	for room < cols-1 {
		i := bytes.Index(line, []byte("\x1b["))
		if i < 0 {
			return false
		}
		line = line[i+2:]
		n, at := 0, 0
		for at < len(line) && line[at] >= '0' && line[at] <= '9' && n < 1<<16 {
			n = n*10 + int(line[at]-'0')
			at++
		}
		if at < len(line) && line[at] != 'm' && line[at] != ';' { // blanks are skipped: CSI n C
			room += n
		}
	}
	return true
}

// goesOn is whether the line in row y goes on in the next row.
func (h *hostSession) goesOn(tag gh.PointTag, y uint32) bool {
	// Most rows do not go on, and that is asked first: there is one for every
	// row of the history.
	if ref, err := h.term.GridRef(gh.Point{Tag: tag, X: uint16(h.cols - 1), Y: y}); err != nil {
		return false
	} else if row, err := ref.Row(); err != nil {
		return false
	} else if wraps, err := row.Wrap(); err != nil || !wraps {
		return false
	}
	cell := func(x int, y uint32) (*gh.Row, *gh.Cell) {
		ref, err := h.term.GridRef(gh.Point{Tag: tag, X: uint16(x), Y: y})
		if err != nil {
			return nil, nil
		}
		row, err1 := ref.Row()
		c, err2 := ref.Cell()
		if err1 != nil || err2 != nil {
			return nil, nil
		}
		return row, c
	}
	row, last := cell(h.cols-1, y)
	if row == nil {
		return false
	}
	next, first := cell(0, y+1)
	if next == nil {
		return false
	}
	if goes, err := next.WrapContinuation(); err != nil || !goes {
		return false
	}
	text, _ := first.HasText()
	if wide, _ := last.Wide(); wide == gh.CellWideSpacerHead {
		// The row ends a cell early, as a wide character did not fit.
		w, _ := first.Wide()
		_, before := cell(max(0, h.cols-2), y)
		if before == nil {
			return false
		}
		full, _ := before.HasText()
		tail, _ := before.Wide()
		return text && w == gh.CellWideWide && (full || tail == gh.CellWideSpacerTail)
	} else if wide == gh.CellWideSpacerTail {
		return text
	}
	full, _ := last.HasText()
	return text && full
}

// formatted is formatLocked, taking h.mu.
func (h *hostSession) formatted(vt, screenOnly bool) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.formatLocked(vt, screenOnly)
}

// screenText is the live screen as plain text, as herdr's detection reads it.
func (h *hostSession) screenText() string { return h.formatted(false, true) }

// history returns the scrollback followed by the screen, as plain text.
func (h *hostSession) history() string {
	return trimHistory(h.formatted(false, false))
}

func trimHistory(text string) string {
	if s := strings.TrimRight(text, "\n "); s != "" {
		return s + "\n"
	}
	return ""
}

// followHistory formats a snapshot only when the emulator has changed.
func (h *hostSession) followHistory(previous string) []byte {
	h.mu.Lock()
	if h.historyID == "" {
		h.historyID = rand.Text()
	}
	var version [64]byte
	token := append(version[:0], h.historyID...)
	token = append(token, ':')
	token = strconv.AppendUint(token, h.termGen.Load(), 10)
	if previous == string(token) {
		h.mu.Unlock()
		return nil
	}
	text := h.formatLocked(false, false)
	h.mu.Unlock()
	return []byte(string(token) + "\n" + trimHistory(text))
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

// maxPendingInput bounds the input waiting for a program that is not reading.
const maxPendingInput = 64 << 20

var (
	errHostInputFull = errors.New("session input queue is full")
	errInputRejected = errors.New("session refused input")
)

// reservePaste admits the whole encoded paste before accepting any of its
// chunks, so the PTY receives both bracket markers or neither.
func (h *hostSession) reservePaste(size int) bool {
	h.inMu.Lock()
	defer h.inMu.Unlock()
	if len(h.inBuf)+h.pasteReserved+size > maxPendingInput {
		return false
	}
	h.pasteReserved += size
	return true
}

// writeInput hands input to the pty without waiting for the program to read it,
// so a connection loop that also carries resize and detach is never held up.
func (h *hostSession) writeInput(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	h.inMu.Lock()
	defer h.inMu.Unlock()
	if len(h.inBuf)+h.pasteReserved+len(data) > maxPendingInput {
		return errHostInputFull
	}
	h.queueInputLocked(data)
	return nil
}

// queueInputLocked takes ownership of data and starts the drainer if needed.
func (h *hostSession) queueInputLocked(data []byte) {
	if len(h.inBuf) == 0 {
		h.inBuf = data
	} else {
		h.inBuf = append(h.inBuf, data...)
	}
	if !h.inWake {
		h.inWake = true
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
		_ = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols), Xpixel: uint16(cols * cellPixelsX), Ypixel: uint16(rows * cellPixelsY)})
	})
}

// ensurePrivateDir creates dir for this user only. A directory that exists must
// be a real directory (not a link) owned by this user; its mode is tightened.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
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
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}
