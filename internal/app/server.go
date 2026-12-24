package app

// The lam server. One `lam server` per user and machine owns every session,
// as herdr's server does: each session's pty and emulator live in it, so a
// new session is a request to a running process, not a new one. Clients ask
// for everything on its one socket: the list comes from its memory, and an
// attach turns the connection into the session's stream.
//
// A newer lam takes the server over without restarting anything: it starts
// `lam server --takeover`, which asks the running server for its sessions.
// The old server finishes what it was asked, hands over every pty and its
// listening socket (SCM_RIGHTS) with each screen (handoff.go), and exits
// once the new server has them. The programs in the sessions never notice;
// attached windows attach again and get a fresh screen.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	handoffVersion   = 2
	handoffFDsPerMsg = 64 // as herdr: well under the kernel's limit per message
	handoffTimeout   = 30 * time.Second
	serverIdleExit   = time.Minute // a server with no sessions exits after this
)

func serverSocket() string { return filepath.Join(socketDir(), ".server.sock") }

// serverBuildHash is injected at build time from server-side Go sources so
// GUI-only rebuilds or updates with unchanged server code skip handoff.
var serverBuildHash = ""

// serverHello says which lam a server is, so a newer one can take over.
type serverHello struct {
	PID        int    `json:"pid"`
	Built      int64  `json:"built"` // modification time of its executable, unix nanoseconds
	Version    int    `json:"handoff"`
	Protocol   int    `json:"protocol"`              // protocolVersion; 0 from a lam from before it was said
	Home       string `json:"home,omitempty"`        // the home folder of its machine, for clients on another
	ServerHash string `json:"server_hash,omitempty"` // hash of server-side sources at build time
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

// serverPhase is where the server is in its life.
type serverPhase uint8

const (
	serverServing    serverPhase = iota
	serverHandingOff             // requests that change sessions are refused as busy
	serverHanded                 // a newer server has the sessions; this one exits
	serverStopping               // told to stop: it exits once its sessions have ended
)

type lamServer struct {
	mu        sync.Mutex
	phase     serverPhase
	answering int       // requests changing sessions being answered, which a handoff waits for
	answered  sync.Cond // signaled, with mu, when answering drops to zero
	ln        *net.UnixListener
	reports   *net.UnixListener // the report socket (report.go); nil when it could not be had
	built     int64
	sessions  map[*hostSession]struct{}
	starting  map[string]struct{} // names of sessions being created, which keep the server from exiting
	idle      *time.Timer
	awake     *keepAwake // shared by all sessions on this server
	done      chan struct{}
	exit      func(code int) // how a server that handed its sessions over goes

	watchMu  sync.Mutex
	watchers map[chan struct{}]struct{}
	watching int // clients watching, who keep the server from exiting (guarded by mu)
}

func newLamServer() *lamServer {
	s := &lamServer{
		sessions: map[*hostSession]struct{}{}, starting: map[string]struct{}{},
		awake: newKeepAwake(), done: make(chan struct{}), exit: os.Exit,
	}
	s.answered.L = &s.mu
	return s
}

// enter admits a request that changes sessions, unless a handoff is under
// way or the server is stopping: then it is refused as busy, and the client
// asks again. leave ends it.
func (s *lamServer) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase != serverServing {
		return false
	}
	s.answering++
	s.checkIdleLocked()
	return true
}

func (s *lamServer) leave() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answering--
	if s.answering == 0 {
		s.answered.Broadcast()
	}
	s.checkIdleLocked()
}

// runServer is the body of `lam server`.
func runServer(takeover bool) error {
	if err := ensurePrivateDir(socketDir()); err != nil {
		return err
	}
	s := newLamServer()
	defer s.awake.Release()
	defer manifestFlush() // what the sessions queued, before the process goes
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
		if errors.Is(err, errServerRunning) {
			return nil
		}
		if err != nil {
			return err
		}
		s.ln = ln
		removeStrayScreens()
	}
	logEvent("server %d started (takeover %v, %d sessions)", os.Getpid(), adopted, len(s.sessions))

	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for sig := range sigs {
			if sig == syscall.SIGHUP {
				continue // the server has no terminal to lose: a hangup is someone else's
			}
			s.stopAll(sig)
		}
	}()

	s.mu.Lock()
	s.checkIdleLocked()
	s.mu.Unlock()
	s.startReports()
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
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
		}
		now, err := os.Stat(serverSocket())
		if err != nil && os.IsNotExist(err) || err == nil && !os.SameFile(st, now) {
			logEvent("server %d: its socket is gone, stopping", os.Getpid())
			s.stopAll(syscall.SIGTERM)
			return
		}
	}
}

