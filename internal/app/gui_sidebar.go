//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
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

// The sidebar: where the sessions run, a search field with the new session
// button, the sessions grouped by project, and settings at the bottom. A
// session row says what it is, what it is doing and since when; color is
// spent only on an agent at work and one that waits for you.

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
	switch {
	case s.Activity == activityBlocked:
		return "needs you", g.th.Danger, age
	case s.Unread:
		return "done", g.th.Unread, age
	case s.Working():
		return "working", g.th.Accent, age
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
	g.moreShown, g.moreNext = g.moreNext, "" // the row whose dots were shown last frame
	g.plusShown, g.plusNext = g.plusNext, "" // likewise the project heading whose + was shown
	size := gtx.Constraints.Max
	paint.FillShape(gtx.Ops, g.th.Sidebar, clip.Rect{Max: size}.Op())
	pad := gtx.Dp(g.th.Pad)
	g.mu.Lock()
	listErr := g.listErr
	g.mu.Unlock()

	// No heading: the strip above the tabs drags the window where lam draws its
	// own title bar.
	top := gtx.Dp(10)
	moveArea(gtx, image.Rect(0, 0, size.X, top))

	// The machines, as tabs.
	tabH := gtx.Dp(34)
	g.layoutHostTabs(gtx, image.Rect(0, top, size.X, top+tabH), pad)

	// Search, and the new session button.
	fh := gtx.Dp(34)
	fy := top + tabH + gtx.Dp(8)
	nb := image.Rect(size.X-pad-fh, fy, size.X-pad, fy+fh)
	g.layoutSearch(gtx, image.Rect(pad, fy, nb.Min.X-gtx.Dp(6), fy+fh))
	if g.ghostButton(gtx, "new", nb, "New session", true, icon(icPlus)) {
		g.openNewSessionOn(g.tabHost())
	}

	// The list.
	footer := gtx.Dp(40)
	listArea := image.Rect(0, fy+fh+gtx.Dp(10), size.X, size.Y-footer)
	rows := g.cachedRows()
	now := time.Now()
	func() {
		defer op.Offset(listArea.Min).Push(gtx.Ops).Pop()
		lg := gtx
		lg.Constraints = layout.Exact(listArea.Size())
		defer clip.Rect{Max: listArea.Size()}.Push(gtx.Ops).Pop()
		if len(rows) == 0 {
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
		animate := false
		g.nextAge = time.Time{}
		g.list.Layout(lg, len(rows), func(gtx layout.Context, i int) layout.Dimensions {
			if rows[i].isSession() && rows[i].s.Working() {
				animate = true
			}
			return g.layoutRow(gtx, rows[i], pad, now)
		})
		g.mu.Lock()
		looked := g.windowFocused
		g.mu.Unlock()
		if animate && looked { // an unfocused window does not redraw for the halo
			gtx.Execute(op.InvalidateCmd{At: now.Add(60 * time.Millisecond)})
		} else if !g.nextAge.IsZero() {
			gtx.Execute(op.InvalidateCmd{At: g.nextAge})
		}
	}()

	// Footer: how many sessions are at work on every machine, settings and shortcuts.
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(0, size.Y-footer), Max: image.Pt(size.X, size.Y-footer+max(1, gtx.Dp(1)))}.Op())
	b := gtx.Dp(30)
	fcy := size.Y - footer/2
	hr := image.Rect(size.X-pad-b, fcy-b/2, size.X-pad, fcy-b/2+b)
	sr := hr.Sub(image.Pt(b+gtx.Dp(2), 0))
	if g.ghostButton(gtx, "settings", sr, "Settings", false, icon(icSettings)) {
		g.dlg = dialog{kind: dlgSettings}
	}
	if g.ghostButton(gtx, "help", hr, "Keyboard shortcuts", false, icon(icKeyboard)) {
		g.dlg = dialog{kind: dlgHelp}
	}
	gr := sr.Sub(image.Pt(b+gtx.Dp(2), 0))
	groupTip, groupIcon := "Group by state", icByState
	if g.groupByState() {
		groupTip, groupIcon = "Group by project", icByProject
	}
	if g.ghostButton(gtx, "group", gr, groupTip, false, icon(groupIcon)) {
		g.setGroupByState(!g.groupByState())
	}
	tr := gr.Sub(image.Pt(b+gtx.Dp(2), 0))
	if g.ghostButton(gtx, "side-toggle", tr, "Hide sidebar  "+g.sideToggleKey(), false, icon(icSidebar)) {
		g.hideSide = true
	}
	// A newer release: a quiet button before the icons.
	if tag, ok := g.upd.available(); ok {
		chip := image.Pt(tr.Min.X-gtx.Dp(8), fcy)
		g.buttonStyled(gtx, "update-chip", "↑ "+tag, chip, true, false, false)
		if g.clicked(gtx, "update-chip") {
			g.openUpdate()
		}
	}
}

