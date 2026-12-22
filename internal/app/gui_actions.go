//go:build gui

package app

import (
	"image"
	"slices"
	"strings"

	"gioui.org/io/key"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
)

// lam's own keys and what they do, in one table that the shortcuts, the
// command palette and the list of shortcuts are all read from. They need
// Ctrl+Shift (Cmd on a Mac, where Cmd never reaches a terminal program), or
// Shift with the page keys, which terminals leave unused, so nothing a
// program understands is taken from it.

// chord is a key and the modifiers held with it. Its name may be words
// ("Right click", "Drag") for what is done with the mouse: such a chord is
// shown, never matched. anyArrow stands for each arrow key.
type chord struct {
	mods key.Modifiers
	name key.Name
}

const (
	anyArrow  key.Name      = "Arrow"
	chordMods key.Modifiers = key.ModCtrl | key.ModAlt | key.ModShift | key.ModCommand
	cmdShift  key.Modifiers = key.ModCommand | key.ModShift
)

// appKey is a key with lam's own modifier: Ctrl+Shift, or Cmd on a Mac.
func appKey(name key.Name) chord {
	if guiMac {
		return chord{key.ModCommand, name}
	}
	return chord{key.ModCtrl | key.ModShift, name}
}

// macOr is mac on a Mac and other elsewhere.
func macOr[T any](mac, other T) T {
	if guiMac {
		return mac
	}
	return other
}

func (c chord) matches(ev key.Event) bool {
	if ev.Modifiers&chordMods != c.mods {
		return false
	}
	if _, arrow := arrowSteps[ev.Name]; arrow && c.name == anyArrow {
		return true
	}
	return ev.Name == c.name
}

// String is the chord as people write it: Ctrl+Shift+K, or ⌘K on a Mac.
func (c chord) String() string {
	var b strings.Builder
	type mod struct {
		m key.Modifiers
		s string
	}
	for _, m := range macOr([]mod{{key.ModCommand, "⌘"}, {key.ModAlt, "⌥"}, {key.ModShift, "⇧"}, {key.ModCtrl, "⌃"}},
		[]mod{{key.ModCtrl, "Ctrl+"}, {key.ModAlt, "Alt+"}, {key.ModShift, "Shift+"}}) {
		if c.mods.Contain(m.m) {
			b.WriteString(m.s)
		}
	}
	if word, ok := keyWords[c.name]; ok {
		return b.String() + word
	}
	return b.String() + string(c.name)
}

// keyWords are the keys Gio names with symbols people do not know.
var keyWords = map[key.Name]string{ //nolint:exhaustive // the other keys are named well by Gio
	key.NamePageUp: "PgUp", key.NamePageDown: "PgDn", key.NameHome: "Home", key.NameEnd: "End"}

// arrowSteps is where each arrow key moves.
var arrowSteps = map[key.Name]image.Point{ //nolint:exhaustive // only the arrows move
	key.NameLeftArrow: {-1, 0}, key.NameRightArrow: {1, 0}, key.NameUpArrow: {0, -1}, key.NameDownArrow: {0, 1}}

// The keys the window's buttons name in their tooltips.
var (
	keyPalette    = appKey("K")
	keyNew        = appKey("N")
	keyConnect    = appKey("O")
	keyRename     = appKey("R")
	keyStop       = appKey("W")
	keyZoom       = appKey("Z")
	keySplitRight = appKey("D")
	keySplitDown  = macOr(chord{cmdShift, "D"}, appKey("T"))
	keySidebar    = appKey("B")
	keyWaiting    = appKey("J")
	keyFiles      = appKey("E")
	keyFind       = appKey("F")
	keySettings   = appKey(",")
	keyHelp       = chord{0, key.NameF1}
)

// actionTarget is what an action needs to make sense.
type actionTarget int

const (
	forAny     actionTarget = iota
	forSession              // a selected session
	forView                 // a pane with the keyboard; without one, its keys go on
)

type guiAction struct {
	help   string // its line in the list of shortcuts, "" for none; neighbours with the same line share it
	label  string // its name in the command palette, "" for none
	named  bool   // the palette puts the selected session's name after the label
	icon   iconID // its icon in the palette
	target actionTarget
	keys   []chord // the first is the one shown
	run    func(g *guiApp, gtx layout.Context, ev key.Event)
}

// shownKey is the action's main shortcut, "" when it has none.
func (a *guiAction) shownKey() string {
	if len(a.keys) == 0 {
		return ""
	}
	return a.keys[0].String()
}

func (a *guiAction) available(g *guiApp) bool {
	switch a.target {
	case forSession:
		_, ok := g.selectedInfo()
		return ok
	case forView:
		return g.focusedView() != nil
	case forAny:
	}
	return true
}

// do wraps a run that needs neither the frame nor the key.
func do(f func(g *guiApp)) func(*guiApp, layout.Context, key.Event) {
	return func(g *guiApp, _ layout.Context, _ key.Event) { f(g) }
}

