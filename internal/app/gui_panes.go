//go:build gui

package app

import (
	"errors"
	"image"
	"slices"
	"time"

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
	p        *embedded
	view     *termView
	seen     bool      // drawn this frame
	lastSeen time.Time // when it was last drawn
	endedAt  time.Time // when its stream ended, for a session of this machine
}

// A pane that leaves the screen stays attached for a while, so going back
// to it is instant: no new connection, no snapshot to wait for. The ones not
// shown for longest go first once there are too many. A pane attached again
// gets its scrollback from the server (frameAttachHistory), so letting one go
// loses nothing, and each kept costs up to about 4.5 MB of history.
const (
	hiddenPaneKeep = 2 * time.Minute
	maxHiddenPanes = 4
)

// currentLayout is what the main area shows: the selected session's layout,
// or the session alone.
func (g *guiApp) currentLayout() *paneNode {
	if g.selected.Name == "" {
		return nil
	}
	if l := g.layouts.of(g.selected); l != nil {
		return l
	}
	if g.single == nil || g.single.sessionRef != g.selected {
		g.single = &paneNode{sessionRef: g.selected}
	}
	return g.single
}

// placeBeside puts name next to the selected session, taking it out of any
// layout it was in, and gives it the keyboard.
func (g *guiApp) placeBeside(name sessionRef, dir splitDir) {
	if g.selected.Name == "" || name.Name == "" || name == g.selected {
		return
	}
	g.layouts.place(g.selected, name, dir)
	g.zoomed = false
	g.saveLayouts()
	g.selectSession(name)
}

// dropFromLayouts takes a session out of the split it is in; it keeps running.
func (g *guiApp) dropFromLayouts(names ...sessionRef) {
	if g.layouts.drop(names...) {
		g.saveLayouts()
	}
}

