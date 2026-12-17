//go:build gui

package app

import (
	"image"
	"image/color"
	"os"
	"slices"
	"strings"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
)

// The sidebar, as herdr's window has it: a top row with the window's buttons
// (macOS) and the sidebar toggle, "Search or run" (the command palette), and
// under "Spaces" every machine with its sessions, each with a mark and name.

// providerName is what a session runs, as people call it.
func providerName(s sessionInfo) string {
	if a := s.agent(); a != noAgent {
		return a.spec().display
	}
	return "Shell"
}

// hostLabel is this machine's name.
func (g *guiApp) hostLabel() string {
	if g.localHost == "" {
		g.localHost = "this machine"
		if h, err := os.Hostname(); err == nil && h != "" {
			g.localHost = strings.SplitN(h, ".", 2)[0]
		}
	}
	return g.localHost
}

// moveArea makes r drag the window, for lam's own title bar.
func moveArea(gtx layout.Context, r image.Rectangle) {
	st := clip.Rect(r).Push(gtx.Ops)
	system.ActionInputOp(system.ActionMove).Add(gtx.Ops)
	st.Pop()
}

func (g *guiApp) layoutSidebar(gtx layout.Context) {
	size := gtx.Constraints.Max
	paint.FillShape(gtx.Ops, g.th.Sidebar, clip.Rect{Max: size}.Op())
	pad := gtx.Dp(g.th.Pad)
	g.mu.Lock()
	listErr := g.listErr
	g.rowHold = g.holdName
	g.mu.Unlock()

	// The top row, as tall as the header beside it, drags the window; on macOS
	// the window's buttons sit at its left. The sidebar toggle is at its right.
	top := gtx.Dp(g.th.HeaderH)
	moveArea(gtx, image.Rect(0, 0, size.X, top))
	b := gtx.Dp(30)
	tr := image.Rect(size.X-pad/2-b, top/2-b/2, size.X-pad/2, top/2-b/2+b)
	if g.iconButton(gtx, clickID{name: "side-toggle"}, tr, "Hide sidebar  "+keySidebar.String(), false, icon(icSidebar)) {
		g.setHideSide(true)
		gtx.Execute(op.InvalidateCmd{})
	}

	// Search or run: the command palette, or the search field while searching.
	sh := gtx.Dp(34)
	sr := image.Rect(pad/2, top, size.X-pad/2, top+sh)
	if g.focus == focusFilter || g.filter != "" {
		g.layoutSearch(gtx, sr)
	} else {
		g.layoutRunBar(gtx, sr)
	}

	footer := gtx.Dp(44)
	listArea := image.Rect(0, sr.Max.Y+gtx.Dp(8), size.X, size.Y-footer)
	rows := g.sidebarRows()
	func() {
		defer op.Offset(listArea.Min).Push(gtx.Ops).Pop()
		lg := gtx
		lg.Constraints = layout.Exact(listArea.Size())
		defer clip.Rect{Max: listArea.Size()}.Push(gtx.Ops).Pop()
		if listErr != "" && !slices.ContainsFunc(rows, isSessionRow) {
			g.layoutEmptyList(lg, listErr, pad)
			return
		}
		if g.revealSel {
			g.revealSel = false
			g.revealSelected(rows)
		}
		g.list.Layout(lg, len(rows), func(gtx layout.Context, i int) layout.Dimensions {
			return g.layoutRow(gtx, rows[i], pad)
		})
	}()

	g.layoutSideFooter(gtx, image.Rect(0, size.Y-footer, size.X, size.Y), pad)
}

// revealSelected scrolls the list so that the selected session's row shows.
func (g *guiApp) revealSelected(rows []guiRow) {
	g.mu.Lock()
	sel := g.selected
	g.mu.Unlock()
	i := slices.IndexFunc(rows, func(r guiRow) bool { s, ok := r.(*sessionRow); return ok && s.s.ref() == sel })
	if i < 0 {
		return
	}
	if p := g.list.Position; i < p.First {
		g.list.ScrollTo(i)
	} else if i >= p.First+p.Count-1 && p.Count > 1 {
		g.list.ScrollTo(i - p.Count + 2)
	}
}

