//go:build gui

package app

import (
	"image/color"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"gioui.org/op/paint"
	"golang.org/x/text/unicode/norm"
)

// A LaTeX document is shown without running LaTeX: what it says is read into
// blocks (headings, paragraphs, formulas, tables…), which are set as a page
// for the window. Its numbers and references are worked out, and the macros
// it defines followed. What only a printer needs is left out, and a drawing
// made of LaTeX commands is named and not drawn.

type texKind int

const (
	texParagraph texKind = iota
	texHeading
	texFormula
	texListBlock
	texQuote
	texCode
	texTable
	texPicture
	texNote  // what is not shown, named
	texRule  // a line across
	texGroup // blocks one under the other, closer than others: a figure
)

type texAlign int

const (
	texLeft texAlign = iota
	texCenter
	texRight
)

type texBlock struct {
	kind    texKind
	align   texAlign
	level   int // of a heading, 1 to 6
	words   []mdWord
	anchors []string

	math   string // of a formula
	number string // of a formula that has one number, not one a row

	ordered bool
	runIn   bool // the labels of a list start its text
	marked  int  // the items with a label of their own
	items   []*texItem
	blocks  []*texBlock // of a quote or a group

	code   string
	lang   string
	table  *texGrid
	pic    *texImage
	width  float32 // of a picture, as a part of the page's; 0 for its own
	indent int
}

type texItem struct {
	marker  []mdWord // nil for a bullet
	anchors []string
	blocks  []*texBlock
}

type texGrid struct {
	aligns []texAlign
	bars   map[int]bool // the columns with a line before them
	rows   [][]texCell
	rules  map[int][]texSpan // over each row
}

type texSpan struct{ from, to int } // columns; to is past the last, 0 for all

type texCell struct {
	words []mdWord
	span  int
	align texAlign
	own   bool // aligned in its own way
}

type texImage struct {
	op   paint.ImageOp
	w, h int
}

// texDoc is a document read.
type texDoc struct{ blocks []*texBlock }

type texRef struct{ num, kind string }

type texTheorem struct{ title, counter string }

type texStyle struct {
	w     mdWord // the size in it is a multiple of the page's
	align texAlign
	small bool // capitals for small letters
}

type texParser struct {
	texReader
	files *texFiles

	st    texStyle
	saved []texStyle
	out   *[]*texBlock
	words []mdWord
	buf   strings.Builder
	lead  int // the words of a heading its paragraph follows, on the same line
	depth int

	open  []string // the environments being read
	ended string   // one that ended further out than the one being read

	list   *texBlock
	lists  int
	table  *texGrid
	cell   *texCell
	silent bool // nothing is shown: before the document starts

	envs     map[string]texEnv
	theorems map[string]texTheorem
	flags    map[string]bool // \newif
	counters map[string]int
	labels   map[string]texRef
	known    map[string]texRef // the labels of the reading before
	current  texRef            // what a \label names
	target   *[]string
	appendix bool

	title, date string
	authors     []string
	titled      bool
	notes       []string
	cites       map[string]int
	citeOrder   []string
	bib         map[string]map[string]string
	bibShown    bool
	short       map[string]texShort
	used        map[string]bool // short forms explained already
	pictures    []string        // where they are looked for
}

// texEnv is an environment the document defines.
type texEnv struct {
	texMacro // what it starts with
	end      string
}

type texShort struct{ short, long string }

// parseLatex reads a document. It is read twice: the first time finds the
// numbers that references further up need.
func parseLatex(src string, files *texFiles) *texDoc {
	first := newTexParser(files)
	first.document(src)
	second := newTexParser(files)
	second.known, second.bib, second.short = first.labels, first.bib, first.short
	second.cites, second.citeOrder = first.cites, first.citeOrder // some are cited after the list of them
	return &texDoc{second.document(src)}
}

func newTexParser(files *texFiles) *texParser {
	p := &texParser{files: files,
		envs: map[string]texEnv{}, flags: map[string]bool{},
		counters: map[string]int{}, labels: map[string]texRef{}, known: map[string]texRef{},
		cites: map[string]int{}, bib: map[string]map[string]string{}, short: map[string]texShort{}, used: map[string]bool{},
		theorems: map[string]texTheorem{}}
	p.macros = map[string]texMacro{}
	for name, body := range texBuiltin {
		n := 0
		for i := 1; i <= 3; i++ {
			if strings.Contains(body, "#"+strconv.Itoa(i)) {
				n = i
			}
		}
		p.macros[name] = texMacro{args: n, body: body}
	}
	for _, n := range strings.Fields("Theorem Lemma Definition Corollary Proposition Remark Example Claim Conjecture Assumption") {
		p.theorems[strings.ToLower(n)] = texTheorem{n, strings.ToLower(n)}
	}
	p.st.w = mdWord{color: mdText, size: 1}
	return p
}

var texBegins = regexp.MustCompile(`(?m)^[^%\n]*\\begin\s*\{document\}`)

