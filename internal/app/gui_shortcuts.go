//go:build gui

package app

import (
	"slices"
	"strings"
	"sync"

	"gioui.org/io/key"
)

// Changed shortcuts. The settings keep, for each action changed, the key that
// takes the place of its main one, or nothing for an action to go without.
// What an action answers to beside that (Ctrl+Insert for copying) stays.

type chordMod struct {
	name string
	mod  key.Modifiers
}

// chordModNames are the modifiers as a saved shortcut has them.
var chordModNames = []chordMod{{"ctrl", key.ModCtrl}, {"alt", key.ModAlt}, {"cmd", key.ModCommand}, {"shift", key.ModShift}}

// saved is the chord as the settings keep it: ctrl+shift+K.
func (c chord) saved() string {
	var b strings.Builder
	for _, m := range chordModNames {
		if c.mods.Contain(m.mod) {
			b.WriteString(m.name + "+")
		}
	}
	return b.String() + string(c.name)
}

func parseChord(s string) (c chord, ok bool) {
	for again := true; again; {
		again = false
		for _, m := range chordModNames {
			if rest, found := strings.CutPrefix(s, m.name+"+"); found && rest != "" {
				c.mods, s, again = c.mods|m.mod, rest, true
			}
		}
	}
	if s == "" || len(s) > 1 && strings.Contains(s, "+") || slices.ContainsFunc(chordModNames, func(m chordMod) bool { return m.name == s }) {
		return chord{}, false
	}
	c.name = key.Name(s)
	return c, true
}

// shownKeys are the shortcuts the window's buttons name, by action.
var shownKeys = map[string]*chord{
	"palette": &keyPalette, "new": &keyNew, "connect": &keyConnect, "rename": &keyRename, "stop": &keyStop, "zoom": &keyZoom,
	"split-right": &keySplitRight, "split-down": &keySplitDown, "sidebar": &keySidebar, "waiting": &keyWaiting,
	"files": &keyFiles, "find": &keyFind, "settings": &keySettings, "help": &keyHelp,
}

// defaultKeys are the keys each action comes with.
var defaultKeys = sync.OnceValue(func() map[string][]chord {
	m := map[string][]chord{}
	for _, a := range guiActions {
		if a.id != "" {
			m[a.id] = a.keys
		}
	}
	return m
})

// applyShortcuts gives every action its keys: those it comes with, but for
// the ones changed.
func applyShortcuts(changed map[string]string) {
	taken := map[chord]bool{} // a chosen key is taken from whatever had it by default
	for _, s := range changed {
		if c, ok := parseChord(s); ok {
			taken[c] = true
		}
	}
	defaults := defaultKeys()
	for i := range guiActions {
		a := &guiActions[i]
		if a.id == "" {
			continue
		}
		keys := slices.Clone(defaults[a.id])
		s, own := changed[a.id]
		if own {
			keys = keys[1:]
		}
		keys = slices.DeleteFunc(keys, func(c chord) bool { return taken[c] })
		if c, ok := parseChord(s); own && ok {
			keys = append([]chord{c}, keys...)
		}
		a.keys = keys
		if shown := shownKeys[a.id]; shown != nil {
			*shown = chord{}
			if len(keys) > 0 {
				*shown = keys[0]
			}
		}
	}
}

// setShortcut makes c the main key of an action; the zero chord leaves it
// without. It returns the action that had the key, if one did.
func (g *guiApp) setShortcut(a *guiAction, c chord) (from *guiAction) {
	changed := map[string]string{}
	for id, s := range g.settings.GUIKeys {
		if other, ok := parseChord(s); id != a.id && ok && c.name != "" && other == c {
			s = "" // chosen for that one before
		}
		changed[id] = s
	}
	if c.name != "" {
		for i := range guiActions {
			if o := &guiActions[i]; o.id != a.id && o.run != nil && slices.Contains(o.keys, c) {
				from = o
			}
		}
	}
	changed[a.id] = ""
	if c.name != "" {
		changed[a.id] = c.saved()
	}
	if d := defaultKeys()[a.id]; len(d) > 0 && d[0] == c {
		delete(changed, a.id)
	}
	g.useShortcuts(changed)
	return from
}

// resetShortcut gives an action the key it came with again.
func (g *guiApp) resetShortcut(id string) {
	changed := map[string]string{}
	for k, s := range g.settings.GUIKeys {
		if k != id {
			changed[k] = s
		}
	}
	g.useShortcuts(changed)
}

func (g *guiApp) useShortcuts(changed map[string]string) {
	g.settings.GUIKeys = changed
	saveSettings(g.settings)
	applyShortcuts(changed)
}

// usableChord says why a key cannot be a shortcut, "" when it can.
func usableChord(c chord) string {
	function := len(c.name) > 1 && c.name[0] == 'F' && c.name[1] >= '1' && c.name[1] <= '9'
	page := slices.Contains([]key.Name{key.NamePageUp, key.NamePageDown, key.NameHome, key.NameEnd}, c.name)
	if c.mods&^key.ModShift == 0 && !function && (!page || c.mods == 0) {
		return "That key alone is for typing: hold " + macOr("⌘, ⌥ or ⌃", "Ctrl or Alt") + " with it."
	}
	for i := range guiActions {
		a := &guiActions[i]
		if a.id == "" && a.run != nil && slices.ContainsFunc(a.keys, func(k chord) bool {
			return c.mods == k.mods && k.matches(key.Event{Name: c.name, Modifiers: c.mods})
		}) {
			return c.String() + " always does this: " + a.help + "."
		}
	}
	return ""
}
