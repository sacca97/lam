//go:build gui

package app

import (
	"fmt"
	"image"
	"os"
	"sort"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

// The dialogs are the TUI's: a new session, rename, stop, stop everything,
// restore after a reboot, connect, update, settings, the shortcut list and
// the command palette. Each takes Enter and Esc as well as clicks.

// overlay is what floats over the window and takes the keyboard: a menu or
// a dialog, one at a time. nil when there is none.
type overlay interface{ isOverlay() }

// dialog is one kind of dialog, holding its own state.
type dialog interface {
	overlay
	frame() *dialogFrame
	layout(g *guiApp, gtx layout.Context)
	key(g *guiApp, gtx layout.Context, ev key.Event) // any key but Esc, which closes every dialog
	text(g *guiApp, s string)                        // typed or pasted text
}

// dialogFrame is what every dialog has: its fade-in, its scrolling and the
// tags of the scrim around it and of its card.
type dialogFrame struct {
	opened  time.Time
	scroll  int     // pixels the content of a tall card is scrolled up; the palette's first row shown
	rest    float32 // pixels scrolled that made no whole step yet
	scrim   bool
	cardTag bool
}

func (*dialogFrame) isOverlay()            {}
func (f *dialogFrame) frame() *dialogFrame { return f }
func (*dialogFrame) text(*guiApp, string)  {}
func (g *guiApp) dlg() dialog              { d, _ := g.overlay.(dialog); return d }
func isEnter(ev key.Event) bool            { return ev.Name == key.NameReturn || ev.Name == key.NameEnter }
func (g *guiApp) openStop(s sessionInfo)   { g.overlay = &stopDialog{target: s} }

func (g *guiApp) closeDialog() {
	g.overlay = nil
	if g.win != nil {
		g.win.Invalidate()
	}
}

func (g *guiApp) dialogText(s string) {
	if d := g.dlg(); d != nil {
		d.text(g, s)
	}
}

func (g *guiApp) dialogKey(gtx layout.Context, ev key.Event) {
	d := g.dlg()
	switch {
	case d == nil:
		return
	case ev.Name == key.NameEscape:
		if e, ok := d.(interface{ escape(g *guiApp) bool }); !ok || !e.escape(g) {
			g.closeDialog()
		}
	default:
		d.key(g, gtx, ev)
	}
	gtx.Execute(op.InvalidateCmd{})
}

// card is a dialog as the common frame draws it: a title, lines of text, the
// dialog's own content, a note and the buttons, right aligned.
type card struct {
	title           string
	body            []string
	ok, alt, cancel string // the buttons; "" for none
	danger          bool   // ok destroys something
	wide            bool
	dismiss         bool // a press outside closes it
	scrolls         bool // a card taller than the window scrolls its content
	note            string
	quiet           bool // the note is progress, not an error
	contentH        int
	content         func(at image.Point, w int, view image.Rectangle) // view is where scrolled content shows
	onOK, onAlt     func()
}

// dialogScrim dims the window under a dialog and reports a press on it.
func (g *guiApp) dialogScrim(gtx layout.Context, f *dialogFrame) (pressed bool) {
	size := gtx.Constraints.Max
	// Past the window's edges: while the dialog comes in it is drawn scaled
	// down (appear), and the scrim must still cover the whole window.
	over := image.Rect(-size.X/8, -size.Y/8, size.X+size.X/8, size.Y+size.Y/8)
	paint.FillShape(gtx.Ops, g.th.Scrim, clip.Rect(over).Op())
	st := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, &f.scrim)
	st.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &f.scrim, Kinds: pointer.Press})
		if !ok {
			return pressed
		}
		if _, ok := ev.(pointer.Event); ok {
			pressed = true
		}
	}
}

// dialogCard draws a dialog's card at r, keeps presses on it from the scrim,
// and returns how many steps of unit pixels it was scrolled. What is on the
// card is drawn before done is called: only then does a scroll over a row or
// a button, which takes the pointer, reach the card too.
func (g *guiApp) dialogCard(gtx layout.Context, f *dialogFrame, r image.Rectangle, unit int) (steps int, done func()) {
	g.panel(gtx, r)
	area := clip.Rect(r).Push(gtx.Ops)
	event.Op(gtx.Ops, &f.cardTag)
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &f.cardTag, Kinds: pointer.Press | pointer.Scroll, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Kind == pointer.Scroll {
			f.rest += pe.Scroll.Y
		}
	}
	steps = int(f.rest / float32(unit))
	f.rest -= float32(steps * unit)
	return steps, area.Pop
}