// layoutSideFooter is herdr's footer: over a divider, the machine being
// worked on (its icon, its name and a chevron: a click picks or connects to
// another) and, at the right, the settings wheel.
func (g *guiApp) layoutSideFooter(gtx layout.Context, r image.Rectangle, pad int) {
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: r.Min, Max: image.Pt(r.Max.X, r.Min.Y+max(1, gtx.Dp(1)))}.Op())
	cy := (r.Min.Y + r.Max.Y) / 2
	b := gtx.Dp(30)
	gr := image.Rect(r.Max.X-pad/2-b, cy-b/2, r.Max.X-pad/2, cy-b/2+b)
	if g.iconButton(gtx, clickID{name: "settings"}, gr, "Settings  "+keySettings.String(), false, icon(icSettings)) {
		g.openSettings()
	}
	right := gr.Min.X - gtx.Dp(6)
	// A newer release: a quiet button before the wheel.
	if tag, ok := g.upd.available(); ok {
		w, hit := g.button(gtx, clickID{name: "update-chip"}, "↑ "+tag, image.Pt(right, cy), true, btnSecondary)
		if hit {
			g.openUpdate()
		}
		right -= w + gtx.Dp(6)
	}
	// Bottom-left: connect to a machine (or switch/disconnect when connected).
	host := g.remoteHost()
	label, ic := "Connect machine", icPlus
	if host != "" {
		label, ic = host, icServer
	}
	is := iconSizeSmall(gtx)
	_, lw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, label, max(1, right-pad-is*3))
	mr := image.Rect(pad/2, cy-b/2, min(right, pad/2+gtx.Dp(10)+is+gtx.Dp(8)+lw+gtx.Dp(12)), cy-b/2+b)
	c := g.clickable(clickID{name: "machine-pick"})
	if c.Clicked(gtx) {
		g.openConnect()
	}
	clickArea(gtx, c, mr, func(gtx layout.Context) {
		bg := g.th.Surface
		if c.Hovered() {
			bg = g.th.Hover
		}
		paint.FillShape(gtx.Ops, bg, clip.UniformRRect(image.Rectangle{Max: mr.Size()}, gtx.Dp(g.th.ItemRadius)).Op(gtx.Ops))
		paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: clip.UniformRRect(image.Rectangle{Max: mr.Size()}, gtx.Dp(g.th.ItemRadius)).Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		pointer.CursorPointer.Add(gtx.Ops)
	})
	if c.Hovered() {
		g.tooltip(gtx, mr, "Connect or switch machine  "+keyConnect.String())
	}
	func() {
		defer clip.Rect(mr).Push(gtx.Ops).Pop()
		x := mr.Min.X + gtx.Dp(10)
		icCol := g.th.TextDim
		if host != "" {
			icCol = g.th.Accent
		}
		drawIcon(gtx, ic, image.Pt(x+is/2, cy), is, icCol)
		x += is + gtx.Dp(8)
		labelMax := max(0, mr.Max.X-x-gtx.Dp(10))
		g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Medium, g.th.Text, label, labelMax)
	}()
}

// layoutRunBar is herdr's "Search or run": a bar that opens the command
// palette, with its shortcut at the right.
func (g *guiApp) layoutRunBar(gtx layout.Context, r image.Rectangle) {
	c := g.clickable(clickID{name: "run-bar"})
	if c.Clicked(gtx) {
		g.openPalette()
	}
	clickArea(gtx, c, r, func(gtx layout.Context) {
		rr := clip.UniformRRect(image.Rectangle{Max: r.Size()}, gtx.Dp(8))
		bg := g.th.Surface
		if c.Hovered() {
			bg = g.th.Hover
		}
		paint.FillShape(gtx.Ops, bg, rr.Op(gtx.Ops))
		paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		pointer.CursorPointer.Add(gtx.Ops)
	})
	cy := (r.Min.Y + r.Max.Y) / 2
	is := iconSizeSmall(gtx)
	drawIcon(gtx, icSearch, image.Pt(r.Min.X+gtx.Dp(14), cy), is, g.th.TextDim)
	kw := g.drawTextRightMid(gtx, image.Pt(r.Max.X-gtx.Dp(10), cy), g.th.TinySize, g.th.TextDim, keyPalette.String())
	x := r.Min.X + gtx.Dp(28)
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, g.th.Text, "Search or run", r.Max.X-gtx.Dp(16)-kw-x)
}