func (g *guiApp) saveLayouts() {
	g.settings.Layouts = g.layouts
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
		c, err := g.clientFor(s.Host)
		name := ""
		if err == nil {
			if st, err := c.Status(s.Name); err == nil && st.CWD != "" {
				cwd = st.CWD
			}
			var same []sessionInfo
			for _, o := range others {
				if o.Host == s.Host {
					same = append(same, o)
				}
			}
			name, err = newShellSession(c, same, cwd)
		}
		g.onUI(func() {
			if err != nil {
				g.say("Split: %v", err)
				return
			}
			if g.gen.Load() != gen || g.selected != s.ref() {
				return // the user moved on
			}
			ref := sessionRef{Host: s.Host, Name: name}
			g.pending[ref] = time.Now()
			g.placeBeside(ref, dir)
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
	rects := map[sessionRef]image.Rectangle{}
	for _, name := range root.names() {
		rects[name] = root.find(name).rect
	}
	if next := nearestPane(cur.rect, rects, dx, dy); next.Name != "" {
		g.focusPane(next)
	}
}

// focusPane gives the keyboard to the pane of a session in the layout shown.
func (g *guiApp) focusPane(name sessionRef) {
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
	if s.agent() == noAgent && s.Activity != agentWorking {
		g.forgetPane(s.ref())
		go func() {
			if c, err := g.clientFor(s.Host); err == nil {
				_ = c.Kill(s.Name)
			}
			g.onUI(func() { g.refreshAsync() })
		}()
		return
	}
	g.openStop(s)
}

// forgetPane takes a session that is going away out of its layout, giving the
// keyboard to a pane next to it.
func (g *guiApp) forgetPane(name sessionRef) {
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
	ref := s.ref()
	gp := g.panes[ref]
	if gp != nil && gp.p != nil && gp.p.identity == sessionIdentity(s) {
		p := gp.p
		if p.done.Load() && s.Host == "" {
			// The session ended (exit, or stopped elsewhere): its host closes
			// the stream only after removing it, so the list is asked again
			// now, and the pane goes with it. Attaching again would only find
			// it gone. A stream that ended for another reason is attached
			// again once the list still shows the session.
			if gp.endedAt.IsZero() {
				gp.endedAt = time.Now()
				g.refreshAsync()
			}
			if time.Since(gp.endedAt) < 2*time.Second {
				return gp
			}
		}
		if !p.done.Load() || time.Since(p.started) < paneRestartHold || !g.linkUp(s.Host) {
			return gp
		}
	}
	if t, failed := g.attachFail[ref]; failed && time.Since(t) < 2*time.Second {
		return nil
	}
	if gp != nil {
		g.dropPane(ref)
	}
	c, err := g.clientFor(s.Host)
	if err != nil {
		return g.attached(s, nil, err)
	}
	if s.Host != "" {
		// Over the network the attach takes a round trip: it runs aside, and
		// the pane fills in when it is done, so the window never waits.
		if !g.attaching[ref] {
			g.attaching[ref] = true
			go func() {
				p, err := startEmbedded(c, s.Name, cols, rows, g.dirty)
				g.onUI(func() {
					delete(g.attaching, ref)
					g.attached(s, p, err)
				})
			}()
		}
		return nil
	}
	p, err := startEmbedded(c, s.Name, cols, rows, g.dirty)
	return g.attached(s, p, err)
}

// attached adopts a pane just attached, or reports why it could not be.
func (g *guiApp) attached(s sessionInfo, p *embedded, err error) *guiPane {
	ref := s.ref()
	if err != nil {
		g.attachFail[ref] = time.Now()
		if s.Host == "" && errors.Is(err, errNoSession) {
			g.refreshAsync() // it has just ended: nothing to say
			return nil
		}
		g.sayAction(&toastAction{"Retry", func() { delete(g.attachFail, ref) }}, "Attach %s: %v", s.Name, err)
		return nil
	}
	delete(g.attachFail, ref)
	if old := g.panes[ref]; old != nil {
		g.dropPane(ref)
	}
	p.identity = sessionIdentity(s)
	if s.agent() == noAgent {
		p.setWorkingDirectory(s.CWD)
	}
	gp := g.adoptPane(ref, p)
	gp.lastSeen = time.Now()
	return gp
}

// adoptPane shows an attached session in a pane of its own.
func (g *guiApp) adoptPane(name sessionRef, p *embedded) *guiPane {
	v := newTermView(&g.th, g.fb)
	v.onPress = func() { g.focusPane(name) }
	v.onLink = g.openTerminalLink
	v.linkKey = func() bool { return g.lastMods&(key.ModCtrl|key.ModCommand) != 0 }
	v.attach(p)
	gp := &guiPane{p: p, view: v}
	g.panes[name] = gp
	return gp
}

func (g *guiApp) dropPane(name sessionRef) {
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
	now := time.Now()
	var hidden []sessionRef
	for name, gp := range g.panes {
		switch {
		case gp.seen:
			gp.lastSeen = now
		case now.Sub(gp.lastSeen) > hiddenPaneKeep:
			g.dropPane(name)
		default:
			hidden = append(hidden, name)
		}
	}
	if len(hidden) > maxHiddenPanes {
		slices.SortFunc(hidden, func(a, b sessionRef) int { return g.panes[a].lastSeen.Compare(g.panes[b].lastSeen) })
		for _, name := range hidden[:len(hidden)-maxHiddenPanes] {
			g.dropPane(name)
		}
	}
}

func (g *guiApp) layoutNode(gtx layout.Context, n *paneNode, r image.Rectangle) {
	n.rect = r
	if n.leaf() {
		g.layoutLeaf(gtx, n.sessionRef, r, true)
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
const paneGap = 2

// layoutLeaf draws one pane. Among split panes it is a card with a header:
// the session's state, name and what it is doing, and its buttons; the card
// with the keyboard has an accent outline.
func (g *guiApp) layoutLeaf(gtx layout.Context, name sessionRef, r image.Rectangle, multi bool) {
	var s sessionInfo
	found := false
	for _, o := range g.allSessions() {
		if o.ref() == name {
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
		keys := focused && windowFocused && g.dlg() == nil && g.focus != focusFilter
		radius, cardR := gtx.Dp(4), r
		card := clip.UniformRRect(cardR, radius)
		paint.FillShape(gtx.Ops, g.th.TermBg, card.Op(gtx.Ops))
		border, bw := g.th.Border, float32(max(1, gtx.Dp(1)))
		if keys {
			border = g.th.Accent
		}
		defer func() {
			// The outline goes over the terminal, which fills the card.
			paint.FillShape(gtx.Ops, border, clip.Stroke{Path: clip.UniformRRect(cardR, radius).Path(gtx.Ops), Width: bw}.Op())
		}()
		defer card.Push(gtx.Ops).Pop()
		// No heading, as in herdr: a border, and the accent on the pane the keys go to.
		r = image.Rect(r.Min.X-pad/2+gtx.Dp(6), r.Min.Y+gtx.Dp(4), r.Max.X, r.Max.Y)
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
	tf := g.sharedTermFont(px)
	probe := g.panes[name]
	if probe == nil {
		if g.probe == nil {
			g.probe = newTermView(&g.th, g.fb)
		}
		probe = &guiPane{view: g.probe}
	}
	probe.view.setFont(tf)
	cols, rows := probe.view.gridSize(inner.Size())
	gp := g.paneFor(s, cols, rows)
	if gp == nil {
		return
	}
	gp.seen = true
	gp.view.setFont(tf)
	cols, rows = gp.view.gridSize(inner.Size())
	if gp.p.em.Width() != cols || gp.p.em.Height() != rows {
		gp.p.resize(cols, rows)
	}
	g.drawView(gtx, gp.view, inner, focused && g.focus == focusMain)
}

// pruneLayouts takes sessions that ended out of the layouts. Sessions on a
// machine that is not connected now are kept: they come back with it.
func (g *guiApp) pruneLayouts(live map[sessionRef]bool) {
	for name, at := range g.pending {
		if live[name] || time.Since(at) > 15*time.Second {
			delete(g.pending, name)
		}
	}
	connected := g.remoteHost()
	gone := func(name sessionRef) bool {
		if live[name] {
			return false
		}
		if _, ok := g.pending[name]; ok {
			return false
		}
		return name.Host == "" || name.Host == connected
	}
	var drop []sessionRef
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
