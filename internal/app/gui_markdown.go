//go:build gui

package app

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Markdown is laid out into positioned items in pixels, independent of the
// window: the caller measures text, the layout wraps and stacks it, and the
// window paints the items. That keeps the layout testable with a fake ruler.

// The roles colours have on the page, named by GitHub's light ones; the
// window paints its theme's in their place (guiTheme.docColor).
var (
	mdPage    = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	mdText    = color.NRGBA{R: 31, G: 35, B: 40, A: 255}
	mdDim     = color.NRGBA{R: 89, G: 99, B: 110, A: 255}
	mdLink    = color.NRGBA{R: 9, G: 105, B: 218, A: 255}
	mdCodeBg  = color.NRGBA{R: 246, G: 248, B: 250, A: 255}
	mdRule    = color.NRGBA{R: 209, G: 217, B: 224, A: 255}
	mdInlineB = color.NRGBA{R: 239, G: 241, B: 243, A: 255} // rgba(129,139,152,.12) on white
)

// mdSynColors stand for the colours of code, as the ones above do.
var (
	mdSynColors = [...]color.NRGBA{synPlain: mdText, synComment: {R: 1, A: 1}, synString: {R: 2, A: 1}, synNumber: {R: 3, A: 1}, synKeyword: {R: 4, A: 1}}
	mdSyn       = map[color.NRGBA]synKind{{R: 1, A: 1}: synComment, {R: 2, A: 1}: synString, {R: 3, A: 1}: synNumber, {R: 4, A: 1}: synKeyword}
)

// mdRuler measures a piece of text drawn in a style, in pixels.
type mdRuler func(s string, size float32, bold, italic, mono bool) float32

type mdKind int

const (
	mdText_ mdKind = iota // text with its baseline at (X, Y)
	mdBox                 // a filled rectangle
	mdPicture
)

// mdItem is one thing to paint.
type mdItem struct {
	Kind         mdKind
	X, Y, W, H   float32 // a box's rectangle; a text's origin on its baseline
	Text         string
	Size         float32
	Bold, Italic bool
	Mono         bool
	Strike       bool
	Emoji        bool // Text is one emoji, W wide, drawn as a picture
	Color        color.NRGBA
	Link         string   // the destination, for text that is a link
	Radius       float32  // a box's corner radius
	Math         *texMath // a formula, drawn in place of Text, its source
	Pic          *texImage
}

// whole is whether an item is one thing to select, not letters.
func (it mdItem) whole() bool { return it.Emoji || it.Math != nil }

// mdLayout is a laid-out document.
type mdLayout struct {
	Items   []mdItem
	Height  float32
	Anchors map[string]float32 // heading slugs (#like-this) and where they start
}

// headingSlug is the id GitHub gives a heading: lower case, spaces as
// hyphens, punctuation dropped.
func headingSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

// anchor records a heading's place; a second heading of the same name is
// name-1, as on GitHub.
func (b *mdBuilder) anchor(title string) {
	slug := headingSlug(title)
	if slug == "" {
		return
	}
	for n := 1; ; n++ {
		if _, taken := b.out.Anchors[slug]; !taken {
			b.out.Anchors[slug] = b.y
			return
		}
		slug = fmt.Sprintf("%s-%d", headingSlug(title), n)
	}
}

// layoutMarkdown lays source out at the given content width and body size.
func layoutMarkdown(source []byte, width, size float32, ruler mdRuler) *mdLayout {
	md := goldmark.New(goldmark.WithExtensions(extension.GFM))
	root := md.Parser().Parse(text.NewReader(source))
	b := &mdBuilder{src: source, ruler: ruler, size: size, out: &mdLayout{Anchors: map[string]float32{}}}
	b.blocks(root, 0, width)
	b.out.Height = b.y + size
	return b.out
}

type mdBuilder struct {
	depth   int     // how many lists deep
	leading float32 // line height as a multiple of the size; 0 means the body's
	src     []byte
	ruler   mdRuler
	size    float32
	y       float32
	math    *texSetter // of a LaTeX document
	out     *mdLayout
}

func (b *mdBuilder) add(it mdItem) { b.out.Items = append(b.out.Items, it) }

func (b *mdBuilder) gap(h float32) { b.y += h }

