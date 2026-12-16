package app

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain builds the lam binary once; hosts are started by re-executing it
// (see selfBinary / LAM_BIN), which a test binary cannot do itself.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lam-test-bin")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	bin := filepath.Join(dir, "lam")
	_, testFile, _, ok := runtime.Caller(0)
	if !ok {
		fmt.Fprintln(os.Stderr, "locating application package for test binary")
		os.RemoveAll(dir)
		os.Exit(1)
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(testFile), "..", ".."))
	build := exec.Command("go", "build", "-o", bin, "./cmd/lam")
	build.Dir = repoRoot
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building lam for tests:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	os.Setenv("LAM_BIN", bin)
	// No test may reach this user's own lam server.
	sockets, err := os.MkdirTemp("/tmp", "lam-test-sock")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("LAM_SOCKET_DIR", sockets)
	os.Setenv("LAM_SERVER_IDLE", "2s") // every test's socket folder gets a server of its own
	os.Setenv("LAM_WATCH_INTERVAL", "50ms")
	// Keep tests away from the real state and sockets: they create and stop
	// sessions, which would otherwise show up in the user's own event log and
	// restore list.
	state, err := os.MkdirTemp("", "lam-test-state")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("XDG_STATE_HOME", state)
	code := m.Run()
	os.RemoveAll(state)
	os.RemoveAll(sockets)
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestReadRawFrameIntoReusesPayload(t *testing.T) {
	var wire bytes.Buffer
	if err := writeFrame(&wire, frameOutput, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := writeFrame(&wire, frameOutput, []byte("next")); err != nil {
		t.Fatal(err)
	}
	var hdr [5]byte
	buf := make([]byte, 0, 16)
	typ, first, err := readRawFrameInto(&wire, &hdr, buf)
	if typ != byte(frameOutput) || string(first) != "first" || err != nil {
		t.Fatalf("first frame = %d, %q, %v", typ, first, err)
	}
	typ, next, err := readRawFrameInto(&wire, &hdr, first)
	if typ != byte(frameOutput) || string(next) != "next" || err != nil || &next[0] != &first[0] {
		t.Fatalf("next frame = %d, %q, %v, reused %v", typ, next, err, len(next) != 0 && &next[0] == &first[0])
	}
	oversized := encodeFrameHeader(frameOutput, maxFramePayload+1)
	if _, _, err := readRawFrameInto(bytes.NewReader(oversized[:]), &hdr, buf); err == nil || !strings.Contains(err.Error(), "frame too large") {
		t.Fatalf("oversized frame error = %v", err)
	}
}

func TestPasteAtWireLimitUsesOneInputFrame(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	stream := newAttachment(nil, "paste", client, 80, 24)
	defer stream.close()
	if err := peer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	data := bytes.Repeat([]byte("x"), maxFramePayload)
	wrote := make(chan error, 1)
	go func() { wrote <- stream.writePaste(data) }()
	typ, payload, err := readFrame(peer)
	if err != nil || typ != frameInput || !bytes.Equal(payload, data) {
		t.Fatalf("paste got frame type %v, size %d, error %v", typ, len(payload), err)
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
}

func TestFollowHistoryOnlyReturnsChangedSnapshots(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const name = "conditional-history"
	c := localClient
	if err := c.Create(name, t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, c, name)
	_, initial, err := c.followHistory(name, "")
	if initial == "" || err != nil {
		t.Fatalf("initial version = %q, %v", initial, err)
	}
	if text, version, err := c.followHistory(name, initial); text != "" || version != initial || err != nil {
		t.Fatalf("unchanged snapshot = %q, %q, %v", text, version, err)
	}
	const marker = "history-output-marker"
	if err := c.Send(name, marker); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "changed history", 3*time.Second, func() bool {
		text, version, err := c.followHistory(name, initial)
		return err == nil && version != initial && strings.Contains(text, marker)
	})
}

func TestCommandName(t *testing.T) {
	cases := map[string]string{
		"sh -c 'claude --permission-mode auto'": "claude",
		"sh -c claude":                          "claude",
		"/usr/bin/vim file":                     "vim",
		"":                                      "",
	}
	for in, want := range cases {
		if got := commandName(in); got != want {
			t.Errorf("commandName(%q) = %q, want %q", in, got, want)
		}
	}
}

// findSession polls List until the named session appears.
func findSession(t *testing.T, b *lamClient, name string) sessionInfo {
	t.Helper()
	for range 30 {
		sessions, err := b.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sessions {
			if s.Name == name {
				return s
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("session %q not listed", name)
	return sessionInfo{}
}

// attachSnapshot connects like `lam attach` does and returns the snapshot
// frame the server sends first.
func attachSnapshot(t *testing.T, name string) string {
	t.Helper()
	conn, err := localClient.Attach(name, 80, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	typ, payload, err := readFrame(conn)
	if err != nil {
		t.Fatal(err)
	}
	if typ != frameSnapshot {
		t.Fatalf("first frame type = %d, want snapshot", typ)
	}
	return string(payload)
}

func TestRunAttachConnectionReportsStdoutWriteError(t *testing.T) {
	stdout, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("/dev/full is unavailable: %v", err)
	}
	defer stdout.Close()
	oldStdout := os.Stdout
	os.Stdout = stdout
	defer func() { os.Stdout = oldStdout }()

	stdin, stdinWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdinWriter.Close()
	oldStdin := os.Stdin
	os.Stdin = stdin
	defer func() {
		os.Stdin = oldStdin
		stdin.Close()
	}()

	client, server := net.Pipe()
	defer server.Close()
	go func() {
		if _, _, err := readFrame(server); err != nil {
			return
		}
		_ = writeFrame(server, frameOutput, []byte("screen output"))
	}()

	err = runAttachConnection("test", newAttachment(localClient, "test", client, 80, 24))
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("runAttachConnection() error = %v, want ENOSPC", err)
	}
}

func TestNativeLifecycle(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	cwd := t.TempDir()
	if err := b.Create("lam-test", cwd, "echo NATIVE-OK; sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "lam-test")

	s := findSession(t, b, "lam-test")
	if s.CWD != cwd {
		t.Errorf("cwd = %q, want %q", s.CWD, cwd)
	}
	waitFor(t, "sleep in front", 3*time.Second, func() bool { return findSession(t, b, "lam-test").Command == "sleep" })

	hist := ""
	for i := 0; i < 30 && !strings.Contains(hist, "NATIVE-OK"); i++ {
		hist, _ = b.History("lam-test")
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(hist, "NATIVE-OK") {
		t.Errorf("history missing output: %q", hist)
	}

	if err := b.Kill("lam-test"); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		if sessions, _ := b.List(); !hasSession(sessions, "lam-test") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("session still listed after kill")
}

func TestNativeReattachRestoresScreen(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	if err := b.Create("lam-cat", t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "lam-cat")

	if err := b.Send("lam-cat", "hello-native"); err != nil {
		t.Fatal(err)
	}
	// The echo reaches the emulator asynchronously, so poll for it.
	snap := ""
	for i := 0; i < 30 && !strings.Contains(snap, "hello-native"); i++ {
		snap = attachSnapshot(t, "lam-cat")
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(snap, "hello-native") {
		t.Errorf("snapshot missing typed text: %q", snap)
	}
}

func TestNativeListIncludesSessionsFromDifferentWorkingDirectories(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	projectA := t.TempDir()
	projectB := t.TempDir()
	b := localClient
	for name, cwd := range map[string]string{"project-a": projectA, "project-b": projectB} {
		if err := b.Create(name, cwd, "sleep 60"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { killAndWait(t, b, name) })
	}

	t.Chdir(projectB)
	sessions, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("listed %d sessions from %q, want sessions from both working directories: %#v", len(sessions), projectB, sessions)
	}
	seen := map[string]string{}
	for _, session := range sessions {
		seen[session.Name] = session.CWD
	}
	if seen["project-a"] != projectA || seen["project-b"] != projectB {
		t.Fatalf("listed session working directories = %#v, want project-a=%q and project-b=%q", seen, projectA, projectB)
	}
}

// Requests about a session the server does not have, or with no server at
// all, say there is no such session.
func TestNativeMissingSession(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	if sessions, err := b.List(); err != nil || len(sessions) != 0 {
		t.Fatalf("with no server: %v, %v", sessions, err)
	}
	if _, err := b.History("ghost"); !errors.Is(err, errNoSession) {
		t.Fatalf("history with no server: %v", err)
	}
	if err := b.Create("here", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "here")
	for what, err := range map[string]error{
		"kill":    b.Kill("ghost"),
		"send":    b.Send("ghost", "x"),
		"history": func() error { _, err := b.History("ghost"); return err }(),
		"attach":  func() error { _, err := b.Attach("ghost", 80, 24, true); return err }(),
	} {
		if !errors.Is(err, errNoSession) || !strings.Contains(err.Error(), `"ghost"`) {
			t.Errorf("%s of a missing session: %v", what, err)
		}
	}
	if err := b.Create("here", t.TempDir(), "sleep 60"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second session of one name: %v", err)
	}
}

func TestNativeSessionEndsOnItsOwn(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	if err := b.Create("lam-short", t.TempDir(), "sleep 0.1"); err != nil {
		t.Fatal(err)
	}
	findSession(t, b, "lam-short")
	for range 50 {
		if sessions, _ := b.List(); !hasSession(sessions, "lam-short") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("session still listed after its command exited")
}

func TestNativeReattachRestoresModes(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	// A program that enables mouse reporting, bracketed paste and the alt screen.
	cmd := `printf '\033[?1049h\033[?1000h\033[?2004hMODES-OK'; sleep 60`
	if err := b.Create("lam-modes", t.TempDir(), cmd); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "lam-modes")

	snap := ""
	for i := 0; i < 30 && !strings.Contains(snap, "MODES-OK"); i++ {
		snap = attachSnapshot(t, "lam-modes")
		time.Sleep(100 * time.Millisecond)
	}
	for _, want := range []string{"MODES-OK", "\x1b[?1049h", "\x1b[?1000h", "\x1b[?2004h"} {
		if !strings.Contains(snap, want) {
			t.Errorf("snapshot missing %q: %q", want, snap)
		}
	}
}

func TestNativeSnapshotIsViewportOnly(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	// 200 lines overflow the 24-row screen into scrollback; the snapshot must not replay them all.
	if err := b.Create("lam-scroll", t.TempDir(), `i=0; while [ $i -lt 200 ]; do echo SCROLL-LINE-$i; i=$((i+1)); done; sleep 60`); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "lam-scroll")

	snap := ""
	for i := 0; i < 30 && !strings.Contains(snap, "SCROLL-LINE-199"); i++ {
		snap = attachSnapshot(t, "lam-scroll")
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(snap, "SCROLL-LINE-199") {
		t.Fatalf("snapshot missing last line: %q", snap)
	}
	if strings.Contains(snap, "SCROLL-LINE-10\r") || strings.Contains(snap, "SCROLL-LINE-10\n") {
		t.Errorf("snapshot contains scrollback, want viewport only")
	}
	if hist, _ := b.History("lam-scroll"); !strings.Contains(hist, "SCROLL-LINE-10\n") {
		t.Errorf("history lost scrollback")
	}
}

// shortTempDir is a temporary directory with a path short enough for a unix
// socket: t.TempDir() on macOS is long enough to exceed the 104-byte limit.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lam")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// killAndWait stops a session and waits for the server to let it go, so its
// last writes to the state directory land before the test removes it.
func killAndWait(t *testing.T, b *lamClient, name string) {
	t.Helper()
	_ = b.Kill(name)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := b.Status(name); errors.Is(err, errNoSession) {
			return
		}
	}
}

// A new shell whose name is taken by a session the list did not show yet
// takes the next name instead of failing.
func TestNewShellSessionPassesOverATakenName(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	if err := b.Create("shell", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "shell")
	name, err := newShellSession(b, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, name)
	if name != "shell-1" {
		t.Fatalf("name = %q, want shell-1", name)
	}
}

func hasSession(sessions []sessionInfo, name string) bool {
	for _, s := range sessions {
		if s.Name == name {
			return true
		}
	}
	return false
}

type partialFrameWriter struct {
	bytes.Buffer
	max int
}

func (w *partialFrameWriter) Write(p []byte) (int, error) {
	if len(p) > w.max {
		p = p[:w.max]
	}
	return w.Buffer.Write(p)
}

func TestWriteFrameHandlesShortWrites(t *testing.T) {
	var w partialFrameWriter
	w.max = 2
	payload := []byte("terminal output")
	if err := writeFrame(&w, frameOutput, payload); err != nil {
		t.Fatal(err)
	}

	want := append([]byte{byte(frameOutput), 0, 0, 0, byte(len(payload))}, payload...)
	if !bytes.Equal(w.Bytes(), want) {
		t.Fatalf("frame = %q, want %q", w.Bytes(), want)
	}
}
