//go:build gui

package app

import (
	"context"
	"image/color"
	"sync"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"github.com/caelyreth/untie"
	"github.com/caelyreth/untie/display"
	"github.com/caelyreth/untie/geometry"
	"github.com/caelyreth/untie/render"
)

// Formulas are set by untie, with a font made for them (STIX Two Math), into
// outlines the window fills.

// texMath is a formula set: its origin is on its baseline, at its left.
type texMath struct {
	W, Asc, Desc float32
	box          *display.Box
	scale        float32

	ops   *op.Ops // drawn once in these colours, and shown again
	call  op.CallOp
	ink   color.NRGBA
	wrong color.NRGBA
}

type texMathKey struct {
	src       string
	display   bool
	size, max float32
}

// texSetter sets formulas, keeping the ones it set.
type texSetter struct {
	r    *untie.Renderer
	done map[texMathKey]*texMath
}

// newTexSetter reads the font, which takes a moment.
var newTexSetter = sync.OnceValue(func() *texSetter {
	data, err := bundledFonts.ReadFile("fonts/STIXTwoMath-Regular.otf")
	if err != nil {
		return nil
	}
	fonts, err := untie.LoadMathFont(data)
	if err != nil {
		return nil
	}
	r, err := untie.NewRenderer(fonts, untie.RendererOptions{})
	if err != nil {
		return nil
	}
	return &texSetter{r: r, done: map[texMathKey]*texMath{}}
})

// set sets a formula no wider than width; nil when it cannot.
func (s *texSetter) set(src string, shown bool, size, width float32) *texMath {
	if s == nil {
		return nil
	}
	k := texMathKey{src, shown, size, width}
	if m, ok := s.done[k]; ok {
		return m
	}
	req := untie.RenderRequest{Mode: untie.Inline, Style: display.Style{Size: size}}
	if shown {
		// Formulas are in the middle, their numbers on the right.
		req.Mode, req.Style.MaxWidth, req.Style.Align = untie.Display, width, display.AlignCenter
	}
	var m *texMath
	if res, err := s.r.Render(context.Background(), src, req); err == nil && res.Box != nil {
		b := res.Box
		m = &texMath{W: b.Width, Asc: b.Ascent, Desc: b.Descent, box: b, scale: 1}
		// The box can be smaller than what is drawn, as around a small fraction.
		_ = render.Walk(b, func(c render.Command) error {
			r := c.Bound
			if c.Kind == render.CommandRule {
				r = c.Rect
			}
			m.Asc, m.Desc = max(m.Asc, -r.Y), max(m.Desc, r.Y+r.Height)
			return nil
		})
		if full := b.Width + b.Overflow; shown && b.Overflow > 1 || full > width {
			m.scale = width / full // smaller, and not cut off
			m.W, m.Asc, m.Desc = b.Width*m.scale, m.Asc*m.scale, m.Desc*m.scale
		}
	}
	if len(s.done) >= 4096 {
		clear(s.done)
	}
	s.done[k] = m
	return m
}

// draw paints the formula from x with its baseline at y.
func (m *texMath) draw(gtx layout.Context, x, y float32, ink, wrong color.NRGBA) {
	if m.ops == nil || m.ink != ink || m.wrong != wrong {
		m.ops, m.ink, m.wrong = new(op.Ops), ink, wrong
		macro := op.Record(m.ops)
		_ = render.Walk(m.box, func(c render.Command) error {
			col := ink
			switch {
			case c.Paint.HasExplicit:
				e := c.Paint.Explicit
				col = color.NRGBA{R: e.R, G: e.G, B: e.B, A: e.A}
			case c.Paint.Role != display.RoleInk:
				col = wrong
			}
			if c.Kind == render.CommandRule {
				r := c.Rect
				// A line thinner than a pixel is hard to see.
				h, w := max(r.Height, 1/m.scale), max(r.Width, 1/m.scale)
				var p clip.Path
				p.Begin(m.ops)
				p.MoveTo(f32.Pt(r.X, r.Y))
				p.LineTo(f32.Pt(r.X+w, r.Y))
				p.LineTo(f32.Pt(r.X+w, r.Y+h))
				p.LineTo(f32.Pt(r.X, r.Y+h))
				p.Close()
				paint.FillShape(m.ops, col, clip.Outline{Path: p.End()}.Op())
				return nil
			}
			at := func(q geometry.Point) f32.Point { return f32.Pt(c.At.X+q.X*c.Em, c.At.Y+q.Y*c.Em) }
			var p clip.Path
			p.Begin(m.ops)
			for _, s := range c.Path.Segments {
				switch s.Op {
				case geometry.SegMoveTo:
					p.MoveTo(at(s.Points[0]))
				case geometry.SegLineTo:
					p.LineTo(at(s.Points[0]))
				case geometry.SegQuadTo:
					p.QuadTo(at(s.Points[0]), at(s.Points[1]))
				case geometry.SegCubeTo:
					p.CubeTo(at(s.Points[0]), at(s.Points[1]), at(s.Points[2]))
				case geometry.SegClose:
					p.Close()
				}
			}
			paint.FillShape(m.ops, col, clip.Outline{Path: p.End()}.Op())
			return nil
		})
		m.call = macro.Stop()
	}
	defer op.Affine(f32.AffineId().Scale(f32.Point{}, f32.Pt(m.scale, m.scale)).Offset(f32.Pt(x, y))).Push(gtx.Ops).Pop()
	m.call.Add(gtx.Ops)
}
