//go:build gui

package app

import (
	"fmt"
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
	"gioui.org/unit"
	"gioui.org/widget"
)

// The sidebar, drawn as herdr draws its own: one list of one-line rows under
// a small label (sessions, or machines with a host connected), each session
// a state dot and its name; "new", "menu" and « at the bottom. On macOS its
// top row holds the window's three buttons.

// providerName is what a session runs, as people call it.
func providerName(s sessionInfo) string {
	kind := strings.ToLower(commandName(s.Command))
	if kind == "" {
		kind = strings.ToLower(strings.SplitN(shortName(s.Name), "-", 2)[0])
	}
	switch {
	case s.Shell, kind == "shell", kind == "terminal", kind == "bash", kind == "zsh", kind == "fish", kind == "sh":
		return "Shell"
	case strings.HasPrefix(kind, "claude"):
		return "Claude Code"
	case strings.HasPrefix(kind, "codex"):
		return "Codex"
	case strings.HasPrefix(kind, "opencode"):
		return "opencode"
	case kind == "agy":
		return "Antigravity"
	case kind == "pi":
		return "pi"
	case kind == "omp":
		return "Oh My Pi"
	case strings.HasPrefix(kind, "gemini"):
		return "Gemini"
	}
	return kind
}

// statusOf is a session's state in words, its color, and how long it has
// been in it ("" when unknown).
func (g *guiApp) statusOf(s sessionInfo, now time.Time) (status string, col color.NRGBA, age string) {
	g.mu.Lock()
	since, ok := g.statusSince[s.Name]
	g.mu.Unlock()
	if ok {
		d := now.Sub(since)
		age = shortDuration(d)
		if next := since.Add(nextAgeStep(d)); g.nextAge.IsZero() || next.Before(g.nextAge) {
			g.nextAge = next // when this label changes, to redraw then and not before
		}
	}
	switch st := s.Phase(); st {
	case stateBlocked:
		return "needs you", g.phaseColor(st), age
	case stateUnread:
		return "done", g.phaseColor(st), age
	case stateWorking:
		return "working", g.phaseColor(st), age
	}
	return "", g.th.TextFaint, age
}

// nextAgeStep is the age at which shortDuration's text changes after d.
func nextAgeStep(d time.Duration) time.Duration {
	switch {
	case d < time.Minute:
		return time.Minute
	case d < time.Hour:
		return (d/time.Minute + 1) * time.Minute
	case d < 24*time.Hour:
		return (d/time.Hour + 1) * time.Hour
	}
	return (d/(24*time.Hour) + 1) * 24 * time.Hour
}

func shortDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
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
	g.mu.Unlock()

	// On macOS the top row, as tall as the header beside it, holds the window's
	// buttons and drags the window. Elsewhere the list starts at the top.
	top := 0
	if guiMac {
		top = gtx.Dp(g.th.HeaderH)
		moveArea(gtx, image.Rect(0, 0, size.X, top))
	} else {
		top = gtx.Dp(6)
	}
	// The search field shows only while searching (⌘F / Ctrl+Shift+F).
	if g.focus == focusFilter || g.filter != "" {
		fh := gtx.Dp(30)
		g.layoutSearch(gtx, image.Rect(pad/2, top, size.X-pad/2, top+fh))
		top += fh + gtx.Dp(6)
	}

	footer := gtx.Dp(30)
	listArea := image.Rect(0, top, size.X, size.Y-footer)
	rows := g.cachedRows()
	now := time.Now()
	func() {
		defer op.Offset(listArea.Min).Push(gtx.Ops).Pop()
		lg := gtx
		lg.Constraints = layout.Exact(listArea.Size())
		defer clip.Rect{Max: listArea.Size()}.Push(gtx.Ops).Pop()
		if !slices.ContainsFunc(rows, guiRow.isSession) && !slices.ContainsFunc(rows, func(r guiRow) bool { return r.machine }) {
			g.layoutEmptyList(lg, listErr, pad)
			return
		}
		if g.revealSel {
			g.revealSel = false
			g.mu.Lock()
			sel := g.selected
			g.mu.Unlock()
			if i := slices.IndexFunc(rows, func(r guiRow) bool { return r.isSession() && r.s.Name == sel }); i >= 0 {
				if p := g.list.Position; i < p.First {
					g.list.ScrollTo(i)
				} else if i >= p.First+p.Count-1 && p.Count > 1 {
					g.list.ScrollTo(i - p.Count + 2)
				}
			}
		}
		g.nextAge = time.Time{}
		g.list.Layout(lg, len(rows), func(gtx layout.Context, i int) layout.Dimensions {
			return g.layoutRow(gtx, rows[i], pad, now)
		})
		if !g.nextAge.IsZero() {
			gtx.Execute(op.InvalidateCmd{At: g.nextAge})
		}
	}()

	// The footer, as herdr's: "new" at the left, "menu" and « at the right.
	fy := size.Y - footer/2
	x := pad / 2
	if g.textButton(gtx, "side-new", "new", image.Pt(x, fy), "New session  "+map[bool]string{true: "⌘N", false: "Ctrl+Shift+N"}[guiMac]) {
		g.openNewSessionOn(g.tabHost())
	}
	rx := size.X - pad/2
	rx -= g.textWidth(gtx, "«")
	if g.textButton(gtx, "side-toggle", "«", image.Pt(rx, fy), "Hide sidebar  "+g.sideToggleKey()) {
		g.hideSide = true
	}
	rx -= gtx.Dp(12) + g.textWidth(gtx, "menu")
	if g.textButton(gtx, "side-menu", "menu", image.Pt(rx, fy), "Everything lam does  "+map[bool]string{true: "⌘K", false: "Ctrl+Shift+P"}[guiMac]) {
		g.openPalette()
	}
	// A newer release: a quiet word before them.
	if tag, ok := g.upd.available(); ok {
		label := "↑ " + tag
		rx -= gtx.Dp(12) + g.textWidth(gtx, label)
		if g.textButton(gtx, "update-chip", label, image.Pt(rx, fy), "Install "+tag) {
			g.openUpdate()
		}
	}
}

// textWidth is how wide a footer word is.
func (g *guiApp) textWidth(gtx layout.Context, s string) int {
	_, w, _ := g.shape(gtx, g.th.TinySize, font.Medium, s, 1<<20)
	return w
}

// textButton is a word in the footer, faint until the pointer is over it,
// with x its left edge and cy its middle; it reports whether it was clicked.
func (g *guiApp) textButton(gtx layout.Context, id, label string, at image.Point, tip string) bool {
	c := g.clickable(id)
	clicked := c.Clicked(gtx)
	w := g.textWidth(gtx, label)
	r := image.Rect(at.X-gtx.Dp(4), at.Y-gtx.Dp(11), at.X+w+gtx.Dp(4), at.Y+gtx.Dp(11))
	clickArea(gtx, c, r, func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
	col := g.th.TextFaint
	if c.Hovered() {
		col = g.th.Text
		if tip != "" {
			g.tooltip(gtx, r, tip)
		}
	}
	g.drawTextMid(gtx, at, g.th.TinySize, font.Medium, col, label, w+1)
	return clicked
}

// sideToggleKey is the shortcut that shows or hides the sidebar, for tooltips.
func (g *guiApp) sideToggleKey() string {
	if guiMac {
		return "⌘B"
	}
	return "Ctrl+Shift+B"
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
		g.buttonStyled(gtx, "empty-new", "New session", image.Pt(x, y), false, false, true)
		if g.clicked(gtx, "empty-new") {
			g.openNewSession()
		}
		y += gtx.Dp(40)
	}
	label := "Connect to a host"
	if g.remote.Load() {
		label = "Change host"
	}
	g.buttonStyled(gtx, "empty-connect", label, image.Pt(x, y), false, false, false)
	if g.clicked(gtx, "empty-connect") {
		g.openConnect()
	}
}

