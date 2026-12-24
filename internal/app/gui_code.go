//go:build gui

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// What a language server adds to the text: what is wrong with it, how a word
// may go on, what one means and where it comes from.

// codeHelp is that state of a preview.
type codeHelp struct {
	tools      *fileTools
	srv        *lspServer
	stopped    string // the server that did, too often to start it again
	formats    int    // goes up with each formatting
	wantFormat bool   // once it is allowed
	flushDue   time.Time

	problems []problem

	comp    *completion
	compDue time.Time
	compSeq int
	trigger string

	tip     *codeTip
	tipSeq  int
	rested  f32.Point // where the pointer has been
	restDue time.Time

	back []previewPlace
}

type previewPlace struct {
	ref  sessionRef
	path string
	line int
}

// problem is something a server says is wrong.
type problem struct {
	from, to docPos
	severity int // 1 an error, 2 a warning, more a remark
	text     string
}

const (
	hoverDelay    = 450 * time.Millisecond
	completeDelay = 60 * time.Millisecond
	completeRows  = 9
)

// startCode gets help for a file just opened.
func (p *previewPane) startCode(g *guiApp) { p.startServer(g) }

// leaveCode lets go of the server, which stays for the next file.
func (p *previewPane) leaveCode() {
	if s := p.code.srv; s != nil {
		if s.doc == p {
			s.closeDoc()
		}
		p.code.srv = nil
	}
	p.code.problems, p.code.comp, p.code.tip = nil, nil, nil
}

// lookAgain finds the tools again after they were chosen anew.
func (p *previewPane) lookAgain(g *guiApp) {
	custom := g.settings.EditorTools
	go func() {
		c, err := g.clientFor(p.host)
		if err != nil {
			return
		}
		t := lookForTools(c, p.path, custom)
		g.onUI(func() {
			if g.preview != p || p.doc == nil {
				return
			}
			if s := p.code.srv; s != nil {
				s.stop()
			}
			p.leaveCode()
			p.code.tools, p.code.stopped = t, ""
			g.serverFails = nil
			p.startServer(g)
		})
	}()
}

func (p *previewPane) codeTick(g *guiApp, due func(time.Time) bool) {
	c := &p.code
	if c.srv != nil && c.srv.stale && due(c.flushDue) {
		c.srv.flush()
	}
	if !c.compDue.IsZero() && due(c.compDue) {
		c.compDue = time.Time{}
		p.complete(c.trigger)
	}
	switch {
	case p.hover == c.rested:
		if !c.restDue.IsZero() && due(c.restDue) {
			c.restDue = time.Time{}
			p.showTip(g)
		}
	default:
		c.rested = p.hover
		c.restDue = time.Time{}
		if p.hover.X >= 0 && !p.dragging && c.comp == nil {
			c.restDue = time.Now().Add(hoverDelay)
			due(c.restDue)
		}
		if t := c.tip; t != nil && !p.hover.Round().In(t.keep) {
			c.tip = nil
		}
	}
}

// Problems.

func (s *lspServer) diagnostics(raw json.RawMessage) {
	var r struct {
		URI         string `json:"uri"`
		Version     *int   `json:"version"`
		Diagnostics []struct {
			Range    lspRange `json:"range"`
			Severity int      `json:"severity"`
			Message  string   `json:"message"`
			Source   string   `json:"source"`
		} `json:"diagnostics"`
	}
	p := s.doc
	if p == nil || p.doc == nil || json.Unmarshal(raw, &r) != nil {
		return
	}
	if file, ok := uriPath(r.URI); !ok || file != path.Clean(p.path) || r.Version != nil && *r.Version < s.version {
		return
	}
	p.code.problems = p.code.problems[:0:0]
	for _, d := range r.Diagnostics {
		text := strings.TrimSpace(d.Message)
		if d.Source != "" {
			text += "  (" + d.Source + ")"
		}
		p.code.problems = append(p.code.problems, problem{
			docAt(p.doc.lines, d.Range.Start, s.enc), docAt(p.doc.lines, d.Range.End, s.enc), max(1, d.Severity), text,
		})
	}
	slices.SortStableFunc(p.code.problems, func(a, b problem) int {
		switch {
		case a.from.less(b.from):
			return -1
		case b.from.less(a.from):
			return 1
		}
		return a.severity - b.severity
	})
}

