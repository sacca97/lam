//go:build gui

package app

import (
	"image"
	"os"
	"strings"
	"sync"

	fontapi "github.com/go-text/typesetting/font"
	scripts "github.com/go-text/typesetting/language"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
)

// Fonts for code join some characters into one sign: => != <= |> and the
// like. The font says which: a run of signs is shaped, and drawn joined only
// where that gave other glyphs than the characters have by themselves. Each
// still takes as many cells as it has characters.

// ligatureSigns are the characters fonts for code join.
const ligatureSigns = "!#$%&*+-./:;<=>?@\\^_|~[]{}()"

// maxLigature is the longest run looked at as one.
const maxLigature = 32

func ligates(text string) bool { return len(text) == 1 && strings.Contains(ligatureSigns, text) }

// shapeFace is a font file as the shaper reads it, made when first needed.
type shapeFace struct {
	once sync.Once
	face *fontapi.Face
}

func (f *fontFile) shaped() *fontapi.Face {
	f.shape.once.Do(func() {
		data := f.data
		if len(data) == 0 {
			data, _ = os.ReadFile(f.path)
		}
		f.shape.face = readableFont(data, f.index)
	})
	return f.shape.face
}

// codeShaper shapes the runs of signs; only the UI goroutine draws.
var codeShaper shaping.HarfbuzzShaper

// ligature is the run of signs that cells begin with, drawn as the font joins
// them, and how many cells it is. The mask is nil when nothing in it joins.
func (t *termFont) ligature(cells []termCell) (*glyphMask, int) {
	n := 1
	first := cells[0]
	for n < len(cells) && n < maxLigature && ligates(cells[n].text) && cells[n].style == first.style && cells[n].fg == first.fg {
		n++
	}
	if n < 2 {
		return nil, 1
	}
	var buf [maxLigature]byte
	for i := range n {
		buf[i] = cells[i].text[0]
	}
	if g, ok := t.ligatures[glyphKey{string(buf[:n]), first.style, uint8(n)}]; ok {
		return g, n
	}
	if len(t.ligatures) >= 4096 {
		clear(t.ligatures)
	}
	text := string(buf[:n])
	g := t.join(text, first.style)
	t.ligatures[glyphKey{text, first.style, uint8(n)}] = g
	return g, n
}

// join draws text as the font joins it, nil when it does not.
func (t *termFont) join(text string, style uint8) *glyphMask {
	face := t.files[style].shaped()
	if face == nil {
		return nil
	}
	runes := []rune(text)
	out := codeShaper.Shape(shaping.Input{
		Text: runes, RunEnd: len(runes), Face: face, Size: fixed.Int26_6(t.px * 64), Script: scripts.Latin, Language: "en",
	})
	joined := len(out.Glyphs) != len(runes)
	for _, g := range out.Glyphs {
		if plain, ok := face.NominalGlyph(runes[min(g.TextIndex(), len(runes)-1)]); !ok || plain != g.GlyphID {
			joined = true
		}
	}
	if !joined {
		return nil
	}
	pad := t.cellW
	dst := image.NewAlpha(image.Rect(0, 0, t.cellW*len(runes)+2*pad, t.cellH))
	for _, g := range out.Glyphs {
		// Placed by the cell of its character, as the rest of the row is, not
		// by the font's own unrounded widths.
		x := pad + g.TextIndex()*t.cellW + g.XOffset.Round()
		if !t.faces[style].drawIndex(dst, uint32(g.GlyphID), x, t.baseline-g.YOffset.Round()) {
			return nil
		}
	}
	ink := alphaBounds(dst)
	if ink.Empty() {
		return nil
	}
	dst.Pix = dst.Pix[dst.PixOffset(ink.Min.X, ink.Min.Y):]
	dst.Rect = ink
	return &glyphMask{mask: dst, off: image.Pt(-pad, 0)}
}