func (p *texParser) document(src string) []*texBlock {
	var out []*texBlock
	p.out = &out
	p.silent = texBegins.MatchString(src) // else it is a part of a document, all of it shown
	p.push(src, "")
	p.run("", false)
	p.par()
	if p.silent { // nothing was shown
		p.silent = false
	}
	if len(p.notes) > 0 {
		out = append(out, &texBlock{kind: texRule})
		for i := 0; i < len(p.notes); i++ { // a note may add another
			words := []mdWord{p.superscript(strconv.Itoa(i + 1)), {space: true, size: 0.88}}
			words = append(words, p.inline(`\small `+p.notes[i])...)
			out = append(out, &texBlock{kind: texParagraph, words: words, anchors: []string{texAnchor("footnote." + strconv.Itoa(i+1))}})
		}
	}
	return out
}

// Text.

// flush ends the word being read.
func (p *texParser) flush() {
	if p.buf.Len() == 0 {
		return
	}
	s := norm.NFC.String(p.buf.String())
	p.buf.Reset()
	if p.silent {
		return
	}
	if !p.st.small {
		splitEmoji(s, p.st.w, &p.words)
		return
	}
	// Small letters as smaller capitals.
	for s != "" {
		low := unicode.IsLower([]rune(s)[0])
		n := strings.IndexFunc(s, func(r rune) bool { return unicode.IsLower(r) != low })
		if n < 0 {
			n = len(s)
		}
		w := p.st.w
		w.text = strings.ToUpper(s[:n])
		if low {
			w.size *= 0.8
		}
		p.words = append(p.words, w)
		s = s[n:]
	}
}

func (p *texParser) space() {
	p.flush()
	if n := len(p.words); n > 0 && !p.words[n-1].space && !p.words[n-1].newline && !p.silent {
		w := p.st.w
		w.space, w.text = true, ""
		p.words = append(p.words, w)
	}
}

// par ends the paragraph being read.
func (p *texParser) par() {
	p.flush()
	words := texTrim(p.words)
	p.words, p.lead = nil, 0
	if len(words) == 0 {
		return
	}
	p.add(&texBlock{kind: texParagraph, align: p.st.align, words: words})
}

func texTrim(words []mdWord) []mdWord {
	blank := func(w mdWord) bool { return w.space || w.newline }
	for len(words) > 0 && blank(words[0]) {
		words = words[1:]
	}
	for len(words) > 0 && blank(words[len(words)-1]) {
		words = words[:len(words)-1]
	}
	return words
}

func (p *texParser) add(b *texBlock) {
	if !p.silent {
		*p.out = append(*p.out, b)
	}
}

// sub reads a piece of source by itself, into blocks of its own.
func (p *texParser) sub(src string) []*texBlock {
	if p.depth >= texMaxDepth {
		return nil
	}
	p.depth++
	var out []*texBlock
	in, st, saved, to, words, open, list, table, cell := p.in, p.st, p.saved, p.out, p.words, p.open, p.list, p.table, p.cell
	p.flush()
	words = p.words
	p.in, p.saved, p.out, p.words, p.open, p.list, p.table, p.cell = nil, nil, &out, nil, nil, nil, nil, nil
	p.push(src, "")
	p.run("", false)
	p.par()
	p.in, p.st, p.saved, p.out, p.words, p.open, p.list, p.table, p.cell = in, st, saved, to, words, open, list, table, cell
	p.ended = ""
	p.depth--
	return out
}

// inline reads a piece of source as text: a title, a caption.
func (p *texParser) inline(src string) []mdWord {
	st, silent := p.st, p.silent
	p.silent = false
	words := texFlat(p.sub(src))
	p.st, p.silent = st, silent
	return words
}

// texFlat is the text of blocks, each on a line.
func texFlat(blocks []*texBlock) []mdWord {
	var words []mdWord
	line := func(w []mdWord) {
		if len(w) > 0 && len(words) > 0 {
			words = append(words, mdWord{newline: true})
		}
		words = append(words, w...)
	}
	for _, b := range blocks {
		line(b.words)
		line(texFlat(b.blocks))
		for _, it := range b.items {
			line(texFlat(it.blocks))
		}
		if b.math != "" {
			line([]mdWord{{text: "$" + b.math + "$", math: true, size: 1, color: mdText}})
		}
		if b.table != nil {
			for _, row := range b.table.rows {
				var cells []mdWord
				for i, c := range row {
					if i > 0 {
						cells = append(cells, mdWord{space: true, size: 1})
					}
					cells = append(cells, c.words...)
				}
				line(cells)
			}
		}
	}
	return words
}

// insert puts words where the text is.
func (p *texParser) insert(words ...mdWord) {
	p.flush()
	if !p.silent {
		p.words = append(p.words, words...)
	}
}