// scrollThumb draws a scroll bar's thumb at the right edge of track: of
// total, all but maxPos is in view, scrolled by pos.
func (g *guiApp) scrollThumb(gtx layout.Context, track image.Rectangle, pos, maxPos, total int) {
	trackPad, right := gtx.Dp(4), track.Max.X
	trackH := max(1, track.Dy()-2*trackPad)
	thumbH := min(max(gtx.Dp(20), trackH*(total-maxPos)/total), trackH)
	y := track.Min.Y + trackPad
	if maxPos > 0 && trackH > thumbH {
		y += (trackH - thumbH) * pos / maxPos
	}
	sbW := max(2, gtx.Dp(3))
	r := image.Rect(right-sbW, y, right, y+thumbH)
	paint.FillShape(gtx.Ops, g.th.Border, clip.UniformRRect(r, sbW/2).Op(gtx.Ops))
}

// layoutCard draws a dialog over a dimmed window.
func (g *guiApp) layoutCard(gtx layout.Context, f *dialogFrame, c card) {
	if g.dialogScrim(gtx, f) && c.dismiss {
		g.closeDialog()
		return
	}
	size := gtx.Constraints.Max
	pad, lineH := gtx.Dp(20), gtx.Dp(26)
	w := min(size.X-gtx.Dp(32), gtx.Dp(map[bool]unit.Dp{false: 520, true: 640}[c.wide]))
	noteH := 0
	if c.note != "" {
		noteH = lineH
	}
	h := pad + gtx.Dp(34) + len(c.body)*lineH + c.contentH + noteH + gtx.Dp(58)
	maxScroll := 0
	if c.scrolls && h > size.Y-gtx.Dp(32) {
		full := h
		h = max(size.Y-gtx.Dp(32), pad+gtx.Dp(34)+gtx.Dp(58)+noteH+lineH)
		maxScroll = full - h
	}
	top := panelTop(gtx, size.Y, h)
	r := image.Rect((size.X-w)/2, top, (size.X+w)/2, top+h)
	scrolled, done := g.dialogCard(gtx, f, r, 1)
	defer done()
	f.scroll = max(0, min(f.scroll+scrolled, maxScroll))

	defer g.shift(gtx, r.Min)()
	inner := w - 2*pad
	y := pad
	g.drawText(gtx, image.Pt(pad, y), g.th.TitleSize, font.SemiBold, g.th.Text, c.title, inner)
	y += gtx.Dp(34)
	for _, line := range c.body {
		g.drawText(gtx, image.Pt(pad, y), g.th.UISize, font.Normal, g.th.TextDim, line, inner)
		y += lineH
	}
	if c.content != nil {
		var view image.Rectangle
		if maxScroll > 0 {
			view = image.Rect(0, y, w, h-gtx.Dp(58)-noteH)
			st := clip.Rect(view).Push(gtx.Ops)
			c.content(image.Pt(pad, y-f.scroll), inner, view)
			st.Pop()
			g.scrollThumb(gtx, image.Rect(0, view.Min.Y, w-gtx.Dp(6), view.Max.Y), f.scroll, maxScroll, view.Dy()+maxScroll)
		} else {
			c.content(image.Pt(pad, y), inner, view)
		}
	}
	if c.note != "" {
		col := g.th.Danger
		if c.quiet {
			col = g.th.TextDim
		}
		g.drawText(gtx, image.Pt(pad, h-gtx.Dp(58)-lineH), g.th.SmallSize, font.Normal, col, c.note, inner)
	}

	buttonsY := h - pad - gtx.Dp(13)
	if c.scrolls {
		// A card whose content scrolls keeps its buttons apart, under a rule.
		footer := h - gtx.Dp(58)
		paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(0, footer), Max: image.Pt(w, footer+max(1, gtx.Dp(1)))}.Op())
		buttonsY = footer + gtx.Dp(29)
	}
	if act := g.cardButtons(gtx, c, image.Pt(w-pad, buttonsY)); act != nil {
		act()
	}
}

