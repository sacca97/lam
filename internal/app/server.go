package app

// The lam server. One `lam server` per user and machine owns every session,
// as herdr's server does: each session's pty, emulator and socket live in it,
// so a new session is a request to a running process, not a new one. Clients
// still talk to a session on its own socket, with the same frames as before,
// so sessions started by an older lam (one `lam host` process each) keep
// working beside it until they end.
//
// A newer lam takes the server over without restarting anything: it starts
// `lam server --takeover`, which asks the running server for its sessions.
// The old server stops reading, hands over every pty, listening socket and
// attached connection (SCM_RIGHTS), with each screen and what it had not
// passed on yet, and exits once the new server has them. The programs in the
// sessions never notice; attached windows get a fresh screen.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Frames on the server socket. One request per connection, like a session's.
const (
	frameServerHello     byte = 20 // -> server; answered with frameServerHelloResp
	frameServerHelloResp byte = 21 // JSON serverHello
	frameServerCreate    byte = 22 // JSON serverCreateRequest
	frameServerCreateRes byte = 23 // empty on success, error text on failure
	frameServerHandoff   byte = 24 // a new server asks for the sessions
	frameServerState     byte = 25 // JSON handoffState, followed by its descriptors
	frameServerAck       byte = 26 // the new server has the sessions: empty, or why not
	frameServerWatch     byte = 27 // -> server: keep this connection, and say when sessions change
	frameServerEvent     byte = 28 // something clients show changed: list the sessions again
)

const (
	handoffVersion   = 1
	handoffFDsPerMsg = 64 // as herdr: well under the kernel's limit per message
	handoffTimeout   = 30 * time.Second
	serverIdleExit   = time.Minute // a server with no sessions exits after this
	errServerBusy    = "lam server is busy, try again"
)

func serverSocket() string { return filepath.Join(socketDir(), ".server.sock") }

// serverHello says which lam a server is, so a newer one can take over.
type serverHello struct {
	PID     int   `json:"pid"`
	Built   int64 `json:"built"` // modification time of its executable, unix nanoseconds
	Version int   `json:"handoff"`
}

type serverCreateRequest struct {
	Name    string   `json:"name"`
	CWD     string   `json:"cwd"`
	Command string   `json:"command"`
	Env     []string `json:"env"`
}

// binaryBuilt is when the lam at path was built (installed), for telling an
// older server from a newer one.
func binaryBuilt(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.ModTime().UnixNano()
}

type lamServer struct {
	mu       sync.Mutex
	ln       *net.UnixListener
	built    int64
	sessions map[*hostSession]struct{}
	starting int  // sessions being created, which keep the server from exiting
	handing  bool // a handoff is under way: no new sessions
	stopping bool
	idle     *time.Timer
	done     chan struct{}

	watchMu  sync.Mutex
	watchers map[chan struct{}]struct{}
}

// runServer is the body of `lam server`.
func runServer(takeover bool) error {
	if err := ensurePrivateDir(socketDir()); err != nil {
		return err
	}
	s := &lamServer{sessions: map[*hostSession]struct{}{}, done: make(chan struct{})}
	if self, err := selfBinary(); err == nil {
		s.built = binaryBuilt(self)
	}
	_ = os.Chdir("/") // a session's folder is its own; the server holds none busy

	adopted := false
	if takeover {
		ok, err := s.takeOver()
		if err != nil {
			logEvent("server takeover failed: %v", err)
			return err
		}
		adopted = ok
	}
	if !adopted {
		ln, err := claimServerSocket()
		if err != nil {
			return err
		}
		if ln == nil {
			return nil // one is running already
		}
		s.ln = ln
	}
	logEvent("server %d started (takeover %v, %d sessions)", os.Getpid(), adopted, len(s.sessions))

	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for sig := range sigs {
			if sig == syscall.SIGHUP {
				continue // see runHost: no terminal to lose
			}
			s.stopAll(sig)
		}
	}()

	s.mu.Lock()
	s.checkIdleLocked()
	s.mu.Unlock()
	go s.acceptLoop()
	go s.watchSocket()
	<-s.done
	return nil
}

