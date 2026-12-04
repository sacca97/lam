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

// paneNode is a layout: a leaf shows the session Name; a split shows A and B,
// A taking Ratio of the room.
type paneNode struct {
	Name  string    `json:"name,omitempty"`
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
func (n *paneNode) names() []string {
	if n == nil {
		return nil
	}
	if n.leaf() {
		return []string{n.Name}
	}
	return append(n.A.names(), n.B.names()...)
}

func (n *paneNode) find(name string) *paneNode {
	if n == nil {
		return nil
	}
	if n.leaf() {
		if n.Name == name {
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
func (n *paneNode) splitAt(at, name string, dir splitDir) bool {
	leaf := n.find(at)
	if leaf == nil {
		return false
	}
	*leaf = paneNode{Dir: dir, Ratio: 0.5, A: &paneNode{Name: at}, B: &paneNode{Name: name}}
	return true
}

// without is the layout with the leaves keep rejects taken out; its sibling
// takes a removed leaf's place. Nil when nothing is left.
func (n *paneNode) without(drop func(string) bool) *paneNode {
	if n == nil {
		return nil
	}
	if n.leaf() {
		if drop(n.Name) {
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

func (n *paneNode) renamed(old, name string) {
	if leaf := n.find(old); leaf != nil {
		leaf.Name = name
	}
}
