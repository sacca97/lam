package app

import (
	"encoding/json"
	"net"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestResumeCommand(t *testing.T) {
	for command, want := range map[string]string{
		"claude":                        "claude --continue",
		"claude --permission-mode auto": "claude --continue --permission-mode auto",
		"claude --permission-mode auto --continue": "claude --permission-mode auto --continue",
		`claude --add-dir "/tmp/my dir"`:           `claude --continue --add-dir "/tmp/my dir"`,
		"codex":                                    "codex resume --last",
		"codex --approve-for-me":                   "codex resume --last --approve-for-me",
		"codex resume --last --approve-for-me":     "codex resume --last --approve-for-me",
		"pi":                                       "pi --continue",
		"pi --continue":                            "pi --continue",
		"opencode":                                 "opencode --continue",
		"omp":                                      "omp --continue",
		"agy":                                      "agy --continue",
		"agy --mode auto":                          "agy --continue --mode auto",
		"agy --conversation abc":                   "agy --conversation abc",
		`exec "${SHELL:-/bin/sh}" -l -i`:           `exec "${SHELL:-/bin/sh}" -l -i`,
		"htop":                                     "htop",
		`claude "fix the tests"`:                   "claude --continue",
		`claude --model opus "fix the tests"`:      "claude --continue --model opus",
		`claude --add-dir /x -- fix it`:            "claude --continue --add-dir /x",
		`codex --prompt 'fix it' --full-auto`:      "codex resume --last --full-auto",
	} {
		if got := resumeCommand(command); got != want {
			t.Errorf("resumeCommand(%q) = %q, want %q", command, got, want)
		}
		if again := resumeCommand(want); again != want {
			t.Errorf("resuming %q again gives %q", want, again)
		}
	}
}

func TestManifestLifecycle(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	manifestRecord(manifestEntry{Name: "a", CWD: "/x", Command: "claude"})
	manifestRecord(manifestEntry{Name: "b", CWD: "/y", Command: "pi"})
	manifestRecord(manifestEntry{Name: "term-a-1", CWD: "/x", Command: "sh"}) // scratch terminal: ignored
	manifestRename("a", "c")
	manifestForget("b")
	got := readManifest()
	if len(got) != 1 || got[0].Name != "c" || got[0].CWD != "/x" {
		t.Fatalf("manifest = %#v", got)
	}
	created := got[0].Created
	manifestRecord(manifestEntry{Name: "c", CWD: "/x", Command: "claude --continue"})
	got = readManifest()
	if len(got) != 1 || got[0].Command != "claude --continue" || !reflect.DeepEqual(got[0].Created, created) {
		t.Fatalf("upsert changed order or lost the command: %#v", got)
	}
}

func TestRemoteRestoreOps(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LAM_SOCKET_DIR", t.TempDir())
	manifestRecord(manifestEntry{Name: "keep", CWD: "/gone", Command: "pi"})
	manifestRecord(manifestEntry{Name: "drop", CWD: "/tmp", Command: "pi"})

	// What a client on another machine asks the server.
	s := newLamServer()
	ask := func(req request, payload any, into any) {
		t.Helper()
		data, _ := json.Marshal(payload)
		resp, err := s.answer(req, data)
		if err != nil {
			t.Fatal(err)
		}
		if into != nil {
			if err := json.Unmarshal(resp, into); err != nil {
				t.Fatal(err)
			}
		}
	}
	var entries []manifestEntry
	ask(reqRestorable, nil, &entries)
	if len(entries) != 2 {
		t.Fatalf("restorable = %#v", entries)
	}
	ask(reqDiscardRestorable, []string{"drop"}, nil)
	// A directory that no longer exists is reported and forgotten, and names
	// outside the request are left alone.
	var got restoreResult
	ask(reqRestore, []string{"keep", "unknown"}, &got)
	if got.Restored != 0 || len(got.Failures) != 1 {
		t.Fatalf("restore = %#v", got)
	}
	if left := readManifest(); len(left) != 0 {
		t.Fatalf("manifest = %#v", left)
	}
}

func TestRestoreReplyAfterInitialDeadline(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	addr := &net.UnixAddr{Name: filepath.Join(shortTempDir(t), "restore.sock"), Net: "unix"}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := server.SetDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	newLamServer().respond(server, reqRestore, []byte("[]"))
	server.Close()
	data, err := readAnswer(client)
	if err != nil {
		t.Fatal(err)
	}
	var result restoreResult
	if err := json.Unmarshal(data, &result); err != nil || result.Restored != 0 || len(result.Failures) != 0 {
		t.Fatalf("restore reply %s, error %v", data, err)
	}
}

func TestLauncherCmdStartsAgentsInAutoMode(t *testing.T) {
	for launcher, want := range map[string]string{
		"claude": "claude --permission-mode auto",
		"codex":  "codex --approve-for-me",
		"agy":    "agy --mode auto",
		"pi":     "pi",
	} {
		if got := launcherCmd(launcher); got != want {
			t.Errorf("launcherCmd(%q) = %q, want %q", launcher, got, want)
		}
	}
}

func TestRestoreResumesTheAgentSeenInThePane(t *testing.T) {
	shell := manifestEntry{Command: fallbackShellCommand}
	if got := shell.restoreCommand(); got != fallbackShellCommand {
		t.Fatalf("a plain shell comes back as %q", got)
	}
	shell.Agent = "claude --model opus"
	if got := shell.restoreCommand(); got != "claude --continue --model opus" {
		t.Fatalf("the agent in the shell comes back as %q", got)
	}
}

// An edit queued under a lock lands before one made after it: a rename and
// then a forget of the new name leave nothing behind.
func TestManifestEditsLandInOrder(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	manifestRecord(manifestEntry{Name: "old", CWD: "/", Command: "sh"})
	manifestRename("old", "new") // queued, not waited for
	manifestSetAgentSession("new", agentSession{Agent: claudeAgent, ID: "x"})
	manifestForget("new")
	if got := readManifest(); len(got) != 0 {
		t.Fatalf("manifest = %+v, want empty", got)
	}
	manifestRecord(manifestEntry{Name: "a", CWD: "/", Command: "sh"})
	manifestRename("a", "b")
	if got := readManifest(); len(got) != 1 || got[0].Name != "b" {
		t.Fatalf("manifest = %+v, want the renamed entry", got)
	}
}
