//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"strings"

	"gioui.org/font"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

// The pieces every part of the window is built from, so the dialogs, the
// palette, the menus and the sidebar look like one thing: one floating panel,
// one list row, one section label, one way to show a key.

const (
	panelRadius = 10 // dp: dialogs, the palette, menus
	listRowH    = 34 // dp: a row in any list
	rowInset    = 12 // dp: from a row's edge to its text or icon
)

// panel draws a floating surface with its shadow and hairline border.
func (g *guiApp) panel(gtx layout.Context, r image.Rectangle) {
	rad := gtx.Dp(panelRadius)
	for i := 5; i >= 1; i-- {
		sh := color.NRGBA{A: uint8(float32(12+5*(5-i)) * g.th.Shadow)}
		sr := r.Inset(-gtx.Dp(unit.Dp(i * 2))).Add(image.Pt(0, gtx.Dp(unit.Dp(i))))
		paint.FillShape(gtx.Ops, sh, clip.UniformRRect(sr, rad+gtx.Dp(unit.Dp(i*2))).Op(gtx.Ops))
	}
	rr := clip.UniformRRect(r, rad)
	paint.FillShape(gtx.Ops, g.th.Sidebar, rr.Op(gtx.Ops))
	paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
}

// panelTop is where a floating panel h high starts: a sixth of the way down,
// the same for every dialog, so none jumps about as its content changes.
func panelTop(gtx layout.Context, windowH, h int) int {
	return min(max(gtx.Dp(16), windowH/6), max(gtx.Dp(16), windowH-h-gtx.Dp(16)))
}

// rowBackground paints a list row as the sidebar's rows are: the selected
// one filled, a hovered one lighter.
func (g *guiApp) rowBackground(gtx layout.Context, size image.Point, selected, hovered bool) {
	rr := clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(g.th.ItemRadius))
	switch {
	case selected:
		paint.FillShape(gtx.Ops, g.th.Selected, rr.Op(gtx.Ops))
	case hovered:
		paint.FillShape(gtx.Ops, g.th.Hover, rr.Op(gtx.Ops))
	}
}

// sectionLabel is the heading over a group of rows, in sentence case as the
// sidebar's headings.
func (g *guiApp) sectionLabel(gtx layout.Context, at image.Point, text string, w int) {
	g.drawTextMid(gtx, at, g.th.SmallSize, font.SemiBold, g.th.TextFaint, text, w)
}

// keyChips draws a shortcut as keys: each alternative (", ") in a small
// chip; a part that is words ("Click a pane") is plain text. It is drawn
// from x, or ending at x when right is set, centred on cy, and returns its
// width.
func (g *guiApp) keyChips(gtx layout.Context, x, cy int, keys string, right bool) int {
	parts := strings.Split(keys, ", ")
	padX, gap, h := gtx.Dp(6), gtx.Dp(4), gtx.Dp(20)
	widths := make([]int, len(parts))
	total := 0
	for i, p := range parts {
		_, tw, _ := g.shape(gtx, g.th.TinySize, font.Medium, p, 1<<20)
		widths[i] = tw
		if !strings.Contains(p, " ") {
			widths[i] += 2 * padX
		}
		total += widths[i]
	}
	total += gap * (len(parts) - 1)
	if right {
		x -= total
	}
	start := x
	for i, p := range parts {
		if strings.Contains(p, " ") {
			g.drawTextMid(gtx, image.Pt(x, cy), g.th.TinySize, font.Normal, g.th.TextDim, p, widths[i])
		} else {
			r := image.Rect(x, cy-h/2, x+widths[i], cy-h/2+h)
			rr := clip.UniformRRect(r, gtx.Dp(5))
			paint.FillShape(gtx.Ops, g.th.Hover, rr.Op(gtx.Ops))
			paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
			g.drawTextMid(gtx, image.Pt(x+padX, cy), g.th.TinySize, font.Medium, g.th.TextDim, p, widths[i])
		}
		x += widths[i] + gap
	}
	return x - gap - start
}

// toggleSwitch draws an on/off switch ending at right, centred on cy.
func (g *guiApp) toggleSwitch(gtx layout.Context, right, cy int, on bool) {
	w, h := gtx.Dp(32), gtx.Dp(18)
	r := image.Rect(right-w, cy-h/2, right, cy-h/2+h)
	track, knob := g.th.Border, g.th.TextDim
	if on {
		track, knob = g.th.Accent, g.th.AccentText
	}
	paint.FillShape(gtx.Ops, track, clip.UniformRRect(r, h/2).Op(gtx.Ops))
	d := h - gtx.Dp(6)
	kx := r.Min.X + gtx.Dp(3)
	if on {
		kx = r.Max.X - gtx.Dp(3) - d
	}
	paint.FillShape(gtx.Ops, knob, clip.Ellipse{Min: image.Pt(kx, cy-d/2), Max: image.Pt(kx+d, cy-d/2+d)}.Op(gtx.Ops))
}

// contextMenu is a generic right-click menu opened at the last pointer press.
type contextMenu struct {
	items []menuItem
	at    image.Point
	rect  image.Rectangle
}

// openMenu opens a floating context menu with items at the last pointer press.
func (g *guiApp) openMenu(items []menuItem) {
	g.menu = nil
	g.ctxMenu = &contextMenu{items: items, at: g.lastPress}
}

func (g *guiApp) layoutContextMenu(gtx layout.Context) {
	m := g.ctxMenu
	if m == nil || len(m.items) == 0 {
		return
	}
	itemH, w, pad := gtx.Dp(listRowH), gtx.Dp(180), gtx.Dp(5)
	h := len(m.items)*itemH + 2*pad
	size := gtx.Constraints.Max
	at := image.Pt(min(m.at.X, size.X-w-gtx.Dp(4)), min(m.at.Y, size.Y-h-gtx.Dp(4)))
	m.at = at
	m.rect = image.Rect(0, 0, w, h)
	defer op.Offset(at).Push(gtx.Ops).Pop()
	g.panel(gtx, m.rect)
	for i, it := range m.items {
		id := fmt.Sprintf("ctxmenu-%d", i)
		c := g.clickable(id)
		if c.Clicked(gtx) {
			g.ctxMenu = nil
			gtx.Execute(op.InvalidateCmd{})
			if it.run != nil {
				it.run()
			}
			return
		}
		r := image.Rect(pad, pad+i*itemH, w-pad, pad+(i+1)*itemH)
		func() {
			defer clickAt(gtx, c, r, func(gtx layout.Context) {
				g.rowBackground(gtx, r.Size(), false, c.Hovered())
				pointer.CursorPointer.Add(gtx.Ops)
			}).Pop()
			col, icol := g.th.Text, g.th.TextDim
			if it.danger {
				col, icol = g.th.Danger, g.th.Danger
			}
			is := iconSizeSmall(gtx)
			cy := r.Dy() / 2
			x := gtx.Dp(rowInset)
			drawIcon(gtx, it.icon, image.Pt(x+is/2, cy), is, icol)
			x += is + gtx.Dp(10)
			g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, col, it.label, r.Dx()-x-gtx.Dp(rowInset))
		}()
	}
}
