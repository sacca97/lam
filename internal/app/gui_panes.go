//go:build gui

package app

import (
	"image"
	"image/color"
	"math"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// Selecting a session shows the layout it is part of (panes.go), or the
// session alone. Splitting starts a shell in the folder the pane is in; an
// agent is whatever runs in the foreground of a pane (see foreground.go).

// guiPane is a session attached for drawing.
type guiPane struct {
	p    *embedded
	view *termView
	seen bool // drawn this frame
}

// layoutOf is the saved layout the session is in, or -1.
func (g *guiApp) layoutOf(name string) int {
	for i, l := range g.layouts {
		if l.find(name) != nil {
			return i
		}
	}
	return -1
}

// currentLayout is what the main area shows: the selected session's layout,
// or the session alone.
func (g *guiApp) currentLayout() *paneNode {
	if g.selected == "" {
		return nil
	}
	if i := g.layoutOf(g.selected); i >= 0 {
		return g.layouts[i]
	}
	if g.single == nil || g.single.Name != g.selected {
		g.single = &paneNode{Name: g.selected}
	}
	return g.single
}

// placeBeside puts name next to the selected session, taking it out of any
// layout it was in, and gives it the keyboard.
func (g *guiApp) placeBeside(name string, dir splitDir) {
	at := g.selected
	if at == "" || name == "" || name == at {
		return
	}
	g.dropFromLayouts(name)
	if i := g.layoutOf(at); i >= 0 {
		g.layouts[i].splitAt(at, name, dir)
	} else {
		root := &paneNode{Name: at}
		root.splitAt(at, name, dir)
		g.layouts = append(g.layouts, root)
	}
	g.zoomed = false
	g.saveLayouts()
	g.selectSession(name)
}

// dropFromLayouts takes a session out of the split it is in; it keeps running.
func (g *guiApp) dropFromLayouts(names ...string) {
	drop := func(n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	out := g.layouts[:0]
	changed := false
	for _, l := range g.layouts {
		before := len(l.names())
		l = l.without(drop)
		if l == nil || before != len(l.names()) {
			changed = true
		}
		if l != nil && !l.leaf() {
			out = append(out, l)
		}
	}
	g.layouts = out
	if changed {
		g.saveLayouts()
	}
}

func (g *guiApp) saveLayouts() {
	g.settings.GUILayouts = g.layouts
	saveSettings(g.settings)
}

// splitPane starts a shell in the folder the selected pane is in now and
// puts it beside that pane.
func (g *guiApp) splitPane(dir splitDir) {
	s, ok := g.selectedInfo()
	if !ok {
		g.openNewSession()
		return
	}
	g.zoomed = false
	others := g.allSessions()
	gen := g.gen.Load()
	go func() {
		cwd := s.CWD
		if live, err := sessionProcessWorkingDirectory(s.Name); err == nil && live != "" {
			cwd = live
		}
		var same []sessionInfo
		for _, o := range others {
			if o.Host == s.Host {
				same = append(same, sessionInfo{Name: shortName(o.Name)})
			}
		}
		name := hostPrefix(s.Host) + launcherSessionName("terminal", same)
		err := newSession(name, cwd, fallbackShellCommand)
		g.onUI(func() {
			if err != nil {
				g.say("Split: %v", err)
				return
			}
			if g.gen.Load() != gen || g.selected != s.Name {
				return // the user moved on
			}
			g.pending[name] = time.Now()
			g.placeBeside(name, dir)
			g.setFocus(focusMain)
			g.refreshAsync()
		})
	}()
}

// moveFocus gives the keyboard to the pane next to the focused one.
func (g *guiApp) moveFocus(dx, dy int) {
	root := g.currentLayout()
	cur := root.find(g.selected)
	if cur == nil || g.zoomed {
		return
	}
	from := cur.rect
	best, bestD := "", 1<<30
	for _, name := range root.names() {
		r := root.find(name).rect
		if name == g.selected || r.Empty() {
			continue
		}
		var d int
		switch {
		case dx > 0 && r.Min.X >= from.Max.X:
			d = r.Min.X - from.Max.X + abs(midY(r)-midY(from))
		case dx < 0 && r.Max.X <= from.Min.X:
			d = from.Min.X - r.Max.X + abs(midY(r)-midY(from))
		case dy > 0 && r.Min.Y >= from.Max.Y:
			d = r.Min.Y - from.Max.Y + abs(midX(r)-midX(from))
		case dy < 0 && r.Max.Y <= from.Min.Y:
			d = from.Min.Y - r.Max.Y + abs(midX(r)-midX(from))
		default:
			continue
		}
		if d < bestD {
			best, bestD = name, d
		}
	}
	if best != "" {
		g.focusPane(best)
	}
}

func midX(r image.Rectangle) int { return (r.Min.X + r.Max.X) / 2 }
func midY(r image.Rectangle) int { return (r.Min.Y + r.Max.Y) / 2 }

// focusPane gives the keyboard to the pane of a session in the layout shown.
func (g *guiApp) focusPane(name string) {
	if name != g.selected {
		old := g.focusedView()
		g.selectSession(name)
		g.focus = focusMain
		g.mu.Lock()
		focused := g.windowFocused
		g.mu.Unlock()
		if nw := g.focusedView(); focused && nw != old {
			if old != nil {
				old.windowFocus(false)
			}
			if nw != nil {
				nw.windowFocus(true)
			}
		}
		return
	}
	g.setFocus(focusMain)
}

// closePane ends the session in a pane. A shell at its prompt goes at once;
// anything else asks first.
func (g *guiApp) closePane(s sessionInfo) {
	if s.Shell && s.Activity != activityActive {
		g.forgetPane(s.Name)
		name := s.Name
		go func() {
			_ = killSession(name)
			g.onUI(func() { g.refreshAsync() })
		}()
		return
	}
	g.openStop(s)
}

// forgetPane takes a session that is going away out of its layout, giving the
// keyboard to a pane next to it.
func (g *guiApp) forgetPane(name string) {
	if g.selected == name {
		if root := g.currentLayout(); root != nil {
			for _, other := range root.names() {
				if other != name {
					g.selectSession(other)
					break
				}
			}
		}
	}
	g.dropFromLayouts(name)
	g.dropPane(name)
}

// paneFor is the attached pane of a session, attached on demand.
func (g *guiApp) paneFor(s sessionInfo, cols, rows int) *guiPane {
	gp := g.panes[s.Name]
	if gp != nil && gp.p != nil && gp.p.identity == sessionIdentity(s) {
		p := gp.p
		if !p.done.Load() || time.Since(p.started) < paneRestartHold || (hostOfName(p.name) != "" && !currentLinkStatus().Up) {
			return gp
		}
	}
	if t, failed := g.attachFail[s.Name]; failed && time.Since(t) < 2*time.Second {
		return nil
	}
	if gp != nil {
		g.dropPane(s.Name)
	}
	p, err := startEmbedded(s.Name, cols, rows, g.dirty)
	if err != nil {
		g.attachFail[s.Name] = time.Now()
		name := s.Name
		g.sayAction("Retry", func() { delete(g.attachFail, name) }, "Attach %s: %v", name, err)
		return nil
	}
	delete(g.attachFail, s.Name)
	p.identity = sessionIdentity(s)
	if s.Shell {
		p.shell = true
		p.setWorkingDirectory(s.CWD)
	}
	return g.adoptPane(s.Name, p)
}

// adoptPane shows an attached session in a pane of its own.
func (g *guiApp) adoptPane(name string, p *embedded) *guiPane {
	v := newTermView(&g.th, g.fb)
	v.onPress = func() { g.focusPane(name) }
	v.onLink = g.openTerminalLink
	v.linkKey = func() bool { return g.lastMods&(key.ModCtrl|key.ModCommand) != 0 }
	v.attach(p)
	gp := &guiPane{p: p, view: v}
	g.panes[name] = gp
	return gp
}

func (g *guiApp) dropPane(name string) {
	gp := g.panes[name]
	if gp == nil {
		return
	}
	delete(g.panes, name)
	gp.view.detach()
	if gp.p != nil {
		gp.p.close()
	}
}

// focusedPane is the attached pane of the selected session.
func (g *guiApp) focusedPane() *guiPane { return g.panes[g.selected] }

// layoutPanes draws the layout shown into body.
func (g *guiApp) layoutPanes(gtx layout.Context, body image.Rectangle) {
	for _, gp := range g.panes {
		gp.seen = false
	}
	root := g.currentLayout()
	if root != nil {
		if g.zoomed || root.leaf() {
			g.layoutLeaf(gtx, g.selected, body, false)
		} else {
			// Split panes are cards on the sidebar's ground, a gap apart.
			paint.FillShape(gtx.Ops, g.th.Sidebar, clip.Rect(body).Op())
			gap := gtx.Dp(paneGap)
			g.layoutNode(gtx, root, image.Rect(body.Min.X+gap, body.Min.Y+gap, body.Max.X-gap, body.Max.Y-gap))
		}
	}
	for name, gp := range g.panes {
		if !gp.seen {
			g.dropPane(name) // not shown: attached again when it is
		}
	}
}

func (g *guiApp) layoutNode(gtx layout.Context, n *paneNode, r image.Rectangle) {
	n.rect = r
	if n.leaf() {
		g.layoutLeaf(gtx, n.Name, r, true)
		return
	}
	line := gtx.Dp(paneGap)
	g.dragDivider(gtx, n)
	ratio := min(max(n.Ratio, 0.1), 0.9)
	var a, b, div image.Rectangle
	cursor := pointer.CursorColResize
	if n.Dir == splitRight {
		x := r.Min.X + int(float32(r.Dx())*ratio)
		a, div, b = image.Rect(r.Min.X, r.Min.Y, x, r.Max.Y), image.Rect(x, r.Min.Y, x+line, r.Max.Y), image.Rect(x+line, r.Min.Y, r.Max.X, r.Max.Y)
	} else {
		y := r.Min.Y + int(float32(r.Dy())*ratio)
		a, div, b = image.Rect(r.Min.X, r.Min.Y, r.Max.X, y), image.Rect(r.Min.X, y, r.Max.X, y+line), image.Rect(r.Min.X, y+line, r.Max.X, r.Max.Y)
		cursor = pointer.CursorRowResize
	}
	g.layoutNode(gtx, n.A, a)
	g.layoutNode(gtx, n.B, b)
	if n.hover {
		// A grip in the middle of the gap, while the pointer is on it.
		c, l, w := div.Min.Add(div.Size().Div(2)), gtx.Dp(36), max(2, gtx.Dp(3))
		grip := image.Rect(c.X-w/2, c.Y-l/2, c.X-w/2+w, c.Y-l/2+l)
		if n.Dir == splitDown {
			grip = image.Rect(c.X-l/2, c.Y-w/2, c.X-l/2+l, c.Y-w/2+w)
		}
		paint.FillShape(gtx.Ops, g.th.TextFaint, clip.UniformRRect(grip, w/2).Op(gtx.Ops))
	}
	g.edgeHandle(gtx, div, &n.tag, cursor)
}

// dragDivider moves a split's divider with the pointer.
func (g *guiApp) dragDivider(gtx layout.Context, n *paneNode) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &n.tag, Kinds: pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel | pointer.Enter | pointer.Leave})
		if !ok {
			return
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		r := n.rect
		switch pe.Kind {
		case pointer.Enter, pointer.Press:
			n.hover, n.drag = true, n.drag || pe.Kind == pointer.Press
			gtx.Execute(op.InvalidateCmd{})
		case pointer.Leave:
			n.hover = n.drag
			gtx.Execute(op.InvalidateCmd{})
		case pointer.Drag:
			n.hover = true
			if n.Dir == splitRight && r.Dx() > 0 {
				n.Ratio = (pe.Position.X - float32(r.Min.X)) / float32(r.Dx())
			} else if r.Dy() > 0 {
				n.Ratio = (pe.Position.Y - float32(r.Min.Y)) / float32(r.Dy())
			}
			n.Ratio = min(max(n.Ratio, 0.1), 0.9)
			gtx.Execute(op.InvalidateCmd{})
		case pointer.Release, pointer.Cancel:
			n.hover, n.drag = false, false
			g.saveLayouts()
			gtx.Execute(op.InvalidateCmd{})
		}
	}
}