// layoutSearch draws the filter field; clicking it gives it the keyboard.
func (g *guiApp) layoutSearch(gtx layout.Context, r image.Rectangle) {
	fc := g.clickable("filter")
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
	drawIcon(gtx, icSearch, image.Pt(gtx.Dp(16), h/2), iconSizeSmall(gtx), g.th.TextFaint)
	tx := gtx.Dp(30)
	g.filterEd.sync(g.filter)
	if g.fieldText(gtx, &g.filterEd, image.Rect(tx, 0, r.Dx()-gtx.Dp(28), h), h/2, g.th.TinySize, g.th.Text, "Search", focused) {
		g.focus = focusFilter
	}
	if g.filter != "" {
		cr := image.Rect(r.Dx()-gtx.Dp(28), gtx.Dp(3), r.Dx()-gtx.Dp(3), h-gtx.Dp(3))
		if g.ghostButton(gtx, "filter-clear", cr, "", false, iconSmall(icX)) {
			g.filter = ""
		}
	}
}

// ghostButton draws a square icon button, transparent until hovered (or
// outlined when bordered), with a tooltip, and reports whether it was clicked.
func (g *guiApp) ghostButton(gtx layout.Context, id string, r image.Rectangle, tip string, bordered bool, icon func(layout.Context, image.Point, color.NRGBA)) bool {
	return g.ghostButtonTinted(gtx, id, r, tip, bordered, color.NRGBA{}, icon)
}

