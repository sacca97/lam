//go:build gui

package app

import (
	"errors"
	"image"
	"image/color"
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

// paneState is where a session's pane is: started, attached, or neither.
type paneState interface{ isPaneState() }

type (
	paneStarting  struct{ at time.Time } // started here, not listed yet
	paneAttaching struct{}               // a host's session, attaching aside
	paneFailed    struct{ at time.Time } // the attach failed; it is tried again after a while
)

func (*paneStarting) isPaneState()  {}
func (*paneAttaching) isPaneState() {}
func (*paneFailed) isPaneState()    {}

// pane is a session's attached pane, nil when it has none.
func (g *guiApp) pane(name sessionRef) *guiPane { gp, _ := g.panes[name].(*guiPane); return gp }

// starting is whether a session was started here and is not listed yet.
func (g *guiApp) starting(name sessionRef) bool { _, ok := g.panes[name].(*paneStarting); return ok }

// divider is a split's divider as the pointer leaves it.
type divider struct {
	rect        image.Rectangle // the split's, last frame, in main-area coordinates
	hover, drag bool
}

// paneDragState tracks a split pane being dragged to another edge or swapped.
type paneDragState struct {
	active bool
	src    sessionRef
	pos    image.Point
	target sessionRef
	zone   dropZone
}

// guiPane is a session attached for drawing.
type guiPane struct {
	p           *embedded
	view        *termView
	seen        bool            // drawn this frame
	hiddenSince time.Time       // zero while the pane is visible
	endedAt     time.Time       // when its stream ended, for a session of this machine
	rect        image.Rectangle // where it was drawn last frame, in main-area coordinates
	gripHover   bool            // pointer is on this pane's top drag handle
}

func (*guiPane) isPaneState() {}

// A pane that leaves the screen stays attached for a while, so going back
// to it is instant: no new connection, no snapshot to wait for. The ones not
// shown for longest go first once there are too many. Row images are discarded
// earlier, after a brief grace period for quick switches. A pane attached
// again gets its scrollback from the server (frameAttachHistory).
const (
	hiddenPaneKeep     = 2 * time.Minute
	hiddenRowCacheKeep = time.Second
	maxHiddenPanes     = 4
)

// currentLayout is what the main area shows: the selected session's layout,
// or the session alone.
func (g *guiApp) currentLayout() paneNode {
	if g.selected.Name == "" {
		return nil
	}
	if l := g.layouts.of(g.selected); l != nil && g.allRunning(l) {
		return l
	}
	// A split with a session that ended, until it is restored: the one in front alone.
	return &paneLeaf{g.selected}
}

// allRunning reports whether every session of a split runs or is starting.
func (g *guiApp) allRunning(l *paneSplit) bool {
	sessions := g.allSessions()
	for _, name := range paneNames(l) {
		if !g.starting(name) && !slices.ContainsFunc(sessions, func(s sessionInfo) bool { return s.ref() == name }) {
			return false
		}
	}
	return true
}

// placeBeside puts name next to the selected session, taking it out of any
// layout it was in, and gives it the keyboard.
func (g *guiApp) placeBeside(name sessionRef, dir splitDir) {
	if g.selected.Name == "" || name.Name == "" || name == g.selected {
		return
	}
	g.layouts.place(g.selected, name, dir)
	g.pruneDividers()
	g.zoomed = false
	g.saveLayouts()
	g.selectSession(name)
}

// movePane repositions src relative to target (left, right, top, bottom, or swap).
func (g *guiApp) movePane(src, target sessionRef, zone dropZone) {
	if !g.layouts.move(src, target, zone) {
		return
	}
	g.pruneDividers()
	g.zoomed = false
	g.saveLayouts()
	g.selectSession(src)
}

// dropFromLayouts takes a session out of the split it is in; it keeps running.
func (g *guiApp) dropFromLayouts(names ...sessionRef) {
	if g.layouts.drop(names...) {
		g.pruneDividers()
		g.saveLayouts()
	}
}

func (g *guiApp) pruneDividers() {
	live := make(map[*paneSplit]bool, len(g.dividers))
	var visit func(*paneSplit)
	visit = func(s *paneSplit) {
		live[s] = true
		if a, ok := s.a.(*paneSplit); ok {
			visit(a)
		}
		if b, ok := s.b.(*paneSplit); ok {
			visit(b)
		}
	}
	for _, root := range g.layouts {
		visit(root)
	}
	for s := range g.dividers {
		if !live[s] {
			delete(g.dividers, s)
		}
	}
}

func (g *guiApp) saveLayouts() {
	g.splits.Store(len(g.layouts) > 0)
	g.layoutRevision++
	g.settings.Layouts = g.layouts.saved()
	saveSettings(g.settings)
	g.pushLayouts()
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
		name, err := g.startShellBeside(s, others)
		g.onUI(func() {
			if err != nil {
				g.say("Split: %v", err)
				return
			}
			if g.gen.Load() != gen || g.selected != s.ref() {
				return // the user moved on
			}
			ref := sessionRef{Host: s.Host, Name: name}
			g.panes[ref] = &paneStarting{time.Now()}
			g.placeBeside(ref, dir)
			g.keyboardToPane()
			g.refreshAsync()
		})
	}()
}