// errServerRunning is why a server does not start: another answers already.
var errServerRunning = errors.New("a lam server is running")

// claimServerSocket listens on the server socket, unless a server answers on
// it already. The socket directory is locked meanwhile, so two servers
// started at once cannot both remove the other's socket and run.
func claimServerSocket() (*net.UnixListener, error) {
	dir, err := os.Open(socketDir())
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	defer func() { _ = syscall.Flock(int(dir.Fd()), syscall.LOCK_UN) }()
	if _, err := localClient.hello(300 * time.Millisecond); err == nil {
		return nil, errServerRunning
	}
	os.Remove(serverSocket()) // stale socket from a server that died without cleaning up
	return net.ListenUnix("unix", &net.UnixAddr{Name: serverSocket(), Net: "unix"})
}

func (s *lamServer) acceptLoop() {
	var backoff time.Duration
	for {
		conn, err := s.ln.AcceptUnix()
		if err != nil {
			s.mu.Lock()
			phase := s.phase
			s.mu.Unlock()
			if phase == serverStopping || phase == serverHanded || errors.Is(err, net.ErrClosed) {
				return
			}
			if backoff == 0 {
				logEvent("server %d: accept: %v", os.Getpid(), err)
			}
			backoff = min(max(2*backoff, 10*time.Millisecond), time.Second)
			select {
			case <-s.done:
				return
			case <-time.After(backoff):
			}
			continue
		}
		if backoff != 0 {
			backoff = 0
			// A handoff can finish while the retry is asleep.
			s.mu.Lock()
			stopped := s.phase == serverStopping || s.phase == serverHanded
			s.mu.Unlock()
			if stopped {
				conn.Close()
				return
			}
		}
		go s.handle(conn)
	}
}

// readRequest reads a request. One with a file's text gets longer to come
// over a slow link.
func readRequest(conn net.Conn) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return 0, nil, err
	}
	if req := request(hdr[0]); req == reqWriteFile || req == reqRunTool {
		_ = conn.SetDeadline(time.Now().Add(fileTimeout))
	}
	return readRawFrame(io.MultiReader(bytes.NewReader(hdr[:]), conn))
}

func (s *lamServer) handle(conn *net.UnixConn) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	typ, payload, err := readRequest(conn)
	if err != nil {
		conn.Close()
		return
	}
	switch req := request(typ); req {
	case reqAttach:
		s.attach(conn, payload)
	case reqHandoff:
		_ = conn.SetDeadline(time.Time{})
		s.handOff(conn)
	case reqWatch:
		_ = conn.SetDeadline(time.Time{})
		var r watchRequest
		_ = json.Unmarshal(payload, &r) // an older client sends nothing
		s.watch(conn, r)
	case reqStartTool:
		s.tool(conn, payload)
	case reqHello, reqCreate, reqList, reqKill, reqRename, reqHistory, reqFollowHistory, reqSend, reqStatus, reqClearUnread,
		reqResolveDir, reqCompleteDir, reqLaunchers, reqRestorable, reqRestore, reqDiscardRestorable,
		reqLayouts, reqSetLayouts, reqStatPath, reqListDir, reqReadFile, reqWriteFile, reqFindTools, reqRunTool:
		s.respond(conn, req, payload)
	}
	conn.Close()
}

// respond answers a request that is answered once. One that changes
// sessions is done and answered before a handoff begins, or refused as busy.
func (s *lamServer) respond(conn *net.UnixConn, req request, payload []byte) {
	if req.changesSessions() {
		if !s.enter() {
			_ = writeFrame(conn, answerBusy, nil)
			return
		}
		defer s.leave()
	}
	resp, err := s.answer(req, payload)
	if req == reqRestore {
		// The initial deadline bounded the request read. Start the reply's
		// budget after all the sessions have been restored.
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	}
	if req == reqReadFile || req == reqRunTool {
		_ = conn.SetWriteDeadline(time.Now().Add(fileTimeout)) // a slow link
	}
	switch {
	case errors.Is(err, errNoSession):
		_ = writeFrame(conn, answerNoSession, nil)
	case err != nil:
		_ = writeFrame(conn, answerFailed, []byte(err.Error()))
	default:
		_ = writeFrame(conn, answerOK, resp)
	}
}