func (g *guiApp) layoutEmptyList(gtx layout.Context, listErr string, pad int) {
	title, body := "No sessions yet", "Start one, or connect to a host."
	switch {
	case listErr != "":
		title, body = "Sessions unavailable", listErr
	case g.filter != "":
		title, body = "No matches", "Nothing is called “"+g.filter+"”."
	}
	w := gtx.Constraints.Max.X - 2*pad
	g.drawText(gtx, image.Pt(pad+gtx.Dp(6), gtx.Dp(14)), g.th.SmallSize, font.Medium, g.th.TextDim, title, w)
	g.drawText(gtx, image.Pt(pad+gtx.Dp(6), gtx.Dp(36)), g.th.TinySize, font.Normal, g.th.TextFaint, body, w)
	if g.filter != "" {
		return
	}
	// With nothing to show, the two things to do are buttons, not a hint.
	x, y := pad+gtx.Dp(6), gtx.Dp(92)
	if listErr == "" {
		if _, hit := g.button(gtx, clickID{name: "empty-new"}, "New session", image.Pt(x, y), false, btnPrimary); hit {
			g.openNewSession()
		}
		y += gtx.Dp(40)
	}
	label := "Connect to a host"
	if g.link.Load() != nil {
		label = "Change host"
	}
	if _, hit := g.button(gtx, clickID{name: "empty-connect"}, label, image.Pt(x, y), false, btnSecondary); hit {
		g.openConnect()
	}
}

