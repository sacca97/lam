//go:build gui

package app

import (
	"image/color"
	"math"
	"slices"

	"gioui.org/unit"
)

// guiTheme holds every color and size of the GUI in one place.
//
// The look is a quiet graphite: surfaces step up in lightness instead of
// using shadows, text has three levels (primary, secondary, tertiary), and
// the accent is kept for what needs attention: an agent at work, the primary
// action and keyboard focus.
type guiTheme struct {
	Name                                                   string      // the key in guiThemes, as saved in the settings
	Title                                                  string      // what Settings shows
	Dark                                                   bool        // light text on a dark ground: the macOS title bar follows it
	Scrim                                                  color.NRGBA // what dims the window behind a dialog
	Shadow                                                 float32     // strength of drop shadows, 1 on dark
	Bg, Sidebar, Surface, Selected, Hover, Divider, Border color.NRGBA
	Text, TextDim, TextFaint                               color.NRGBA
	Accent, AccentText, Idle, Unread, Danger               color.NRGBA
	TermFg, TermBg, Cursor, Selection                      color.NRGBA
	Palette16                                              [16]color.NRGBA

	ItemH      unit.Dp
	ItemRadius unit.Dp
	HeaderH    unit.Dp
	Pad        unit.Dp
	TermPad    unit.Dp
	TitleSize  unit.Sp
	UISize     unit.Sp
	SmallSize  unit.Sp
	TinySize   unit.Sp
}

func rgb(c uint32) color.NRGBA {
	return color.NRGBA{R: uint8(c >> 16), G: uint8(c >> 8), B: uint8(c), A: 255}
}

func defaultGUITheme() guiTheme { return themeNamed("dark") }

// guiThemes are the looks Settings goes round, in that order. Each is a full
// set of colours over the same sizes; the ones after the first two follow the
// palettes of the same name (all MIT licensed), as terminals and editors use
// them, so lam can match the rest of a desktop.
type themeEntry struct {
	name, title string
	apply       func(*guiTheme)
}

var guiThemes = []themeEntry{
	{"dark", "Dark", func(*guiTheme) {}},
	{"light", "Light", (*guiTheme).applyLight},
	{"catppuccin", "Catppuccin", (*guiTheme).applyCatppuccin},
	{"gruvbox", "Gruvbox", (*guiTheme).applyGruvbox},
	{"nord", "Nord", (*guiTheme).applyNord},
	{"dracula", "Dracula", (*guiTheme).applyDracula},
}

// themeNamed is the theme saved under name; an unknown name is the dark one.
func themeNamed(name string) guiTheme {
	t := darkGUITheme()
	i := slices.IndexFunc(guiThemes, func(e themeEntry) bool { return e.name == name })
	if i < 0 {
		i = 0
	}
	guiThemes[i].apply(&t)
	t.Name, t.Title = guiThemes[i].name, guiThemes[i].title
	t.legible()
	return t
}

// legible lifts the secondary and tertiary text until they read on every
// ground they are drawn on: 4.5:1 for the faintest text (WCAG AA), 7:1 for
// the secondary. Palettes keep their hue; only the lightness moves.
func (t *guiTheme) legible() {
	grounds := []color.NRGBA{t.Bg, t.Sidebar, t.Surface, t.Selected, t.TermBg}
	lift := func(c color.NRGBA, want float64) color.NRGBA {
		for step := float32(0); step <= 1; step += 0.05 {
			m := mix(c, t.Text, step)
			ok := true
			for _, g := range grounds {
				if contrast(m, g) < want {
					ok = false
					break
				}
			}
			if ok {
				return m
			}
		}
		return t.Text
	}
	t.TextFaint = lift(t.TextFaint, 4.5)
	t.TextDim = lift(t.TextDim, 7)
}

// contrast is the WCAG contrast ratio of two colours.
func contrast(a, b color.NRGBA) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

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

// nextTheme is the theme step places after name in guiThemes, going round.
func nextTheme(name string, step int) string {
	i := max(0, slices.IndexFunc(guiThemes, func(e themeEntry) bool { return e.name == name }))
	n := len(guiThemes)
	return guiThemes[((i+step)%n+n)%n].name
}

