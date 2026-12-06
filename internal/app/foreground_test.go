package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProgramName(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
	}{
		{nil, ""},
		{[]string{"/usr/bin/claude", "--continue"}, "claude"},
		{[]string{"-zsh"}, "zsh"},
		{[]string{"/bin/zsh", "-l", "-i"}, "zsh"},
		{[]string{"node", "--no-warnings", "/opt/lib/node_modules/pi/bin/pi.js"}, "pi"},
		{[]string{"/bin/sh", "/home/u/bin/codex"}, "codex"},
		{[]string{"sh", "-c", "claude; exec zsh"}, "sh"},
		{[]string{"vim", "x.go"}, "vim"},
	} {
		if got := programName(c.argv); got != c.want {
			t.Errorf("programName(%q) = %q, want %q", c.argv, got, c.want)
		}
	}
	if paneAgent("zsh", "claude") != "" || paneAgent("", "claude --continue") != "claude" || paneAgent("codex", fallbackShellCommand) != "codex" {
		t.Fatal("paneAgent")
	}
}

// An agent started inside a session is recognised from the foreground of its
// terminal, whatever the session was started with.
func TestSessionShowsTheAgentInFront(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	agent := filepath.Join(dir, "codex")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := nativeBackend{}
	if err := b.Create("lam-fg", dir, "sleep 0.1; "+agent+"; sleep 30"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "lam-fg")
	var s sessionInfo
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		s = findSession(t, b, "lam-fg")
		if s.Command == "codex" {
			break
		}
	}
	if s.Command != "codex" || s.Shell {
		t.Fatalf("session = command %q shell %v, want the codex agent", s.Command, s.Shell)
	}
}

func TestCommandLine(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
	}{
		{nil, ""},
		{[]string{"/usr/bin/claude", "--continue"}, "claude --continue"},
		{[]string{"node", "--no-warnings", "/opt/pi/bin/pi.js", "--model", "x y"}, "pi --model 'x y'"},
		{[]string{"codex", "fix it's bug"}, `codex 'fix it'\''s bug'`},
	} {
		if got := commandLine(c.argv); got != c.want {
			t.Errorf("commandLine(%q) = %q, want %q", c.argv, got, c.want)
		}
	}
}
