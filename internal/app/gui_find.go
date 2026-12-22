//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	gh "go.mitchellh.com/libghostty"
)

// Finding text in a terminal: its screen and the history above it. The
// emulator does the searching, a piece at a time.

// findBudget is how long one frame may search. A long history takes several
// frames, and the count grows meanwhile.
const findBudget = 4 * time.Millisecond

// termFind is the search of one pane, there while its bar is.
type termFind struct {
	field  textField
	typing bool // the keyboard is the bar's, not the program's
	bar    bool // pointer events over the bar
	low    bool // the bar is at the bottom, off a match at the top

	search *gh.Search
	needle string // what search looks for
	jump   bool   // go to the newest match once there is one
	more   bool   // not all is searched yet
	count  int
	at     int // the match gone to, 0 for the newest, -1 for none

	hits []termHit // in the rows drawn last
}

// termHit is a match in the rows of the view: from its first cell to its
// last, which may be rows below when the line wraps.
type termHit struct {
	from, to image.Point
	current  bool
}

// startFind opens the bar, with a selection of one line as the query.
func (v *termView) startFind() {
	if v.find == nil {
		v.find = &termFind{at: -1}
	}
	f := v.find
	f.typing = true
	if s := v.selectionText(); s != "" && len(s) < 200 && !containsLineBreak(s) && s != f.needle {
		f.field.set(s)
	}
	f.field.cursor = len(f.field.buf)
}

func containsLineBreak(s string) bool {
	for _, r := range s {
		if r == '\n' || r == '\r' {
			return true
		}
	}
	return false
}

// closeFind puts the bar away; the view stays where it is.
func (v *termView) closeFind() {
	v.dropSearch()
	v.find = nil
}

// dropSearch lets go of the emulator's search; the query stays, and is looked
// for again in what is attached next.
func (v *termView) dropSearch() {
	f := v.find
	if f == nil {
		return
	}
	if s := f.search; s != nil {
		if v.pane == nil {
			s.Close()
		} else {
			v.pane.em.mu.Lock() // the terminal may be closed already
			s.Close()
			v.pane.em.mu.Unlock()
		}
	}
	f.search, f.needle, f.hits, f.count, f.at, f.more = nil, "", nil, 0, -1, false
}

// updateFind goes on searching, before the screen is read. The caller has the
// terminal.
func (v *termView) updateFind(t *gh.Terminal) {
	f := v.find
	if f == nil {
		return
	}
	if f.search == nil {
		if len(f.field.buf) == 0 {
			return
		}
		s, err := gh.NewSearch(t)
		if err != nil {
			return
		}
		_ = s.SetScrollPolicy(gh.SearchScrollPolicyNever) // showMatch does it
		f.search = s
	}
	if q := f.field.String(); q != f.needle {
		if f.search.SetNeedle([]byte(q)) != nil {
			return
		}
		f.needle, f.jump = q, q != ""
	}
	f.count, f.at, f.more = 0, -1, false
	if f.needle == "" {
		return
	}
	f.more = true
	for start := time.Now(); f.more && time.Since(start) < findBudget; {
		if f.search.Feed() != nil {
			break
		}
		st, err := f.search.Tick()
		for err == nil && st == gh.SearchStatusRunning && time.Since(start) < findBudget {
			st, err = f.search.Tick()
		}
		if err != nil {
			f.more = false
			break
		}
		f.more = st != gh.SearchStatusComplete
	}
	if n, _ := f.search.MatchCount(); n > 0 && f.jump {
		f.jump = false
		if f.search.SelectNext() == nil {
			v.showMatch(t)
		}
	}
	n, _ := f.search.MatchCount()
	f.count = int(n)
	if i, _ := f.search.SelectedIndex(); i != nil {
		f.at = int(*i)
	}
}

// stepFind goes to the next match up the history, or down it.
func (v *termView) stepFind(up bool) {
	f := v.find
	if f == nil || f.search == nil || f.needle == "" {
		return
	}
	v.withTerminal(func(t *gh.Terminal) {
		step := f.search.SelectPrevious
		if up {
			step = f.search.SelectNext
		}
		if step() == nil {
			f.jump = false
			v.showMatch(t)
		}
	})
}