// layoutSearch draws the filter field; clicking it gives it the keyboard.
func (g *guiApp) layoutSearch(gtx layout.Context, r image.Rectangle) {
	fc := g.clickable(clickID{name: "filter"})
	if fc.Clicked(gtx) {
		g.focus = focusFilter
	}
	focused := g.focus == focusFilter
	defer clickAt(gtx, fc, r, func(gtx layout.Context) {
		rr := clip.UniformRRect(image.Rectangle{Max: r.Size()}, gtx.Dp(8))
		bg, border := g.th.Surface, g.th.Border
		switch {
		case focused:
			border = g.th.Accent
		case fc.Hovered():
			bg = g.th.Hover
		}
		paint.FillShape(gtx.Ops, bg, rr.Op(gtx.Ops))
		paint.FillShape(gtx.Ops, border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		pointer.CursorText.Add(gtx.Ops)
	}).Pop()
	h := r.Dy()
	drawIcon(gtx, icSearch, image.Pt(gtx.Dp(14), h/2), iconSizeSmall(gtx), g.th.TextFaint)
	tx := gtx.Dp(28)
	g.filterEd.sync(g.filter)
	if g.fieldText(gtx, &g.filterEd, image.Rect(tx, 0, r.Dx()-gtx.Dp(28), h), g.th.SmallSize, "Search", focused) {
		g.focus = focusFilter
	}
	if g.filter != "" {
		cr := image.Rect(r.Dx()-gtx.Dp(28), gtx.Dp(3), r.Dx()-gtx.Dp(3), h-gtx.Dp(3))
		if g.iconButton(gtx, clickID{name: "filter-clear"}, cr, "", false, iconSmall(icX)) {
			g.filter = ""
		}
	}
}

// tooltip shows a label under r (above it at the bottom edge), drawn over
// everything else.
func (g *guiApp) tooltip(gtx layout.Context, r image.Rectangle, text string) {
	m := op.Record(gtx.Ops)
	maxW := max(gtx.Dp(80), gtx.Constraints.Max.X-gtx.Dp(16))
	gl, w, _ := g.shape(gtx, g.th.TinySize, font.Medium, text, max(1, maxW-gtx.Dp(18)))
	ph, pw := gtx.Dp(26), w+gtx.Dp(18)
	x := (r.Min.X+r.Max.X)/2 - pw/2
	if edge := gtx.Constraints.Max.X - gtx.Dp(4); x+pw > edge {
		x = edge - pw
	}
	if x < gtx.Dp(4) {
		x = gtx.Dp(4)
	}
	// Under the control, or above it when there is no room below: the footer
	// buttons sit at the bottom edge of the window.
	y := r.Max.Y + gtx.Dp(6)
	if y+ph > gtx.Constraints.Max.Y-gtx.Dp(4) {
		y = r.Min.Y - gtx.Dp(6) - ph
	}
	tr := image.Rect(x, y, x+pw, y+ph)
	rr := clip.UniformRRect(tr, gtx.Dp(6))
	paint.FillShape(gtx.Ops, g.th.Selected, rr.Op(gtx.Ops))
	paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
	if len(gl) > 0 {
		asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
		g.paintGlyphs(gtx, gl, image.Pt(tr.Min.X+gtx.Dp(9), tr.Min.Y+ph/2+(asc-desc)/2), g.th.Text)
	}
	op.Defer(gtx.Ops, m.Stop())
}

// sidebarRowH is the height of a session row; machines and labels are a
// little lower.
const sidebarRowH = 32

func (g *guiApp) layoutRow(gtx layout.Context, r guiRow, pad int) layout.Dimensions {
	switch r := r.(type) {
	case *spacesRow:
		return g.layoutSpacesRow(gtx, pad)
	case *stateRow:
		return g.layoutStateLabel(gtx, r, pad)
	case *machineRow:
		return g.layoutMachineRow(gtx, r, pad)
	case *sessionRow:
		return g.layoutSessionRow(gtx, *r.s, r.split, pad)
	}
	return layout.Dimensions{}
}

func (g *guiApp) layoutSessionRow(gtx layout.Context, s sessionInfo, split splitMark, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(sidebarRowH)
	click := g.clickable(clickID{name: "row", ref: s.ref()})
	tag := (*rightClick)(click)
	g.sessionRowClicks(gtx, s, click)
	selected := s.ref() == g.selected
	hovered := click.Hovered()
	m, ok := g.overlay.(*menu)
	menuOpen := ok && m.row == s.ref()
	gap := gtx.Dp(2)
	top, bottom := gap, h-gap
	rad := gtx.Dp(g.th.ItemRadius)
	rr := clip.RRect{Rect: image.Rect(pad/2, top, w-pad/2, bottom), NE: rad, NW: rad, SE: rad, SW: rad}
	switch split {
	case splitFirst:
		rr.Rect.Max.Y = h
		rr.SE, rr.SW = 0, 0
	case splitMiddle:
		rr.Rect.Min.Y, rr.Rect.Max.Y = 0, h
		rr.NE, rr.NW, rr.SE, rr.SW = 0, 0, 0, 0
	case splitLast:
		rr.Rect.Min.Y = 0
		rr.NE, rr.NW = 0, 0
	}
	inner := rr.Rect
	dims := click.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		bg, border := g.th.Surface, g.th.Border
		switch {
		case selected:
			bg, border = g.th.Selected, g.th.Accent
		case hovered || menuOpen:
			bg = g.th.Hover
		}
		paint.FillShape(gtx.Ops, bg, rr.Op(gtx.Ops))
		if split != splitNone {
			// Subtle left accent rail uniting panes in the same split card.
			func() {
				defer rr.Push(gtx.Ops).Pop()
				railCol := g.th.TextFaint
				if selected {
					railCol = g.th.Accent
				}
				railW := max(2, gtx.Dp(3))
				paint.FillShape(gtx.Ops, railCol, clip.Rect(image.Rect(inner.Min.X, inner.Min.Y, inner.Min.X+railW, inner.Max.Y)).Op())
			}()
		}
		paint.FillShape(gtx.Ops, border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		if split == splitFirst || split == splitMiddle {
			divH := max(1, gtx.Dp(1))
			paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(inner.Min.X+gtx.Dp(8), h-divH, inner.Max.X-gtx.Dp(8), h)).Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
	cy := (inner.Min.Y + inner.Max.Y) / 2
	x := pad/2 + gtx.Dp(10)
	if split != splitNone {
		x += gtx.Dp(4)
	}
	iconSize := gtx.Dp(18)
	tile := image.Rect(x, cy-iconSize/2, x+iconSize, cy-iconSize/2+iconSize)
	if !sidebarAgent(s).draw(gtx, tile) {
		sq := gtx.Dp(9)
		left, top := x+(iconSize-sq)/2, cy-sq/2
		paint.FillShape(gtx.Ops, g.sessionColor(s),
			clip.UniformRRect(image.Rect(left, top, left+sq, top+sq), gtx.Dp(2)).Op(gtx.Ops))
	}
	x += iconSize + gtx.Dp(5)
	right := inner.Max.X - gtx.Dp(10)
	// The state, when it is not idle: herdr's dot, in its colour.
	if st := g.rowPhase(s); st != stateIdle {
		g.stateDot(gtx, image.Pt(right-gtx.Dp(4), cy), st)
		right -= gtx.Dp(16)
	}
	if g.groupByState() {
		right -= g.drawRowProject(gtx, s, image.Pt(right, cy), right-x)
	}
	nameCol := g.th.Text
	if !selected && !hovered {
		nameCol = g.th.TextDim
	}
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.UISize-1, font.Normal, nameCol, displayName(s), right-x)

	pt := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: dims.Size}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	area.Pop()
	pt.Pop()
	if hovered && !menuOpen {
		// What the row cannot show on one line: its program, state and folder.
		head := providerName(s) + " · " + s.Phase().Label() + " · "
		_, hw, _ := g.shape(gtx, g.th.TinySize, font.Medium, head, 1<<20)
		g.tooltip(gtx, inner, head+g.fitPath(gtx, s.CWD, s.Host, w-hw-gtx.Dp(40)))
	}
	return dims
}

