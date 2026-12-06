package app

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// A server in this process for a handoff test: it serves the test's own
// socket folder, and when it hands its sessions over it stays, quiet,
// rather than exiting.
func testServer(t *testing.T, built int64) *lamServer {
	t.Helper()
	s := newLamServer()
	s.built = built
	s.exit = func(int) {}
	t.Cleanup(func() {
		s.mu.Lock()
		s.phase = serverStopping
		if s.ln != nil {
			s.exitLocked()
		}
		s.mu.Unlock()
	})
	return s
}

// oldTestServer claims a fresh socket folder and serves it.
func oldTestServer(t *testing.T) *lamServer {
	t.Helper()
	if !handoffSupported {
		t.Skip("no handoff on this system")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	if err := ensurePrivateDir(socketDir()); err != nil {
		t.Fatal(err)
	}
	s := testServer(t, 0) // built 0: no lam takes it over by itself
	ln, err := claimServerSocket()
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	s.ln = ln
	go s.acceptLoop()
	return s
}

// takeOverInProcess has a newer server in this process take old's
// sessions, as `lam server --takeover` does.
func takeOverInProcess(t *testing.T, old *lamServer) *lamServer {
	t.Helper()
	s := testServer(t, old.built+1)
	if ok, err := s.takeOver(); !ok || err != nil {
		t.Fatalf("takeover: %v %v", ok, err)
	}
	go s.acceptLoop()
	return s
}

func (s *lamServer) currentPhase() serverPhase {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase
}

// startHandoff asks old for its sessions, as a new server does, and returns
// once old is handing them over.
func startHandoff(t *testing.T, old *lamServer) *net.UnixConn {
	t.Helper()
	c, err := net.Dial("unix", serverSocket())
	if err != nil {
		t.Fatal(err)
	}
	conn := c.(*net.UnixConn)
	t.Cleanup(func() { conn.Close() })
	if err := writeFrame(conn, reqHandoff, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the handoff to start", 5*time.Second, func() bool { return old.currentPhase() == serverHandingOff })
	return conn
}

// streamLog reads an attachment all along, as a window does, and keeps
// what it showed.
type streamLog struct {
	mu        sync.Mutex
	text      strings.Builder
	snapshots []string
}

func readStream(a *attachment) *streamLog {
	l := &streamLog{}
	go func() {
		for {
			typ, payload, err := a.readFrame()
			if err != nil {
				return
			}
			l.mu.Lock()
			l.text.Write(payload)
			if typ == frameSnapshot {
				l.snapshots = append(l.snapshots, string(payload))
			}
			l.mu.Unlock()
		}
	}()
	return l
}

// waitShown waits until the stream showed want.
func (l *streamLog) waitShown(t *testing.T, want string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%q on screen", want), 10*time.Second, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return strings.Contains(l.text.String(), want)
	})
}

// waitRedrawn waits for the screen sent on attaching for the nth time to
// show want.
func (l *streamLog) waitRedrawn(t *testing.T, n int, want string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("screen %d with %q", n, want), 10*time.Second, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.snapshots) >= n && strings.Contains(l.snapshots[n-1], want)
	})
}

func historyLines(t *testing.T, name string) map[string]bool {
	t.Helper()
	hist, err := localClient.History(name)
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(hist, "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	return lines
}

// Every send the server said it took while a newer one took over reaches
// the session: the new server has them all.
func TestHandoffKeepsConcurrentSends(t *testing.T) {
	old := oldTestServer(t)
	if err := localClient.Create("typed", t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, "typed")
	var sent atomic.Int64
	stop := make(chan struct{})
	failed := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				failed <- nil
				return
			default:
			}
			if err := localClient.Send("typed", fmt.Sprintf("m%d", i)); err != nil {
				failed <- fmt.Errorf("send m%d: %w", i, err)
				return
			}
			sent.Store(int64(i + 1))
		}
	}()
	waitFor(t, "sends before the handoff", 5*time.Second, func() bool { return sent.Load() > 20 })
	takeOverInProcess(t, old)
	during := sent.Load()
	waitFor(t, "sends after the handoff", 10*time.Second, func() bool { return sent.Load() > during+20 })
	close(stop)
	if err := <-failed; err != nil {
		t.Fatal(err)
	}
	n := sent.Load()
	var lines map[string]bool
	waitFor(t, "every send in the session", 10*time.Second, func() bool {
		lines = historyLines(t, "typed")
		return lines[fmt.Sprintf("m%d", n-1)]
	})
	for i := range n {
		if !lines[fmt.Sprintf("m%d", i)] {
			t.Fatalf("m%d of %d was answered but never reached the session", i, n)
		}
	}
}

// Every rename the server said it made while a newer one took over is the
// session's name on the new server.
func TestHandoffKeepsConcurrentRenames(t *testing.T) {
	old := oldTestServer(t)
	if err := localClient.Create("r0", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	var renamed atomic.Int64
	stop := make(chan struct{})
	failed := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				failed <- nil
				return
			default:
			}
			if err := localClient.Rename(fmt.Sprintf("r%d", i), fmt.Sprintf("r%d", i+1)); err != nil {
				failed <- fmt.Errorf("rename r%d: %w", i, err)
				return
			}
			renamed.Store(int64(i + 1))
		}
	}()
	waitFor(t, "renames before the handoff", 5*time.Second, func() bool { return renamed.Load() > 20 })
	takeOverInProcess(t, old)
	during := renamed.Load()
	waitFor(t, "renames after the handoff", 10*time.Second, func() bool { return renamed.Load() > during+20 })
	close(stop)
	if err := <-failed; err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("r%d", renamed.Load())
	defer killAndWait(t, localClient, name)
	sessions, err := localClient.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Name != name {
		t.Fatalf("sessions after the handoff: %+v, want one named %s", sessions, name)
	}
}