// answer serves a request that is answered once.
func (s *lamServer) answer(req request, payload []byte) ([]byte, error) {
	switch req {
	case reqHello:
		home, _ := os.UserHomeDir()
		return json.Marshal(serverHello{PID: os.Getpid(), Built: s.built, Version: servedHandoffVersion(), Protocol: protocolVersion, Home: home, ServerHash: serverBuildHash})
	case reqCreate:
		var r createRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		return nil, s.create(r)
	case reqList:
		return json.Marshal(s.list())
	case reqRename:
		var r renameRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		err := s.rename(r.Name, r.NewName)
		manifestFlush() // answered once the restore list has the new name, with no lock held
		if err == nil {
			renameInLayouts(r.Name, r.NewName) // a split keeps the session
		}
		return nil, err
	case reqSend:
		var r sendRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		h := s.find(r.Name)
		if h == nil {
			return nil, errNoSession
		}
		h.noteInput()
		return nil, h.writeInput([]byte(r.Text))
	case reqKill, reqHistory, reqStatus, reqClearUnread:
		h := s.find(string(payload))
		if h == nil {
			return nil, errNoSession
		}
		return h.answer(req)
	case reqFollowHistory:
		return s.followHistory(payload)
	case reqLayouts:
		return json.Marshal(readLayoutsFile())
	case reqSetLayouts:
		var ls []*savedPane
		if err := json.Unmarshal(payload, &ls); err != nil {
			return nil, err
		}
		if err := writeLayoutsFile(ls); err != nil {
			return nil, err
		}
		s.notify() // the other windows on this machine's sessions show them
		return nil, nil
	case reqResolveDir, reqCompleteDir, reqLaunchers, reqRestorable, reqRestore, reqDiscardRestorable:
		return answerAboutMachine(req, payload)
	case reqStatPath, reqListDir, reqReadFile, reqWriteFile, reqFindTools, reqRunTool:
		return answerAboutFiles(req, payload)
	case reqAttach, reqHandoff, reqWatch, reqStartTool:
	}
	return nil, fmt.Errorf("request %d is not answered once", req)
}

func (s *lamServer) followHistory(payload []byte) ([]byte, error) {
	var r historyRequest
	if err := json.Unmarshal(payload, &r); err != nil {
		return nil, err
	}
	h := s.find(r.Name)
	if h == nil {
		return nil, errNoSession
	}
	return h.followHistory(r.Version), nil
}

// answerAboutMachine serves what a client on another machine asks about this
// one: its folders, its agents and its sessions to restore.
func answerAboutMachine(req request, payload []byte) ([]byte, error) {
	switch req {
	case reqResolveDir, reqCompleteDir:
		var r dirRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		if req == reqResolveDir {
			dir, err := resolveSessionDir(r.Input, r.Base)
			return []byte(dir), err
		}
		dirs, err := completeSessionDirs(r.Input, r.Base)
		if err != nil {
			return nil, err
		}
		return json.Marshal(dirs)
	case reqLaunchers:
		return json.Marshal(installedLaunchers())
	case reqRestorable:
		return json.Marshal(restorableSessions())
	case reqRestore, reqDiscardRestorable:
		var names []string
		if err := json.Unmarshal(payload, &names); err != nil {
			return nil, err
		}
		if req == reqDiscardRestorable {
			manifestForget(names...)
			return nil, nil
		}
		restored, failures := restoreNamed(names)
		return json.Marshal(restoreResult{Restored: restored, Failures: failures})
	case reqHello, reqCreate, reqList, reqKill, reqRename, reqHistory, reqFollowHistory, reqSend, reqStatus, reqClearUnread,
		reqAttach, reqHandoff, reqWatch, reqLayouts, reqSetLayouts, reqStatPath, reqListDir, reqReadFile, reqWriteFile, reqFindTools, reqRunTool, reqStartTool:
	}
	return nil, fmt.Errorf("request %d is not about the machine", req)
}