// sessionRowClicks selects a session clicked in the sidebar, renames one
// clicked twice, and opens its menu where the pointer is on a right click.
func (g *guiApp) sessionRowClicks(gtx layout.Context, s sessionInfo, click *widget.Clickable) {
	for {
		ev, ok := click.Update(gtx)
		if !ok {
			break
		}
		if ev.NumClicks == 0 {
			continue
		}
		g.selectSession(s.ref())
		g.focus = focusMain
		if ev.NumClicks == 2 {
			g.openRename(s)
		}
		gtx.Execute(op.InvalidateCmd{})
	}
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: (*rightClick)(click), Kinds: pointer.Press})
		if !ok {
			return
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Buttons.Contain(pointer.ButtonSecondary) {
			g.openRowMenu(s)
			gtx.Execute(op.InvalidateCmd{})
		}
	}
}

// drawRowProject draws, ending at pt, the project of a session listed by
// state when its name does not say it already: the label says the state, the
// folder tells the sessions apart. It returns the room it took.
func (g *guiApp) drawRowProject(gtx layout.Context, s sessionInfo, pt image.Point, room int) int {
	p := sessionProject(s)
	if p == "" || strings.Contains(displayName(s), p) {
		return 0
	}
	gl, pw, _ := g.shape(gtx, g.th.TinySize, font.Normal, p, max(1, room/2))
	if len(gl) == 0 {
		return 0
	}
	asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
	g.paintGlyphs(gtx, gl, image.Pt(pt.X-pw, pt.Y+(asc-desc)/2), g.th.TextFaint)
	return pw + gtx.Dp(8)
}

// openRowMenu selects a session and opens its menu where the pointer is.
func (g *guiApp) openRowMenu(s sessionInfo) {
	g.mu.Lock()
	front := g.selected // the session in front, which "Split … with" keeps there
	g.mu.Unlock()
	g.selectSession(s.ref())
	ref := s.ref()
	var items []menuItem
	if front.Name != "" && front != ref {
		items = append(items,
			menuItem{"Split right with " + front.Name, icSplitRight, false, func() { g.selectSession(front); g.placeBeside(ref, splitRight) }},
			menuItem{"Split down with " + front.Name, icSplitDown, false, func() { g.selectSession(front); g.placeBeside(ref, splitDown) }})
	}
	if g.layouts.of(ref) != nil {
		items = append(items, menuItem{"Take out of the split", icTakeOut, false, func() { g.dropFromLayouts(ref) }})
	}
	items = append(items,
		menuItem{"Rename…", icPencil, false, func() { g.openRename(s) }},
		menuItem{"New session here", icFolderPlus, false, func() { g.newSessionOn(s.Host, s.CWD) }},
		menuItem{"Stop…", icStop, true, func() { g.openStop(s) }})
	g.openMenu(&menu{items: items, w: 250, row: ref})
}