// blocks lays out the children of a container between x and x+width.
func (b *mdBuilder) blocks(parent ast.Node, x, width float32) {
	first := true
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		if !first {
			b.gap(b.size)
			switch n.(type) {
			case *ast.Heading, *ast.ThematicBreak:
				b.gap(b.size * 0.5) // 24px above, as on GitHub
			}
		}
		first = false
		b.block(n, x, width)
	}
}

func (b *mdBuilder) block(n ast.Node, x, width float32) {
	switch n := n.(type) {
	case *ast.Heading:
		scale := [...]float32{2, 1.5, 1.25, 1.0, 0.875, 0.85}[min(max(n.Level, 1), 6)-1]
		sz := b.size * scale
		c := mdText
		if n.Level == 6 {
			c = mdDim
		}
		b.anchor(string(n.Text(b.src)))
		b.leading = 1.25
		b.paragraph(n, x, width, sz, c, true)
		b.leading = 0
		if n.Level <= 2 {
			b.gap(sz * 0.3)
			b.add(mdItem{Kind: mdBox, X: x, Y: b.y, W: width, H: 1, Color: mdRule})
			b.gap(1)
		}
	case *ast.Paragraph, *ast.TextBlock:
		b.paragraph(n, x, width, b.size, mdText, false)
	case *ast.List:
		b.list(n, x, width)
	case *ast.Blockquote:
		top := b.y
		b.quote(n, x+b.size*1.25, width-b.size*1.25)
		b.add(mdItem{Kind: mdBox, X: x, Y: top, W: b.size * 0.25, H: b.y - top, Color: mdRule})
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		b.code(n, x, width)
	case *ast.ThematicBreak:
		h := b.size * 0.25
		b.add(mdItem{Kind: mdBox, X: x, Y: b.y, W: width, H: h, Color: mdRule})
		b.gap(h)
	case *east.Table:
		b.table(n, x, width)
	case *ast.HTMLBlock:
		var lines []string
		for i := 0; i < n.Lines().Len(); i++ {
			seg := n.Lines().At(i)
			lines = append(lines, strings.TrimRight(string(seg.Value(b.src)), "\r\n"))
		}
		b.plain(strings.Join(lines, "\n"), x, width, mdDim, true)
	default:
		b.blocks(n, x, width)
	}
}

// quote lays out a block quote's content in the dim colour.
func (b *mdBuilder) quote(n ast.Node, x, width float32) {
	first := true
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if !first {
			b.gap(b.size)
		}
		first = false
		if p, ok := c.(*ast.Paragraph); ok {
			b.paragraph(p, x, width, b.size, mdDim, false)
			continue
		}
		b.block(c, x, width)
	}
}

func (b *mdBuilder) list(n *ast.List, x, width float32) {
	indent := b.size * 2
	num := n.Start
	if num == 0 {
		num = 1
	}
	first := true
	for item := n.FirstChild(); item != nil; item = item.NextSibling() {
		if !first {
			b.gap(b.size * 0.25)
		}
		first = false
		marker := "•"
		if n.IsOrdered() {
			marker = strconv.Itoa(num) + "."
			num++
		}
		top := b.y
		if tb, ok := firstTaskBox(item); ok {
			b.checkbox(x+indent-b.size*1.4, top+b.size*0.3, tb.IsChecked)
		} else if n.IsOrdered() {
			b.add(mdItem{Kind: mdText_, X: x + indent - b.ruler(marker, b.size, false, false, false) - b.size*0.4, Y: top + (b.size*1.5-b.size*1.2)/2 + b.size*0.95, Text: marker, Size: b.size, Color: mdText})
		} else {
			b.bullet(x+indent-b.size*0.95, top+b.size*0.75)
		}
		b.depth++
		b.listItem(item, x+indent, width-indent)
		b.depth--
	}
}

// bullet draws a list marker: a disc, a ring one level down, then a square.
func (b *mdBuilder) bullet(x, cy float32) {
	d := b.size * 0.36
	switch b.depth {
	case 0:
		b.add(mdItem{Kind: mdBox, X: x, Y: cy - d/2, W: d, H: d, Color: mdText, Radius: d / 2})
	case 1:
		b.add(mdItem{Kind: mdBox, X: x, Y: cy - d/2, W: d, H: d, Color: mdText, Radius: d / 2})
		b.add(mdItem{Kind: mdBox, X: x + 1.3, Y: cy - d/2 + 1.3, W: d - 2.6, H: d - 2.6, Color: mdPage, Radius: d / 2})
	default:
		b.add(mdItem{Kind: mdBox, X: x, Y: cy - d/2, W: d, H: d, Color: mdText})
	}
}

