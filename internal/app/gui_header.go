//go:build gui

package app

import (
	"image"
	"path"

	"gioui.org/font"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// headerChip is a part of the header after what runs in the session: where it
// works. A click copies it.
type headerChip struct {
	name  string // of its clickable
	icon  iconID
	text  string
	short string // for less room, or ""
	copy  string
	tip   string
}

// headerChips are the folder and the git branch of a session.
func (g *guiApp) headerChips(s sessionInfo) []headerChip {
	var chips []headerChip
	if s.CWD != "" {
		c := headerChip{name: "header-folder", icon: icFolder, copy: s.CWD, tip: "Copy path"}
		c.text = shortenHomePath(s.CWD, g.sourceFor(s.Host))
		if base := path.Base(c.text); path.Dir(c.text) != "." && len("…/"+base) < len(c.text) {
			c.short = "…/" + base
		}
		chips = append(chips, c)
	}
	if s.Branch != "" {
		chips = append(chips, headerChip{name: "header-branch", icon: icBranch, text: s.Branch, copy: s.Branch, tip: "Copy branch name"})
	}
	return chips
}

// headerName is what runs in a session: its agent, or a terminal. The folder
// comes after it, and the sidebar has the session's whole name.
func headerName(s sessionInfo) string {
	if a := s.agent(); a != noAgent {
		return a.String()
	}
	return "terminal"
}

// layoutHeaderInfo draws what runs in the session between left and right, and after
// it the folder and the branch it works in, as far as there is room: first
// the folder is shortened, then the branch goes, then the folder. Its state
// comes first when the sidebar, which shows it, is away.
func (g *guiApp) layoutHeaderInfo(gtx layout.Context, s sessionInfo, left, right, cy int) {
	if !g.sideShown {
		g.stateDot(gtx, image.Pt(left+gtx.Dp(4), cy), g.rowPhase(s))
		left += gtx.Dp(16)
	}
	name := headerName(s)
	_, nameW, _ := g.shape(gtx, g.th.UISize, font.SemiBold, name, 1<<20)
	is, pad, gap := iconSizeSmall(gtx), gtx.Dp(7), gtx.Dp(5)
	wide := func(text string) int {
		_, w, _ := g.shape(gtx, g.th.SmallSize, font.Normal, text, 1<<20)
		return pad + is + gap + w + pad
	}
	room := right - left - nameW - gtx.Dp(10)
	chips := g.headerChips(s)
	total := func() (w int) {
		for _, c := range chips {
			w += wide(c.text)
		}
		return w
	}
	if len(chips) > 0 && total() > room && chips[0].short != "" {
		chips[0].text = chips[0].short
	}
	for len(chips) > 0 && total() > room {
		chips = chips[:len(chips)-1]
	}

	x := left + g.drawTextMid(gtx, image.Pt(left, cy), g.th.UISize, font.SemiBold, g.th.Text, name, right-left) + gtx.Dp(10)
	h := gtx.Dp(26)
	for _, c := range chips {
		r := image.Rect(x, cy-h/2, x+wide(c.text), cy-h/2+h)
		x = r.Max.X
		click := g.clickable(clickID{name: c.name})
		if click.Clicked(gtx) {
			g.toClipboard(gtx, c.copy)
			g.say("Copied %s", c.copy)
		}
		hovered, fg := click.Hovered(), g.th.TextDim
		if hovered {
			fg = g.th.Text
		}
		clickArea(gtx, click, r, func(gtx layout.Context) {
			if hovered {
				paint.FillShape(gtx.Ops, g.th.Hover, clip.UniformRRect(image.Rectangle{Max: r.Size()}, gtx.Dp(radSm)).Op(gtx.Ops))
			}
			pointer.CursorPointer.Add(gtx.Ops)
		})
		drawIcon(gtx, c.icon, image.Pt(r.Min.X+pad+is/2, cy), is, g.th.TextFaint)
		g.drawTextMid(gtx, image.Pt(r.Min.X+pad+is+gap, cy), g.th.SmallSize, font.Normal, fg, c.text, 1<<20)
		if hovered {
			g.tooltip(gtx, r, c.tip)
		}
	}
}