// sessionColor is a session's square: a colour of the theme's palette, the
// same for the session as long as it has its name.
func (g *guiApp) sessionColor(s sessionInfo) color.NRGBA {
	h := uint32(2166136261)
	for i := 0; i < len(s.Name); i++ {
		h = (h ^ uint32(s.Name[i])) * 16777619
	}
	return g.th.Palette16[1+h%6]
}

// rowPhase is the state a session's dot shows: one just read stays done
// until another is selected, so the list does not move under the pointer.
// splitConnector joins the rows of one split's sessions, as a tree does:
// a line down the left at x, with a tick toward each row.
func (g *guiApp) splitConnector(gtx layout.Context, x, h int, mark splitMark) {
	lw, cy := max(1, gtx.Dp(1.25)), h/2
	top, bottom := 0, h
	switch mark {
	case splitFirst:
		top = cy
	case splitLast:
		bottom = cy + lw
	case splitMiddle, splitNone:
	}
	paint.FillShape(gtx.Ops, g.th.TextFaint, clip.Rect(image.Rect(x, top, x+lw, bottom)).Op())
	paint.FillShape(gtx.Ops, g.th.TextFaint, clip.Rect(image.Rect(x, cy, x+gtx.Dp(6), cy+lw)).Op())
}

// rowPhase is the state a row shows. It reads the held session as the frame
// began (snapshotHold) rather than locking once per row.
func (g *guiApp) rowPhase(s sessionInfo) sessionPhase {
	return s.shownPhase(g.rowHold)
}

// snapshotHold notes the held session for this frame's rows. A refresh that
// changes it asks for another frame, and selecting one updates it at once.
func (g *guiApp) snapshotHold() {
	g.mu.Lock()
	g.rowHold = g.holdName
	g.mu.Unlock()
}

// phaseColor is a state's colour, as herdr gives it: working yellow, blocked
// red, done teal, idle green.
func (g *guiApp) phaseColor(st sessionPhase) color.NRGBA {
	switch st {
	case stateBlocked:
		return g.th.Danger
	case stateUnread:
		return g.th.Palette16[6]
	case stateWorking:
		return g.th.Palette16[3]
	case stateIdle:
	}
	return g.th.Palette16[2] // idle
}

// stateDot is herdr's state mark: ● working, blocked or done, ○ idle.
func (g *guiApp) stateDot(gtx layout.Context, c image.Point, st sessionPhase) {
	r := float32(gtx.Dp(3.5))
	at := f32.Pt(float32(c.X)+0.5, float32(c.Y)+0.5)
	col := g.phaseColor(st)
	if st == stateIdle {
		w := float32(max(1, gtx.Dp(1.3)))
		strokeCircle(gtx, at, r-w/2, w, col)
		return
	}
	fillCircle(gtx, at, r, col)
}

// layoutSpacesRow is the "Spaces" label, with + for a new session on the
// machine of the one selected.
func (g *guiApp) layoutSpacesRow(gtx layout.Context, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(30)
	cy := h / 2
	g.drawTextMid(gtx, image.Pt(pad/2+gtx.Dp(8), cy), g.th.SmallSize, font.Normal, g.th.TextFaint, "Spaces", w)
	b := gtx.Dp(26)
	br := image.Rect(w-pad/2-b, cy-b/2, w-pad/2, cy-b/2+b)
	if g.iconButton(gtx, clickID{name: "new"}, br, "New session  "+keyNew.String(), false, icon(icPlus)) {
		g.openNewSession()
	}
	return layout.Dimensions{Size: image.Pt(w, h)}
}

// layoutStateLabel is the label over the sessions in one state.
func (g *guiApp) layoutStateLabel(gtx layout.Context, r *stateRow, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	top := 0
	if !r.first {
		top = gtx.Dp(4)
	}
	h := gtx.Dp(24)
	x := pad/2 + gtx.Dp(10)
	g.stateDot(gtx, image.Pt(x+gtx.Dp(4), top+h/2), r.phase)
	g.drawTextMid(gtx, image.Pt(x+gtx.Dp(14), top+h/2), g.th.TinySize, font.Normal, g.th.TextFaint, r.phase.Label(), w-x-pad)
	return layout.Dimensions{Size: image.Pt(w, top+h)}
}