// A request that comes while the handoff is under way waits for it, and the
// new server answers.
func TestHandoffRequestDuringItIsAnsweredByTheNewServer(t *testing.T) {
	old := oldTestServer(t)
	if err := localClient.Create("before", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	conn := startHandoff(t, old)
	renamed := make(chan error, 1)
	go func() { renamed <- localClient.Rename("before", "after") }()
	select {
	case err := <-renamed:
		t.Fatalf("answered during the handoff: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	next := testServer(t, 1)
	if err := next.receive(conn); err != nil {
		t.Fatal(err)
	}
	go next.acceptLoop()
	if err := <-renamed; err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, "after")
	if s := findSession(t, localClient, "after"); s.HostPID == 0 {
		t.Fatalf("listed %+v", s)
	}
	next.mu.Lock()
	for h := range next.sessions {
		if h.currentName() != "after" {
			t.Errorf("the new server's session is %q", h.currentName())
		}
	}
	next.mu.Unlock()
	old.mu.Lock()
	for h := range old.sessions {
		if h.currentName() != "before" || h.currentState() != hostHanded {
			t.Errorf("the old server's session is %q in state %d: it answered", h.currentName(), h.currentState())
		}
	}
	old.mu.Unlock()
}

// A handoff that fails leaves every session in the old server as it was:
// input and renames that came meanwhile take effect there, attached
// clients attach again, and new sessions start.
func TestHandoffFailureKeepsEverySession(t *testing.T) {
	old := oldTestServer(t)
	for _, name := range []string{"one", "two"} {
		if err := localClient.Create(name, t.TempDir(), "cat"); err != nil {
			t.Fatal(err)
		}
	}
	defer killAndWait(t, localClient, "one")
	stream, err := localClient.attachStream("one", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.close()
	shown := readStream(stream)
	_ = stream.writeFrame(frameInput, []byte("first\r"))
	shown.waitShown(t, "first")

	conn := startHandoff(t, old)
	sent, renamed := make(chan error, 1), make(chan error, 1)
	go func() { sent <- localClient.Send("one", "during") }()
	go func() { renamed <- localClient.Rename("two", "deux") }()
	// A new server that takes everything, then refuses it.
	typ, payload, err := readRawFrame(conn)
	if err != nil || answer(typ) != answerState {
		t.Fatalf("state: %d %v", typ, err)
	}
	var st handoffState
	if err := json.Unmarshal(payload, &st); err != nil || st.Error != "" || len(st.Sessions) != 2 {
		t.Fatalf("state %+v: %v", st, err)
	}
	fds, err := receiveFDs(conn, st.FDs)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		syscall.Close(fd)
	}
	_ = writeFrame(conn, answerAck, []byte("no thanks"))

	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if err := <-renamed; err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, "deux")
	if old.currentPhase() != serverServing {
		t.Fatalf("the old server is in phase %d", old.currentPhase())
	}
	old.mu.Lock()
	for h := range old.sessions {
		if h.currentState() != hostLive {
			t.Errorf("session %s is in state %d", h.currentName(), h.currentState())
		}
	}
	old.mu.Unlock()
	waitFor(t, "the input sent during the handoff", 5*time.Second, func() bool { return historyLines(t, "one")["during"] })
	if err := localClient.Send("deux", "renamed"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "input to the renamed session", 5*time.Second, func() bool { return historyLines(t, "deux")["renamed"] })
	shown.waitRedrawn(t, 2, "first") // attached again, to the old server
	_ = stream.writeFrame(frameInput, []byte("second\r"))
	shown.waitShown(t, "second")
	if err := localClient.Create("after", t.TempDir(), "sleep 60"); err != nil {
		t.Errorf("no new sessions after a failed handoff: %v", err)
	}
	killAndWait(t, localClient, "after")
}

// An attached client attaches again to the new server and gets its screen
// back, then goes on as before.
func TestHandoffReattachesClients(t *testing.T) {
	old := oldTestServer(t)
	if err := localClient.Create("shown", t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, "shown")
	stream, err := localClient.attachStream("shown", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.close()
	shown := readStream(stream)
	_ = stream.writeFrame(frameInput, []byte("on-screen\r"))
	shown.waitShown(t, "on-screen")

	next := takeOverInProcess(t, old)
	shown.waitRedrawn(t, 2, "on-screen") // the screen again, from the new server
	waitFor(t, "the client on the new server", 5*time.Second, func() bool {
		next.mu.Lock()
		defer next.mu.Unlock()
		for h := range next.sessions {
			h.mu.Lock()
			n := len(h.clients)
			h.mu.Unlock()
			return n == 1
		}
		return false
	})
	_ = stream.writeFrame(frameInput, []byte("typed-after\r"))
	shown.waitShown(t, "typed-after")
}