// moveProblems keeps the marks at their words while the server thinks.
func (p *previewPane) moveProblems(from, to docPos, text string) {
	if len(p.code.problems) == 0 {
		return
	}
	end := advance(from, text)
	move := func(q docPos) docPos {
		switch {
		case q.less(to) && !q.less(from):
			return from
		case q.less(from):
			return q
		case q.item == to.item:
			return docPos{end.item, end.off + q.off - to.off}
		}
		return docPos{q.item + end.item - to.item, q.off}
	}
	for i := range p.code.problems {
		d := &p.code.problems[i]
		d.from, d.to = move(d.from), move(d.to)
	}
}

// Completion.

type completion struct {
	items      []compItem
	shown      []int // those that go with what is typed, the best first
	sel, top   int
	start      docPos // of the word
	incomplete bool
	rect       image.Rectangle
}

type compItem struct {
	Label  string        `json:"label"`
	Kind   int           `json:"kind"`
	Detail string        `json:"detail"`
	Sort   string        `json:"sortText"`
	Filter string        `json:"filterText"`
	Insert string        `json:"insertText"`
	Format int           `json:"insertTextFormat"`
	Edit   *lspTextEdit  `json:"textEdit"`
	Also   []lspTextEdit `json:"additionalTextEdits"`

	raw   json.RawMessage
	start docPos // of what it replaces
}

// typedNow is after each key that changed the text.
func (p *previewPane) typedNow(s string) {
	c := &p.code
	if c.srv == nil || !c.srv.can("completionProvider") {
		return
	}
	if c.comp != nil {
		p.filterCompletion()
		if c.comp != nil && c.comp.incomplete && s != "" {
			c.compDue, c.trigger = time.Now().Add(completeDelay), ""
		}
		if c.comp != nil {
			return
		}
	}
	if s == "" {
		c.compDue = time.Time{}
		return
	}
	r, _ := utf8.DecodeRuneInString(s)
	var caps struct {
		Triggers []string `json:"triggerCharacters"`
	}
	_ = json.Unmarshal(c.srv.caps["completionProvider"], &caps)
	switch {
	case slices.Contains(caps.Triggers, s) && s != " ":
		c.compDue, c.trigger = time.Now(), s
	case charClass(r) == 1 && (r < '0' || r > '9'):
		c.compDue, c.trigger = time.Now().Add(completeDelay), ""
	default:
		c.compDue = time.Time{}
	}
}

// complete asks how the text at the caret may go on.
func (p *previewPane) complete(trigger string) {
	s := p.code.srv
	if s == nil || !s.can("completionProvider") || s.doc != p {
		return
	}
	at, seq := p.doc.clamp(p.selB), p.ed.seq
	p.code.compSeq++
	n := p.code.compSeq
	req := s.about(p, at)
	req["context"] = map[string]any{"triggerKind": 1}
	if trigger != "" {
		req["context"] = map[string]any{"triggerKind": 2, "triggerCharacter": trigger}
	}
	s.request("textDocument/completion", req, func(raw json.RawMessage, err error) {
		caret := p.doc.clamp(p.selB)
		// Typed on meanwhile is fine, as long as it is the same word.
		if err != nil || p.code.compSeq != n || p.hasSel || caret.item != at.item || caret.less(at) || p.typing != typeInText {
			return
		}
		if seq != p.ed.seq && caret == at {
			return
		}
		c := readCompletion(raw)
		if c == nil {
			p.code.comp = nil
			return
		}
		c.start, _ = p.wordBefore(at)
		for i := range c.items {
			it := &c.items[i]
			it.start = c.start
			if it.Edit != nil {
				r := it.Edit.Range
				if it.Edit.Insert != nil {
					r = *it.Edit.Insert
				}
				if q := docAt(p.doc.lines, r.Start, s.enc); q.item == at.item && !at.less(q) {
					it.start = q
				}
			}
		}
		p.code.comp, p.code.tip = c, nil
		p.filterCompletion()
	})
}

// noCompletion drops the list, and one on its way.
func (p *previewPane) noCompletion() {
	c := &p.code
	c.comp, c.compDue = nil, time.Time{}
	c.compSeq++
}