// watchSocket stops the server when its socket is removed (its directory
// deleted at logout, or by hand): nothing can reach its sessions any more.
// They stay in the restore list.
func (s *lamServer) watchSocket() {
	st, err := os.Stat(serverSocket())
	if err != nil {
		return
	}
	for {
		select {
		case <-s.done:
			return
		case <-time.After(2 * time.Second):
		}
		now, err := os.Stat(serverSocket())
		if err != nil && os.IsNotExist(err) || err == nil && !os.SameFile(st, now) {
			logEvent("server %d: its socket is gone, stopping", os.Getpid())
			s.stopAll(syscall.SIGTERM)
			return
		}
	}
}

// claimServerSocket listens on the server socket, unless a server answers on
// it already (nil, nil). The socket directory is locked as for a session.
func claimServerSocket() (*net.UnixListener, error) {
	dir, err := os.Open(socketDir())
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	defer syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
	if _, err := askServerHello(300 * time.Millisecond); err == nil {
		return nil, nil
	}
	os.Remove(serverSocket())
	ln, err := net.Listen("unix", serverSocket())
	if err != nil {
		return nil, err
	}
	return ln.(*net.UnixListener), nil
}

func (s *lamServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			s.mu.Lock()
			stopping := s.stopping
			s.mu.Unlock()
			if stopping || !isTimeout(err) && !errors.Is(err, syscall.ECONNABORTED) {
				return
			}
			continue
		}
		go s.handle(conn.(*net.UnixConn))
	}
}

func (s *lamServer) handle(conn *net.UnixConn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	typ, payload, err := readFrame(conn)
	if err != nil {
		return
	}
	switch typ {
	case frameServerHello:
		data, _ := json.Marshal(serverHello{PID: os.Getpid(), Built: s.built, Version: servedHandoffVersion()})
		_ = writeFrame(conn, frameServerHelloResp, data)
	case frameServerCreate:
		var req serverCreateRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = writeFrame(conn, frameServerCreateRes, []byte(err.Error()))
			return
		}
		msg := ""
		if err := s.create(req); err != nil {
			msg = err.Error()
		}
		_ = writeFrame(conn, frameServerCreateRes, []byte(msg))
	case frameServerHandoff:
		_ = conn.SetDeadline(time.Time{})
		s.handOff(conn)
	case frameServerWatch:
		_ = conn.SetDeadline(time.Time{})
		s.watch(conn)
	}
}

func (s *lamServer) create(req serverCreateRequest) error {
	s.mu.Lock()
	if s.stopping || s.handing {
		s.mu.Unlock()
		return errors.New(errServerBusy)
	}
	s.starting++
	s.mu.Unlock()
	h, err := startHostSession(req.Name, req.CWD, req.Command, req.Env)
	s.mu.Lock()
	s.starting--
	if err == nil {
		s.addLocked(h)
	}
	s.checkIdleLocked()
	s.mu.Unlock()
	return err
}

// addLocked serves h until it ends.
func (s *lamServer) addLocked(h *hostSession) {
	s.sessions[h] = struct{}{}
	notify := s.notify
	h.onChange.Store(&notify)
	go s.notify()
	go func() {
		h.run()
		s.mu.Lock()
		delete(s.sessions, h)
		s.checkIdleLocked()
		s.mu.Unlock()
		s.notify()
	}()
}

// watchCoalesce gathers changes that come together (a session and its
// neighbours, a burst of state changes) into one event.
const watchCoalesce = 15 * time.Millisecond

// notify tells every watching client that something changed.
func (s *lamServer) notify() {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default: // one is pending already
		}
	}
}

