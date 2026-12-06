package app

// Session host. `lam host <name> <cwd> <command>` runs one session: it starts
// the command on a pty, keeps a terminal emulator in sync with the pty output
// (so a reattaching client can be given the current screen), and serves any
// number of clients on a unix socket. It is started detached (setsid), so it
// keeps running after LAM exits. It exits when the command exits or is killed.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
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
	typ     byte
	payload []byte
}

// hostClient is one attached lam attach process.
type hostClient struct {
	conn    net.Conn
	out     chan hostFrame
	pending atomic.Int64 // bytes queued in out and not yet taken by the writer
	done    chan struct{}
	once    sync.Once

	// For a handoff: pause stops the writer after the frame it is writing,
	// and writerDone is closed once it has stopped.
	pause      chan struct{}
	writerDone chan struct{}
	reader     *frameReader // set under the session's mu
	stopped    atomic.Bool  // its reader stopped for a handoff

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

// writeLoop is the only writer on the client connection, so a slow client
// stalls only its own queue.
func (c *hostClient) writeLoop() {
	defer close(c.writerDone)
	for {
		select {
		case <-c.pause:
			return
		case f := <-c.out:
			c.pending.Add(-frameSize(f))
			if err := writeFrame(c.conn, f.typ, f.payload); err != nil {
				c.close()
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
	return &hostClient{conn: conn, out: make(chan hostFrame, hostOutQueue), done: make(chan struct{}),
		pause: make(chan struct{}), writerDone: make(chan struct{})}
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
	name        string
	meta        sessionMeta
	renameMu    sync.Mutex
	closing     bool
	ptmx        *os.File
	inMu        sync.Mutex // guards inBuf and inWake
	inBuf       []byte
	inWake      bool
	pid         int // the session command, also its process group
	ln          net.Listener

	// Set when the session is being handed to a new server: its loops stop
	// without closing anything, and run returns without cleaning up.
	frozen   atomic.Bool
	onChange atomic.Pointer[func()] // set by the server: tells watching clients
	fg       foregroundCache
	state    atomic.Int32  // hostLive, hostEnding or hostHanded
	handed   chan struct{} // closed once the session belongs to another server
	inFrozen bool          // guarded by inMu: input is kept, not written
	// readers is every attached client's frame reader, for its unread bytes.
	readers sync.WaitGroup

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

// runHost is the body of `lam host`, the one-process-per-session host that
// sessions ran under before the server (server.go). It is kept for a server
// that cannot start, and blocks until the session ends.
func runHost(name, cwd, command string) error {
	// A host is a short pipeline (pty, emulator, a few clients). On a many-core
	// machine the default of one P per core only adds idle threads hunting for
	// work during a flood; two keep it as fast with less CPU and memory.
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(2)
	}
	h, err := startHostSession(name, cwd, command, nil)
	if err != nil {
		return err
	}
	// A plain SIGTERM or SIGINT to the host takes the same path as a Kill
	// request. A hangup does not: the host has no terminal, so a SIGHUP means a
	// login session or terminal somewhere went away, which must not end a
	// session that is meant to outlive them.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for sig := range sigs {
			if sig == syscall.SIGHUP {
				logEvent("host %s ignored SIGHUP", h.currentName())
				continue
			}
			h.stopBySignal(sig)
			return
		}
	}()
	h.run()
	return nil
}

// stopBySignal ends the session because its host was told to stop: it stays
// in the restore list.
func (h *hostSession) stopBySignal(sig os.Signal) {
	h.setReason("signal " + sig.String())
	h.signaled.Store(true)
	h.kill()
}

// startHostSession starts a session in this process: its command on a pty,
// the emulator, and its socket. run then serves it until it ends.
func startHostSession(name, cwd, command string, env []string) (*hostSession, error) {
	if err := validSessionName(name); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(socketDir()); err != nil {
		return nil, err
	}
	sock := sessionSocket(name)
	ln, err := claimSessionSocket(name, sock)
	if err != nil {
		return nil, err
	}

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
		ln.Close()
		os.Remove(sock)
		return nil, err
	}

	h := newHostSessionState(name, ptmx, cmd.Process.Pid, ln, hostDefaultCols, hostDefaultRows)
	if err := h.openTerminal(""); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		ptmx.Close()
		ln.Close()
		os.Remove(sock)
		return nil, err
	}

	// Metadata goes last: List only trusts a session once it is listening.
	if cwd == "" {
		cwd, _ = startDirectory()
	}
	meta := sessionMeta{
		Name:    name,
		PID:     cmd.Process.Pid,
		HostPID: os.Getpid(),
		CWD:     cwd,
		Command: command,
		Created: time.Now(),
	}
	if err := writeSessionMeta(meta); err != nil {
		ln.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		ptmx.Close()
		os.Remove(sock)
		h.closeTerminal()
		return nil, err
	}
	h.meta = meta
	h.cpu.pid = meta.PID
	manifestRecord(manifestEntry{Name: name, CWD: cwd, Command: command, Created: meta.Created})

	go func() {
		waitErr := cmd.Wait()
		h.setReason(fmt.Sprintf("command exited (%v)", describeExit(cmd, waitErr)))
		close(h.exited)
	}()
	h.startLoops()
	return h, nil
}