func (p *texParser) superscript(s string) mdWord {
	w := p.st.w
	w.text, w.size, w.raise = s, w.size*0.7, 0.35
	return w
}

// textWords is plain text in the style being read in.
func (p *texParser) textWords(s, link string) []mdWord {
	st := p.st.w
	if link != "" {
		st.link, st.color = link, mdLink
	}
	var out []mdWord
	(*mdBuilder)(nil).splitWords(s, st, &out)
	return out
}

type texEnd int

const (
	texEndAll texEnd = iota // of the source, or the environment
	texEndCell
	texEndRow
)

// run reads until an environment ends, or in a table a cell or a row.
func (p *texParser) run(env string, cells bool) texEnd {
	base := len(p.saved)
	for {
		t := p.next()
		switch t.kind {
		case texEOF:
			return texEndAll
		case texSpace:
			p.space()
		case texPar:
			p.flush()
			if cells || p.lead > 0 && len(p.words) <= p.lead {
				p.space()
			} else {
				p.par()
			}
		case texSymbol:
			if t.s == "\\" {
				p.star()
				if _, given := p.opt(); cells && len(p.saved) == base {
					return texEndRow
				} else if given || len(p.words) > 0 {
					p.insert(mdWord{newline: true})
				}
				continue
			}
			p.symbol(t.s)
		case texChar:
			if t.s == "&" && cells {
				return texEndCell
			}
			p.char(t.s)
		case texWord:
			if t.s == "tabularnewline" && cells {
				return texEndRow
			}
			if t.s == "end" || t.s == texEnded {
				name := strings.TrimSpace(p.arg())
				if u, ok := p.envs[name]; ok && t.s == "end" && len(p.open) > 0 && p.open[len(p.open)-1] == name {
					// What the document's own environment ends with comes first.
					p.push(u.end+"\\"+texEnded+"{"+name+"}", "")
					continue
				}
				if name == "document" {
					p.in = nil // what follows it is not read
					p.flush()
					return texEndAll
				}
				if name == env {
					p.flush()
					return texEndAll
				}
				for _, o := range p.open {
					if o == name {
						p.flush()
						p.ended = name
						return texEndAll
					}
				}
				continue
			}
			p.command(t.s)
			if p.ended != "" {
				if p.ended == env {
					p.ended = ""
				}
				p.flush()
				return texEndAll
			}
		}
	}
}

// texEnded is \end of an environment whose last words were read.
const texEnded = "lam@end"

func (p *texParser) char(c string) {
	twice := func() bool {
		if n := len(p.in); n > 0 && p.in[n-1].at < len(p.in[n-1].s) && p.in[n-1].s[p.in[n-1].at] == c[0] {
			p.in[n-1].at++
			return true
		}
		return false
	}
	if p.st.w.mono && c != "{" && c != "}" && c != "$" && c != "~" {
		p.buf.WriteString(c)
		return
	}
	switch c {
	case "{":
		p.flush()
		if len(p.saved) < 1000 {
			p.saved = append(p.saved, p.st)
		}
	case "}":
		p.flush()
		if n := len(p.saved); n > 0 {
			p.st, p.saved = p.saved[n-1], p.saved[:n-1]
		}
	case "$":
		if twice() {
			p.formula(p.mathUntil("$$"), "")
			return
		}
		p.math(p.mathUntil("$"))
	case "~":
		p.buf.WriteString("\u00a0")
	case "-":
		switch {
		case !twice():
			p.buf.WriteString("-")
		case twice():
			p.buf.WriteString("—")
		default:
			p.buf.WriteString("–")
		}
	case "`":
		if twice() {
			p.buf.WriteString("“")
		} else {
			p.buf.WriteString("‘")
		}
	case "'":
		if twice() {
			p.buf.WriteString("”")
		} else {
			p.buf.WriteString("’")
		}
	case "&", "#":
	default:
		p.buf.WriteString(c)
	}
}

// texAccents are the marks \'e and its kind put on a letter.
var texAccents = map[string]string{"'": "\u0301", "`": "\u0300", "^": "\u0302", "\"": "\u0308", "~": "\u0303", "=": "\u0304", ".": "\u0307",
	"c": "\u0327", "v": "\u030c", "u": "\u0306", "H": "\u030b", "k": "\u0328", "r": "\u030a", "d": "\u0323", "b": "\u0331"}

func (p *texParser) symbol(s string) {
	if mark, ok := texAccents[s]; ok {
		p.accent(mark)
		return
	}
	switch s {
	case "(":
		p.math(p.mathUntil(`\)`))
	case "[":
		p.formula(p.mathUntil(`\]`), "")
	case " ", "\n", "\t", ";", ":":
		p.space()
	case ",":
		p.buf.WriteString("\u202f")
	case "!", "/", "-", "@", ")", "]", ">", "<":
	default:
		p.buf.WriteString(s)
	}
}

