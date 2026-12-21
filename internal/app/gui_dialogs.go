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
	"gioui.org/widget"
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
	scroll  int // pixels the content of a tall card is scrolled up; the palette's first row shown
	scrim   bool
	cardTag bool
}

func (*dialogFrame) isOverlay()            {}
func (f *dialogFrame) frame() *dialogFrame { return f }
func (*dialogFrame) text(*guiApp, string)  {}
func (g *guiApp) dlg() dialog              { d, _ := g.overlay.(dialog); return d }
func isEnter(ev key.Event) bool            { return ev.Name == key.NameReturn || ev.Name == key.NameEnter }
func (g *guiApp) openSettings()            { g.overlay = &settingsDialog{} }
func (g *guiApp) openHelp()                { g.overlay = &helpDialog{} }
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
		g.closeDialog()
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
// and returns how far it was scrolled.
func (g *guiApp) dialogCard(gtx layout.Context, f *dialogFrame, r image.Rectangle) (scrollY float32) {
	area := clip.Rect(r).Push(gtx.Ops)
	event.Op(gtx.Ops, &f.cardTag)
	area.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &f.cardTag, Kinds: pointer.Press | pointer.Scroll, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Kind == pointer.Scroll {
			scrollY += pe.Scroll.Y
		}
	}
	g.panel(gtx, r)
	return scrollY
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
	f.scroll = max(0, min(f.scroll+int(g.dialogCard(gtx, f, r)), maxScroll))

	defer op.Offset(r.Min).Push(gtx.Ops).Pop()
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

type helpDialog struct{ dialogFrame }

func (*helpDialog) key(g *guiApp, _ layout.Context, _ key.Event) { g.closeDialog() }

func (d *helpDialog) layout(g *guiApp, gtx layout.Context) {
	sections, lineH, headH := shortcutSections(), gtx.Dp(30), gtx.Dp(settingHeadH)
	h := 0
	for i, s := range sections {
		if i > 0 {
			h += gtx.Dp(settingGroupGap)
		}
		h += headH + len(s.rows)*lineH
	}
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Shortcuts", cancel: "Close", wide: true, dismiss: true, scrolls: true, contentH: h,
		content: func(at image.Point, w int, _ image.Rectangle) {
			// As in the palette and the menus: what it does, then its keys at the right.
			y := at.Y
			for i, s := range sections {
				if i > 0 {
					y += gtx.Dp(settingGroupGap)
				}
				g.sectionLabel(gtx, image.Pt(at.X+gtx.Dp(4), y+headH/2+gtx.Dp(2)), s.title, w)
				y += headH
				box := image.Rect(at.X, y, at.X+w, y+len(s.rows)*lineH)
				g.surface(gtx, box, radMd, g.th.Surface, g.th.Border)
				for j, r := range s.rows {
					cy := y + lineH/2
					if j > 0 {
						paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(box.Min.X+gtx.Dp(rowInset), y), Max: image.Pt(box.Max.X-gtx.Dp(rowInset), y+max(1, gtx.Dp(1)))}.Op())
					}
					kw := g.keyChips(gtx, box.Max.X-gtx.Dp(rowInset), cy, r[0], true)
					g.drawTextMid(gtx, image.Pt(box.Min.X+gtx.Dp(rowInset), cy), g.th.SmallSize, font.Normal, g.th.Text, r[1], max(1, w-kw-gtx.Dp(3*rowInset)))
					y += lineH
				}
			}
		},
	})
}

// settingKind is how a setting is shown and changed.
type settingKind int

const (
	settingStepper settingKind = iota // one of several: the value between arrows that step it
	settingToggle                     // on or off: a switch
	settingAction                     // a word in the accent that does something
)

type settingRow struct {
	section string // the heading over it, "" when it continues the group above
	label   string
	desc    string // short helper text under the label
	kind    settingKind
	value   func(g *guiApp) string // "On" or "Off" for a toggle
	change  func(g *guiApp, step int)
}

func onOff(on bool) string { return map[bool]string{true: "On", false: "Off"}[on] }

// settingNoSplits is what the split layouts row says with nothing to un-split.
const settingNoSplits = "No splits"

// settingInert says whether an action's value is a state, drawn quietly,
// rather than something a click does.
func settingInert(v string) bool {
	return v == settingNoSplits || v == "Checking…" || strings.HasPrefix(v, "Restart to use")
}