// cardButtons draws a card's buttons leftwards from at and returns what the
// one clicked does.
func (g *guiApp) cardButtons(gtx layout.Context, c card, at image.Point) (act func()) {
	x := at.X
	for _, b := range []struct {
		name, label string
		kind        buttonKind
		run         func()
	}{
		{"dlg-ok", c.ok, map[bool]buttonKind{false: btnPrimary, true: btnDangerPrimary}[c.danger], c.onOK},
		{"dlg-alt", c.alt, btnDanger, c.onAlt},
		{"dlg-cancel", c.cancel, btnSecondary, g.closeDialog},
	} {
		if b.label == "" {
			continue
		}
		bw, hit := g.button(gtx, clickID{name: b.name}, b.label, image.Pt(x, at.Y), true, b.kind)
		x -= bw + gtx.Dp(8)
		if hit && act == nil {
			act = b.run
		}
	}
	return act
}

// openNewSession starts a shell on the machine whose tab is in front, not the
// machine of the session that happens to be selected: with a host's session
// selected and this machine's tab open, the session belongs here.
func (g *guiApp) openNewSession() { g.newSessionOn(g.tabHost(), "") }

// newSessionOn starts a shell on host ("" for this machine) in dir, or in
// that machine's home folder when dir is "", and selects it.
func (g *guiApp) newSessionOn(host, dir string) {
	// The machine may be far away: ask it off the UI goroutine.
	go func() {
		if dir == "" && host == "" {
			// A host's server starts it in its own home; here an empty folder
			// would be wherever lam was started from.
			dir, _ = os.UserHomeDir()
		}
		name := ""
		c, err := g.clientFor(host)
		if err == nil {
			name, err = newShellSession(c, g.sessionsOn(host), dir)
		}
		if err == nil {
			g.refreshSessions() // so the new row exists when it is selected
		}
		g.onUI(func() {
			if serverStale(err) {
				g.markStale(host, true)
				g.offerServerRestart(host)
				return
			}
			if err != nil {
				g.say("New session: %v", err)
				return
			}
			g.filter = ""
			g.selectSession(sessionRef{Host: host, Name: name})
		})
	}()
}

// sessionsOn are the names taken on one machine, as that machine knows them.
func (g *guiApp) sessionsOn(host string) []sessionInfo {
	var out []sessionInfo
	for _, s := range g.allSessions() {
		if s.Host == host {
			out = append(out, s)
		}
	}
	return out
}

type renameDialog struct {
	dialogFrame
	field  textField
	target sessionInfo
	err    string
	busy   bool
}

func (g *guiApp) openRename(s sessionInfo) {
	d := &renameDialog{target: s}
	d.field.set(displayName(s))
	g.overlay = d
}

func (d *renameDialog) layout(g *guiApp, gtx layout.Context) {
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Rename session", ok: "Rename", cancel: "Cancel", note: d.err, contentH: gtx.Dp(44),
		onOK: func() { d.confirm(g) },
		content: func(at image.Point, w int, _ image.Rectangle) {
			g.drawField(gtx, image.Rect(at.X, at.Y, at.X+w, at.Y+gtx.Dp(36)), &d.field, "", d.busy)
		},
	})
}

func (d *renameDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	switch {
	case isEnter(ev):
		d.confirm(g)
	case d.busy:
	case d.field.key(ev):
		d.err = ""
	}
}

func (d *renameDialog) text(_ *guiApp, s string) {
	if !d.busy {
		d.field.insert(s)
		d.err = ""
	}
}

func (d *renameDialog) confirm(g *guiApp) {
	if d.busy {
		return
	}
	newName := strings.TrimSpace(d.field.String())
	if err := validSessionName(newName); err != nil {
		d.err = err.Error()
		return
	}
	old := d.target.ref()
	renamed := sessionRef{Host: old.Host, Name: newName}
	// The name it goes by, left as it was: it keeps following its folder and agent.
	if renamed == old || newName == displayName(d.target) {
		g.closeDialog()
		return
	}
	d.busy, d.err = true, ""
	go func() {
		c, err := g.clientFor(old.Host)
		if err == nil {
			err = c.Rename(old.Name, newName)
		}
		if err == nil {
			g.refreshSessions()
		}
		g.onUI(func() {
			if err != nil {
				d.busy, d.err = false, err.Error()
				return
			}
			g.layouts.rename(old, renamed)
			g.saveLayouts()
			g.dropPane(old)
			g.filter = ""
			g.selectSession(renamed)
			if g.overlay == d {
				g.closeDialog()
			}
		})
	}()
}