func newHostSessionState(name string, ptmx *os.File, pid int, ln net.Listener, cols, rows int) *hostSession {
	h := &hostSession{
		awake:   newKeepAwake(),
		name:    name,
		ptmx:    ptmx,
		pid:     pid,
		ln:      ln,
		cols:    cols,
		rows:    rows,
		clients: make(map[*hostClient]struct{}),
		exited:  make(chan struct{}),
		ptyDone: make(chan struct{}),
		handed:  make(chan struct{}),
	}
	h.awake.still = func() bool { return h.activitySnapshot().State == activityActive }
	return h
}

// openTerminal creates the emulator, with screen, if given, written to it
// first: what a server handing the session over saw.
func (h *hostSession) openTerminal(screen string) error {
	// The terminal answers the program's queries (cursor position, device
	// attributes, colors, ...) through this callback; it runs inside VTWrite,
	// under mu. Every attached client sees the same stream but must not answer
	// it again, so this is the one place queries are answered.
	answer := func(data []byte) { h.writeInput(append([]byte(nil), data...)) }
	if screen != "" {
		answer = func([]byte) {} // the old screen asks nothing a program waits on
	}
	var live atomic.Bool
	term, err := newHostTerminal(h.cols, h.rows, func(data []byte) {
		if live.Load() {
			h.writeInput(append([]byte(nil), data...))
		} else {
			answer(data)
		}
	}, h.signalOptions()...)
	if err != nil {
		return err
	}
	if screen != "" {
		term.VTWrite([]byte(screen))
		h.termGen.Add(1)
	}
	live.Store(true)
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
	go h.acceptLoop()
}

// run serves the session until its command exits, then cleans up. It returns
// early, touching nothing, if the session is handed to another server.
func (h *hostSession) run() {
	select {
	case <-h.exited:
	case <-h.handed:
		return
	}
	if !h.state.CompareAndSwap(hostLive, hostEnding) {
		return // handed over as it ended: the next server cleans up
	}
	select { // let the output reader drain what the command wrote before exiting
	case <-h.ptyDone:
	case <-time.After(time.Second):
	}
	h.renameMu.Lock()
	h.closing = true
	reason, _ := h.reason.Load().(string)
	logEvent("host %s ended: %s", h.name, reason)
	if !h.signaled.Load() {
		manifestForget(h.name)
	}
	if ul, ok := h.ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false) // the socket is removed below, with the metadata first
	}
	_ = h.ln.Close()
	removeSessionFiles(h.name)
	h.renameMu.Unlock()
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
	case <-h.ptyDone:
	case <-time.After(2 * time.Second):
	}
	h.closeTerminal()
}

// withSocketDirLock runs fn while holding an exclusive flock on socketDir().
func withSocketDirLock(fn func() error) error {
	dir, err := os.Open(socketDir())
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
	return fn()
}

