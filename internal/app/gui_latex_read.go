//go:build gui

package app

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reading LaTeX: characters become tokens, and the macros a document defines
// are replaced by what they stand for. It is TeX's way of reading, without
// its category codes, and with limits: a document cannot make it run on.

const (
	texMaxExpansions = 100_000
	texMaxExpanded   = 4 << 20 // bytes all the macros together may come to
	texMaxSame       = 12      // how deep a macro may be inside itself
	texMaxDepth      = 60      // of environments, and of text within text
)

type texTokenKind int

const (
	texEOF    texTokenKind = iota
	texChar                // one character
	texWord                // \name
	texSymbol              // \ and one character
	texSpace               // blanks
	texPar                 // an empty line
)

type texToken struct {
	kind texTokenKind
	s    string // the character, or the name
}

func (t texToken) is(c string) bool { return t.kind == texChar && t.s == c }

// texInput is a piece of source being read; macro is the one it came from.
type texInput struct {
	s     string
	at    int
	macro string
}

type texMacro struct {
	args int
	opt  bool // the first argument is optional
	def  string
	body string
}

// texReader reads tokens from a stack of sources, the innermost macro on top.
type texReader struct {
	in       []texInput
	macros   map[string]texMacro
	from     int // where the last token started, in the source on top
	expanded int
	size     int
}

func (r *texReader) push(s, macro string) {
	if s != "" {
		r.in = append(r.in, texInput{s: s, macro: macro})
	}
}

func isTexLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '@'
}

