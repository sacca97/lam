package app

import (
	"image"
	"iter"
	"slices"
)

// Every pane is a terminal, and every terminal is a session. A layout splits
// the window's main area into panes, right or down, as deep as wanted. The
// window keeps its layouts in the settings.

type splitDir uint8

const (
	splitRight splitDir = iota + 1 // side by side
	splitDown                      // one above the other
)

// paneNode is a layout: a pane showing one session, or a split of two.
type paneNode interface{ isPaneNode() }

type paneLeaf struct{ ref sessionRef }

// paneSplit shows a and b side by side (splitRight) or one above the other,
// a taking ratio of the room.
type paneSplit struct {
	dir   splitDir
	ratio float32
	a, b  paneNode
}

func (*paneLeaf) isPaneNode()  {}
func (*paneSplit) isPaneNode() {}

// paneNames are the sessions of a layout, in reading order.
func paneNames(n paneNode) []sessionRef {
	switch n := n.(type) {
	case *paneLeaf:
		return []sessionRef{n.ref}
	case *paneSplit:
		return append(paneNames(n.a), paneNames(n.b)...)
	}
	return nil
}

// paneLeaves yields the sessions of a layout, in reading order, without
// building a list: the window walks its layouts on every frame.
func paneLeaves(n paneNode) iter.Seq[sessionRef] {
	return func(yield func(sessionRef) bool) { walkLeaves(n, yield) }
}

func walkLeaves(n paneNode, yield func(sessionRef) bool) bool {
	switch n := n.(type) {
	case *paneLeaf:
		return yield(n.ref)
	case *paneSplit:
		return walkLeaves(n.a, yield) && walkLeaves(n.b, yield)
	}
	return true
}

// mapLeaves puts f's answer for each leaf in its place; a split one of
// whose sides becomes nil is replaced by the other side. Splits are changed
// in place, so they keep their identity.
func mapLeaves(n paneNode, f func(*paneLeaf) paneNode) paneNode {
	switch n := n.(type) {
	case *paneLeaf:
		return f(n)
	case *paneSplit:
		a, b := mapLeaves(n.a, f), mapLeaves(n.b, f)
		switch {
		case a == nil:
			return b
		case b == nil:
			return a
		}
		n.a, n.b = a, b
		return n
	}
	return nil
}

// paneLayouts are the splits kept between runs. A session is in one layout
// at most; a layout of one pane is not kept, since a session alone needs none.
type paneLayouts []*paneSplit

// of is the layout a session is in, or nil.
func (ls paneLayouts) of(name sessionRef) *paneSplit {
	for _, l := range ls {
		if !walkLeaves(l, func(r sessionRef) bool { return r != name }) {
			return l
		}
	}
	return nil
}

// dropZone is where a dragged pane lands relative to a target pane.
type dropZone uint8

const (
	dropNone dropZone = iota
	dropLeft
	dropRight
	dropTop
	dropBottom
	dropSwap
)

// place puts name next to at, taking it out of any layout it was in.
func (ls *paneLayouts) place(at, name sessionRef, dir splitDir) {
	ls.placeEdge(at, name, dir, false)
}

func (ls *paneLayouts) placeEdge(at, name sessionRef, dir splitDir, before bool) {
	if at.Name == "" || name.Name == "" || at == name {
		return
	}
	ls.drop(name)
	makeSplit := func(existing *paneLeaf) *paneSplit {
		if before {
			return &paneSplit{dir: dir, ratio: 0.5, a: &paneLeaf{name}, b: existing}
		}
		return &paneSplit{dir: dir, ratio: 0.5, a: existing, b: &paneLeaf{name}}
	}
	if l := ls.of(at); l != nil {
		mapLeaves(l, func(l *paneLeaf) paneNode {
			if l.ref == at {
				return makeSplit(l)
			}
			return l
		})
		return
	}
	*ls = append(*ls, makeSplit(&paneLeaf{at}))
}

// move repositions name relative to target according to zone (left, right,
// top, bottom, or swap in place).
func (ls *paneLayouts) move(name, target sessionRef, zone dropZone) bool {
	if name.Name == "" || target.Name == "" || name == target || zone == dropNone {
		return false
	}
	switch zone {
	case dropLeft:
		ls.placeEdge(target, name, splitRight, true)
	case dropRight:
		ls.placeEdge(target, name, splitRight, false)
	case dropTop:
		ls.placeEdge(target, name, splitDown, true)
	case dropBottom:
		ls.placeEdge(target, name, splitDown, false)
	case dropSwap:
		l := ls.of(target)
		if l == nil {
			return false
		}
		// If name is in a different layout, drop it first? Only swap within the same layout.
		if ls.of(name) != l {
			return false
		}
		mapLeaves(l, func(leaf *paneLeaf) paneNode {
			switch leaf.ref {
			case name:
				leaf.ref = target
			case target:
				leaf.ref = name
			}
			return leaf
		})
	default:
		return false
	}
	return true
}