type stopDialog struct {
	dialogFrame
	target sessionInfo
}

func (d *stopDialog) layout(g *guiApp, gtx layout.Context) {
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Stop session", ok: "Stop", cancel: "Cancel", danger: true, onOK: func() { d.confirm(g) },
		body: []string{fmt.Sprintf("Stop %s?", displayName(d.target)), "Its running program will be terminated."},
	})
}

func (d *stopDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	if isEnter(ev) {
		d.confirm(g)
	}
}

func (d *stopDialog) confirm(g *guiApp) {
	t := d.target
	g.closeDialog()
	// The pane goes at once; the stop, which lists the sessions to be sure of
	// which one it is, runs aside.
	g.forgetPane(t.ref())
	go func() {
		c, err := g.clientFor(t.Host)
		if err == nil {
			err = c.killIdentity(t)
			_ = c.ClearUnread(t.Name)
		}
		g.onUI(func() {
			if err != nil {
				g.say("Stop %s: %v", displayName(t), err)
			}
			g.refreshAsync()
		})
	}()
}

// restartServerDialog confirms restarting a machine's lam server that is
// from another lam version.
type restartServerDialog struct {
	dialogFrame
	host string // "" for this machine
}

func (d *restartServerDialog) layout(g *guiApp, gtx layout.Context) {
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Restart the lam server", ok: "Restart", cancel: "Cancel", danger: true, onOK: func() { d.confirm(g) },
		body: []string{
			fmt.Sprintf("The lam server on %s is from another lam version and cannot hand its sessions over.", g.machineName(d.host)),
			"Restarting it restarts the programs running in its sessions: what they were doing stops. Agents resume their last conversation.",
		},
	})
}

func (d *restartServerDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	if isEnter(ev) {
		d.confirm(g)
	}
}

func (d *restartServerDialog) confirm(g *guiApp) {
	host := d.host
	g.closeDialog()
	g.say("Restarting the lam server on %s…", g.machineName(host))
	go func() {
		summary, err := restartServerOn(host)
		g.onUI(func() { g.restarted(host, summary, err) })
	}()
}

// installLamDialog offers to install lam on a host that has none, then
// connects to it.
type installLamDialog struct {
	dialogFrame
	host string
}

func (d *installLamDialog) layout(g *guiApp, gtx layout.Context) {
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Install lam on " + d.host, ok: "Install", cancel: "Cancel", onOK: func() { d.confirm(g) },
		body: []string{
			fmt.Sprintf("lam is not installed on %s.", d.host),
			"Installing it copies the lam program to ~/.local/bin there, over your SSH connection.",
		},
	})
}

func (d *installLamDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	if isEnter(ev) {
		d.confirm(g)
	}
}

func (d *installLamDialog) confirm(g *guiApp) {
	host := d.host
	g.closeDialog()
	g.say("Installing lam on %s…", host)
	go func() {
		tag, err := installLamOn(host)
		g.onUI(func() {
			if err != nil {
				g.say("Install lam on %s: %v", host, err)
				return
			}
			g.say("Installed lam %s on %s", tag, host)
			if g.overlay == nil {
				g.connectTo(host)
			}
		})
	}()
}

type quitAllDialog struct{ dialogFrame }

func (g *guiApp) openQuitAll() {
	if len(g.allSessions()) == 0 {
		g.win.Perform(system.ActionClose)
		return
	}
	g.overlay = &quitAllDialog{}
}

func (d *quitAllDialog) layout(g *guiApp, gtx layout.Context) {
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Stop everything", ok: "Stop all", cancel: "Cancel", danger: true, onOK: func() { d.confirm(g) },
		body: quitAllBody(g.allSessions(), g.link.Load() != nil),
	})
}

func (d *quitAllDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	if isEnter(ev) {
		d.confirm(g)
	}
}

func (*quitAllDialog) confirm(g *guiApp) {
	g.closeDialog()
	sessions := g.allSessions()
	go func() {
		failed := g.stopAll(sessions)
		g.onUI(func() {
			if len(failed) > 0 {
				g.say("Stop %s", strings.Join(failed, "; "))
				g.refreshAsync()
				return
			}
			g.win.Perform(system.ActionClose)
		})
	}()
}