// startShellBeside starts a shell on s's machine in the folder s is in now.
func (g *guiApp) startShellBeside(s sessionInfo, others []sessionInfo) (string, error) {
	c, err := g.clientFor(s.Host)
	if err != nil {
		return "", err
	}
	cwd := s.CWD
	if st, err := c.Status(s.Name); err == nil && st.CWD != "" {
		cwd = st.CWD
	}
	var same []sessionInfo
	for _, o := range others {
		if o.Host == s.Host {
			same = append(same, o)
		}
	}
	return newShellSession(c, same, cwd)
}

// moveFocus gives the keyboard to the pane next to the focused one.
func (g *guiApp) moveFocus(dx, dy int) {
	cur := g.pane(g.selected)
	if cur == nil || g.zoomed {
		return
	}
	rects := map[sessionRef]image.Rectangle{}
	for _, name := range paneNames(g.currentLayout()) {
		if gp := g.pane(name); gp != nil {
			rects[name] = gp.rect
		}
	}
	if next := nearestPane(cur.rect, rects, dx, dy); next.Name != "" {
		g.focusPane(next)
	}
}

// focusPane gives the keyboard to the pane of a session in the layout shown.
func (g *guiApp) focusPane(name sessionRef) {
	old := g.focusedView()
	if name != g.selected {
		g.selectSession(name)
	}
	g.focus = focusMain
	g.tellFocus(old)
}

// closePane ends the session in a pane. A shell at its prompt goes at once;
// anything else asks first.
func (g *guiApp) closePane(s sessionInfo) {
	if s.agent() == noAgent && s.Activity != agentWorking {
		g.forgetPane(s.ref())
		go func() {
			c, err := g.clientFor(s.Host)
			if err == nil {
				err = c.killIdentity(s)
			}
			g.onUI(func() {
				if err != nil {
					g.say("Stop %s: %v", displayName(s), err)
				}
				g.refreshAsync()
			})
		}()
		return
	}
	g.openStop(s)
}

// forgetPane takes a session that is going away out of its layout, giving the
// keyboard to another pane in the same split or the next session on the same host.
func (g *guiApp) forgetPane(name sessionRef) {
	if g.selected == name {
		g.selectReplacement(name, nil)
	}
	g.dropFromLayouts(name)
	g.dropPane(name)
}

// selectReplacement moves selection off gone: first to another live pane in
// the same split, otherwise to the immediate next session on the same host
// (or previous if gone was last on that host).
func (g *guiApp) selectReplacement(gone sessionRef, live map[sessionRef]bool) {
	sessions := g.allSessions()
	isAlive := func(ref sessionRef) bool {
		if ref == gone {
			return false
		}
		if live != nil {
			return live[ref] || g.starting(ref)
		}
		return g.starting(ref) || slices.ContainsFunc(sessions, func(s sessionInfo) bool { return s.ref() == ref })
	}
	if l := g.layouts.of(gone); l != nil {
		for _, other := range paneNames(l) {
			if isAlive(other) {
				g.selectSession(other)
				return
			}
		}
	}
	// Collect same-host sessions in sidebar order, keeping track of gone's index.
	var sameHost []sessionRef
	goneIdx := -1
	for _, s := range sessions {
		if s.Host != gone.Host {
			continue
		}
		ref := s.ref()
		if ref == gone {
			goneIdx = len(sameHost)
			continue
		}
		if isAlive(ref) {
			sameHost = append(sameHost, ref)
		}
	}
	if len(sameHost) > 0 {
		idx := goneIdx
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sameHost) {
			idx = len(sameHost) - 1
		}
		g.selectSession(sameHost[idx])
		return
	}
	// No sessions left on the same host; fall back to any remaining live session.
	for _, s := range sessions {
		if ref := s.ref(); isAlive(ref) {
			g.selectSession(ref)
			return
		}
	}
}