var settingRows = []settingRow{
	{
		"Appearance", "Theme", "Dark or light, for the window and the terminal", settingStepper,
		func(g *guiApp) string { return map[bool]string{true: "Dark", false: "Light"}[g.th.Dark] },
		func(g *guiApp, _ int) {
			g.settings.GUITheme = map[bool]string{true: "light", false: "dark"}[g.th.Dark] // the other one
			g.setTheme(g.settings.GUITheme)
		},
	},
	{
		"", "Text size", "Terminal text, in points", settingStepper,
		func(g *guiApp) string { return textSizeLabel(g.fontSize(), g.settings.GUIFontSize == 0) },
		func(g *guiApp, step int) {
			g.settings.GUIFontSize = min(max(g.fontSize()+float32(step)*0.5, minGUIFontSize), maxGUIFontSize)
		},
	},
	{
		"Terminal", "Smooth scrolling", "Glide through the history instead of jumping", settingToggle,
		func(g *guiApp) string { return onOff(!g.settings.NoSmoothScroll) },
		func(g *guiApp, _ int) {
			g.settings.NoSmoothScroll = !g.settings.NoSmoothScroll
		},
	},
	{
		"", "Instant typing", "On a slow connection, show what you type before the host answers", settingToggle,
		func(g *guiApp) string { return onOff(!g.settings.NoPredictTyping) },
		func(g *guiApp, _ int) {
			g.settings.NoPredictTyping = !g.settings.NoPredictTyping
		},
	},
	{
		"", "Scroll speed", "How far the wheel and trackpad scroll", settingStepper,
		func(g *guiApp) string {
			sp := g.settings.GUIScrollSpeed
			if sp <= 0 {
				return "1x (default)"
			}
			return fmt.Sprintf("%.2gx", sp)
		},
		func(g *guiApp, step int) {
			speeds := []float32{0.5, 0.75, 1, 1.25, 1.5, 2}
			cur := g.settings.GUIScrollSpeed
			if cur <= 0 {
				cur = 1
			}
			idx := 2
			for i, v := range speeds {
				if v == cur {
					idx = i
					break
				}
			}
			idx = min(max(idx+step, 0), len(speeds)-1)
			if speeds[idx] == 1 {
				g.settings.GUIScrollSpeed = 0
			} else {
				g.settings.GUIScrollSpeed = speeds[idx]
			}
		},
	},
	{
		"Sidebar", "Sort sessions by", "Alphabetically, or the ones typed into last first", settingStepper,
		func(g *guiApp) string {
			if g.sortByRecentUse() {
				return "Recent"
			}
			return "Name"
		},
		func(g *guiApp, _ int) {
			g.settings.GUISort = map[bool]string{false: sortByRecent}[g.sortByRecentUse()]
		},
	},
	{
		"", "Split layouts", "Un-split every pane; the sessions keep running", settingAction,
		func(g *guiApp) string {
			if len(g.layouts) == 0 {
				return settingNoSplits
			}
			return fmt.Sprintf("Un-split %d", len(g.layouts))
		},
		func(g *guiApp, step int) {
			if step < 0 || len(g.layouts) == 0 {
				return
			}
			g.layouts = nil
			g.pruneDividers()
			g.zoomed = false
			g.saveLayouts()
		},
	},
	{
		"Notifications", "Notify when an agent finishes", "A desktop notification when it is done or needs you", settingToggle,
		func(g *guiApp) string { return onOff(!g.settings.MuteNotifications) },
		func(g *guiApp, _ int) {
			g.settings.MuteNotifications = !g.settings.MuteNotifications
			g.mu.Lock()
			g.mute = g.settings.MuteNotifications
			g.mu.Unlock()
		},
	},
	{
		"Updates", "Look for updates", "Check GitHub for new releases once a day", settingToggle,
		func(g *guiApp) string { return onOff(updateChecksOn(g.settings)) },
		func(g *guiApp, _ int) {
			s := &g.settings
			s.NoUpdateCheck = !s.NoUpdateCheck
			switch {
			case s.NoUpdateCheck:
				g.upd.forget() // an update it found no longer shows
			case time.Since(readUpdateRecord().CheckedAt) >= updateCheckEvery:
				g.checkUpdateAsync()
			default:
				g.upd.restore(readUpdateRecord().Tag)
			}
		},
	},
	{
		"", "Keyboard shortcuts", "Every shortcut of the window", settingAction,
		func(*guiApp) string { return "View" },
		func(g *guiApp, step int) {
			if step >= 0 {
				g.openHelp()
			}
		},
	},
	{
		"", "lam " + shownVersion(), "Look for a newer release now, or install it", settingAction,
		func(g *guiApp) string { return g.upd.versionStatus() },
		func(g *guiApp, step int) {
			switch _, ok := g.upd.available(); {
			case step < 0:
			case ok:
				g.openUpdate()
			default:
				g.checkUpdateAsync()
			}
		},
	},
}