// restoreAll reopens the sessions of a machine that ended with a reboot or
// a crash, resuming their agents, as soon as the window sees them.
func (g *guiApp) restoreAll(entries []manifestEntry, c *lamClient) {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name
	}
	g.say("Restoring %d session(s)…", len(names))
	go func() { // each agent is started again: this takes a while
		restored, failures, err := c.Restore(names)
		g.onUI(func() {
			switch {
			case err != nil:
				g.say("Restore sessions: %v", err)
			case len(failures) > 0:
				g.say("Restored %d session(s) · %s", restored, strings.Join(failures, "; "))
			default:
				g.say("Restored %d session(s)", restored)
			}
		})
		g.refreshSessions()
		g.onUI(func() {})
	}()
}

// revealDelta is how far a scrolled view must move for row r to be inside it,
// with margin to spare at the bottom.
func revealDelta(r, view image.Rectangle, margin int) int {
	switch {
	case r.Min.Y < view.Min.Y:
		return r.Min.Y - view.Min.Y
	case r.Max.Y > view.Max.Y-margin:
		return r.Max.Y - view.Max.Y + margin
	}
	return 0
}

// drawField draws a text field with its caret; placeholder shows while it is
// empty. A busy field has no caret.
func (g *guiApp) drawField(gtx layout.Context, r image.Rectangle, f *textField, placeholder string, busy bool) {
	border := g.th.Accent
	if busy {
		border = g.th.Border
	}
	g.surface(gtx, r, radMd, g.th.Surface, border)
	g.fieldText(gtx, f, image.Rect(r.Min.X+gtx.Dp(10), r.Min.Y, r.Max.X-gtx.Dp(10), r.Max.Y), g.th.UISize, placeholder, !busy)
}

// textField is a one-line editor using the TUI's editing helpers.
type textField struct {
	buf    []byte
	cursor int
	secret bool // shown as dots
	scroll int  // pixels the text is scrolled left, to keep the caret in view
}

// sync makes the field hold s, keeping the caret where it was when s is what it
// already shows.
func (f *textField) sync(s string) {
	if string(f.buf) != s {
		f.set(s)
	}
}

// fieldByteAt is the caret position (a byte offset into buf) nearest to x
// pixels from the start of the shown text.
func (g *guiApp) fieldByteAt(gtx layout.Context, f *textField, size unit.Sp, x int) int {
	var offs []int // the caret stops: every character boundary
	for i := 0; ; i = nextUTF8(f.buf, i) {
		offs = append(offs, i)
		if i == len(f.buf) {
			break
		}
	}
	width := func(i int) int {
		cf := textField{buf: f.buf, cursor: i, secret: f.secret}
		_, w, _ := g.shape(gtx, size, font.Normal, cf.shownBefore(), 1<<20)
		return w
	}
	// The width grows with the offset: find the first stop at or past x, then
	// the nearer of it and the one before.
	k := sort.Search(len(offs), func(n int) bool { return width(offs[n]) >= x })
	if k == len(offs) {
		return offs[len(offs)-1]
	}
	if k > 0 && x-width(offs[k-1]) < width(offs[k])-x {
		k--
	}
	return offs[k]
}

func (f *textField) set(s string)    { f.buf, f.cursor = []byte(s), len(s) }
func (f *textField) insert(s string) { f.buf, f.cursor = insertWizardText(f.buf, f.cursor, s) }
func (f *textField) String() string  { return string(f.buf) }

// shown is what the field displays: the text, or dots for a secret.
func (f *textField) shown() string {
	if f.secret {
		return strings.Repeat("•", len([]rune(string(f.buf))))
	}
	return string(f.buf)
}

// shownBefore is shown() up to the caret.
func (f *textField) shownBefore() string {
	before := string(f.buf[:max(0, min(f.cursor, len(f.buf)))])
	if f.secret {
		return strings.Repeat("•", len([]rune(before)))
	}
	return before
}