func (p *texParser) accent(mark string) {
	switch a := p.arg(); strings.TrimSpace(a) {
	case "":
	case `\i`:
		p.buf.WriteString("i" + mark)
	case `\j`:
		p.buf.WriteString("j" + mark)
	default:
		r := []rune(a)
		p.buf.WriteString(string(r[0]) + mark + string(r[1:]))
	}
}

// Formulas.

// mathUntil reads a formula, with the document's own macros replaced.
func (p *texParser) mathUntil(end string) string {
	var w texWriter
	var in []string // the environments inside it
	for depth := 0; ; {
		t := p.next()
		switch {
		case t.is("&") && len(in) > 0 && strings.HasSuffix(in[len(in)-1], "cases"):
			w.add(`&\quad `) // the room before a condition
			continue
		case t.kind == texEOF, t.kind == texPar && (end == "$" || end == "$$"): // never closed
			return w.String()
		case t.is("{"):
			depth++
		case t.is("}"):
			depth--
		case depth > 0 && t.is("$"):
		case t.is("$") && end == "$$":
			if n := p.next(); !n.is("$") {
				p.back(n)
			}
			return w.String()
		case t.source() == end && (t.kind == texSymbol || t.kind == texChar):
			return w.String()
		}
		if t.kind == texPar {
			continue
		}
		if t.kind != texWord {
			w.token(t)
			continue
		}
		switch t.s {
		case "end":
			name := p.arg()
			if `\end{`+name+`}` == end {
				return w.String()
			}
			w.add(`\end{` + name + `}`)
			in = in[:max(0, len(in)-1)]
		case "begin":
			in = append(in, p.arg())
			w.add(`\begin{` + in[len(in)-1] + `}`)
		case "label":
			w.add(texMark + p.arg() + texMark)
		case "ref", "eqref", "cref", "Cref":
			num := p.known[p.arg()].num
			if t.s != "ref" {
				num = "(" + num + ")"
			}
			w.add(`\text{` + num + `}`)
		case "ensuremath", "medmath", "mathds", "bm", "mathbbm":
			if to := map[string]string{"mathds": `\mathbb`, "mathbbm": `\mathbb`, "bm": `\boldsymbol`}[t.s]; to != "" {
				w.add(to)
			}
		case "xspace", "displaybreak", "allowdisplaybreaks", "nolinebreak", "nobreak", "centering", "vcentcolon":
		case "vspace", "vskip":
			p.arg()
		default:
			if _, plain := texBuiltin[t.s]; plain || !p.expand(t.s) {
				w.token(t)
			}
		}
	}
}

// texMark is around the names of labels in a formula, until it is numbered.
const texMark = "\x00"

func (p *texParser) math(src string) {
	src, _ = p.mathLabels(src)
	if src = strings.TrimSpace(src); src == "" {
		return
	}
	w := p.st.w
	w.text, w.math, w.mono, w.italic = "$"+src+"$", true, false, false
	p.insert(w)
}

// mathLabels takes the labels out of a formula.
func (p *texParser) mathLabels(src string) (string, []string) {
	parts := strings.Split(src, texMark)
	var names []string
	out := ""
	for i, s := range parts {
		if i%2 == 1 {
			names = append(names, s)
		} else {
			out += s
		}
	}
	return out, names
}

// formula adds a formula on lines of its own. env is the environment it is
// in: some number each row.
func (p *texParser) formula(src, env string) {
	p.par()
	b := &texBlock{kind: texFormula}
	name := strings.TrimSuffix(env, "*")
	switch name {
	case "multline", "dmath", "gather":
		name = "gather"
	case "eqnarray", "flalign", "align", "alignat", "xalignat":
		src = texEqnarray.ReplaceAllString(src, "&$1")
		if name == "alignat" || name == "xalignat" {
			src = texLeadingArg.ReplaceAllString(src, "")
		}
		name = "align"
	default:
		name = ""
	}
	rows := []string{src}
	if name != "" {
		rows = texRows(src)
	}
	numbered := env != "" && !strings.HasSuffix(env, "*")
	last := len(rows) - 1
	for i, row := range rows {
		row, labels := p.mathLabels(row)
		num := ""
		switch m := texTag.FindStringSubmatch(row); {
		case m != nil:
			num = m[1]
		case !numbered, strings.Contains(row, `\nonumber`), strings.Contains(row, `\notag`), env == "multline" && i < last:
		case strings.TrimSpace(row) == "":
		default:
			num = p.step("equation")
			row += ` \tag{` + num + `}`
		}
		for _, l := range labels {
			p.labels[l] = texRef{num, "Equation"}
			b.anchors = append(b.anchors, texAnchor(l))
		}
		rows[i] = row
	}
	b.math = strings.TrimSpace(strings.Join(rows, `\\`))
	if name != "" {
		b.math = `\begin{` + name + `}` + b.math + `\end{` + name + `}`
	}
	if strings.TrimSpace(src) != "" {
		p.add(b)
	}
}