// claimUnixSocket listens on sock under an exclusive flock on socketDir().
// If isLive reports that a listener is already serving, it returns (nil, errLive).
func claimUnixSocket(sock string, isLive func() bool, errLive error) (*net.UnixListener, error) {
	var ln *net.UnixListener
	err := withSocketDirLock(func() error {
		if isLive() {
			return errLive
		}
		os.Remove(sock) // stale socket from a process that died without cleaning up
		l, err := net.Listen("unix", sock)
		if err != nil {
			return err
		}
		ln = l.(*net.UnixListener)
		return nil
	})
	return ln, err
}

// claimSessionSocket listens on the session's socket before its command
// starts. The socket directory is locked while it checks for a live host and
// replaces a stale socket, so two hosts started with the same name cannot both
// remove the other's socket and run.
func claimSessionSocket(name, sock string) (net.Listener, error) {
	ln, err := claimUnixSocket(sock, func() bool {
		if conn, err := connectSession(name, 300*time.Millisecond); err == nil {
			conn.Close()
			return true
		}
		return false
	}, fmt.Errorf("session %q already exists", name))
	if err != nil {
		return nil, err
	}
	return ln, nil
}

func writeSessionMeta(meta sessionMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeFileAtomic(sessionMetaFile(meta.Name), data, 0600)
}

