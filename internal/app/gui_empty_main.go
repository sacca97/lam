//go:build gui

package app

import (
	"image"
	"image/color"

	"gioui.org/font"
	"gioui.org/layout"
)

// layoutNotice says, centred in r as the empty main pane does, why there is
// no session to show: a title (none when "") over a line, and, with
// buttons, the two things to start with.
func (g *guiApp) layoutNotice(gtx layout.Context, r image.Rectangle, title, body string, buttons bool) {
	cx, maxW := (r.Min.X+r.Max.X)/2, max(1, r.Dx()-gtx.Dp(32))
	y := r.Min.Y + max(gtx.Dp(24), (r.Dy()-gtx.Dp(160))/3)
	line := func(text string, weight font.Weight, col color.NRGBA) {
		_, w, _ := g.shape(gtx, g.th.UISize, weight, text, maxW)
		g.drawText(gtx, image.Pt(cx-min(w, maxW)/2, y), g.th.UISize, weight, col, text, maxW)
		y += gtx.Dp(28)
	}
	if title != "" {
		line(title, font.SemiBold, g.th.Text)
	}
	line(body, font.Normal, g.th.TextFaint)
	if !buttons {
		return
	}
	y += gtx.Dp(sp4)
	newLabel, connectLabel := "New session", "Connect to a host"
	_, nw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, newLabel, 1<<20)
	_, cw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, connectLabel, 1<<20)
	gap := gtx.Dp(10)
	x := cx - (nw+cw+4*gtx.Dp(14)+gap)/2
	w, newHit := g.button(gtx, clickID{name: "notice-new"}, newLabel, image.Pt(x, y), false, btnPrimary)
	_, connectHit := g.button(gtx, clickID{name: "notice-connect"}, connectLabel, image.Pt(x+w+gap, y), false, btnSecondary)
	switch {
	case newHit:
		g.openNewSession()
	case connectHit:
		g.openConnect()
	}
}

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

	starters := []struct {
		name, label string
		kind        buttonKind
		run         func()
	}{{"main-new", "New session", btnPrimary, g.openNewSession}, {"main-connect", "Connect to a host", btnSecondary, g.openConnect}}
	total, gap := 0, gtx.Dp(10)
	for _, s := range starters {
		_, w, _ := g.shape(gtx, g.th.SmallSize, font.Medium, s.label, 1<<20)
		total += w + gtx.Dp(28) + gap
	}
	x := cx - (total-gap)/2
	var run func()
	for _, s := range starters {
		w, hit := g.button(gtx, clickID{name: s.name}, s.label, image.Pt(x, y+gtx.Dp(16)), false, s.kind)
		x += w + gap
		if hit {
			run = s.run
		}
	}
	y += gtx.Dp(64)
	if run != nil {
		run()
	}

	hints := [][2]string{
		{keyNew.String(), "New session"},
		{keyPalette.String(), "Command palette"},
		{keyConnect.String(), "Connect to a host"},
		{keyHelp.String(), "All shortcuts"},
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