// showMatch scrolls to the match gone to, unless it is in plain sight: not at
// the very top, where the bar is.
func (v *termView) showMatch(t *gh.Terminal) {
	m, err := v.find.search.SelectedMatch()
	if err != nil || m == nil {
		return
	}
	p, err := t.PointFromGridRef(&m.Start, gh.PointTagScreen)
	sb, serr := t.Scrollbar()
	if err != nil || serr != nil {
		return
	}
	v.sub, v.pending = 0, 0
	row, top, rows := int(p.Y), int(sb.Offset), int(sb.Len)
	if margin := min(3, rows/4); row < top+margin && top > 0 || row >= top+rows {
		t.ScrollViewportRow(uint(max(0, min(row-rows/2, int(sb.Total)-rows))))
		v.lastScroll = time.Now()
	}
}

// readHits works out where the matches are in the rows about to be drawn.
// The caller has the terminal, and has just read the screen from it.
func (v *termView) readHits(t *gh.Terminal) {
	f := v.find
	if f == nil {
		return
	}
	f.hits = f.hits[:0]
	if f.search == nil || f.needle == "" {
		return
	}
	sb, err := t.Scrollbar()
	if err != nil {
		return
	}
	place := func(r *gh.GridRef) (image.Point, bool) {
		p, err := t.PointFromGridRef(r, gh.PointTagScreen)
		return image.Pt(int(p.X), int(p.Y)-int(sb.Offset)), err == nil
	}
	var cur image.Point
	chosen := false
	if m, _ := f.search.SelectedMatch(); m != nil {
		cur, chosen = place(&m.Start)
	}
	matches, _ := f.search.ViewportMatches()
	for i := range matches {
		from, ok1 := place(&matches[i].Start)
		to, ok2 := place(&matches[i].End)
		if ok1 && ok2 && to.Y >= -1 && from.Y < int(sb.Len) {
			f.hits = append(f.hits, termHit{from, to, chosen && from == cur})
		}
	}
}

// drawHits marks the matches over the rows.
func (v *termView) drawHits(gtx layout.Context, cw, ch, sub int) {
	if v.find == nil {
		return
	}
	for _, h := range v.find.hits {
		c := v.th.Match
		if h.current {
			c = v.th.MatchCurrent
		}
		for y := h.from.Y; y <= h.to.Y; y++ {
			lo, hi := 0, v.cols
			if y == h.from.Y {
				lo = h.from.X
			}
			if y == h.to.Y {
				hi = h.to.X + 1
			}
			r := image.Rect(lo*cw, y*ch+sub, hi*cw, (y+1)*ch+sub)
			paint.FillShape(gtx.Ops, c, clip.Rect(r).Op())
			if h.current {
				edge := color.NRGBA{R: c.R, G: c.G, B: c.B, A: 255}
				w := float32(max(1, gtx.Dp(1)))
				paint.FillShape(gtx.Ops, edge, clip.Stroke{Path: clip.Rect(r).Path(), Width: w}.Op())
			}
		}
	}
}

// findView is the view whose find bar has the keyboard, nil when none.
func (g *guiApp) findView() *termView {
	if v := g.focusedView(); v != nil && v.find != nil && v.find.typing {
		return v
	}
	return nil
}

// findKey is a key pressed in the find bar.
func (v *termView) findKey(gtx layout.Context, ev key.Event) {
	defer gtx.Execute(op.InvalidateCmd{})
	shift := ev.Modifiers.Contain(key.ModShift)
	switch {
	case ev.Name == key.NameEscape:
		v.closeFind()
	case isEnter(ev), ev.Name == key.NameF3:
		v.stepFind(!shift)
	case ev.Name == key.NameUpArrow, ev.Name == key.NameDownArrow:
		v.stepFind(ev.Name == key.NameUpArrow)
	case ev.Name == key.NamePageUp:
		v.scrollPage(-1)
	case ev.Name == key.NamePageDown:
		v.scrollPage(1)
	default:
		v.find.field.key(ev)
	}
}