// watch keeps conn until the client goes, sending an event after each
// change. The first event says the watch is set up.
func (s *lamServer) watch(conn *net.UnixConn) {
	ch := make(chan struct{}, 1)
	s.watchMu.Lock()
	if s.watchers == nil {
		s.watchers = map[chan struct{}]struct{}{}
	}
	s.watchers[ch] = struct{}{}
	s.watchMu.Unlock()
	defer func() {
		s.watchMu.Lock()
		delete(s.watchers, ch)
		s.watchMu.Unlock()
	}()
	gone := make(chan struct{})
	go func() { // the client sends nothing; a read ends when it goes
		var b [1]byte
		_, _ = conn.Read(b[:])
		close(gone)
	}()
	if writeFrame(conn, frameServerEvent, nil) != nil {
		return
	}
	for {
		select {
		case <-ch:
		case <-gone:
			return
		case <-s.done:
			return
		}
		time.Sleep(watchCoalesce)
		select {
		case <-ch:
		default:
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if writeFrame(conn, frameServerEvent, nil) != nil {
			return
		}
	}
}

// sessionWatch is a client's watch on this machine's server: events gets a
// signal whenever its sessions change, and pid is the server watched, zero
// while there is none.
type sessionWatch struct {
	events chan struct{}
	pid    atomic.Int64
	done   <-chan struct{}
}

// sleep waits d, or reports false once the watch is done.
func (w *sessionWatch) sleep(d time.Duration) bool {
	select {
	case <-w.done:
		return false
	case <-time.After(d):
		return true
	}
}

func newSessionWatch() *sessionWatch { return newSessionWatchUntil(nil) }

// newSessionWatchUntil watches until done is closed (never, when nil).
func newSessionWatchUntil(done <-chan struct{}) *sessionWatch {
	w := &sessionWatch{events: make(chan struct{}, 1), done: done}
	go w.run()
	return w
}

func (w *sessionWatch) signal() {
	select {
	case w.events <- struct{}{}:
	default:
	}
}

// run watches for as long as the process runs. Without a server it tries
// again every two seconds; after losing one (an upgrade hands over to the
// next) at once.
func (w *sessionWatch) run() {
	for {
		hello, err := askServerHello(time.Second)
		var conn net.Conn
		if err == nil {
			conn, err = net.DialTimeout("unix", serverSocket(), time.Second)
		}
		if err == nil && writeFrame(conn, frameServerWatch, nil) == nil {
			stop := make(chan struct{})
			go func() { // a finished watch closes the connection to end the read
				select {
				case <-w.done:
					conn.Close()
				case <-stop:
				}
			}()
			for {
				typ, _, err := readFrame(conn)
				if err != nil || typ != frameServerEvent {
					break
				}
				w.pid.Store(int64(hello.PID))
				w.signal()
			}
			close(stop)
		}
		if conn != nil {
			conn.Close()
		}
		if w.pid.Swap(0) != 0 {
			w.signal() // look again: the sessions may have moved on
			if !w.sleep(100 * time.Millisecond) {
				return
			}
			continue
		}
		if !w.sleep(2 * time.Second) {
			return
		}
	}
}

// listEvery is how often a client watching w still lists the sessions of
// this machine: rarely while the server tells it what changed, every second
// while some session is not in the server (started by an older lam), or
// there is no server to watch.
func (w *sessionWatch) listEvery(sessions []sessionInfo) time.Duration {
	pid := int(w.pid.Load())
	if pid == 0 {
		return time.Second
	}
	for _, s := range sessions {
		if s.Host == "" && s.HostPID != 0 && s.HostPID != pid {
			return time.Second
		}
	}
	return 30 * time.Second
}

// checkIdleLocked arms the exit of a server left with no sessions, or exits
// one that was told to stop once its last session ended.
func (s *lamServer) checkIdleLocked() {
	if len(s.sessions) > 0 || s.starting > 0 || s.handing {
		if s.idle != nil {
			s.idle.Stop()
			s.idle = nil
		}
		return
	}
	if s.stopping {
		s.exitLocked()
		return
	}
	if s.idle == nil {
		s.idle = time.AfterFunc(serverIdle(), func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.idle = nil
			if len(s.sessions) == 0 && s.starting == 0 && !s.handing && !s.stopping {
				s.stopping = true
				s.exitLocked()
			}
		})
	}
}

func serverIdle() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("LAM_SERVER_IDLE")); err == nil {
		return d
	}
	return serverIdleExit
}

// exitLocked closes the server socket, so the next client starts a new
// server, and ends runServer.
func (s *lamServer) exitLocked() {
	select {
	case <-s.done:
		return
	default:
	}
	_ = s.ln.Close() // removes the socket file
	logEvent("server %d exited", os.Getpid())
	close(s.done)
}

// stopAll ends every session because the server was told to stop (logout,
// shutdown): they stay in the restore list, as with a host of their own.
func (s *lamServer) stopAll(sig os.Signal) {
	s.mu.Lock()
	s.stopping = true
	list := make([]*hostSession, 0, len(s.sessions))
	for h := range s.sessions {
		list = append(list, h)
	}
	s.checkIdleLocked()
	s.mu.Unlock()
	for _, h := range list {
		h.stopBySignal(sig)
	}
}

// --- Clients ---