var (
	texEqnarray   = regexp.MustCompile(`&\s*(=|<|>|\\[a-z]*eq|\\sim|\\approx|\\equiv|:=)\s*&`)
	texLeadingArg = regexp.MustCompile(`^\s*\{\d+\}`)
	texTag        = regexp.MustCompile(`\\tag\*?\s*\{([^{}]*)\}`)
)

// texRows cuts a formula at the \\ outside braces and inner environments.
func texRows(s string) []string {
	var rows []string
	depth, from := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
		case '\\':
			rest := s[i:]
			switch {
			case strings.HasPrefix(rest, `\begin`):
				depth++
			case strings.HasPrefix(rest, `\end`):
				depth--
			case strings.HasPrefix(rest, `\\`) && depth == 0:
				rows = append(rows, s[from:i])
				from = i + 2
				if end, _ := texBlanks(s, from); end < len(s) && s[end] == '[' {
					if n := strings.IndexByte(s[end:], ']'); n > 0 {
						from = end + n + 1
					}
				}
				i = from - 1
				continue
			}
			i++
		}
	}
	if last := s[from:]; strings.TrimSpace(last) != "" {
		rows = append(rows, last)
	}
	return rows
}

// Numbers.

var texSections = []string{"part", "chapter", "section", "subsection", "subsubsection", "paragraph", "subparagraph"}

// step counts one more of something, and returns its number.
func (p *texParser) step(counter string) string {
	p.counters[counter]++
	n := strconv.Itoa(p.counters[counter])
	level := -1
	for i, s := range texSections {
		if s == counter {
			level = i
		}
	}
	if level < 0 {
		return n
	}
	if counter == "part" {
		return strings.ToUpper(texRoman(p.counters[counter]))
	}
	for _, s := range texSections[level+1:] {
		p.counters[s] = 0
	}
	num, top := "", true
	for _, s := range texSections[1 : level+1] {
		k := p.counters[s]
		if k == 0 && top {
			continue // an article has no chapters
		}
		part := strconv.Itoa(k)
		if top && p.appendix {
			part = strings.ToUpper(texLetterOf(k))
		}
		if !top {
			num += "."
		}
		num, top = num+part, false
	}
	return num
}

// texAnchor is the name a place in the page goes by in links.
func texAnchor(label string) string { return "tex:" + strings.ToLower(label) }

func (p *texParser) heading(name string) {
	star := p.star()
	p.opt() // a shorter one, for the contents
	src := p.arg()
	if p.silent {
		return
	}
	level := 1
	for i, s := range texSections {
		if s == name {
			level = max(1, i-1) // a section is as big as a chapter: few have both
		}
	}
	if level >= 4 { // a heading at the start of its paragraph
		p.par()
		words := p.inline(`\bfseries ` + src)
		p.target = nil
		p.insert(words...)
		p.insert(mdWord{space: true, size: 1}, mdWord{space: true, size: 1})
		p.lead = len(p.words)
		return
	}
	p.par()
	b := &texBlock{kind: texHeading, level: level}
	if !star {
		num := p.step(name)
		p.current = texRef{num, map[bool]string{true: "Appendix", false: strings.ToUpper(name[:1]) + name[1:]}[p.appendix && level == 1]}
		b.words = p.textWords(num+"\u2003", "")
	}
	b.words = append(b.words, p.inline(src)...)
	for i := range b.words {
		b.words[i].bold = true
	}
	p.target = &b.anchors
	p.add(b)
}

func (p *texParser) showTitle() {
	if p.titled || p.title == "" || p.silent {
		return
	}
	p.titled = true
	p.par()
	line := func(size float32, src string, c color.NRGBA, bold bool) {
		words := p.inline(src)
		if len(words) == 0 {
			return
		}
		for i := range words {
			words[i].size *= size
			words[i].bold = words[i].bold || bold
			if words[i].color == mdText {
				words[i].color = c
			}
		}
		p.add(&texBlock{kind: texParagraph, align: texCenter, words: words})
	}
	line(1.7, p.title, mdText, true)
	line(1.05, strings.Join(p.authors, ", "), mdText, false)
	line(0.95, p.date, mdDim, false)
}

// Environments.

// texDrawings are made of commands only their package can follow.
var texDrawings = words(`tikzpicture pgfpicture picture msc sequencediagram forest circuitikz axis pspicture chronology bytefield prooftree CD tikzcd ganttchart`)

// texFormulas are the environments that are formulas.
var texFormulas = words(`equation align gather multline eqnarray flalign alignat xalignat displaymath math dmath`)

// texEnvArgs are what the environments shown as they are take: o for what is
// in brackets, m for an argument.
var texEnvArgs = map[string]string{"minipage": "ooom", "multicols": "m", "wrapfigure": "omom", "wraptable": "omom", "adjustbox": "m", "subfigure": "om", "subtable": "om",
	"tabbing": "", "spacing": "m", "adjustwidth": "mm", "tcolorbox": "o", "mdframed": "o", "frame": "o", "column": "m", "columns": "o", "block": "m", "scope": "o", "threeparttable": "o"}

