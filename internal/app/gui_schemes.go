//go:build gui

package app

import (
	"image/color"
	"slices"
)

// Colour schemes. A scheme gives the terminal's colours, as its author
// published them; the window around it takes its surfaces and text from the
// same few colours, so the two look like one thing. The first of each kind,
// "", is lam's own (gui_theme.go).

type colorScheme struct {
	id, name        string
	dark            bool
	bg, fg          uint32
	cursor, sel     uint32
	accent          uint32
	palette         [16]uint32
	brightSameAsLow bool // colours 9 to 14 are 1 to 6 again
}

var colorSchemes = []colorScheme{
	{id: "", name: "Graphite", dark: true},
	{
		id: "catppuccin-mocha", name: "Catppuccin Mocha", dark: true, bg: 0x1e1e2e, fg: 0xcdd6f4, cursor: 0xf5e0dc, sel: 0x585b70, accent: 0xcba6f7, brightSameAsLow: true,
		palette: [16]uint32{0x45475a, 0xf38ba8, 0xa6e3a1, 0xf9e2af, 0x89b4fa, 0xf5c2e7, 0x94e2d5, 0xbac2de, 0x585b70, 15: 0xa6adc8},
	},
	{
		id: "dracula", name: "Dracula", dark: true, bg: 0x282a36, fg: 0xf8f8f2, cursor: 0xf8f8f2, sel: 0x44475a, accent: 0xbd93f9,
		palette: [16]uint32{0x21222c, 0xff5555, 0x50fa7b, 0xf1fa8c, 0xbd93f9, 0xff79c6, 0x8be9fd, 0xf8f8f2, 0x6272a4, 0xff6e6e, 0x69ff94, 0xffffa5, 0xd6acff, 0xff92df, 0xa4ffff, 0xffffff},
	},
	{
		id: "github-dark", name: "GitHub Dark", dark: true, bg: 0x0d1117, fg: 0xe6edf3, cursor: 0x2f81f7, sel: 0x264f78, accent: 0x58a6ff,
		palette: [16]uint32{0x484f58, 0xff7b72, 0x3fb950, 0xd29922, 0x58a6ff, 0xbc8cff, 0x39c5cf, 0xb1bac4, 0x6e7681, 0xffa198, 0x56d364, 0xe3b341, 0x79c0ff, 0xd2a8ff, 0x56d4dd, 0xffffff},
	},
	{
		id: "gruvbox-dark", name: "Gruvbox Dark", dark: true, bg: 0x282828, fg: 0xebdbb2, cursor: 0xebdbb2, sel: 0x504945, accent: 0xb8bb26,
		palette: [16]uint32{0x282828, 0xcc241d, 0x98971a, 0xd79921, 0x458588, 0xb16286, 0x689d6a, 0xa89984, 0x928374, 0xfb4934, 0xb8bb26, 0xfabd2f, 0x83a598, 0xd3869b, 0x8ec07c, 0xebdbb2},
	},
	{
		id: "nord", name: "Nord", dark: true, bg: 0x2e3440, fg: 0xd8dee9, cursor: 0xd8dee9, sel: 0x434c5e, accent: 0x88c0d0,
		palette: [16]uint32{0x3b4252, 0xbf616a, 0xa3be8c, 0xebcb8b, 0x81a1c1, 0xb48ead, 0x88c0d0, 0xe5e9f0, 0x4c566a, 0xbf616a, 0xa3be8c, 0xebcb8b, 0x81a1c1, 0xb48ead, 0x8fbcbb, 0xeceff4},
	},
	{
		id: "one-dark", name: "One Dark", dark: true, bg: 0x282c34, fg: 0xabb2bf, cursor: 0x528bff, sel: 0x3e4451, accent: 0x61afef, brightSameAsLow: true,
		palette: [16]uint32{0x282c34, 0xe06c75, 0x98c379, 0xe5c07b, 0x61afef, 0xc678dd, 0x56b6c2, 0xabb2bf, 0x5c6370, 15: 0xffffff},
	},
	{
		id: "rose-pine", name: "Rosé Pine", dark: true, bg: 0x191724, fg: 0xe0def4, cursor: 0xe0def4, sel: 0x403d52, accent: 0xc4a7e7, brightSameAsLow: true,
		palette: [16]uint32{0x26233a, 0xeb6f92, 0x31748f, 0xf6c177, 0x9ccfd8, 0xc4a7e7, 0xebbcba, 0xe0def4, 0x6e6a86, 15: 0xe0def4},
	},
	{
		id: "solarized-dark", name: "Solarized Dark", dark: true, bg: 0x002b36, fg: 0x839496, cursor: 0x839496, sel: 0x174652, accent: 0x268bd2,
		palette: [16]uint32{0x073642, 0xdc322f, 0x859900, 0xb58900, 0x268bd2, 0xd33682, 0x2aa198, 0xeee8d5, 0x586e75, 0xcb4b16, 0x586e75, 0x657b83, 0x839496, 0x6c71c4, 0x93a1a1, 0xfdf6e3},
	},
	{
		id: "tokyo-night", name: "Tokyo Night", dark: true, bg: 0x1a1b26, fg: 0xc0caf5, cursor: 0xc0caf5, sel: 0x283457, accent: 0x7aa2f7, brightSameAsLow: true,
		palette: [16]uint32{0x15161e, 0xf7768e, 0x9ece6a, 0xe0af68, 0x7aa2f7, 0xbb9af7, 0x7dcfff, 0xa9b1d6, 0x414868, 15: 0xc0caf5},
	},

	{id: "", name: "Paper"},
	{
		id: "catppuccin-latte", name: "Catppuccin Latte", bg: 0xeff1f5, fg: 0x4c4f69, cursor: 0xdc8a78, sel: 0xacb0be, accent: 0x8839ef, brightSameAsLow: true,
		palette: [16]uint32{0x5c5f77, 0xd20f39, 0x40a02b, 0xdf8e1d, 0x1e66f5, 0xea76cb, 0x179299, 0xacb0be, 0x6c6f85, 15: 0xbcc0cc},
	},
	{
		id: "github-light", name: "GitHub Light", bg: 0xffffff, fg: 0x1f2328, cursor: 0x0969da, sel: 0xb6d7ff, accent: 0x0969da,
		palette: [16]uint32{0x24292f, 0xcf222e, 0x116329, 0x4d2d00, 0x0969da, 0x8250df, 0x1b7c83, 0x6e7781, 0x57606a, 0xa40e26, 0x1a7f37, 0x633c01, 0x218bff, 0xa475f9, 0x3192aa, 0x8c959f},
	},
	{
		id: "gruvbox-light", name: "Gruvbox Light", bg: 0xfbf1c7, fg: 0x3c3836, cursor: 0x3c3836, sel: 0xd5c4a1, accent: 0x79740e,
		palette: [16]uint32{0xfbf1c7, 0xcc241d, 0x98971a, 0xd79921, 0x458588, 0xb16286, 0x689d6a, 0x7c6f64, 0x928374, 0x9d0006, 0x79740e, 0xb57614, 0x076678, 0x8f3f71, 0x427b58, 0x3c3836},
	},
	{
		id: "one-light", name: "One Light", bg: 0xfafafa, fg: 0x383a42, cursor: 0x526fff, sel: 0xd4d6dc, accent: 0x4078f2, brightSameAsLow: true,
		palette: [16]uint32{0x383a42, 0xe45649, 0x50a14f, 0xc18401, 0x4078f2, 0xa626a4, 0x0184bc, 0xa0a1a7, 0x4f525e, 15: 0xffffff},
	},
	{
		id: "rose-pine-dawn", name: "Rosé Pine Dawn", bg: 0xfaf4ed, fg: 0x575279, cursor: 0x575279, sel: 0xdfdad9, accent: 0x907aa9, brightSameAsLow: true,
		palette: [16]uint32{0xf2e9e1, 0xb4637a, 0x286983, 0xea9d34, 0x56949f, 0x907aa9, 0xd7827e, 0x575279, 0x9893a5, 15: 0x575279},
	},
	{
		id: "solarized-light", name: "Solarized Light", bg: 0xfdf6e3, fg: 0x657b83, cursor: 0x657b83, sel: 0xe0dac6, accent: 0x268bd2,
		palette: [16]uint32{0x073642, 0xdc322f, 0x859900, 0xb58900, 0x268bd2, 0xd33682, 0x2aa198, 0xeee8d5, 0x002b36, 0xcb4b16, 0x586e75, 0x657b83, 0x839496, 0x6c71c4, 0x93a1a1, 0xfdf6e3},
	},
	{
		id: "tokyo-night-day", name: "Tokyo Night Day", bg: 0xe1e2e7, fg: 0x3760bf, cursor: 0x3760bf, sel: 0xb7c1e3, accent: 0x2e7de9, brightSameAsLow: true,
		palette: [16]uint32{0xb4b5b9, 0xf52a65, 0x587539, 0x8c6c3e, 0x2e7de9, 0x9854f1, 0x007197, 0x6172b0, 0xa1a6c5, 15: 0x3760bf},
	},
}