func (r *texReader) next() texToken {
	for len(r.in) > 0 {
		f := &r.in[len(r.in)-1]
		if f.at >= len(f.s) {
			r.in = r.in[:len(r.in)-1]
			continue
		}
		r.from = f.at
		switch c := f.s[f.at]; {
		case c == '\\':
			f.at++
			from := f.at
			for f.at < len(f.s) && isTexLetter(f.s[f.at]) {
				f.at++
			}
			if f.at > from {
				name := f.s[from:f.at]
				// Blanks after a name end it and are not shown.
				end, lines := texBlanks(f.s, f.at)
				if lines < 2 {
					f.at = end
				}
				return texToken{texWord, name}
			}
			if f.at >= len(f.s) {
				return texToken{texSymbol, " "}
			}
			_, n := utf8.DecodeRuneInString(f.s[f.at:])
			f.at += n
			return texToken{texSymbol, f.s[from:f.at]}
		case c == '%':
			n := strings.IndexByte(f.s[f.at:], '\n')
			if n < 0 {
				f.at = len(f.s)
				continue
			}
			f.at += n + 1
			end, lines := texBlanks(f.s, f.at)
			f.at = end
			if lines > 0 {
				return texToken{kind: texPar}
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			end, lines := texBlanks(f.s, f.at)
			f.at = end
			if lines > 1 {
				return texToken{kind: texPar}
			}
			return texToken{texSpace, " "}
		default:
			_, n := utf8.DecodeRuneInString(f.s[f.at:])
			f.at += n
			return texToken{texChar, f.s[f.at-n : f.at]}
		}
	}
	return texToken{}
}

// texBlanks is where the blanks from at end, and the line ends in them.
func texBlanks(s string, at int) (end, lines int) {
	for ; at < len(s) && strings.IndexByte(" \t\r\n", s[at]) >= 0; at++ {
		if s[at] == '\n' {
			lines++
		}
	}
	return at, lines
}

// back puts the token just read back.
func (r *texReader) back(t texToken) {
	if n := len(r.in); t.kind != texEOF && n > 0 {
		r.in[n-1].at = r.from
	}
}

func (r *texReader) macro() string {
	if len(r.in) == 0 {
		return ""
	}
	return r.in[len(r.in)-1].macro
}

func (t texToken) source() string {
	switch t.kind {
	case texWord:
		return "\\" + t.s + " " // the blank is not shown, and keeps it apart
	case texSymbol:
		return "\\" + t.s
	case texPar:
		return "\n\n"
	}
	return t.s
}

// texWriter puts tokens back into source.
type texWriter struct {
	strings.Builder
	name bool // the last one was a name, which a letter would run on from
}

func (w *texWriter) add(s string) {
	if s == "" {
		return
	}
	if w.name && isTexLetter(s[0]) {
		w.WriteByte(' ')
	}
	w.name = false
	w.WriteString(s)
}

func (w *texWriter) token(t texToken) {
	if t.kind == texWord {
		w.add("\\" + t.s)
		w.name = true
		return
	}
	w.add(t.source())
}

// skipSpace reads past blanks, but not past an empty line.
func (r *texReader) skipSpace() texToken {
	for {
		if t := r.next(); t.kind != texSpace {
			return t
		}
	}
}

// arg reads an argument: what is in braces, or one token.
func (r *texReader) arg() string {
	t := r.skipSpace()
	switch {
	case t.kind == texEOF, t.is("}"):
		r.back(t)
		return ""
	case !t.is("{"):
		return strings.TrimSuffix(t.source(), " ")
	}
	return r.until("}")
}

// until reads up to a closing character outside any braces.
func (r *texReader) until(end string) string {
	var w texWriter
	for depth := 0; ; {
		t := r.next()
		switch {
		case t.kind == texEOF, depth == 0 && t.is(end):
			return w.String()
		case t.is("{"):
			depth++
		case t.is("}"):
			depth--
		}
		w.token(t)
	}
}

// opt reads an optional argument, in brackets.
func (r *texReader) opt() (string, bool) {
	t := r.skipSpace()
	if !t.is("[") {
		r.back(t)
		return "", false
	}
	return r.until("]"), true
}

// star reads the * that may follow a name.
func (r *texReader) star() bool {
	t := r.skipSpace()
	if t.is("*") {
		return true
	}
	r.back(t)
	return false
}

// raw reads an argument as it is written, for a web address or a \verb.
func (r *texReader) raw() string {
	for len(r.in) > 0 && r.in[len(r.in)-1].at >= len(r.in[len(r.in)-1].s) {
		r.in = r.in[:len(r.in)-1]
	}
	if len(r.in) == 0 {
		return ""
	}
	f := &r.in[len(r.in)-1]
	f.at, _ = texBlanks(f.s, f.at)
	if f.at >= len(f.s) {
		return ""
	}
	if f.s[f.at] != '{' {
		_, n := utf8.DecodeRuneInString(f.s[f.at:])
		mark := f.s[f.at : f.at+n]
		f.at += n
		end := strings.Index(f.s[f.at:], mark)
		if end < 0 {
			end = len(f.s) - f.at
		}
		s := f.s[f.at : f.at+end]
		f.at = min(len(f.s), f.at+end+n)
		return s
	}
	f.at++
	from, depth := f.at, 0
	for ; f.at < len(f.s); f.at++ {
		switch f.s[f.at] {
		case '\\':
			f.at++
		case '{':
			depth++
		case '}':
			if depth--; depth < 0 {
				f.at++
				return f.s[from : f.at-1]
			}
		}
	}
	f.at = len(f.s)
	return f.s[from:]
}

// rawUntil reads as it is written up to end, which it reads past.
func (r *texReader) rawUntil(end string) string {
	if len(r.in) == 0 {
		return ""
	}
	f := &r.in[len(r.in)-1]
	n := strings.Index(f.s[f.at:], end)
	if n < 0 {
		s := f.s[f.at:]
		f.at = len(f.s)
		return s
	}
	s := f.s[f.at : f.at+n]
	f.at += n + len(end)
	return s
}

// expand replaces a macro of the document by what it stands for; false when
// there is none, or it has gone on for too long.
func (r *texReader) expand(name string) bool {
	m, ok := r.macros[name]
	if !ok || r.expanded >= texMaxExpansions || r.size >= texMaxExpanded {
		return false
	}
	same := 0
	for _, f := range r.in {
		if f.macro == name {
			same++
		}
	}
	if same >= texMaxSame {
		return false
	}
	body := texFill(m.body, r.macroArgs(m), texMaxExpanded-r.size)
	r.expanded++
	r.size += len(body)
	r.push(body, name)
	return true
}

// macroArgs reads the arguments a macro takes.
func (r *texReader) macroArgs(m texMacro) []string {
	args := make([]string, 0, m.args)
	if m.opt {
		a, given := r.opt()
		if !given {
			a = m.def
		}
		args = append(args, a)
	}
	for len(args) < m.args {
		args = append(args, r.arg())
	}
	return args
}

// texFill puts arguments in the place of #1, #2…
func texFill(body string, args []string, limit int) string {
	if !strings.Contains(body, "#") {
		return body
	}
	var b strings.Builder
	for i := 0; i < len(body) && b.Len() < limit; i++ {
		if body[i] != '#' || i+1 >= len(body) {
			b.WriteByte(body[i])
			continue
		}
		i++
		if n := int(body[i] - '1'); n >= 0 && n < len(args) {
			// An argument must not run on from a name before it.
			if s := b.String(); args[n] != "" && isTexLetter(args[n][0]) && texEndsInName(s) {
				b.WriteByte(' ')
			}
			b.WriteString(args[n])
		} else if body[i] == '#' {
			b.WriteByte('#')
		}
	}
	return b.String()
}

func texEndsInName(s string) bool {
	i := len(s)
	for i > 0 && isTexLetter(s[i-1]) {
		i--
	}
	back := 0
	for i > back && s[i-1-back] == '\\' {
		back++
	}
	return i < len(s) && back%2 == 1
}

// define reads the rest of \newcommand, \def and their kind.
func (r *texReader) define(how string) {
	name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(func() string {
		if how == "newcommand" || how == "providecommand" {
			r.star()
		}
		return r.arg()
	}()), "\\"))
	var m texMacro
	switch how {
	case "let":
		t := r.skipSpace()
		if t.is("=") {
			t = r.skipSpace()
		}
		if old, ok := r.macros[t.s]; ok && t.kind == texWord {
			m = old
		} else {
			m.body = t.source()
		}
	case "def":
		for t := r.next(); !t.is("{"); t = r.next() {
			switch {
			case t.kind == texEOF:
				return
			case t.is("#"):
				m.args++
			}
		}
		m.args = min(m.args, 9)
		m.body = r.until("}")
	default:
		if n, ok := r.opt(); ok {
			k, _ := strconv.Atoi(strings.TrimSpace(n))
			m.args = max(0, min(k, 9))
			m.def, m.opt = r.opt()
			m.opt = m.opt && m.args > 0
		}
		m.body = r.arg()
	}
	if name == "" || texKeep[name] {
		return
	}
	if _, taken := r.macros[name]; taken && how == "providecommand" {
		return
	}
	r.macros[name] = m
}