func (g *guiApp) changeSetting(row, step int) {
	settingRows[row].change(g, step)
	saveSettings(g.settings)
	if g.win != nil {
		g.win.Invalidate()
	}
}

const (
	settingRowH     = 48 // dp
	settingHeadH    = 26
	settingGroupGap = 10
)

type settingsDialog struct {
	dialogFrame
	row    int
	reveal bool // bring the row into view
	keyed  bool // the keys moved through the rows: the current one is marked
}

func (d *settingsDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	if !d.keyed {
		// The first key marks the current row; only then do keys move or change it.
		d.keyed, d.reveal = true, true
		return
	}
	switch {
	case ev.Name == key.NameUpArrow, ev.Name == key.NameTab && ev.Modifiers.Contain(key.ModShift):
		d.row, d.reveal = max(0, d.row-1), true
	case ev.Name == key.NameDownArrow, ev.Name == key.NameTab:
		d.row, d.reveal = min(len(settingRows)-1, d.row+1), true
	case ev.Name == key.NameLeftArrow:
		g.changeSetting(d.row, -1)
	case ev.Name == key.NameRightArrow, isEnter(ev), ev.Name == key.NameSpace:
		g.changeSetting(d.row, 1)
	}
}

func (d *settingsDialog) layout(g *guiApp, gtx layout.Context) {
	type group struct {
		title string
		start int
		end   int
	}
	var groups []group
	for i, row := range settingRows {
		if row.section != "" || len(groups) == 0 {
			groups = append(groups, group{title: row.section, start: i, end: i + 1})
		} else {
			groups[len(groups)-1].end = i + 1
		}
	}
	h := 0
	for gi, grp := range groups {
		if gi > 0 {
			h += gtx.Dp(settingGroupGap)
		}
		h += gtx.Dp(settingHeadH) + (grp.end-grp.start)*gtx.Dp(settingRowH)
	}
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Settings", cancel: "Done", dismiss: true, scrolls: true, contentH: h,
		content: func(at image.Point, w int, view image.Rectangle) {
			y := at.Y
			radius := gtx.Dp(radMd)
			for gi, grp := range groups {
				if gi > 0 {
					y += gtx.Dp(settingGroupGap)
				}
				g.sectionLabel(gtx, image.Pt(at.X+gtx.Dp(4), y+gtx.Dp(settingHeadH)/2+gtx.Dp(2)), grp.title, w)
				y += gtx.Dp(settingHeadH)

				cardR := image.Rect(at.X, y, at.X+w, y+(grp.end-grp.start)*gtx.Dp(settingRowH))
				paint.FillShape(gtx.Ops, g.th.Surface, clip.UniformRRect(cardR, radius).Op(gtx.Ops))
				func() {
					defer clip.UniformRRect(cardR, radius).Push(gtx.Ops).Pop()
					for i := grp.start; i < grp.end; i++ {
						r := image.Rect(at.X, y, at.X+w, y+gtx.Dp(settingRowH))
						if i > grp.start {
							paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(at.X+gtx.Dp(rowInset), y), Max: image.Pt(at.X+w-gtx.Dp(rowInset), y+max(1, gtx.Dp(1)))}.Op())
						}
						if d.reveal && i == d.row && !view.Empty() {
							d.scroll += revealDelta(r, view, gtx.Dp(6))
							d.reveal = false
							gtx.Execute(op.InvalidateCmd{})
						}
						d.layoutRow(g, gtx, i, settingRows[i], r)
						y += gtx.Dp(settingRowH)
					}
				}()
				paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: clip.UniformRRect(cardR, radius).Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
			}
		},
	})
}

