//go:build gui

package app

import (
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// The preview's text can be edited. The text is the lines the preview shows;
// every change goes through replace, which keeps the colours, the undo list
// and what a language server is told in step.

// editor is the state of a text being edited, in previewPane. The selection
// is from selA, where it began, to selB, where the caret is.
type editor struct {
	base     string // textHash of the file it was made from
	baseText string
	rev      int // the text now; goes up with each change, and back with undo
	lastRev  int
	seq      int // goes up with each change, and with undo too
	savedRev int
	undo     []editStep
	redo     []editStep
	unit     string  // one step of indentation
	goalX    float32 // where up and down keep to; <0 for where the caret is
	follow   bool    // bring the caret into view
	centre   bool    // well into it, not at its edge
	sealed   bool    // what is typed next is undone by itself
	wordA    docPos  // what a double click selected first
	wordB    docPos
	saving   bool
	force    bool        // the next save overwrites whatever is there
	note     string      // what the last save or formatting has to say
	theirs   *previewDoc // the file as something else changed it meanwhile
	drafted  int         // the revision last written as a draft
	draftDue time.Time

	pageRev  int // the text the page was last made from
	pageBusy bool
	pageDue  time.Time
}

// editStep is a change that can be taken back.
type editStep struct {
	at       docPos
	old, new string
	selA     docPos // the selection before it
	selB     docPos
	rev      int // the text before it
	after    int
	typed    bool // with one key: the next one may join it
	when     time.Time
	more     bool // the step before it is part of the same change
}

const maxUndo = 5000

func (p *previewPane) editable() bool { return p.doc != nil && p.doc.editable && p.asText() }

func (p *previewPane) dirty() bool {
	return p.doc != nil && p.doc.editable && p.ed.rev != p.ed.savedRev
}

// text is the whole text, as it is edited: with plain line ends.
func (d *previewDoc) text() string {
	return strings.Join(d.lines, "\n")
}

// bytes is the text as it is saved.
func (d *previewDoc) bytes() []byte {
	s := d.text()
	if d.crlf {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	if d.bom {
		s = "\uFEFF" + s
	}
	return []byte(s)
}

// clamp is the nearest place in the text to at.
func (d *previewDoc) clamp(at docPos) docPos {
	if at.item < 0 || len(d.lines) == 0 {
		return docPos{}
	}
	if at.item >= len(d.lines) {
		last := len(d.lines) - 1
		return docPos{last, len(d.lines[last])}
	}
	l := d.lines[at.item]
	at.off = max(0, min(at.off, len(l)))
	for at.off > 0 && at.off < len(l) && !utf8.RuneStart(l[at.off]) {
		at.off--
	}
	return at
}

func (d *previewDoc) slice(from, to docPos) string {
	if from.item == to.item {
		return d.lines[from.item][from.off:to.off]
	}
	var b strings.Builder
	b.WriteString(d.lines[from.item][from.off:])
	for i := from.item + 1; i < to.item; i++ {
		b.WriteByte('\n')
		b.WriteString(d.lines[i])
	}
	b.WriteByte('\n')
	b.WriteString(d.lines[to.item][:to.off])
	return b.String()
}

// advance is where text put at at ends.
func advance(at docPos, text string) docPos {
	n := strings.Count(text, "\n")
	if n == 0 {
		return docPos{at.item, at.off + len(text)}
	}
	return docPos{at.item + n, len(text) - strings.LastIndexByte(text, '\n') - 1}
}

// splice puts text in the place of from to to, and colours what changed.
func (d *previewDoc) splice(from, to docPos, text string) {
	in := strings.Split(d.lines[from.item][:from.off]+text+d.lines[to.item][to.off:], "\n")
	old := to.item - from.item + 1
	d.lines = spliced(d.lines, from.item, old, in)
	if d.syn == nil {
		return
	}
	d.spans = spliced(d.spans, from.item, old, make([][]synSpan, len(in)))
	was := d.syn[to.item]
	d.syn = spliced(d.syn, from.item, old, make([]synState, len(in)))
	d.syn[from.item+len(in)-1] = was
	d.colour(from.item, from.item+len(in))
}

func spliced[T any](s []T, at, n int, in []T) []T {
	if len(in) == n {
		copy(s[at:], in)
		return s
	}
	out := make([]T, 0, len(s)-n+len(in)+16)
	return append(append(append(out, s[:at]...), in...), s[at+n:]...)
}

// synState is what a line leaves open for the next: a comment, a string.
type synState struct {
	until string
	kind  synKind
}

// colour colours the lines from one to another, and those after them for as
// long as what is left open to them changed.
func (d *previewDoc) colour(from, to int) {
	var st synState
	if from > 0 {
		st = d.syn[from-1]
	}
	var spans, kept []synSpan // the line's, and room for those of many lines
	for i := from; i < len(d.lines); i++ {
		was := d.syn[i]
		spans, st.until, st.kind = d.lang.scan(spans, d.lines[i], st.until, st.kind)
		if len(kept)+len(spans) > cap(kept) {
			// Opening a file colours all its lines; a key pressed, one.
			kept = make([]synSpan, 0, max(len(spans), min(to-i, 512)*4))
		}
		d.spans[i] = nil
		if n := len(kept); len(spans) > 0 {
			kept = append(kept, spans...)
			d.spans[i] = kept[n:len(kept):len(kept)]
		}
		d.syn[i] = st
		if i >= to-1 && st == was {
			return
		}
	}
}

// startEditor makes a document just read ready to be edited.
func (p *previewPane) startEditor() {
	d := p.doc
	p.ed = editor{base: d.hash, baseText: d.text(), unit: indentOf(d), goalX: -1}
	p.selA, p.selB = docPos{}, docPos{}
	if p.line > 0 {
		p.selA = d.clamp(docPos{p.line - 1, 0})
		p.selB = p.selA
	}
}

// replace is the one way the text changes. The caret goes after the new text.
func (p *previewPane) replace(from, to docPos, text string) {
	d := p.doc
	from, to = d.clamp(from), d.clamp(to)
	if to.less(from) {
		from, to = to, from
	}
	old := d.slice(from, to)
	if old == text {
		p.setCaret(advance(from, text))
		return
	}
	e := &p.ed
	step := editStep{at: from, old: old, new: text, selA: p.selA, selB: p.selB, rev: e.rev, when: time.Now()}
	e.lastRev++
	step.after = e.lastRev
	e.undo = append(e.undo, step)
	if len(e.undo) > maxUndo {
		e.undo = e.undo[len(e.undo)-maxUndo:]
	}
	e.redo = nil
	p.change(from, to, text)
	e.rev = step.after
	p.setCaret(advance(from, text))
}

// change makes a change and tells all that follow the text.
func (p *previewPane) change(from, to docPos, text string) {
	p.lspChange(from, to, text)
	p.doc.splice(from, to, text)
	p.rewrap(from.item, to.item, strings.Count(text, "\n"))
	p.refind = true
	p.ed.seq++
	p.ed.goalX, p.ed.follow = -1, true
	p.ed.draftDue = time.Now().Add(draftDelay)
	p.ed.pageDue = time.Now().Add(pageDelay)
	p.line = 0
}

// rewrap brings the rows up to date after the lines from first to last were
// replaced with one more than added: only those are wrapped again, as a long
// file takes milliseconds and this is done at every key.
func (p *previewPane) rewrap(first, last, added int) {
	if p.rows == nil {
		return // wrap makes them all
	}
	from := sort.Search(len(p.rows), func(i int) bool { return p.rows[i].line >= first })
	to := sort.Search(len(p.rows), func(i int) bool { return p.rows[i].line > last })
	in := wrapRows(p.doc.lines[first:first+added+1], max(10, p.rowCols))
	for i := range in {
		in[i].line += first
	}
	if by := first + added - last; by != 0 {
		for i := to; i < len(p.rows); i++ {
			p.rows[i].line += by
		}
	}
	p.rows = slices.Replace(p.rows, from, to, in...)
}

func (p *previewPane) setCaret(at docPos) {
	p.selA, p.selB = at, at
	p.hasSel = false
	p.ed.follow = true
}

// undone takes the last change back, or with redo makes it again.
func (p *previewPane) undone(redo bool) {
	p.noCompletion()
	e := &p.ed
	from, to := &e.undo, &e.redo
	if redo {
		from, to = to, from
	}
	for {
		n := len(*from)
		if n == 0 {
			return
		}
		s := (*from)[n-1]
		*from = (*from)[:n-1]
		*to = append(*to, s)
		if redo {
			p.change(s.at, advance(s.at, s.old), s.new)
			e.rev = s.after
			p.setCaret(advance(s.at, s.new))
			if n == 1 || !(*from)[n-2].more {
				return
			}
			continue
		}
		p.change(s.at, advance(s.at, s.new), s.old)
		e.rev = s.rev
		p.selA, p.selB = s.selA, s.selB
		p.hasSel = p.selA != p.selB
		if !s.more {
			return
		}
	}
}

// together makes the changes of f one to undo.
func (p *previewPane) together(f func()) {
	n := len(p.ed.undo)
	rev := p.ed.lastRev
	f()
	made := p.ed.lastRev - rev
	n = max(len(p.ed.undo)-made, 0)
	for i := n + 1; i < len(p.ed.undo); i++ {
		p.ed.undo[i].more = true
	}
}

// typeIn puts text in the place of the selection. Letters typed one after the
// other are undone together, a word at a time.
func (p *previewPane) typeIn(text string, typed bool) {
	lo, hi := p.selection()
	p.replace(lo, hi, text)
	e := &p.ed
	n := len(e.undo)
	if !typed || n == 0 || e.undo[n-1].after != e.rev {
		return
	}
	s := &e.undo[n-1]
	s.typed = !strings.Contains(text, "\n")
	sealed := e.sealed
	e.sealed = false
	if sealed || n < 2 || !s.typed || s.old != "" {
		return
	}
	b := &e.undo[n-2]
	endsWord := strings.HasSuffix(b.new, " ") && text != " "
	if b.typed && b.after == s.rev && !b.more && b.after != e.savedRev && !endsWord && s.at == advance(b.at, b.new) && s.when.Sub(b.when) < 2*time.Second {
		b.new, b.after, b.when = b.new+text, s.after, s.when
		e.undo = e.undo[:n-1]
	}
}

// setText makes the whole text another, changing only what differs, so the
// caret stays at its place.
func (p *previewPane) setText(text string) {
	d := p.doc
	lines := strings.Split(text, "\n")
	edits := diffLines(d.lines, lines)
	a, b, had := p.selA, p.selB, p.hasSel
	p.together(func() {
		for i := len(edits) - 1; i >= 0; i-- { // from the end: those before keep their places
			e := edits[i]
			from, to, in := lineRange(d, e.from, e.to, lines[e.at:e.at+e.n])
			p.replace(from, to, in)
			delta := e.n - (e.to - e.from)
			for _, q := range []*docPos{&a, &b} {
				if q.item >= e.to {
					q.item += delta
				} else if q.item >= e.from {
					q.item = min(q.item, e.from+max(e.n-1, 0))
				}
			}
		}
	})
	p.selA, p.selB = d.clamp(a), d.clamp(b)
	p.hasSel = had && p.selA != p.selB
	p.ed.follow = false
}

// lineRange is the change that puts lines in the place of those from one to
// before another.
func lineRange(d *previewDoc, from, to int, lines []string) (a, b docPos, in string) {
	in = strings.Join(lines, "\n")
	last := len(d.lines) - 1
	switch {
	case from == to && from > last: // after the last line
		return docPos{last, len(d.lines[last])}, docPos{last, len(d.lines[last])}, "\n" + in
	case from == to:
		return docPos{from, 0}, docPos{from, 0}, in + "\n"
	case len(lines) > 0:
		return docPos{from, 0}, docPos{to - 1, len(d.lines[to-1])}, in
	case to <= last:
		return docPos{from, 0}, docPos{to, 0}, ""
	case from > 0:
		return docPos{from - 1, len(d.lines[from-1])}, docPos{last, len(d.lines[last])}, ""
	}
	return docPos{}, docPos{last, len(d.lines[last])}, ""
}

// Moving.

// stepRight is the place one character on, whatever it is made of.
func (d *previewDoc) stepRight(at docPos) docPos {
	l := d.lines[at.item]
	if at.off >= len(l) {
		if at.item+1 < len(d.lines) {
			return docPos{at.item + 1, 0}
		}
		return at
	}
	c, _ := ansi.FirstGraphemeCluster(l[at.off:], ansi.GraphemeWidth)
	return docPos{at.item, min(at.off+max(1, len(c)), len(l))}
}

func (d *previewDoc) stepLeft(at docPos) docPos {
	if at.off == 0 {
		if at.item > 0 {
			return docPos{at.item - 1, len(d.lines[at.item-1])}
		}
		return at
	}
	l := d.lines[at.item][:at.off]
	if c := l[len(l)-1]; c < utf8.RuneSelf {
		return docPos{at.item, at.off - 1}
	}
	// Characters are only known from their start: look a little way back.
	from := max(0, at.off-64)
	for from > 0 && l[from] >= utf8.RuneSelf {
		from--
	}
	for {
		c, _ := ansi.FirstGraphemeCluster(l[from:], ansi.GraphemeWidth)
		if n := max(1, len(c)); from+n < len(l) {
			from += n
			continue
		}
		return docPos{at.item, from}
	}
}

func charClass(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
		return 1
	}
	return 2
}

func (d *previewDoc) wordRight(at docPos) docPos {
	l := d.lines[at.item]
	if at.off >= len(l) {
		return d.stepRight(at)
	}
	r, _ := utf8.DecodeRuneInString(l[at.off:])
	first := charClass(r)
	i := at.off
	skip := func(class int) {
		for i < len(l) {
			r, n := utf8.DecodeRuneInString(l[i:])
			if charClass(r) != class {
				return
			}
			i += n
		}
	}
	skip(first)
	if first != 0 {
		skip(0)
	}
	return docPos{at.item, i}
}

func (d *previewDoc) wordLeft(at docPos) docPos {
	if at.off == 0 {
		return d.stepLeft(at)
	}
	l := d.lines[at.item]
	i := at.off
	skip := func(class int) {
		for i > 0 {
			r, n := utf8.DecodeLastRuneInString(l[:i])
			if charClass(r) != class {
				return
			}
			i -= n
		}
	}
	skip(0)
	if i > 0 {
		r, _ := utf8.DecodeLastRuneInString(l[:i])
		skip(charClass(r))
	}
	return docPos{at.item, i}
}

// wordAt is the word at a place, or what else is there.
func (d *previewDoc) wordAt(at docPos) (from, to docPos) {
	l := d.lines[at.item]
	class := -1
	if at.off < len(l) {
		r, _ := utf8.DecodeRuneInString(l[at.off:])
		class = charClass(r)
	}
	if at.off > 0 && class != 1 { // at the end of a word is at it
		if r, _ := utf8.DecodeLastRuneInString(l[:at.off]); class < 0 || charClass(r) == 1 {
			class = charClass(r)
		}
	}
	a, b := at.off, at.off
	for a > 0 {
		r, n := utf8.DecodeLastRuneInString(l[:a])
		if charClass(r) != class {
			break
		}
		a -= n
	}
	for b < len(l) {
		r, n := utf8.DecodeRuneInString(l[b:])
		if charClass(r) != class {
			break
		}
		b += n
	}
	return docPos{at.item, a}, docPos{at.item, b}
}

// Indentation.

func leadingBlank(l string) string { return l[:len(l)-len(strings.TrimLeft(l, " \t"))] }

// indentOf is what a file is indented with, by most of its lines.
func indentOf(d *previewDoc) string {
	tabs, spaces := 0, map[int]int{}
	last := 0
	for _, l := range d.lines[:min(len(d.lines), 2000)] {
		b := leadingBlank(l)
		if len(b) == len(l) {
			continue
		}
		if strings.HasPrefix(b, "\t") {
			tabs++
			last = 0
			continue
		}
		if n := len(b) - last; n > 1 && n <= 8 {
			spaces[n]++
		}
		last = len(b)
	}
	best, most := 0, 0
	for _, n := range []int{4, 2, 8, 3} {
		if spaces[n] > most {
			best, most = n, spaces[n]
		}
	}
	switch {
	case tabs > most:
		return "\t"
	case best > 0:
		return strings.Repeat(" ", best)
	}
	switch d.lang {
	case langGo, langMake:
		return "\t"
	case langJS, langJSON, langCSS, langMarkup, langConf, langTeX, langRuby, langLua:
		return "  "
	}
	return "    "
}

// eachLine changes the lines of the selection one by one, and keeps them
// selected.
func (p *previewPane) eachLine(f func(l string) string) {
	lo, hi := p.selection()
	last := hi.item
	if hi.off == 0 && last > lo.item {
		last-- // the selection ends before it
	}
	a, b := p.selA, p.selB
	p.together(func() {
		for i := lo.item; i <= last; i++ {
			l := p.doc.lines[i]
			nw := f(l)
			if nw == l {
				continue
			}
			// Only what differs, so that the caret in it moves with its letters.
			k := 0
			for k < len(l) && k < len(nw) && l[k] == nw[k] {
				k++
			}
			e := 0
			for e < len(l)-k && e < len(nw)-k && l[len(l)-1-e] == nw[len(nw)-1-e] {
				e++
			}
			p.replace(docPos{i, k}, docPos{i, len(l) - e}, nw[k:len(nw)-e])
			for _, q := range []*docPos{&a, &b} {
				if q.item == i && q.off >= k {
					q.off = max(k, q.off+len(nw)-len(l))
				}
			}
		}
	})
	p.selA, p.selB = p.doc.clamp(a), p.doc.clamp(b)
	p.hasSel = p.selA != p.selB
}

func (p *previewPane) indent(back bool) {
	unit := p.ed.unit
	p.eachLine(func(l string) string {
		if back {
			if rest, ok := strings.CutPrefix(l, "\t"); ok {
				return rest
			}
			n := 0
			for n < len(l) && n < max(len(unit), 1) && l[n] == ' ' {
				n++
			}
			return l[n:]
		}
		if l == "" {
			return l
		}
		return unit + l
	})
}

// newLine goes to a new line, as far in as the one before it.
func (p *previewPane) newLine() {
	lo, hi := p.selection()
	before := p.doc.lines[lo.item][:lo.off]
	in := leadingBlank(before)
	after := p.doc.lines[hi.item][hi.off:]
	t := strings.TrimRight(before, " \t")
	opens := t != "" && strings.ContainsRune("{([", rune(t[len(t)-1])) || p.doc.lang == langPython && strings.HasSuffix(t, ":")
	p.together(func() {
		if !opens {
			p.typeIn("\n"+in, false)
			return
		}
		p.typeIn("\n"+in+p.ed.unit, false)
		if at := p.selB; after != "" && strings.ContainsRune("})]", rune(after[0])) {
			p.typeIn("\n"+in, false)
			p.setCaret(at)
		}
	})
}

// comment makes the lines selected comments, or takes them out of one.
func (p *previewPane) comment() {
	if p.doc.lang == nil || len(p.doc.lang.line) == 0 {
		return
	}
	mark := p.doc.lang.line[0]
	lo, hi := p.selection()
	all, in := true, -1
	for i := lo.item; i <= hi.item; i++ {
		l := p.doc.lines[i]
		if t := strings.TrimLeft(l, " \t"); t != "" {
			all = all && strings.HasPrefix(t, mark)
			if n := len(l) - len(t); in < 0 || n < in {
				in = n
			}
		}
	}
	p.eachLine(func(l string) string {
		b := leadingBlank(l)
		t := l[len(b):]
		switch {
		case t == "":
			return l
		case all:
			t = strings.TrimPrefix(t, mark)
			return b + strings.TrimPrefix(t, " ")
		}
		return l[:in] + mark + " " + l[in:]
	})
}

// moveLines moves the lines selected up or down past the next.
func (p *previewPane) moveLines(by int) {
	lo, hi := p.selection()
	d := p.doc
	if lo.item+by < 0 || hi.item+by >= len(d.lines) {
		return
	}
	a, b, had := p.selA, p.selB, p.hasSel
	block := strings.Join(d.lines[lo.item:hi.item+1], "\n")
	if by < 0 {
		p.replace(docPos{lo.item - 1, 0}, docPos{hi.item, len(d.lines[hi.item])}, block+"\n"+d.lines[lo.item-1])
	} else {
		p.replace(docPos{lo.item, 0}, docPos{hi.item + 1, len(d.lines[hi.item+1])}, d.lines[hi.item+1]+"\n"+block)
	}
	a.item, b.item = a.item+by, b.item+by
	p.selA, p.selB, p.hasSel = a, b, had
}