// key edits the field and reports whether the key was an editing key.
func (f *textField) key(ev key.Event) bool {
	ctrl := ev.Modifiers.Contain(key.ModCtrl)
	f.cursor = max(0, min(f.cursor, len(f.buf)))
	switch {
	case ev.Name == key.NameLeftArrow:
		f.cursor = len(popUTF8(f.buf[:f.cursor]))
	case ev.Name == key.NameRightArrow:
		f.cursor = nextUTF8(f.buf, f.cursor)
	case ev.Name == key.NameHome, ctrl && ev.Name == "A":
		f.cursor = 0
	case ev.Name == key.NameEnd, ctrl && ev.Name == "E":
		f.cursor = len(f.buf)
	case ev.Name == key.NameDeleteBackward && ev.Modifiers&(key.ModCtrl|key.ModAlt) != 0, ctrl && ev.Name == "W":
		f.buf, f.cursor = deleteWizardWord(f.buf, f.cursor)
	case ev.Name == key.NameDeleteBackward:
		f.buf, f.cursor = backspaceWizardText(f.buf, f.cursor)
	case ev.Name == key.NameDeleteForward:
		f.buf, f.cursor = deleteWizardText(f.buf, f.cursor)
	case ctrl && ev.Name == "U":
		f.buf, f.cursor = nil, 0
	default:
		return false
	}
	return true
}

// fieldText draws a field's text centred in area, scrolled so that the caret
// stays in view, and moves the caret to where a press lands. It is what the
// dialogs' fields and the sidebar's search share. It reports whether a press
// landed on it.
//
//nolint:revive // argument-limit: the field, its box, text size, placeholder and caret are what each caller differs in
func (g *guiApp) fieldText(gtx layout.Context, f *textField, area image.Rectangle, size unit.Sp, placeholder string, caret bool) (pressed bool) {
	maxW, cy := area.Dx(), area.Min.Y+area.Dy()/2
	shown, before := f.shown(), f.shownBefore()
	var pre preedit
	if caret {
		pre = g.composer.preedit()
	}
	_, px, _ := g.shape(gtx, size, font.Normal, before, 1<<20) // where a composed text starts,
	pw, cw := 0, px                                            // how wide it is, and the caret
	if pre.text != "" {
		runes := []rune(pre.text)
		_, cw, _ = g.shape(gtx, size, font.Normal, before+string(runes[:min(pre.caret, len(runes))]), 1<<20)
		_, pw, _ = g.shape(gtx, size, font.Normal, before+pre.text, 1<<20)
		pw -= px
		shown = before + pre.text + shown[len(before):]
	}
	_, tw, _ := g.shape(gtx, size, font.Normal, shown, 1<<20)
	if cw-f.scroll > maxW {
		f.scroll = cw - maxW
	}
	if cw < f.scroll {
		f.scroll = cw
	}
	f.scroll = max(0, min(f.scroll, tw-maxW+gtx.Dp(2)))

	hit := clip.Rect(area).Push(gtx.Ops)
	event.Op(gtx.Ops, f)
	pointer.CursorText.Add(gtx.Ops)
	hit.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: f, Kinds: pointer.Press})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Kind == pointer.Press {
			f.cursor = g.fieldByteAt(gtx, f, size, int(pe.Position.X)-area.Min.X+f.scroll)
			pressed = true
		}
	}

	defer clip.Rect(area).Push(gtx.Ops).Pop()
	if shown == "" && placeholder != "" {
		at := area.Min.X
		if caret {
			at += gtx.Dp(3) // clear of the caret
		}
		g.drawTextMid(gtx, image.Pt(at, cy), size, font.Normal, g.th.TextFaint, placeholder, 1<<20)
	} else {
		g.drawTextMid(gtx, image.Pt(area.Min.X-f.scroll, cy), size, font.Normal, g.th.Text, shown, 1<<20)
	}
	if caret {
		cx := area.Min.X + cw - f.scroll
		half := gtx.Dp(9)
		if pw > 0 {
			paint.FillShape(gtx.Ops, g.th.Accent, clip.Rect(image.Rect(area.Min.X+px-f.scroll, cy+half, area.Min.X+px-f.scroll+pw, cy+half+max(1, gtx.Dp(1)))).Op())
		}
		g.caretAt(image.Rect(cx, cy-half, cx+1, cy+half))
		paint.FillShape(gtx.Ops, g.th.Text, clip.Rect{Min: image.Pt(cx, cy-half), Max: image.Pt(cx+max(1, gtx.Dp(1)), cy+half)}.Op())
	}
	return pressed
}