// applyLight swaps the colors for the light palette; sizes stay as they are.
func (t *guiTheme) applyLight() {
	t.Dark = false
	t.Scrim, t.Shadow = color.NRGBA{A: 90}, 0.3
	t.Bg, t.Sidebar, t.Surface = rgb(0xffffff), rgb(0xf3f4f6), rgb(0xf4f5f7)
	t.Selected, t.Hover = rgb(0xe3e6ea), rgb(0xebedf0)
	t.Divider, t.Border = rgb(0xe1e3e7), rgb(0xcdd1d7)
	t.Text, t.TextDim, t.TextFaint = rgb(0x1c1e22), rgb(0x4d525a), rgb(0x80858e)
	t.Accent, t.AccentText = rgb(0x2a7f53), rgb(0xffffff)
	t.Idle, t.Unread, t.Danger = rgb(0xaeb3bb), rgb(0xd0603f), rgb(0xd0372f)
	t.TermFg, t.TermBg, t.Cursor, t.Selection = rgb(0x24272d), rgb(0xffffff), rgb(0x2f8a5b), rgb(0xbad7f5)
	t.Palette16 = [16]color.NRGBA{
		rgb(0x24272d), rgb(0xc9302c), rgb(0x2e8b4a), rgb(0x9a6b00),
		rgb(0x2563c4), rgb(0x9a3fb5), rgb(0x1a8a96), rgb(0x6b717b),
		rgb(0x5c6370), rgb(0xe0453f), rgb(0x3aa35d), rgb(0xb8830a),
		rgb(0x3b7fe0), rgb(0xb257cf), rgb(0x2aa3b0), rgb(0x4a4f58),
	}
}

func darkGUITheme() guiTheme {
	return guiTheme{
		Dark:       true,
		Shadow:     1,
		Scrim:      color.NRGBA{R: 13, G: 14, B: 16, A: 170},
		Bg:         rgb(0x0d0e10),
		Sidebar:    rgb(0x121316),
		Surface:    rgb(0x1a1c20),
		Selected:   rgb(0x23262b),
		Hover:      rgb(0x262930),
		Divider:    rgb(0x1e2024),
		Border:     rgb(0x2b2e34),
		Text:       rgb(0xe7e8eb),
		TextDim:    rgb(0xa3a7ae),
		TextFaint:  rgb(0x6b7079),
		Accent:     rgb(0x7dc69a),
		AccentText: rgb(0x0b1610),
		Idle:       rgb(0x4a4f57),
		Unread:     rgb(0xe8866f),
		Danger:     rgb(0xe5534b),
		TermFg:     rgb(0xd8dbe1),
		TermBg:     rgb(0x0d0e10),
		Cursor:     rgb(0xcfe9d9),
		Selection:  rgb(0x264f78),
		Palette16: [16]color.NRGBA{
			rgb(0x22252b), rgb(0xe06c75), rgb(0x8cc88c), rgb(0xe5c07b),
			rgb(0x61afef), rgb(0xc678dd), rgb(0x56b6c2), rgb(0xc8ccd4),
			rgb(0x5c6370), rgb(0xff7b86), rgb(0xa9dfa9), rgb(0xf2d38a),
			rgb(0x82c4ff), rgb(0xd99cf0), rgb(0x7fd4de), rgb(0xf3f4f6),
		},
		ItemH:      34,
		ItemRadius: 7,
		HeaderH:    46,
		Pad:        12,
		TermPad:    14,
		TitleSize:  18,
		UISize:     16,
		SmallSize:  14,
		TinySize:   13,
	}
}

// The palettes below keep the dark theme's structure: the sidebar a step below
// the ground, surfaces and the selection a step above, three levels of text,
// green for work, a warm colour for a session that is done and waiting, red
// for what cannot be undone.

// applyCatppuccin is Catppuccin Mocha.
func (t *guiTheme) applyCatppuccin() {
	t.Scrim = color.NRGBA{R: 17, G: 17, B: 27, A: 170}
	t.Bg, t.Sidebar, t.Surface = rgb(0x1e1e2e), rgb(0x181825), rgb(0x262637)
	t.Selected, t.Hover = rgb(0x313244), rgb(0x24243a)
	t.Divider, t.Border = rgb(0x28283a), rgb(0x45475a)
	t.Text, t.TextDim, t.TextFaint = rgb(0xcdd6f4), rgb(0xa6adc8), rgb(0x7f849c)
	t.Accent, t.AccentText = rgb(0xa6e3a1), rgb(0x1e1e2e)
	t.Idle, t.Unread, t.Danger = rgb(0x585b70), rgb(0xfab387), rgb(0xf38ba8)
	t.TermFg, t.TermBg, t.Cursor, t.Selection = rgb(0xcdd6f4), rgb(0x1e1e2e), rgb(0xf5e0dc), rgb(0x45475a)
	t.Palette16 = [16]color.NRGBA{
		rgb(0x45475a), rgb(0xf38ba8), rgb(0xa6e3a1), rgb(0xf9e2af),
		rgb(0x89b4fa), rgb(0xf5c2e7), rgb(0x94e2d5), rgb(0xbac2de),
		rgb(0x585b70), rgb(0xf38ba8), rgb(0xa6e3a1), rgb(0xf9e2af),
		rgb(0x89b4fa), rgb(0xf5c2e7), rgb(0x94e2d5), rgb(0xa6adc8),
	}
}

