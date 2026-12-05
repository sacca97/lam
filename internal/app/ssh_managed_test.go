package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Your ssh, through lam's shared connection: the first connection leaves a
// master behind, the next ones go through it, and none waits on the master,
// which outlives them in the background.
func TestManagedSSHSharesOneConnection(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())
	t.Setenv("HOME", env.home)
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	host, port := splitHostPortForTest(t, srv.addr)
	cfg := fmt.Sprintf("Host lamtest\n  HostName %s\n  Port %s\n  User tester\n  IdentityFile %s\n  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n  PasswordAuthentication no\n",
		host, port, env.keyPath, filepath.Join(env.home, ".ssh", "known_hosts"))
	if err := os.WriteFile(filepath.Join(env.home, ".ssh", "config"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	args := managedSSHArgs()
	t.Cleanup(func() { // the master would otherwise stay its ten minutes
		_ = exec.Command("ssh", append(args, "-O", "exit", "lamtest")...).Run()
	})
	for i := range 2 {
		start := time.Now()
		client, err := startRemoteRPC("lamtest", true)
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		if _, err := client.call(remoteRequest{Op: "home"}); err != nil {
			t.Fatalf("connection %d does not answer: %v", i+1, err)
		}
		done := make(chan struct{})
		go func() { client.close(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("closing connection %d waited on the master", i+1)
		}
		t.Logf("connection %d took %v", i+1, time.Since(start))
	}
	if err := exec.Command("ssh", append(args, "-O", "check", "lamtest")...).Run(); err != nil {
		t.Fatalf("no shared master left: %v", err)
	}
}

func splitHostPortForTest(t *testing.T, addr string) (string, string) {
	t.Helper()
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[:i], addr[i+1:]
		}
	}
	t.Fatalf("no port in %q", addr)
	return "", ""
}

// The ssh used is the one the login shell finds first, not the first on
// lam's own PATH: a window started from the desktop has a shorter PATH.
func TestSSHBinaryComesFromTheLoginShell(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "mine")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mine, "ssh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shell := filepath.Join(dir, "shell")
	script := "#!/bin/sh\nPATH=" + mine + ":/usr/bin:/bin\neval \"$2\"\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	sshBinaryOnce, sshBinaryPath = sync.Once{}, ""
	t.Cleanup(func() { sshBinaryOnce, sshBinaryPath = sync.Once{}, "" })
	got, err := sshBinary()
	if err != nil || got != filepath.Join(mine, "ssh") {
		t.Fatalf("sshBinary() = %q, %v; want the login shell's", got, err)
	}
	if !strings.Contains(sshLoginCommand("box"), "'"+filepath.Join(mine, "ssh")+"'") {
		t.Errorf("the login pane runs another ssh: %s", sshLoginCommand("box"))
	}
}