func (p *texParser) skipArgs(spec string) {
	for _, c := range spec {
		switch c {
		case 'o':
			p.opt()
		case 'm':
			p.arg()
		case '*':
			p.star()
		}
	}
}

func (p *texParser) begin(name string) {
	base := strings.TrimSuffix(name, "*")
	if name == "document" {
		p.par()
		p.silent = false
		p.st = texStyle{w: mdWord{color: mdText, size: 1}}
		p.saved = nil
		return
	}
	switch base {
	case "verbatim", "Verbatim", "lstlisting", "minted", "alltt", "filecontents", "comment":
		p.verbatim(name)
		return
	}
	if texDrawings[base] {
		p.rawUntil(`\end{` + name + `}`)
		p.par()
		p.note("A drawing made in LaTeX (" + base + ") is not shown")
		return
	}
	if texFormulas[base] {
		if base == "math" {
			p.math(p.mathUntil(`\end{math}`))
			return
		}
		env := name
		if base == "displaymath" {
			env = ""
		}
		src := p.mathUntil(`\end{` + name + `}`)
		if !p.silent {
			p.formula(src, env)
		}
		return
	}
	if p.depth >= texMaxDepth {
		return
	}
	p.depth++
	st, saved, list, table, cell, words, to := p.st, p.saved, p.list, p.table, p.cell, []mdWord(nil), p.out
	out, target, current := p.out, p.target, p.current
	p.saved = nil
	inCell := cell != nil
	var cellOut []*texBlock
	if inCell { // a table's cell is one text: what is set in it runs on
		p.flush()
		words = p.words
		p.words, p.cell = nil, nil
		p.out, out = &cellOut, &cellOut
	} else {
		p.par()
	}
	var in []*texBlock
	nest := func(b *texBlock) {
		p.out = &in
		p.run(name, false)
		p.par()
		p.out = out
		b.blocks = in
		if len(in) > 0 {
			p.add(b)
		}
	}
	p.open = append(p.open, name)
	switch {
	case base == "abstract":
		p.showTitle()
		p.add(&texBlock{kind: texHeading, level: 3, words: []mdWord{{text: "Abstract", bold: true, color: mdText, size: 1}}})
		p.run(name, false)
	case base == "itemize" || base == "enumerate" || base == "description" || base == "compactitem" || base == "compactenum" || base == "thebibliography" || base == "acronym" || base == "enumerate*" || base == "itemize*":
		if base == "thebibliography" {
			p.arg()
			p.bibHeading()
		} else {
			p.opt()
		}
		b := &texBlock{kind: texListBlock, ordered: strings.Contains(base, "enum"), runIn: base == "description" || base == "acronym"}
		p.list = b
		p.lists++
		p.st.align = texLeft
		p.out = &in
		p.run(name, false)
		p.par()
		p.out = out
		p.lists--
		if len(b.items) > 0 {
			p.add(b)
		}
		for _, x := range in { // before the first \item
			p.add(x)
		}
	case base == "quote" || base == "quotation" || base == "verse" || base == "displayquote":
		nest(&texBlock{kind: texQuote})
	case base == "center" || base == "flushleft" || base == "flushright":
		p.st.align = map[string]texAlign{"center": texCenter, "flushright": texRight}[base]
		p.run(name, false)
		p.par()
	case base == "figure" || base == "table" || base == "wrapfigure" || base == "wraptable" || base == "algorithm" || base == "listing" || base == "sidewaystable" || base == "sidewaysfigure":
		p.skipArgs(map[bool]string{true: "omom", false: "o"}[strings.HasPrefix(base, "wrap")])
		b := &texBlock{kind: texGroup}
		p.target = &b.anchors
		p.current = texRef{kind: map[bool]string{true: "Table", false: "Figure"}[strings.Contains(base, "table")]}
		if base == "algorithm" || base == "listing" {
			p.current.kind = strings.ToUpper(base[:1]) + base[1:]
		}
		nest(b)
		p.target, p.current = target, current
	case base == "tabular" || base == "tabularx" || base == "tabulary" || base == "longtable" || base == "array" || base == "tblr":
		if base == "tabularx" || base == "tabulary" || base == "tabular" && name != base {
			p.arg()
		}
		p.opt()
		p.tabular(name, p.arg())
	case base == "algorithmic":
		p.opt()
		p.st.align = texLeft
		p.algorithmic(name)
	case base == "proof":
		what, ok := p.opt()
		if !ok {
			what = "Proof"
		}
		p.insert(p.inline(`\itshape ` + what + `.`)...)
		p.insert(mdWord{space: true, size: 1})
		p.run(name, false)
		p.insert(mdWord{space: true, size: 1}, mdWord{text: "□", size: 1, color: mdText})
	case p.theorems[name].title != "":
		t := p.theorems[name]
		title := t.title
		b := &texBlock{kind: texGroup}
		if t.counter != "" {
			num := p.step(t.counter)
			p.current = texRef{num, t.title}
			title += " " + num
		}
		p.target = &b.anchors
		if of, ok := p.opt(); ok {
			title += " (" + of + ")"
		}
		p.insert(p.inline(`\bfseries ` + title + `.`)...)
		p.insert(mdWord{space: true, size: 1})
		p.st.w.italic = t.title != "Definition" && t.title != "Remark" && t.title != "Example"
		nest(b)
	default:
		if u, ok := p.envs[name]; ok {
			if p.expanded < texMaxExpansions && p.size < texMaxExpanded {
				body := texFill(u.body, p.macroArgs(u.texMacro), texMaxExpanded-p.size)
				p.expanded++
				p.size += len(body)
				p.push(body, "")
			}
			p.run(name, false)
			break
		}
		if spec, ok := texEnvArgs[base]; ok {
			p.skipArgs(spec)
		} else {
			p.opt()
		}
		p.run(name, false)
	}
	p.par()
	p.open = p.open[:len(p.open)-1]
	if inCell {
		p.words, out = append(words, texFlat(cellOut)...), to
	}
	p.st, p.saved, p.list, p.table, p.cell, p.out = st, saved, list, table, cell, out
	p.depth--
}

