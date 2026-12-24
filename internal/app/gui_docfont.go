//go:build gui

package app

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"runtime"
	"sync"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/font/gofont"
	giofont "gioui.org/font/opentype"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	fontapi "github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/font/opentype"
	"golang.org/x/image/math/fixed"
)

// The text of files is drawn in the window's own fonts: the interface's for
// a markdown page, the terminal's for code. Letters and emoji those lack come
// from the system's fonts. Finding all these takes a moment, so it is done
// off the UI goroutine, once, before the first file is shown.

const docMonoFace font.Typeface = "Mono"

type docShapeKey struct {
	s                  string
	px                 float32
	bold, italic, mono bool
}

type docShaped struct {
	gl []text.Glyph
	w  float32
}

// docFonts shapes the text of files, keeping what it shaped recently.
type docFonts struct {
	shaper   *text.Shaper
	now, old map[docShapeKey]docShaped
	emoji    map[docEmojiKey]paint.ImageOp
}

type docEmojiKey struct {
	text string
	px   int
}

// drawDocEmoji draws an emoji of a page in the middle of r, false when there
// is no picture of it (yet).
func (g *guiApp) drawDocEmoji(gtx layout.Context, it mdItem, r image.Rectangle) bool {
	k := docEmojiKey{it.Text, int(it.Size*1.2 + 0.5)}
	img, ok := g.docFonts.emoji[k]
	if !ok {
		f := g.fb.emojiFont()
		if f == nil {
			return false
		}
		if pic := f.picture(it.Text, k.px); pic != nil {
			img = paint.NewImageOp(pic)
		}
		if g.docFonts.emoji == nil || len(g.docFonts.emoji) >= 512 {
			g.docFonts.emoji = map[docEmojiKey]paint.ImageOp{}
		}
		g.docFonts.emoji[k] = img
	}
	if img == (paint.ImageOp{}) {
		return false
	}
	drawImage(gtx, img, image.Pt((r.Min.X+r.Max.X-k.px)/2, (r.Min.Y+r.Max.Y-k.px)/2))
	return true
}

// docShaperOnce is the shaper of the text of files, made the first time.
var docShaperOnce = sync.OnceValue(func() *text.Shaper { return newDocShaper(true) })

// newDocShaper makes the shaper; it may then be used by one goroutine.
func newDocShaper(system bool) *text.Shaper {
	var faces []font.FontFace
	add := func(data []byte, f font.Font) {
		if face, err := giofont.Parse(data); err == nil {
			faces = append(faces, font.FontFace{Font: f, Face: face})
		}
	}
	regular := uiFontFiles()
	for _, data := range regular {
		if face, err := giofont.Parse(data); err == nil {
			f := face.Font()
			f.Typeface = uiTypeface
			faces = append(faces, font.FontFace{Font: f, Face: face})
		}
	}
	// One file with every weight in it is only its regular one until asked.
	if len(faces) == 1 {
		faces = append(faces, boldOf(regular[0], font.Regular)...)
	}
	for i, data := range uiItalicFiles() {
		add(data, font.Font{Typeface: uiTypeface, Style: font.Italic, Weight: [2]font.Weight{font.Normal, font.Bold}[i]})
		if i == 0 {
			faces = append(faces, boldOf(data, font.Italic)...)
		}
	}
	for i, name := range []string{"Regular", "Bold", "Italic", "BoldItalic"} {
		if data, err := bundledFonts.ReadFile("fonts/JetBrainsMono-" + name + ".ttf"); err == nil {
			f := font.Font{Typeface: docMonoFace}
			if i&1 != 0 {
				f.Weight = font.Bold
			}
			if i&2 != 0 {
				f.Style = font.Italic
			}
			add(data, f)
		}
	}
	faces = append(faces, gofont.Collection()...)
	opts := []text.ShaperOption{text.WithCollection(faces)}
	if !system {
		opts = append(opts, text.NoSystemFonts())
	}
	s := text.NewShaper(opts...)
	// The first text laid out is what reads the list of the system's fonts.
	s.LayoutString(text.Parameters{Font: font.Font{Typeface: uiTypeface}, PxPerEm: fixed.I(16), MaxLines: 1, MaxWidth: 1 << 20}, "a")
	for _, ok := s.NextGlyph(); ok; _, ok = s.NextGlyph() {
	}
	return s
}