// sideToggleKey is the shortcut that shows or hides the sidebar, for tooltips.
func (g *guiApp) sideToggleKey() string {
	if guiMac {
		return "⌘B"
	}
	return "Ctrl+Shift+B"
}

// sideTab is one machine in the tab strip.
type sideTab struct {
	host, label string
	connected   bool // this machine, or the host connected now
	unread      int
}

// sideTabs are this machine, the host connected now, and the hosts connected
// to before.
func (g *guiApp) sideTabs() []sideTab {
	_, remote := g.mb.Remote()
	unread := map[string]int{}
	for _, s := range g.allSessions() {
		if s.Unread {
			unread[s.Host]++
		}
	}
	tabs := []sideTab{{label: g.hostLabel(), connected: true, unread: unread[""]}}
	if remote != "" {
		tabs = append(tabs, sideTab{host: remote, label: remote, connected: true, unread: unread[remote]})
	}
	for _, h := range g.settings.GUIHosts {
		if h != remote {
			tabs = append(tabs, sideTab{host: h, label: h})
		}
	}
	return tabs
}

// layoutHostTabs draws the machines as tabs: click one to list its sessions,
// a host not connected connects. The × disconnects, or forgets a host not
// connected; the + connects to another.
func (g *guiApp) layoutHostTabs(gtx layout.Context, r image.Rectangle, pad int) {
	front := g.tabHost()
	x := pad
	room := r.Max.X - pad - gtx.Dp(28)
	circle := func(c image.Point, rad int, col color.NRGBA) {
		paint.FillShape(gtx.Ops, col, clip.Ellipse{Min: c.Sub(image.Pt(rad, rad)), Max: c.Add(image.Pt(rad, rad))}.Op(gtx.Ops))
	}
	// Tabs take the width their names need; one that does not fit shrinks a
	// little, and those after it are left out (the + still connects anywhere).
	// The connected machines come first, so they are the ones that stay.
	var tabs []sideTab
	var labelW []int
	budget, used := room-pad, 0
	for _, t := range g.sideTabs() {
		chrome := gtx.Dp(20) + gtx.Dp(8) + gtx.Dp(1)
		if t.unread > 0 {
			chrome += gtx.Dp(22)
		}
		if t.host != "" {
			chrome += gtx.Dp(16)
		}
		_, nat, _ := g.shape(gtx, g.th.SmallSize, font.Medium, t.label, gtx.Dp(96))
		if left := budget - used - chrome; nat > left {
			if left < gtx.Dp(48) {
				break
			}
			nat = left
		}
		tabs, labelW = append(tabs, t), append(labelW, nat)
		used += chrome + nat
	}
	for i, t := range tabs {
		gl, tw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, t.label, labelW[i]+1)
		w := gtx.Dp(20) + tw + gtx.Dp(8)
		if t.unread > 0 {
			w += gtx.Dp(22)
		}
		if t.host != "" {
			w += gtx.Dp(16)
		}
		tr := image.Rect(x, r.Min.Y, x+w, r.Max.Y)
		x += w + gtx.Dp(1)
		id := "tab-" + t.host
		c := g.clickable(id)
		if c.Clicked(gtx) {
			if t.connected {
				g.sideHost = t.host
			} else if g.dlg.kind == dlgNone {
				g.openConnect()
				g.dlg.field.set(t.host)
				g.startConnect(t.host)
			}
		}
		active := t.connected && t.host == front
		clickArea(gtx, c, tr, func(gtx layout.Context) {
			rr := clip.UniformRRect(image.Rectangle{Max: tr.Size()}, gtx.Dp(8))
			switch {
			case active:
				paint.FillShape(gtx.Ops, g.th.Surface, rr.Op(gtx.Ops))
				paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
			case c.Hovered():
				paint.FillShape(gtx.Ops, g.th.Hover, rr.Op(gtx.Ops))
			}
			pointer.CursorPointer.Add(gtx.Ops)
		})
		cy := (tr.Min.Y + tr.Max.Y) / 2
		dotCol := g.th.TextFaint
		if t.connected {
			dotCol = g.th.Accent
		}
		circle(image.Pt(tr.Min.X+gtx.Dp(9), cy), gtx.Dp(3), dotCol)
		col := g.th.TextFaint
		switch {
		case active:
			col = g.th.Text
		case t.connected:
			col = g.th.TextDim
		}
		if len(gl) > 0 {
			asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
			g.paintGlyphs(gtx, gl, image.Pt(tr.Min.X+gtx.Dp(18), cy+(asc-desc)/2), col)
		}
		bx := tr.Min.X + gtx.Dp(18) + tw + gtx.Dp(5)
		if t.unread > 0 {
			br := image.Rect(bx, cy-gtx.Dp(8), bx+gtx.Dp(17), cy+gtx.Dp(8))
			paint.FillShape(gtx.Ops, g.th.Unread, clip.UniformRRect(br, gtx.Dp(8)).Op(gtx.Ops))
			g.drawTextCentered(gtx, br, g.th.TinySize, font.Bold, color.NRGBA{R: 0x1c, G: 0x0f, B: 0x0b, A: 0xff}, fmt.Sprint(t.unread))
		}
		if !t.connected {
			if c.Hovered() {
				g.tooltip(gtx, tr, "Connect to "+t.label)
			}
		}
		if t.host != "" {
			xr := image.Rect(tr.Max.X-gtx.Dp(17), cy-gtx.Dp(9), tr.Max.X-gtx.Dp(1), cy+gtx.Dp(9))
			tip := "Disconnect from " + t.label + " (its sessions keep running)"
			if !t.connected {
				tip = "Forget " + t.label
			}
			if g.ghostButton(gtx, "tabx-"+t.host, xr, tip, false, iconTiny(icX)) {
				if t.connected {
					g.connID++
					g.switchBackend(nil)
				} else {
					g.forgetHost(t.host)
				}
			}
		}
	}
	plus := image.Rect(r.Max.X-pad-gtx.Dp(28), r.Min.Y+gtx.Dp(3), r.Max.X-pad, r.Max.Y-gtx.Dp(3))
	if g.ghostButton(gtx, "tab-add", plus, "Connect to a host  "+map[bool]string{true: "⌘O", false: "Ctrl+Shift+O"}[guiMac], false, iconSmall(icPlus)) {
		g.openConnect()
	}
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

