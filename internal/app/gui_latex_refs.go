//go:build gui

package app

import (
	"bytes"
	"image"
	"path"
	"sort"
	"strconv"
	"strings"

	"gioui.org/op/paint"
)

// What a document refers to: its labels, its short forms, its references, and
// the files beside it.

const (
	texFileMax  = 2 << 20 // bytes of a file a document takes in
	texFilesMax = 60      // how many it may ask for
	texPixels   = 80 << 20
	texSide     = 1600 // pictures are scaled down to this
)

// texFiles reads the files beside a document, each once.
type texFiles struct {
	dir    string
	read   func(name string, limit int64) ([]byte, error)
	texts  map[string]*string
	pics   map[string]*texImage
	asked  int
	pixels int
}

func newTexFiles(file string, read func(string, int64) ([]byte, error)) *texFiles {
	return &texFiles{dir: path.Dir(file), read: read, texts: map[string]*string{}, pics: map[string]*texImage{}}
}

func (f *texFiles) at(name string) string {
	if path.IsAbs(name) {
		return path.Clean(name)
	}
	return path.Join(f.dir, name)
}

func (f *texFiles) get(name string, limit int64) []byte {
	if f == nil || f.read == nil || f.asked >= texFilesMax {
		return nil
	}
	f.asked++
	data, err := f.read(f.at(name), limit)
	if err != nil {
		return nil
	}
	return data
}

// text reads a file, its name with or without the ending.
func (f *texFiles) text(name, ext string) (string, bool) {
	if f == nil || name == "" {
		return "", false
	}
	if s, ok := f.texts[name+ext]; ok {
		if s == nil {
			return "", false
		}
		return *s, true
	}
	names := []string{name + ext, name}
	if path.Ext(name) == ext {
		names = names[1:]
	}
	for _, n := range names {
		if data := f.get(n, texFileMax); data != nil {
			s := strings.ReplaceAll(strings.ToValidUTF8(string(data), "\uFFFD"), "\r\n", "\n")
			f.texts[name+ext] = &s
			return s, true
		}
	}
	f.texts[name+ext] = nil
	return "", false
}

// picture reads a picture, looked for in dirs too; nil when there is none
// that can be shown.
func (f *texFiles) picture(name string, dirs []string) *texImage {
	if f == nil {
		return nil
	}
	if pic, ok := f.pics[name]; ok {
		return pic
	}
	f.pics[name] = nil
	names := []string{name}
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
	case ".pdf", ".eps", ".svg", ".ps":
		return nil
	default:
		names = []string{name + ".png", name + ".jpg", name + ".jpeg"}
	}
	for _, d := range append([]string{""}, dirs...) {
		for _, n := range names {
			data := f.get(path.Join(d, n), previewImageMax)
			if data == nil {
				continue
			}
			cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
			if err != nil || int64(cfg.Width)*int64(cfg.Height) > int64(texPixels-f.pixels) {
				return nil
			}
			f.pixels += cfg.Width * cfg.Height
			img, _, err := image.Decode(bytes.NewReader(data))
			if err != nil {
				return nil
			}
			f.pics[name] = &texImage{op: paint.NewImageOp(onChecks(scaledToFit(img, texSide))), w: cfg.Width, h: cfg.Height}
			return f.pics[name]
		}
	}
	return nil
}

func (p *texParser) referCommand(name string) bool {
	switch name {
	case "label":
		l := p.arg()
		p.labels[l] = p.current
		if p.silent {
			return true
		}
		if p.target == nil {
			p.par()
			b := &texBlock{kind: texParagraph}
			p.add(b)
			p.target = &b.anchors
		}
		*p.target = append(*p.target, texAnchor(l))
	case "ref", "eqref", "pageref", "autoref", "cref", "Cref", "nameref", "vref", "subref":
		p.star()
		for i, l := range strings.Split(p.arg(), ",") {
			l = strings.TrimSpace(l)
			r, ok := p.known[l]
			s := r.num
			if !ok || s == "" {
				s = "?"
			}
			switch name {
			case "eqref":
				s = "(" + s + ")"
			case "autoref", "cref", "Cref":
				if r.kind != "" {
					s = r.kind + "\u00a0" + s
				}
			}
			if i > 0 {
				p.buf.WriteString(",")
				p.space()
			}
			if !ok {
				p.insert(p.textWords(s, "")...)
				continue
			}
			p.insert(p.textWords(s, "#"+texAnchor(l))...)
		}
	case "cite", "citep", "citet", "parencite", "textcite", "autocite", "citealp", "citealt", "footcite", "citeauthor", "citeyear", "Citet", "Citep":
		p.cite(name)
	case "bibitem":
		label, _ := p.opt()
		key := strings.TrimSpace(p.arg())
		if p.list != nil {
			p.item()
			n := len(p.list.items)
			if p.bibShown = true; label == "" || strings.ContainsAny(label, `\{`) {
				label = strconv.Itoa(n)
			}
			p.labels["cite."+key] = texRef{num: label}
			it := p.list.items[n-1]
			it.marker = p.textWords("["+label+"]", "")
			it.anchors = append(it.anchors, texAnchor("cite."+key))
		}
	case "acro", "acrodef", "newacronym", "DeclareAcronym", "newacro":
		p.opt()
		key := strings.TrimSpace(p.arg())
		var s texShort
		switch name {
		case "DeclareAcronym":
			k := texKeys(p.arg())
			s = texShort{k["short"], k["long"]}
		case "newacronym":
			s = texShort{p.arg(), p.arg()}
		default:
			s.short, _ = p.opt()
			s.long = p.arg()
		}
		if s.short == "" {
			s.short = key
		}
		p.short[key] = s
		if name == "acro" && p.list != nil && !p.silent {
			p.item()
			p.list.items[len(p.list.items)-1].marker = p.inline(`\bfseries ` + s.short)
			p.insert(p.inline(s.long)...)
			p.par()
		}
	case "ac", "acp", "Ac", "Acp", "acf", "acfp", "acs", "acsp", "acl", "aclp", "gls", "glspl", "Gls", "Glspl", "acrshort", "acrlong", "acrfull", "iac", "Iac":
		p.shortForm(name)
	default:
		return false
	}
	return true
}

