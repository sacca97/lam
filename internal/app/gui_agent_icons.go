//go:build gui

package app

import (
	"embed"
	"image"
	"image/color"
	"image/png"
	"sync"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

//go:embed agent_icons/*.png agent_icons/LICENSE-*.txt agent_icons/NOTICE
var agentIconAssets embed.FS

type sidebarAgentIcon struct {
	name string
	mark paint.ImageOp
}

var sidebarAgentIcons = sync.OnceValue(func() map[string]sidebarAgentIcon {
	names := map[string]string{
		"claude":      "Claude Code",
		"codex":       "Codex",
		"opencode":    "OpenCode",
		"pi":          "Pi",
		"omp":         "Oh My Pi",
		"antigravity": "Antigravity",
	}
	icons := make(map[string]sidebarAgentIcon, len(names)+3)
	for id, name := range names {
		icon := sidebarAgentIcon{name: name}
		if f, err := agentIconAssets.Open("agent_icons/" + id + ".png"); err == nil {
			if img, err := png.Decode(f); err == nil {
				icon.mark = paint.NewImageOp(img)
			}
			_ = f.Close()
		}
		icons[id] = icon
	}
	icons["claude-code"] = icons["claude"]
	icons["oh-my-pi"] = icons["omp"]
	icons["agy"] = icons["antigravity"]
	return icons
})

func sidebarAgent(s sessionInfo) sidebarAgentIcon {
	// Command carries the foreground program once it is known, including
	// the shell after an agent exits. Session names and titles are editable.
	program := s.Command
	if program == "" {
		program = s.Agent
	}
	return sidebarAgentIcons()[program]
}

func (i sidebarAgentIcon) draw(gtx layout.Context, tile image.Rectangle) bool {
	size := i.mark.Size()
	if size.X == 0 {
		return false
	}
	// Several logos use white marks. Give them a consistent background
	// across light and dark themes.
	paint.FillShape(gtx.Ops, color.NRGBA{R: 32, G: 34, B: 40, A: 255},
		clip.UniformRRect(tile, gtx.Dp(4)).Op(gtx.Ops))
	rect := tile.Inset(gtx.Dp(2))
	scale := f32.Pt(float32(rect.Dx())/float32(size.X), float32(rect.Dy())/float32(size.Y))
	transform := f32.Affine2D{}.Scale(f32.Point{}, scale).Offset(f32.Pt(float32(rect.Min.X), float32(rect.Min.Y)))
	stack := op.Affine(transform).Push(gtx.Ops)
	crop := clip.Rect{Max: size}.Push(gtx.Ops)
	i.mark.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
	crop.Pop()
	stack.Pop()
	return true
}