func (g *guiApp) layoutRow(gtx layout.Context, r guiRow, pad int, now time.Time) layout.Dimensions {
	w := gtx.Constraints.Max.X
	if r.stateHead {
		return g.layoutStateHead(gtx, r, pad)
	}
	if r.header {
		return g.layoutGroupHeader(gtx, r, pad)
	}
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
	itemH := gtx.Dp(g.th.ItemH)
	inner := image.Rect(pad-gtx.Dp(2), gtx.Dp(1), w-pad+gtx.Dp(2), itemH-gtx.Dp(1))
	selected := s.Name == g.selected
	hovered := click.Hovered()
	menuOpen := g.menu != nil && g.menu.s.Name == s.Name
	// The dots sit on top of the row, so the pointer over them is no longer over
	// the row. They stay shown while they were shown last frame, which is what
	// lets them take the pointer and see it enter and leave; they go once they
	// are neither over a hovered row nor hovered themselves.
	showMore := hovered || menuOpen || g.moreShown == s.Name
	dims := click.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		rr := clip.UniformRRect(inner, gtx.Dp(g.th.ItemRadius))
		switch {
		case selected:
			paint.FillShape(gtx.Ops, g.th.Selected, rr.Op(gtx.Ops))
		case hovered || menuOpen:
			paint.FillShape(gtx.Ops, g.th.Hover, rr.Op(gtx.Ops))
		}
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, itemH)}
	})

	// As herdr lists its agents: the dot, the name, and the state in a word
	// when it is not idle. The program and folder are in the tooltip.
	cy := itemH / 2
	g.statusDot(gtx, image.Pt(pad+gtx.Dp(10), cy), s, now)
	x := pad + gtx.Dp(24)
	right := inner.Max.X - gtx.Dp(10)
	if showMore {
		mr := image.Rect(right-gtx.Dp(26), cy-gtx.Dp(12), right+gtx.Dp(2), cy+gtx.Dp(12))
		if g.ghostButton(gtx, "more-"+s.Name, mr, "", false, icon(icMore)) {
			g.openRowMenu(s)
		}
		if hovered || menuOpen || g.clickable("more-"+s.Name).Hovered() {
			g.moreNext = s.Name
		}
		right = mr.Min.X - gtx.Dp(4)
	} else if g.groupByState() {
		// The heading says the state; the project tells the sessions apart.
		if p := sessionProject(s); p != "" {
			right -= gtx.Dp(2)
			_, pw, _ := g.shape(gtx, g.th.TinySize, font.Normal, p, right-x-gtx.Dp(60))
			g.drawTextRightMid(gtx, image.Pt(right, cy), g.th.TinySize, g.th.TextFaint, p)
			right -= pw + gtx.Dp(8)
		}
	} else if word, col, _ := g.statusOf(s, now); word != "" {
		right -= gtx.Dp(2)
		_, ww, _ := g.shape(gtx, g.th.TinySize, font.Normal, word, 1<<20)
		g.drawTextRightMid(gtx, image.Pt(right, cy), g.th.TinySize, col, word)
		right -= ww + gtx.Dp(8)
	}
	label := shortName(s.Name)
	if !g.collapsed[groupKey(s)] && !g.groupByState() {
		label = sessionLabel(s)
	}
	nameCol := g.th.TextDim
	if selected || s.Unread || s.Working() || s.Activity == activityBlocked {
		nameCol = g.th.Text
	}
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.UISize, font.Medium, nameCol, label, right-x)

	pt := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: dims.Size}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	area.Pop()
	pt.Pop()
	if hovered && !menuOpen {
		// What the row cannot show on one line: its program, state and folder.
		state := s.Phase().Label()
		head := providerName(s) + " · " + state + " · "
		_, hw, _ := g.shape(gtx, g.th.TinySize, font.Medium, head, 1<<20)
		g.tooltip(gtx, image.Rect(inner.Min.X, inner.Min.Y, inner.Max.X, inner.Max.Y), head+g.fitPath(gtx, s.CWD, s.Host, w-hw-gtx.Dp(40)))
	}
	return dims
}

