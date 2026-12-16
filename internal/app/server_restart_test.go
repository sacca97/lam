package app

import (
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// staleFakePID is what the fake old server says it is: no test signals it.
const staleFakePID = 1 << 30

// oldServer listens at this machine's server socket as a lam from before
// the protocol was said: it answers hello without one, and hangs up on any
// other request, as a server that does not know it does.
func oldServer(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("unix", serverSocket())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			typ, _, err := readRawFrame(conn)
			if err == nil && request(typ) == reqHello {
				hello, _ := json.Marshal(map[string]any{"pid": staleFakePID, "built": 1, "handoff": 1})
				_ = writeFrame(conn, answerOK, hello)
			}
			conn.Close()
		}
	}()
}

// A server from another lam version is said to be one, by every path that
// would otherwise have read a bare EOF.
func TestStaleServerIsReportedNotEOF(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	oldServer(t)
	check := func(what string, err error) {
		t.Helper()
		var stale *staleServerError
		if !errors.As(err, &stale) || stale.PID != staleFakePID {
			t.Errorf("%s: %v, want the stale server error", what, err)
		}
		if err != nil && !strings.Contains(err.Error(), "lam server --restart") {
			t.Errorf("%s: %q does not say how to restart it", what, err)
		}
	}
	check("ensureServer", ensureServer())
	_, err := localClient.List()
	check("List", err)
	check("Create", localClient.Create("stale", t.TempDir(), "sleep 60"))
	_, err = localClient.Attach("stale", 80, 24, false)
	check("Attach", err)
	check("lam remote", remoteCmd(&strings.Builder{}))
	if code, _ := runSubcommand("remote", nil); code != staleServerExit {
		t.Errorf("lam remote exited %d, want %d", code, staleServerExit)
	}
	if note := upgradeServerNote(); !strings.Contains(note, "lam server --restart") {
		t.Errorf("--upgrade said %q", note)
	}
}

// --upgrade starts no server when none runs, and says nothing.
func TestUpgradeWithoutServerDoesNothing(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	if note := upgradeServerNote(); note != "" {
		t.Errorf("--upgrade said %q", note)
	}
	if _, err := localClient.hello(300 * time.Millisecond); err == nil {
		t.Fatal("--upgrade started a server")
	}
}

// A server ended by SIGTERM (a logout, a reboot, --restart) keeps its
// sessions in the restore list.
func TestServerStoppedBySignalKeepsSessionsToRestore(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	names := []string{"sigterm-a", "sigterm-b"}
	t.Cleanup(func() { manifestForget(names...) })
	for _, name := range names {
		if err := localClient.Create(name, t.TempDir(), "sleep 60"); err != nil {
			t.Fatal(err)
		}
	}
	if err := stopProcess(serverPID(t)); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, e := range readManifest() {
		kept = append(kept, e.Name)
	}
	for _, name := range names {
		if !slices.Contains(kept, name) {
			t.Errorf("%s left the restore list: %v", name, kept)
		}
	}
}

// --restart stops the server, starts a new one and brings its sessions back.
func TestRestartServerBringsSessionsBack(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	names := []string{"restart-a", "restart-b"}
	for _, name := range names {
		if err := localClient.Create(name, t.TempDir(), "sleep 60"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { killAndWait(t, localClient, name) })
	}
	old := serverPID(t)
	r, err := restartServer()
	if err != nil {
		t.Fatal(err)
	}
	if r.Restored != len(names) || len(r.Failures) > 0 {
		t.Fatalf("restart: %+v", r)
	}
	if !errors.Is(syscall.Kill(old, 0), syscall.ESRCH) {
		t.Error("the old server still runs")
	}
	pid := serverPID(t)
	for _, name := range names {
		if s := findSession(t, localClient, name); s.HostPID != pid || s.HostPID == old {
			t.Errorf("%s is hosted by %d, want the new server %d", name, s.HostPID, pid)
		}
	}
	if !strings.Contains(restartSummary(r), "restored 2 session(s)") {
		t.Errorf("summary %q", restartSummary(r))
	}
}

// With no server running, --restart only starts one.
func TestRestartWithoutServerStartsOne(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	if _, err := restartServer(); err != nil {
		t.Fatal(err)
	}
	if hello, err := localClient.hello(time.Second); err != nil || hello.Protocol != protocolVersion {
		t.Fatalf("no current server after --restart: %+v, %v", hello, err)
	}
}

// A stale server on a host is a kind of ssh failure of its own, which stops
// the link from trying again.
func TestStaleRemoteServerIsItsOwnFailure(t *testing.T) {
	err := newSSHError("box", staleServerExit, "exit status 3 (remote: the lam server running here (pid 7) ...)")
	if err.kind != sshStaleServer || !serverStale(err) || !permanentLinkFailure(err) || sshNeedsLogin(err) {
		t.Fatalf("kind %d, stale %v, permanent %v", err.kind, serverStale(err), permanentLinkFailure(err))
	}
	if !strings.Contains(err.Error(), "box") || !strings.Contains(err.Error(), "lam server --restart") {
		t.Errorf("message %q", err)
	}
	if serverStale(newSSHError("box", 1, "exit status 1")) {
		t.Error("another failure taken for a stale server")
	}
}