// paneGap is the room between split panes, and around them.
const paneGap = 6

// layoutLeaf draws one pane. Among split panes it is a card with a header:
// the session's state, name and what it is doing, and its buttons; the card
// with the keyboard has an accent outline.
func (g *guiApp) layoutLeaf(gtx layout.Context, name string, r image.Rectangle, multi bool) {
	var s sessionInfo
	found := false
	for _, o := range g.allSessions() {
		if o.Name == name {
			s, found = o, true
			break
		}
	}
	pad := gtx.Dp(g.th.TermPad)
	focused := name == g.selected
	if multi {
		g.mu.Lock()
		windowFocused := g.windowFocused
		g.mu.Unlock()
		keys := focused && windowFocused && g.dlg.kind == dlgNone && g.focus != focusFilter
		radius, cardR := gtx.Dp(8), r
		card := clip.UniformRRect(cardR, radius)
		paint.FillShape(gtx.Ops, g.th.TermBg, card.Op(gtx.Ops))
		border, bw := g.th.Border, float32(max(1, gtx.Dp(1)))
		if keys {
			border, bw = g.th.Accent, float32(max(1, gtx.Dp(1.5)))
		}
		defer func() {
			// The outline goes over the terminal, which fills the card.
			paint.FillShape(gtx.Ops, border, clip.Stroke{Path: clip.UniformRRect(cardR, radius).Path(gtx.Ops), Width: bw}.Op())
		}()
		defer card.Push(gtx.Ops).Pop()
		strip := gtx.Dp(32)
		hp := gtx.Dp(12)
		lx, ly := r.Min.X+hp, r.Min.Y+strip/2
		if found {
			// The buttons, right to left: the focused pane has them all.
			bx, cb := r.Max.X-gtx.Dp(6), gtx.Dp(26)
			ir := float32(gtx.Dp(7))
			btn := func(id, tip string, icon func(gtx layout.Context, c image.Point, col color.NRGBA)) bool {
				br := image.Rect(bx-cb, ly-cb/2, bx, ly-cb/2+cb)
				bx -= cb + gtx.Dp(2)
				return g.ghostButton(gtx, id+"-"+name, br, tip, false, icon)
			}
			mod := "Ctrl+Shift+"
			if guiMac {
				mod = "⌘"
			}
			if btn("pane-close", "Close pane", func(gtx layout.Context, c image.Point, col color.NRGBA) {
				iconCross(gtx, c, float32(gtx.Dp(3.5)), float32(max(1, gtx.Dp(1.3))), col)
			}) {
				g.closePane(s)
			}
			if focused {
				if btn("pane-zoom", "Zoom  "+mod+"Z", func(gtx layout.Context, c image.Point, col color.NRGBA) {
					iconMaximize(gtx, c, ir*0.75, false, col)
				}) {
					g.zoomed = true
				}
				if btn("pane-down", "Split down  "+mod+"T", func(gtx layout.Context, c image.Point, col color.NRGBA) {
					iconSplit(gtx, c, ir, splitDown, col)
				}) {
					g.splitPane(splitDown)
				}
				if btn("pane-right", "Split right  "+mod+"D", func(gtx layout.Context, c image.Point, col color.NRGBA) {
					iconSplit(gtx, c, ir, splitRight, col)
				}) {
					g.splitPane(splitRight)
				}
			}
			room := bx - lx - gtx.Dp(6)
			_, dot, _ := g.statusOf(s, time.Now())
			d := gtx.Dp(7)
			paint.FillShape(gtx.Ops, dot, clip.Ellipse{Min: image.Pt(lx, ly-d/2), Max: image.Pt(lx+d, ly-d/2+d)}.Op(gtx.Ops))
			lx += d + gtx.Dp(8)
			room -= d + gtx.Dp(8)
			nameCol, noteCol := g.th.TextDim, g.th.TextFaint
			if focused {
				nameCol, noteCol = g.th.Text, g.th.TextDim
			}
			w := g.drawTextMid(gtx, image.Pt(lx, ly), g.th.SmallSize, font.SemiBold, nameCol, s.Name, room)
			note := s.Title
			if note == "" {
				note = shortenHomePath(s.CWD, g.sourceFor(s.Host))
			}
			if rest := room - w - gtx.Dp(10); rest > gtx.Dp(30) {
				g.drawTextMid(gtx, image.Pt(lx+w+gtx.Dp(10), ly), g.th.SmallSize, font.Normal, noteCol, note, rest)
			}
		}
		r.Min.Y += strip
		r = image.Rect(r.Min.X-pad/2+gtx.Dp(6), r.Min.Y-pad/2, r.Max.X, r.Max.Y) // a card needs less margin than the window
	}
	inner := image.Rect(r.Min.X+pad, r.Min.Y+pad/2, r.Max.X-pad/2, r.Max.Y-pad/2)
	if !found {
		if _, ok := g.pending[name]; ok {
			g.drawText(gtx, image.Pt(inner.Min.X, inner.Min.Y), g.th.SmallSize, font.Normal, g.th.TextFaint, "Starting…", inner.Dx())
		}
		return
	}
	if inner.Dx() <= 10 || inner.Dy() <= 10 {
		if gp := g.panes[name]; gp != nil {
			gp.seen = true // too small this frame; keep it attached
		}
		return
	}
	px := float64(gtx.Metric.PxPerSp * g.fontSize())
	probe := g.panes[name]
	if probe == nil {
		if g.probe == nil {
			g.probe = newTermView(&g.th, g.fb)
		}
		probe = &guiPane{view: g.probe}
	}
	probe.view.setFontPx(px)
	cols, rows := probe.view.gridSize(inner.Size())
	gp := g.paneFor(s, cols, rows)
	if gp == nil {
		return
	}
	gp.seen = true
	gp.view.setFontPx(px)
	cols, rows = gp.view.gridSize(inner.Size())
	if gp.p.em.Width() != cols || gp.p.em.Height() != rows {
		gp.p.resize(cols, rows)
	}
	g.drawView(gtx, gp.view, inner, focused && g.focus == focusMain)
}

