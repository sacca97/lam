//go:build gui

package app

import (
	"image"

	"gioui.org/font"
	"gioui.org/layout"
)

// layoutEmptyMain is the main pane with no session: what lam is for, the
// things to start with as buttons, and the keys that matter most.
func (g *guiApp) layoutEmptyMain(gtx layout.Context, r image.Rectangle) {
	cx := (r.Min.X + r.Max.X) / 2
	y := r.Min.Y + max(gtx.Dp(24), (r.Dy()-gtx.Dp(330))/3)
	centre := func(weight font.Weight, text string, dim bool, lineH int) {
		col := g.th.Text
		if dim {
			col = g.th.TextFaint
		}
		_, w, _ := g.shape(gtx, g.th.UISize, weight, text, 1<<20)
		g.drawText(gtx, image.Pt(cx-min(w, r.Dx()-gtx.Dp(32))/2, y), g.th.UISize, weight, col, text, r.Dx()-gtx.Dp(32))
		y += lineH
	}
	centre(font.SemiBold, "No sessions yet", false, gtx.Dp(30))
	centre(font.Normal, "Start a shell and run an agent in it, or connect to another machine.", true, gtx.Dp(44))

	type starter struct{ id, label string }
	starters := []starter{{"main-new", "New session"}, {"main-connect", "Connect to a host"}}
	total, gap := 0, gtx.Dp(10)
	widths := make([]int, len(starters))
	for i, s := range starters {
		_, w, _ := g.shape(gtx, g.th.SmallSize, font.Medium, s.label, 1<<20)
		widths[i] = w + gtx.Dp(28)
		total += widths[i] + gap
	}
	x := cx - (total-gap)/2
	for i, s := range starters {
		g.buttonStyled(gtx, s.id, s.label, image.Pt(x, y+gtx.Dp(16)), false, false, i == 0)
		x += widths[i] + gap
	}
	y += gtx.Dp(64)
	if g.clicked(gtx, "main-new") {
		g.openNewSession()
	}
	if g.clicked(gtx, "main-connect") {
		g.openConnect()
	}

	mod := "Ctrl+Shift+"
	if guiMac {
		mod = "⌘"
	}
	hints := [][2]string{
		{mod + "N", "New session"},
		{mod + "K", "Command palette"},
		{mod + "O", "Connect to a host"},
		{"F1", "All shortcuts"},
	}
	keysW, descW, colGap := gtx.Dp(130), gtx.Dp(160), gtx.Dp(12)
	if guiMac {
		keysW = gtx.Dp(64)
	}
	availW := max(0, r.Dx()-gtx.Dp(32))
	totalW := min(keysW+colGap+descW, availW)
	col := max(r.Min.X+gtx.Dp(16), cx-totalW/2)
	descMaxW := max(0, totalW-keysW-colGap)
	rowH := gtx.Dp(26)
	for _, h := range hints {
		cy := y + rowH/2
		g.keyChips(gtx, col+keysW, cy, h[0], true)
		g.drawTextMid(gtx, image.Pt(col+keysW+colGap, cy), g.th.SmallSize, font.Normal, g.th.TextFaint, h[1], descMaxW)
		y += rowH
	}
}
