package app

import (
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

func serverPID(t *testing.T) int {
	t.Helper()
	hello, err := localClient.hello(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return hello.PID
}

// Every session runs in the one server, not in a process of its own.
func TestServerHostsEverySession(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	for _, name := range []string{"one", "two"} {
		if err := b.Create(name, t.TempDir(), "sleep 60"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { killAndWait(t, b, name) })
	}
	pid := serverPID(t)
	sessions, _ := b.List()
	if len(sessions) != 2 {
		t.Errorf("listed %d sessions, want 2", len(sessions))
	}
	for _, s := range sessions {
		if s.HostPID != pid {
			t.Errorf("%s is hosted by %d, not the server %d", s.Name, s.HostPID, pid)
		}
	}
}

// A newer lam takes the server over: the program in a session keeps
// running, an attached client attaches again and gets the screen, and the
// scrollback comes along.
func TestServerTakeoverKeepsSessions(t *testing.T) {
	if !handoffSupported {
		t.Skip("no handoff on this system")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	if err := b.Create("keep", t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "keep")
	before := findSession(t, b, "keep")
	oldServer := serverPID(t)

	stream, err := b.attachStream("keep", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.close()
	shown := readStream(stream)
	for i := range 40 {
		_ = stream.writeFrame(frameInput, []byte("line-before-"+strconv.Itoa(i)+"\r"))
	}
	shown.waitShown(t, "line-before-39")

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

	after := findSession(t, b, "keep")
	if after.Identity != before.Identity || after.HostPID != newServer {
		t.Fatalf("session after takeover: %+v, before: %+v", after, before)
	}
	pid, _ := strconv.Atoi(before.PanePID)
	if syscall.Kill(pid, 0) != nil {
		t.Fatal("the session's program did not survive")
	}
	shown.waitRedrawn(t, 2, "line-before-39") // the screen again, from the new server
	_ = stream.writeFrame(frameInput, []byte("line-after\r"))
	shown.waitShown(t, "line-after")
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
	if s := findSession(t, b, "fresh"); s.HostPID != newServer {
		t.Errorf("new session hosted by %d, want %d", s.HostPID, newServer)
	}
	// Stopping works through the new server, which reaps nothing itself.
	killAndWait(t, b, "keep")
	waitFor(t, "the program to end", 3*time.Second, func() bool { return !processAlive(pid) })
}

// Output a program prints while the server changes hands is all kept, in
// order.
func TestServerTakeoverLosesNoOutput(t *testing.T) {
	if !handoffSupported {
		t.Skip("no handoff on this system")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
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
	b := localClient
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

// A watching client hears of a new session, a title change and an end,
// without asking.
func TestServerTellsWatchersWhatChanged(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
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
	if d := w.listEvery(); d < 10*time.Second {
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
	status := claudeStatusPath(name)
	defer os.Remove(status)
	b := localClient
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
		return findSession(t, b, name).Activity == agentWorking
	})
	time.Sleep(100 * time.Millisecond) // let watchPane observe "working" before it becomes "waiting"
	if err := os.WriteFile(status, []byte("waiting"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the unread mark", 3*time.Second, func() bool { return findSession(t, b, name).Unread })
	if err := os.WriteFile(status, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the unread mark to clear", 3*time.Second, func() bool { return !findSession(t, b, name).Unread })
	// Looking at it clears it too.
	if err := os.WriteFile(status, []byte("waiting"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the unread mark again", 3*time.Second, func() bool { return findSession(t, b, name).Unread })
	if err := b.ClearUnread(name); err != nil {
		t.Fatal(err)
	}
	if findSession(t, b, name).Unread {
		t.Error("the unread mark stayed after it was cleared")
	}
}

// A pane attached again gets the session's scrollback, not only its screen.
func TestAttachBringsTheScrollback(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	if err := b.Create("long", t.TempDir(), "seq 1 500 | sed 's/^/row-/'; sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "long")
	waitFor(t, "the output", 5*time.Second, func() bool {
		hist, _ := b.History("long")
		return strings.Contains(hist, "row-500\n")
	})
	stream, err := b.Attach("long", 80, 24, true)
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

// A real session goes by its folder's name, by folder-agent while an agent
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
	b := localClient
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
	waitFor(t, "api-claude", 5*time.Second, func() bool { return label() == "api-claude" })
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

// The server keeps its machine's splits: a window saves them, any window
// reads them back, the watchers hear of the change, and a session renamed
// stays in its split.
func TestServerKeepsTheSplits(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	b := localClient
	for _, name := range []string{"left", "right"} {
		if err := b.Create(name, t.TempDir(), "sleep 60"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { killAndWait(t, b, name) })
	}
	if st, _ := b.Layouts(); st.Known {
		t.Fatal("a machine that never kept splits says it has")
	}
	w := newSessionWatch()
	events := w.events
	select {
	case <-events: // the watch is set up
	case <-time.After(5 * time.Second):
		t.Fatal("no first event")
	}
	for drained := false; !drained; {
		select {
		case <-events:
		case <-time.After(100 * time.Millisecond):
			drained = true
		}
	}

	// Saved with the host a window knows the machine by: kept without it.
	split := []*savedPane{{Dir: splitRight, Ratio: 0.4,
		A: &savedPane{sessionRef: sessionRef{Host: "box", Name: "left"}},
		B: &savedPane{sessionRef: sessionRef{Host: "box", Name: "right"}}}}
	if err := b.SetLayouts(split); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("the watchers were not told the splits changed")
	}
	got, err := b.Layouts()
	if err != nil || !got.Known || len(got.Layouts) != 1 {
		t.Fatalf("read back %+v, %v", got, err)
	}
	if l := got.Layouts[0]; l.Ratio != 0.4 || l.A.Name != "left" || l.A.Host != "" || l.B.Name != "right" {
		t.Fatalf("read back %+v / %+v / %+v", l, l.A, l.B)
	}

	if err := b.Rename("right", "renamed"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killAndWait(t, b, "renamed") })
	if got, _ := b.Layouts(); got.Layouts[0].B.Name != "renamed" {
		t.Fatalf("after the rename the split has %q", got.Layouts[0].B.Name)
	}
}
