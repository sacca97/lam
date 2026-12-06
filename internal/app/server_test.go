package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// newerLam is a copy of the test lam that looks newer than LAM_BIN, as an
// installed upgrade does.
func newerLam(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("LAM_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "lam")
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(bin, later, later); err != nil {
		t.Fatal(err)
	}
	return bin
}

func waitFor(t *testing.T, what string, timeout time.Duration, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// readUntil reads frames from an attached stream until the screen so far
// contains want.
func readUntil(t *testing.T, conn net.Conn, want string) {
	t.Helper()
	var seen bytes.Buffer
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	for {
		typ, payload, err := readFrame(conn)
		if err != nil {
			t.Fatalf("waiting for %q: %v; saw %q", want, err, seen.String())
		}
		if typ == frameOutput || typ == frameSnapshot {
			seen.Write(payload)
		}
		if strings.Contains(seen.String(), want) {
			return
		}
	}
}

func serverPID(t *testing.T) int {
	t.Helper()
	hello, err := askServerHello(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return hello.PID
}

// Every session runs in the one server, not in a process of its own.
func TestServerHostsEverySession(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := nativeBackend{}
	for _, name := range []string{"one", "two"} {
		if err := b.Create(name, t.TempDir(), "sleep 60"); err != nil {
			t.Fatal(err)
		}
		defer killAndWait(t, b, name)
	}
	pid := serverPID(t)
	for _, name := range []string{"one", "two"} {
		meta, err := readSessionMeta(name)
		if err != nil {
			t.Fatal(err)
		}
		if meta.HostPID != pid {
			t.Errorf("%s is hosted by %d, not the server %d", name, meta.HostPID, pid)
		}
	}
	if sessions, _ := b.List(); len(sessions) != 2 {
		t.Errorf("listed %d sessions, want 2", len(sessions))
	}
}

// A newer lam takes the server over: the program in a session keeps
// running, an attached client stays connected and gets the screen again, and
// the scrollback comes along.
func TestServerTakeoverKeepsSessions(t *testing.T) {
	if !handoffSupported {
		t.Skip("no handoff on this system")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := nativeBackend{}
	if err := b.Create("keep", t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "keep")
	before, _ := readSessionMeta("keep")
	oldServer := serverPID(t)

	stream, err := b.OpenAttachStream("keep", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	conn := stream.(net.Conn)
	defer conn.Close()
	for i := 0; i < 40; i++ {
		_ = writeFrame(conn, frameInput, []byte("line-before-"+strconv.Itoa(i)+"\r"))
	}
	readUntil(t, conn, "line-before-39")

	t.Setenv("LAM_BIN", newerLam(t))
	if err := ensureServer(); err != nil {
		t.Fatal(err)
	}
	newServer := serverPID(t)
	if newServer == oldServer {
		log, _ := os.ReadFile(eventLogPath())
		t.Log(string(log))
		t.Fatal("the newer lam did not take the server over")
	}
	waitFor(t, "the old server to exit", 5*time.Second, func() bool { return syscall.Kill(oldServer, 0) == syscall.ESRCH })

	after, err := readSessionMeta("keep")
	if err != nil {
		t.Fatal(err)
	}
	if after.PID != before.PID || after.HostPID != newServer || !after.Created.Equal(before.Created) {
		t.Fatalf("session after takeover: %+v, before: %+v", after, before)
	}
	if syscall.Kill(before.PID, 0) != nil {
		t.Fatal("the session's program did not survive")
	}
	_ = writeFrame(conn, frameInput, []byte("line-after\r"))
	readUntil(t, conn, "line-after")
	hist, err := b.History("keep")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hist, "line-before-0\n") || !strings.Contains(hist, "line-after") {
		t.Errorf("history after takeover lost lines:\n%s", hist)
	}

	// A new session goes to the new server too.
	if err := b.Create("fresh", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "fresh")
	if meta, _ := readSessionMeta("fresh"); meta.HostPID != newServer {
		t.Errorf("new session hosted by %d, want %d", meta.HostPID, newServer)
	}
	// Stopping works through the new server, which reaps nothing itself.
	killAndWait(t, b, "keep")
	waitFor(t, "the program to end", 3*time.Second, func() bool { return !processAlive(before.PID) })
}

// Output a program prints while the server changes hands is all kept, in
// order.
func TestServerTakeoverLosesNoOutput(t *testing.T) {
	if !handoffSupported {
		t.Skip("no handoff on this system")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := nativeBackend{}
	if err := b.Create("count", t.TempDir(), "i=0; while [ $i -lt 500 ]; do i=$((i+1)); echo n$i; [ $((i % 5)) = 0 ] && sleep 0.002; done; sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "count")
	t.Setenv("LAM_BIN", newerLam(t))
	waitFor(t, "the count to start", 5*time.Second, func() bool {
		hist, _ := b.History("count")
		return strings.Contains(hist, "n20\n")
	})
	if err := ensureServer(); err != nil {
		t.Fatal(err)
	}
	if hist, _ := b.History("count"); strings.Contains(hist, "n500\n") {
		t.Fatal("the count ended before the takeover; make it longer")
	}
	var hist string
	waitFor(t, "the count to finish", 10*time.Second, func() bool {
		hist, _ = b.History("count")
		return strings.Contains(hist, "n500\n")
	})
	want := 1
	for _, m := range regexp.MustCompile(`(?m)^n(\d+)$`).FindAllStringSubmatch(hist, -1) {
		n, _ := strconv.Atoi(m[1])
		if want == 1 {
			want = n // the scrollback may have dropped the start
		}
		if n != want {
			t.Fatalf("line n%d where n%d was expected", n, want)
		}
		want++
	}
}

// A server left with no sessions exits, and removes its socket.
func TestServerExitsWhenIdle(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("LAM_SERVER_IDLE", "250ms")
	b := nativeBackend{}
	if err := b.Create("brief", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	pid := serverPID(t)
	killAndWait(t, b, "brief")
	waitFor(t, "the idle server to exit", 6*time.Second, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH })
	if _, err := os.Stat(serverSocket()); !os.IsNotExist(err) {
		t.Errorf("server socket left behind: %v", err)
	}
}

// A client frame cut short keeps its start for whoever reads on.
func TestFrameReaderKeepsAPartialFrame(t *testing.T) {
	var full bytes.Buffer
	_ = writeFrame(&full, frameInput, []byte("hello"))
	_ = writeFrame(&full, frameInput, []byte("world"))
	data := full.Bytes()
	r := &frameReader{r: io.LimitReader(bytes.NewReader(data), int64(len(data)-3))}
	if typ, p, err := r.next(); err != nil || typ != frameInput || string(p) != "hello" {
		t.Fatalf("first frame: %d %q %v", typ, p, err)
	}
	if _, _, err := r.next(); err == nil {
		t.Fatal("a cut frame was returned")
	}
	r2 := &frameReader{r: bytes.NewReader(data[len(data)-3:]), buf: r.buf}
	if typ, p, err := r2.next(); err != nil || typ != frameInput || string(p) != "world" {
		t.Fatalf("resumed frame: %d %q %v", typ, p, err)
	}
}

// A takeover that fails leaves the old server serving every session, with
// its attached clients, as before.
func TestServerKeepsSessionsWhenTakeoverFails(t *testing.T) {
	if !handoffSupported {
		t.Skip("no handoff on this system")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	if err := ensurePrivateDir(socketDir()); err != nil {
		t.Fatal(err)
	}
	ln, err := claimServerSocket()
	if err != nil || ln == nil {
		t.Fatalf("claim: %v", err)
	}
	s := &lamServer{ln: ln, sessions: map[*hostSession]struct{}{}, done: make(chan struct{})}
	go s.acceptLoop()
	defer func() {
		s.mu.Lock()
		s.stopping = true
		s.exitLocked()
		s.mu.Unlock()
	}()
	if err := s.create(serverCreateRequest{Name: "stay", CWD: t.TempDir(), Command: "cat"}); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, nativeBackend{}, "stay")
	stream, err := nativeBackend{}.OpenAttachStream("stay", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	conn := stream.(net.Conn)
	defer conn.Close()
	_ = writeFrame(conn, frameInput, []byte("first\r"))
	readUntil(t, conn, "first")

	// A new server that takes everything, then refuses it.
	c, err := net.Dial("unix", serverSocket())
	if err != nil {
		t.Fatal(err)
	}
	uc := c.(*net.UnixConn)
	_ = writeFrame(uc, frameServerHandoff, nil)
	typ, payload, err := readFrame(uc)
	if err != nil || typ != frameServerState {
		t.Fatalf("state: %d %v", typ, err)
	}
	var st handoffState
	if err := json.Unmarshal(payload, &st); err != nil || st.Error != "" || len(st.Sessions) != 1 {
		t.Fatalf("state %+v: %v", st, err)
	}
	fds, err := receiveFDs(uc, st.FDs)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		syscall.Close(fd)
	}
	_ = writeFrame(uc, frameServerAck, []byte("no thanks"))
	uc.Close()

	waitFor(t, "the old server to take its sessions back", 5*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.handing && len(s.sessions) == 1
	})
	_ = writeFrame(conn, frameInput, []byte("second\r"))
	readUntil(t, conn, "second")
	if hist, _ := (nativeBackend{}).History("stay"); !strings.Contains(hist, "first") {
		t.Errorf("history lost after a failed takeover:\n%s", hist)
	}
	if err := s.create(serverCreateRequest{Name: "after", CWD: t.TempDir(), Command: "sleep 60"}); err != nil {
		t.Errorf("no new sessions after a failed takeover: %v", err)
	}
	killAndWait(t, nativeBackend{}, "after")
}

// A watching client hears of a new session, a title change and an end,
// without asking.
func TestServerTellsWatchersWhatChanged(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := nativeBackend{}
	if err := b.Create("first", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "first")
	w := newSessionWatch()
	expect := func(what string) {
		t.Helper()
		select {
		case <-w.events:
		case <-time.After(3 * time.Second):
			t.Fatalf("no event for %s", what)
		}
	}
	expect("the watch starting")
	if w.pid.Load() != int64(serverPID(t)) {
		t.Fatalf("watching %d", w.pid.Load())
	}
	if d := w.listEvery(nil); d < 10*time.Second {
		t.Errorf("a watching client still lists every %v", d)
	}
	quiet := func() {
		for {
			select {
			case <-w.events:
			case <-time.After(50 * time.Millisecond):
				return
			}
		}
	}
	quiet()
	if err := b.Create("second", t.TempDir(), "printf 'ready'; read x; printf '\\033]0;compiling things\\007'; sleep 60"); err != nil {
		t.Fatal(err)
	}
	expect("a new session")
	quiet()
	if err := b.Send("second", ""); err != nil {
		t.Fatal(err)
	}
	expect("a new title")
	quiet()
	killAndWait(t, b, "second")
	expect("a session ending")

	// Idle sessions say nothing.
	if err := b.Create("idle-shell", t.TempDir(), "sh"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "idle-shell")
	time.Sleep(150 * time.Millisecond)
	quiet()
	select {
	case <-w.events:
		t.Error("an event while every session was idle")
	case <-time.After(250 * time.Millisecond):
	}

	// A session the server does not host keeps the client listing often.
	if d := w.listEvery([]sessionInfo{{Name: "old", HostPID: 1}}); d != time.Second {
		t.Errorf("with an older lam's session listed every %v", d)
	}
}

// The server marks a Claude session unread when its hooks say it finished
// working, as `lam daemon` did.
func TestServerMarksClaudeUnreadWhenItFinishes(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nsleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	name := "claude-unread-test-" + strconv.Itoa(os.Getpid())
	status, unread := "/tmp/claude-status-"+name, "/tmp/claude-unread-"+name
	defer os.Remove(status)
	defer os.Remove(unread)
	b := nativeBackend{}
	if err := b.Create(name, t.TempDir(), "PATH="+bin+":$PATH; claude"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, name)
	waitFor(t, "claude in front", 5*time.Second, func() bool {
		s := findSession(t, b, name)
		return s.Command == "claude"
	})
	if err := os.WriteFile(status, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "seen working", 3*time.Second, func() bool {
		return findSession(t, b, name).Activity == activityActive
	})
	time.Sleep(100 * time.Millisecond) // let watchPane observe "working" before it becomes "waiting"
	if err := os.WriteFile(status, []byte("waiting"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the unread mark", 3*time.Second, func() bool { return hasUnread(name) })
	if err := os.WriteFile(status, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the unread mark to clear", 3*time.Second, func() bool { return !hasUnread(name) })
}

// A pane attached again gets the session's scrollback, not only its screen.
func TestAttachBringsTheScrollback(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := nativeBackend{}
	if err := b.Create("long", t.TempDir(), "seq 1 500 | sed 's/^/row-/'; sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "long")
	waitFor(t, "the output", 5*time.Second, func() bool {
		hist, _ := b.History("long")
		return strings.Contains(hist, "row-500\n")
	})
	stream, err := b.OpenAttachStream("long", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	typ, payload, err := readFrame(stream)
	if err != nil || typ != frameSnapshot {
		t.Fatalf("first frame %d: %v", typ, err)
	}
	if !strings.Contains(string(payload), "row-1\r\n") && !strings.Contains(string(payload), "row-1\n") {
		t.Errorf("the scrollback did not come with the attach (%d bytes)", len(payload))
	}
	if !strings.Contains(string(payload), "row-500") {
		t.Error("the screen did not come with the attach")
	}
}

// A host from before frameAttachHistory closes the connection on it; the
// pane attaches again the old way and still gets the screen.
func TestAttachFallsBackForAnOlderHost(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	if err := ensurePrivateDir(socketDir()); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sessionSocket("old"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			typ, _, err := readFrame(conn)
			if err == nil && typ == frameResize {
				_ = writeFrame(conn, frameSnapshot, []byte("old screen"))
				continue // kept open, as an attach
			}
			conn.Close() // an unknown first frame, as an older host
		}
	}()
	stream, err := nativeBackend{}.OpenAttachStream("old", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	typ, payload, err := readFrame(stream)
	if err != nil || typ != frameSnapshot || string(payload) != "old screen" {
		t.Fatalf("got %d %q %v", typ, payload, err)
	}
}

// A real session goes by its folder's name, by agent-folder while an agent
// runs in it, and keeps a name given by a rename.
func TestSessionNameFollowsItsAgent(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nsleep 0.4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "api")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b := nativeBackend{}
	if err := b.Create("shell-7", dir, "sleep 0.3; PATH="+bin+":$PATH; claude; sleep 60"); err != nil {
		t.Fatal(err)
	}
	label := func() string {
		list, err := b.List()
		if err != nil {
			t.Fatal(err)
		}
		labelSessions(list)
		for _, s := range list {
			return s.Label
		}
		return ""
	}
	if got := label(); got != "api" {
		t.Fatalf("before the agent: %q, want api", got)
	}
	waitFor(t, "claude-api", 5*time.Second, func() bool { return label() == "claude-api" })
	waitFor(t, "api again", 5*time.Second, func() bool { return label() == "api" })
	// Even a name lam could have made up is kept, once someone gave it.
	if err := b.Rename("shell-7", "shell"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "shell")
	if got := label(); got != "shell" {
		t.Fatalf("after a rename: %q, want shell", got)
	}
}