func onView(f func(v *termView, gtx layout.Context)) func(*guiApp, layout.Context, key.Event) {
	return func(g *guiApp, gtx layout.Context, _ key.Event) { f(g.focusedView(), gtx) }
}

func textSize(delta float32) func(*guiApp, layout.Context, key.Event) {
	return do(func(g *guiApp) {
		if delta == 0 {
			g.settings.GUIFontSize = 0 // back to the default size
		} else {
			g.settings.GUIFontSize = min(max(g.fontSize()+delta, minGUIFontSize), maxGUIFontSize)
		}
		saveSettings(g.settings)
	})
}

var guiActions = []guiAction{
	{help: "Type into it", keys: []chord{{0, "Click a pane"}}},
	{help: "Command palette", keys: []chord{keyPalette, macOr(chord{cmdShift, "P"}, appKey("P"))}, run: do((*guiApp).openPalette)},
	{help: "New session", label: "New session", icon: icPlus, keys: []chord{keyNew}, run: do((*guiApp).openNewSession)},
	{
		help: "Split right, split down", label: "Split right", icon: icSplitRight, keys: []chord{keySplitRight},
		run: do(func(g *guiApp) { g.splitPane(splitRight) }),
	},
	{
		help: "Split right, split down", label: "Split down", icon: icSplitDown, keys: []chord{keySplitDown},
		run: do(func(g *guiApp) { g.splitPane(splitDown) }),
	},
	{
		help: "Go to the pane on that side", keys: []chord{{macOr(key.ModCommand, key.ModCtrl) | key.ModAlt, anyArrow}},
		run: func(g *guiApp, _ layout.Context, ev key.Event) {
			g.moveFocus(arrowSteps[ev.Name].X, arrowSteps[ev.Name].Y)
		},
	},
	{
		help: "Show or hide the files", label: "Files", icon: icFiles, target: forSession, keys: []chord{keyFiles},
		run: do((*guiApp).toggleFiles),
	},
	{
		help: "Zoom the pane, or show the split again", label: "Zoom the pane", icon: icZoomIn, target: forSession, keys: []chord{keyZoom},
		run: do(func(g *guiApp) { g.zoomed = !g.zoomed }),
	},
	{
		help: "Rename the session", label: "Rename", named: true, icon: icPencil, target: forSession, keys: []chord{keyRename},
		run: do(func(g *guiApp) { s, _ := g.selectedInfo(); g.openRename(s) }),
	},
	{
		help: "Stop the session in the pane", label: "Stop", named: true, icon: icStop, target: forSession, keys: []chord{keyStop},
		run: do(func(g *guiApp) { s, _ := g.selectedInfo(); g.openStop(s) }),
	},
	{help: "Previous or next session", keys: macOr([]chord{appKey(key.NameUpArrow), {key.ModCommand, "["}, {cmdShift, "{"}},
		[]chord{appKey(key.NameUpArrow), {key.ModCtrl, key.NamePageUp}}), run: do(func(g *guiApp) { g.stepSession(-1) })},
	{help: "Previous or next session", keys: macOr([]chord{appKey(key.NameDownArrow), {key.ModCommand, "]"}, {cmdShift, "}"}},
		[]chord{appKey(key.NameDownArrow), {key.ModCtrl, key.NamePageDown}}), run: do(func(g *guiApp) { g.stepSession(1) })},
	{
		help: "Go to the next session waiting for you", label: "Go to the next session waiting for you", icon: icChevronRight, keys: []chord{keyWaiting},
		run: do((*guiApp).nextWaiting),
	},
	{
		label: "Search sessions", icon: icSearch, // the palette finds them too
		run: do(func(g *guiApp) { g.focus = focusFilter; g.setHideSide(false) }),
	},
	{
		help: "Find in the terminal and its history", label: "Find in the terminal", icon: icSearch, target: forView, keys: []chord{keyFind},
		run: onView(func(v *termView, _ layout.Context) { v.startFind() }),
	},
	{help: "Connect to a host over SSH", label: "Connect to a host", icon: icServer, keys: []chord{keyConnect}, run: do((*guiApp).openConnect)},
	// Ctrl+Insert and Shift+Insert too, as in other terminals: Omarchy's
	// Super+C and Super+V (Cmd+C and Cmd+V on a Mac keyboard) send them.
	{help: "Copy, paste", target: forView, keys: []chord{appKey("C"), {key.ModCtrl, key.NameInsert}}, run: onView((*termView).copySelection)},
	{help: "Copy, paste", target: forView, keys: []chord{appKey("V"), {key.ModShift, key.NameInsert}}, run: onView((*termView).paste)},
	{help: "Copy", keys: []chord{{0, "Select with the mouse"}}},
	{help: "Paste", keys: []chord{{0, "Right click"}}},
	{
		help: "Scroll the history", target: forView, keys: []chord{{key.ModShift, key.NamePageUp}},
		run: onView(func(v *termView, _ layout.Context) { v.scrollPage(-1) }),
	},
	{
		help: "Scroll the history", target: forView, keys: []chord{{key.ModShift, key.NamePageDown}},
		run: onView(func(v *termView, _ layout.Context) { v.scrollPage(1) }),
	},
	{target: forView, keys: []chord{{key.ModShift, key.NameHome}}, run: onView(func(v *termView, _ layout.Context) { v.scrollToTop() })},
	{target: forView, keys: []chord{{key.ModShift, key.NameEnd}}, run: onView(func(v *termView, _ layout.Context) { v.scrollToBottom() })},
	{help: "Select in programs that use the mouse", keys: []chord{{key.ModShift, "Drag"}}},
	{help: "Text size", keys: macOr([]chord{appKey("="), appKey("+"), {cmdShift, "+"}}, []chord{appKey("="), appKey("+")}), run: textSize(1)},
	{help: "Text size", keys: []chord{appKey("-")}, run: textSize(-1)},
	{help: "Text size", keys: []chord{appKey("0")}, run: textSize(0)},
	{
		help: "Show or hide the sidebar", label: "Toggle the sidebar", icon: icSidebar, keys: []chord{keySidebar, {0, key.NameF2}},
		run: do(func(g *guiApp) { g.setHideSide(!g.hideSide) }),
	},
	{help: "Open a web address in the browser", keys: []chord{{macOr(key.ModCommand, key.ModCtrl), "Click"}}},
	{help: "Settings", label: "Settings", icon: icSettings, keys: []chord{keySettings}, run: do((*guiApp).openSettings)},
	{label: "Keyboard shortcuts", icon: icKeyboard, keys: []chord{keyHelp, appKey("/")}, run: do((*guiApp).openHelp)},
	{
		help: "Stop all sessions and quit", label: "Stop all sessions and quit", icon: icPower, keys: []chord{macOr(chord{cmdShift, "Q"}, appKey("Q"))},
		run: do((*guiApp).openQuitAll),
	},
	{
		help: "Quit; the sessions keep running", keys: []chord{macOr(chord{key.ModCommand, "Q"}, chord{0, "Close the window"})},
		run: do(func(g *guiApp) { g.win.Perform(system.ActionClose) }),
	},
}

