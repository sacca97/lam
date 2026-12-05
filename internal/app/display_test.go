package app

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestUnfilteredSessionListIncludesEveryWorkingDirectory(t *testing.T) {
	sessions := []sessionInfo{
		{Name: "project-a", CWD: "/work/project-a"},
		{Name: "project-b", CWD: "/work/project-b"},
	}
	got := filteredSessions(sessions, "")
	if len(got) != len(sessions) {
		t.Fatalf("unfiltered list has %d sessions, want %d", len(got), len(sessions))
	}
	for i := range sessions {
		if got[i].Name != sessions[i].Name || got[i].CWD != sessions[i].CWD {
			t.Fatalf("unfiltered session %d = %#v, want %#v", i, got[i], sessions[i])
		}
	}
}

func ansiWidth(s string) int {
	return ansi.StringWidth(s)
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
