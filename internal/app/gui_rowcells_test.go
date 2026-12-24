//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"gioui.org/op/paint"
	gh "go.mitchellh.com/libghostty"
)

// refRow reads a row with libghostty's own calls, one cell at a time.
func refRow(t *testing.T, v *termView) []termCell {
	t.Helper()
	if err := v.ri.Cells(v.rc); err != nil {
		t.Fatal(err)
	}
	var out []termCell
	tail := false
	for v.rc.Next() {
		c := termCell{span: 1, fg: rgbOf(v.colors.Foreground), bg: rgbOf(v.colors.Background)}
		text, err := v.rc.AppendGraphemes(nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.text = string(text); strings.HasPrefix(c.text, imagePlaceholder) {
			c.text = ""
		}
		raw, err := v.rc.Raw()
		if err != nil {
			t.Fatal(err)
		}
		if wide, _ := raw.Wide(); wide == gh.CellWideWide && c.text != "" {
			c.span = 2
		}
		c.skip = tail && c.text == ""
		tail = c.span == 2
		var st gh.RenderCellStyle
		if err := v.rc.StyleInto(&st); err != nil {
			t.Fatal(err)
		}
		if st.HasForeground {
			c.fg = rgbOf(st.Foreground)
		}
		if st.HasBackground {
			c.bg = rgbOf(st.Background)
		}
		want := 3.0
		if st.HasStyling {
			if st.Bold {
				c.style |= styleBold
			}
			if st.Italic {
				c.style |= styleItalic
			}
			if st.Inverse {
				c.fg, c.bg = c.bg, c.fg
			}
			if st.Faint {
				c.fg, want = mix(c.fg, c.bg, 0.45), 2
			}
			c.strike = st.Strikethrough
			if st.Underline {
				full, err := v.rc.Style()
				if err != nil {
					t.Fatal(err)
				}
				c.ul, c.ulColor = full.Underline(), c.fg
				switch u := full.UnderlineColor(); u.Tag {
				case gh.StyleColorRGB:
					c.ulColor = rgbOf(u.RGB)
				case gh.StyleColorPalette:
					c.ulColor = rgbOf(v.colors.Palette[u.Palette])
				case gh.StyleColorNone:
				}
			}
		}
		if c.text != "" && c.fg != c.bg {
			c.fg = v.contrast.legible(c.fg, c.bg, want)
		}
		out = append(out, c)
	}
	return out
}

// Rows read in one call are what libghostty says cell by cell, whatever is
// in them.
func TestRowsAreReadWhole(t *testing.T) {
	e := testPane(t, 60, 20)
	g := newTestApp(t, e)
	v := g.focusedPane().view
	v.setFont(newTermFont(14, g.fb))
	rnd := rand.New(rand.NewPCG(1, 2))
	texts := []string{"a", " ", "Z~", "é", "漢字", "👩‍👩‍👧‍👦", "e\u0301\u0302\u0303", "│─", "🇮🇹", imagePlaceholder, "\x1b[3C", "\x1b[K", "a" + strings.Repeat("\u0301", 40)}
	styles := []string{"0", "1", "2", "3", "4", "4:3", "4:5;58:5:9", "4:2;58:2::1:2:3", "7", "8", "9", "31", "97", "48;5;200", "38;2;9;8;7", "48;2;200;210;220", "41", "2;7;44"}
	for round := range 40 {
		var s strings.Builder
		s.WriteString("\x1b[H\x1b[2J")
		for range 400 {
			fmt.Fprintf(&s, "\x1b[%sm%s", styles[rnd.IntN(len(styles))], texts[rnd.IntN(len(texts))])
		}
		e.em.Write([]byte(s.String()))
		v.update()
		if err := v.rs.RowIterator(v.ri); err != nil {
			t.Fatal(err)
		}
		if round == 0 {
			v.reader = rowReader{text: make([]byte, 3)} // it grows
		}
		rows := 0
		for ; v.ri.Next(); rows++ {
			var line termLine
			if !v.readRow(&line) {
				t.Fatal("a row could not be read")
			}
			if want := refRow(t, v); !slices.Equal(line.cells, want) {
				for x := range want {
					if x >= len(line.cells) || line.cells[x] != want[x] {
						t.Fatalf("round %d row %d cell %d of %d/%d:\n%+v\nwant\n%+v", round, rows, x, len(line.cells), len(want), line.cells[min(x, len(line.cells)-1)], want[x])
					}
				}
			}
		}
		if rows < 20 {
			t.Fatalf("%d rows", rows)
		}
	}
}

// A row's image stops after its last cell with something in it: it is what
// one drawn to the end shows, and past it there is only ground.
func TestShortRowsShowTheSame(t *testing.T) {
	e := testPane(t, 90, 20)
	g := newTestApp(t, e)
	v := g.focusedPane().view
	v.setFont(newTermFont(14, g.fb))
	for _, text := range []string{
		"", "   ", "plain", "\x1b[3mleans fffW", "漢字", "a\x1b[41m   \x1b[0m   ", "x\x1b[4m  \x1b[0m", "\x1b[9m    ", "\x1b[7m \x1b[0m", strings.Repeat("W", 90), strings.Repeat(" ", 89) + "f",
	} {
		e.em.Write([]byte("\x1b[0m\x1b[H\x1b[2J" + text))
		v.full = true
		v.update()
		short := v.lines[1]
		whole := termLine{cells: slices.Clone(short.cells)}
		last := &whole.cells[len(whole.cells)-1]
		blank := last.text == "" || last.text == " "
		if blank && last.ul == gh.UnderlineNone {
			last.strike = true // has it drawn to the end
		}
		v.drawRow(&whole)
		want := whole.buf[whole.cur]
		if want.Rect.Dx() != 90*v.font.cellW {
			t.Fatalf("%q: the reference is %v", text, want.Rect)
		}
		ground := rgbOf(v.colors.Background)
		for y := range want.Rect.Dy() {
			for x := range want.Rect.Dx() {
				if blank && x >= 89*v.font.cellW {
					continue // the mark itself
				}
				got := color.RGBA(ground)
				if short.op != (paint.ImageOp{}) && x < short.op.Size().X {
					got = short.buf[short.cur].RGBAAt(x, y)
				}
				if got != want.RGBAAt(x, y) {
					t.Fatalf("%q: pixel %d,%d is %v, want %v", text, x, y, got, want.RGBAAt(x, y))
				}
			}
		}
	}
}

// The blending in stamp is within one step of 255 of the exact one, and
// leaves a colour drawn on itself as it is.
func TestStampBlends(t *testing.T) {
	mask := &glyphMask{mask: image.NewAlpha(image.Rect(0, 0, 256, 1))}
	for i := range 256 {
		mask.mask.Pix[i] = uint8(i)
	}
	img := image.NewRGBA(image.Rect(0, 0, 256, 1))
	for under := range 256 {
		for over := 0; over < 256; over += 3 {
			u, o := uint8(under), uint8(over)
			fillRGBA(img, img.Rect, color.NRGBA{u, o, 255 - u, 255})
			stamp(img, mask, 0, color.NRGBA{o, o, 0, 255})
			for m := range 256 {
				got := img.Pix[m*4 : m*4+4]
				for i, from := range []int{under, over, 255 - under} {
					to := []int{over, over, 0}[i]
					exact := float64(from*(255-m)+to*m) / 255
					if math.Abs(float64(got[i])-exact) > 1 || from == to && int(got[i]) != from {
						t.Fatalf("%d over %d at %d is %d, want %.2f", to, from, m, got[i], exact)
					}
				}
				if got[3] != 255 {
					t.Fatalf("see-through: %v", got)
				}
			}
		}
	}
}
