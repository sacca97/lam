//go:build gui

package app

import (
	"image"
	"image/color"
	"strings"
	"time"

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

// The sizes every part of the window takes its measures from. Spacing steps
// by 4dp; corners come in three sizes: small for chips, tooltips and split
// panes, medium for rows, buttons and fields, large for floating panels.
const (
	sp1 = 4  // dp
	sp2 = 8  // dp
	sp3 = 12 // dp
	sp4 = 16 // dp
	sp5 = 24 // dp

	radSm = 6  // dp
	radMd = 8  // dp
	radLg = 12 // dp

	panelRadius = radLg // dialogs, the palette, menus
	listRowH    = 32    // dp: a row in any list
	rowInset    = 12    // dp: from a row's edge to its text or icon
	fieldH      = 32    // dp: a text field, the search bar, a button
)

// surface fills r with a rounded rectangle of radius rad and, when border is
// not transparent, outlines it with a hairline: every bordered box in the
// window is drawn by it.
func (g *guiApp) surface(gtx layout.Context, r image.Rectangle, rad unit.Dp, fill, border color.NRGBA) {
	rr := clip.UniformRRect(r, gtx.Dp(rad))
	if fill.A > 0 {
		paint.FillShape(gtx.Ops, fill, rr.Op(gtx.Ops))
	}
	if border.A > 0 {
		paint.FillShape(gtx.Ops, border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
	}
}

// panel draws a floating surface with its shadow and hairline border.
func (g *guiApp) panel(gtx layout.Context, r image.Rectangle) {
	rad := gtx.Dp(panelRadius)
	for i := 5; i >= 1; i-- {
		sh := color.NRGBA{A: uint8(float32(12+5*(5-i)) * g.th.Shadow)}
		sr := r.Inset(-gtx.Dp(unit.Dp(i * 2))).Add(image.Pt(0, gtx.Dp(unit.Dp(i))))
		paint.FillShape(gtx.Ops, sh, clip.UniformRRect(sr, rad+gtx.Dp(unit.Dp(i*2))).Op(gtx.Ops))
	}
	g.surface(gtx, r, panelRadius, g.th.Raised, g.th.Border)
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
			g.surface(gtx, r, radSm, g.th.Hover, g.th.Border)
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

// menu is a right-click menu, opened where the pointer was pressed.
type menu struct {
	items  []menuItem
	w      unit.Dp
	row    sessionRef      // the session whose row it belongs to, shown hovered while it is open
	at     image.Point     // window position
	opened time.Time       // when it opened: it comes in (appear)
	rect   image.Rectangle // relative to at, set when drawn
}

type menuItem struct {
	label  string
	icon   iconID
	danger bool
	run    func()
}

func (*menu) isOverlay() {}

func (g *guiApp) openMenu(m *menu) {
	m.at = g.lastPress
	g.overlay = m
}

func (g *guiApp) layoutMenu(gtx layout.Context, m *menu) {
	itemH, w, pad, margin := gtx.Dp(listRowH), gtx.Dp(m.w), gtx.Dp(5), gtx.Dp(4)
	h := len(m.items)*itemH + 2*pad
	size := gtx.Constraints.Max
	m.at = image.Pt(max(margin, min(m.at.X, size.X-w-margin)), max(margin, min(m.at.Y, size.Y-h-margin)))
	m.rect = image.Rect(0, 0, w, h)
	defer op.Offset(m.at).Push(gtx.Ops).Pop()
	g.panel(gtx, m.rect)
	for i, it := range m.items {
		c := g.clickable(clickID{name: "menu", i: i})
		if c.Clicked(gtx) {
			g.overlay = nil
			gtx.Execute(op.InvalidateCmd{})
			it.run()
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
			is, x := iconSizeSmall(gtx), gtx.Dp(rowInset)
			drawIcon(gtx, it.icon, image.Pt(x+is/2, r.Dy()/2), is, icol)
			x += is + gtx.Dp(10)
			g.drawTextMid(gtx, image.Pt(x, r.Dy()/2), g.th.UISize, font.Normal, col, it.label, r.Dx()-x-gtx.Dp(rowInset))
		}()
	}
}

// buttonKind is how a button with words looks.
type buttonKind int

const (
	btnSecondary     buttonKind = iota // outlined
	btnPrimary                         // filled with the accent
	btnDanger                          // outlined in red
	btnDangerPrimary                   // filled red: it destroys something
	btnToast                           // small and round, inside a message
)

// button draws a button with words with its right (alignRight) or left edge
// at pt.X, centred on pt.Y, and returns its width and whether it was clicked.
//
//nolint:revive // argument-limit: id, label, place, alignment and kind each differ between its callers
func (g *guiApp) button(gtx layout.Context, id clickID, label string, pt image.Point, alignRight bool, kind buttonKind) (int, bool) {
	gl, tw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, label, 1<<20)
	padX, h, radius := gtx.Dp(14), gtx.Dp(fieldH), gtx.Dp(radMd)
	if kind == btnToast {
		padX, h = gtx.Dp(10), gtx.Dp(24)
		radius = h / 2
	}
	w := tw + 2*padX
	x0 := pt.X
	if alignRight {
		x0 -= w
	}
	r := image.Rect(x0, pt.Y-h/2, x0+w, pt.Y-h/2+h)
	c := g.clickable(id)
	clicked := c.Clicked(gtx) // laying it out consumes the click, so it is read first
	hov := c.Hovered()
	bg, fg, border := color.NRGBA{}, g.th.TextDim, g.th.Border
	switch kind {
	case btnDangerPrimary:
		bg, fg, border = g.th.Danger, g.th.AccentText, color.NRGBA{}
		if hov {
			bg = mix(g.th.Danger, g.th.AccentText, 0.15)
		}
	case btnPrimary:
		bg, fg, border = g.th.Accent, g.th.AccentText, color.NRGBA{}
		if hov {
			bg = mix(g.th.Accent, g.th.Text, 0.2)
		}
	case btnDanger:
		fg, border = g.th.Danger, g.th.Danger
		if hov {
			bg, fg = g.th.Danger, g.th.AccentText
		}
	case btnSecondary, btnToast:
		if hov {
			bg, fg = g.th.Hover, g.th.Text
		}
	}
	clickArea(gtx, c, r, func(gtx layout.Context) {
		rr := clip.UniformRRect(image.Rectangle{Max: r.Size()}, radius)
		if bg.A > 0 {
			paint.FillShape(gtx.Ops, bg, rr.Op(gtx.Ops))
		}
		if border.A > 0 {
			paint.FillShape(gtx.Ops, border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
	})
	if len(gl) > 0 {
		asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
		g.paintGlyphs(gtx, gl, image.Pt(r.Min.X+padX, pt.Y+(asc-desc)/2), fg)
	}
	return w, clicked
}

// iconButton draws a square icon button, transparent until hovered (red
// when danger), with a tooltip, and reports whether it was clicked.
//
//nolint:revive // argument-limit: id, area, tooltip, danger and icon each differ between its callers
func (g *guiApp) iconButton(gtx layout.Context, id clickID, r image.Rectangle, tip string, danger bool, icon func(layout.Context, image.Point, color.NRGBA)) bool {
	c := g.clickable(id)
	clicked := c.Clicked(gtx)
	hovered := c.Hovered()
	bg, fg := g.th.Selected, g.th.TextDim
	if hovered {
		fg = g.th.Text
		if danger {
			bg, fg = g.th.Danger, g.th.AccentText
		}
	}
	clickArea(gtx, c, r, func(gtx layout.Context) {
		if hovered {
			paint.FillShape(gtx.Ops, bg, clip.UniformRRect(image.Rectangle{Max: r.Size()}, gtx.Dp(radMd)).Op(gtx.Ops))
		}
		pointer.CursorPointer.Add(gtx.Ops)
	})
	if hovered && tip != "" {
		g.tooltip(gtx, r, tip)
	}
	icon(gtx, image.Pt((r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2), fg)
	return clicked
}

// linkTargetLabel shows where a link goes in the bottom left corner of a
// pane, as browsers do; at the top when the link is down there itself.
func (g *guiApp) linkTargetLabel(gtx layout.Context, size image.Point, dest string, top bool) {
	padX, h := gtx.Dp(sp2), gtx.Dp(24)
	maxW := size.X*3/4 - 2*padX
	_, tw, _ := g.shape(gtx, g.th.TinySize, font.Normal, dest, maxW)
	y := size.Y - h
	if top {
		y = 0
	}
	r := image.Rect(0, y, min(tw, maxW)+2*padX, y+h)
	g.surface(gtx, r, radSm, g.th.Raised, g.th.Border)
	g.drawTextMid(gtx, image.Pt(padX, y+h/2), g.th.TinySize, font.Normal, g.th.TextDim, dest, maxW)
}

func offsetBy(gtx layout.Context, p image.Point) op.TransformStack {
	return op.Offset(p).Push(gtx.Ops)
}