// shortForm writes an abbreviation: in full the first time.
func (p *texParser) shortForm(name string) {
	p.star()
	p.opt()
	key := strings.TrimSpace(p.arg())
	if p.silent {
		return
	}
	s, ok := p.short[key]
	if !ok {
		s = texShort{key, ""}
	}
	plural := ""
	if strings.HasSuffix(name, "p") || strings.HasSuffix(name, "pl") {
		plural = "s"
	}
	how := strings.TrimSuffix(strings.ToLower(name), "p")
	switch {
	case s.long == "", how == "acs", how == "acrshort":
		p.push("{"+s.short+"}"+plural, "")
	case how == "acl", how == "acrlong":
		p.push("{"+s.long+"}"+plural, "")
	case p.used[key] && how != "acf" && how != "acrfull":
		p.push("{"+s.short+"}"+plural, "")
	default:
		p.used[key] = true
		p.push("{"+s.long+"}"+plural+" ({"+s.short+"}"+plural+")", "")
	}
}

func (p *texParser) cite(name string) {
	p.star()
	before, _ := p.opt()
	after, two := p.opt()
	if !two {
		before, after = "", before
	}
	keys := texList(p.arg())
	if p.silent || len(keys) == 0 {
		return
	}
	if name == "citeauthor" || name == "citeyear" || strings.HasSuffix(name, "itet") || name == "textcite" {
		var who []string
		for _, k := range keys {
			if name == "citeyear" {
				who = append(who, texYear(p.bib[k]))
			} else {
				who = append(who, texSurnames(p.bib[k]["author"], k))
			}
		}
		p.insert(p.inline(strings.Join(who, ", "))...)
		if name == "citeauthor" || name == "citeyear" {
			return
		}
		p.space()
	}
	type cited struct {
		key, num string
	}
	var all []cited
	for _, k := range keys {
		num := p.known["cite."+k].num
		if num == "" {
			if p.cites[k] == 0 {
				p.citeOrder = append(p.citeOrder, k)
				p.cites[k] = len(p.citeOrder)
			}
			num = strconv.Itoa(p.cites[k])
		}
		all = append(all, cited{k, num})
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, _ := strconv.Atoi(all[i].num)
		b, _ := strconv.Atoi(all[j].num)
		return a < b
	})
	p.buf.WriteString("[")
	if before != "" {
		p.insert(p.inline(before)...)
		p.space()
	}
	for i, c := range all {
		if i > 0 {
			p.buf.WriteString(",")
			p.space()
		}
		p.insert(p.textWords(c.num, "#"+texAnchor("cite."+c.key))...)
	}
	if after != "" {
		p.buf.WriteString(",")
		p.space()
		p.insert(p.inline(after)...)
	}
	p.buf.WriteString("]")
}

// references reads the files the references are in.
func (p *texParser) references(names string, show bool) {
	for _, n := range texList(names) {
		if src, ok := p.files.text(n, ".bib"); ok {
			for k, e := range parseBib(src) {
				p.bib[k] = e
			}
		}
	}
	if show {
		p.showReferences()
	}
}

func (p *texParser) bibHeading() {
	p.add(&texBlock{kind: texHeading, level: 1, words: []mdWord{{text: "References", bold: true, color: mdText, size: 1}}})
}

func (p *texParser) showReferences() {
	if p.bibShown || len(p.citeOrder) == 0 {
		return
	}
	p.bibShown = true
	p.par()
	p.bibHeading()
	l := &texBlock{kind: texListBlock}
	for _, k := range p.citeOrder {
		l.items = append(l.items, &texItem{
			marker:  p.textWords("["+strconv.Itoa(p.cites[k])+"]", ""),
			anchors: []string{texAnchor("cite." + k)},
			blocks:  p.sub(texReference(p.bib[k], k)),
		})
	}
	p.add(l)
}

