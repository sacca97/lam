//go:build gui

package app

import (
	"image/color"
	"image/png"
	"os"
	"testing"
)

// Every theme is complete and readable: body text, the terminal and
// secondary text clear 7:1, the faint labels 4.5:1 and the state colours
// 3:1, on the grounds they are drawn on.
func TestGUIThemesAreReadable(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range guiThemes {
		th := themeNamed(e.name)
		if th.Name != e.name || th.Title == "" || seen[e.name] {
			t.Fatalf("theme %q: name %q title %q", e.name, th.Name, th.Title)
		}
		seen[e.name] = true
		if luminance(th.Bg) < 0.2 != th.Dark {
			t.Errorf("%s: Dark = %v on a ground of luminance %.2f", e.name, th.Dark, luminance(th.Bg))
		}
		for _, c := range []struct {
			what   string
			fg, bg color.NRGBA
			min    float64
		}{
			{"text", th.Text, th.Bg, 7},
			{"text on the sidebar", th.Text, th.Sidebar, 7},
			{"terminal text", th.TermFg, th.TermBg, 7},
			{"secondary text", th.TextDim, th.Sidebar, 7},
			{"secondary text on a selected row", th.TextDim, th.Selected, 7},
			{"faint labels", th.TextFaint, th.Sidebar, 4.5},
			{"faint labels on the terminal", th.TextFaint, th.TermBg, 4.5},
			{"working", th.Accent, th.Sidebar, 3},
			{"done", th.Unread, th.Sidebar, 3},
			{"danger", th.Danger, th.Surface, 3},
			{"primary button label", th.AccentText, th.Accent, 4.5},
		} {
			if got := contrast(c.fg, c.bg); got < c.min {
				t.Errorf("%s: %s contrast %.2f, want %.1f", e.name, c.what, got, c.min)
			}
		}
	}
	if nextTheme("dark", 1) != "light" || nextTheme("dark", -1) != guiThemes[len(guiThemes)-1].name || nextTheme("nope", 1) != "light" {
		t.Error("Settings does not go round the themes")
	}
	if themeNamed("nope").Name != "dark" {
		t.Error("an unknown theme should fall back to dark")
	}
}

// One screenshot per theme, for a look (GUI_SHOT_DIR keeps them).
func TestGUIThemeScreenshots(t *testing.T) {
	dir := os.Getenv("GUI_SHOT_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	for _, e := range guiThemes {
		pane := testPane(t, 100, 30)
		g := newTestApp(t, pane)
		g.th = themeNamed(e.name)
		pane.em.Write([]byte(demoScreen))
		g.focusedPane().view.applyColors()
		img := renderGUI(t, g, 1240, 720, 1)
		f, err := os.Create(dir + "/theme-" + e.name + ".png")
		if err != nil {
			t.Fatal(err)
		}
		png.Encode(f, img)
		f.Close()
	}
}