// layoutMachineRow is a machine, as herdr shows one: its icon and name, then
// + (a new session there), a dot (green while connected, yellow while the
// link comes back, red once it gave up) and the chevron that folds it. A
// host not connected connects when clicked, one that gave up tries again.
func (g *guiApp) layoutMachineRow(gtx layout.Context, r *machineRow, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(32)
	c := g.clickable(clickID{name: "machine", ref: sessionRef{Host: r.host}})
	connected, label := r.kind != machineSaved, r.label()
	link := g.machineLink(r)
	_, up := link.(*linkUp)
	if c.Clicked(gtx) {
		g.clickMachine(r.host, connected, up)
	}
	inner := image.Rect(pad/2, gtx.Dp(1), w-pad/2, h-gtx.Dp(1))
	dims := c.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if c.Hovered() {
			paint.FillShape(gtx.Ops, g.th.Hover, clip.UniformRRect(inner, gtx.Dp(g.th.ItemRadius)).Op(gtx.Ops))
		}
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
	cy := h / 2
	x := pad/2 + gtx.Dp(8)
	is := iconSizeSmall(gtx)
	ic := icServer
	if r.kind == machineLocal {
		ic = icMonitor
	}
	drawIcon(gtx, ic, image.Pt(x+is/2, cy), is, g.th.TextFaint)
	x += is + gtx.Dp(10)
	right := w - pad/2 - gtx.Dp(2)
	// The chevron, folding the machine.
	chevron := icChevronDown
	if r.folded || !connected {
		chevron = icChevronRight
	}
	drawIcon(gtx, chevron, image.Pt(right-gtx.Dp(8), cy), is, g.th.TextFaint)
	right -= gtx.Dp(24)
	// The dot: green while connected, hollow for a host to connect to.
	g.linkDot(gtx, f32.Pt(float32(right-gtx.Dp(4)), float32(cy)+0.5), link, connected)
	right -= gtx.Dp(14)
	// +: a new session on this machine (connecting first to a host).
	br := image.Rect(right-gtx.Dp(22), cy-gtx.Dp(11), right, cy+gtx.Dp(11))
	tip := "New session on " + label
	if !connected {
		tip = "Connect to " + label
	}
	plus := clickID{name: "machine-new", ref: sessionRef{Host: r.host}}
	if g.iconButton(gtx, plus, br, tip, false, iconSmall(icPlus)) {
		if connected {
			g.newSessionOn(r.host, "")
		} else {
			g.connectTo(r.host)
		}
	}
	right = br.Min.X - gtx.Dp(6)
	if c.Hovered() && !g.clickable(plus).Hovered() {
		listErr := ""
		if r.kind == machineConnected {
			g.refreshMu.Lock()
			listErr = g.remoteListErr
			g.refreshMu.Unlock()
		}
		if tip := machineTip(r, link, listErr); tip != "" {
			g.tooltip(gtx, image.Rect(0, 0, w, h), tip)
		}
	}
	if r.kind != machineLocal {
		g.machineMenu(gtx, (*rightClick)(c), r.host, connected, image.Pt(w, h))
	}
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, g.th.TextDim, label, right-x)
	return dims
}

// clickMachine connects to a host not connected, tries again one that gave
// up, and folds or unfolds one connected.
func (g *guiApp) clickMachine(host string, connected, up bool) {
	switch {
	case !connected:
		g.connectTo(host)
	case !up:
		g.link.Load().Reconnect()
	default:
		g.toggleHost(host)
	}
	if g.win != nil {
		g.win.Invalidate()
	}
}

// machineLink is the state of the link to a machine: up unless it is the
// host connected and its link is down.
func (g *guiApp) machineLink(r *machineRow) linkState {
	if l := g.link.Load(); r.kind == machineConnected && l != nil && l.host == r.host {
		return l.State()
	}
	return &linkUp{}
}