// attach makes conn the stream of the session it names, until the client
// goes, the session ends or it is handed to another server.
func (s *lamServer) attach(conn *net.UnixConn, payload []byte) {
	var r attachRequest
	if err := json.Unmarshal(payload, &r); err != nil {
		_ = writeFrame(conn, answerFailed, []byte(err.Error()))
		return
	}
	if !s.enter() {
		_ = writeFrame(conn, answerBusy, nil)
		return
	}
	h := s.find(r.Name)
	var cl *hostClient
	switch {
	case h == nil || h.currentState() == hostEnding:
		_ = writeFrame(conn, answerNoSession, nil)
	case writeFrame(conn, answerOK, nil) == nil:
		cl = h.register(conn, r)
	}
	s.leave()
	if cl != nil {
		h.serve(cl)
	}
}

// find is the session of that name, or nil.
func (s *lamServer) find(name string) *hostSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findLocked(name)
}

func (s *lamServer) findLocked(name string) *hostSession {
	for h := range s.sessions {
		if h.currentName() == name {
			return h
		}
	}
	return nil
}

// list is every live session as clients show it.
func (s *lamServer) list() []sessionInfo {
	s.mu.Lock()
	hosts := make([]*hostSession, 0, len(s.sessions))
	for h := range s.sessions {
		if h.currentState() != hostEnding {
			hosts = append(hosts, h)
		}
	}
	s.mu.Unlock()
	out := make([]sessionInfo, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, h.info())
	}
	return out
}

// nameTakenLocked reports whether a session has, or is about to have, name.
func (s *lamServer) nameTakenLocked(name string) bool {
	_, starting := s.starting[name]
	return starting || s.findLocked(name) != nil
}

// create starts a session. One asked for from another machine comes with no
// environment and maybe no folder: it gets the server's, and the home folder.
func (s *lamServer) create(req createRequest) error {
	if err := validSessionName(req.Name); err != nil {
		return err
	}
	if req.CWD == "" {
		req.CWD, _ = os.UserHomeDir()
	}
	if st, err := os.Stat(req.CWD); err != nil || !st.IsDir() {
		return fmt.Errorf("directory %q does not exist", req.CWD)
	}
	s.mu.Lock()
	if s.nameTakenLocked(req.Name) {
		s.mu.Unlock()
		return fmt.Errorf("session %q already exists", req.Name)
	}
	s.starting[req.Name] = struct{}{}
	s.mu.Unlock()
	h, err := startHostSession(req)
	s.mu.Lock()
	delete(s.starting, req.Name)
	if err == nil {
		s.addLocked(h)
	}
	s.checkIdleLocked()
	s.mu.Unlock()
	return err
}

// rename gives a session another name, one no other session has. Names are
// changed under the server's lock, so a request never finds two sessions
// of one name, or none for a moment.
func (s *lamServer) rename(name, newName string) error {
	if err := validSessionName(newName); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.findLocked(name)
	if h == nil {
		return errNoSession
	}
	if newName != name && s.nameTakenLocked(newName) {
		return fmt.Errorf("session %q already exists", newName)
	}
	return h.rename(newName)
}