func (p *texParser) note(s string) {
	p.add(&texBlock{kind: texNote, align: texCenter, words: p.textWords(s, "")})
}

func (p *texParser) verbatim(name string) {
	base := strings.TrimSuffix(name, "*")
	lang := ""
	if base != "verbatim" && base != "comment" && base != "alltt" {
		o, _ := p.opt()
		keys := texKeys(o)
		lang = strings.ToLower(keys["language"])
		if base == "minted" {
			lang = strings.ToLower(p.arg())
		}
		if c := keys["caption"]; c != "" && !p.silent {
			p.caption(c, "Listing")
		}
		if l := keys["label"]; l != "" {
			p.labels[l] = p.current
		}
	}
	code := p.rawUntil(`\end{` + name + `}`)
	if base == "comment" || base == "filecontents" {
		return
	}
	p.par()
	if code = strings.TrimRight(strings.TrimPrefix(code, "\n"), " \t\n"); code != "" {
		p.add(&texBlock{kind: texCode, code: code, lang: lang})
	}
}

func (p *texParser) caption(src, kind string) {
	p.par()
	if kind == "" {
		kind = "Figure"
	}
	p.current = texRef{p.step(strings.ToLower(kind)), kind}
	words := p.inline(`\bfseries\small ` + kind + " " + p.current.num + ".")
	words = append(words, mdWord{space: true, size: 0.88})
	words = append(words, p.inline(`\small `+src)...)
	p.add(&texBlock{kind: texParagraph, align: texCenter, words: words})
}

func (p *texParser) item() {
	l := p.list
	if l == nil {
		p.par()
		return
	}
	p.par()
	it := &texItem{}
	label, given := p.opt()
	switch {
	case given:
		it.marker = p.inline(`\bfseries ` + label)
		if it.marker == nil {
			it.marker = []mdWord{}
		}
	case l.ordered:
		n := len(l.items) + 1 - l.marked // those with a mark of their own do not count
		s := strconv.Itoa(n) + "."
		switch p.lists {
		case 2:
			s = "(" + texLetterOf(n) + ")"
		case 3:
			s = texRoman(n) + "."
		}
		it.marker = []mdWord{{text: s, color: mdText, size: 1}}
		p.current = texRef{strings.Trim(s, "()."), "Item"}
	}
	if given {
		l.marked++
	}
	l.items = append(l.items, it)
	p.target = &it.anchors
	p.out = &it.blocks
}

// Tables.

func (p *texParser) tabular(name, spec string) {
	t := &texGrid{bars: map[int]bool{}, rules: map[int][]texSpan{}}
	t.columns(spec, 0)
	p.table = t
	st := p.st
	st.align = texLeft
	var row []texCell
	for {
		p.st, p.saved, p.words = st, nil, nil
		c := texCell{span: 1}
		p.cell = &c
		end := p.run(name, true)
		p.flush()
		c.words = texTrim(p.words)
		p.words = nil
		row = append(row, c)
		if end == texEndCell {
			continue
		}
		if end == texEndRow || len(row) > 1 || len(c.words) > 0 {
			t.rows = append(t.rows, row)
		}
		row = nil
		if end == texEndAll {
			break
		}
	}
	if len(t.rows) > 0 {
		p.add(&texBlock{kind: texTable, table: t, align: p.st.align})
	}
}

