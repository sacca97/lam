//go:build gui

package app

import (
	"image"

	"gioui.org/font"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
)

// A session row dragged onto another one in the sidebar joins it in a split:
// it leaves any split it was in and goes to the right of the other, in that
// one's split if it has one. A press on a row only becomes a drag once the
// pointer has moved a little, so a click stays a click; only sessions of one
// machine can share a split.

// rowDragState is a session row being dragged, in window coordinates.
type rowDragState struct {
	pressed sessionRef  // the row pressed, until the button is released
	start   image.Point // where it was pressed
	pos     image.Point // where the pointer is
	active  bool        // it moved far enough to be a drag
	target  sessionRef  // the row under the pointer it would join, if any
}

// rowRect is where a session row was drawn last frame, in window coordinates.
type rowRect struct {
	ref sessionRef
	r   image.Rectangle
}

// rowDragSlop is how far, in dp, a pressed row must move to be dragged.
const rowDragSlop = 6

// rowPressed notes a primary-button press on a session's row: the start of
// a drag, if the pointer goes on to move.
func (g *guiApp) rowPressed(ref sessionRef) {
	g.rowDrag = rowDragState{pressed: ref, start: g.lastPress, pos: g.lastPress}
}

// rowDragEvent follows the pointer after a press (window coordinates): it
// starts the drag once past the slop, keeps the target under the pointer,
// and on release joins the dragged session to it.
func (g *guiApp) rowDragEvent(gtx layout.Context, pe pointer.Event) {
	d := &g.rowDrag
	if d.pressed.Name == "" {
		return
	}
	pos := pe.Position.Round()
	switch pe.Kind { //nolint:exhaustive // the press is handled by the row
	case pointer.Drag:
		d.pos = pos
		if !d.active {
			dx, dy := pos.X-d.start.X, pos.Y-d.start.Y
			slop := gtx.Dp(rowDragSlop)
			d.active = dx*dx+dy*dy >= slop*slop
		}
		if d.active {
			d.target = g.rowDropTarget(d.pressed, pos)
			gtx.Execute(op.InvalidateCmd{})
		}
	case pointer.Release:
		if d.active && d.target.Name != "" {
			g.joinSplit(d.pressed, d.target)
		}
		*d = rowDragState{}
		gtx.Execute(op.InvalidateCmd{})
	case pointer.Cancel:
		*d = rowDragState{}
		gtx.Execute(op.InvalidateCmd{})
	}
}

// rowDropTarget is the session row at pos that src could join: another
// session of the same machine.
func (g *guiApp) rowDropTarget(src sessionRef, pos image.Point) sessionRef {
	for _, r := range g.rowRects {
		if pos.In(r.r) && r.ref != src && r.ref.Host == src.Host {
			return r.ref
		}
	}
	return sessionRef{}
}

// joinSplit puts src to the right of target, in target's split if it has
// one, taking it out of any other, and shows the split with src in front.
func (g *guiApp) joinSplit(src, target sessionRef) {
	if src.Name == "" || target.Name == "" || src == target || src.Host != target.Host {
		return
	}
	g.layouts.place(target, src, splitRight)
	g.pruneDividers()
	g.zoomed = false
	g.saveLayouts()
	g.selectSession(src)
	g.focus = focusMain
}

// layoutRowDrag draws, over everything, the name of the session being
// dragged at the pointer, and the grabbing hand.
func (g *guiApp) layoutRowDrag(gtx layout.Context) {
	d := &g.rowDrag
	if !d.active {
		return
	}
	size := gtx.Constraints.Max
	st := clip.Rect{Max: size}.Push(gtx.Ops)
	pointer.CursorGrabbing.Add(gtx.Ops)
	st.Pop()
	name := d.pressed.Name
	for _, s := range g.allSessions() {
		if s.ref() == d.pressed {
			name = displayName(s)
			break
		}
	}
	gl, tw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, name, gtx.Dp(240))
	h, padX := gtx.Dp(28), gtx.Dp(sp3)
	r := image.Rect(d.pos.X+gtx.Dp(sp3), d.pos.Y-h/2, d.pos.X+gtx.Dp(sp3)+tw+2*padX, d.pos.Y-h/2+h)
	g.panel(gtx, r)
	if len(gl) > 0 {
		asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
		g.paintGlyphs(gtx, gl, image.Pt(r.Min.X+padX, r.Min.Y+h/2+(asc-desc)/2), g.th.Text)
	}
}