// shortcut runs the action whose key ev is, and reports whether there was one.
func (g *guiApp) shortcut(gtx layout.Context, ev key.Event) bool {
	for i := range guiActions {
		a := &guiActions[i]
		if a.run != nil && slices.ContainsFunc(a.keys, func(c chord) bool { return c.matches(ev) }) && a.available(g) {
			a.run(g, gtx, ev)
			gtx.Execute(op.InvalidateCmd{})
			return true
		}
	}
	return false
}

// shortcutRows are the lines of the list of shortcuts: the keys, and what
// they do.
func shortcutRows() [][2]string {
	var rows [][2]string
	for _, a := range guiActions {
		if a.help == "" {
			continue
		}
		k := a.keys[0].String()
		if n := len(rows); n > 0 && rows[n-1][1] == a.help {
			rows[n-1][0] += ", " + k
			continue
		}
		rows = append(rows, [2]string{k, a.help})
	}
	return rows
}

// shortcutSection is a heading of the list of shortcuts and its rows.
type shortcutSection struct {
	title string
	rows  [][2]string
}

// shortcutSectionOf files each line of the list of shortcuts under a heading,
// by what it says; a line not named here goes under Window.
var shortcutSectionOf = map[string]string{
	"New session":                            "Sessions",
	"Previous or next session":               "Sessions",
	"Go to the next session waiting for you": "Sessions",
	"Rename the session":                     "Sessions",
	"Stop the session in the pane":           "Sessions",
	"Connect to a host over SSH":             "Sessions",

	"Type into it":                           "Panes",
	"Split right, split down":                "Panes",
	"Go to the pane on that side":            "Panes",
	"Zoom the pane, or show the split again": "Panes",

	"Copy, paste":                           "Terminal",
	"Find in the terminal and its history":  "Terminal",
	"Copy":                                  "Terminal",
	"Paste":                                 "Terminal",
	"Scroll the history":                    "Terminal",
	"Select in programs that use the mouse": "Terminal",
	"Open a web address in the browser":     "Terminal",
	"Text size":                             "Terminal",
}

// shortcutSections is the list of shortcuts under its headings.
func shortcutSections() []shortcutSection {
	sections := []shortcutSection{{title: "Sessions"}, {title: "Panes"}, {title: "Terminal"}, {title: "Window"}}
	for _, r := range shortcutRows() {
		i := slices.IndexFunc(sections, func(s shortcutSection) bool { return s.title == shortcutSectionOf[r[1]] })
		if i < 0 {
			i = len(sections) - 1
		}
		sections[i].rows = append(sections[i].rows, r)
	}
	return sections
}