// paneFor is the attached pane of a session, attached on demand.
func (g *guiApp) paneFor(s sessionInfo, cols, rows int) *guiPane {
	ref := s.ref()
	switch st := g.panes[ref].(type) {
	case *guiPane:
		if st.p.identity == sessionIdentity(s) && g.keepPane(st, s) {
			return st
		}
		g.dropPane(ref)
	case *paneFailed:
		if time.Since(st.at) < 2*time.Second {
			return nil
		}
	case *paneAttaching:
		return nil
	case *paneStarting, nil:
	}
	c, err := g.clientFor(s.Host)
	if err != nil {
		return g.attached(s, nil, err)
	}
	// The attach takes a round trip, over the network or to a busy (or
	// restarting) server here: it runs aside, and the pane fills in when
	// it is done, so the window never waits.
	g.panes[ref] = &paneAttaching{}
	go func() {
		p, err := startEmbedded(c, s.Name, cols, rows, g.dirty)
		g.onUI(func() {
			if _, still := g.panes[ref].(*paneAttaching); !still { // dropped meanwhile
				if p != nil {
					p.close()
				}
				return
			}
			g.attached(s, p, err)
		})
	}()
	return nil
}

// keepPane is whether an attached pane still shows its session. When the
// session ended (exit, or stopped elsewhere) its host closes the stream only
// after removing it, so the list is asked again now, and the pane goes with
// it: attaching again would only find it gone. A stream that ended for
// another reason is attached again once the list still shows the session.
func (g *guiApp) keepPane(gp *guiPane, s sessionInfo) bool {
	p := gp.p
	if p.done.Load() && s.Host == "" {
		if gp.endedAt.IsZero() {
			gp.endedAt = time.Now()
			g.refreshAsync()
		}
		if time.Since(gp.endedAt) < 2*time.Second {
			return true
		}
	}
	return !p.done.Load() || time.Since(p.started) < paneRestartHold || !g.linkUp(s.Host)
}

// attached adopts a pane just attached, or reports why it could not be.
func (g *guiApp) attached(s sessionInfo, p *embedded, err error) *guiPane {
	ref := s.ref()
	if err != nil {
		g.panes[ref] = &paneFailed{time.Now()}
		if s.Host == "" && errors.Is(err, errNoSession) {
			g.refreshAsync() // it has just ended: nothing to say
			return nil
		}
		g.sayAction(&toastAction{"Retry", func() {
			if _, failed := g.panes[ref].(*paneFailed); failed {
				delete(g.panes, ref)
			}
		}}, "Attach %s: %v", s.Name, err)
		return nil
	}
	g.dropPane(ref)
	p.identity = sessionIdentity(s)
	if s.agent() == noAgent {
		p.setWorkingDirectory(s.CWD)
	}
	return g.adoptPane(ref, p)
}

// adoptPane shows an attached session in a pane of its own.
func (g *guiApp) adoptPane(name sessionRef, p *embedded) *guiPane {
	v := newTermView(&g.th, g.fb, &g.contrast)
	v.onPress = func() { g.focusPane(name) }
	v.onLink = func(tok string) bool { return g.openTerminalLink(name, tok) }
	v.showTarget = g.linkTargetLabel
	v.onPasteError = func(err error) { g.say("Paste failed: %v", err) }
	v.readClipboard, v.writeClipboard = g.systemPaste, g.copySelection
	v.agentInFront = func() bool {
		all := g.allSessions()
		i := slices.IndexFunc(all, func(s sessionInfo) bool { return s.ref() == name })
		return i >= 0 && all[i].agent() != noAgent
	}
	v.onInputError = func(err error) { g.say("%s: %v", name.Name, err) }
	v.linkKey = func() bool { return g.lastMods&(key.ModCtrl|key.ModCommand) != 0 }
	v.attach(p)
	gp := &guiPane{p: p, view: v}
	g.panes[name] = gp
	return gp
}