// texKeep are the names a document may define again that lam shows by itself:
// what they are defined as is for a printer.
var texKeep = words(`begin end item section subsection subsubsection paragraph chapter part label ref cite caption maketitle footnote input include documentclass document par`)

// skipIf reads past a branch of a conditional not taken: up to its \else when
// orElse, or to its \fi.
func (r *texReader) skipIf(orElse bool) {
	for depth := 0; ; {
		t := r.next()
		switch {
		case t.kind == texEOF:
			return
		case t.kind != texWord:
		case t.s == "fi":
			if depth == 0 {
				return
			}
			depth--
		case t.s == "else" && depth == 0 && orElse:
			return
		case texIsIf(t.s):
			depth++
		}
	}
}

func texIsIf(name string) bool {
	return strings.HasPrefix(name, "if") && name != "iff" && name != "ifthenelse"
}

// texRoman is a number as i, ii, iii…
func texRoman(n int) string {
	var b strings.Builder
	for _, d := range []struct {
		v int
		s string
	}{{1000, "m"}, {900, "cm"}, {500, "d"}, {400, "cd"}, {100, "c"}, {90, "xc"}, {50, "l"}, {40, "xl"}, {10, "x"}, {9, "ix"}, {5, "v"}, {4, "iv"}, {1, "i"}} {
		for ; n >= d.v; n -= d.v {
			b.WriteString(d.s)
		}
	}
	return b.String()
}

func texLetterOf(n int) string {
	if n < 1 || n > 26 {
		return strconv.Itoa(n)
	}
	return string(rune('a' + n - 1))
}

// texKeys reads "a=b, c={d, e}" as a map; a key alone is "".
func texKeys(s string) map[string]string {
	out := map[string]string{}
	for _, part := range texSplit(s, ',') {
		k, v, _ := strings.Cut(part, "=")
		if k = strings.TrimSpace(k); k != "" {
			out[k] = texUnbrace(v)
		}
	}
	return out
}

func texUnbrace(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1 && s[0] == '{' && s[len(s)-1] == '}' {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// texSplit cuts at a separator outside braces.
func texSplit(s string, sep byte) []string {
	var out []string
	depth, from := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case c == '{':
			depth++
		case c == '}':
			depth--
		case c == sep && depth == 0:
			out = append(out, s[from:i])
			from = i + 1
		}
	}
	return append(out, s[min(from, len(s)):])
}

func texList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}