// applyGruvbox is Gruvbox dark.
func (t *guiTheme) applyGruvbox() {
	t.Scrim = color.NRGBA{R: 29, G: 32, B: 33, A: 170}
	t.Bg, t.Sidebar, t.Surface = rgb(0x282828), rgb(0x1d2021), rgb(0x32302f)
	t.Selected, t.Hover = rgb(0x3c3836), rgb(0x2e2c2b)
	t.Divider, t.Border = rgb(0x32302f), rgb(0x504945)
	t.Text, t.TextDim, t.TextFaint = rgb(0xebdbb2), rgb(0xbdae93), rgb(0x928374)
	t.Accent, t.AccentText = rgb(0xb8bb26), rgb(0x282828)
	t.Idle, t.Unread, t.Danger = rgb(0x665c54), rgb(0xfe8019), rgb(0xfb4934)
	t.TermFg, t.TermBg, t.Cursor, t.Selection = rgb(0xebdbb2), rgb(0x282828), rgb(0xebdbb2), rgb(0x504945)
	t.Palette16 = [16]color.NRGBA{
		rgb(0x282828), rgb(0xcc241d), rgb(0x98971a), rgb(0xd79921),
		rgb(0x458588), rgb(0xb16286), rgb(0x689d6a), rgb(0xa89984),
		rgb(0x928374), rgb(0xfb4934), rgb(0xb8bb26), rgb(0xfabd2f),
		rgb(0x83a598), rgb(0xd3869b), rgb(0x8ec07c), rgb(0xebdbb2),
	}
}

// applyNord is Nord.
func (t *guiTheme) applyNord() {
	t.Scrim = color.NRGBA{R: 36, G: 41, B: 51, A: 170}
	t.Bg, t.Sidebar, t.Surface = rgb(0x2e3440), rgb(0x292e39), rgb(0x353b49)
	t.Selected, t.Hover = rgb(0x3b4252), rgb(0x323846)
	t.Divider, t.Border = rgb(0x353b49), rgb(0x4c566a)
	t.Text, t.TextDim, t.TextFaint = rgb(0xeceff4), rgb(0xb6bfcd), rgb(0x7b88a1)
	t.Accent, t.AccentText = rgb(0xa3be8c), rgb(0x2e3440)
	t.Idle, t.Unread, t.Danger = rgb(0x4c566a), rgb(0xd08770), rgb(0xd06f78) // red a step brighter than Nord's, to read on its surfaces
	t.TermFg, t.TermBg, t.Cursor, t.Selection = rgb(0xd8dee9), rgb(0x2e3440), rgb(0xd8dee9), rgb(0x434c5e)
	t.Palette16 = [16]color.NRGBA{
		rgb(0x3b4252), rgb(0xbf616a), rgb(0xa3be8c), rgb(0xebcb8b),
		rgb(0x81a1c1), rgb(0xb48ead), rgb(0x88c0d0), rgb(0xe5e9f0),
		rgb(0x4c566a), rgb(0xbf616a), rgb(0xa3be8c), rgb(0xebcb8b),
		rgb(0x81a1c1), rgb(0xb48ead), rgb(0x8fbcbb), rgb(0xeceff4),
	}
}

// applyDracula is Dracula.
func (t *guiTheme) applyDracula() {
	t.Scrim = color.NRGBA{R: 25, G: 26, B: 33, A: 170}
	t.Bg, t.Sidebar, t.Surface = rgb(0x282a36), rgb(0x21222c), rgb(0x30323f)
	t.Selected, t.Hover = rgb(0x44475a), rgb(0x2f3140)
	t.Divider, t.Border = rgb(0x30323f), rgb(0x44475a)
	t.Text, t.TextDim, t.TextFaint = rgb(0xf8f8f2), rgb(0xc5c8d6), rgb(0x6272a4)
	t.Accent, t.AccentText = rgb(0x50fa7b), rgb(0x282a36)
	t.Idle, t.Unread, t.Danger = rgb(0x4d5066), rgb(0xffb86c), rgb(0xff5555)
	t.TermFg, t.TermBg, t.Cursor, t.Selection = rgb(0xf8f8f2), rgb(0x282a36), rgb(0xf8f8f2), rgb(0x44475a)
	t.Palette16 = [16]color.NRGBA{
		rgb(0x21222c), rgb(0xff5555), rgb(0x50fa7b), rgb(0xf1fa8c),
		rgb(0xbd93f9), rgb(0xff79c6), rgb(0x8be9fd), rgb(0xf8f8f2),
		rgb(0x6272a4), rgb(0xff6e6e), rgb(0x69ff94), rgb(0xffffa5),
		rgb(0xd6acff), rgb(0xff92df), rgb(0xa4ffff), rgb(0xffffff),
	}
}
