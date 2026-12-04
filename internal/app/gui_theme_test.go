//go:build gui

package app

import (
	"image/color"
	"image/png"
	"math"
	"os"
	"testing"
)

// luminance and contrast as WCAG defines them.
func luminance(c color.NRGBA) float64 {
	ch := func(v uint8) float64 {
		x := float64(v) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}

func contrast(a, b color.NRGBA) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// Every theme is complete and readable: body text and the terminal clear 7:1,
// secondary text 4.5:1, the faint labels and the state colours 3:1, on the
// grounds they are drawn on.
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
			{"secondary text", th.TextDim, th.Sidebar, 4.5},
			{"secondary text on a selected row", th.TextDim, th.Selected, 4.5},
			{"faint labels", th.TextFaint, th.Sidebar, 3},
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