// texReference writes one reference, in LaTeX.
func texReference(e map[string]string, key string) string {
	if e == nil {
		return `\texttt{` + strings.ReplaceAll(key, "_", `\_`) + `}`
	}
	var parts []string
	add := func(s string) {
		if s = strings.TrimRight(strings.TrimSpace(s), "."); s != "" {
			parts = append(parts, s)
		}
	}
	add(texAuthors(e["author"]))
	add(e["title"])
	for _, k := range []string{"journal", "journaltitle", "booktitle", "school", "institution", "publisher", "howpublished"} {
		if v := e[k]; v != "" {
			if k != "howpublished" {
				v = strings.TrimRight(v, ".")
				v = `\emph{` + v + `}`
			}
			add(v)
			break
		}
	}
	add(texYear(e))
	s := strings.Join(parts, ". ") + "."
	switch {
	case e["doi"] != "":
		doi := strings.TrimPrefix(texUnescape(e["doi"]), "https://doi.org/")
		s += ` \url{https://doi.org/` + doi + `}`
	case e["url"] != "":
		s += ` \url{` + e["url"] + `}`
	}
	return s
}

func texYear(e map[string]string) string {
	if e["year"] != "" {
		return e["year"]
	}
	y, _, _ := strings.Cut(e["date"], "-")
	return y
}

func texNames(s string) []string {
	var out []string
	for n := range strings.SplitSeq(strings.Join(strings.Fields(s), " "), " and ") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func texAuthors(s string) string {
	names := texNames(s)
	for i, n := range names {
		if last, first, ok := strings.Cut(n, ","); ok {
			names[i] = strings.TrimSpace(first) + " " + strings.TrimSpace(last)
		} else if n == "others" {
			names[i] = "et al."
		}
	}
	if len(names) > 8 {
		names = append(names[:7:7], "et al.")
	}
	return strings.Join(names, ", ")
}

func texSurnames(s, key string) string {
	names := texNames(s)
	if len(names) == 0 {
		return strings.ReplaceAll(key, "_", `\_`)
	}
	for i, n := range names {
		if last, _, ok := strings.Cut(n, ","); ok {
			names[i] = last
		} else if f := strings.Fields(n); n[0] != '{' {
			names[i] = f[len(f)-1]
		}
	}
	switch len(names) {
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	}
	return names[0] + " et al."
}

// parseBib reads the entries of a BibTeX file.
func parseBib(s string) map[string]map[string]string {
	out := map[string]map[string]string{}
	texts := map[string]string{} // @string
	for {
		at := strings.IndexByte(s, '@')
		if at < 0 {
			return out
		}
		s = s[at+1:]
		open := strings.IndexAny(s, "{(@")
		if open < 0 {
			return out
		}
		kind := strings.ToLower(strings.TrimSpace(s[:open]))
		if s[open] == '@' {
			continue
		}
		end, depth := open+1, 1
		for ; end < len(s) && depth > 0; end++ {
			switch s[end] {
			case '\\':
				end++
			case '{', '(':
				if s[end] == s[open] {
					depth++
				}
			case '}', ')':
				if s[end] == s[open]+2 || s[open] == '(' && s[end] == ')' {
					depth--
				}
			}
		}
		end = min(end, len(s))
		body := s[open+1 : max(open+1, end-1)]
		s = s[end:]
		if kind == "comment" || kind == "preamble" {
			continue
		}
		parts := bibFields(body)
		fields := map[string]string{}
		for _, f := range parts {
			k, v, ok := strings.Cut(f, "=")
			if !ok {
				continue
			}
			fields[strings.ToLower(strings.TrimSpace(k))] = bibValue(v, texts)
		}
		if kind == "string" {
			for k, v := range fields {
				texts[k] = v
			}
			continue
		}
		if len(parts) > 0 {
			out[strings.TrimSpace(parts[0])] = fields
		}
	}
}

// bibFields cuts an entry at its commas outside braces and quotes.
func bibFields(s string) []string {
	var out []string
	depth, from, quoted := 0, 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case c == '{':
			depth++
		case c == '}':
			depth--
		case c == '"' && depth == 0:
			quoted = !quoted
		case c == ',' && depth == 0 && !quoted:
			out = append(out, s[from:i])
			from = i + 1
		}
	}
	return append(out, s[min(from, len(s)):])
}

func bibValue(v string, texts map[string]string) string {
	v = strings.TrimSpace(v)
	switch {
	case len(v) > 1 && (v[0] == '{' || v[0] == '"'):
		v = v[1 : len(v)-1]
	case texts[strings.ToLower(v)] != "":
		v = texts[strings.ToLower(v)]
	}
	return strings.Join(strings.Fields(v), " ")
}
