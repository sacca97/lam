//go:build gui

package app

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"gioui.org/io/key"
	gh "go.mitchellh.com/libghostty"
)

// ghosttyKey is a libghostty key and the character it types without Shift,
// which the encoder needs for Ctrl and Alt combinations and the kitty
// keyboard protocol.
type ghosttyKey struct {
	k  gh.Key
	cp rune
}

// ghosttyKeys maps Gio key names to libghostty keys.
var ghosttyKeys = func() map[key.Name]ghosttyKey {
	m := map[key.Name]ghosttyKey{ //nolint:exhaustive // Gio's key names include modifiers and F-keys; those are added below or have no terminal encoding
		"-": {gh.KeyMinus, '-'}, "=": {gh.KeyEqual, '='}, "[": {gh.KeyBracketLeft, '['}, "]": {gh.KeyBracketRight, ']'},
		"\\": {gh.KeyBackslash, '\\'}, ";": {gh.KeySemicolon, ';'}, "'": {gh.KeyQuote, '\''}, ",": {gh.KeyComma, ','},
		".": {gh.KeyPeriod, '.'}, "/": {gh.KeySlash, '/'}, "`": {gh.KeyBackquote, '`'}, key.NameSpace: {gh.KeySpace, ' '},
		key.NameReturn: {gh.KeyEnter, 0}, key.NameEnter: {gh.KeyNumpadEnter, 0}, key.NameTab: {gh.KeyTab, 0},
		key.NameEscape: {gh.KeyEscape, 0}, key.NameDeleteBackward: {gh.KeyBackspace, 0}, key.NameDeleteForward: {gh.KeyDelete, 0},
		key.NameUpArrow: {gh.KeyArrowUp, 0}, key.NameDownArrow: {gh.KeyArrowDown, 0}, key.NameLeftArrow: {gh.KeyArrowLeft, 0},
		key.NameRightArrow: {gh.KeyArrowRight, 0}, key.NameHome: {gh.KeyHome, 0}, key.NameEnd: {gh.KeyEnd, 0},
		key.NamePageUp: {gh.KeyPageUp, 0}, key.NamePageDown: {gh.KeyPageDown, 0}, key.NameInsert: {gh.KeyInsert, 0},
	}
	for i := range 26 {
		m[key.Name(rune('A'+i))] = ghosttyKey{gh.KeyA + gh.Key(i), rune('a' + i)}
	}
	for i := range 10 {
		m[key.Name(rune('0'+i))] = ghosttyKey{gh.KeyDigit0 + gh.Key(i), rune('0' + i)}
	}
	for i := range 12 {
		m[key.Name(fmt.Sprintf("F%d", i+1))] = ghosttyKey{gh.KeyF1 + gh.Key(i), 0}
	}
	return m
}()

// encodeKey turns a key press into the bytes the program expects, using
// libghostty's encoder with the terminal's current modes (application cursor
// keys, the kitty keyboard protocol, modifyOtherKeys). Plain printable text
// is not handled here: it arrives as key.EditEvent.
func encodeKey(enc *gh.KeyEncoder, ev *gh.KeyEvent, t *gh.Terminal, name key.Name, mods key.Modifiers) ([]byte, bool) {
	gk, ok := ghosttyKeyOf(name, mods)
	if !ok {
		return nil, false
	}
	enc.SetOptFromTerminal(t)
	m := ghosttyMods(mods)
	ev.SetAction(gh.KeyActionPress)
	ev.SetKey(gk.k)
	ev.SetMods(m)
	ev.SetConsumedMods(0)
	ev.SetUnshiftedCodepoint(gk.cp)
	text := ""
	if gk.cp != 0 {
		text = string(gk.cp)
		if m&gh.ModShift != 0 && gk.cp >= 'a' && gk.cp <= 'z' {
			text = strings.ToUpper(text)
			ev.SetConsumedMods(gh.ModShift)
		}
	}
	ev.SetUTF8(text)
	out, err := enc.Encode(ev)
	if err != nil || len(out) == 0 {
		return nil, false
	}
	if flags, _ := t.KittyKeyboardFlags(); flags == 0 {
		out = classicCtrl(out)
	}
	return out, true
}

// ghosttyKeyOf is the libghostty key for a key name; with Ctrl or Alt, a
// character of another layout is one too.
func ghosttyKeyOf(name key.Name, mods key.Modifiers) (ghosttyKey, bool) {
	if gk, ok := ghosttyKeys[name]; ok {
		return gk, true
	}
	if r, n := utf8.DecodeRuneInString(string(name)); n == len(name) && r >= ' ' && mods&(key.ModCtrl|key.ModAlt) != 0 {
		return ghosttyKey{gh.KeyUnidentified, r}, true
	}
	return ghosttyKey{}, false
}

// classicCtrl is for when the kitty protocol is off: a Ctrl combination the
// encoder can only express as CSI u (Ctrl+[, Ctrl+I, Ctrl+Shift+letter) has
// a classic control character, after an Esc for Alt.
func classicCtrl(out []byte) []byte {
	var cp, mod int
	if out[len(out)-1] != 'u' {
		return out
	}
	if _, err := fmt.Sscanf(string(out), "\x1b[%d;%du", &cp, &mod); err != nil || (mod-1)&4 == 0 || cp < '@' || cp >= 0x7f {
		return out
	}
	if (mod-1)&2 != 0 {
		return []byte{0x1b, byte(cp) & 0x1f}
	}
	return []byte{byte(cp) & 0x1f}
}

func ghosttyMods(mods key.Modifiers) (m gh.Mods) {
	for _, p := range [...]struct {
		k key.Modifiers
		g gh.Mods
	}{{key.ModShift, gh.ModShift}, {key.ModCtrl, gh.ModCtrl}, {key.ModAlt, gh.ModAlt}, {key.ModSuper, gh.ModSuper}} {
		if mods.Contain(p.k) {
			m |= p.g
		}
	}
	return m
}