// iconSplit is a frame divided in two, side by side or one above the other.
func iconSplit(gtx layout.Context, c image.Point, r float32, dir splitDir, col color.NRGBA) {
	x, y := float32(c.X), float32(c.Y)
	w := float32(math.Max(1.3, float64(r)/6))
	hw, hh := r, r*0.78
	rr := clip.UniformRRect(image.Rect(int(x-hw), int(y-hh), int(x+hw), int(y+hh)), int(r/4))
	paint.FillShape(gtx.Ops, col, clip.Stroke{Path: rr.Path(gtx.Ops), Width: w}.Op())
	if dir == splitRight {
		strokeLine(gtx, f32.Pt(x, y-hh), f32.Pt(x, y+hh), w, col)
	} else {
		strokeLine(gtx, f32.Pt(x-hw, y), f32.Pt(x+hw, y), w, col)
	}
}

// pruneLayouts takes sessions that ended out of the layouts. Sessions on a
// machine that is not connected now are kept: they come back with it.
func (g *guiApp) pruneLayouts(live map[string]bool) {
	for name, at := range g.pending {
		if live[name] || time.Since(at) > 15*time.Second {
			delete(g.pending, name)
		}
	}
	_, connected := g.mb.Remote()
	gone := func(name string) bool {
		if live[name] {
			return false
		}
		if _, ok := g.pending[name]; ok {
			return false
		}
		host := hostOfName(name)
		return host == "" || host == connected
	}
	var drop []string
	for _, l := range g.layouts {
		for _, name := range l.names() {
			if gone(name) {
				drop = append(drop, name)
			}
		}
	}
	if len(drop) > 0 {
		for _, name := range drop {
			g.forgetPane(name)
		}
	}
}