// hides is whether a bar at r covers the match gone to, in a view drawn at
// origin.
func (v *termView) hides(r image.Rectangle, origin image.Point) bool {
	cw, ch, sub := v.font.cellW, v.font.cellH, v.subPx()
	for _, h := range v.find.hits {
		if !h.current {
			continue
		}
		m := image.Rect(h.from.X*cw, h.from.Y*ch+sub, (h.to.X+1)*cw, (h.to.Y+1)*ch+sub)
		if h.to.Y > h.from.Y { // over the end of a row
			m.Min.X, m.Max.X = 0, v.cols*cw
		}
		return m.Add(origin).Overlaps(r)
	}
	return false
}

// layoutFind draws the find bar in the top right corner of a pane's area, or
// the bottom one. origin is where the pane's rows start.
func (g *guiApp) layoutFind(gtx layout.Context, name sessionRef, v *termView, area image.Rectangle, origin image.Point, keys bool) {
	f := v.find
	if f == nil {
		return
	}
	h, gap := gtx.Dp(36), gtx.Dp(8)
	right := area.Max.X - gtx.Dp(14) // clear of the scrollbar
	r := image.Rect(max(area.Min.X, right-gtx.Dp(340)), area.Min.Y+gap, right, area.Min.Y+gap+h)
	if r.Dx() < gtx.Dp(110) || r.Max.Y > area.Max.Y {
		return
	}
	low := r.Add(image.Pt(0, area.Max.Y-gap-r.Max.Y))
	at, other := r, low
	if f.low {
		at, other = low, r
	}
	// It moves only when it has to: the buttons stay under the pointer.
	if v.hides(at, origin) && !v.hides(other, origin) {
		f.low, at = !f.low, other
	}
	r = at
	// What is under the bar gets none of its presses.
	ground := clip.Rect(r).Push(gtx.Ops)
	event.Op(gtx.Ops, &f.bar)
	pointer.CursorDefault.Add(gtx.Ops)
	ground.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &f.bar, Kinds: pointer.Press})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Kind == pointer.Press {
			g.focusPane(name)
			f.typing = true
		}
	}
	border := g.th.Border
	if keys && f.typing {
		border = g.th.Accent
	}
	g.surface(gtx, r, radMd, g.th.Surface, border)

	cy, b := (r.Min.Y+r.Max.Y)/2, gtx.Dp(26)
	x := r.Max.X - gtx.Dp(5)
	btn := func(what, tip string, ic iconID) bool {
		br := image.Rect(x-b, cy-b/2, x, cy+b/2)
		x -= b
		return g.iconButton(gtx, clickID{name: "find-" + what, ref: name}, br, tip, false, iconSmall(ic))
	}
	if btn("close", "Close  Esc", icX) {
		v.closeFind()
		gtx.Execute(op.InvalidateCmd{})
		return
	}
	if r.Dx() > gtx.Dp(200) {
		if btn("down", "Newer  Shift+Enter", icChevronDown) {
			v.stepFind(false)
			gtx.Execute(op.InvalidateCmd{})
		}
		if btn("up", "Older  Enter", icChevronUp) {
			v.stepFind(true)
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	x -= gtx.Dp(6)
	if s, none := f.status(); s != "" {
		col := g.th.TextDim
		if none {
			col = g.th.Danger
		}
		x -= g.drawTextRightMid(gtx, image.Pt(x, cy), g.th.TinySize, col, s) + gtx.Dp(8)
	}
	if g.fieldText(gtx, &f.field, image.Rect(r.Min.X+gtx.Dp(12), r.Min.Y, max(r.Min.X+gtx.Dp(12), x), r.Max.Y), g.th.SmallSize, "Find", keys && f.typing) {
		g.focusPane(name)
		f.typing = true
		gtx.Execute(op.InvalidateCmd{})
	}
	if f.more || f.field.String() != f.needle {
		gtx.Execute(op.InvalidateCmd{})
	}
}

// status is the count beside the query, and whether it says there is none.
func (f *termFind) status() (s string, none bool) {
	switch {
	case f.needle == "":
		return "", false
	case f.count == 0 && f.more:
		return "…", false
	case f.count == 0:
		return "None", true
	}
	total := fmt.Sprint(f.count)
	if f.more {
		total += "+"
	}
	if f.at < 0 {
		return total, false
	}
	return fmt.Sprintf("%d / %s", f.at+1, total), false
}
