package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestResumeSessionCommand(t *testing.T) {
	const id = "0b3c-41:x.y"
	for _, c := range []struct {
		command string
		agent   agentKind
		want    string // "" when the conversation is not the command's
	}{
		{"claude", claudeAgent, "claude --resume " + id},
		{"claude --permission-mode auto", claudeAgent, "claude --resume " + id + " --permission-mode auto"},
		{"claude --continue --model opus", claudeAgent, "claude --resume " + id + " --model opus"},
		{"claude -c --model opus", claudeAgent, "claude --resume " + id + " --model opus"},
		{"claude --resume old -r other --model x", claudeAgent, "claude --resume " + id + " --model x"},
		{`claude --model opus "fix the tests"`, claudeAgent, "claude --resume " + id + " --model opus"},
		{"codex", codexAgent, "codex resume " + id},
		{"codex resume --last --approve-for-me", codexAgent, "codex resume " + id + " --approve-for-me"},
		{"codex resume old -m o3", codexAgent, "codex resume " + id + " -m o3"},
		{"codex -c model=o3", codexAgent, "codex resume " + id + " -c model=o3"},
		{"pi --continue --model x", piAgent, "pi --session " + id + " --model x"},
		{"pi --session old -s other", piAgent, "pi --session " + id},
		{"omp --resume=old --model x", ompAgent, "omp --resume=" + id + " --model x"},
		{"omp -c", ompAgent, "omp --resume=" + id},
		{"opencode -s old", opencodeAgent, "opencode --session " + id},
		{"agy --mode auto --conversation old", agyAgent, "agy --conversation " + id + " --mode auto"},
		{"agy -c -- do it", agyAgent, "agy --conversation " + id},
		{"claude", codexAgent, ""},
		{"htop", claudeAgent, ""},
	} {
		got, ok := resumeSessionCommand(c.command, &agentSession{Agent: c.agent, ID: id})
		if !ok {
			got = ""
		}
		if got != c.want {
			t.Errorf("resumeSessionCommand(%q, %v) = %q, want %q", c.command, c.agent, got, c.want)
		}
	}
	if got, _ := resumeSessionCommand("pi", &agentSession{Agent: piAgent, ID: "/home/a b/s.jsonl"}); got != `pi --session '/home/a b/s.jsonl'` {
		t.Errorf("a pi session file is %q", got)
	}
	if _, ok := resumeSessionCommand("claude", nil); ok {
		t.Error("resumed with no conversation")
	}
}

func TestRestoreCommandUsesTheAgentsConversation(t *testing.T) {
	s := &agentSession{Agent: claudeAgent, ID: "abc"}
	for _, c := range []struct {
		entry manifestEntry
		want  string
	}{
		{manifestEntry{Command: "sh", Agent: "claude --model x", AgentSession: s}, "claude --resume abc --model x"},
		{manifestEntry{Command: "claude", AgentSession: s}, "claude --resume abc"},
		{manifestEntry{Command: "sh", Agent: "pi", AgentSession: s}, "pi --continue"},
		{manifestEntry{Command: "claude"}, "claude --continue"},
	} {
		if got := c.entry.restoreCommand(); got != c.want {
			t.Errorf("restoreCommand(%+v) = %q, want %q", c.entry, got, c.want)
		}
	}
}

// A conversation is kept while its agent stays in front, and forgotten
// once another agent or the shell is.
func TestManifestForgetsAnotherAgentsConversation(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	manifestRecord(manifestEntry{Name: "a", CWD: "/x", Command: "sh"})
	manifestSetAgentSession("a", agentSession{Agent: claudeAgent, ID: "abc"})
	manifestSetAgent("a", "claude --model x")
	if e := readManifest()[0]; e.AgentSession == nil || e.AgentSession.ID != "abc" {
		t.Fatalf("the same agent lost its conversation: %+v", e)
	}
	manifestSetAgent("a", "codex")
	if e := readManifest()[0]; e.AgentSession != nil {
		t.Fatalf("codex kept claude's conversation: %+v", e)
	}
	manifestSetAgentSession("a", agentSession{Agent: codexAgent, ID: "abc"})
	manifestSetAgent("a", "")
	if e := readManifest()[0]; e.AgentSession != nil {
		t.Fatalf("the shell kept codex's conversation: %+v", e)
	}
}

func TestValidAgentSession(t *testing.T) {
	for _, c := range []struct {
		agent agentKind
		id    string
		ok    bool
	}{
		{claudeAgent, "4f1c-9a.b:c_d", true},
		{claudeAgent, "", false},
		{claudeAgent, "a b", false},
		{claudeAgent, "a;rm -rf", false},
		{claudeAgent, "--dangerously-skip-permissions", false},
		{claudeAgent, "/home/x/s.jsonl", false},
		{claudeAgent, strings.Repeat("a", 129), false},
		{piAgent, "/home/x/s.jsonl", true},
		{ompAgent, "/home/x/a b.jsonl", true},
		{piAgent, "relative/s.jsonl", false},
		{piAgent, "/x\n", false},
	} {
		if got := validAgentSession(c.agent, c.id); got != c.ok {
			t.Errorf("validAgentSession(%v, %q) = %v", c.agent, c.id, got)
		}
	}
}

