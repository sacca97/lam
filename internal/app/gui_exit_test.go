//go:build gui

package app

import (
	"testing"
	"time"

	"gioui.org/io/key"
)

// Typing exit in a shell closes its pane at once, with nothing to say about
// it: no attach error for the session that just ended.
func TestGUIExitClosesThePaneQuietly(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	b := nativeBackend{}
	if err := b.Create("bye", t.TempDir(), "sh"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "bye")
	g := newGUIState()
	g.settings = defaultSettings()
	g.settings.GUIFontSize = defaultGUIFontSize
	g.applySessions(listSessionsWithError())
	g.selected = "bye"
	g.windowFocused = true
	d := &guiDriver{t: t, g: g}
	defer g.shutdown()
	d.frame()
	d.frame()
	if g.focusedPane().p == nil {
		t.Fatalf("session not attached: %q", g.message)
	}
	time.Sleep(paneRestartHold) // an old pane, as one you have used a while
	d.router.Queue(key.EditEvent{Text: "exit"})
	d.router.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	start := time.Now()
	for time.Since(start) < 3*time.Second {
		d.frame()
		if g.message != "" {
			t.Fatalf("after exit the window says %q", g.message)
		}
		gone := true
		for _, s := range g.allSessions() {
			if s.Name == "bye" {
				gone = false
			}
		}
		if gone && g.panes["bye"] == nil {
			t.Logf("pane closed %v after exit", time.Since(start))
			if time.Since(start) > 500*time.Millisecond {
				t.Errorf("closing took %v", time.Since(start))
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the pane never closed")
}