// readPty feeds pty output to the emulator and to every attached client.
func (h *hostSession) readPty() {
	defer close(h.ptyDone)
	buf := make([]byte, 32*1024)
	// A deadline only stops the reader for a handoff; the output it has not
	// read stays in the pty for the next server.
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

func (h *hostSession) acceptLoop() {
	for {
		conn, err := h.ln.Accept()
		if err != nil {
			if h.frozen.Load() || !isTimeout(err) {
				return
			}
			continue
		}
		go h.handleConn(conn)
	}
}

// handleConn reads the first frame to learn what the peer wants. A Resize
// frame means an attach; the other frames are one-shot requests.
func (h *hostSession) handleConn(conn net.Conn) {
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	typ, payload, err := readFrame(conn)
	if err != nil {
		conn.Close()
		return
	}
	switch typ {
	case frameResize, frameAttachHistory:
		if h.attach(conn, payload, typ == frameAttachHistory) {
			return // handed over with the session, still open
		}
	case frameInput:
		h.writeInput(payload)
	case frameKill:
		h.setReason("kill request")
		h.kill()
	case frameHistory:
		writeFrame(conn, frameHistoryResp, []byte(h.history()))
	case framePing:
		writeFrame(conn, framePing, nil)
	case frameActivity:
		h.mu.Lock()
		attachedClients := len(h.clients)
		h.mu.Unlock()
		snapshot := h.activitySnapshot()
		if snapshot.State == activityActive {
			h.awake.Touch() // work that prints nothing still keeps the machine up
		}
		snapshot.AttachedClients = attachedClients
		h.signals(&snapshot)
		activity, _ := json.Marshal(snapshot)
		writeFrame(conn, frameActivityResp, activity)
	case frameRename:
		if err := h.rename(string(payload)); err != nil {
			writeFrame(conn, frameRenameResp, []byte(err.Error()))
		} else {
			writeFrame(conn, frameRenameResp, nil)
		}
	}
	conn.Close()
}

func (h *hostSession) currentName() string {
	h.renameMu.Lock()
	defer h.renameMu.Unlock()
	return h.name
}

func (h *hostSession) rename(newName string) error {
	if err := validSessionName(newName); err != nil {
		return err
	}
	h.renameMu.Lock()
	defer h.renameMu.Unlock()
	if h.closing {
		return fmt.Errorf("session is shutting down")
	}
	oldName := h.name
	if newName == oldName {
		return nil
	}
	newMeta := h.meta
	newMeta.Name = newName
	newMeta.Named = true
	if err := withSocketDirLock(func() error {
		for _, path := range []string{sessionSocket(newName), sessionMetaFile(newName)} {
			if _, err := os.Lstat(path); err == nil {
				return fmt.Errorf("session %q already exists", newName)
			} else if !os.IsNotExist(err) {
				return fmt.Errorf("check session name %q: %w", newName, err)
			}
		}
		// The new metadata goes first: undoing a failed socket rename is then just
		// removing a file, and List never sees a socket without its metadata.
		if err := writeSessionMeta(newMeta); err != nil {
			return fmt.Errorf("write renamed session metadata: %w", err)
		}
		if err := os.Rename(sessionSocket(oldName), sessionSocket(newName)); err != nil {
			_ = os.Remove(sessionMetaFile(newName))
			return fmt.Errorf("rename session socket: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	h.name = newName
	h.meta = newMeta
	_ = os.Remove(sessionMetaFile(oldName))
	manifestRename(oldName, newName)
	moveSessionMarkers(oldName, newName)
	go h.changed()
	return nil
}

func moveSessionMarkers(oldName, newName string) {
	for _, paths := range [][2]string{
		{claudeUnreadPath(oldName), claudeUnreadPath(newName)},
		{claudeStatusPath(oldName), claudeStatusPath(newName)},
	} {
		oldPath, newPath := paths[0], paths[1]
		if _, err := os.Lstat(oldPath); err != nil {
			continue
		}
		if _, err := os.Lstat(newPath); err == nil {
			continue
		}
		_ = os.Rename(oldPath, newPath)
	}
}

// attach registers a client and streams the screen to it. It returns when the
// client disconnects or the session ends, or reports true when the session is
// handed to another server with the client still connected.
func (h *hostSession) attach(conn net.Conn, resize []byte, history bool) bool {
	conn.SetDeadline(time.Time{})
	cl := newHostClient(conn)
	h.mu.Lock()
	if cols, rows, ok := parseResize(resize); ok {
		h.resizeLocked(cols, rows)
	}
	return h.serveClient(cl, &frameReader{r: conn}, history)
}

// serveClient sends the client the screen, then everything after it, and
// reads its input. h.mu is held on entry and released.
func (h *hostSession) serveClient(cl *hostClient, fr *frameReader, history bool) bool {
	if h.frozen.Load() || h.termClosed || h.clients == nil { // too late: the client reconnects to the next server
		h.mu.Unlock()
		cl.close()
		return false
	}
	var first []byte
	if history {
		first = h.historySnapshotLocked()
	} else {
		first = h.snapshotLocked()
	}
	cl.send(hostFrame{typ: frameSnapshot, payload: first})
	h.clients[cl] = struct{}{}
	cl.reader = fr
	h.readers.Add(1)
	h.mu.Unlock()

	go cl.writeLoop()
	for {
		typ, payload, err := fr.next()
		if err != nil {
			if h.frozen.Load() && isTimeout(err) {
				cl.stopped.Store(true)
				h.readers.Done() // the bytes it has not used yet go with it
				return true
			}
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
		case frameKill:
			h.setReason("kill request from an attached client")
			h.kill()
		}
	}
	h.mu.Lock()
	delete(h.clients, cl)
	h.mu.Unlock()
	h.readers.Done()
	cl.close()
	return false
}

// frameReader reads frames and keeps the bytes of one it has not finished, so
// a connection handed to another server mid-frame loses nothing.
type frameReader struct {
	r   io.Reader
	buf []byte
	tmp [32 << 10]byte
}

func (f *frameReader) next() (byte, []byte, error) {
	for {
		if len(f.buf) >= 5 {
			n := binary.BigEndian.Uint32(f.buf[1:5])
			if n > maxFramePayload {
				return 0, nil, fmt.Errorf("frame too large: %d bytes", n)
			}
			if len(f.buf) >= 5+int(n) {
				typ := f.buf[0]
				payload := append([]byte(nil), f.buf[5:5+n]...)
				f.buf = f.buf[5+n:]
				if len(f.buf) == 0 {
					f.buf = f.buf[:0]
				}
				return typ, payload, nil
			}
		}
		n, err := f.r.Read(f.tmp[:])
		f.buf = append(f.buf, f.tmp[:n]...)
		if err != nil {
			return 0, nil, err
		}
	}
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
// two seconds. Once the command exits, runHost cleans up and returns.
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
	h.renameMu.Lock()
	name, meta := h.name, h.meta
	h.renameMu.Unlock()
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
	status := agentStatus(name, agent, meta.Created)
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
		if h.inFrozen {
			h.inBuf = data // goes with the session to the next server
			data = nil
		}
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