// checkbox draws a task's box, filled when done, with boxes, since the fonts
// have no ballot-box glyphs.
func (b *mdBuilder) checkbox(x, y float32, checked bool) {
	side := b.size * 0.85
	line := float32(1.5)
	edge := mdDim
	if checked {
		edge = mdLink
		b.add(mdItem{Kind: mdBox, X: x, Y: y, W: side, H: side, Color: mdLink})
		// The tick: two strokes as small squares along the path.
		for i := float32(0); i < 4; i++ {
			b.add(mdItem{Kind: mdBox, X: x + side*0.2 + i*side*0.08, Y: y + side*0.5 + i*side*0.08, W: line * 1.4, H: line * 1.4, Color: mdPage})
		}
		for i := float32(0); i < 7; i++ {
			b.add(mdItem{Kind: mdBox, X: x + side*0.45 + i*side*0.07, Y: y + side*0.78 - i*side*0.09, W: line * 1.4, H: line * 1.4, Color: mdPage})
		}
		return
	}
	b.add(mdItem{Kind: mdBox, X: x, Y: y, W: side, H: line, Color: edge})
	b.add(mdItem{Kind: mdBox, X: x, Y: y + side - line, W: side, H: line, Color: edge})
	b.add(mdItem{Kind: mdBox, X: x, Y: y, W: line, H: side, Color: edge})
	b.add(mdItem{Kind: mdBox, X: x + side - line, Y: y, W: line, H: side, Color: edge})
}

func (b *mdBuilder) listItem(item ast.Node, x, width float32) {
	first := true
	for c := item.FirstChild(); c != nil; c = c.NextSibling() {
		if !first {
			b.gap(b.size * 0.25)
		}
		first = false
		b.block(c, x, width)
	}
}

func firstTaskBox(item ast.Node) (*east.TaskCheckBox, bool) {
	if c := item.FirstChild(); c != nil {
		if tb, ok := c.FirstChild().(*east.TaskCheckBox); ok {
			return tb, true
		}
	}
	return nil, false
}

func (b *mdBuilder) code(n ast.Node, x, width float32) {
	var sb strings.Builder
	for i := 0; i < n.Lines().Len(); i++ {
		seg := n.Lines().At(i)
		sb.Write(seg.Value(b.src))
	}
	lang := ""
	if f, ok := n.(*ast.FencedCodeBlock); ok {
		lang = strings.ToLower(string(f.Language(b.src)))
	}
	b.codeBlock(sb.String(), lang, x, width)
}

func (b *mdBuilder) codeBlock(src, language string, x, width float32) {
	pad := b.size // 16px
	sz := b.size * 0.85
	lines := wrapMono(strings.TrimRight(src, "\n"), width-2*pad, sz, b.ruler)
	lh := sz * 1.45
	h := float32(len(lines))*lh + 2*pad
	b.add(mdItem{Kind: mdBox, X: x, Y: b.y, W: width, H: h, Color: mdCodeBg, Radius: b.size * 0.375})
	var spans [][]synSpan
	if lang := languages[language]; lang != nil {
		spans = lang.highlight(lines)
	}
	for i, l := range lines {
		pieces := []synSpan{{0, len(l), synPlain}}
		if spans != nil {
			pieces = spans[i]
		}
		for _, p := range pieces {
			b.add(mdItem{Kind: mdText_, X: x + pad + b.ruler(l[:p.from], sz, false, false, true), Y: b.y + pad + lh*float32(i) + (lh-sz*1.2)/2 + sz*0.95,
				Text: l[p.from:p.to], Size: sz, Mono: true, Color: mdSynColors[p.kind]})
		}
	}
	b.y += h
}

// wrapMono breaks code at the width, cutting long lines between characters.
func wrapMono(s string, width, size float32, ruler mdRuler) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(s, "\t", "    "), "\n") {
		cur := ""
		for _, r := range line {
			if cur != "" && ruler(cur+string(r), size, false, false, true) > width {
				out = append(out, cur)
				cur = ""
			}
			cur += string(r)
		}
		out = append(out, cur)
	}
	return out
}