// statusDot marks a session: green with a soft breathing halo while the
// agent works, warm when it finished and waits, a hollow ring when idle.
func (g *guiApp) statusDot(gtx layout.Context, c image.Point, s sessionInfo, now time.Time) {
	r := float32(gtx.Dp(3.5))
	at := f32.Pt(float32(c.X)+0.5, float32(c.Y)+0.5)
	switch {
	case s.Activity == activityBlocked:
		fillCircle(gtx, at, r, g.th.Danger)
	case s.Unread:
		fillCircle(gtx, at, r, g.th.Unread)
	case s.Working():
		phase := 0.5 + 0.5*math.Sin(float64(now.UnixMilli()%1600)/1600*2*math.Pi)
		halo := g.th.Accent
		halo.A = uint8(25 + 35*phase)
		fillCircle(gtx, at, r+float32(gtx.Dp(1.5))+float32(phase)*float32(gtx.Dp(1.5)), halo)
		fillCircle(gtx, at, r, g.th.Accent)
	default:
		w := float32(max(1, gtx.Dp(1.3)))
		strokeCircle(gtx, at, r-w/2, w, g.th.Idle)
	}
}

// forgetHost drops a saved host from the sidebar.
func (g *guiApp) forgetHost(host string) {
	g.settings.GUIHosts = slices.DeleteFunc(slices.Clone(g.settings.GUIHosts), func(h string) bool { return h == host })
	saveSettings(g.settings)
}