// drop takes sessions out of their layouts and reports whether any was in one.
func (ls *paneLayouts) drop(names ...sessionRef) bool {
	changed := false
	out := (*ls)[:0]
	for _, l := range *ls {
		kept := mapLeaves(l, func(leaf *paneLeaf) paneNode {
			if slices.Contains(names, leaf.ref) {
				changed = true
				return nil
			}
			return leaf
		})
		if kept, ok := kept.(*paneSplit); ok {
			out = append(out, kept)
		}
	}
	clear((*ls)[len(out):])
	*ls = out
	return changed
}

func (ls paneLayouts) rename(old, name sessionRef) {
	for _, l := range ls {
		mapLeaves(l, func(leaf *paneLeaf) paneNode {
			if leaf.ref == old {
				leaf.ref = name
			}
			return leaf
		})
	}
}

// savedPane is a layout as the settings keep it: a leaf names its session,
// a split has A and B.
type savedPane struct {
	sessionRef
	Dir   splitDir   `json:"dir,omitempty"`
	Ratio float32    `json:"ratio,omitempty"`
	A     *savedPane `json:"a,omitempty"`
	B     *savedPane `json:"b,omitempty"`
}

func (ls paneLayouts) saved() []*savedPane {
	var save func(paneNode) *savedPane
	save = func(n paneNode) *savedPane {
		switch n := n.(type) {
		case *paneLeaf:
			return &savedPane{sessionRef: n.ref}
		case *paneSplit:
			return &savedPane{Dir: n.dir, Ratio: n.ratio, A: save(n.a), B: save(n.b)}
		}
		return nil
	}
	out := make([]*savedPane, len(ls))
	for i, l := range ls {
		out[i] = save(l)
	}
	return out
}

// loadLayouts keeps the saved layouts that still split something.
func loadLayouts(saved []*savedPane) paneLayouts {
	var load func(*savedPane) paneNode
	load = func(p *savedPane) paneNode {
		if p.A == nil || p.B == nil {
			return &paneLeaf{p.sessionRef}
		}
		return &paneSplit{dir: p.Dir, ratio: p.Ratio, a: load(p.A), b: load(p.B)}
	}
	var out paneLayouts
	for _, p := range saved {
		if p == nil {
			continue
		}
		if l, ok := load(p).(*paneSplit); ok {
			out = append(out, l)
		}
	}
	return out
}

// nearestPane is the pane whose rectangle is next to from in the direction
// (dx, dy), or the zero sessionRef when there is none on that side.
func nearestPane(from image.Rectangle, rects map[sessionRef]image.Rectangle, dx, dy int) sessionRef {
	var best sessionRef
	bestD := 1 << 30
	for name, r := range rects {
		if r.Empty() || r == from {
			continue
		}
		d, ok := paneDistance(from, r, dx, dy)
		if ok && (d < bestD || d == bestD && refLess(name, best)) {
			best, bestD = name, d
		}
	}
	return best
}

// paneDistance is how far r lies in the direction (dx, dy) of from: the gap
// between them plus how far their middles are apart across it. It is false
// when r is not on that side.
func paneDistance(from, r image.Rectangle, dx, dy int) (int, bool) {
	mid, fromMid := r.Min.Add(r.Max).Div(2), from.Min.Add(from.Max).Div(2)
	dist := func(a, b int) int {
		if a < b {
			return b - a
		}
		return a - b
	}
	switch {
	case dx > 0 && r.Min.X >= from.Max.X:
		return r.Min.X - from.Max.X + dist(mid.Y, fromMid.Y), true
	case dx < 0 && r.Max.X <= from.Min.X:
		return from.Min.X - r.Max.X + dist(mid.Y, fromMid.Y), true
	case dy > 0 && r.Min.Y >= from.Max.Y:
		return r.Min.Y - from.Max.Y + dist(mid.X, fromMid.X), true
	case dy < 0 && r.Max.Y <= from.Min.Y:
		return from.Min.Y - r.Max.Y + dist(mid.X, fromMid.X), true
	}
	return 0, false
}
