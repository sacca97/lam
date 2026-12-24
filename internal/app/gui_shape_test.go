//go:build gui

package app

import (
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func cellsOf(s string) []termCell {
	var cells []termCell
	for _, r := range s {
		cells = append(cells, termCell{text: string(r), span: 1})
	}
	return cells
}

// The bundled font joins the signs of code, in the cells they have, and
// leaves the rest as it is.
func TestLigatures(t *testing.T) {
	f := newTermFont(16, newFallbackFonts(nil))
	defer f.close()
	for _, s := range []string{"=>", "!=", "->", "<=", "==="} {
		g, n := f.ligature(cellsOf(s + " a"))
		if g == nil || n != len(s) {
			t.Errorf("%q did not join (%d cells)", s, n)
			continue
		}
		if r := g.mask.Rect.Add(g.off); r.Min.X < -f.cellW/2 || r.Max.X > len(s)*f.cellW+f.cellW/2 {
			t.Errorf("%q is drawn at %v, outside its cells", s, r)
		}
	}
	for s, want := range map[string]int{"()": 2, "#x": 1, "={": 2} {
		if g, n := f.ligature(cellsOf(s)); g != nil || n != want {
			t.Errorf("%q joined, or %d cells, want %d", s, n, want)
		}
	}
	// Another colour ends the run: each part keeps its own.
	cells := cellsOf("=>")
	cells[1].fg.R = 200
	if g, _ := f.ligature(cells); g != nil {
		t.Error("two colours joined")
	}
}

// Emoji are coloured pictures, a sequence is one of them, and writing two
// cells wide is not taken for one.
func TestEmojiArePictures(t *testing.T) {
	fb := newFallbackFonts(nil)
	fb.emojiFont()
	for i := 0; fb.emojiFont() == nil; i++ {
		if i > 200 {
			t.Skip("no colour emoji font here")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f := newTermFont(16, fb)
	defer f.close()
	seen := map[string]bool{}
	for _, s := range []string{"😀", "👩", "👩‍💻", "🇮🇹", "🇫🇷", "❤️", "✅"} {
		g := f.glyph(s, styleRegular, 2)
		if g == nil || g.img == nil {
			t.Errorf("%s is not a picture", s)
			continue
		}
		if r := g.img.Rect.Add(g.off); !r.In(image.Rect(0, 0, 2*f.cellW, f.cellH)) {
			t.Errorf("%s is drawn at %v, outside its cells", s, r)
		}
		if seen[string(g.img.Pix)] {
			t.Errorf("%s looks as one before it", s)
		}
		seen[string(g.img.Pix)] = true
	}
	for _, s := range []string{"日", "한", "㊗", "Ａ", "⌚︎"} {
		if isEmoji(s) {
			t.Errorf("%s is taken for an emoji", s)
		}
	}
}

func TestScanMono(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"Regular", "Bold", "Italic"} {
		data, err := bundledFonts.ReadFile("fonts/JetBrainsMono-" + n + ".ttf")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n+".ttf"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "broken.ttf"), []byte("no"), 0o600)
	f, ok := scanMono([]string{dir, filepath.Join(dir, "none")})[bundledFontName]
	if !ok || filepath.Base(f[styleBold].path) != "Bold.ttf" || filepath.Base(f[styleItalic].path) != "Italic.ttf" || f[styleBoldItalic].path != "" {
		t.Fatalf("found %v", f)
	}
}