// columns reads what a table says of its columns, as in {l|cc|p{3cm}}.
func (t *texGrid) columns(spec string, depth int) {
	r := &texReader{}
	r.push(spec, "")
	for {
		switch c := r.next(); c.s {
		case "":
			return
		case "l", "X", "L", "J":
			t.aligns = append(t.aligns, texLeft)
		case "c", "C":
			t.aligns = append(t.aligns, texCenter)
		case "r", "R", "S":
			t.aligns = append(t.aligns, texRight)
		case "p", "m", "b", "w":
			t.aligns = append(t.aligns, texLeft)
			if c.s == "w" {
				r.arg()
			}
			r.arg()
		case "|":
			t.bars[len(t.aligns)] = true
		case "@", "!", ">", "<":
			r.arg()
		case "*":
			n, _ := strconv.Atoi(strings.TrimSpace(r.arg()))
			of := r.arg()
			for i := 0; i < min(n, 100) && depth < 3 && len(t.aligns) < 200; i++ {
				t.columns(of, depth+1)
			}
		}
	}
}

func (p *texParser) tableRule(spans ...texSpan) {
	if p.table != nil {
		n := len(p.table.rows)
		p.table.rules[n] = append(p.table.rules[n], spans...)
	}
}

// Algorithms.

func (p *texParser) algorithmic(name string) {
	// Each statement is a line, further in inside a loop or a condition.
	at := 0
	var out []*texBlock
	to := p.out
	p.out = &out
	mark := len(out)
	line := func() {
		p.par()
		for ; mark < len(out); mark++ {
			out[mark].indent = at
		}
	}
	bold := func(s string) { p.insert(p.inline(`\textbf{` + s + `}\ `)...); p.space() }
	for {
		t := p.next()
		if t.kind == texEOF {
			break
		}
		if t.kind != texWord {
			p.back(t)
			p.step1()
			continue
		}
		if t.s == "end" {
			p.arg()
			break
		}
		key := strings.ToLower(t.s)
		switch key {
		case "state", "statex", "statement":
			line()
		case "require", "ensure", "input", "output":
			line()
			bold(strings.ToUpper(key[:1]) + key[1:] + ":")
		case "if", "for", "forall", "while", "function", "procedure", "loop", "repeat", "elsif", "else", "until":
			line()
			if key == "elsif" || key == "else" || key == "until" {
				at = max(0, at-1)
			}
			head := map[string]string{"forall": "for all", "elsif": "else if"}[key]
			if head == "" {
				head = key
			}
			bold(head)
			switch key {
			case "function", "procedure":
				p.insert(p.inline(`\textsc{` + p.arg() + `}(` + p.arg() + `)`)...)
			case "loop", "repeat", "else":
			default:
				p.insert(p.inline(p.arg())...)
				if tail := map[string]string{"if": "then", "elsif": "then", "for": "do", "forall": "do", "while": "do"}[key]; tail != "" {
					p.space()
					bold(tail)
				}
			}
			line()
			if key != "until" {
				at++
			}
		case "endif", "endfor", "endwhile", "endfunction", "endprocedure", "endloop":
			line()
			at = max(0, at-1)
		case "return":
			if len(texTrim(p.words)) > 0 && t.s == "RETURN" {
				line()
			}
			bold("return")
		case "comment":
			p.space()
			p.insert(p.inline(`\textcolor{gray}{\itshape ▷ ` + p.arg() + `}`)...)
		case "call":
			p.insert(p.inline(`\textsc{` + p.arg() + `}(` + p.arg() + `)`)...)
		default:
			p.command(t.s)
		}
		if p.ended != "" {
			if p.ended == name {
				p.ended = ""
			}
			break
		}
	}
	line()
	p.out = to
	if len(out) > 0 {
		p.add(&texBlock{kind: texGroup, blocks: out, level: 1})
	}
}

// step1 reads one token that is not a command.
func (p *texParser) step1() {
	switch t := p.next(); t.kind { //nolint:exhaustive // the caller looked at the others
	case texSpace, texPar:
		p.space()
	case texChar:
		p.char(t.s)
	case texSymbol:
		if t.s != "\\" {
			p.symbol(t.s)
		}
	}
}

// Pictures.

func (p *texParser) picture() {
	p.star()
	o, _ := p.opt()
	name := strings.TrimSpace(p.arg())
	if p.silent || name == "" {
		return
	}
	pic := p.files.picture(name, p.pictures)
	if p.cell != nil {
		p.insert(p.textWords("["+path.Base(name)+"]", name)...)
		return
	}
	p.par()
	if pic == nil {
		p.note("Picture: " + name)
		return
	}
	b := &texBlock{kind: texPicture, pic: pic, align: p.st.align}
	if m := texWidth.FindStringSubmatch(texKeys(o)["width"]); m != nil {
		b.width = 1
		if f, err := strconv.ParseFloat(m[1], 32); err == nil && f > 0 {
			b.width = min(1, float32(f))
		}
	}
	p.add(b)
}

var texWidth = regexp.MustCompile(`^\s*([\d.]*)\s*\\(?:line|text|column|h)(?:width|size)`)
