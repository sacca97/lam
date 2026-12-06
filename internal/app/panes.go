package app

import "image"

// Every pane is a terminal, and every terminal is a session. A layout splits
// the window's main area into panes, right or down, as deep as wanted. The
// window keeps its layouts in the settings.

type splitDir uint8

const (
	splitRight splitDir = iota + 1 // side by side
	splitDown                      // one above the other
)

// paneNode is a layout: a leaf shows its session; a split shows A and B,
// A taking Ratio of the room.
type paneNode struct {
	sessionRef
	Dir   splitDir  `json:"dir,omitempty"`
	Ratio float32   `json:"ratio,omitempty"`
	A     *paneNode `json:"a,omitempty"`
	B     *paneNode `json:"b,omitempty"`

	rect  image.Rectangle // laid out last frame, in main-area coordinates
	tag   bool            // the divider, for dragging
	hover bool            // the pointer is over the divider, or drags it
	drag  bool            // the divider is being dragged
}

func (n *paneNode) leaf() bool { return n.A == nil || n.B == nil }

// names are the sessions of the layout, in reading order.
func (n *paneNode) names() []sessionRef {
	if n == nil {
		return nil
	}
	if n.leaf() {
		return []sessionRef{n.sessionRef}
	}
	return append(n.A.names(), n.B.names()...)
}

func (n *paneNode) find(name sessionRef) *paneNode {
	if n == nil {
		return nil
	}
	if n.leaf() {
		if n.sessionRef == name {
			return n
		}
		return nil
	}
	if f := n.A.find(name); f != nil {
		return f
	}
	return n.B.find(name)
}

// splitAt puts name next to the leaf at, which keeps its place.
func (n *paneNode) splitAt(at, name sessionRef, dir splitDir) {
	if leaf := n.find(at); leaf != nil {
		*leaf = paneNode{Dir: dir, Ratio: 0.5, A: &paneNode{sessionRef: at}, B: &paneNode{sessionRef: name}}
	}
}

// without is the layout with the leaves keep rejects taken out; its sibling
// takes a removed leaf's place. Nil when nothing is left.
func (n *paneNode) without(drop func(sessionRef) bool) *paneNode {
	if n == nil {
		return nil
	}
	if n.leaf() {
		if drop(n.sessionRef) {
			return nil
		}
		return n
	}
	n.A, n.B = n.A.without(drop), n.B.without(drop)
	switch {
	case n.A == nil:
		return n.B
	case n.B == nil:
		return n.A
	}
	return n
}

func (n *paneNode) renamed(old, name sessionRef) {
	if leaf := n.find(old); leaf != nil {
		leaf.sessionRef = name
	}
}

// paneLayouts are the splits kept between runs. A session is in one layout
// at most; a layout of one pane is not kept, since a session alone needs none.
type paneLayouts []*paneNode

// of is the layout a session is in, or nil.
func (ls paneLayouts) of(name sessionRef) *paneNode {
	for _, l := range ls {
		if l.find(name) != nil {
			return l
		}
	}
	return nil
}

// place puts name next to at, taking it out of any layout it was in.
func (ls *paneLayouts) place(at, name sessionRef, dir splitDir) {
	if at.Name == "" || name.Name == "" || at == name {
		return
	}
	ls.drop(name)
	if l := ls.of(at); l != nil {
		l.splitAt(at, name, dir)
		return
	}
	root := &paneNode{sessionRef: at}
	root.splitAt(at, name, dir)
	*ls = append(*ls, root)
}

// drop takes sessions out of their layouts and reports whether any was in one.
func (ls *paneLayouts) drop(names ...sessionRef) bool {
	gone := func(n sessionRef) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	out := (*ls)[:0]
	changed := false
	for _, l := range *ls {
		before := len(l.names())
		l = l.without(gone)
		if l == nil || len(l.names()) != before {
			changed = true
		}
		if l != nil && !l.leaf() {
			out = append(out, l)
		}
	}
	*ls = out
	return changed
}

func (ls paneLayouts) rename(old, name sessionRef) {
	for _, l := range ls {
		l.renamed(old, name)
	}
}

// loadLayouts keeps the saved layouts that still split something.
func loadLayouts(saved []*paneNode) paneLayouts {
	var out paneLayouts
	for _, l := range saved {
		if l != nil && !l.leaf() {
			out = append(out, l)
		}
	}
	return out
}

// nearestPane is the pane whose rectangle is next to from in the direction
// (dx, dy), or the zero sessionRef when there is none on that side.
func nearestPane(from image.Rectangle, rects map[sessionRef]image.Rectangle, dx, dy int) sessionRef {
	mid := func(r image.Rectangle) image.Point { return r.Min.Add(r.Max).Div(2) }
	dist := func(a, b int) int {
		if a < b {
			return b - a
		}
		return a - b
	}
	var best sessionRef
	bestD := 1 << 30
	for name, r := range rects {
		if r.Empty() || r == from {
			continue
		}
		var d int
		switch {
		case dx > 0 && r.Min.X >= from.Max.X:
			d = r.Min.X - from.Max.X + dist(mid(r).Y, mid(from).Y)
		case dx < 0 && r.Max.X <= from.Min.X:
			d = from.Min.X - r.Max.X + dist(mid(r).Y, mid(from).Y)
		case dy > 0 && r.Min.Y >= from.Max.Y:
			d = r.Min.Y - from.Max.Y + dist(mid(r).X, mid(from).X)
		case dy < 0 && r.Max.Y <= from.Min.Y:
			d = from.Min.Y - r.Max.Y + dist(mid(r).X, mid(from).X)
		default:
			continue
		}
		if d < bestD || d == bestD && refLess(name, best) {
			best, bestD = name, d
		}
	}
	return best
}
