package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

type cliSessionTestBackend struct {
	sessions []sessionInfo
	created  sessionInfo
}

func (*cliSessionTestBackend) Name() string { return "cli-test" }
func (b *cliSessionTestBackend) Create(name, cwd, command string) error {
	b.created = sessionInfo{Name: name, CWD: cwd, Command: command}
	return nil
}
func (*cliSessionTestBackend) AttachCmd(string) *exec.Cmd { return exec.Command("true") }
func (b *cliSessionTestBackend) List() ([]sessionInfo, error) {
	return append([]sessionInfo(nil), b.sessions...), nil
}
func (*cliSessionTestBackend) Kill(string) error              { return nil }
func (*cliSessionTestBackend) History(string) (string, error) { return "", nil }
func (*cliSessionTestBackend) Send(string, string) error      { return nil }

func TestParseSessionStartArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    cliSessionRequest
		wantErr bool
	}{
		{name: "defaults", want: cliSessionRequest{}},
		{
			name: "provider then positional working directory",
			args: []string{"codex", "./repo"},
			want: cliSessionRequest{Provider: "codex", Path: "./repo"},
		},
		{
			name: "provider command after working directory",
			args: []string{"claude", "../repo", "--cmd", "--resume", "last"},
			want: cliSessionRequest{Provider: "claude", Path: "../repo", Command: []string{"--resume", "last"}},
		},
		{
			name: "explicit path and name before command",
			args: []string{"--name", "review", "--path", "/tmp/repo", "codex", "--cmd", "resume"},
			want: cliSessionRequest{Provider: "codex", Path: "/tmp/repo", Name: "review", Command: []string{"resume"}},
		},
		{name: "path alone starts shell", args: []string{"./repo"}, want: cliSessionRequest{Path: "./repo"}},
		{name: "generic command uses cmd option", args: []string{"./repo", "--cmd", "echo", "two words"}, want: cliSessionRequest{Path: "./repo", Command: []string{"echo", "two words"}}},
		{name: "command without provider", args: []string{"--cmd", "echo", "hello"}, want: cliSessionRequest{Command: []string{"echo", "hello"}}},
		{name: "path repeated", args: []string{"--path", "repo", "--path", "other"}, wantErr: true},
		{name: "unknown option", args: []string{"--fast"}, wantErr: true},
		{name: "missing cmd", args: []string{"codex", "--cmd"}, wantErr: true},
		{name: "unexpected positional", args: []string{"codex", "repo", "extra"}, wantErr: true},
		{name: "duplicate provider", args: []string{"codex", "claude"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseSessionStartArgs(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseSessionStartArgs() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parseSessionStartArgs() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestCreateCLISessionWithoutCommandStartsShellInCurrentDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	previous := selectedBackend
	backend := &cliSessionTestBackend{}
	setBackend(backend)
	t.Cleanup(func() { setBackend(previous) })

	created, err := createCLISession(cliSessionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != backend.created.Name || created.CWD != dir {
		t.Fatalf("created session info = %#v, want created shell in %q", created, dir)
	}
	if backend.created.CWD != dir {
		t.Fatalf("created cwd = %q, want %q", backend.created.CWD, dir)
	}
	if backend.created.Name != generatedSessionName("shell", nil) {
		t.Fatalf("created name = %q, want shell name for %q", backend.created.Name, dir)
	}
	if backend.created.Command != fallbackShellCommand {
		t.Fatalf("created command = %q, want fallback shell %q", backend.created.Command, fallbackShellCommand)
	}
	if _, err := os.Stat(filepath.Join(stateDir(), "launcher")); !os.IsNotExist(err) {
		t.Fatalf("shell session should not change last-used provider, stat error = %v", err)
	}
}

func TestCreateCLISessionRunsProviderCommandWithExtraArgs(t *testing.T) {
	dir := t.TempDir()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	previous := selectedBackend
	backend := &cliSessionTestBackend{}
	setBackend(backend)
	t.Cleanup(func() { setBackend(previous) })

	if _, err := createCLISession(cliSessionRequest{Provider: "codex", Command: []string{"resume", "--last"}, Path: dir, Name: "review"}); err != nil {
		t.Fatal(err)
	}
	if backend.created.Name != "review" || backend.created.CWD != dir {
		t.Fatalf("created session = %#v, want name review in %q", backend.created, dir)
	}
	if want := "'codex' 'resume' '--last'"; backend.created.Command != want {
		t.Fatalf("created command = %q, want %q", backend.created.Command, want)
	}
}

func TestSessionCommandPreservesShellTextAndArgumentBoundaries(t *testing.T) {
	if got, want := sessionCommand([]string{"my command"}), "my command"; got != want {
		t.Fatalf("single command = %q, want %q", got, want)
	}
	if got, want := sessionCommand([]string{"echo", "two words", "it's fine"}), `'echo' 'two words' 'it'\''s fine'`; got != want {
		t.Fatalf("quoted argv command = %q, want %q", got, want)
	}
}

func TestGeneratedSessionNameAvoidsCollisions(t *testing.T) {
	sessions := []sessionInfo{{Name: "session"}, {Name: "session-1"}}
	if got, want := generatedSessionName("session", sessions), "session-2"; got != want {
		t.Fatalf("generatedSessionName() = %q, want %q", got, want)
	}
}

func TestLauncherSessionNameIsTheTool(t *testing.T) {
	for _, tc := range []struct {
		launcher, cwd string
		taken         []string
		want          string
	}{
		{"claude", "/home/me/Projects/os-findmy", nil, "claude"},
		{"claude", "/home/me/Projects/os-findmy", []string{"claude"}, "claude-1"},
		{"claude", "/elsewhere", []string{"claude", "claude-1"}, "claude-2"},
		{"codex", "/home/me/Projects/os-findmy", []string{"claude"}, "codex"},
		{"claude", "Projects/test", []string{"claude-os-findmy"}, "claude"},
		{"terminal", "/srv/app/", nil, "shell"},
	} {
		var sessions []sessionInfo
		for _, name := range tc.taken {
			sessions = append(sessions, sessionInfo{Name: name})
		}
		if got := launcherSessionName(tc.launcher, sessions); got != tc.want {
			t.Errorf("launcherSessionName(%q, %q, %v) = %q, want %q", tc.launcher, tc.cwd, tc.taken, got, tc.want)
		}
	}
}

func TestWizardTextEditingPreservesUTF8AndCursor(t *testing.T) {
	input := []byte("a界")
	input, cursor := insertWizardText(input, 1, "x")
	if got := string(input); got != "ax界" || cursor != 2 {
		t.Fatalf("insertWizardText = %q at %d, want ax界 at 2", got, cursor)
	}
	input, cursor = backspaceWizardText(input, cursor)
	if got := string(input); got != "a界" || cursor != 1 {
		t.Fatalf("backspaceWizardText = %q at %d, want a界 at 1", got, cursor)
	}
	input, cursor = deleteWizardText(input, cursor)
	if got := string(input); got != "a" || cursor != 1 {
		t.Fatalf("deleteWizardText = %q at %d, want a at 1", got, cursor)
	}
}

func TestInsertWizardTextIsBounded(t *testing.T) {
	input, cursor := []byte(nil), 0
	for i := 0; i < 1_000_000; i++ {
		input, cursor = insertWizardText(input, cursor, "x")
	}
	if len(input) > maxFieldBytes || cursor != len(input) {
		t.Fatalf("field grew to %d bytes, cursor %d", len(input), cursor)
	}
}

func TestInstalledLaunchersIncludesOnlySupportedCommandsOnPath(t *testing.T) {
	binDir := t.TempDir()
	for _, name := range []string{"claude", "opencode", "pig"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	if got, want := installedLaunchers(), []string{"claude", "opencode"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("installedLaunchers() = %#v, want %#v", got, want)
	}
}

func TestRemoteLauncherListOperation(t *testing.T) {
	binDir := t.TempDir()
	for _, name := range []string{"pi", "codex", "pig"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	response := dispatchRemoteRequest(remoteRequest{Op: "launchers"})
	if response.Error != "" {
		t.Fatalf("launchers returned error: %s", response.Error)
	}
	if want := []string{"codex", "pi"}; !reflect.DeepEqual(response.Launchers, want) {
		t.Fatalf("remote launchers = %#v, want %#v", response.Launchers, want)
	}
}

func TestCompleteSessionDirsUsesSelectedBaseAndOnlyDirectories(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"Alpha", "Alpine", ".archive", "nested/Child"} {
		if err := os.MkdirAll(filepath.Join(base, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "Alphanumeric"), []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}

	matches, err := completeSessionDirs("Al", base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Alpha/", "Alpine/"}; !reflect.DeepEqual(matches, want) {
		t.Fatalf("completeSessionDirs(Al) = %#v, want %#v", matches, want)
	}

	matches, err = completeSessionDirs("nested/Ch", base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"nested/Child/"}; !reflect.DeepEqual(matches, want) {
		t.Fatalf("completeSessionDirs(nested/Ch) = %#v, want %#v", matches, want)
	}

	matches, err = completeSessionDirs(".", base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".archive/"}; !reflect.DeepEqual(matches, want) {
		t.Fatalf("completeSessionDirs(.) = %#v, want %#v", matches, want)
	}
}

func TestRemoteDirectoryCompletionOperation(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "remote-project"), 0o755); err != nil {
		t.Fatal(err)
	}
	response := dispatchRemoteRequest(remoteRequest{Op: "complete-dir", Path: "remote", Base: base})
	if response.Error != "" {
		t.Fatalf("complete-dir returned error: %s", response.Error)
	}
	if want := []string{"remote-project/"}; !reflect.DeepEqual(response.Directories, want) {
		t.Fatalf("remote directory completions = %#v, want %#v", response.Directories, want)
	}
}

func TestSessionPhase(t *testing.T) {
	for _, c := range []struct {
		s    sessionInfo
		want sessionPhase
	}{
		{sessionInfo{}, stateIdle},
		{sessionInfo{Activity: activityQuiet}, stateIdle},
		{sessionInfo{Activity: activityActive}, stateWorking},
		{sessionInfo{Unread: true}, stateUnread},
		{sessionInfo{Unread: true, Activity: activityActive}, stateUnread}, // finished and working again: still waiting for you
	} {
		if got := c.s.Phase(); got != c.want {
			t.Errorf("%+v: phase %v, want %v", c.s, got, c.want)
		}
	}
	if (sessionInfo{Unread: true, Activity: activityActive}).Working() != true {
		t.Error("an unread session that works again is still working")
	}
}

func TestLsJSONCarriesState(t *testing.T) {
	var b bytes.Buffer
	err := writeLs(&b, []sessionInfo{{Name: "a", Activity: activityActive}, {Name: "b", Unread: true}, {Name: "c"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"working", "unread", "idle"} {
		if got[i]["state"] != want {
			t.Errorf("%v: state %v, want %s", got[i]["name"], got[i]["state"], want)
		}
		for _, old := range []string{"name", "cwd", "command", "unread", "shell"} {
			if _, ok := got[i][old]; !ok {
				t.Errorf("field %q went missing from lam ls --json", old)
			}
		}
	}
}

func TestSidebarRowsGroupSessionsByProject(t *testing.T) {
	sessions := []sessionInfo{
		{Name: "claude-a", CWD: "/w/alpha"},
		{Name: "opencode-a", CWD: "/w/alpha"},
		{Name: "claude-b", CWD: "/w/beta"},
	}
	sort.Slice(sessions, func(i, j int) bool { return sessionLess(sessions[i], sessions[j]) })
	rows := buildSidebarRows(sessions, false, nil, 0)
	var got []string
	for _, r := range rows {
		if r.header {
			got = append(got, fmt.Sprintf("%s(%d)", r.label, r.count))
		} else {
			got = append(got, sessions[r.session].Name)
		}
	}
	want := "alpha(2) claude-a opencode-a beta(1) claude-b"
	if strings.Join(got, " ") != want {
		t.Fatalf("rows = %q, want %q", strings.Join(got, " "), want)
	}
	if rows := buildSidebarRows(sessions, true, nil, 0); len(rows) != 3 || rows[0].header {
		t.Fatalf("collapsed sidebar should list sessions only: %+v", rows)
	}
}

// As herdr names panes: a terminal after its folder, agent-folder once an
// agent runs, numbered by age only when the name is shared on a machine.
func TestSessionsAreNamedAfterTheirFolderAndAgent(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 1, 1, 0, m, 0, 0, time.UTC) }
	list := []sessionInfo{
		{Name: "shell", CWD: "/home/u/api", Shell: true, Command: "zsh", Created: at(1)},
		{Name: "shell-2", CWD: "/home/u/api", Command: "claude", Created: at(3)},
		{Name: "shell-1", CWD: "/home/u/api", Command: "claude", Created: at(2)},
		{Name: "shell-3", CWD: "/home/u/web", Command: "codex", Created: at(4)},
		{Name: "shell-4", CWD: "/home/u/web", Shell: true, Command: "zsh", Created: at(5)},
		{Name: "my-review", CWD: "/home/u/api", Command: "claude", Created: at(6)},
		{Name: "claude", CWD: "/home/u/web", Command: "claude", Named: true, Created: at(7)},
		{Name: "build/shell", Host: "build", CWD: "/srv/api", Shell: true, Command: "bash", Created: at(1)},
	}
	labelSessions(list)
	want := []string{"api", "claude-api-2", "claude-api-1", "codex-web", "web", "my-review", "claude", "api"}
	for i, s := range list {
		if s.Label != want[i] {
			t.Errorf("%s: %q, want %q", s.Name, s.Label, want[i])
		}
	}
	if got := displayName(sessionInfo{Name: "build/shell-2"}); got != "shell-2" {
		t.Errorf("unlabelled: %q", got)
	}
}

func TestCollapsedProjectShowsOnlyItsSelectedSession(t *testing.T) {
	sessions := []sessionInfo{
		{Name: "claude-a", CWD: "/w/a"}, {Name: "opencode-a", CWD: "/w/a"}, {Name: "claude-b", CWD: "/w/b"},
	}
	folded := map[string]bool{"/w/a": true}
	if rows := buildSidebarRows(sessions, false, folded, 2); len(rows) != 3 || !rows[0].collapsed || rows[1].header != true {
		t.Fatalf("unselected: %+v", rows)
	}
	if rows := buildSidebarRows(sessions, false, folded, 1); len(rows) != 4 || rows[1].session != 1 {
		t.Fatalf("selected inside: %+v", rows)
	}
}