// plain lays out literal text, one source line per line, wrapped.
func (b *mdBuilder) plain(s string, x, width float32, c color.NRGBA, mono bool) {
	sz := b.size * 0.85
	lh := sz * 1.45
	for _, l := range wrapMono(s, width, sz, b.ruler) {
		b.add(mdItem{Kind: mdText_, X: x, Y: b.y + sz*1.05, Text: l, Size: sz, Mono: mono, Color: c})
		b.y += lh
	}
}

// mdWord is a piece of a paragraph that cannot be broken, in one style.
type mdWord struct {
	text         string
	bold, italic bool
	mono         bool
	strike       bool
	link         string
	space        bool // whitespace between words
	newline      bool // a hard break
	emoji        bool // one emoji
	width        float32
	color        color.NRGBA
	background   bool
	size         float32
	math         bool     // text is a formula in LaTeX
	box          *texMath // set
	raise        float32  // over the line, in sizes of the page's text
}

// paragraph flows the inline content of n into lines.
func (b *mdBuilder) paragraph(n ast.Node, x, width, size float32, c color.NRGBA, bold bool) {
	var words []mdWord
	b.inline(n, mdWord{bold: bold, color: c, size: size}, &words)
	b.flow(words, x, width, size)
}

func (b *mdBuilder) inline(n ast.Node, st mdWord, out *[]mdWord) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch c := c.(type) {
		case *ast.Text:
			t := c.Segment.Value(b.src)
			if !c.IsRaw() { // \* and &amp; stand for a sign
				t = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(t)))
			}
			b.splitWords(string(t), st, out)
			if c.HardLineBreak() {
				*out = append(*out, mdWord{newline: true})
			} else if c.SoftLineBreak() {
				*out = append(*out, mdWord{space: true, size: st.size, bold: st.bold, mono: st.mono})
			}
		case *ast.String:
			b.splitWords(string(c.Value), st, out)
		case *ast.CodeSpan:
			s := st
			s.mono, s.background = true, true
			var sb strings.Builder
			for t := c.FirstChild(); t != nil; t = t.NextSibling() {
				if tt, ok := t.(*ast.Text); ok {
					sb.Write(tt.Segment.Value(b.src))
				}
			}
			b.splitWords(strings.ReplaceAll(sb.String(), "\n", " "), s, out)
		case *ast.Emphasis:
			s := st
			if c.Level >= 2 {
				s.bold = true
			} else {
				s.italic = true
			}
			b.inline(c, s, out)
		case *east.Strikethrough:
			s := st
			s.strike = true
			b.inline(c, s, out)
		case *ast.Link:
			s := st
			s.link, s.color = string(c.Destination), mdLink
			b.inline(c, s, out)
		case *ast.AutoLink:
			s := st
			s.link, s.color = string(c.URL(b.src)), mdLink
			b.splitWords(string(c.Label(b.src)), s, out)
		case *ast.Image:
			s := st
			s.link, s.color, s.italic = string(c.Destination), mdLink, true
			*out = append(*out, mdWord{text: "[image:", italic: true, color: mdDim, size: st.size})
			b.inline(c, s, out)
			*out = append(*out, mdWord{text: "]", italic: true, color: mdDim, size: st.size})
		case *east.TaskCheckBox:
			// Shown as the list marker.
		case *ast.RawHTML:
			var sb strings.Builder
			for i := 0; i < c.Segments.Len(); i++ {
				seg := c.Segments.At(i)
				sb.Write(seg.Value(b.src))
			}
			s := st
			s.color = mdDim
			b.splitWords(sb.String(), s, out)
		default:
			b.inline(c, st, out)
		}
	}
}

func (b *mdBuilder) splitWords(s string, st mdWord, out *[]mdWord) {
	start := -1 // where the word being read began
	flush := func(end int) {
		if start >= 0 {
			splitEmoji(s[start:end], st, out)
			start = -1
		}
	}
	for i, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			flush(i)
			w := st
			w.space, w.text = true, ""
			*out = append(*out, w)
			continue
		}
		if start < 0 {
			start = i
		}
	}
	flush(len(s))
}

