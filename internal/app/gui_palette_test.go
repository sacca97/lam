//go:build gui

package app

import (
	"testing"
	"time"

	"gioui.org/io/key"
	"gioui.org/layout"
)

func TestFuzzyScore(t *testing.T) {
	if fuzzyScore("set", "Settings") < 0 || fuzzyScore("stg", "Settings") < 0 || fuzzyScore("xyz", "Settings") >= 0 {
		t.Fatal("matching")
	}
	if fuzzyScore("set", "Settings") >= fuzzyScore("stg", "Settings") {
		t.Fatal("a substring should beat scattered letters")
	}
	if fuzzyScore("", "anything") != 0 {
		t.Fatal("an empty query matches everything")
	}
}

func TestPaletteRunsAnAction(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	g.openPalette()
	d.frame()
	d.frame()
	if len(g.paletteMatches()) < 8 {
		t.Fatalf("palette offers %d items", len(g.paletteMatches()))
	}
	g.dialogText("shortcuts")
	if got := g.paletteMatches(); len(got) == 0 || got[0].label != "Keyboard shortcuts" {
		t.Fatalf("matches for shortcuts = %v", got)
	}
	g.dialogKey(d.gtx(), key.Event{Name: key.NameReturn, State: key.Press})
	if g.dlg.kind != dlgHelp {
		t.Fatalf("dialog = %v after Enter", g.dlg.kind)
	}
}

func TestPaletteGoesToASession(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	g.openPalette()
	d.frame()
	g.dialogText("opencode")
	m := g.paletteMatches()
	if len(m) == 0 || m[0].label != "opencode-notes" {
		t.Fatalf("matches = %v", m)
	}
	g.dialogKey(d.gtx(), key.Event{Name: key.NameReturn, State: key.Press})
	if g.selected != "opencode-notes" {
		t.Fatalf("selected %q", g.selected)
	}
}

func (d *guiDriver) gtx() layout.Context { return layout.Context{} }

// Every pane is a session: another one can be put beside the one in front,
// a split starts a shell next to it, and closing a pane closes the gap.
func TestGUISplitsPanes(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	b := nativeBackend{}
	for _, n := range []string{"gui-one", "gui-two"} {
		if err := b.Create(n, t.TempDir(), "cat"); err != nil {
			t.Fatal(err)
		}
		defer killAndWait(t, b, n)
	}
	g := newGUIState()
	g.settings = defaultSettings()
	g.settings.GUIFontSize = defaultGUIFontSize
	g.applySessions(listSessionsWithError())
	g.selected = "gui-one"
	g.windowFocused = true
	d := &guiDriver{t: t, g: g}
	defer g.shutdown()
	d.frame()
	d.frame()
	found := false
	for _, it := range g.paletteAll() {
		found = found || it.label == "Show gui-two beside"
	}
	if !found {
		t.Fatal("the palette does not offer the other session")
	}
	g.placeBeside("gui-two", splitRight)
	d.frame()
	d.frame()
	if g.panes["gui-one"] == nil || g.panes["gui-two"] == nil || g.selected != "gui-two" {
		t.Fatalf("panes = %v, selected %q", g.panes, g.selected)
	}
	if len(loadSettings().Layouts) != 1 {
		t.Fatal("the layout was not saved")
	}
	// Selecting either session shows the split; Ctrl+Alt+← goes back.
	g.moveFocus(-1, 0)
	if g.selected != "gui-one" {
		t.Fatalf("focus went to %q", g.selected)
	}
	// A split starts a shell in the pane's folder, beside it.
	g.splitPane(splitDown)
	var shell string
	for i := 0; i < 200 && shell == ""; i++ {
		d.frame()
		time.Sleep(20 * time.Millisecond)
		if g.selected != "gui-one" {
			shell = g.selected
		}
	}
	if shell == "" {
		t.Fatal("no shell was split off")
	}
	defer killAndWait(t, b, shell)
	for i := 0; i < 200 && g.panes[shell] == nil; i++ {
		g.refreshSessions()
		d.frame()
		time.Sleep(20 * time.Millisecond)
	}
	if got := g.currentLayout().names(); len(got) != 3 || g.panes[shell] == nil {
		t.Fatalf("layout = %v", got)
	}
	g.dropFromLayouts("gui-two")
	if got := g.currentLayout().names(); len(got) != 2 {
		t.Fatalf("after taking one out: %v", got)
	}
	d.frame()
	// A pane no longer shown stays attached for a while, so going back is
	// instant; one hidden for long is let go.
	if g.panes["gui-two"] == nil {
		t.Fatal("a pane just hidden was let go")
	}
	g.panes["gui-two"].lastSeen = time.Now().Add(-hiddenPaneKeep - time.Second)
	d.frame()
	if g.panes["gui-two"] != nil {
		t.Fatal("a pane hidden for long stayed attached")
	}
}