// dropPane lets a session's pane go, whatever state it is in.
func (g *guiApp) dropPane(name sessionRef) {
	gp := g.pane(name)
	delete(g.panes, name)
	if gp != nil {
		gp.view.detach()
		gp.p.close()
	}
}

// focusedPane is the attached pane of the selected session.
func (g *guiApp) focusedPane() *guiPane { return g.pane(g.selected) }

// layoutPanes draws the layout shown into body.
func (g *guiApp) layoutPanes(gtx layout.Context, body image.Rectangle) {
	for name, st := range g.panes {
		if gp, ok := st.(*guiPane); ok {
			gp.seen = false
			if gp.p.inputRejected.Swap(false) {
				g.say("%s: %v", name.Name, errInputRejected)
			}
			if gp.p.pasteInterrupted.Swap(false) {
				g.say("%s: %v", name.Name, errPasteInterrupted)
			}
		}
	}
	// No room (no session shown): no pane is laid out. A leaf laid out in an
	// empty rectangle would get a few pixels (image.Rect puts the padding
	// the right way round) and shrink its terminal to match.
	root := g.currentLayout()
	if body.Empty() {
		root = nil
	}
	switch root := root.(type) {
	case *paneSplit:
		if !g.zoomed {
			// Split panes are cards on the sidebar's ground, a gap apart.
			paint.FillShape(gtx.Ops, g.th.Sidebar, clip.Rect(body).Op())
			gap := gtx.Dp(paneGap)
			g.layoutNode(gtx, root, image.Rect(body.Min.X+gap, body.Min.Y+gap, body.Max.X-gap, body.Max.Y-gap))
			g.drawPaneDropOverlay(gtx)
			break
		}
		g.layoutLeaf(gtx, g.selected, body, false)
	case *paneLeaf:
		g.layoutLeaf(gtx, g.selected, body, false)
	case nil:
	}
	g.keepHiddenPanes(gtx)
}

func (g *guiApp) keepHiddenPanes(gtx layout.Context) {
	now := gtx.Now
	var hidden []sessionRef
	for name, st := range g.panes {
		gp, ok := st.(*guiPane)
		if !ok {
			continue
		}
		if gp.seen {
			gp.hiddenSince = time.Time{}
			continue
		}
		if gp.hiddenSince.IsZero() {
			gp.hiddenSince = now
		}
		detachAt := gp.hiddenSince.Add(hiddenPaneKeep)
		if !now.Before(detachAt) {
			g.dropPane(name)
			continue
		}
		hidden = append(hidden, name)
		gtx.Execute(op.InvalidateCmd{At: detachAt})
		if gp.view.lines != nil || gp.view.prevLines != nil {
			releaseAt := gp.hiddenSince.Add(hiddenRowCacheKeep)
			if now.Before(releaseAt) {
				gtx.Execute(op.InvalidateCmd{At: releaseAt})
			} else {
				gp.view.releaseRows()
			}
		}
	}
	if len(hidden) > maxHiddenPanes {
		slices.SortFunc(hidden, func(a, b sessionRef) int { return g.pane(a).hiddenSince.Compare(g.pane(b).hiddenSince) })
		for _, name := range hidden[:len(hidden)-maxHiddenPanes] {
			g.dropPane(name)
		}
	}
}

