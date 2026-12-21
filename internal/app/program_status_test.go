package app

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func reportHost(t *testing.T) *hostSession {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	h := newHostSessionState(sessionMeta{Name: "x", PID: os.Getpid()}, nil, 80, 24)
	h.resumeToken = "the-token-of-this-pane-xx"
	if err := h.openTerminal(""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.closeTerminal)
	return h
}

func TestProgramStatus(t *testing.T) {
	h := reportHost(t)
	now := time.Now()
	var w statusWatch
	step := func(report string, agent agentKind, want agentState, done bool) {
		t.Helper()
		if report != "" {
			h.output([]byte("\x1b]7501;" + report + "\x1b\\"))
		}
		h.unread.Store(false)
		if got := h.reportedState(&w, agent, now); got != want || h.unread.Load() != done {
			t.Fatalf("%q with %v in front: %v, done %v; want %v, %v", report, agent, got, h.unread.Load(), want, done)
		}
	}
	step("state=working:app=codex", noAgent, agentUnknown, false) // before the agent is seen in front
	step("", codexAgent, agentWorking, false)
	step("state=blocked:kind=permission:id=startup/trust", codexAgent, agentBlocked, false)
	step("state=clear:id=startup", codexAgent, agentWorking, false)
	step("state=done:app=codex", codexAgent, agentIdle, true)
	step("", codexAgent, agentIdle, false) // said once
	step("state=idle:app=codex", codexAgent, agentIdle, false)
	step("state=working:app=codex", codexAgent, agentWorking, false)
	step("state=idle:app=codex", codexAgent, agentIdle, false) // interrupted
	step("state=working:app=terraform", codexAgent, agentUnknown, false)
	step("state=error:app=codex:msg="+base64.StdEncoding.EncodeToString([]byte("no network")), codexAgent, agentIdle, true)
	if n := h.notice.Load(); n == nil || n.Text != "Failed: no network" {
		t.Fatalf("notice %+v", n)
	}
	step("state=clear", codexAgent, agentUnknown, false)
	step("state=working:app=claude-code", claudeAgent, agentWorking, false)
	step("state=working:app=opencode", opencodeAgent, agentWorking, false)
	step("state=idle:app=opencode", opencodeAgent, agentIdle, true) // how it ends a turn
	// The agent gone, its reports go; older text says nothing of a new one.
	for range agentMissConfirmLoss {
		h.reportedState(&w, noAgent, now)
	}
	step("", opencodeAgent, agentUnknown, false)
	w = statusWatch{}
	step("state=working", noAgent, agentUnknown, false)
	now = now.Add(time.Minute)
	step("", piAgent, agentUnknown, false)

	for i := range 200 {
		h.output(fmt.Appendf(nil, "\x1b]7501;state=working:id=n%d\x07", i))
	}
	if len(h.statuses) != maxStatusRecords {
		t.Fatalf("%d records kept", len(h.statuses))
	}
}

// signedResume is a report of a command, "" to clear, signed with token.
func signedResume(token string, pid int, at time.Time, argv ...string) string {
	body := fmt.Sprintf("pid=%d:time=%d:", pid, at.Unix())
	if len(argv) == 0 {
		body += "clear=1"
	} else {
		words := make([]string, len(argv))
		for i, a := range argv {
			words[i] = base64.StdEncoding.EncodeToString([]byte(a))
		}
		body += "argv=" + strings.Join(words, ",")
	}
	return fmt.Sprintf("\x1b]7577;%s:mac=%x\x1b\\", body, sha256.Sum256([]byte(body+":"+token)))
}

func TestProgramResume(t *testing.T) {
	h := reportHost(t)
	manifestRecord(manifestEntry{Name: "x", Command: "codex"})
	me, now, tok := os.Getpid(), time.Now(), h.resumeToken
	step := func(what, report string, agent agentKind, want string) {
		t.Helper()
		half := len(report) / 2 // a read can end anywhere
		h.output([]byte(report[:half]))
		h.output([]byte(report[half:]))
		h.noteResumeReports(agent)
		got := ""
		if s := readManifest()[0].AgentSession; s != nil {
			got = s.ID
		}
		if got != want {
			t.Fatalf("%s: conversation %q, want %q", what, got, want)
		}
	}
	step("before the agent is seen", signedResume(tok, me, now, "/opt/bin/codex", "resume", "one", "--no-daemon"), noAgent, "")
	step("seen", "", codexAgent, "one")
	step("wrong token", signedResume("other", me, now, "codex", "resume", "bad"), codexAgent, "one")
	step("altered", strings.Replace(signedResume(tok, me, now, "codex", "resume", "bad"), "argv=", "argw=", 1), codexAgent, "one")
	step("replayed late", signedResume(tok, me, now.Add(-2*time.Minute), "codex", "resume", "bad"), codexAgent, "one")
	step("older", signedResume(tok, me, now.Add(-time.Second), "codex", "resume", "bad"), codexAgent, "one")
	step("a process elsewhere", signedResume(tok, 1, now, "codex", "resume", "bad"), codexAgent, "one")
	step("another agent it runs", signedResume(tok, me, now, "pi", "--session", "bad"), codexAgent, "one")
	step("the next one", signedResume(tok, me, now, "codex", "resume", "two"), codexAgent, "two")
	step("not an ID", signedResume(tok, me, now, "codex", "resume", "$(reboot)"), codexAgent, "")
	step("a file", signedResume(tok, me, now, "/x/omp", "--restore", "/s/a b.jsonl", "--cwd", "/y"), ompAgent, "/s/a b.jsonl")
	step("cleared", signedResume(tok, me, now), ompAgent, "")
}

func TestHostEnvGivesEachPaneItsOwnResumeToken(t *testing.T) {
	env := hostEnv([]string{resumeTokenVar + "=outer"}, "p", "mine")
	if slices.Contains(env, resumeTokenVar+"=outer") || !slices.Contains(env, resumeTokenVar+"=mine") {
		t.Fatalf("environment %v", env)
	}
}

// An agent's own report shows as its session's state, survives a handoff,
// and the terminal says it takes reports.
func TestReportedStateShowsAndIsHandedOver(t *testing.T) {
	old := oldTestServer(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	bin := t.TempDir()
	script := "#!/bin/sh\nstty raw -echo\nprintf '\\033]7501;?\\033\\\\'\nhead -c 7 | grep -q 7501 && printf '\\033]7501;state=blocked:app=codex\\033\\\\'\nsleep 60\n"
	if err := os.WriteFile(bin+"/codex", []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := localClient.Create("rep", t.TempDir(), "PATH="+bin+":$PATH; codex; sleep 60"); err != nil {
		t.Fatal(err)
	}
	blocked := func() bool {
		l, _ := localClient.List()
		return len(l) == 1 && l[0].Activity == agentBlocked && !l[0].WaitingSince.IsZero()
	}
	waitUntil(t, "blocked", blocked)
	token := old.find("rep").resumeToken
	s := takeOverInProcess(t, old)
	defer killAndWait(t, localClient, "rep")
	h := s.find("rep")
	if h.resumeToken != token || token == "" {
		t.Error("the token was not handed over")
	}
	time.Sleep(300 * time.Millisecond) // several looks
	if !blocked() {
		t.Error("the state was lost in the handoff")
	}
}