// emojiEm is the room an emoji takes, in sizes of the text around it.
const emojiEm = 1.3

// splitEmoji adds a word, its emoji as words of their own: they are drawn as
// pictures.
func splitEmoji(s string, st mdWord, out *[]mdWord) {
	add := func(text string, emoji bool) {
		if text != "" {
			w := st
			w.text, w.emoji = text, emoji
			*out = append(*out, w)
		}
	}
	from := 0
	for i := 0; i < len(s) && !st.mono; {
		if s[i] < 0x80 && (i+1 == len(s) || s[i+1] < 0x80) {
			i++
			continue
		}
		c, wide := ansi.FirstGraphemeCluster(s[i:], ansi.GraphemeWidth)
		if wide == 2 && isEmoji(c) {
			add(s[from:i], false)
			add(c, true)
			from = i + len(c)
		}
		i += max(1, len(c))
	}
	add(s[from:], false)
}

// wordWidth is how wide a word is at size ws.
func (b *mdBuilder) wordWidth(w mdWord, ws float32) float32 {
	if w.box != nil {
		return w.box.W
	}
	if w.emoji {
		return ws * emojiEm
	}
	return b.ruler(w.text, ws, w.bold, w.italic, w.mono)
}

// flow wraps words into lines and emits them.
func (b *mdBuilder) flow(words []mdWord, x, width, size float32) {
	leading := b.leading
	if leading == 0 {
		leading = 1.5
	}
	lh := size * leading
	type placed struct {
		w mdWord
		x float32
	}
	var line []placed
	cx := float32(0)
	lineTop := b.y
	flush := func() {
		// Trailing spaces do not count.
		for len(line) > 0 && line[len(line)-1].w.space {
			line = line[:len(line)-1]
		}
		// Neighbours in one style are drawn as one run, so the font's own
		// spacing and kerning apply across the words.
		baseline := lineTop + (lh-size*1.2)/2 + size*0.95
		// A tall formula pushes the lines around it apart.
		var up, down float32
		for _, p := range line {
			if m := p.w.box; m != nil {
				up = max(up, m.Asc-(baseline-lineTop)+size*0.25)
				down = max(down, m.Desc-(lineTop+lh-baseline)+size*0.25)
			}
		}
		baseline += up
		lineTop += up + down
		// Each run starts where the one before it measured out, not at the sum
		// of its words' rounded widths, which drifts by a pixel or so a word.
		cur := float32(0)
		if len(line) > 0 {
			cur = x + line[0].x
		}
		for i := 0; i < len(line); {
			j := i
			text := ""
			for j < len(line) && (j == i || sameRun(line[i].w, line[j].w)) {
				if line[j].w.space {
					text += " "
				} else {
					text += line[j].w.text
				}
				j++
			}
			first := line[i].w
			ws := first.size
			if ws == 0 {
				ws = size
			}
			if first.mono {
				ws *= 0.85
			}
			rx := cur
			rw := b.wordWidth(mdWord{text: text, bold: first.bold, italic: first.italic, mono: first.mono, emoji: first.emoji, box: first.box}, ws)
			cur += rw
			if first.background && !first.space {
				rx += size * 0.34 // inside the box's padding
				cur += size * 0.68
				b.add(mdItem{Kind: mdBox, X: rx - size*0.34, Y: baseline - size*0.92, W: b.ruler(strings.TrimRight(text, " "), ws, first.bold, first.italic, first.mono) + size*0.68, H: size * 1.25, Color: mdInlineB, Radius: size * 0.375})
			}
			if strings.TrimSpace(text) != "" {
				b.add(mdItem{Kind: mdText_, X: rx, Y: baseline - first.raise*size, W: rw, Text: text, Size: ws,
					Bold: first.bold, Italic: first.italic, Mono: first.mono, Strike: first.strike, Emoji: first.emoji,
					Color: first.color, Link: first.link, Math: first.box})
			}
			i = j
		}
		line = line[:0]
		cx = 0
		lineTop += lh
	}
	// box is the room around inline code, taken once by each run of it.
	box := func(w mdWord) float32 {
		if !w.background || w.space || len(line) > 0 && sameRun(line[len(line)-1].w, w) {
			return 0
		}
		return size * 0.68
	}
	// What has no blank in it stays on one line when it fits on one: the comma
	// after a word in bold, or after a formula.
	together := func(from int) (w float32) {
		for i, one := range words[from:] {
			if one.space || one.newline {
				break
			}
			ws := one.size
			if ws == 0 {
				ws = size
			}
			if one.mono {
				ws *= 0.85
			}
			if one.background && (i == 0 || !sameRun(words[from+i-1], one)) {
				w += size * 0.68
			}
			if w += b.wordWidth(one, ws); w > width {
				break
			}
		}
		return w
	}
	for i, w := range words {
		ws := w.size
		if ws == 0 {
			ws = size
		}
		if w.mono {
			ws *= 0.85
		}
		switch {
		case w.newline:
			flush()
			continue
		case w.space:
			if cx == 0 {
				continue
			}
			w.width = b.ruler(" ", ws, w.bold, w.italic, w.mono)
		default:
			w.width = b.wordWidth(w, ws)
			if cx > 0 && cx+box(w)+w.width > width {
				flush()
			} else if cx > 0 && words[i-1].space && i+1 < len(words) {
				if all := together(i); all <= width && cx+all > width {
					flush()
				}
			}
			// A word wider than the line is cut between characters.
			rest := []rune(w.text)
			for w.box == nil && box(w)+w.width > width && len(rest) > 1 {
				room := width - box(w)
				// Bisect for the longest head that fits. Only a window of the word
				// is measured, so a line of megabytes without a space is cut in a
				// moment, not in time that grows with its square.
				lo, hi := 1, min(len(rest)-1, 2048)
				for lo < hi {
					mid := (lo + hi + 1) / 2
					if b.ruler(string(rest[:mid]), ws, w.bold, w.italic, w.mono) <= room {
						lo = mid
					} else {
						hi = mid - 1
					}
				}
				head := w
				head.text, head.width = string(rest[:lo]), b.ruler(string(rest[:lo]), ws, w.bold, w.italic, w.mono)
				line = append(line, placed{head, cx})
				flush()
				rest = rest[lo:]
				if len(rest) > 2048 {
					w.width = width + 1 // still longer than a line; measured when it is short
				} else {
					w.width = b.ruler(string(rest), ws, w.bold, w.italic, w.mono)
				}
			}
			w.text = string(rest)
			w.width = b.wordWidth(w, ws)
		}
		end := cx + box(w) + w.width
		line = append(line, placed{w, cx})
		cx = end
	}
	if len(line) > 0 {
		flush()
	}
	b.y = lineTop
}