func TestAgyConversation(t *testing.T) {
	const id = "23887596-b1c1-4360-aa11-e39edc7220ab"
	for paths, want := range map[string]string{
		"/dev/null /home/u/.gemini/antigravity-cli/presence/" + id + ".lock": id,
		"/home/u/.gemini/antigravity-cli/brain/" + id + ".lock":              "",
		"/home/u/.gemini/antigravity-cli/presence/" + id:                     "",
		"/home/u/.gemini/antigravity-cli/presence/a b.lock":                  "",
		"": "",
	} {
		if got := agyConversation(strings.Fields(paths)); got != want {
			t.Errorf("agyConversation(%q) = %q, want %q", paths, got, want)
		}
	}
}

// The open files of a process holding a presence-like lock show its
// conversation.
func TestProcessOpenFilesShowAgysConversation(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "antigravity-cli", "presence", "c0ffee-1.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := agyConversation(processOpenFiles(os.Getpid())); got != "c0ffee-1" {
		t.Fatalf("conversation of this process = %q", got)
	}
}

func TestHostEnvNamesTheReportSocket(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "theirs")
	env := hostEnv(nil, "p1", "tok")
	for _, want := range []string{"HERDR_ENV=1", "HERDR_SOCKET_PATH=" + reportSocket(), "HERDR_PANE_ID=p1"} {
		if !slices.Contains(env, want) {
			t.Errorf("%s missing from %v", want, env)
		}
	}
	if slices.Contains(env, "HERDR_PANE_ID=theirs") {
		t.Error("the inherited pane ID was kept")
	}
}

// sendReport sends one request to the report socket at path, as herdr's
// integrations do, and checks the reply.
func sendReport(t *testing.T, path string, req map[string]any) {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	data, _ := json.Marshal(req)
	if _, err := conn.Write(append(data, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("no reply: %v", err)
	}
	var reply map[string]any
	if err := json.Unmarshal(line, &reply); err != nil {
		t.Fatal(err)
	}
	if reply["id"] != req["id"] || reply["result"] == nil {
		t.Fatalf("reply %s to %s", line, data)
	}
}

func sessionReport(pane, agent string, seq int, id string) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("herdr:%s:%d", agent, seq), "method": "pane.report_agent_session",
		"params": map[string]any{"pane_id": pane, "source": "herdr:" + agent, "agent": agent, "seq": seq, "agent_session_id": id},
	}
}

func manifestSession(t *testing.T, name string) *agentSession {
	t.Helper()
	for _, e := range readManifest() {
		if e.Name == name {
			return e.AgentSession
		}
	}
	t.Fatalf("%s is not in the restore list", name)
	return nil
}

// A session's agent reports its conversation as herdr's hooks do: it lands
// in the restore list for that session, and only the newest valid report
// for a known pane counts.
func TestAgentReportsItsConversation(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	name := fmt.Sprintf("lam-report-%d", os.Getpid())
	if err := localClient.Create(name, dir, "env > "+shellQuote(envFile)+"; sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, name)
	var pane, socket string
	waitFor(t, "the session's environment", 5*time.Second, func() bool {
		data, _ := os.ReadFile(envFile)
		for line := range strings.Lines(string(data)) {
			k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch k {
			case "HERDR_PANE_ID":
				pane = v
			case "HERDR_SOCKET_PATH":
				socket = v
			}
		}
		return strings.Contains(string(data), "HERDR_ENV=1\n") && pane != "" && socket != ""
	})
	if socket != reportSocket() {
		t.Fatalf("HERDR_SOCKET_PATH = %s, want %s", socket, reportSocket())
	}

	sendReport(t, socket, sessionReport(pane, "claude", 5, "first"))
	sendReport(t, socket, sessionReport(pane, "claude", 3, "older"))
	sendReport(t, socket, sessionReport(pane, "claude", 6, "not an id"))
	sendReport(t, socket, sessionReport("another-pane", "claude", 7, "elsewhere"))
	sendReport(t, socket, sessionReport(pane, "htop", 8, "unknown-agent"))
	sendReport(t, socket, map[string]any{
		"id": "state", "method": "pane.report_agent",
		"params": map[string]any{"pane_id": pane, "source": "herdr:pi", "agent": "pi", "seq": 9, "state": "idle"},
	})
	if got := manifestSession(t, name); got == nil || *got != (agentSession{Agent: claudeAgent, ID: "first"}) {
		t.Fatalf("conversation = %+v, want claude's first", got)
	}
	sendReport(t, socket, sessionReport(pane, "claude", 10, "second"))
	e := manifestEntry{Command: "claude --permission-mode auto", AgentSession: manifestSession(t, name)}
	if got := e.restoreCommand(); got != "claude --resume second --permission-mode auto" {
		t.Fatalf("restore command = %q", got)
	}
}

// The report socket goes on answering when a newer server takes over.
func TestHandoffKeepsTheReportSocket(t *testing.T) {
	old := oldTestServer(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old.startReports()
	if err := localClient.Create("rep", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	pane := old.find("rep").metaSnapshot().Pane
	sendReport(t, reportSocket(), sessionReport(pane, "codex", 1, "before"))

	s := takeOverInProcess(t, old)
	defer killAndWait(t, localClient, "rep")
	if s.reports == nil {
		t.Fatal("the report socket was not handed over")
	}
	s.startReports()
	sendReport(t, reportSocket(), sessionReport(pane, "codex", 1, "stale"))
	sendReport(t, reportSocket(), sessionReport(pane, "codex", 2, "after"))
	if got := manifestSession(t, "rep"); got == nil || got.ID != "after" {
		t.Fatalf("conversation after the handoff = %+v", got)
	}
}