func (g *guiApp) layoutNode(gtx layout.Context, n paneNode, r image.Rectangle) {
	sp, ok := n.(*paneSplit)
	if !ok {
		g.layoutLeaf(gtx, paneNames(n)[0], r, true)
		return
	}
	d := g.dividers[sp]
	if d == nil {
		d = &divider{}
		g.dividers[sp] = d
	}
	d.rect = r
	line := gtx.Dp(paneGap)
	g.dragDivider(gtx, sp, d)
	ratio := min(max(sp.ratio, 0.1), 0.9)
	var a, b, div image.Rectangle
	cursor := pointer.CursorColResize
	if sp.dir == splitRight {
		x := r.Min.X + int(float32(r.Dx())*ratio)
		a, div, b = image.Rect(r.Min.X, r.Min.Y, x, r.Max.Y), image.Rect(x, r.Min.Y, x+line, r.Max.Y), image.Rect(x+line, r.Min.Y, r.Max.X, r.Max.Y)
	} else {
		y := r.Min.Y + int(float32(r.Dy())*ratio)
		a, div, b = image.Rect(r.Min.X, r.Min.Y, r.Max.X, y), image.Rect(r.Min.X, y, r.Max.X, y+line), image.Rect(r.Min.X, y+line, r.Max.X, r.Max.Y)
		cursor = pointer.CursorRowResize
	}
	g.layoutNode(gtx, sp.a, a)
	g.layoutNode(gtx, sp.b, b)
	if d.hover {
		// A grip in the middle of the gap, while the pointer is on it.
		c, l, w := div.Min.Add(div.Size().Div(2)), gtx.Dp(36), max(2, gtx.Dp(3))
		grip := image.Rect(c.X-w/2, c.Y-l/2, c.X-w/2+w, c.Y-l/2+l)
		if sp.dir == splitDown {
			grip = image.Rect(c.X-l/2, c.Y-w/2, c.X-l/2+l, c.Y-w/2+w)
		}
		paint.FillShape(gtx.Ops, g.th.TextFaint, clip.UniformRRect(grip, w/2).Op(gtx.Ops))
	}
	edgeHandle(gtx, div, d, cursor)
}

// dragDivider moves a split's divider with the pointer.
func (g *guiApp) dragDivider(gtx layout.Context, sp *paneSplit, d *divider) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: d, Kinds: pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel | pointer.Enter | pointer.Leave})
		if !ok {
			return
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		r := d.rect
		switch pe.Kind {
		case pointer.Enter, pointer.Press:
			d.hover, d.drag = true, d.drag || pe.Kind == pointer.Press
		case pointer.Leave:
			d.hover = d.drag
		case pointer.Drag:
			d.hover = true
			if sp.dir == splitRight && r.Dx() > 0 {
				sp.ratio = (pe.Position.X - float32(r.Min.X)) / float32(r.Dx())
			} else if r.Dy() > 0 {
				sp.ratio = (pe.Position.Y - float32(r.Min.Y)) / float32(r.Dy())
			}
			sp.ratio = min(max(sp.ratio, 0.1), 0.9)
		case pointer.Release, pointer.Cancel:
			d.hover, d.drag = false, false
			g.saveLayouts()
		case pointer.Move, pointer.Scroll:
		}
		gtx.Execute(op.InvalidateCmd{})
	}
}

// paneGap is the room between split panes, and around them.
const paneGap = 2