// schemesFor are the schemes of one kind, lam's own first.
func schemesFor(dark bool) []*colorScheme {
	var out []*colorScheme
	for i := range colorSchemes {
		if colorSchemes[i].dark == dark {
			out = append(out, &colorSchemes[i])
		}
	}
	return out
}

// schemeNamed is a scheme of one kind; lam's own when there is no such.
func schemeNamed(dark bool, id string) *colorScheme {
	list := schemesFor(dark)
	return list[max(0, slices.IndexFunc(list, func(s *colorScheme) bool { return s.id == id }))]
}

// theme is the window in the scheme's colours.
func (s *colorScheme) theme() guiTheme {
	t := darkGUITheme()
	if !s.dark {
		t.applyLight()
	}
	if s.id == "" {
		return t
	}
	bg, fg := rgb(s.bg), rgb(s.fg)
	t.Bg, t.TermBg, t.TermFg = bg, bg, fg
	t.Cursor, t.Selection = rgb(s.cursor), rgb(s.sel)
	// The surfaces are the ground with a little of the text in it, in the
	// steps lam's own look has.
	step := func(dark, light float32) color.NRGBA {
		if s.dark {
			return mix(bg, fg, dark)
		}
		return mix(bg, fg, light)
	}
	t.Sidebar, t.Raised, t.Surface = step(0.03, 0.04), step(0.045, 0.03), step(0.07, 0)
	t.Hover, t.Selected = step(0.07, 0.07), step(0.11, 0.11)
	t.Divider, t.Border = step(0.10, 0.11), step(0.15, 0.19)
	// Text reads on every one of them; the hardest is a selected row.
	t.Text = readable(fg, t.Selected, 8)
	t.TextDim = readable(mix(t.Text, bg, 0.25), t.Selected, 7)
	t.TextFaint = readable(mix(t.Text, bg, 0.45), t.Selected, 4.5)
	t.Accent = readable(rgb(s.accent), t.Selected, 3)
	t.AccentText = readable(bg, t.Accent, 4.5)
	t.Danger = readable(rgb(s.palette[1]), t.Selected, 3)
	t.Unread = readable(t.Unread, t.Selected, 3)
	t.Idle = step(0.30, 0.35)
	for i, c := range s.palette {
		if s.brightSameAsLow && i > 8 && i < 15 {
			c = s.palette[i-8]
		}
		t.Palette16[i] = rgb(c)
	}
	return t
}

// readable is c, moved towards black or white until it has a contrast of
// want on ground.
func readable(c, ground color.NRGBA, want float64) color.NRGBA {
	to := color.NRGBA{A: 255}
	if white := (color.NRGBA{R: 255, G: 255, B: 255, A: 255}); contrast(white, ground) > contrast(to, ground) {
		to = white
	}
	out := c
	for k := float32(0.05); contrast(out, ground) < want && k <= 1.01; k += 0.05 {
		out = mix(c, to, min(k, 1))
	}
	return out
}
