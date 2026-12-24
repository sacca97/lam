//go:build gui

package app

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg" // pictures in emoji fonts
	"image/png"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"

	fontapi "github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/font/opentype/tables"
	scripts "github.com/go-text/typesetting/language"
	"github.com/go-text/typesetting/shaping"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/math/f32"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// Emoji are drawn in colour from the system's emoji font. Such a font holds
// either pictures (Apple's, and Noto as most distributions ship it) or
// layers of filled shapes (the COLR table: Noto on Fedora, Segoe), which are
// painted here. A sequence, such as a person with a job or a flag, is one
// glyph the font makes of several characters, so the text is shaped first.

// emojiFont is the system's colour font. One goroutine uses it.
type emojiFont struct {
	face   *fontapi.Face
	shaper shaping.HarfbuzzShaper
}

// macEmojiFont and androidEmojiFont are where those systems keep theirs.
const (
	macEmojiFont     = "/System/Library/Fonts/Apple Color Emoji.ttc"
	androidEmojiFont = "/system/fonts/NotoColorEmoji.ttf"
)

// loadEmojiFont reads the system's emoji font: nil when there is none, or
// none in colour. It takes a moment.
func loadEmojiFont() *emojiFont {
	var path string
	var index int
	switch runtime.GOOS {
	case "darwin":
		path = macEmojiFont
	case "android":
		path = androidEmojiFont
	default:
		path, index, _ = fcMatch("emoji:color=true")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return newEmojiFont(data, index)
}

func newEmojiFont(data []byte, index int) *emojiFont {
	face := readableFont(data, index)
	if face == nil {
		return nil
	}
	e := &emojiFont{face: face}
	if e.picture("😀", 16) == nil {
		return nil // not in colour, or in a way that is not known here
	}
	return e
}

// isEmoji reports whether text, a character two cells wide, is to be drawn
// as a picture. The terminal gives two cells to what Unicode shows as one;
// the rest that is wide is East Asian writing, with a few signs that are
// pictures only when asked for (U+FE0F).
func isEmoji(text string) bool {
	if strings.ContainsRune(text, 0xfe0f) {
		return true
	}
	for _, r := range text {
		return (r >= 0x1f000 && r < 0x1fc00 || r >= 0x2300 && r < 0x2c00) && !strings.ContainsRune(text, 0xfe0e)
	}
	return false
}

// picture is text drawn as one picture that fits size by size pixels, nil
// when the font has none for it.
func (e *emojiFont) picture(text string, size int) *image.RGBA {
	gid, ok := e.shape(text)
	if !ok || size <= 0 {
		return nil
	}
	if c, ok := e.face.GlyphDataColor(gid); ok {
		return e.paintLayers(gid, c.Paint, size)
	}
	e.face.SetPpem(uint16(size), uint16(size))
	b, ok := e.face.GlyphDataBitmap(gid)
	if !ok {
		return nil
	}
	return fitPicture(b, size)
}

// shape is the glyph the font has for text. A sequence it does not know
// gives several: the first stands in, as it is the one the rest modify.
func (e *emojiFont) shape(text string) (fontapi.GID, bool) {
	runes := []rune(text)
	// It asks for a picture, which is what this font has: some fonts lack it
	// and would give an empty box.
	runes = slices.DeleteFunc(runes, func(r rune) bool { return r == 0xfe0f && len(runes) == 2 })
	out := e.shaper.Shape(shaping.Input{
		Text: runes, RunEnd: len(runes), Face: e.face, Size: fixed.I(16), Script: scripts.Common, Language: "en",
	})
	for _, g := range out.Glyphs {
		if g.GlyphID != 0 {
			return g.GlyphID, true
		}
	}
	return 0, false
}

// fitPicture is a font's picture scaled to size, keeping its shape.
func fitPicture(b fontapi.GlyphBitmap, size int) *image.RGBA {
	var src image.Image
	var err error
	switch b.Format { //nolint:exhaustive // the others are not colour pictures, or no font uses them for emoji
	case fontapi.PNG:
		src, err = png.Decode(bytes.NewReader(b.Data))
	case fontapi.JPG:
		src, _, err = image.Decode(bytes.NewReader(b.Data))
	default:
		return nil
	}
	if err != nil || src.Bounds().Empty() {
		return nil
	}
	sb := src.Bounds()
	scale := float64(size) / float64(max(sb.Dx(), sb.Dy()))
	w, h := max(1, int(float64(sb.Dx())*scale+0.5)), max(1, int(float64(sb.Dy())*scale+0.5))
	at := image.Pt((size-w)/2, (size-h)/2)
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	xdraw.CatmullRom.Scale(dst, image.Rect(0, 0, w, h).Add(at), src, sb, draw.Src, nil)
	return dst
}

// The COLR table: a glyph is a tree of shapes, fills, and changes of the
// coordinates under them (learn.microsoft.com/typography/opentype/spec/colr).

// colrPainter paints one glyph.
type colrPainter struct {
	face    *fontapi.Face
	palette []tables.ColorRecord
	size    int
	depth   int // of nested paints; a broken font may loop
}

const maxColrDepth = 64

// aff maps font units to pixels: x' = a*x + b*y + c, y' = d*x + e*y + f.
type aff = f32.Aff3

func mulAff(p, q aff) aff { // p after q
	return aff{
		p[0]*q[0] + p[1]*q[3], p[0]*q[1] + p[1]*q[4], p[0]*q[2] + p[1]*q[5] + p[2],
		p[3]*q[0] + p[4]*q[3], p[3]*q[1] + p[4]*q[4], p[3]*q[2] + p[4]*q[5] + p[5],
	}
}

func applyAff(m aff, x, y float32) (float32, float32) {
	return m[0]*x + m[1]*y + m[2], m[3]*x + m[4]*y + m[5]
}

func invertAff(m aff) (aff, bool) {
	det := m[0]*m[4] - m[1]*m[3]
	if det == 0 || det != det {
		return aff{}, false
	}
	return aff{
		m[4] / det, -m[1] / det, (m[1]*m[5] - m[2]*m[4]) / det,
		-m[3] / det, m[0] / det, (m[2]*m[3] - m[0]*m[5]) / det,
	}, true
}

// paintLayers paints a glyph so that it fills size pixels, centred.
func (e *emojiFont) paintLayers(gid fontapi.GID, root tables.PaintTable, size int) *image.RGBA {
	if len(e.face.CPAL) == 0 {
		return nil
	}
	x0, y0, x1, y1 := e.bounds(gid)
	if x1 <= x0 || y1 <= y0 {
		return nil
	}
	scale := float32(size) / max(x1-x0, y1-y0)
	p := &colrPainter{face: e.face, palette: e.face.CPAL[0], size: size}
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	p.paint(dst, root, aff{
		scale, 0, float32(size)/2 - scale*(x0+x1)/2,
		0, -scale, float32(size)/2 + scale*(y0+y1)/2,
	})
	return dst
}

// bounds is the box a glyph is painted in, in font units: the one the font
// gives it, else the line it stands in.
func (e *emojiFont) bounds(gid fontapi.GID) (x0, y0, x1, y1 float32) {
	if box, ok := e.face.COLR.ClipList.Search(tables.GlyphID(gid)); ok {
		switch b := box.(type) {
		case tables.ClipBoxFormat1:
			return float32(b.XMin), float32(b.YMin), float32(b.XMax), float32(b.YMax)
		case tables.ClipBoxFormat2:
			return float32(b.XMin), float32(b.YMin), float32(b.XMax), float32(b.YMax)
		}
	}
	ext, _ := e.face.FontHExtents()
	return 0, ext.Descender, e.face.HorizontalAdvance(gid), ext.Ascender
}

func (p *colrPainter) color(index uint16, alpha float32) color.NRGBA {
	if int(index) >= len(p.palette) { // 0xffff is the colour of the text
		return color.NRGBA{A: uint8(alpha * 255)}
	}
	c := p.palette[index]
	return color.NRGBA{R: c.Red, G: c.Green, B: c.Blue, A: uint8(float32(c.Alpha)*alpha + 0.5)}
}

// paint draws a paint and all under it over dst.
func (p *colrPainter) paint(dst *image.RGBA, t tables.PaintTable, m aff) {
	if p.depth++; p.depth > maxColrDepth {
		p.depth--
		return
	}
	defer func() { p.depth-- }()
	if m2, under, ok := paintTransform(t); ok {
		p.paint(dst, under, mulAff(m, m2))
		return
	}
	switch t := t.(type) {
	case tables.PaintColrLayers:
		layers, err := p.face.COLR.LayerList.Resolve(t)
		if err != nil {
			return
		}
		for _, l := range layers {
			p.paint(dst, l, m)
		}
	case tables.PaintColrLayersResolved: // version 0: shapes in plain colours
		for _, l := range t {
			if mask := p.shape(l.GlyphID, m); mask != nil {
				draw.DrawMask(dst, dst.Rect, image.NewUniform(p.color(l.PaletteIndex, 1)), image.Point{}, mask, image.Point{}, draw.Over)
			}
		}
	case tables.PaintColrGlyph:
		if under, ok := p.face.COLR.Search(tables.GlyphID(t.GlyphID)); ok {
			p.paint(dst, under, m)
		}
	case tables.PaintGlyph:
		mask := p.shape(tables.GlyphID(t.GlyphID), m)
		if mask == nil {
			return
		}
		if fill := p.fill(t.Paint, m); fill != nil {
			draw.DrawMask(dst, dst.Rect, fill, image.Point{}, mask, image.Point{}, draw.Over)
			return
		}
		layer := image.NewRGBA(dst.Rect)
		p.paint(layer, t.Paint, m)
		draw.DrawMask(dst, dst.Rect, layer, image.Point{}, mask, image.Point{}, draw.Over)
	case tables.PaintComposite:
		back, src := image.NewRGBA(dst.Rect), image.NewRGBA(dst.Rect)
		p.paint(back, t.BackdropPaint, m)
		p.paint(src, t.SourcePaint, m)
		composite(back, src, t.CompositeMode)
		draw.Draw(dst, dst.Rect, back, image.Point{}, draw.Over)
	default:
		if fill := p.fill(t, m); fill != nil {
			draw.Draw(dst, dst.Rect, fill, image.Point{}, draw.Over)
		}
	}
}

// shape is the coverage of a glyph's outline.
func (p *colrPainter) shape(gid tables.GlyphID, m aff) image.Image {
	o, ok := p.face.GlyphDataOutline(fontapi.GID(gid))
	if !ok || len(o.Segments) == 0 {
		return nil
	}
	z := vector.NewRasterizer(p.size, p.size)
	// Kept near the picture: the rasterizer is slow far outside it.
	lim := float32(4 * p.size)
	at := func(s opentype.SegmentPoint) (float32, float32) {
		x, y := applyAff(m, s.X, s.Y)
		return min(max(x, -lim), lim), min(max(y, -lim), lim)
	}
	for _, s := range o.Segments {
		x, y := at(s.Args[0])
		switch s.Op {
		case opentype.SegmentOpMoveTo:
			z.ClosePath()
			z.MoveTo(x, y)
		case opentype.SegmentOpLineTo:
			z.LineTo(x, y)
		case opentype.SegmentOpQuadTo:
			x1, y1 := at(s.Args[1])
			z.QuadTo(x, y, x1, y1)
		case opentype.SegmentOpCubeTo:
			x1, y1 := at(s.Args[1])
			x2, y2 := at(s.Args[2])
			z.CubeTo(x, y, x1, y1, x2, y2)
		}
	}
	z.ClosePath()
	mask := image.NewAlpha(image.Rect(0, 0, p.size, p.size))
	z.Draw(mask, mask.Rect, image.Opaque, image.Point{})
	return mask
}

// paintTransform is the change of coordinates a paint makes and what it
// holds. The values a variable font would move are taken as they stand.
func paintTransform(t tables.PaintTable) (aff, tables.PaintTable, bool) {
	around := func(m aff, x, y int16) aff {
		cx, cy := float32(x), float32(y)
		return mulAff(aff{1, 0, cx, 0, 1, cy}, mulAff(m, aff{1, 0, -cx, 0, 1, -cy}))
	}
	scale := func(x, y float32) aff { return aff{x, 0, 0, 0, y, 0} }
	rotate := func(a float32) aff {
		s, c := math.Sincos(float64(a) * math.Pi)
		return aff{float32(c), -float32(s), 0, float32(s), float32(c), 0}
	}
	skew := func(x, y float32) aff {
		return aff{1, -float32(math.Tan(float64(x) * math.Pi)), 0, float32(math.Tan(float64(y) * math.Pi)), 1, 0}
	}
	f := func(c tables.Fixed214) float32 { return float32(c) / (1 << 14) }
	switch t := t.(type) {
	case tables.PaintTransform:
		a := t.Transform
		return aff{a.Xx, a.Xy, a.Dx, a.Yx, a.Yy, a.Dy}, t.Paint, true
	case tables.PaintVarTransform:
		a := t.Transform
		return aff{a.Xx, a.Xy, a.Dx, a.Yx, a.Yy, a.Dy}, t.Paint, true
	case tables.PaintTranslate:
		return aff{1, 0, float32(t.Dx), 0, 1, float32(t.Dy)}, t.Paint, true
	case tables.PaintVarTranslate:
		return aff{1, 0, float32(t.Dx), 0, 1, float32(t.Dy)}, t.Paint, true
	case tables.PaintScale:
		return scale(f(t.ScaleX), f(t.ScaleY)), t.Paint, true
	case tables.PaintVarScale:
		return scale(f(t.ScaleX), f(t.ScaleY)), t.Paint, true
	case tables.PaintScaleAroundCenter:
		return around(scale(f(t.ScaleX), f(t.ScaleY)), t.CenterX, t.CenterY), t.Paint, true
	case tables.PaintVarScaleAroundCenter:
		return around(scale(f(t.ScaleX), f(t.ScaleY)), t.CenterX, t.CenterY), t.Paint, true
	case tables.PaintScaleUniform:
		return scale(f(t.Scale), f(t.Scale)), t.Paint, true
	case tables.PaintVarScaleUniform:
		return scale(f(t.Scale), f(t.Scale)), t.Paint, true
	case tables.PaintScaleUniformAroundCenter:
		return around(scale(f(t.Scale), f(t.Scale)), t.CenterX, t.CenterY), t.Paint, true
	case tables.PaintVarScaleUniformAroundCenter:
		return around(scale(f(t.Scale), f(t.Scale)), t.CenterX, t.CenterY), t.Paint, true
	case tables.PaintRotate:
		return rotate(f(t.Angle)), t.Paint, true
	case tables.PaintVarRotate:
		return rotate(f(t.Angle)), t.Paint, true
	case tables.PaintRotateAroundCenter:
		return around(rotate(f(t.Angle)), t.CenterX, t.CenterY), t.Paint, true
	case tables.PaintVarRotateAroundCenter:
		return around(rotate(f(t.Angle)), t.CenterX, t.CenterY), t.Paint, true
	case tables.PaintSkew:
		return skew(f(t.XSkewAngle), f(t.YSkewAngle)), t.Paint, true
	case tables.PaintVarSkew:
		return skew(f(t.XSkewAngle), f(t.YSkewAngle)), t.Paint, true
	case tables.PaintSkewAroundCenter:
		return around(skew(f(t.XSkewAngle), f(t.YSkewAngle)), t.CenterX, t.CenterY), t.Paint, true
	case tables.PaintVarSkewAroundCenter:
		return around(skew(f(t.XSkewAngle), f(t.YSkewAngle)), t.CenterX, t.CenterY), t.Paint, true
	}
	return aff{}, nil, false
}

// fill is a plain colour or a gradient, under any changes of coordinates,
// nil when t is something else.
func (p *colrPainter) fill(t tables.PaintTable, m aff) image.Image {
	for range maxColrDepth {
		m2, under, ok := paintTransform(t)
		if !ok {
			break
		}
		t, m = under, mulAff(m, m2)
	}
	stops := func(l tables.VarColorLine) tables.ColorLine {
		out := tables.ColorLine{Extend: l.Extend}
		for _, s := range l.ColorStops {
			out.ColorStops = append(out.ColorStops, tables.ColorStop{StopOffset: s.StopOffset, PaletteIndex: s.PaletteIndex, Alpha: s.Alpha})
		}
		return out
	}
	f := func(c tables.Fixed214) float32 { return float32(c) / (1 << 14) }
	switch t := t.(type) {
	case tables.PaintSolid:
		return image.NewUniform(p.color(t.PaletteIndex, f(t.Alpha)))
	case tables.PaintVarSolid:
		return image.NewUniform(p.color(t.PaletteIndex, f(t.Alpha)))
	case tables.PaintLinearGradient:
		return p.gradient(t.ColorLine, m, linearGradient(t.X0, t.Y0, t.X1, t.Y1, t.X2, t.Y2))
	case tables.PaintVarLinearGradient:
		return p.gradient(stops(t.ColorLine), m, linearGradient(t.X0, t.Y0, t.X1, t.Y1, t.X2, t.Y2))
	case tables.PaintRadialGradient:
		return p.gradient(t.ColorLine, m, radialGradient(t.X0, t.Y0, t.Radius0, t.X1, t.Y1, t.Radius1))
	case tables.PaintVarRadialGradient:
		return p.gradient(stops(t.ColorLine), m, radialGradient(t.X0, t.Y0, t.Radius0, t.X1, t.Y1, t.Radius1))
	case tables.PaintSweepGradient:
		return p.gradient(t.ColorLine, m, sweepGradient(t.CenterX, t.CenterY, f(t.StartAngle), f(t.EndAngle)))
	case tables.PaintVarSweepGradient:
		return p.gradient(stops(t.ColorLine), m, sweepGradient(t.CenterX, t.CenterY, f(t.StartAngle), f(t.EndAngle)))
	}
	return nil
}

// A gradient gives a point's place on its line of colours; ok is false where
// it paints nothing.
type gradientAt func(x, y float32) (t float32, ok bool)

// linearGradient runs from p0 to p1; its bands lie along p0 to p2.
func linearGradient(ax, ay, bx, by, cx, cy int16) gradientAt {
	x0, y0 := float32(ax), float32(ay)
	dx, dy := float32(bx)-x0, float32(by)-y0
	if ex, ey := float32(cx)-x0, float32(cy)-y0; ex != 0 || ey != 0 {
		// The part of p0 to p1 that is square to the bands.
		k := (dx*ey - dy*ex) / (ex*ex + ey*ey)
		dx, dy = k*ey, -k*ex
	}
	n := dx*dx + dy*dy
	return func(x, y float32) (float32, bool) {
		if n == 0 {
			return 0, false
		}
		return ((x-x0)*dx + (y-y0)*dy) / n, true
	}
}

// radialGradient runs from one circle to another, as a cone seen from above.
func radialGradient(ax, ay int16, ar uint16, bx, by int16, br uint16) gradientAt {
	x0, y0, r0 := float64(ax), float64(ay), float64(ar)
	dx, dy, dr := float64(bx)-x0, float64(by)-y0, float64(br)-r0
	a := dx*dx + dy*dy - dr*dr
	return func(px, py float32) (float32, bool) {
		x, y := float64(px)-x0, float64(py)-y0
		b := x*dx + y*dy + r0*dr
		c := x*x + y*y - r0*r0
		var roots [2]float64
		if math.Abs(a) < 1e-6 {
			if b == 0 {
				return 0, false
			}
			roots = [2]float64{c / (2 * b), c / (2 * b)}
		} else {
			d := b*b - a*c
			if d < 0 {
				return 0, false
			}
			s := math.Sqrt(d)
			roots = [2]float64{max((b+s)/a, (b-s)/a), min((b+s)/a, (b-s)/a)}
		}
		for _, t := range roots {
			if r0+t*dr >= 0 { // the later circle is on top
				return float32(t), true
			}
		}
		return 0, false
	}
}

// sweepGradient turns about a point, counter-clockwise.
func sweepGradient(cx, cy int16, start, end float32) gradientAt {
	x0, y0 := float64(cx), float64(cy)
	from, to := float64(start+1)*180, float64(end+1)*180
	return func(x, y float32) (float32, bool) {
		if from == to {
			return 0, false
		}
		a := math.Atan2(float64(y)-y0, float64(x)-x0) * 180 / math.Pi
		if a < 0 {
			a += 360
		}
		return float32((a - from) / (to - from)), true
	}
}

// gradient is the picture of a gradient.
func (p *colrPainter) gradient(line tables.ColorLine, m aff, at gradientAt) image.Image {
	inv, ok := invertAff(m)
	if !ok || len(line.ColorStops) == 0 {
		return image.Transparent
	}
	type stop struct {
		at float32
		c  [4]float32 // premultiplied
	}
	stops := make([]stop, len(line.ColorStops))
	for i, s := range line.ColorStops {
		c := p.color(s.PaletteIndex, float32(s.Alpha)/(1<<14))
		a := float32(c.A) / 255
		stops[i] = stop{float32(s.StopOffset) / (1 << 14), [4]float32{float32(c.R) * a, float32(c.G) * a, float32(c.B) * a, float32(c.A)}}
	}
	slices.SortStableFunc(stops, func(a, b stop) int {
		switch {
		case a.at < b.at:
			return -1
		case a.at > b.at:
			return 1
		}
		return 0
	})
	first, last := stops[0], stops[len(stops)-1]
	span := last.at - first.at
	colorAt := func(t float32) [4]float32 {
		if span > 0 && line.Extend != tables.ExtendPad {
			u := (t - first.at) / span
			n := float32(math.Floor(float64(u)))
			u -= n
			if line.Extend == tables.ExtendReflect && int(n)&1 != 0 {
				u = 1 - u
			}
			t = first.at + u*span
		}
		if t <= first.at {
			return first.c
		}
		for i := 1; i < len(stops); i++ {
			if a, b := stops[i-1], stops[i]; t < b.at {
				k := (t - a.at) / (b.at - a.at)
				var c [4]float32
				for j := range c {
					c[j] = a.c[j] + (b.c[j]-a.c[j])*k
				}
				return c
			}
		}
		return last.c
	}
	img := image.NewRGBA(image.Rect(0, 0, p.size, p.size))
	for y := range p.size {
		for x := range p.size {
			fx, fy := applyAff(inv, float32(x)+0.5, float32(y)+0.5)
			t, ok := at(fx, fy)
			if !ok {
				continue
			}
			c := colorAt(t)
			i := img.PixOffset(x, y)
			for j := range c {
				img.Pix[i+j] = uint8(c[j] + 0.5)
			}
		}
	}
	return img
}

// composite combines src with back, into back. The rare modes that work on
// hue and saturation are taken as plain painting over.
func composite(back, src *image.RGBA, mode tables.CompositeMode) {
	for i := 0; i < len(back.Pix); i += 4 {
		s, b := src.Pix[i:i+4:i+4], back.Pix[i:i+4:i+4]
		sa, ba := float32(s[3])/255, float32(b[3])/255
		var fs, fb float32 // how much of each is kept
		var mixed func(s, b float32) float32
		switch mode {
		case tables.CompositeClear:
		case tables.CompositeSrc:
			fs = 1
		case tables.CompositeDest:
			fb = 1
		case tables.CompositeDestOver:
			fs, fb = 1-ba, 1
		case tables.CompositeSrcIn:
			fs = ba
		case tables.CompositeDestIn:
			fb = sa
		case tables.CompositeSrcOut:
			fs = 1 - ba
		case tables.CompositeDestOut:
			fb = 1 - sa
		case tables.CompositeSrcAtop:
			fs, fb = ba, 1-sa
		case tables.CompositeDestAtop:
			fs, fb = 1-ba, sa
		case tables.CompositeXor:
			fs, fb = 1-ba, 1-sa
		case tables.CompositePlus:
			fs, fb = 1, 1
		default:
			fs, fb = 1, 1-sa
			mixed = blendMode(mode)
		}
		for j := range 4 {
			sc, bc := float32(s[j])/255, float32(b[j])/255
			v := sc*fs + bc*fb
			if mixed != nil && j < 3 && sa > 0 && ba > 0 {
				v = sc*(1-ba) + bc*(1-sa) + sa*ba*mixed(sc/sa, bc/ba)
			}
			b[j] = uint8(min(max(v, 0), 1)*255 + 0.5)
		}
	}
}

// blendMode mixes a colour with the one behind it, nil for the modes that
// are not known here.
func blendMode(mode tables.CompositeMode) func(s, b float32) float32 {
	multiply := func(s, b float32) float32 { return s * b }
	screen := func(s, b float32) float32 { return s + b - s*b }
	hard := func(s, b float32) float32 {
		if s <= 0.5 {
			return multiply(2*s, b)
		}
		return screen(2*s-1, b)
	}
	switch mode { //nolint:exhaustive // the rest is plain painting over
	case tables.CompositeMultiply:
		return multiply
	case tables.CompositeScreen:
		return screen
	case tables.CompositeHardLight:
		return hard
	case tables.CompositeOverlay:
		return func(s, b float32) float32 { return hard(b, s) }
	case tables.CompositeDarken:
		return func(s, b float32) float32 { return min(s, b) }
	case tables.CompositeLighten:
		return func(s, b float32) float32 { return max(s, b) }
	case tables.CompositeDifference:
		return func(s, b float32) float32 { return abs32(s - b) }
	case tables.CompositeExclusion:
		return func(s, b float32) float32 { return s + b - 2*s*b }
	}
	return nil
}