// layoutStateHead is the heading over the sessions in one state, drawn as a
// project heading is: the name, and the state's dot.
func (g *guiApp) layoutStateHead(gtx layout.Context, r guiRow, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	gap := 0
	if !r.first {
		gap = gtx.Dp(10)
	}
	h := gtx.Dp(28)
	cy := gap + h/2 + gtx.Dp(3)
	x := pad + gtx.Dp(4)
	lw := g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.SemiBold, g.th.Text, r.label, w-x-pad-gtx.Dp(24))
	if dot, ok := map[sessionPhase]color.NRGBA{stateBlocked: g.th.Danger, stateUnread: g.th.Unread, stateWorking: g.th.Accent}[r.state]; ok {
		fillCircle(gtx, f32.Pt(float32(x+lw+gtx.Dp(11)), float32(cy)+0.5), float32(gtx.Dp(3)), dot)
	}
	return layout.Dimensions{Size: image.Pt(w, gap+h)}
}

// layoutGroupHeader draws a project heading: a click folds it, + starts a
// session in that folder.
func (g *guiApp) layoutGroupHeader(gtx layout.Context, r guiRow, pad int) layout.Dimensions {
	w := gtx.Constraints.Max.X
	// Projects after the first are set off by some air, as in herdr.
	gap := 0
	if !r.first {
		gap = gtx.Dp(10)
	}
	h := gap + gtx.Dp(28)
	defer op.Offset(image.Pt(0, gap)).Push(gtx.Ops).Pop()
	h -= gap
	key := groupKey(sessionInfo{Host: r.host, CWD: r.cwd})
	c := g.headers[key]
	if c == nil {
		c = new(widget.Clickable)
		g.headers[key] = c
	}
	if c.Clicked(gtx) {
		g.toggleProject(key)
	}
	// The + sits on top of the heading, so the pointer over it is no longer over
	// the heading: it stays shown while it was shown last frame, or the click
	// would land on the heading and only fold the project.
	hovered := c.Hovered() || g.plusShown == key
	dims := c.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
	dims.Size.Y += gap
	cy := h/2 + gtx.Dp(3)
	right := w - pad - gtx.Dp(4)
	if hovered {
		br := image.Rect(right-gtx.Dp(24), cy-gtx.Dp(12), right, cy+gtx.Dp(12))
		if g.ghostButton(gtx, "new-in-"+key, br, "New session here", false, iconSmall(icPlus)) {
			g.openNewSessionIn(r.cwd, r.host)
		}
		if c.Hovered() || g.clickable("new-in-"+key).Hovered() {
			g.plusNext = key
		}
		right = br.Min.X - gtx.Dp(6)
	}
	x := pad + gtx.Dp(4)
	num := fmt.Sprint(r.num)
	_, nw, _ := g.shape(gtx, g.th.SmallSize, font.Normal, num, 1<<20)
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, g.th.TextFaint, num, nw)
	x += max(nw, gtx.Dp(10)) + gtx.Dp(8)
	label := r.label
	if r.cwd != "" {
		label = filepath.Base(filepath.Clean(r.cwd))
		if home, err := os.UserHomeDir(); r.host == "" && err == nil && filepath.Clean(r.cwd) == home {
			label = "~"
		}
	}
	nameCol := g.th.Text
	if r.folded {
		nameCol = g.th.TextDim
	}
	lw := g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.SemiBold, nameCol, label, right-x-gtx.Dp(20))
	if r.state != stateIdle {
		dot := map[sessionPhase]color.NRGBA{stateBlocked: g.th.Danger, stateUnread: g.th.Unread, stateWorking: g.th.Accent}[r.state]
		fillCircle(gtx, f32.Pt(float32(x+lw+gtx.Dp(11)), float32(cy)+0.5), float32(gtx.Dp(3)), dot)
	}
	return dims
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
