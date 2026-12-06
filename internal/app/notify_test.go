package app

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFinishWatcherReportsLongWorkOnly(t *testing.T) {
	w := newFinishWatcher()
	start := time.Unix(1000, 0)
	list := func(activity agentState) []sessionInfo {
		return []sessionInfo{
			{Name: "claude-api", Command: "omp", Activity: activity}, // an agent whose screen lam cannot read
			{Name: "shell", Activity: activity},
		}
	}
	if got := w.update(list(agentWorking), start); len(got) != 0 {
		t.Fatalf("starting work reported %v", got)
	}
	// An unknown state (a host that did not answer) keeps the session working.
	if got := w.update(list(agentUnknown), start.Add(5*time.Second)); len(got) != 0 {
		t.Fatalf("unknown state reported %v", got)
	}
	// A pause between two steps is not the end.
	if got := w.update(list(agentIdle), start.Add(20*time.Second)); len(got) != 0 {
		t.Fatalf("a short pause reported %v", got)
	}
	w.update(list(agentWorking), start.Add(24*time.Second))
	if got := w.update(list(agentIdle), start.Add(30*time.Second)); len(got) != 0 {
		t.Fatalf("pause after resuming reported %v", got)
	}
	got := w.update(list(agentIdle), start.Add(30*time.Second+notifyQuietFor))
	if len(got) != 1 || got[0].Name != "claude-api" {
		t.Fatalf("finish after long work = %v, want claude-api only", got)
	}
	if got := w.update(list(agentIdle), start.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("staying quiet reported again: %v", got)
	}

	// A redraw on attach is a short burst: no notification.
	w.update(list(agentWorking), start.Add(2*time.Minute))
	w.update(list(agentIdle), start.Add(2*time.Minute+5*time.Second))
	if got := w.update(list(agentIdle), start.Add(2*time.Minute+30*time.Second)); len(got) != 0 {
		t.Fatalf("short burst reported %v", got)
	}

	// A session that goes away is forgotten.
	w.update(list(agentWorking), start.Add(3*time.Minute))
	w.update(nil, start.Add(4*time.Minute))
	if len(w.sessions) != 0 {
		t.Fatalf("stopped sessions still tracked: %v", w.sessions)
	}
}

func TestFinishWatcherTracksSameNameOnDifferentHosts(t *testing.T) {
	w := newFinishWatcher()
	now := time.Unix(1000, 0)
	local := sessionInfo{Name: "api", Command: "claude"}
	remote := sessionInfo{Name: "api", Host: "fedora", Command: "claude"}
	for _, step := range []struct {
		local, remote agentState
		want          []string
	}{
		{agentWorking, agentWorking, nil},
		{agentIdle, agentWorking, []string{""}},
		{agentIdle, agentIdle, []string{"fedora"}},
		{agentBlocked, agentBlocked, []string{"", "fedora"}},
		{agentBlocked, agentBlocked, nil},
	} {
		local.Activity, remote.Activity = step.local, step.remote
		var hosts []string
		for _, session := range w.update([]sessionInfo{local, remote}, now) {
			hosts = append(hosts, session.Host)
		}
		if !slices.Equal(hosts, step.want) {
			t.Errorf("local %v, remote %v: reported hosts %q, want %q", step.local, step.remote, hosts, step.want)
		}
		now = now.Add(time.Second)
	}
}

func TestNoticeWatcherTracksSameNameOnDifferentHosts(t *testing.T) {
	var w noticeWatcher
	now := time.Unix(1000, 0)
	local := sessionInfo{Name: "api"}
	remote := sessionInfo{Name: "api", Host: "fedora"}
	w.update([]sessionInfo{local, remote})

	local.Notice, local.NoticeAt = "Local notice", now.Add(time.Second)
	remote.Notice, remote.NoticeAt = "Remote notice", now
	want := []sessionInfo{local, remote}
	if got := w.update(want); !slices.Equal(got, want) {
		t.Errorf("new notices = %v, want both notices", got)
	}
	if got := w.update([]sessionInfo{remote, local}); len(got) != 0 {
		t.Errorf("refresh in reverse order repeated notices: %v", got)
	}

	w.update([]sessionInfo{local})
	remote.NoticeAt = now.Add(2 * time.Second)
	if got := w.update([]sessionInfo{local, remote}); len(got) != 0 {
		t.Errorf("returning session replayed a notice from while it was absent: %v", got)
	}
}

func TestNotificationTextIsQuoted(t *testing.T) {
	if got := appleScriptString(`a "b" \c`); got != `"a \"b\" \\c"` {
		t.Errorf("appleScriptString = %s", got)
	}
	if got := powershellString("it's"); got != "'it''s'" {
		t.Errorf("powershellString = %s", got)
	}
	if got := notifyText("x\x1b]0;evil\ay"); strings.ContainsAny(got, "\x1b\a") {
		t.Errorf("notifyText kept control characters: %q", got)
	}
}

func TestFinishNotificationNamesSessionFolderAndHost(t *testing.T) {
	s := sessionInfo{Name: "claude-api"}
	for _, c := range []struct{ dir, backend, body string }{
		{"~/Projects/api", "native", "~/Projects/api"},
		{"~/Projects/api", "ssh:fedora", "~/Projects/api on fedora"},
		{"", "ssh:fedora", "on fedora"},
		{"", "native", "Waiting for you"},
	} {
		title, body := finishNotification(s, c.dir, c.backend)
		if title != "claude-api finished" || body != c.body {
			t.Errorf("finishNotification(%q, %q) = %q, %q; want body %q", c.dir, c.backend, title, body, c.body)
		}
	}
}

// After the machine slept, what was recorded before says nothing about now.
func TestFinishWatcherForgetsAcrossALongGap(t *testing.T) {
	w := newFinishWatcher()
	start := time.Unix(1000, 0)
	list := func(activity agentState) []sessionInfo {
		return []sessionInfo{{Name: "claude-api", Activity: activity}}
	}
	w.update(list(agentWorking), start)
	w.update(list(agentIdle), start.Add(10*time.Hour))
	if got := w.update(list(agentIdle), start.Add(10*time.Hour+notifyQuietFor+time.Second)); len(got) != 0 {
		t.Fatalf("woke from sleep and reported %v", got)
	}
}
