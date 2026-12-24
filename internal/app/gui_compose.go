//go:build gui

package app

import (
	"image"

	"gioui.org/f32"
	"gioui.org/io/key"
	"gioui.org/layout"
)

// Input methods (Japanese, Chinese, accents by dead key on macOS) treat what
// has the keyboard as an editor: they put the text being composed into it,
// replace it with each key, and finally leave the text that was chosen. A
// terminal has no such text to change, so composer is a small editor of its
// own: it holds what is being composed, shown at the cursor, and gives out
// only what is settled.

type composer struct {
	base    int    // where buf starts, counting the text given out so far
	buf     []rune // text not given out yet
	compose key.Range
	caret   int
	active  bool // compose is a text being composed
	settles bool // the text to give out was composed, not typed with keys
}

// preedit is text an input method is composing: shown at the cursor, not yet
// typed.
type preedit struct {
	text  string
	caret int // in runes
}

// replace is the input method, or a key, putting text where r is.
func (c *composer) replace(r key.Range, text string) {
	if r.Start > r.End {
		r.Start, r.End = r.End, r.Start
	}
	at := func(pos int) int { return min(max(pos-c.base, 0), len(c.buf)) }
	from, to := at(r.Start), at(r.End)
	in := []rune(text)
	moved := func(pos int) int {
		if p := pos - c.base; p >= to {
			return pos + len(in) - (to - from)
		}
		return min(pos, c.base+from+len(in))
	}
	if c.active {
		c.settles = true
		c.compose.Start, c.compose.End = min(c.compose.Start, moved(c.compose.Start)), moved(c.compose.End)
	}
	c.caret = c.base + from + len(in)
	c.buf = append(append(append([]rune{}, c.buf[:from]...), in...), c.buf[to:]...)
}

func (c *composer) setCompose(r key.Range) {
	if r.Start > r.End {
		r.Start, r.End = r.End, r.Start
	}
	c.active = r.Start >= c.base && r.End > r.Start && r.End <= c.base+len(c.buf)
	c.compose = r
}

// take gives out the settled text: all but what is being composed.
func (c *composer) take() (text string, composed bool) {
	keep := c.buf[:0:0]
	n := len(c.buf)
	if c.active {
		from, to := c.compose.Start-c.base, c.compose.End-c.base
		// What follows the composition would have to be typed after it; no
		// input method leaves anything there.
		n = from
		keep = append(keep, c.buf[from:to]...)
	}
	text, composed = string(c.buf[:n]), c.settles
	c.base += n
	c.buf = keep
	if !c.active {
		c.settles = false
	}
	c.caret = min(max(c.caret, c.base), c.base+len(c.buf))
	return text, composed
}

func (c *composer) preedit() preedit {
	if !c.active {
		return preedit{}
	}
	return preedit{text: string(c.buf), caret: c.caret - c.base}
}

// settle types the text that is ready. It waits for the end of a run of
// events: an input method first puts its text and only then says that it is
// still being composed.
func (g *guiApp) settle() {
	if text, composed := g.composer.take(); text != "" {
		g.typeText(text, composed)
	}
}

// shift moves what is drawn next by p, until the returned func is called, and
// keeps count of it, to know where in the window the caret is.
func (g *guiApp) shift(gtx layout.Context, p image.Point) (undo func()) {
	st := offsetBy(gtx, p)
	g.origin = g.origin.Add(p)
	return func() {
		g.origin = g.origin.Sub(p)
		st.Pop()
	}
}

// caretAt notes where the caret of what has the keyboard was drawn, for the
// input method's list of candidates.
func (g *guiApp) caretAt(r image.Rectangle) { g.caretRect = r.Add(g.origin) }

// tellInputMethod says where the caret is, and the text around it.
func (g *guiApp) tellInputMethod(gtx layout.Context) {
	c := &g.composer
	r := g.caretRect
	end := c.base + len(c.buf)
	gtx.Execute(key.SnippetCmd{Tag: &g.keyTag, Snippet: key.Snippet{Range: key.Range{Start: c.base, End: end}, Text: string(c.buf)}})
	cmd := key.SelectionCmd{
		Tag: &g.keyTag, Range: key.Range{Start: c.caret, End: c.caret},
		Caret: key.Caret{Pos: f32.Pt(float32(r.Min.X), float32(r.Max.Y)), Ascent: float32(r.Dy())},
	}
	if c.active {
		cmd.CompositionBounds = r
	}
	gtx.Execute(cmd)
}
