//go:build gui

package app

import (
	"image/color"
	"strconv"
	"strings"
	"unicode"
)

// texBuiltin are the commands that are others put together.
var texBuiltin = map[string]string{
	"textbf": `{\bfseries #1}`, "textit": `{\itshape #1}`, "textsl": `{\itshape #1}`, "emph": `{\em #1}`, "texttt": `{\ttfamily #1}`, "textsc": `{\scshape #1}`,
	"textrm": `{\rmfamily #1}`, "textsf": `{\rmfamily #1}`, "textup": `{\upshape #1}`, "textmd": `{\mdseries #1}`, "textnormal": `{\normalfont #1}`,
	"mbox": `{#1}`, "hbox": `{#1}`, "fbox": `{#1}`, "text": `{#1}`, "enquote": "``#1''", "say": "``#1''", "uline": `{#1}`, "underline": `{#1}`, "textquote": "``#1''",
	"st": `{\lam@strike #1}`, "sout": `{\lam@strike #1}`, "textcolor": `{\color{#1}#2}`, "colorbox": `{#2}`, "makecell": `\begin{tabular}{c}#1\end{tabular}`, "shortstack": `\begin{tabular}{c}#1\end{tabular}`,
	"textlarger": `{\large #1}`, "textsmaller": `{\small #1}`, "SI": `$#1\,\mathrm{#2}$`, "num": `$#1$`, "qty": `$#1\,\mathrm{#2}$`, "si": `$\mathrm{#1}$`, "unit": `$\mathrm{#1}$`,
	"ensuremath": `$#1$`, "path": `\url{#1}`, "texorpdfstring": `{#1}`, "resizebox": `{#3}`, "scalebox": `{#2}`, "rotatebox": `{#2}`, "parbox": `{#2}`, "raisebox": `{#2}`,
	"footnotesize": `\small `, "scriptsize": `\small `, "tiny": `\small `, "LARGE": `\Large `, "huge": `\Large `, "Huge": `\Large `, "MakeUppercase": `{#1}`,
}

// texSkips are the commands that say nothing on a screen, with what they
// take: * a star, o what is in brackets, m an argument.
var texSkips = map[string]string{
	"documentclass": "om", "usepackage": "om", "RequirePackage": "om", "PassOptionsToPackage": "mm", "bibliographystyle": "m", "citestyle": "m", "setcitestyle": "m",
	"vspace": "*m", "hspace": "*m", "vskip": "", "setlength": "mm", "addtolength": "mm", "setcounter": "mm", "addtocounter": "mm", "newcounter": "mo", "newlength": "m",
	"pagestyle": "m", "thispagestyle": "m", "pagenumbering": "m", "hypersetup": "m", "geometry": "m", "lstset": "m", "lstdefinestyle": "mm", "lstdefinelanguage": "omom", "sisetup": "m",
	"tikzset": "m", "usetikzlibrary": "m", "pgfplotsset": "m", "usepgfplotslibrary": "m", "captionsetup": "om", "setlist": "om", "definecolor": "mmm", "colorlet": "mm", "acsetup": "m",
	"titleformat": "*mommmm", "titlespacing": "*mmmm", "newcolumntype": "mom", "DeclareCaptionType": "m", "hyphenation": "m", "phantomsection": "", "addcontentsline": "mmm", "include@": "",
	"renewenvironment@": "", "AtBeginDocument": "m", "AtEndDocument": "m", "thanks": "m", "affiliation": "m", "affil": "om", "email": "m", "orcid": "m", "institute": "m", "institution": "m",
	"authornote": "m", "authornotemark": "o", "keywords": "m", "ccsdesc": "om", "acmConference": "ommm", "acmBooktitle": "m", "acmYear": "m", "acmISBN": "m", "acmDOI": "m", "acmPrice": "m", "acmJournal": "m",
	"copyrightyear": "m", "setcopyright": "m", "settopmatter": "m", "received": "om", "shortauthors": "", "markboth": "mm", "markright": "m", "IEEEoverridecommandlockouts": "", "IEEEpubid": "m",
	"nocite": "m", "graphicspath@": "", "rule": "omm", "phantom": "m", "hphantom": "m", "vphantom": "m", "cline@": "", "rowcolor": "omoo", "cellcolor": "om", "columncolor": "om", "rowcolors": "ommm", "extrarowheight": "",
	"fontsize": "mm", "selectfont": "", "linespread": "m", "enlargethispage": "*m", "needspace": "m", "input@": "", "index": "m", "todo": "om", "looseness": "", "pdfbookmark": "omm", "acresetall": "", "glsresetall": "",
	"makeglossaries": "", "printglossary": "o", "makeatletter": "", "makeatother": "", "balance": "", "newblock": "", "protect": "", "relax": "", "DeclareGraphicsExtensions": "m", "theoremstyle": "m", "crefname": "mmm", "Crefname": "mmm",
	"numberwithin": "mm", "allowdisplaybreaks": "o", "addvspace": "m", "arraystretch": "", "tabcolsep": "", "raggedright": "", "raggedleft": "", "sloppy": "", "columnbreak": "", "listoffigures": "", "listoftables": "", "tableofcontents": "",
}

