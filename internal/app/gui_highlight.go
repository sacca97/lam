//go:build gui

package app

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Files are coloured by a small scanner that knows comments, strings,
// numbers and keywords, not grammars: enough to read by.

type synKind uint8

const (
	synPlain synKind = iota
	synComment
	synString
	synNumber
	synKeyword
)

// synSpan is a piece of a line in one colour, by bytes.
type synSpan struct {
	from, to int
	kind     synKind
}

type language struct {
	line     []string    // what starts a comment to the end of the line
	block    [][2]string // what starts and ends one over many
	quotes   string      // each ends on its line
	long     []string    // quotes over many lines
	keywords map[string]bool
}

const highlightMax = 1 << 20 // bytes; a longer file is shown plain

func words(s string) map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(s) {
		m[w] = true
	}
	return m
}

var (
	cBlock = [][2]string{{"/*", "*/"}}

	langGo     = &language{[]string{"//"}, cBlock, `"'`, []string{"`"}, words(`break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false iota any bool byte error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64`)}
	langJS     = &language{[]string{"//"}, cBlock, `"'`, []string{"`"}, words(`abstract as async await break case catch class const continue debugger declare default delete do else enum export extends false finally for from function get if implements import in instanceof interface let namespace new null of private protected public readonly return set static super switch this throw true try type typeof undefined var void while yield any boolean number string never unknown`)}
	langC      = &language{[]string{"//"}, cBlock, `"'`, nil, words(`auto bool break case catch char class const constexpr continue default delete do double else enum explicit extern false final float for friend goto if inline int long mutable namespace new noexcept nullptr operator override private protected public return short signed sizeof static struct switch template this throw true try typedef typename union unsigned using virtual void volatile while NULL #include #define #if #ifdef #ifndef #else #elif #endif #pragma #undef`)}
	langJVM    = &language{[]string{"//"}, cBlock, `"'`, []string{`"""`}, words(`abstract as boolean break by byte case catch char class companion const constructor continue data default do double else enum extends false final finally float for fun if implements import in init inner instanceof int interface internal is lateinit long native new null object open operator out override package private protected public record return sealed short static super suspend switch synchronized this throw throws transient true try typealias val var void volatile when where while yield`)}
	langRust   = &language{[]string{"//"}, cBlock, `"`, nil, words(`as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while bool char f32 f64 i8 i16 i32 i64 i128 isize str u8 u16 u32 u64 u128 usize String Vec Option Result Some None Ok Err`)}
	langSwift  = &language{[]string{"//"}, cBlock, `"`, []string{`"""`}, words(`actor any as associatedtype async await break case catch class continue default defer deinit do else enum extension false fileprivate final for func guard if import in init inout internal is lazy let mutating nil open override private protocol public repeat rethrows return self Self some static struct super switch throw throws true try typealias unowned var weak where while`)}
	langPython = &language{[]string{"#"}, nil, `"'`, []string{`"""`, `'''`}, words(`and as assert async await break case class continue def del elif else except False finally for from global if import in is lambda match None nonlocal not or pass raise return self True try while with yield`)}
	langShell  = &language{[]string{"#"}, nil, `"'`, nil, words(`case do done elif else esac export fi for function if in local readonly return set shift source then trap unset until while exit echo cd`)}
	langRuby   = &language{[]string{"#"}, nil, `"'`, nil, words(`alias and begin break case class def do else elsif end ensure false for if in module next nil not or redo require rescue retry return self super then true undef unless until when while yield`)}
	langConf   = &language{[]string{"#", ";"}, nil, `"'`, []string{`"""`, `'''`}, words(`true false null yes no on off`)}
	langMake   = &language{[]string{"#"}, nil, `"'`, nil, words(`ifeq ifneq ifdef ifndef else endif include define endef export override .PHONY FROM RUN CMD COPY ADD ENV ARG WORKDIR ENTRYPOINT EXPOSE USER VOLUME LABEL AS`)}
	langTeX    = &language{line: []string{"%"}}
	langJSON   = &language{[]string{"//"}, cBlock, `"`, nil, words(`true false null`)}
	langCSS    = &language{nil, cBlock, `"'`, nil, words(`@media @import @keyframes @font-face @supports !important`)}
	langSQL    = &language{[]string{"--"}, cBlock, `'"`, nil, words(`add all alter and as asc begin between by case check column commit constraint create cross default delete desc distinct drop else end exists foreign from full group having in index inner insert into is join key left like limit not null offset on or order outer primary references right rollback select set table then transaction union unique update values view when where with ADD ALL ALTER AND AS ASC BEGIN BETWEEN BY CASE CHECK COLUMN COMMIT CONSTRAINT CREATE CROSS DEFAULT DELETE DESC DISTINCT DROP ELSE END EXISTS FOREIGN FROM FULL GROUP HAVING IN INDEX INNER INSERT INTO IS JOIN KEY LEFT LIKE LIMIT NOT NULL OFFSET ON OR ORDER OUTER PRIMARY REFERENCES RIGHT ROLLBACK SELECT SET TABLE THEN TRANSACTION UNION UNIQUE UPDATE VALUES VIEW WHEN WHERE WITH`)}
	langLua    = &language{[]string{"--"}, [][2]string{{"--[[", "]]"}}, `"'`, nil, words(`and break do else elseif end false for function goto if in local nil not or repeat return then true until while`)}
	langMarkup = &language{nil, [][2]string{{"<!--", "-->"}}, `"`, nil, nil}
)

