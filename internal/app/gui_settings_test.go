//go:build gui

package app

import (
	"image"
	"slices"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
)

func TestChordsAreSavedAndRead(t *testing.T) {
	for _, c := range []chord{
		{key.ModCtrl | key.ModShift, "D"}, {key.ModAlt, key.NameUpArrow}, {key.ModCtrl, key.NamePageDown}, {0, "F5"},
		{key.ModCtrl, "+"}, {key.ModCtrl, ","}, {key.ModAlt | key.ModCtrl, key.NameSpace},
	} {
		got, ok := parseChord(c.saved())
		if !ok || got != c {
			t.Errorf("%q read as %v (%v), want %v", c.saved(), got, ok, c)
		}
	}
	for _, s := range []string{"", "ctrl", "ctrl+", "nonsense+K"} {
		if c, ok := parseChord(s); ok {
			t.Errorf("%q read as %v", s, c)
		}
	}
}

func TestShortcutsChange(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(func() { applyShortcuts(nil) })
	g := &guiApp{}
	find := func(id string) *guiAction {
		t.Helper()
		i := slices.IndexFunc(guiActions, func(a guiAction) bool { return a.id == id })
		if i < 0 {
			t.Fatalf("no action %q", id)
		}
		return &guiActions[i]
	}
	split, fresh := find("split-right"), find("new")
	was, wasNew := split.keys[0], fresh.keys[0]
	if from := g.setShortcut(fresh, was); from != split {
		t.Errorf("the key was taken from %v", from)
	}
	if fresh.keys[0] != was || slices.Contains(split.keys, was) || keyNew != was {
		t.Errorf("new has %v (shown as %v), split %v", fresh.keys, keyNew, split.keys)
	}
	if got := loadSettings().GUIKeys["new"]; got != was.saved() {
		t.Errorf("saved as %q", got)
	}
	// Given to a third, the second is left with none.
	third := find("zoom")
	if from := g.setShortcut(third, was); from != fresh {
		t.Errorf("the key was taken from %v", from)
	}
	if slices.Contains(fresh.keys, was) || third.keys[0] != was {
		t.Errorf("new has %v, zoom %v", fresh.keys, third.keys)
	}
	g.resetShortcut("zoom")
	g.resetShortcut("new")
	if split.keys[0] != was || fresh.keys[0] != wasNew || len(g.settings.GUIKeys) != 0 {
		t.Errorf("after resetting: split %v, new %v, saved %v", split.keys, fresh.keys, g.settings.GUIKeys)
	}
	for c, ok := range map[chord]bool{{0, "A"}: false, {key.ModShift, "A"}: false, {0, "F5"}: true, {key.ModCtrl | key.ModShift, "Y"}: true} {
		if why := usableChord(c); (why == "") != ok {
			t.Errorf("%v: %q", c, why)
		}
	}
}

func TestInstalledFontsHaveSamples(t *testing.T) {
	names := monoFamilies()
	if len(names) > 12 {
		names = names[:12]
	}
	for _, name := range names {
		files, ok := installedMono(name)
		if !ok || files[styleRegular] == nil {
			t.Errorf("%s cannot be read", name)
			continue
		}
		tf := newTermFontOf(files, 14, nil)
		if m := tf.glyph("A", styleRegular, 1); m == nil || m.mask == nil || m.mask.Rect == (image.Rectangle{}) {
			t.Errorf("%s has no A", name)
		}
		tf.close()
	}
}

// The wheel and the trackpad scroll the settings wherever the pointer is on
// the page, and steps of less than a pixel add up.
func TestSettingsScroll(t *testing.T) {
	g := newTestApp(t, testPane(t, 80, 24))
	r := &guiDriver{t: t, g: g}
	r.frame()
	for _, page := range []settingsPage{pageAppearance, pageKeyboard} {
		g.openSettingsAt(page)
		r.frame()
		r.frame()
		d := g.overlay.(*settingsDialog)
		for y := float32(120); y < 640; y += 25 {
			for x := float32(330); x < 970; x += 40 {
				d.scroll = 0
				for range 40 {
					r.router.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(x, y), Scroll: f32.Pt(0, 0.5)})
				}
				r.frame()
				whole := d.scroll
				d.scroll = 0
				for range 4 {
					r.router.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(x, y), Scroll: f32.Pt(0, 0.5)})
					r.frame()
				}
				if whole != 20 || d.scroll != 2 {
					t.Fatalf("page %d at %v,%v: scrolled %v and %v, want 20 and 2", page, x, y, whole, d.scroll)
				}
			}
		}
	}
}