// layoutLeaf draws one pane. Among split panes it is a card with a header:
// the session's state, name and what it is doing, and its buttons; the card
// with the keyboard has an accent outline.
func (g *guiApp) layoutLeaf(gtx layout.Context, name sessionRef, r image.Rectangle, multi bool) {
	all := g.allSessions()
	i := slices.IndexFunc(all, func(o sessionInfo) bool { return o.ref() == name })
	pad, full := gtx.Dp(g.th.TermPad), r
	focused := name == g.selected
	if multi {
		g.mu.Lock()
		windowFocused := g.windowFocused
		g.mu.Unlock()
		keys := focused && windowFocused && g.dlg() == nil && g.focus == focusMain && g.shownPreview() == nil
		radius, cardR := gtx.Dp(radSm), r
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
	if i < 0 {
		if g.starting(name) {
			g.drawText(gtx, image.Pt(inner.Min.X, inner.Min.Y), g.th.SmallSize, font.Normal, g.th.TextFaint, "Starting…", inner.Dx())
		}
		return
	}
	if inner.Dx() <= 10 || inner.Dy() <= 10 {
		if gp := g.pane(name); gp != nil {
			gp.seen = true // too small this frame; keep it attached
		}
		return
	}
	tf := g.sharedTermFont(float64(gtx.Metric.PxPerSp * g.fontSize()))
	cols, rows := g.measureView(name, tf).gridSize(inner.Size())
	gp := g.paneFor(all[i], cols, rows)
	if gp == nil {
		return
	}
	gp.seen, gp.rect = true, full
	gp.view.noSmooth = g.settings.NoSmoothScroll
	if on := !g.settings.NoLigatures; on != gp.view.ligatures {
		gp.view.ligatures, gp.view.full = on, true
	}
	gp.view.scrollSpeed = g.settings.GUIScrollSpeed
	gp.view.setFont(tf)
	cols, rows = gp.view.gridSize(inner.Size())
	if gp.p.em.Width() != cols || gp.p.em.Height() != rows {
		gp.p.resize(cols, rows)
	}
	keys := focused && g.focus == focusMain && g.shownPreview() == nil
	g.drawView(gtx, gp.view, inner, keys && (gp.view.find == nil || !gp.view.find.typing))
	g.layoutFind(gtx, name, gp.view, full, inner.Min, keys)
	if multi {
		g.layoutPaneGrip(gtx, name, gp, full)
	}
}

// layoutPaneGrip draws a subtle top-center drag handle on a split pane so the
// user can drag it onto another pane's left, right, top, bottom, or center (swap).
func (g *guiApp) layoutPaneGrip(gtx layout.Context, name sessionRef, gp *guiPane, cardR image.Rectangle) {
	w := min(gtx.Dp(56), max(gtx.Dp(20), cardR.Dx()/3))
	h := max(gtx.Dp(10), 10)
	cx := cardR.Min.X + cardR.Dx()/2
	handle := image.Rect(cx-w/2, cardR.Min.Y, cx+w/2, min(cardR.Max.Y, cardR.Min.Y+h))

	for {
		ev, ok := gtx.Event(pointer.Filter{
			Target: &gp.gripHover,
			Kinds:  pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel | pointer.Enter | pointer.Leave,
		})
		if !ok {
			break
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		switch pe.Kind {
		case pointer.Enter:
			gp.gripHover = true
		case pointer.Leave:
			if !g.paneDrag.active || g.paneDrag.src != name {
				gp.gripHover = false
			}
		case pointer.Press:
			gp.gripHover = true
			g.paneDrag = paneDragState{
				active: true,
				src:    name,
				pos:    pe.Position.Round(),
			}
		case pointer.Drag:
			if g.paneDrag.active && g.paneDrag.src == name {
				g.paneDrag.pos = pe.Position.Round()
				g.paneDrag.target, g.paneDrag.zone = g.paneDropTarget(name, g.paneDrag.pos)
			}
		case pointer.Release:
			if g.paneDrag.active && g.paneDrag.src == name {
				target, zone := g.paneDrag.target, g.paneDrag.zone
				g.paneDrag = paneDragState{}
				gp.gripHover = false
				if target.Name != "" && zone != dropNone {
					g.movePane(name, target, zone)
				}
			}
		case pointer.Cancel:
			if g.paneDrag.active && g.paneDrag.src == name {
				g.paneDrag = paneDragState{}
				gp.gripHover = false
			}
		case pointer.Move, pointer.Scroll:
		}
		gtx.Execute(op.InvalidateCmd{})
	}

	dragging := g.paneDrag.active && g.paneDrag.src == name
	pillW := gtx.Dp(28)
	pillH := max(2, gtx.Dp(3))
	pillCol := g.th.Divider
	if gp.gripHover || dragging {
		pillW = gtx.Dp(40)
		pillCol = g.th.Accent
	}
	pill := image.Rect(cx-pillW/2, cardR.Min.Y+gtx.Dp(3), cx+pillW/2, cardR.Min.Y+gtx.Dp(3)+pillH)
	paint.FillShape(gtx.Ops, pillCol, clip.UniformRRect(pill, pillH/2).Op(gtx.Ops))

	cursor := pointer.CursorGrab
	if dragging {
		cursor = pointer.CursorGrabbing
	}
	edgeHandle(gtx, handle, &gp.gripHover, cursor)
}

func (g *guiApp) paneDropTarget(src sessionRef, pos image.Point) (sessionRef, dropZone) {
	root := g.currentLayout()
	if root == nil {
		return sessionRef{}, dropNone
	}
	for ref := range paneLeaves(root) {
		if ref == src {
			continue
		}
		gp := g.pane(ref)
		if gp == nil || gp.rect.Empty() {
			continue
		}
		if pos.In(gp.rect) {
			return ref, dropZoneFor(gp.rect, pos)
		}
	}
	return sessionRef{}, dropNone
}

func dropZoneFor(r image.Rectangle, p image.Point) dropZone {
	w, h := float32(r.Dx()), float32(r.Dy())
	if w <= 0 || h <= 0 {
		return dropNone
	}
	rx := float32(p.X-r.Min.X) / w
	ry := float32(p.Y-r.Min.Y) / h
	const edge = 0.28
	dLeft, dRight := rx, 1-rx
	dTop, dBottom := ry, 1-ry
	minD := min(min(dLeft, dRight), min(dTop, dBottom))
	if minD > edge {
		return dropSwap
	}
	switch minD {
	case dTop:
		return dropTop
	case dBottom:
		return dropBottom
	case dLeft:
		return dropLeft
	default:
		return dropRight
	}
}

func dropZoneRect(r image.Rectangle, zone dropZone) image.Rectangle {
	midX := r.Min.X + r.Dx()/2
	midY := r.Min.Y + r.Dy()/2
	switch zone {
	case dropLeft:
		return image.Rect(r.Min.X, r.Min.Y, midX, r.Max.Y)
	case dropRight:
		return image.Rect(midX, r.Min.Y, r.Max.X, r.Max.Y)
	case dropTop:
		return image.Rect(r.Min.X, r.Min.Y, r.Max.X, midY)
	case dropBottom:
		return image.Rect(r.Min.X, midY, r.Max.X, r.Max.Y)
	case dropSwap:
		return r
	default:
		return image.Rectangle{}
	}
}

func (g *guiApp) drawPaneDropOverlay(gtx layout.Context) {
	if !g.paneDrag.active || g.paneDrag.target.Name == "" || g.paneDrag.zone == dropNone {
		return
	}
	gp := g.pane(g.paneDrag.target)
	if gp == nil || !gp.seen {
		return
	}
	r := dropZoneRect(gp.rect, g.paneDrag.zone)
	if r.Empty() {
		return
	}
	radius := gtx.Dp(radSm)
	fill := color.NRGBA{R: g.th.Accent.R, G: g.th.Accent.G, B: g.th.Accent.B, A: 48}
	paint.FillShape(gtx.Ops, fill, clip.UniformRRect(r, radius).Op(gtx.Ops))
	bw := float32(max(2, gtx.Dp(2)))
	paint.FillShape(gtx.Ops, g.th.Accent, clip.Stroke{Path: clip.UniformRRect(r, radius).Path(gtx.Ops), Width: bw}.Op())
}

// measureView is the view that measures a session's grid in font tf: its
// own, or a probe while it has none yet.
func (g *guiApp) measureView(name sessionRef, tf *termFont) *termView {
	v := g.probe
	if gp := g.pane(name); gp != nil {
		v = gp.view
	} else if v == nil {
		v = newTermView(&g.th, g.fb, &g.contrast)
		g.probe = v
	}
	v.setFont(tf)
	return v
}

// prunePanes drops what is kept for sessions that ended: their failures,
// this machine's panes, and their places in the layouts. Sessions on a
// machine that is not connected now are kept: they come back with it.
func (g *guiApp) prunePanes(live map[sessionRef]bool) {
	for name, st := range g.panes {
		switch st := st.(type) {
		case *paneStarting:
			if live[name] || time.Since(st.at) > 15*time.Second {
				delete(g.panes, name)
			}
		case *paneFailed:
			if !live[name] {
				delete(g.panes, name)
			}
		case *guiPane:
			if !live[name] && name.Host == "" {
				g.dropPane(name) // a session of this machine that ended: nothing to go back to
			}
		case *paneAttaching:
		}
	}
	g.pruneLayouts(live)
}

// pruneLayouts takes the sessions that ended out of the layouts, except
// those that can be restored: a split comes back with them. While it is not
// known which can, on a machine, its sessions are kept.
func (g *guiApp) pruneLayouts(live map[sessionRef]bool) {
	g.mu.Lock()
	restorable, known := g.restorable, g.restorableOn
	g.mu.Unlock()
	var drop []sessionRef
	for _, l := range g.layouts {
		for name := range paneLeaves(l) {
			if !live[name] && !g.starting(name) && known[name.Host] && !restorable[name] {
				drop = append(drop, name)
			}
		}
	}
	for _, name := range drop {
		g.forgetPane(name)
	}
}