func (p *previewPane) wordBefore(at docPos) (from docPos, word string) {
	l := p.doc.lines[at.item][:at.off]
	i := len(l)
	for i > 0 {
		r, n := utf8.DecodeLastRuneInString(l[:i])
		if charClass(r) != 1 {
			break
		}
		i -= n
	}
	return docPos{at.item, i}, l[i:]
}

func readCompletion(raw json.RawMessage) *completion {
	var list struct {
		Incomplete bool              `json:"isIncomplete"`
		Items      []json.RawMessage `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil && json.Unmarshal(raw, &list.Items) != nil {
		return nil
	}
	c := &completion{incomplete: list.Incomplete}
	for _, r := range list.Items[:min(len(list.Items), 5000)] {
		it := compItem{raw: r}
		if json.Unmarshal(r, &it) != nil || it.Label == "" {
			continue
		}
		if it.Filter == "" {
			it.Filter = it.Label
		}
		if it.Sort == "" {
			it.Sort = it.Label
		}
		c.items = append(c.items, it)
	}
	if len(c.items) == 0 {
		return nil
	}
	return c
}

// filterCompletion leaves what goes with what was typed so far.
func (p *previewPane) filterCompletion() {
	c, at := p.code.comp, p.doc.clamp(p.selB)
	if at.item != c.start.item || at.less(c.start) {
		p.code.comp = nil
		return
	}
	line := p.doc.lines[at.item]
	if _, word := p.wordBefore(at); c.start.off+len(word) < at.off && line[c.start.off:at.off] != word {
		p.code.comp = nil // the word ended
		return
	}
	score := map[int]int{}
	c.shown = c.shown[:0]
	for i, it := range c.items {
		q := strings.ToLower(line[min(it.start.off, at.off):at.off])
		if n := matchWord(q, strings.ToLower(it.Filter)); n >= 0 {
			score[i] = n
			c.shown = append(c.shown, i)
		}
	}
	slices.SortStableFunc(c.shown, func(a, b int) int {
		if score[a] != score[b] {
			return score[a] - score[b]
		}
		return strings.Compare(c.items[a].Sort, c.items[b].Sort)
	})
	c.sel, c.top = 0, 0
	if len(c.shown) == 0 || len(c.shown) == 1 && c.items[c.shown[0]].text() == line[min(c.items[c.shown[0]].start.off, at.off):at.off] {
		p.code.comp = nil // nothing, or nothing to add
	}
}

// matchWord is how well q goes with s, 0 the best, -1 not at all.
func matchWord(q, s string) int {
	switch i := strings.Index(s, q); {
	case i == 0:
		return 0
	case i > 0:
		return 1
	}
	for _, r := range q {
		i := strings.IndexRune(s, r)
		if i < 0 {
			return -1
		}
		s = s[i+utf8.RuneLen(r):]
	}
	return 2
}

var snippetPart = regexp.MustCompile(`\$\{\d+:([^}]*)\}|\$\{\d+\}|\$\d+`)

func (it *compItem) text() string {
	s := it.Insert
	if it.Edit != nil {
		s = it.Edit.NewText
	}
	if s == "" {
		s = it.Label
	}
	if it.Format == 2 { // not asked for, but sent all the same
		s = snippetPart.ReplaceAllString(s, "$1")
	}
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func (p *previewPane) completionKey(g *guiApp, ev key.Event) bool {
	c := p.code.comp
	n := len(c.shown)
	step := func(by int) {
		c.sel = (c.sel + by + n) % n
		c.top = min(max(c.top, c.sel-completeRows+1), c.sel)
	}
	switch {
	case ev.Modifiers != 0:
		p.noCompletion()
		return false
	case ev.Name == key.NameEscape:
		p.noCompletion()
	case ev.Name == key.NameDownArrow:
		step(1)
	case ev.Name == key.NameUpArrow:
		step(-1)
	case ev.Name == key.NamePageDown:
		step(min(completeRows, n-1-c.sel))
	case ev.Name == key.NamePageUp:
		step(-min(completeRows, c.sel))
	case isEnter(ev), ev.Name == key.NameTab:
		p.accept(g, c.shown[c.sel])
	case ev.Name == key.NameLeftArrow, ev.Name == key.NameRightArrow, ev.Name == key.NameHome, ev.Name == key.NameEnd:
		p.code.comp = nil
		return false
	default:
		return false
	}
	return true
}

func (p *previewPane) accept(_ *guiApp, i int) {
	it := p.code.comp.items[i]
	p.noCompletion()
	at, s := p.doc.clamp(p.selB), p.code.srv
	p.ed.sealed = true
	p.replace(it.start, at, it.text())
	if s == nil {
		return
	}
	if len(it.Also) > 0 {
		p.editAlso(it.Also, s.enc)
		return
	}
	var caps struct {
		Resolve bool `json:"resolveProvider"`
	}
	if json.Unmarshal(s.caps["completionProvider"], &caps) != nil || !caps.Resolve {
		return
	}
	seq := p.ed.seq
	s.request("completionItem/resolve", it.raw, func(raw json.RawMessage, err error) {
		var full compItem
		if err == nil && json.Unmarshal(raw, &full) == nil && p.ed.seq == seq && len(full.Also) > 0 {
			p.editAlso(full.Also, s.enc)
		}
	})
}

// editAlso makes the changes that come with a completion, such as an import.
// They are of places before the word, which has only grown since.
func (p *previewPane) editAlso(edits []lspTextEdit, enc string) {
	if text, err := withEdits(p.doc.lines, edits, enc); err == nil {
		p.setText(text)
		if n := len(p.ed.undo); n > 1 {
			p.ed.undo[n-1].more = true
		}
	}
}

// overText places a box of a size under a line of the view, or over it.
func overText(view image.Rectangle, line image.Rectangle, w, h int) image.Rectangle {
	x := max(view.Min.X, min(line.Min.X, view.Max.X-w))
	y := line.Max.Y
	if y+h > view.Max.Y && line.Min.Y-h >= view.Min.Y {
		y = line.Min.Y - h
	}
	return image.Rect(x, y, x+w, y+h)
}

func (p *previewPane) drawCompletion(g *guiApp, gtx layout.Context, view, caret image.Rectangle) {
	c := p.code.comp
	if c == nil || g.focus != focusMain || p.typing != typeInText {
		return
	}
	px, rowH, pad := p.codePx(gtx), gtx.Dp(24), gtx.Dp(4)
	n := min(len(c.shown), completeRows)
	w := gtx.Dp(200)
	for _, i := range c.shown[c.top:min(c.top+n, len(c.shown))] {
		it := c.items[i]
		iw := int(g.docShape(clipText(it.Label, 60), px, false, false, true).w) + gtx.Dp(34)
		if it.Detail != "" {
			_, dw, _ := g.shape(gtx, g.th.TinySize, font.Normal, clipText(it.Detail, 50), 1<<20)
			iw += dw + gtx.Dp(16)
		}
		w = max(w, iw)
	}
	w = min(w, view.Dx()-gtx.Dp(8))
	line := caret.Add(image.Pt(int(g.rowWidth(px, "")-g.rowWidth(px, p.doc.lines[c.start.item][c.start.off:max(c.start.off, p.doc.clamp(p.selB).off)]))-gtx.Dp(12), 0))
	r := overText(view, line, w, n*rowH+2*pad)
	c.rect = r
	g.panel(gtx, r)
	st := clip.Rect(r).Push(gtx.Ops)
	tag := &c.rect
	event.Op(gtx.Ops, tag)
	st.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Scroll | pointer.Press, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Kind == pointer.Scroll {
			by := 1
			if pe.Scroll.Y < 0 {
				by = -1
			}
			c.top = max(0, min(c.top+by, len(c.shown)-n))
		}
	}
	for k := range n {
		if c.top+k >= len(c.shown) {
			break
		}
		it := c.items[c.shown[c.top+k]]
		row := image.Rect(r.Min.X+pad, r.Min.Y+pad+k*rowH, r.Max.X-pad, r.Min.Y+pad+(k+1)*rowH)
		cl := g.clickable(clickID{name: "complete", i: k})
		if cl.Clicked(gtx) {
			p.accept(g, c.shown[c.top+k])
			gtx.Execute(op.InvalidateCmd{})
			return
		}
		sel := c.top+k == c.sel
		clickArea(gtx, cl, row, func(gtx layout.Context) {
			g.rowBackground(gtx, row.Size(), sel, cl.Hovered())
			pointer.CursorPointer.Add(gtx.Ops)
		})
		in := clip.Rect(row).Push(gtx.Ops)
		d := gtx.Dp(6)
		dot := image.Pt(row.Min.X+gtx.Dp(8), row.Min.Y+rowH/2-d/2)
		paint.FillShape(gtx.Ops, g.th.kindColor(it.Kind), clip.UniformRRect(image.Rectangle{Min: dot, Max: dot.Add(image.Pt(d, d))}, d/3).Op(gtx.Ops))
		col := g.th.TextDim
		if sel {
			col = g.th.Text
		}
		label := g.docShape(clipText(it.Label, 60), px, false, false, true)
		x := float32(row.Min.X + gtx.Dp(22))
		g.paintDoc(gtx, label, x, row.Min.Y+int(float32(rowH)*0.68), col)
		if room := row.Max.X - int(x+label.w) - gtx.Dp(24); it.Detail != "" && room > gtx.Dp(30) {
			g.drawTextRightMid(gtx, image.Pt(row.Max.X-gtx.Dp(8), row.Min.Y+rowH/2), g.th.TinySize, g.th.TextFaint, g.fitText(gtx, clipText(it.Detail, 50), room))
		}
		in.Pop()
	}
	if maxTop := len(c.shown) - n; maxTop > 0 {
		g.scrollThumb(gtx, image.Rect(r.Min.X, r.Min.Y, r.Max.X-gtx.Dp(2), r.Max.Y), c.top, maxTop, len(c.shown))
	}
}

// fitText is s, cut to what fits in w.
func (g *guiApp) fitText(gtx layout.Context, s string, w int) string {
	for s != "" {
		if _, tw, _ := g.shape(gtx, g.th.TinySize, font.Normal, s, 1<<20); tw <= w {
			return s
		}
		r := []rune(strings.TrimSuffix(s, "…"))
		if len(r) < 4 {
			return ""
		}
		s = string(r[:len(r)*4/5]) + "…"
	}
	return s
}

func clipText(s string, n int) string {
	s = firstLine(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// What a word means.

type codeTip struct {
	at   docPos
	line image.Rectangle // of the word, in the view
	keep image.Rectangle // the pointer may move here
	pane *previewPane    // the text, laid out as a page
}

// showTip shows what is known about the word under the pointer.
func (p *previewPane) showTip(g *guiApp) {
	if !p.editable() || p.rowH == 0 || len(p.rows) == 0 || p.code.tip != nil || p.dragging || p.hover.X < p.origin.X {
		return
	}
	i := int((p.hover.Y - p.origin.Y) / p.rowH)
	if p.hover.Y < p.origin.Y || i >= len(p.rows) {
		return
	}
	s := p.rowText(i)
	px := p.codeSize
	x := p.hover.X - p.origin.X
	if x > g.rowWidth(px, s) {
		return
	}
	off := nearestOffset(s, x, func(n int) float32 { return g.rowWidth(px, s[:n]) })
	if off > 0 && g.rowWidth(px, s[:off]) > x {
		off = p.doc.stepLeft(docPos{p.rows[i].line, p.rows[i].from + off}).off - p.rows[i].from
	}
	off = max(0, off)
	at := docPos{p.rows[i].line, p.rows[i].from + off}
	from, to := p.doc.wordAt(at)
	a, b := max(from.off-p.rows[i].from, 0), min(to.off-p.rows[i].from, len(s))
	top := int(p.origin.Y + float32(i)*p.rowH)
	word := image.Rect(int(p.origin.X+g.rowWidth(px, s[:min(a, len(s))])), top, int(p.origin.X+g.rowWidth(px, s[:max(b, 0)])), top+int(p.rowH))
	var said []string
	for _, d := range p.code.problems {
		if !at.less(d.from) && (at.less(d.to) || d.from == d.to && d.from == at) {
			said = append(said, "```\n"+d.text+"\n```")
		}
	}
	show := func(text string) {
		p.code.tip = &codeTip{at: at, line: word, keep: word, pane: &previewPane{
			inset: 12, opened: time.Now(), doc: &previewDoc{kind: previewMarkdown, data: text},
		}}
	}
	if len(said) > 0 {
		show(strings.Join(said, "\n\n"))
	}
	srv := p.code.srv
	if srv == nil || !srv.can("hoverProvider") || srv.doc != p {
		return
	}
	p.code.tipSeq++
	n, seq, rest := p.code.tipSeq, p.ed.seq, p.hover
	srv.request("textDocument/hover", srv.about(p, at), func(raw json.RawMessage, err error) {
		if err != nil || p.code.tipSeq != n || p.ed.seq != seq || p.hover != rest && !p.hover.Round().In(word) || p.code.comp != nil {
			return
		}
		if text := hoverText(raw); text != "" {
			show(strings.Join(append(said, text), "\n\n---\n\n"))
		}
	})
}

// hoverText is what a server says about a word, as markdown. There are four
// ways for it to be sent.
func hoverText(raw json.RawMessage) string {
	var h struct {
		Contents json.RawMessage `json:"contents"`
	}
	if json.Unmarshal(raw, &h) != nil {
		return ""
	}
	one := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		var m struct{ Kind, Language, Value string }
		if json.Unmarshal(raw, &m) != nil || m.Value == "" {
			return ""
		}
		if m.Language != "" || m.Kind == "plaintext" {
			return "```" + m.Language + "\n" + m.Value + "\n```"
		}
		return m.Value
	}
	var many []json.RawMessage
	if json.Unmarshal(h.Contents, &many) != nil {
		return strings.TrimSpace(one(h.Contents))
	}
	var parts []string
	for _, r := range many {
		if s := one(r); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func (p *previewPane) drawTip(g *guiApp, gtx layout.Context, view image.Rectangle) {
	t := p.code.tip
	if t == nil || p.code.comp != nil {
		return
	}
	w := min(gtx.Dp(520), view.Dx()-gtx.Dp(16))
	if w < gtx.Dp(150) {
		return
	}
	pad := gtx.Dp(8)
	t.pane.layoutMarkdown(g, gtx, image.Rect(0, 0, w, 0))
	full := int(t.pane.md.Height)
	wide := float32(0) // a short text gets a small box
	for _, it := range t.pane.md.Items {
		if it.Kind == mdText_ {
			wide = max(wide, it.X+g.itemWidth(it, len(it.Text)))
		}
	}
	w = min(w, int(wide)+2*gtx.Dp(12)+gtx.Dp(14))
	h := min(full, gtx.Dp(240)) + pad
	r := overText(view, t.line, w, h)
	t.keep = t.line.Union(r)
	st := clip.Rect(r).Push(gtx.Ops)
	event.Op(gtx.Ops, &t.keep)
	st.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &t.keep, Kinds: pointer.Scroll | pointer.Move | pointer.Press, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok {
			p.hover = pe.Position
			t.pane.scrollY += pe.Scroll.Y
		}
	}
	g.panel(gtx, r)
	in := clip.UniformRRect(r.Inset(1), gtx.Dp(radMd)).Push(gtx.Ops)
	mv := op.Offset(r.Min).Push(gtx.Ops)
	t.pane.viewH = float32(h)
	t.pane.scrollY = max(0, min(t.pane.scrollY, float32(full+pad-h)))
	t.pane.origin = f32.Pt(float32(gtx.Dp(12)), float32(pad)-float32(int(t.pane.scrollY)))
	t.pane.links = t.pane.links[:0]
	t.pane.drawMarkdown(g, gtx)
	if over := full + pad - h; over > 0 {
		g.scrollThumb(gtx, image.Rect(0, 0, r.Dx()-gtx.Dp(3), h), int(t.pane.scrollY), over, full+pad)
	}
	mv.Pop()
	in.Pop()
}

func (t *guiTheme) kindColor(kind int) color.NRGBA {
	switch kind {
	case 2, 3, 4: // methods, functions
		return t.Palette16[4]
	case 5, 6, 10, 12, 20, 21: // fields, variables, constants
		return t.Palette16[6]
	case 7, 8, 9, 13, 22, 25: // types, modules
		return t.Palette16[3]
	case 14, 15: // keywords, snippets
		return t.Palette16[5]
	}
	return t.TextFaint
}

// Where a word comes from.

func (p *previewPane) goToDefinition(g *guiApp, at docPos) {
	s := p.code.srv
	if s == nil || !s.can("definitionProvider") || s.doc != p {
		return
	}
	s.request("textDocument/definition", s.about(p, p.doc.clamp(at)), func(raw json.RawMessage, err error) {
		if g.preview != p {
			return
		}
		if err != nil {
			g.say("%s: %v", s.name, err)
			return
		}
		var locs []lspLocation
		if json.Unmarshal(raw, &locs) != nil {
			var one lspLocation
			if json.Unmarshal(raw, &one) == nil {
				locs = []lspLocation{one}
			}
		}
		if len(locs) == 0 {
			p.ed.note = "No definition found"
			return
		}
		to := locs[0]
		if to.TargetURI != "" {
			to.URI = to.TargetURI
			if to.TargetRange != nil {
				to.Range = *to.TargetRange
			}
		}
		file, ok := uriPath(to.URI)
		if !ok {
			return
		}
		back := append(slices.Clone(p.code.back), previewPlace{p.ref, p.path, p.selB.item + 1})
		if file == path.Clean(p.path) {
			p.code.back = back
			p.goTo(docAt(p.doc.lines, to.Range.Start, s.enc))
			g.wake()
			return
		}
		g.leavePreview(func() {
			g.showPreview(p.ref, file, to.Range.Start.Line+1)
			g.preview.code.back = back
		})
	})
}

// goBack returns to where a definition was asked for.
func (p *previewPane) goBack(g *guiApp) {
	n := len(p.code.back)
	if n == 0 {
		return
	}
	to, rest := p.code.back[n-1], p.code.back[:n-1]
	if to.path == p.path && p.doc != nil {
		p.code.back = rest
		p.goTo(docPos{to.line - 1, 0})
		return
	}
	g.leavePreview(func() {
		g.showPreview(to.ref, to.path, to.line)
		g.preview.code.back = rest
	})
}

// Renaming.

type renameSymbolDialog struct {
	dialogFrame
	p     *previewPane
	at    docPos
	old   string
	field textField
	err   string
	busy  bool
}

func (p *previewPane) askRename(g *guiApp) {
	s := p.code.srv
	if s == nil || !s.can("renameProvider") || s.doc != p {
		if p.code.tools != nil {
			g.say("Renaming needs a language server that can%s", p.installHint(false))
		}
		return
	}
	at := p.doc.clamp(p.selB)
	from, to := p.doc.wordAt(at)
	d := &renameSymbolDialog{p: p, at: at, old: p.doc.slice(from, to)}
	d.field.set(d.old)
	g.overlay = d
}

func (d *renameSymbolDialog) layout(g *guiApp, gtx layout.Context) {
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Rename " + clipText(d.old, 40), ok: "Rename", cancel: "Cancel", note: d.err, contentH: gtx.Dp(44),
		body: []string{"Everywhere in the project. Other files are changed at once."},
		onOK: func() { d.confirm(g) },
		content: func(at image.Point, w int, _ image.Rectangle) {
			g.drawField(gtx, image.Rect(at.X, at.Y, at.X+w, at.Y+gtx.Dp(36)), &d.field, "", d.busy)
		},
	})
}

func (d *renameSymbolDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	if isEnter(ev) {
		d.confirm(g)
	} else if !d.busy && d.field.key(ev) {
		d.err = ""
	}
}

func (d *renameSymbolDialog) text(_ *guiApp, s string) {
	if !d.busy {
		d.field.insert(s)
		d.err = ""
	}
}

func (d *renameSymbolDialog) confirm(g *guiApp) {
	name, p, s := strings.TrimSpace(d.field.String()), d.p, d.p.code.srv
	switch {
	case d.busy || name == "":
		return
	case name == d.old:
		g.closeDialog()
		return
	case s == nil || s.doc != p:
		d.err = "The language server stopped"
		return
	}
	d.busy, d.err = true, ""
	req := s.about(p, d.at)
	req["newName"] = name
	seq := p.ed.seq
	fail := func(err error) { d.busy, d.err = false, err.Error() }
	s.request("textDocument/rename", req, func(raw json.RawMessage, err error) {
		var edits map[string][]lspTextEdit
		if err == nil {
			edits, err = readWorkspaceEdit(raw)
		}
		switch {
		case err != nil:
			fail(err)
			return
		case p.ed.seq != seq:
			fail(errors.New("the text changed meanwhile, try again"))
			return
		}
		here := edits[path.Clean(p.path)]
		delete(edits, path.Clean(p.path))
		text, err := withEdits(p.doc.lines, here, s.enc)
		if err != nil {
			fail(err)
			return
		}
		go func() {
			c, err := g.clientFor(p.host)
			if err == nil {
				err = editFiles(c, edits, s.enc)
			}
			g.onUI(func() {
				if err != nil {
					fail(err)
					return
				}
				if g.overlay == d {
					g.closeDialog()
				}
				if p.ed.seq != seq {
					g.say("The text here changed meanwhile: only the other files were renamed in")
					return
				}
				p.ed.sealed = true
				p.setText(text)
				changed := []any{}
				for file := range edits {
					changed = append(changed, map[string]any{"uri": fileURI(file), "type": 2})
				}
				if len(changed) > 0 {
					s.notify("workspace/didChangeWatchedFiles", map[string]any{"changes": changed})
					g.say("Renamed here, not saved yet, and in %s", map[bool]string{true: "another file", false: fmt.Sprintf("%d other files", len(changed))}[len(changed) == 1])
				}
			})
		}()
	})
}

// readWorkspaceEdit is the changes to each file, by path.
func readWorkspaceEdit(raw json.RawMessage) (map[string][]lspTextEdit, error) {
	var w struct {
		Changes map[string][]lspTextEdit `json:"changes"`
		Docs    []struct {
			Kind string `json:"kind"`
			Doc  struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Edits []lspTextEdit `json:"edits"`
		} `json:"documentChanges"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	out := map[string][]lspTextEdit{}
	add := func(uri string, edits []lspTextEdit) error {
		file, ok := uriPath(uri)
		if !ok {
			return fmt.Errorf("cannot change %s", uri)
		}
		out[file] = append(out[file], edits...)
		return nil
	}
	for _, d := range w.Docs {
		if d.Kind != "" {
			return nil, errors.New("this would create, move or delete files, which lam does not do")
		}
		if err := add(d.Doc.URI, d.Edits); err != nil {
			return nil, err
		}
	}
	if len(w.Docs) == 0 {
		for uri, edits := range w.Changes {
			if err := add(uri, edits); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("nothing to rename here")
	}
	return out, nil
}

// editFiles changes files on their machine: first all are read and changed,
// then they are written, so that what cannot be done leaves nothing half done.
func editFiles(c *lamClient, edits map[string][]lspTextEdit, enc string) error {
	type job struct {
		req  writeFileRequest
		data []byte
	}
	var jobs []job
	for file, es := range edits {
		var b bytes.Buffer
		info, err := c.CopyFile(&b, file, maxEditSize+1)
		if err != nil {
			return err
		}
		d, err := newPreviewDoc(info, b.Bytes())
		if err != nil {
			return err
		}
		if !d.editable {
			return fmt.Errorf("%s is %s", file, d.why)
		}
		text, err := withEdits(d.lines, es, enc)
		if err != nil {
			return err
		}
		d.lines = strings.Split(text, "\n")
		jobs = append(jobs, job{writeFileRequest{Path: file, Base: d.hash}, d.bytes()})
	}
	for i, j := range jobs {
		a, err := c.WriteFile(j.req, j.data)
		if err == nil && a.Conflict {
			err = errors.New("it changed meanwhile")
		}
		if err != nil {
			return fmt.Errorf("%d of %d files are changed, but not %s: %w", i, len(jobs), j.req.Path, err)
		}
	}
	return nil
}

// Formatting.

func (p *previewPane) formatByServer(done func(string, error)) {
	s, seq := p.code.srv, p.ed.seq
	unit := p.ed.unit
	s.request("textDocument/formatting", map[string]any{
		"textDocument": map[string]any{"uri": s.uri},
		"options":      map[string]any{"tabSize": max(len(unit), map[bool]int{true: tabStop}[unit == "\t"]), "insertSpaces": unit != "\t"},
	}, func(raw json.RawMessage, err error) {
		var edits []lspTextEdit
		if err == nil {
			err = json.Unmarshal(raw, &edits)
		}
		if err != nil || p.ed.seq != seq {
			done(p.doc.text(), err)
			return
		}
		done(withEdits(p.doc.lines, edits, s.enc))
	})
}
