//go:build gui

package app

import (
	"testing"
	"time"
)

// The key goes to the blocked agents first, the longest waiting first, then
// to those done, each once before any comes again.
func TestGUINextWaiting(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	g := newGUIApp()
	at := func(m int) time.Time { return time.Unix(int64(m)*60, 0) }
	g.sessions = []sessionInfo{
		{Name: "idle", Activity: agentIdle},
		{Name: "done", Unread: true, WaitingSince: at(1)},
		{Name: "late", Activity: agentBlocked, WaitingSince: at(3)},
		{Name: "early", Activity: agentBlocked, WaitingSince: at(2)},
	}
	g.selected = localRef("idle")
	for i, want := range []string{"early", "late", "done", "early", "late"} {
		if g.nextWaiting(); g.selected.Name != want {
			t.Fatalf("press %d went to %s, want %s", i+1, g.selected.Name, want)
		}
	}
}
