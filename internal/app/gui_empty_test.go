//go:build gui

package app

import (
	"os"
	"testing"
	"time"
)

// With no sessions at all the window starts a shell, once: when it is
// stopped, the window stays empty rather than starting another.
func TestGUIStartsOneShellOnAnEmptyMachine(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "lam-empty")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("LAM_SOCKET_DIR", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	g := newGUIState()
	g.settings = defaultSettings()
	g.listed = true
	g.launchDir = dir
	g.ensureShell()
	var list []sessionInfo
	for i := 0; i < 250 && len(list) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
		list, _ = backend().List()
	}
	if len(list) != 1 || !list[0].Shell || list[0].CWD != dir {
		t.Fatalf("sessions = %+v", list)
	}
	if err := killSession(list[0].Name); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 250; i++ {
		if l, _ := backend().List(); len(l) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.runUITasks()
	g.refreshSessions()
	g.ensureShell()
	time.Sleep(300 * time.Millisecond)
	if l, _ := backend().List(); len(l) != 0 {
		t.Fatalf("a stopped shell was replaced: %+v", l)
	}
}