// ghostButtonTinted is ghostButton with a hover color (the close button's red).
func (g *guiApp) ghostButtonTinted(gtx layout.Context, id string, r image.Rectangle, tip string, bordered bool, hoverBg color.NRGBA, icon func(layout.Context, image.Point, color.NRGBA)) bool {
	c := g.clickable(id)
	clicked := c.Clicked(gtx)
	hovered := c.Hovered()
	fg := g.th.TextDim
	clickArea(gtx, c, r, func(gtx layout.Context) {
		rr := clip.UniformRRect(image.Rectangle{Max: r.Size()}, gtx.Dp(7))
		switch {
		case hovered && hoverBg.A > 0:
			paint.FillShape(gtx.Ops, hoverBg, rr.Op(gtx.Ops))
		case hovered:
			paint.FillShape(gtx.Ops, g.th.Selected, rr.Op(gtx.Ops))
		case bordered:
			paint.FillShape(gtx.Ops, g.th.Surface, rr.Op(gtx.Ops))
		}
		if bordered {
			paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
	})
	if hovered {
		fg = g.th.Text
		if tip != "" {
			g.tooltip(gtx, r, tip)
		}
	}
	icon(gtx, image.Pt((r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2), fg)
	return clicked
}

// tooltip shows a label under r (above it at the bottom edge), drawn over
// everything else.
func (g *guiApp) tooltip(gtx layout.Context, r image.Rectangle, text string) {
	m := op.Record(gtx.Ops)
	gl, w, _ := g.shape(gtx, g.th.TinySize, font.Medium, text, 1<<20)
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

// sidebarRowH is the height of one row of the list: one line, as in herdr.
const sidebarRowH = 26

// rowX is where a row's content starts: a step in for each level.
func (g *guiApp) rowX(gtx layout.Context, r guiRow, pad int) int {
	return pad/2 + gtx.Dp(6) + r.indent*gtx.Dp(14)
}

func (g *guiApp) layoutRow(gtx layout.Context, r guiRow, pad int, now time.Time) layout.Dimensions {
	switch {
	case r.section:
		return g.layoutLabelRow(gtx, r, pad, false)
	case r.stateHead:
		return g.layoutLabelRow(gtx, r, pad, !r.first)
	case r.machine:
		return g.layoutMachineRow(gtx, r, pad)
	case r.header:
		return g.layoutFolderRow(gtx, r, pad)
	}
	w := gtx.Constraints.Max.X
	h := gtx.Dp(sidebarRowH)
	s := r.s
	click := g.rowClicks[s.Name]
	if click == nil {
		click = new(widget.Clickable)
		g.rowClicks[s.Name] = click
		g.rowTags[s.Name] = new(bool)
	}
	for {
		ev, ok := click.Update(gtx)
		if !ok {
			break
		}
		if ev.NumClicks > 0 {
			g.selectSession(s.Name)
			g.focus = focusMain
			if ev.NumClicks == 2 {
				g.openRename(s)
			}
		}
	}
	// Right click opens the session's menu where the pointer is.
	tag := g.rowTags[s.Name]
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Buttons.Contain(pointer.ButtonSecondary) {
			g.openRowMenu(s)
		}
	}
	selected := s.Name == g.selected
	hovered := click.Hovered()
	menuOpen := g.menu != nil && g.menu.s.Name == s.Name
	dims := click.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		switch {
		case selected:
			paint.FillShape(gtx.Ops, g.th.Selected, clip.Rect{Max: image.Pt(w, h)}.Op())
		case hovered || menuOpen:
			paint.FillShape(gtx.Ops, g.th.Hover, clip.Rect{Max: image.Pt(w, h)}.Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
	cy := h / 2
	x := g.rowX(gtx, r, pad)
	if r.child {
		// The branch of the tree from the folder above: ├─ or └─.
		line := max(1, gtx.Dp(1))
		bx := x + gtx.Dp(4)
		bottom := h
		if r.last {
			bottom = cy
		}
		paint.FillShape(gtx.Ops, g.th.TextFaint, clip.Rect{Min: image.Pt(bx, 0), Max: image.Pt(bx+line, bottom)}.Op())
		paint.FillShape(gtx.Ops, g.th.TextFaint, clip.Rect{Min: image.Pt(bx, cy), Max: image.Pt(bx+gtx.Dp(8), cy+line)}.Op())
		x += gtx.Dp(16)
	}
	g.stateDot(gtx, image.Pt(x+gtx.Dp(4), cy), g.rowPhase(s))
	x += gtx.Dp(14)
	right := w - pad/2 - gtx.Dp(4)
	if g.groupByState() {
		// The label says the state; the folder tells the sessions apart.
		if p := sessionProject(s); p != "" && !strings.Contains(displayName(s), p) {
			_, pw, _ := g.shape(gtx, g.th.TinySize, font.Normal, p, max(1, (right-x)/2))
			g.drawTextRightMid(gtx, image.Pt(right, cy), g.th.TinySize, g.th.TextFaint, p)
			right -= pw + gtx.Dp(8)
		}
	}
	nameCol, weight := g.th.TextDim, font.Normal
	if selected {
		nameCol, weight = g.th.Text, font.SemiBold
	}
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, weight, nameCol, displayName(s), right-x)

	pt := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: dims.Size}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	area.Pop()
	pt.Pop()
	if hovered && !menuOpen {
		// What the row cannot show on one line: its program, state and folder.
		head := providerName(s) + " · " + s.Phase().Label() + " · "
		_, hw, _ := g.shape(gtx, g.th.TinySize, font.Medium, head, 1<<20)
		g.tooltip(gtx, image.Rect(0, 0, w, h), head+g.fitPath(gtx, s.CWD, s.Host, w-hw-gtx.Dp(40)))
	}
	return dims
}

// rowPhase is the state a session's dot shows: one just read stays done
// until another is selected, so the list does not move under the pointer.
func (g *guiApp) rowPhase(s sessionInfo) sessionPhase {
	st := s.Phase()
	g.mu.Lock()
	hold := g.holdName
	g.mu.Unlock()
	if s.Name == hold && st == stateIdle {
		return stateUnread
	}
	return st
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
	}
	return g.th.Palette16[2]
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

// layoutLabelRow is a small faint label, as herdr's "spaces" and "agents":
// over the list, or over the sessions in one state.
func (g *guiApp) layoutLabelRow(gtx layout.Context, r guiRow, pad int, gap bool) layout.Dimensions {
	w := gtx.Constraints.Max.X
	top := 0
	if gap {
		top = gtx.Dp(8)
	}
	h := gtx.Dp(sidebarRowH)
	x := g.rowX(gtx, r, pad)
	g.drawTextMid(gtx, image.Pt(x, top+h/2), g.th.TinySize, font.Bold, g.th.TextFaint, r.label, w-x-pad)
	return layout.Dimensions{Size: image.Pt(w, top+h)}
}

// layoutMachineRow is a machine: ▾ and its name in bold, a green dot for a
// host that is connected. A click folds it.
func (g *guiApp) layoutMachineRow(gtx layout.Context, r guiRow, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(sidebarRowH)
	key := machineKey(r.host)
	c := g.headers[key]
	if c == nil {
		c = new(widget.Clickable)
		g.headers[key] = c
	}
	if c.Clicked(gtx) {
		g.toggleProject(key)
	}
	dims := c.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if c.Hovered() {
			paint.FillShape(gtx.Ops, g.th.Hover, clip.Rect{Max: image.Pt(w, h)}.Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
	cy := h / 2
	x := g.rowX(gtx, r, pad)
	chevron := icChevronDown
	if r.folded {
		chevron = icChevronRight
	}
	is := iconSizeSmall(gtx)
	drawIcon(gtx, chevron, image.Pt(x+gtx.Dp(4), cy), is, g.th.TextFaint)
	x += gtx.Dp(14)
	right := w - pad/2 - gtx.Dp(4)
	if r.host != "" {
		fillCircle(gtx, f32.Pt(float32(right-gtx.Dp(4)), float32(cy)+0.5), float32(gtx.Dp(3)), g.th.Palette16[2])
		right -= gtx.Dp(14)
		if c.Hovered() {
			g.tooltip(gtx, image.Rect(0, 0, w, h), "Connected to "+r.label+" · disconnect from the menu")
		}
	}
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Bold, g.th.Text, r.label, right-x)
	return dims
}

// layoutFolderRow is a folder with several sessions: the dot of its most
// pressing state, its name, and ▾ (▸ folded) at the right; a click folds it.
func (g *guiApp) layoutFolderRow(gtx layout.Context, r guiRow, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(sidebarRowH)
	key := groupKey(sessionInfo{Host: r.host, CWD: r.cwd})
	c := g.headers[key]
	if c == nil {
		c = new(widget.Clickable)
		g.headers[key] = c
	}
	if c.Clicked(gtx) {
		g.toggleProject(key)
	}
	dims := c.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if c.Hovered() {
			paint.FillShape(gtx.Ops, g.th.Hover, clip.Rect{Max: image.Pt(w, h)}.Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
	cy := h / 2
	x := g.rowX(gtx, r, pad)
	g.stateDot(gtx, image.Pt(x+gtx.Dp(4), cy), r.state)
	x += gtx.Dp(14)
	right := w - pad/2 - gtx.Dp(4)
	chevron := icChevronDown
	if r.folded {
		chevron = icChevronRight
	}
	drawIcon(gtx, chevron, image.Pt(right-gtx.Dp(6), cy), iconSizeSmall(gtx), g.th.Accent)
	right -= gtx.Dp(18)
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, g.th.TextDim, r.label, right-x)
	return dims
}

// forgetHost drops a saved host.
func (g *guiApp) forgetHost(host string) {
	g.settings.GUIHosts = slices.DeleteFunc(slices.Clone(g.settings.GUIHosts), func(h string) bool { return h == host })
	saveSettings(g.settings)
}

// drawTextCentered draws one line centred in r.
func (g *guiApp) drawTextCentered(gtx layout.Context, r image.Rectangle, size unit.Sp, weight font.Weight, c color.NRGBA, s string) {
	gl, w, _ := g.shape(gtx, size, weight, s, 1<<20)
	if len(gl) == 0 {
		return
	}
	asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
	g.paintGlyphs(gtx, gl, image.Pt((r.Min.X+r.Max.X-w)/2, (r.Min.Y+r.Max.Y)/2+(asc-desc)/2), c)
}

// fitPath is a folder as it is on its machine, from the home folder when it
// is under it (~/Projects/lam). When that is wider than room it loses its
// leading parts (…/Projects/lam), keeping the end of the path: the last
// part alone if even the last two do not fit.
func (g *guiApp) fitPath(gtx layout.Context, dir, host string, room int) string {
	if dir == "" {
		return ""
	}
	full := shortenHomePath(dir, g.sourceFor(host))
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