// addLocked serves h until it ends.
func (s *lamServer) addLocked(h *hostSession) {
	s.sessions[h] = struct{}{}
	h.awake = s.awake
	notify := s.notify
	h.onChange.Store(&notify)
	h.startLoops()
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

// stateEvent is the payload of an event that brings the state, or nil, for
// the client to ask, while the server hands its sessions over or stops: what
// it knows is then no longer the whole of it.
func (s *lamServer) stateEvent() []byte {
	// The manifest is read first: a session restored in between is then in
	// one list or the other, not dropped from its split as ended.
	saved := readManifest()
	st := pushedState{Sessions: s.list(), Layouts: readLayoutsFile()}
	st.Restorable = restorableOf(saved, st.Sessions)
	s.mu.Lock()
	serving := s.phase == serverServing
	s.mu.Unlock()
	if !serving {
		return nil
	}
	data, err := json.Marshal(st)
	if err != nil {
		return nil
	}
	return appendZipped(nil, data)
}

// watch keeps conn until the client goes, sending an event after each
// change, with the state when it asks for it. The first event says the watch is set up. While a client watches,
// the server stays: a window connected to this machine from another has its
// sessions to show, or none, rather than a server that went away.
func (s *lamServer) watch(conn *net.UnixConn, r watchRequest) {
	s.mu.Lock()
	s.watching++
	s.checkIdleLocked()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.watching--
		s.checkIdleLocked()
		s.mu.Unlock()
	}()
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
	event := func() error {
		var state []byte
		if r.Push {
			state = s.stateEvent()
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return writeFrame(conn, answerEvent, state)
	}
	if event() != nil {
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
		if event() != nil {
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
func (w *sessionWatch) sleep(timer *time.Timer, d time.Duration) bool {
	timer.Reset(d)
	select {
	case <-w.done:
		return false
	case <-timer.C:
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
	timer := time.NewTimer(time.Second)
	timer.Stop()
	defer timer.Stop()
	for {
		_ = localClient.watch(w.done, func(pid int, _ *pushedState) {
			w.pid.Store(int64(pid))
			w.signal()
		})
		if w.pid.Swap(0) != 0 {
			w.signal() // look again: the sessions may have moved on
			if !w.sleep(timer, 100*time.Millisecond) {
				return
			}
			continue
		}
		if !w.sleep(timer, 2*time.Second) {
			return
		}
	}
}

// listEvery is how often a client watching w still lists the sessions of
// this machine: rarely while the server tells it what changed, every second
// while there is no server to watch.
func (w *sessionWatch) listEvery() time.Duration {
	if w.pid.Load() == 0 {
		return time.Second
	}
	return 30 * time.Second
}

// checkIdleLocked arms the exit of a server left with no sessions, or exits
// one that was told to stop once its last session ended.
func (s *lamServer) checkIdleLocked() {
	if len(s.sessions) > 0 || len(s.starting) > 0 || s.answering > 0 || s.phase == serverHandingOff {
		if s.idle != nil {
			s.idle.Stop()
			s.idle = nil
		}
		return
	}
	if s.phase == serverStopping {
		s.exitLocked()
		return
	}
	if s.watching > 0 {
		if s.idle != nil {
			s.idle.Stop()
			s.idle = nil
		}
		return
	}
	if s.idle == nil {
		s.idle = time.AfterFunc(serverIdle(), func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.idle = nil
			if len(s.sessions) == 0 && len(s.starting) == 0 && s.answering == 0 && s.watching == 0 && s.phase == serverServing {
				s.phase = serverStopping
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
	if s.phase == serverHanded {
		return
	}
	select {
	case <-s.done:
		return
	default:
	}
	_ = s.ln.Close() // removes the socket file
	if s.reports != nil {
		_ = s.reports.Close()
	}
	logEvent("server %d exited", os.Getpid())
	close(s.done)
}

// stopAll ends every session because the server was told to stop (logout,
// shutdown): they stay in the restore list, as with a host of their own.
func (s *lamServer) stopAll(sig os.Signal) {
	s.mu.Lock()
	if s.phase == serverHanded {
		s.mu.Unlock()
		return
	}
	s.phase = serverStopping
	list := make([]*hostSession, 0, len(s.sessions))
	for h := range s.sessions {
		if h.currentState() != hostHanded {
			list = append(list, h)
		}
	}
	s.checkIdleLocked()
	s.mu.Unlock()
	for _, h := range list {
		h.stopBySignal(sig)
	}
}

// --- Clients ---

// noServer reports whether err means no server listens on the socket.
func noServer(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// startServerProcess starts `lam server` detached, so it outlives lam, and
// returns a channel that receives its exit error if it exits while we run.
func startServerProcess(args ...string) (<-chan error, error) {
	self, err := serverBinary()
	if err != nil {
		return nil, err
	}
	p, err := spawnDetached(self, append([]string{self, "server"}, args...))
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		st, err := p.Wait()
		if err == nil && !st.Success() {
			err = fmt.Errorf("exited: %s", st)
		}
		done <- err
	}() // reap it if it exits while we run; it does not depend on us
	return done, nil
}

// ensureServer makes sure a server runs, and that it is not older than this
// lam: an older one is taken over first. One this lam cannot talk to, and
// cannot take over, is a staleServerError.
func ensureServer() error {
	hello, err := localClient.hello(300 * time.Millisecond)
	if err != nil {
		if _, err := startServerProcess(); err != nil {
			return err
		}
		wait := 2 * time.Millisecond
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if hello, err = localClient.hello(200 * time.Millisecond); err == nil {
				break
			}
			time.Sleep(wait)
			wait = min(wait*2, 50*time.Millisecond)
		}
		if err != nil {
			return fmt.Errorf("the lam server did not start: %w", err)
		}
	}
	return upgradedServer(hello)
}

// upgradedServer takes the server that said hello over if it is older than
// this lam, and reports a staleServerError if the one serving then speaks
// another protocol.
func upgradedServer(hello serverHello) error {
	if serverOutdated(hello) {
		if err := upgradeServer(hello); err != nil {
			logEvent("server upgrade: %v", err) // the running server still works
		} else if now, err := localClient.hello(time.Second); err == nil {
			hello = now
		}
	}
	if hello.Protocol != protocolVersion {
		return &staleServerError{PID: hello.PID}
	}
	return nil
}

// serverOlder reports whether hello is from a lam built before this one.
func serverOlder(hello serverHello) bool {
	if serverBuildHash != "" && hello.ServerHash != "" && serverBuildHash == hello.ServerHash {
		return false
	}
	self, err := selfBinary()
	if err != nil {
		return false
	}
	built := binaryBuilt(self)
	return built != 0 && hello.Built != 0 && built > hello.Built
}

// serverOutdated reports whether hello is from a lam older than this one
// that can hand its sessions over to it.
func serverOutdated(hello serverHello) bool {
	return handoffSupported && hello.Version == handoffVersion && serverOlder(hello)
}

// upgradeServer has this lam take the running server over, and waits until
// it has.
func upgradeServer(old serverHello) error {
	if old.Version != handoffVersion {
		return fmt.Errorf("the running server cannot hand its sessions over (version %d)", old.Version)
	}
	done, err := startServerProcess("--takeover")
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(handoffTimeout + 5*time.Second); time.Now().Before(deadline); {
		if hello, err := localClient.hello(200 * time.Millisecond); err == nil && hello.PID != old.PID {
			return nil
		}
		select {
		case err := <-done:
			if hello, herr := localClient.hello(200 * time.Millisecond); herr == nil && hello.PID != old.PID {
				return nil
			}
			if err != nil {
				return fmt.Errorf("the new server exited before taking over: %w", err)
			}
			return errors.New("the new server exited before taking over")
		case <-time.After(20 * time.Millisecond):
		}
	}
	return errors.New("the new server did not take over")
}

// upgradeServerIfOlder takes a running server over if it is older than this
// lam. It starts none. It reports a staleServerError when the server running
// then speaks another protocol.
func upgradeServerIfOlder() error {
	if hello, err := localClient.hello(300 * time.Millisecond); err == nil {
		return upgradedServer(hello)
	}
	return nil
}

// serverCreate asks the server for a session, starting the server if none
// runs. errNoServer means none could be started.
var errNoServer = errors.New("no lam server")

func serverCreate(name, cwd, command string) error {
	return serverCreateNamed(name, cwd, command, false)
}

func serverCreateNamed(name, cwd, command string, named bool) error {
	return serverCreateReq(createRequest{Name: name, CWD: cwd, Command: command, Named: named})
}

// serverCreateReq asks for the session r describes, with this process's
// environment.
func serverCreateReq(r createRequest) error {
	if err := validSessionName(r.Name); err != nil {
		return err
	}
	if r.CWD == "" {
		r.CWD, _ = startDirectory() // the server's own folder is not this lam's
	}
	r.Env = os.Environ()
	req, _ := json.Marshal(r)
	var lastErr error
	for range 50 {
		err := ensureServer()
		if err != nil && !serverStale(err) {
			return fmt.Errorf("%w: %w", errNoServer, err)
		}
		if err == nil {
			_, err = localClient.ask(reqCreate, req, time.Second)
		}
		var refusal serverRefusal
		if err == nil || errors.As(err, &refusal) || serverStale(err) {
			return err // a stale server runs: it must be restarted
		}
		// Gone between the hello and the request, or on its way out: ask again.
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("%w: %w", errNoServer, lastErr)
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