func askServer(typ byte, payload []byte, want byte, timeout time.Duration) ([]byte, error) {
	conn, err := net.DialTimeout("unix", serverSocket(), timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(max(timeout, 10*time.Second)))
	if err := writeFrame(conn, typ, payload); err != nil {
		return nil, err
	}
	rt, resp, err := readFrame(conn)
	if err != nil {
		return nil, err
	}
	if rt != want {
		return nil, fmt.Errorf("unexpected frame %d from the lam server", rt)
	}
	return resp, nil
}

func askServerHello(timeout time.Duration) (serverHello, error) {
	var hello serverHello
	resp, err := askServer(frameServerHello, nil, frameServerHelloResp, timeout)
	if err == nil {
		err = json.Unmarshal(resp, &hello)
	}
	return hello, err
}

// startServerProcess starts `lam server` detached, so it outlives lam.
func startServerProcess(args ...string) (*exec.Cmd, error) {
	self, err := selfBinary()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(self, append([]string{"server"}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go cmd.Wait() // reap it if it exits while we run; it does not depend on us
	return cmd, nil
}

// ensureServer makes sure a server runs, and that it is not older than this
// lam: an older one is taken over first.
func ensureServer() error {
	hello, err := askServerHello(300 * time.Millisecond)
	if err != nil {
		if _, err := startServerProcess(); err != nil {
			return err
		}
		wait := 2 * time.Millisecond
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if hello, err = askServerHello(200 * time.Millisecond); err == nil {
				break
			}
			time.Sleep(wait)
			wait = min(wait*2, 50*time.Millisecond)
		}
		if err != nil {
			return fmt.Errorf("the lam server did not start: %w", err)
		}
	}
	if serverOutdated(hello) {
		if err := upgradeServer(hello); err != nil {
			logEvent("server upgrade: %v", err) // the running server still works
		}
	}
	return nil
}

// serverOutdated reports whether hello is from a lam older than this one.
func serverOutdated(hello serverHello) bool {
	self, err := selfBinary()
	if err != nil {
		return false
	}
	built := binaryBuilt(self)
	return handoffSupported && hello.Version == handoffVersion && built != 0 && hello.Built != 0 && built > hello.Built
}

// upgradeServer has this lam take the running server over, and waits until
// it has.
func upgradeServer(old serverHello) error {
	if old.Version != handoffVersion {
		return fmt.Errorf("the running server cannot hand its sessions over (version %d)", old.Version)
	}
	if _, err := startServerProcess("--takeover"); err != nil {
		return err
	}
	for deadline := time.Now().Add(handoffTimeout + 5*time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if hello, err := askServerHello(200 * time.Millisecond); err == nil && hello.PID != old.PID {
			return nil
		}
	}
	return errors.New("the new server did not take over")
}

// upgradeServerIfOlder takes a running server over if it is older than this
// lam. It starts none.
func upgradeServerIfOlder() {
	hello, err := askServerHello(300 * time.Millisecond)
	if err == nil && serverOutdated(hello) {
		if err := upgradeServer(hello); err != nil {
			logEvent("server upgrade: %v", err)
		}
	}
}

// serverCreate asks the server for a session. errNoServer means none could
// be started, and the caller may host the session itself.
var errNoServer = errors.New("no lam server")

func serverCreate(name, cwd, command string) error {
	req, _ := json.Marshal(serverCreateRequest{Name: name, CWD: cwd, Command: command, Env: os.Environ()})
	var lastErr error
	for attempt := 0; attempt < 50; attempt++ {
		if err := ensureServer(); err != nil {
			return fmt.Errorf("%w: %v", errNoServer, err)
		}
		resp, err := askServer(frameServerCreate, req, frameServerCreateRes, time.Second)
		if err == nil && len(resp) == 0 {
			return nil
		}
		if err == nil && string(resp) != errServerBusy {
			return errors.New(string(resp))
		}
		// Busy (a handoff, or a server on its way out) or gone between the
		// hello and the request: ask again.
		lastErr = err
		if err == nil {
			lastErr = errors.New(string(resp))
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("%w: %v", errNoServer, lastErr)
}

// dupFD duplicates the descriptor behind c without touching its mode, for
// sending it to another process.
func dupFD(c syscall.Conn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	nfd := -1
	var derr error
	if err := raw.Control(func(fd uintptr) {
		nfd, derr = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return -1, err
	}
	return nfd, derr
}