func (d *settingsDialog) layoutRow(g *guiApp, gtx layout.Context, i int, row settingRow, r image.Rectangle) {
	c := g.clickable(clickID{name: "setting", i: i})
	cPrev := g.clickable(clickID{name: "setting-prev", i: i})
	cNext := g.clickable(clickID{name: "setting-next", i: i})
	switch {
	case cPrev.Clicked(gtx):
		d.row = i
		g.changeSetting(i, -1)
		gtx.Execute(op.InvalidateCmd{})
	case cNext.Clicked(gtx), c.Clicked(gtx):
		d.row = i
		g.changeSetting(i, 1)
		gtx.Execute(op.InvalidateCmd{})
	}
	defer clickAt(gtx, c, r, func(gtx layout.Context) {
		if i == d.row && d.keyed {
			paint.FillShape(gtx.Ops, g.th.Selected, clip.Rect{Max: r.Size()}.Op())
		} else if c.Hovered() || cPrev.Hovered() || cNext.Hovered() {
			paint.FillShape(gtx.Ops, g.th.Hover, clip.Rect{Max: r.Size()}.Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
	}).Pop()
	cy, right := r.Dy()/2, r.Dx()-gtx.Dp(rowInset)
	value := row.value(g)
	// The words take the room the control at the right leaves.
	ctrlW := gtx.Dp(32)
	if row.kind != settingToggle {
		_, vw, _ := g.shape(gtx, g.th.SmallSize, font.Normal, value, 1<<20)
		ctrlW = vw
		if row.kind == settingStepper {
			ctrlW += 2*iconSizeSmall(gtx) + gtx.Dp(12)
		}
	}
	labelMax := max(1, right-ctrlW-gtx.Dp(sp4)-gtx.Dp(rowInset))
	if row.desc != "" {
		g.drawTextMid(gtx, image.Pt(gtx.Dp(rowInset), cy-gtx.Dp(8)), g.th.UISize, font.Medium, g.th.Text, row.label, labelMax)
		g.drawTextMid(gtx, image.Pt(gtx.Dp(rowInset), cy+gtx.Dp(9)), g.th.TinySize, font.Normal, g.th.TextDim, row.desc, labelMax)
	} else {
		g.drawTextMid(gtx, image.Pt(gtx.Dp(rowInset), cy), g.th.UISize, font.Medium, g.th.Text, row.label, labelMax)
	}
	switch row.kind {
	case settingToggle:
		g.toggleSwitch(gtx, right, cy, value == "On")
	case settingAction:
		col := g.th.Accent
		if settingInert(value) {
			col = g.th.TextFaint
		}
		g.drawTextRightMid(gtx, image.Pt(right, cy), g.th.SmallSize, col, value)
	case settingStepper:
		is, padHit := iconSizeSmall(gtx), gtx.Dp(4)
		arrow := func(c *widget.Clickable, ic iconID, r image.Rectangle) {
			col := g.th.TextFaint
			if c.Hovered() {
				col = g.th.Text
			}
			clickArea(gtx, c, r, func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
			drawIcon(gtx, ic, image.Pt((r.Min.X+r.Max.X)/2, cy), is, col)
		}
		arrow(cNext, icChevronRight, image.Rect(right-is-padHit, 0, right+padHit, r.Dy()))
		vw := g.drawTextRightMid(gtx, image.Pt(right-is-gtx.Dp(4), cy), g.th.SmallSize, g.th.Text, value)
		lx := right - is - gtx.Dp(8) - vw - is
		arrow(cPrev, icChevronLeft, image.Rect(lx-padHit, 0, lx+is+padHit, r.Dy()))
	}
}

func textSizeLabel(size float32, desktop bool) string {
	label := strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.1f", size), "0"), ".")
	if desktop {
		label += " (default)"
	}
	return label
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
	shown := f.shown()
	_, cw, _ := g.shape(gtx, size, font.Normal, f.shownBefore(), 1<<20)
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
	if len(f.buf) == 0 && placeholder != "" {
		g.drawTextMid(gtx, image.Pt(area.Min.X, cy), size, font.Normal, g.th.TextFaint, placeholder, 1<<20)
	} else {
		g.drawTextMid(gtx, image.Pt(area.Min.X-f.scroll, cy), size, font.Normal, g.th.Text, shown, 1<<20)
	}
	if caret {
		cx := area.Min.X + cw - f.scroll
		half := gtx.Dp(9)
		paint.FillShape(gtx.Ops, g.th.Text, clip.Rect{Min: image.Pt(cx, cy-half), Max: image.Pt(cx+max(1, gtx.Dp(1)), cy+half)}.Op())
	}
	return pressed
}