// linkDot is a machine's dot: green while connected, yellow while the link
// comes back, red once it gave up, hollow for a host to connect to.
func (g *guiApp) linkDot(gtx layout.Context, at f32.Point, link linkState, connected bool) {
	if !connected {
		strokeCircle(gtx, at, float32(gtx.Dp(3)), float32(max(1, gtx.Dp(1.2))), g.th.TextFaint)
		return
	}
	dotColor := g.th.Palette16[2]
	switch link.(type) {
	case *linkRetrying:
		dotColor = g.th.Palette16[3]
	case *linkStopped:
		dotColor = g.th.Palette16[1]
	case *linkUp:
	}
	fillCircle(gtx, at, float32(gtx.Dp(3.5)), dotColor)
	if _, up := link.(*linkUp); !up {
		gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(time.Second)}) // the countdown
	}
}

// machineTip is what a machine row says when hovered: nothing for this one.
func machineTip(r *machineRow, link linkState, listErr string) string {
	switch {
	case r.kind == machineLocal:
		return ""
	case linkNote(link) != "":
		return linkNote(link)
	case listErr != "":
		return "Cannot list its sessions: " + listErr
	case r.kind != machineSaved:
		return "Connected · disconnect or forget from the right-click menu"
	}
	return "Connect to " + r.label()
}

// machineMenu opens a host's menu on a right click: disconnect, or forget.
func (g *guiApp) machineMenu(gtx layout.Context, tag *rightClick, host string, connected bool, size image.Point) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Buttons.Contain(pointer.ButtonSecondary) {
			var items []menuItem
			if connected {
				items = append(items, menuItem{"Disconnect", icX, true, func() { g.switchLink(nil) }})
			}
			items = append(items, menuItem{"Forget", icStop, true, func() {
				if connected {
					g.switchLink(nil)
				}
				g.forgetHost(host)
			}})
			g.openMenu(&menu{items: items, w: 180})
		}
	}
	pt := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	area.Pop()
	pt.Pop()
}

// layoutAddMachine is the last row: connecting to another machine.
func (g *guiApp) layoutAddMachine(gtx layout.Context, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(32)
	c := g.clickable(clickID{name: "connect"})
	if c.Clicked(gtx) {
		g.openConnect()
	}
	inner := image.Rect(pad/2, gtx.Dp(1), w-pad/2, h-gtx.Dp(1))
	dims := c.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if c.Hovered() {
			paint.FillShape(gtx.Ops, g.th.Hover, clip.UniformRRect(inner, gtx.Dp(g.th.ItemRadius)).Op(gtx.Ops))
		}
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
	col := g.th.TextFaint
	if c.Hovered() {
		col = g.th.TextDim
	}
	cy := h / 2
	x := pad/2 + gtx.Dp(8)
	is := iconSizeSmall(gtx)
	drawIcon(gtx, icPlus, image.Pt(x+is/2, cy), is, col)
	g.drawTextMid(gtx, image.Pt(x+is+gtx.Dp(10), cy), g.th.SmallSize, font.Normal, col, "Connect to a machine", w-x-pad)
	return dims
}

// forgetHost drops a saved host.
func (g *guiApp) forgetHost(host string) {
	g.settings.GUIHosts = slices.DeleteFunc(slices.Clone(g.settings.GUIHosts), func(h string) bool { return h == host })
	saveSettings(g.settings)
}

// fitPath is a folder as it is on its machine, from the home folder when it
// is under it (~/Projects/lam). When that is wider than room it loses its
// leading parts (…/Projects/lam), keeping the end of the path: the last
// part alone if even the last two do not fit.
func (g *guiApp) fitPath(gtx layout.Context, dir, host string, room int) string {
	if dir == "" {
		return ""
	}
	src := g.sourceFor(host)
	full := dir
	if cached, ok := src.(interface{ CachedHomeDirectory() (string, bool) }); ok {
		if home, ok := cached.CachedHomeDirectory(); ok && home != "" {
			full = shortenHomeWithDir(dir, home)
		}
	} else {
		full = shortenHomePath(dir, src)
	}
	parts := strings.Split(full, "/")
	for drop := 0; ; drop++ {
		text := full
		if drop > 0 {
			text = "…/" + strings.Join(parts[drop:], "/")
		}
		_, w, _ := g.shape(gtx, g.th.TinySize, font.Normal, text, 1<<20)
		if w <= room || len(parts)-drop <= 1 {
			return text
		}
	}
}