// table lays out a GFM table as a grid, columns sharing the width by content.
func (b *mdBuilder) table(t *east.Table, x, width float32) {
	var rows [][]ast.Node
	var heads []bool
	for r := t.FirstChild(); r != nil; r = r.NextSibling() {
		var cells []ast.Node
		for c := r.FirstChild(); c != nil; c = c.NextSibling() {
			cells = append(cells, c)
		}
		rows = append(rows, cells)
		_, isHead := r.(*east.TableHeader)
		heads = append(heads, isHead)
	}
	cols := 0
	for _, r := range rows {
		cols = max(cols, len(r))
	}
	if cols == 0 {
		return
	}
	pad := b.size * 0.8    // 13px on each side of a cell
	vpad := b.size * 0.375 // 6px above and below
	// Natural width of each column: its widest cell on one line.
	natural := make([]float32, cols)
	for _, r := range rows {
		for i, c := range r {
			var words []mdWord
			b.inline(c, mdWord{color: mdText, size: b.size}, &words)
			natural[i] = max(natural[i], b.wordsWidth(words)+2*pad)
		}
	}
	var total float32
	for _, w := range natural {
		total += w
	}
	colW := make([]float32, cols)
	for i := range colW {
		if total <= width {
			colW[i] = natural[i]
		} else {
			colW[i] = max(b.size*4, natural[i]*width/total)
		}
	}
	// Squeezed columns can still add up to more than the page: shrink them all.
	if sum := sumF(colW); sum > width {
		for i := range colW {
			colW[i] *= width / sum
		}
	}
	top := b.y
	for ri, r := range rows {
		rowTop := b.y
		rowBg := len(b.out.Items)
		var h float32
		cx := x
		for i, c := range r {
			sub := &mdBuilder{src: b.src, ruler: b.ruler, size: b.size, y: rowTop + vpad, out: &mdLayout{}}
			bold := heads[ri]
			var words []mdWord
			sub.inline(c, mdWord{color: mdText, size: b.size, bold: bold}, &words)
			sub.flow(words, cx+pad, colW[i]-2*pad+1, b.size) // a pixel of slack: widths are sums of rounded parts
			alignCell(sub.out.Items, c, cx+pad, colW[i]-2*pad)
			for _, it := range sub.out.Items {
				b.add(it)
			}
			h = max(h, sub.y-rowTop+vpad)
			cx += colW[i]
		}
		// Every second body row is grey, as on GitHub; the header stays white.
		if !heads[ri] && ri%2 == 0 {
			// The background goes under what was just added.
			bg := mdItem{Kind: mdBox, X: x, Y: rowTop, W: sumF(colW), H: h, Color: mdCodeBg}
			b.out.Items = slices.Insert(b.out.Items, rowBg, bg)
		}
		b.y = rowTop + h
		b.add(mdItem{Kind: mdBox, X: x, Y: b.y, W: sumF(colW), H: 1, Color: mdRule})
		b.y++
	}
	// Vertical lines over the whole table.
	cx := x
	for i := 0; i <= cols; i++ {
		b.add(mdItem{Kind: mdBox, X: cx, Y: top, W: 1, H: b.y - top, Color: mdRule})
		if i < cols {
			cx += colW[i]
		}
	}
	b.add(mdItem{Kind: mdBox, X: x, Y: top, W: sumF(colW), H: 1, Color: mdRule})
}