// languages are the languages by extension, name or fence.
var languages = map[string]*language{
	"go": langGo, "mod": langGo, "js": langJS, "jsx": langJS, "mjs": langJS, "cjs": langJS, "ts": langJS, "tsx": langJS, "javascript": langJS, "typescript": langJS,
	"c": langC, "h": langC, "cc": langC, "cpp": langC, "cxx": langC, "hpp": langC, "c++": langC, "cs": langJVM, "m": langC, "glsl": langC,
	"java": langJVM, "kt": langJVM, "kts": langJVM, "kotlin": langJVM, "gradle": langJVM, "scala": langJVM, "dart": langJVM, "php": langJS,
	"rs": langRust, "rust": langRust, "swift": langSwift, "zig": langRust,
	"py": langPython, "python": langPython, "pyi": langPython, "sh": langShell, "bash": langShell, "zsh": langShell, "fish": langShell, "shell": langShell,
	"rb": langRuby, "ruby": langRuby, "yml": langConf, "yaml": langConf, "toml": langConf, "ini": langConf, "conf": langConf, "cfg": langConf, "service": langConf, "desktop": langConf,
	"makefile": langMake, "mk": langMake, "dockerfile": langMake, "containerfile": langMake, "cmake": langMake,
	"tex": langTeX, "sty": langTeX, "cls": langTeX, "bib": langTeX,
	"json": langJSON, "jsonc": langJSON, "css": langCSS, "scss": langJS, "sql": langSQL, "lua": langLua,
	"html": langMarkup, "xml": langMarkup, "svg": langMarkup, "vue": langMarkup, "plist": langMarkup,
}

func languageOf(name string) *language {
	base := strings.ToLower(path.Base(name))
	if ext := strings.TrimPrefix(path.Ext(base), "."); ext != "" {
		return languages[ext]
	}
	return languages[base]
}

// highlight splits each line into spans that cover it whole.
func (l *language) highlight(lines []string) [][]synSpan {
	out := make([][]synSpan, len(lines))
	until, kind := "", synPlain // what ends the comment or string left open
	for i, s := range lines {
		out[i], until, kind = l.scan(nil, s, until, kind)
	}
	return out
}

// scan colours one line. The spans it returns are in the room of into, whose
// contents it writes over.
func (l *language) scan(into []synSpan, s, until string, kind synKind) (spans []synSpan, open string, openKind synKind) {
	spans = into[:0]
	add := func(from, to int, k synKind) {
		if from >= to {
			return
		}
		if n := len(spans); n > 0 && spans[n-1].kind == k {
			spans[n-1].to = to
			return
		}
		spans = append(spans, synSpan{from, to, k})
	}
	at := 0
	// long takes what ends with end, from from, searching past skip bytes.
	long := func(from, skip int, end string, k synKind) bool {
		if n := strings.Index(s[from+skip:], end); n >= 0 {
			at = from + skip + n + len(end)
			add(from, at, k)
			return true
		}
		add(from, len(s), k)
		return false
	}
	if until != "" && !long(0, 0, until, kind) {
		return spans, until, kind
	}
scan:
	for at < len(s) {
		rest := s[at:]
		for _, b := range l.block {
			if strings.HasPrefix(rest, b[0]) {
				if !long(at, len(b[0]), b[1], synComment) {
					return spans, b[1], synComment
				}
				continue scan
			}
		}
		for _, c := range l.line {
			// "#" and ";" also stand inside words: a comment follows a blank.
			if strings.HasPrefix(rest, c) && (len(c) > 1 || at == 0 || s[at-1] == ' ' || s[at-1] == '\t') {
				add(at, len(s), synComment)
				return spans, "", synPlain
			}
		}
		for _, q := range l.long {
			if strings.HasPrefix(rest, q) {
				if !long(at, len(q), q, synString) {
					return spans, q, synString
				}
				continue scan
			}
		}
		r, n := utf8.DecodeRuneInString(rest)
		switch {
		case r == '\\' && l == langTeX:
			end := 1
			for end < len(rest) && (rest[end] >= 'a' && rest[end] <= 'z' || rest[end] >= 'A' && rest[end] <= 'Z' || rest[end] == '@') {
				end++
			}
			if _, n := utf8.DecodeRuneInString(rest[1:]); end == 1 { // a sign, such as \%
				end += n
			}
			add(at, at+end, synKeyword)
			at += end
		case strings.ContainsRune(l.quotes, r):
			end := quoteEnd(rest, byte(r))
			if end == 0 { // an apostrophe, or a string left open
				add(at, at+n, synPlain)
				at += n
				continue
			}
			add(at, at+end, synString)
			at += end
		case wordStart(r):
			end := n
			for end < len(rest) {
				r, n := utf8.DecodeRuneInString(rest[end:])
				if !wordStart(r) && !unicode.IsDigit(r) || strings.ContainsRune("#@!.", r) {
					break
				}
				end += n
			}
			k := synPlain
			if l.keywords[rest[:end]] {
				k = synKeyword
			}
			add(at, at+end, k)
			at += end
		case r >= '0' && r <= '9':
			end := 1
			for end < len(rest) && (rest[end] >= '0' && rest[end] <= '9' || rest[end] >= 'a' && rest[end] <= 'z' || rest[end] >= 'A' && rest[end] <= 'Z' || rest[end] == '.' || rest[end] == '_') {
				end++
			}
			add(at, at+end, synNumber)
			at += end
		default:
			add(at, at+n, synPlain)
			at += n
		}
	}
	return spans, "", synPlain
}

func wordStart(r rune) bool { return unicode.IsLetter(r) || strings.ContainsRune("_#@!.", r) }

// quoteEnd is how long the string that starts s is; 0 when it does not end.
func quoteEnd(s string, q byte) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case q:
			return i + 1
		}
	}
	return 0
}
