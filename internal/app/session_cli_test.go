package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// createdEntry is what the server recorded for restoring the session name.
func createdEntry(t *testing.T, name string) manifestEntry {
	t.Helper()
	for _, e := range readManifest() {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("%s is not in the manifest: %+v", name, readManifest())
	return manifestEntry{}
}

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
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))

	created, err := createCLISession(cliSessionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, created.Name)
	if created.Name != generatedSessionName("shell", nil) || created.CWD != dir {
		t.Fatalf("created session info = %#v, want a shell in %q", created, dir)
	}
	e := createdEntry(t, created.Name)
	if e.CWD != dir || e.Command != fallbackShellCommand {
		t.Fatalf("created %#v, want the fallback shell %q in %q", e, fallbackShellCommand, dir)
	}
	if _, err := os.Stat(filepath.Join(stateDir(), "launcher")); !os.IsNotExist(err) {
		t.Fatalf("shell session should not change last-used provider, stat error = %v", err)
	}
}

func TestCreateCLISessionRunsProviderCommandWithExtraArgs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := createCLISession(cliSessionRequest{Provider: "codex", Command: []string{"resume", "--last"}, Path: dir, Name: "review"}); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, "review")
	e := createdEntry(t, "review")
	if e.CWD != dir {
		t.Fatalf("created session = %#v, want name review in %q", e, dir)
	}
	if want := "'codex' 'resume' '--last'"; e.Command != want {
		t.Fatalf("created command = %q, want %q", e.Command, want)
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

	resp, err := newLamServer().answer(reqLaunchers, nil)
	if err != nil {
		t.Fatalf("launchers returned error: %v", err)
	}
	var got []string
	if err := json.Unmarshal(resp, &got); err != nil {
		t.Fatal(err)
	}
	if want := []string{"codex", "pi"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("remote launchers = %#v, want %#v", got, want)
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
		{Name: "shell", Host: "build", CWD: "/srv/api", Shell: true, Command: "bash", Created: at(1)},
	}
	labelSessions(list)
	want := []string{"api", "claude-api-2", "claude-api-1", "codex-web", "web", "my-review", "claude", "api"}
	for i, s := range list {
		if s.Label != want[i] {
			t.Errorf("%s: %q, want %q", s.Name, s.Label, want[i])
		}
	}
	if got := displayName(sessionInfo{Name: "shell-2", Host: "build"}); got != "shell-2" {
		t.Errorf("unlabelled: %q", got)
	}
}