// weightedFace is a variable font at a weight.
type weightedFace struct {
	font   *fontapi.Font
	weight float32
}

func (w weightedFace) Face() *fontapi.Face {
	f := fontapi.NewFace(w.font)
	f.SetVariations([]fontapi.Variation{{Tag: opentype.MustNewTag("wght"), Value: w.weight}})
	return f
}

// boldOf is a variable font's semibold; none when its weight is fixed.
func boldOf(data []byte, style font.Style) []font.FontFace {
	face, err := giofont.Parse(data) // of its own: the shaper tells faces apart by their font
	if err != nil {
		return nil
	}
	w := weightedFace{face.Face().Font, 650}
	for _, c := range w.Face().Coords() {
		if c != 0 { // it moved
			return []font.FontFace{{Font: font.Font{Typeface: uiTypeface, Style: style, Weight: font.SemiBold}, Face: w}}
		}
	}
	return nil
}

// uiItalicFiles are the interface font's italic and bold italic, or as many
// of them, in that order, as there are.
func uiItalicFiles() [][]byte {
	read := func(p string) []byte { data, _ := os.ReadFile(p); return data }
	if runtime.GOOS == "darwin" {
		if data := read("/System/Library/Fonts/SFNSItalic.ttf"); data != nil {
			return [][]byte{data}
		}
		return nil
	}
	family := desktopFont()
	if family == "" {
		family = "sans-serif"
	}
	regular, _, _ := fcMatch(family)
	var files [][]byte
	last := regular
	for _, style := range []string{":slant=italic", ":weight=bold:slant=italic"} {
		p, _, _ := fcMatch(family + style)
		if p == "" || p == last {
			break
		}
		data := read(p)
		if data == nil || bytes.Equal(data, read(regular)) {
			break
		}
		files, last = append(files, data), p
	}
	return files
}

func (g *guiApp) docShape(s string, px float32, bold, italic, mono bool) docShaped {
	d := &g.docFonts
	k := docShapeKey{s, px, bold, italic, mono}
	if v, ok := d.now[k]; ok {
		return v
	}
	v, ok := d.old[k]
	if !ok {
		f := font.Font{Typeface: uiTypeface}
		if mono {
			f.Typeface = docMonoFace
		}
		if bold {
			f.Weight = font.SemiBold
			if mono {
				f.Weight = font.Bold
			}
		}
		if italic {
			f.Style = font.Italic
		}
		d.shaper.LayoutString(text.Parameters{Font: f, PxPerEm: fixed.Int26_6(px * 64), MaxLines: 1, MaxWidth: 1 << 20}, s)
		for gl, ok := d.shaper.NextGlyph(); ok; gl, ok = d.shaper.NextGlyph() {
			v.gl = append(v.gl, gl)
			v.w = max(v.w, float32(gl.X+gl.Advance)/64)
		}
	}
	if d.now == nil || len(d.now) > 8192 {
		d.old, d.now = d.now, map[docShapeKey]docShaped{}
	}
	d.now[k] = v
	return v
}

// paintDoc draws shaped text from x, with its baseline at y. Emoji are
// pictures, drawn as they are.
func (g *guiApp) paintDoc(gtx layout.Context, s docShaped, x float32, y int, c color.NRGBA) {
	if len(s.gl) == 0 {
		return
	}
	defer op.Affine(f32.AffineId().Offset(f32.Pt(x, float32(y)))).Push(gtx.Ops).Pop()
	outline := clip.Outline{Path: g.docFonts.shaper.Shape(s.gl)}.Op().Push(gtx.Ops)
	paint.ColorOp{Color: c}.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
	outline.Pop()
	if call := g.docFonts.shaper.Bitmaps(s.gl); call != (op.CallOp{}) {
		call.Add(gtx.Ops)
	}
}