// wordsWidth is how wide words are on one line, or the widest of their lines.
func (b *mdBuilder) wordsWidth(words []mdWord) float32 {
	var w, most float32
	for i, wd := range words {
		if wd.newline {
			w = 0
			continue
		}
		if wd.background && !wd.space && (i == 0 || !sameRun(words[i-1], wd)) {
			w += b.size * 0.68 // the box around inline code
		}
		ws := wd.size
		if ws == 0 {
			ws = b.size
		}
		if wd.mono {
			ws *= 0.85
		}
		if wd.space {
			w += b.ruler(" ", ws, false, false, false)
		} else {
			w += b.wordWidth(wd, ws)
		}
		most = max(most, w)
	}
	return most
}

// alignCell moves the lines of a table's cell to the side its column asks
// for.
func alignCell(items []mdItem, cell ast.Node, x, width float32) {
	c, ok := cell.(*east.TableCell)
	if !ok {
		return
	}
	switch c.Alignment { //nolint:exhaustive // the rest are on the left
	case east.AlignRight:
		alignLines(items, texRight, x, width)
	case east.AlignCenter:
		alignLines(items, texCenter, x, width)
	}
}

// alignLines moves lines to the right of width, or to its middle.
func alignLines(items []mdItem, align texAlign, x, width float32) []mdItem {
	if align == texLeft {
		return items
	}
	for i := 0; i < len(items); {
		j, end := i, x
		// A line: what follows without going back down the page.
		for y := items[i].Y; j < len(items) && items[j].Y-y < items[i].Size && y-items[j].Y < items[i].Size+1; j++ {
			end = max(end, items[j].X+items[j].W)
		}
		j = max(j, i+1)
		by := x + width - end
		if align == texCenter {
			by /= 2
		}
		for k := i; k < j; k++ {
			items[k].X += max(0, by)
		}
		i = j
	}
	return items
}

func sumF(v []float32) (s float32) {
	for _, f := range v {
		s += f
	}
	return
}

// sameRun says whether two words are drawn in one style, so a run can carry both.
func sameRun(a, b mdWord) bool {
	if a.emoji || b.emoji || a.math || b.math || a.raise != b.raise {
		return false
	}
	if a.space != b.space && (a.link != "" || a.background || b.link != "" || b.background) {
		// A space between two linked or coded words belongs to the run; one
		// beside a plain word does not.
		return a.link == b.link && a.background == b.background && a.mono == b.mono
	}
	return a.bold == b.bold && a.italic == b.italic && a.mono == b.mono && a.strike == b.strike &&
		a.link == b.link && a.color == b.color && a.background == b.background && a.size == b.size
}