// texSymbols are the commands that stand for a character.
var texSymbols = map[string]string{
	"textbackslash": `\`, "ldots": "…", "dots": "…", "textellipsis": "…", "textemdash": "—", "textendash": "–", "textasciitilde": "~", "textasciicircum": "^", "textunderscore": "_", "textbar": "|",
	"textless": "<", "textgreater": ">", "textquotesingle": "'", "textquotedbl": "\"", "textquotedblleft": "“", "textquotedblright": "”", "textquoteleft": "‘", "textquoteright": "’",
	"textbullet": "•", "textdegree": "°", "textregistered": "®", "texttrademark": "™", "textcopyright": "©", "copyright": "©", "S": "§", "P": "¶", "dag": "†", "ddag": "‡", "pounds": "£", "euro": "€", "texteuro": "€",
	"ss": "ß", "ae": "æ", "AE": "Æ", "oe": "œ", "OE": "Œ", "o": "ø", "O": "Ø", "aa": "å", "AA": "Å", "l": "ł", "L": "Ł", "i": "ı", "j": "ȷ", "lbrack": "[", "rbrack": "]", "textpm": "±", "texttimes": "×", "textmu": "µ",
	"LaTeX": "LaTeX", "TeX": "TeX", "LaTeXe": "LaTeX2ε", "BibTeX": "BibTeX", "checkmark": "✓", "cmark": "✓", "xmark": "✗", "textrightarrow": "→", "textleftarrow": "←", "qed": "□", "slash": "/", "textperthousand": "‰", "percent": "%",
	"eg": "e.g.", "ie": "i.e.", "etal": "et al.", "textvisiblespace": "␣", "guillemotleft": "«", "guillemotright": "»", "nobreakspace": "\u00a0", "textcommabelow": "",
}

// texDings are the symbols of \ding most used.
var texDings = map[string]string{"51": "✓", "52": "✔", "53": "✕", "54": "✖", "55": "✗", "56": "✘", "72": "★", "73": "☆", "108": "●", "110": "■", "113": "❑", "182": "❶", "183": "❷", "184": "❸", "185": "❹", "186": "❺", "228": "➤"}

var texColors = map[string]color.NRGBA{
	"red": {R: 215, G: 40, B: 40, A: 255}, "blue": {R: 40, G: 90, B: 220, A: 255}, "green": {R: 30, G: 150, B: 60, A: 255}, "orange": {R: 225, G: 120, B: 20, A: 255}, "purple": {R: 140, G: 60, B: 190, A: 255},
	"cyan": {R: 20, G: 150, B: 180, A: 255}, "magenta": {R: 200, G: 40, B: 160, A: 255}, "teal": {R: 20, G: 130, B: 130, A: 255}, "brown": {R: 150, G: 90, B: 40, A: 255}, "violet": {R: 120, G: 60, B: 180, A: 255},
	"yellow": {R: 170, G: 140, B: 10, A: 255}, "olive": {R: 120, G: 120, B: 20, A: 255}, "pink": {R: 220, G: 100, B: 140, A: 255},
	"gray": mdDim, "darkgray": mdDim, "lightgray": mdDim, "black": mdText, "white": mdText,
}

func (p *texParser) command(name string) {
	if p.expand(name) {
		return
	}
	if s, ok := texSymbols[name]; ok {
		p.buf.WriteString(s)
		return
	}
	if spec, ok := texSkips[name]; ok {
		p.skipArgs(spec)
		return
	}
	if p.styleCommand(name) || p.referCommand(name) || p.tableCommand(name) {
		return
	}
	if texIsIf(name) {
		// Nothing is known of what is asked, but for the document's own flags.
		if v, ok := p.flags[name[2:]]; !ok && name != "iftrue" || ok && !v {
			p.skipIf(true)
		}
		return
	}
	for _, v := range []string{"true", "false"} {
		if flag, ok := strings.CutSuffix(name, v); ok {
			if _, known := p.flags[flag]; known {
				p.flags[flag] = v == "true"
				return
			}
		}
	}
	switch name {
	case "newcommand", "renewcommand", "providecommand", "DeclareRobustCommand", "newcommandx":
		p.define(map[bool]string{true: "providecommand", false: "newcommand"}[name == "providecommand"])
	case "def", "gdef", "edef", "xdef", "let":
		p.define(map[bool]string{true: "let", false: "def"}[name == "let"])
	case "DeclareMathOperator":
		op := `\operatorname`
		if p.star() {
			op += "*"
		}
		n := strings.TrimPrefix(strings.TrimSpace(p.arg()), `\`)
		p.macros[n] = texMacro{body: op + "{" + p.arg() + "}"}
	case "newenvironment", "renewenvironment":
		p.star()
		n := strings.TrimSpace(p.arg())
		var e texEnv
		if a, ok := p.opt(); ok {
			k, _ := strconv.Atoi(strings.TrimSpace(a))
			e.args = max(0, min(k, 9))
			e.def, e.opt = p.opt()
			e.opt = e.opt && e.args > 0
		}
		e.body, e.end = p.arg(), p.arg()
		p.envs[n] = e
	case "newtheorem":
		star := p.star()
		n := strings.TrimSpace(p.arg())
		counter, shared := p.opt()
		t := texTheorem{p.arg(), n}
		p.opt()
		if t0, ok := p.theorems[strings.TrimSpace(counter)]; shared && ok {
			t.counter = t0.counter
		}
		if star {
			t.counter = ""
		}
		p.theorems[n] = t
	case "newif":
		p.flags[strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(p.arg()), `\`), "if")] = false
	case "else": // of the branch taken
		p.skipIf(false)
	case "fi":
	case "begin":
		p.begin(strings.TrimSpace(p.arg()))
	case "part", "chapter", "section", "subsection", "subsubsection", "paragraph", "subparagraph":
		p.heading(name)
	case "appendix", "appendices":
		if !p.appendix {
			p.appendix = true
			clear(p.counters)
		}
	case "title":
		p.opt()
		p.title = p.arg()
	case "author":
		p.opt()
		a := p.arg()
		if strings.TrimSpace(a) != "" {
			p.authors = append(p.authors, a)
		}
	case "and", "And", "AND":
		p.flush()
		p.words = texTrim(p.words)
		p.buf.WriteString(",")
		p.space()
	case "date":
		p.date = p.arg()
	case "today":
	case "maketitle":
		p.showTitle()
	case "par", "newpage", "clearpage", "cleardoublepage", "bigskip", "medskip", "smallskip", "vfill", "pagebreak":
		if p.cell == nil {
			p.par()
		}
	case "newline", "linebreak":
		p.insert(mdWord{newline: true})
	case "quad", "qquad", "enspace", "thinspace", "hfill", "space":
		p.space()
	case "input", "include", "subfile":
		n := strings.TrimSpace(p.arg())
		src, ok := p.files.text(n, ".tex")
		switch {
		case !ok:
			if !p.silent {
				p.par()
				p.note("Not found: " + n)
			}
		case p.expanded < texMaxExpansions && p.size < texMaxExpanded && !p.reading(n):
			p.expanded++
			p.size += len(src)
			p.push(src, texFrom+n)
		}
	case "graphicspath":
		r := &texReader{}
		r.push(p.arg(), "")
		for t := r.skipSpace(); t.is("{"); t = r.skipSpace() {
			p.pictures = append(p.pictures, r.until("}"))
		}
	case "includegraphics", "includesvg":
		p.picture()
	case "caption", "captionof", "subcaption", "caption*":
		star, kind := p.star(), p.current.kind
		if name == "captionof" {
			kind = p.arg()
			kind = strings.ToUpper(kind[:min(1, len(kind))]) + kind[min(1, len(kind)):]
		}
		p.opt()
		src := p.arg()
		if p.silent {
			return
		}
		if star || name == "subcaption" {
			p.par()
			p.add(&texBlock{kind: texParagraph, align: texCenter, words: p.inline(`\small ` + src)})
			return
		}
		p.caption(src, kind)
	case "item":
		p.item()
	case "footnote":
		p.opt()
		src := p.arg()
		if p.silent {
			return
		}
		p.notes = append(p.notes, src)
		w := p.superscript(strconv.Itoa(len(p.notes)))
		w.link, w.color = "#"+texAnchor("footnote."+w.text), mdLink
		p.insert(w)
	case "textsuperscript", "textsubscript":
		words := p.inline(p.arg())
		for i := range words {
			words[i].size *= 0.7
			words[i].raise = map[bool]float32{true: 0.35, false: -0.15}[name == "textsuperscript"]
		}
		p.insert(words...)
	case "verb", "lstinline", "mintinline":
		if name != "verb" {
			p.opt()
		} else {
			p.star()
		}
		if name == "mintinline" {
			p.arg()
		}
		s := p.raw()
		p.flush()
		st := p.st
		p.st.w.mono = true
		p.insert(p.textWords(s, "")...)
		p.st = st
	case "url", "nolinkurl":
		u := texUnescape(p.raw())
		p.insert(p.textWords(u, u)...)
	case "href":
		p.opt()
		u := texUnescape(p.raw())
		words := p.inline(p.arg())
		for i := range words {
			words[i].link, words[i].color = u, mdLink
		}
		p.insert(words...)
	case "ding":
		if s := texDings[strings.TrimSpace(p.arg())]; s != "" {
			p.buf.WriteString(s)
		} else {
			p.buf.WriteString("•")
		}
	case "num@":
	case "c", "v", "u", "H", "k", "r", "d", "b":
		p.accent(texAccents[name])
	case "bibliography", "addbibresource":
		p.references(p.arg(), name == "bibliography")
	case "printbibliography":
		p.opt()
		p.showReferences()
	case "xspace":
		// A blank, unless what follows is punctuation.
		t := p.next()
		p.back(t)
		if t.kind == texChar && (unicode.IsLetter([]rune(t.s)[0]) || unicode.IsDigit([]rune(t.s)[0])) {
			p.space()
		}
	case "endinput":
		if n := len(p.in); n > 0 {
			p.in = p.in[:n-1]
		}
	default:
		if p.silent {
			// What a package's command takes is for the package.
			for {
				if t := p.next(); t.is("[") {
					p.until("]")
				} else if t.is("{") {
					p.until("}")
				} else {
					p.back(t)
					return
				}
			}
		}
		if t := p.next(); t.is("[") {
			p.until("]")
		} else {
			p.back(t)
		}
	}
}

// texFrom marks what is read from a file.
const texFrom = "file "

// reading is whether a file is being read already: it asks for itself.
func (p *texParser) reading(name string) bool {
	for _, in := range p.in {
		if in.macro == texFrom+name {
			return true
		}
	}
	return false
}

func texUnescape(s string) string {
	for _, c := range []string{"%", "#", "&", "_", "~"} {
		s = strings.ReplaceAll(s, `\`+c, c)
	}
	return strings.TrimSpace(s)
}

func (p *texParser) styleCommand(name string) bool {
	st := p.st
	switch name {
	case "bfseries", "bf":
		st.w.bold = true
	case "mdseries":
		st.w.bold = false
	case "itshape", "it", "slshape", "sl":
		st.w.italic = true
	case "em":
		st.w.italic = !st.w.italic
	case "upshape":
		st.w.italic, st.small = false, false
	case "ttfamily", "tt":
		st.w.mono = true
	case "rmfamily", "sffamily", "sf":
		st.w.mono = false
	case "scshape", "sc":
		st.small = true
	case "normalfont", "rm":
		st.w.bold, st.w.italic, st.w.mono, st.small = false, false, false, false
	case "lam@strike":
		st.w.strike = true
	case "small":
		st.w.size = 0.88
	case "normalsize":
		st.w.size = 1
	case "large":
		st.w.size = 1.15
	case "Large":
		st.w.size = 1.35
	case "centering":
		st.align = texCenter
	case "color":
		p.opt()
		c, _, _ := strings.Cut(p.arg(), "!")
		v, ok := texColors[strings.ToLower(strings.TrimSpace(c))]
		if !ok {
			return true
		}
		st.w.color = v
	default:
		return false
	}
	p.flush()
	p.st = st
	return true
}

func (p *texParser) tableCommand(name string) bool {
	switch name {
	case "hline", "toprule", "midrule", "bottomrule", "specialrule", "hdashline", "thickhline":
		if name == "specialrule" {
			p.skipArgs("mmm")
		}
		p.opt()
		p.tableRule(texSpan{})
	case "cline", "cmidrule":
		p.opt()
		if t := p.skipSpace(); t.is("(") {
			p.until(")")
		} else {
			p.back(t)
		}
		from, to, _ := strings.Cut(p.arg(), "-")
		a, _ := strconv.Atoi(strings.TrimSpace(from))
		b, _ := strconv.Atoi(strings.TrimSpace(to))
		if a > 0 && b >= a {
			p.tableRule(texSpan{a - 1, b})
		}
	case "addlinespace":
		p.opt()
	case "endhead", "endfirsthead", "endfoot", "endlastfoot":
	case "multicolumn":
		n, _ := strconv.Atoi(strings.TrimSpace(p.arg()))
		spec, src := p.arg(), p.arg()
		if p.cell != nil {
			p.cell.span = max(1, min(n, 200))
			t := texGrid{bars: map[int]bool{}}
			t.columns(spec, 0)
			if len(t.aligns) > 0 {
				p.cell.align, p.cell.own = t.aligns[0], true
			}
		}
		p.push("{"+src+"}", p.macro())
	case "multirow":
		p.opt()
		p.arg()
		p.opt()
		p.arg()
		p.opt()
		p.push("{"+p.arg()+"}", p.macro())
	default:
		return false
	}
	return true
}
