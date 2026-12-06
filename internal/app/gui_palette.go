//go:build gui

package app

import (
	"image"
	"slices"
	"sort"
	"strings"

	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// The command palette: one box to reach a session or anything lam can do.

type paletteItem struct {
	label, detail string
	keys          string       // its shortcut, drawn as keys
	icon          iconID       // an action's icon
	s             *sessionInfo // a session, drawn with its state's dot
	run           func()
}

const paletteRows = 9

func (g *guiApp) openPalette() { g.dlg = dialog{kind: dlgPalette} }

// paletteAll is everything the palette offers now: the sessions on every
// machine, then the actions that make sense for what is on screen.
func (g *guiApp) paletteAll() []paletteItem {
	var items []paletteItem
	add := func(ic iconID, label, keys string, run func()) {
		items = append(items, paletteItem{label: label, keys: keys, icon: ic, run: run})
	}
	mod := "Ctrl+Shift+"
	if guiMac {
		mod = "⌘"
	}
	for _, s := range g.allSessions() {
		name := s.ref()
		label := displayName(s)
		where := providerName(s)
		if s.CWD != "" {
			where += " · " + shortenHomePath(s.CWD, g.sourceFor(s.Host))
		}
		items = append(items, paletteItem{label: label, detail: where, s: &s, run: func() { g.selectSession(name); g.setFocus(focusMain) }})
	}
	add(icPlus, "New session", mod+"N", g.openNewSession)
	if host := g.remoteHost(); host != "" {
		add(icServer, "Disconnect from "+host, "", g.openConnect)
	}
	add(icServer, "Connect to a host", mod+"O", g.openConnect)
	if s, ok := g.selectedInfo(); ok {
		add(icPencil, "Rename "+displayName(s), mod+"R", func() { g.openRename(s) })
		add(icStop, "Stop "+displayName(s), mod+"W", func() { g.openStop(s) })
		add(icSplitRight, "Split right", mod+"D", func() { g.splitPane(splitRight) })
		splitDownKeys := mod + "T"
		if guiMac {
			splitDownKeys = "⌘⇧D"
		}
		add(icSplitDown, "Split down", splitDownKeys, func() { g.splitPane(splitDown) })
		add(icZoomIn, "Zoom the pane", mod+"Z", func() { g.zoomed = !g.zoomed })
		if g.layouts.of(s.ref()) != nil {
			add(icTakeOut, "Take "+displayName(s)+" out of the split", "", func() { g.dropFromLayouts(s.ref()) })
		}
	}
	shown := g.currentLayout().names()
	for _, o := range g.allSessions() {
		if name := o.ref(); g.selected.Name != "" && !slices.Contains(shown, name) {
			add(icSplitRight, "Show "+displayName(o)+" beside", "", func() { g.placeBeside(name, splitRight) })
		}
	}
	add(icSidebar, "Toggle the sidebar", mod+"B", func() { g.setHideSide(!g.hideSide) })
	if g.groupByState() {
		add(icByProject, "Group sessions by project", "", func() { g.setGroupByState(false) })
	} else {
		add(icByState, "Group sessions by state", "", func() { g.setGroupByState(true) })
	}
	add(icSearch, "Search sessions", mod+"F", func() { g.focus = focusFilter; g.setHideSide(false) })
	add(icSettings, "Settings", mod+",", func() { g.dlg = dialog{kind: dlgSettings} })
	add(icKeyboard, "Keyboard shortcuts", "F1", func() { g.dlg = dialog{kind: dlgHelp} })
	add(icPower, "Stop all sessions and quit", mod+"Q", g.openQuitAll)
	return items
}

// fuzzyScore is how well q matches s: lower is better, -1 when it does not.
// A substring beats letters spread through the text, and an earlier one beats
// a later one.
func fuzzyScore(q, s string) int {
	q, s = strings.ToLower(q), strings.ToLower(s)
	if q == "" {
		return 0
	}
	if i := strings.Index(s, q); i >= 0 {
		return i
	}
	at := 0
	for _, r := range q {
		if r == ' ' {
			continue
		}
		i := strings.IndexRune(s[at:], r)
		if i < 0 {
			return -1
		}
		at += i + len(string(r))
	}
	return 1000 + len(s)
}

// paletteMatches are the items that match the query, best first.
func (g *guiApp) paletteMatches() []paletteItem {
	d := &g.dlg
	q := d.field.String()
	ver := g.rowsVer.Load()
	if d.palValid && d.palQuery == q && d.palVer == ver && d.palSelected == g.selected {
		return d.palCache
	}
	all := g.paletteAll()
	type scored struct {
		it    paletteItem
		score int
	}
	var hits []scored
	for _, it := range all {
		if sc := fuzzyScore(q, it.label+" "+it.detail); sc >= 0 {
			if strings.HasSuffix(it.label, " beside") {
				sc += 10 // going to a session is the likelier wish
			}
			hits = append(hits, scored{it, sc})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score < hits[j].score })
	out := make([]paletteItem, len(hits))
	for i, h := range hits {
		out[i] = h.it
	}
	d.palCache, d.palQuery, d.palVer, d.palSelected, d.palValid = out, q, ver, g.selected, true
	return out
}

func (g *guiApp) paletteKey(ev key.Event) {
	d := &g.dlg
	items := g.paletteMatches()
	switch {
	case ev.Name == key.NameEscape:
		g.closeDialog()
	case ev.Name == key.NameUpArrow, ev.Name == key.NameTab && ev.Modifiers.Contain(key.ModShift):
		d.row = max(0, d.row-1)
		d.reveal = true
	case ev.Name == key.NameDownArrow, ev.Name == key.NameTab:
		d.row = min(max(len(items)-1, 0), d.row+1)
		d.reveal = true
	case ev.Name == key.NameReturn, ev.Name == key.NameEnter:
		if d.row < len(items) {
			run := items[d.row].run
			g.closeDialog()
			run()
		}
	case d.field.key(ev):
		d.row, d.scroll = 0, 0
	}
}

func (g *guiApp) layoutPalette(gtx layout.Context) {
	size := gtx.Constraints.Max
	d := &g.dlg
	paint.FillShape(gtx.Ops, g.th.Scrim, clip.Rect{Max: size}.Op())
	st := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, &d.scrim)
	st.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &d.scrim, Kinds: pointer.Press})
		if !ok {
			break
		}
		if _, ok := ev.(pointer.Event); ok {
			g.closeDialog()
			return
		}
	}

	items := g.paletteMatches()
	d.row = min(d.row, max(len(items)-1, 0))
	rowH, pad := gtx.Dp(listRowH), gtx.Dp(8)
	visible := min(max(len(items), 1), paletteRows)
	visible = min(visible, max(1, (size.Y-gtx.Dp(140))/rowH))
	// Keep the chosen row in view.
	if d.reveal {
		d.scroll = min(max(d.scroll, d.row-visible+1), d.row)
		d.reveal = false
	}
	d.scroll = max(0, min(d.scroll, max(len(items)-visible, 0)))
	w := min(size.X-gtx.Dp(32), gtx.Dp(600))
	h := pad + gtx.Dp(40) + pad + visible*rowH + pad
	top := panelTop(gtx, size.Y, h)
	card := image.Rect((size.X-w)/2, top, (size.X+w)/2, top+h)
	cardArea := clip.Rect(card).Push(gtx.Ops)
	event.Op(gtx.Ops, &d.cardTag)
	cardArea.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &d.cardTag, Kinds: pointer.Press | pointer.Scroll, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Kind == pointer.Scroll {
			step := 1
			if pe.Scroll.Y < 0 {
				step = -1
			}
			d.scroll = max(0, min(d.scroll+step, max(len(items)-visible, 0)))
		}
	}
	g.panel(gtx, card)

	defer op.Offset(card.Min).Push(gtx.Ops).Pop()
	inner := w - 2*pad
	g.drawField(gtx, image.Rect(pad, pad, pad+inner, pad+gtx.Dp(40)), &d.field, "Type a command or a session name")
	y := pad + gtx.Dp(40) + pad
	if len(items) == 0 {
		g.drawTextMid(gtx, image.Pt(pad+gtx.Dp(rowInset), y+rowH/2), g.th.UISize, font.Normal, g.th.TextFaint, "Nothing matches", inner)
		return
	}
	var chosen func()
	for i := 0; i < visible && d.scroll+i < len(items); i++ {
		idx := d.scroll + i
		it := items[idx]
		r := image.Rect(pad, y+i*rowH, pad+inner, y+(i+1)*rowH)
		c := g.clickable(paletteID(i))
		if c.Clicked(gtx) {
			chosen = it.run
		}
		func() {
			defer clickAt(gtx, c, r, func(gtx layout.Context) {
				g.rowBackground(gtx, r.Size(), idx == d.row, c.Hovered())
				pointer.CursorPointer.Add(gtx.Ops)
			}).Pop()
			col := g.th.TextDim
			if idx == d.row {
				col = g.th.Text
			}
			// As in the sidebar and the menus: the mark, then the words.
			cy, is := r.Dy()/2, iconSizeSmall(gtx)
			mark := image.Pt(gtx.Dp(rowInset)+is/2, cy)
			if it.s != nil {
				g.stateDot(gtx, mark, g.rowPhase(*it.s))
			} else {
				drawIcon(gtx, it.icon, mark, is, col)
			}
			x := gtx.Dp(rowInset) + is + gtx.Dp(10)
			right := r.Dx() - gtx.Dp(rowInset)
			if it.keys != "" {
				right -= g.keyChips(gtx, right, cy, it.keys, true) + gtx.Dp(12)
			}
			lw := g.drawTextMid(gtx, image.Pt(x, cy), g.th.UISize, font.Normal, col, it.label, right-x)
			if it.detail != "" && right-x-lw > gtx.Dp(40) {
				g.drawTextMid(gtx, image.Pt(x+lw+gtx.Dp(10), cy), g.th.TinySize, font.Normal, g.th.TextFaint, it.detail, right-x-lw-gtx.Dp(10))
			}
		}()
	}
	if len(items) > visible {
		listH := visible * rowH
		trackPad := gtx.Dp(4)
		trackH := max(1, listH-2*trackPad)
		thumbH := max(gtx.Dp(20), trackH*visible/len(items))
		thumbH = min(thumbH, trackH)
		maxPalScroll := len(items) - visible
		thumbY := y + trackPad
		if maxPalScroll > 0 && trackH > thumbH {
			thumbY += (trackH - thumbH) * d.scroll / maxPalScroll
		}
		sbW := max(2, gtx.Dp(3))
		sbX := w - gtx.Dp(3) - sbW
		sbR := image.Rect(sbX, thumbY, sbX+sbW, thumbY+thumbH)
		paint.FillShape(gtx.Ops, g.th.Border, clip.UniformRRect(sbR, sbW/2).Op(gtx.Ops))
	}
	if chosen != nil {
		g.closeDialog()
		chosen()
	}
}

func paletteID(i int) string { return "pal-" + string(rune('a'+i)) }
