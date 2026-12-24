//go:build gui

package app

import (
	"image"
	"image/color"
	"slices"
	"time"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"github.com/charmbracelet/x/ansi"
	gh "go.mitchellh.com/libghostty"
)

// The pictures a program shows in its terminal (termimages.go). libghostty
// says which are on the screen and where; here they become textures, made
// again only when a picture's pixels change.

type termImages struct {
	it    *gh.RenderStateImageIterator
	shown []gh.RenderStateImageInfo
	tex   map[uint32]*imageTexture
	since time.Time // what the animations' clock counts from
	next  time.Time // when the next frame of one is due, zero for none
}

type imageTexture struct {
	gen  uint64
	op   paint.ImageOp
	used bool
}

// imagePlaceholder stands in the text where a picture without a place of its
// own is shown.
const imagePlaceholder = "\U0010EEEE"

func (m *termImages) close() {
	if m.it != nil {
		m.it.Close()
	}
	*m = termImages{}
}

// animate moves animated pictures on, before the screen is read.
func (m *termImages) animate(t *gh.Terminal) {
	m.next = time.Time{}
	if len(m.tex) == 0 {
		return
	}
	if kg, err := t.KittyGraphics(); err == nil && kg != nil {
		if at, ok, err := kg.AdvanceAnimations(time.Since(m.since)); err == nil && ok {
			m.next = m.since.Add(at)
		}
	}
}

// read notes the pictures on the screen just read into rs, and takes the
// pixels of those that are new. The terminal must be locked.
func (m *termImages) read(rs *gh.RenderState, t *gh.Terminal) {
	m.shown = m.shown[:0]
	if m.it == nil {
		m.it, _ = gh.NewRenderStateImageIterator()
		m.since = time.Now()
	}
	if m.it == nil || rs.ImageIterator(m.it) != nil {
		return
	}
	var kg *gh.KittyGraphics
	for m.it.Next() {
		var info gh.RenderStateImageInfo
		if m.it.InfoInto(&info) != nil || info.Protocol != gh.ImageProtocolKitty || info.SourceWidth == 0 || info.SourceHeight == 0 {
			continue
		}
		tex := m.tex[info.ImageID]
		if tex == nil || tex.gen != info.ImageGeneration {
			if kg == nil {
				if kg, _ = t.KittyGraphics(); kg == nil {
					return
				}
			}
			img := kg.Image(info.ImageID)
			if img == nil {
				continue
			}
			data, err := img.Info()
			if err != nil {
				continue
			}
			px := rgbaPixels(data)
			if px == nil {
				continue
			}
			w, h := int(data.Width), int(data.Height)
			pic := &image.NRGBA{Pix: px, Stride: 4 * w, Rect: image.Rect(0, 0, w, h)}
			tex = &imageTexture{gen: info.ImageGeneration, op: paint.NewImageOp(pic)}
			if m.tex == nil {
				m.tex = map[uint32]*imageTexture{}
			}
			m.tex[info.ImageID] = tex
		}
		tex.used = true
		m.shown = append(m.shown, info)
	}
	for id, tex := range m.tex {
		if !tex.used {
			delete(m.tex, id) // read again if it scrolls back into view
		}
		tex.used = false
	}
	slices.SortStableFunc(m.shown, func(a, b gh.RenderStateImageInfo) int {
		if a.Layer != b.Layer {
			return int(a.Layer) - int(b.Layer)
		}
		return int(a.Z) - int(b.Z)
	})
}

// drawImages draws the pictures over the rows. Programs reckon with cells of
// 8 by 16 pixels, which is what the host says they are; a real cell is taller
// or wider than that, and a picture keeps its shape inside its cells.
func (v *termView) drawImages(gtx layout.Context, cw, ch, sub int) {
	for i := range v.images.shown {
		info := &v.images.shown[i]
		tex := v.images.tex[info.ImageID]
		if tex == nil {
			continue
		}
		s := min(float32(cw)/cellPixelsX, float32(ch)/cellPixelsY)
		at := f32.Pt(float32(int(info.ViewportCol)*cw)+float32(info.CellOffsetX)*s,
			float32(int(info.ViewportRow)*ch+sub)+float32(info.CellOffsetY)*s)
		scale := f32.Pt(float32(info.PixelWidth)*s/float32(info.SourceWidth), float32(info.PixelHeight)*s/float32(info.SourceHeight))
		src := image.Rect(0, 0, int(info.SourceWidth), int(info.SourceHeight))
		func() {
			defer op.Affine(f32.AffineId().Scale(f32.Point{}, scale).Offset(at)).Push(gtx.Ops).Pop()
			defer clip.Rect(src).Push(gtx.Ops).Pop()
			defer op.Offset(image.Pt(-int(info.SourceX), -int(info.SourceY))).Push(gtx.Ops).Pop()
			tex.op.Add(gtx.Ops)
			paint.PaintOp{}.Add(gtx.Ops)
		}()
	}
	if !v.images.next.IsZero() {
		gtx.Execute(op.InvalidateCmd{At: v.images.next})
	}
}

// drawPreedit draws what is being composed over the cells from the cursor on,
// underlined, moved left when it would run past the edge.
func (v *termView) drawPreedit(gtx layout.Context, cw, ch int) {
	if v.preedit.text == "" {
		return
	}
	cells, caret := preeditCells(v.preedit, v.th.TermFg, rgbOf(v.colors.Background))
	x, y := v.preeditAt(len(cells))
	line := termLine{cells: cells}
	d := termView{th: v.th, fb: v.fb, font: v.font, cols: len(cells), colors: v.colors}
	d.drawRow(&line)
	at := image.Pt(x*cw, y*ch+v.subPx())
	paint.FillShape(gtx.Ops, rgbOf(v.colors.Background), clip.Rect(image.Rectangle{Min: at, Max: at.Add(image.Pt(len(cells)*cw, ch))}).Op())
	drawImage(gtx, line.op, at)
	t := max(1, gtx.Dp(1))
	paint.FillShape(gtx.Ops, v.th.Accent, clip.Rect(image.Rect(at.X, at.Y+ch-t, at.X+len(cells)*cw, at.Y+ch)).Op())
	paint.FillShape(gtx.Ops, v.cursorColor(), clip.Rect(image.Rect(at.X+caret*cw, at.Y, at.X+caret*cw+max(1, gtx.Dp(1.5)), at.Y+ch)).Op())
}

func preeditCells(p preedit, fg, bg color.NRGBA) (cells []termCell, caret int) {
	n := 0
	for _, r := range p.text {
		if n == p.caret {
			caret = len(cells)
		}
		n++
		c := termCell{text: string(r), span: uint8(max(1, ansi.StringWidth(string(r)))), fg: fg, bg: bg}
		cells = append(cells, c)
		if c.span == 2 {
			cells = append(cells, termCell{span: 1, skip: true, fg: fg, bg: bg})
		}
	}
	if p.caret >= n {
		caret = len(cells)
	}
	return cells, caret
}

// preeditAt is the cell where n cells of composed text start.
func (v *termView) preeditAt(n int) (x, y int) {
	if !v.cursor.ViewportHasValue {
		return 0, max(0, v.rows-1)
	}
	return max(0, min(int(v.cursor.ViewportX), v.cols-n)), int(v.cursor.ViewportY)
}

// caretCell is the cell the caret is in, of the program or of what is being
// composed.
func (v *termView) caretCell() (x, y int) {
	cells, caret := preeditCells(v.preedit, color.NRGBA{}, color.NRGBA{})
	x, y = v.preeditAt(len(cells))
	return x + caret, y
}
