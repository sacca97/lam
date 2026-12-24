//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

const (
	pageDelay  = 250 * time.Millisecond // after the last key, before the page is made again
	besideDp   = 640                    // the narrowest view that shows a text and its page
	statusDp   = 26
	doubleTime = 400 * time.Millisecond
)

// The modifiers of the editor's keys: Ctrl, and Cmd and Option on a Mac.
var (
	cmdMod  = macOr(key.ModCommand, key.ModCtrl)
	wordMod = macOr(key.ModAlt, key.ModCtrl)
)

// Keys.

// editorTakes is whether a key is the editor's though lam has a use for it.
func (g *guiApp) editorTakes(ev key.Event) bool {
	p := g.shownPreview()
	if p == nil || !p.editable() || g.focus != focusMain {
		return false
	}
	switch ev.Name { //nolint:exhaustive // all others are lam's first
	case "Z", "/":
		return ev.Modifiers.Contain(cmdMod) && !ev.Modifiers.Contain(key.ModAlt)
	case key.NameF2:
		return ev.Modifiers == 0
	}
	return false
}

// editKey is a key for the text or the fields over it; false for one that
// the preview has another use for.
func (p *previewPane) editKey(g *guiApp, gtx layout.Context, ev key.Event) bool {
	cmd, shift := ev.Modifiers&(key.ModCtrl|key.ModCommand) != 0, ev.Modifiers.Contain(key.ModShift)
	if cmd && !shift && ev.Name == "S" && p.doc != nil && p.doc.editable {
		p.save(g, nil)
		return true
	}
	if !p.editable() {
		return false
	}
	p.code.tip = nil
	if p.code.comp != nil && p.completionKey(g, ev) {
		return true
	}
	switch {
	case ev.Name == key.NameEscape:
		switch {
		case p.finding:
			p.finding, p.hits, p.typing = false, nil, typeInText
		case p.hasSel:
			p.setCaret(p.selB)
		default:
			g.closePreview()
		}
		return true
	case cmd && ev.Name == "H" && !guiMac, cmd && ev.Modifiers.Contain(key.ModAlt) && ev.Name == "F":
		p.startReplace(g)
		return true
	case ev.Name == key.NameF3, cmd && ev.Name == "G", cmd && ev.Name == "F":
		return false
	case p.finding && p.typing != typeInText:
		return p.findKey(ev, cmd, shift)
	}
	if p.commandKey(g, gtx, ev, cmd, shift) || p.moveKey(ev, shift) {
		return true
	}
	return p.textKey(ev, cmd, shift) || cmd || ev.Modifiers.Contain(key.ModAlt) || printable(ev.Name) ||
		ev.Name == key.NameSpace
}

func (p *previewPane) findKey(ev key.Event, cmd, shift bool) bool {
	switch {
	case ev.Name == key.NameTab && p.replacing:
		p.typing = typeInFind + typeInReplace - p.typing
	case isEnter(ev) && p.typing == typeInReplace:
		p.replaceHit(cmd)
	case isEnter(ev):
		p.step(map[bool]int{false: 1, true: -1}[shift])
	case ev.Name == key.NameDownArrow, ev.Name == key.NameUpArrow, ev.Name == key.NamePageDown, ev.Name == key.NamePageUp:
		p.typing = typeInText
		p.moveKey(ev, shift)
	case p.typing == typeInReplace:
		p.with.key(ev)
	default:
		if p.find.key(ev) {
			p.refind, p.toHit = true, true
		}
	}
	return true
}

func (p *previewPane) commandKey(g *guiApp, gtx layout.Context, ev key.Event, cmd, shift bool) bool {
	alt := ev.Modifiers.Contain(key.ModAlt)
	lines := func() (from, to docPos) { // the whole lines, with nothing selected
		at := p.selB.item
		if at+1 < len(p.doc.lines) {
			return docPos{at, 0}, docPos{at + 1, 0}
		}
		return docPos{at, 0}, docPos{at, len(p.doc.lines[at])}
	}
	switch {
	case cmd && ev.Name == "Z":
		p.undone(shift)
	case cmd && ev.Name == "Y":
		p.undone(true)
	case cmd && ev.Name == "A":
		p.selectAll()
	case cmd && ev.Name == "/":
		p.comment()
	case cmd && (ev.Name == "C" || ev.Name == key.NameInsert), cmd && ev.Name == "X", shift && ev.Name == key.NameDeleteForward:
		from, to := p.selection()
		if !p.hasSel {
			if q := p.page; ev.Name != "X" && q != nil && q.hasSel {
				q.copySelection(g, gtx)
				return true
			}
			from, to = lines()
		}
		if s := p.doc.slice(from, to); s != "" {
			g.toClipboard(gtx, s)
		}
		if ev.Name == "X" || ev.Name == key.NameDeleteForward {
			p.replace(from, to, "")
		}
	case alt && !cmd && ev.Name == key.NameUpArrow:
		p.moveLines(-1)
	case alt && !cmd && ev.Name == key.NameDownArrow:
		p.moveLines(1)
	case ev.Name == key.NameSpace && ev.Modifiers.Contain(key.ModCtrl):
		p.complete("")
	case ev.Name == key.NameF2:
		p.askRename(g)
	case ev.Name == key.NameF8:
		p.nextProblem(map[bool]int{false: 1, true: -1}[shift])
	case ev.Name == key.NameF12:
		p.goToDefinition(g, p.selB)
	default:
		return false
	}
	return true
}

func (p *previewPane) moveKey(ev key.Event, shift bool) bool {
	d := p.doc
	at := d.clamp(p.selB)
	p.wrap()
	word := ev.Modifiers.Contain(wordMod)
	lo, hi := p.selection()
	to, goal := at, float32(-1)
	vertical := func(by int) {
		if p.ed.goalX < 0 {
			p.ed.goalX = p.columnOf(at)
		}
		goal = p.ed.goalX
		i := p.rowOf(at.item, at.off) + by
		switch {
		case i < 0:
			to = docPos{}
		case i >= len(p.rows):
			to = d.clamp(docPos{len(d.lines), 0})
		default:
			to = p.atColumn(i, goal)
		}
	}
	page := max(1, int(p.viewH/max(1, p.rowH))-2)
	switch {
	case ev.Name == key.NameLeftArrow && guiMac && ev.Modifiers.Contain(key.ModCommand), ev.Name == key.NameHome && !ev.Modifiers.Contain(key.ModCtrl):
		// The first letter of the line, then its start.
		to = docPos{at.item, len(leadingBlank(d.lines[at.item]))}
		if r := p.rows[p.rowOf(at.item, at.off)]; r.from > 0 && at.off > r.from {
			to.off = r.from
		} else if at == to {
			to.off = 0
		}
	case ev.Name == key.NameRightArrow && guiMac && ev.Modifiers.Contain(key.ModCommand), ev.Name == key.NameEnd && !ev.Modifiers.Contain(key.ModCtrl):
		to = docPos{at.item, len(d.lines[at.item])}
	case ev.Name == key.NameHome, ev.Name == key.NameUpArrow && ev.Modifiers.Contain(key.ModCommand):
		to = docPos{}
	case ev.Name == key.NameEnd, ev.Name == key.NameDownArrow && ev.Modifiers.Contain(key.ModCommand):
		to = d.clamp(docPos{len(d.lines), 0})
	case ev.Name == key.NameLeftArrow && ev.Modifiers.Contain(key.ModAlt) && !guiMac:
		return false // back, see key
	case ev.Name == key.NameLeftArrow && word:
		to = d.wordLeft(at)
	case ev.Name == key.NameRightArrow && word:
		to = d.wordRight(at)
	case ev.Name == key.NameLeftArrow && p.hasSel && !shift:
		to = lo
	case ev.Name == key.NameRightArrow && p.hasSel && !shift:
		to = hi
	case ev.Name == key.NameLeftArrow:
		to = d.stepLeft(at)
	case ev.Name == key.NameRightArrow:
		to = d.stepRight(at)
	case ev.Name == key.NameUpArrow:
		vertical(-1)
	case ev.Name == key.NameDownArrow:
		vertical(1)
	case ev.Name == key.NamePageUp:
		vertical(-page)
	case ev.Name == key.NamePageDown:
		vertical(page)
	default:
		return false
	}
	p.moveTo(to, shift)
	p.ed.goalX = goal
	return true
}

// moveTo puts the caret somewhere, with extend taking the selection along.
func (p *previewPane) moveTo(at docPos, extend bool) {
	p.noCompletion()
	p.selB = at
	if !extend {
		p.selA = at
	}
	p.hasSel = p.selA != p.selB
	p.ed.goalX, p.ed.follow = -1, true
	p.ed.sealed = true
}

// goTo brings a place into view with the caret on it.
func (p *previewPane) goTo(at docPos) {
	if !p.doc.page() || !p.raw {
		p.raw = p.doc.page()
	}
	p.typing = typeInText
	p.moveTo(p.doc.clamp(at), false)
	p.ed.centre = true
}

func (p *previewPane) textKey(ev key.Event, cmd, shift bool) bool {
	d := p.doc
	at := d.clamp(p.selB)
	remove := func(to docPos) {
		if p.hasSel {
			p.typeIn("", false)
			return
		}
		p.replace(at, to, "")
	}
	word := ev.Modifiers.Contain(wordMod)
	switch {
	case ev.Name == key.NameTab && (cmd || ev.Modifiers.Contain(key.ModAlt)):
		return false
	case isEnter(ev):
		p.newLine()
	case ev.Name == key.NameTab && shift:
		p.indent(true)
	case ev.Name == key.NameTab && p.hasSel && p.selA.item != p.selB.item:
		p.indent(false)
	case ev.Name == key.NameTab:
		in := p.ed.unit
		if in != "\t" { // up to the next step
			col := utf8.RuneCountInString(shownText(d.lines[at.item][:at.off]))
			in = strings.Repeat(" ", len(in)-col%len(in))
		}
		p.typeIn(in, false)
	case ev.Name == key.NameDeleteBackward && guiMac && ev.Modifiers.Contain(key.ModCommand):
		remove(docPos{at.item, 0})
	case ev.Name == key.NameDeleteBackward && word:
		remove(d.wordLeft(at))
	case ev.Name == key.NameDeleteBackward:
		to := d.stepLeft(at)
		// In the blank a line starts with, a step of it.
		if n := len(p.ed.unit); n > 1 && at.off > 0 && at.off%n == 0 && strings.TrimLeft(d.lines[at.item][:at.off], " ") == "" {
			to = docPos{at.item, at.off - n}
		}
		remove(to)
	case ev.Name == key.NameDeleteForward && word:
		remove(d.wordRight(at))
	case ev.Name == key.NameDeleteForward:
		remove(d.stepRight(at))
	default:
		return false
	}
	p.typedNow("")
	return true
}

// typed is text typed or pasted into the document.
func (p *previewPane) typed(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" || !utf8.ValidString(s) {
		return
	}
	p.code.tip = nil
	one := utf8.RuneCountInString(s) == 1
	if !one {
		p.ed.sealed = true
	}
	p.typeIn(s, one)
	if one {
		p.typedNow(s)
	} else {
		p.noCompletion()
	}
}

// Where the caret is.

func (p *previewPane) wrap() {
	if p.rows == nil && p.doc != nil {
		p.rows = wrapRows(p.doc.lines, max(10, p.rowCols))
	}
}

// columnOf is how far in its row a place is, in columns, and atColumn the
// place in a row that far in.
func (p *previewPane) columnOf(at docPos) float32 {
	r := p.rows[p.rowOf(at.item, at.off)]
	return float32(columns(p.doc.lines[at.item][r.from:max(r.from, at.off)]))
}

func (p *previewPane) atColumn(row int, col float32) docPos {
	r, s := p.rows[row], p.rowText(row)
	off := nearestOffset(s, col, func(n int) float32 { return float32(columns(s[:n])) })
	// The end of a row that goes on in the next is the start of that one.
	if r.from+off == r.to && row+1 < len(p.rows) && p.rows[row+1].line == r.line && off > 0 {
		off = p.doc.stepLeft(docPos{r.line, r.to}).off - r.from
	}
	return docPos{r.line, r.from + off}
}

func columns(s string) int {
	n := 0
	for _, r := range shownText(s) {
		switch {
		case r >= 0x1100 && (r < 0x2000 || r >= 0x2e80):
			n += 2
		case !unicode.IsMark(r):
			n++
		}
	}
	return n
}

// followCaret scrolls so that the caret shows, after it moved.
func (p *previewPane) followCaret() {
	if !p.ed.follow || !p.editable() {
		return
	}
	p.ed.follow = false
	y := float32(p.rowOf(p.selB.item, p.selB.off)) * p.rowH
	top, bottom := y-p.rowH, y+3*p.rowH-p.viewH
	switch {
	case p.ed.centre && (y < p.scrollY || y+p.rowH*2 > p.scrollY+p.viewH):
		p.scrollY = y - p.viewH/3
	case p.scrollY > top:
		p.scrollY = max(0, top)
	case p.scrollY < bottom:
		p.scrollY = bottom
	}
	p.ed.centre = false
}

// Pointer.

// pressed is a press on the text; false for one that the preview handles.
func (p *previewPane) pressed(g *guiApp, gtx layout.Context, pe pointer.Event, view image.Rectangle) bool {
	p.noCompletion()
	p.code.tip = nil
	if !pe.Buttons.Contain(pointer.ButtonPrimary) || p.contentH > p.viewH && int(pe.Position.X) > view.Max.X-gtx.Dp(12) {
		return false
	}
	p.typing = typeInText
	p.ed.goalX, p.ed.sealed = -1, true
	at := p.place(g, gtx, pe.Position)
	if pe.Modifiers.Contain(cmdMod) && p.editable() {
		p.moveTo(at, false)
		p.ed.follow = false
		p.goToDefinition(g, at)
		return true
	}
	now := time.Now()
	near := func(a, b float32) bool { return a-b < 6 && b-a < 6 }
	if now.Sub(p.clicked) < doubleTime && near(p.clickedY.X, pe.Position.X) && near(p.clickedY.Y, pe.Position.Y) {
		p.clicks = p.clicks%3 + 1
	} else {
		p.clicks = 1
	}
	p.clicked, p.clickedY = now, pe.Position
	p.dragging = true
	p.selB = at
	if !pe.Modifiers.Contain(key.ModShift) {
		p.selA = at
	}
	if p.clicks > 1 {
		p.selA = at
		p.ed.wordA, p.ed.wordB = p.unitAt(at)
		p.widen()
	}
	p.hasSel = p.selA != p.selB
	return true
}

// unitAt is what a double or a triple click selects.
func (p *previewPane) unitAt(at docPos) (from, to docPos) {
	if p.clicks == 2 {
		return p.doc.wordAt(at)
	}
	from, to = docPos{at.item, 0}, docPos{at.item, len(p.doc.lines[at.item])}
	if at.item+1 < len(p.doc.lines) {
		to = docPos{at.item + 1, 0}
	}
	return from, to
}

// widen makes a selection begun with a double click one of whole words.
func (p *previewPane) widen() {
	if !p.asText() || p.clicks < 2 {
		return
	}
	from, to := p.unitAt(p.selB)
	if p.selB.less(p.ed.wordA) {
		p.selA, p.selB = p.ed.wordB, from
		return
	}
	p.selA = p.ed.wordA
	p.selB = to
	if to.less(p.ed.wordB) {
		p.selB = p.ed.wordB
	}
}

// Finding and replacing.

func (p *previewPane) startReplace(g *guiApp) {
	if !p.editable() {
		return
	}
	p.startFind(g)
	p.replacing = true
}

// replaceHit replaces the match gone to and goes to the next, or replaces
// all of them.
func (p *previewPane) replaceHit(all bool) {
	if p.refind {
		p.wrap()
		p.search()
	}
	if len(p.hits) == 0 {
		return
	}
	with := p.with.String()
	if all {
		n := 0
		p.ed.sealed = true
		p.together(func() {
			for i, h := range slices.Backward(p.hits) {
				_ = i
				p.replace(docPos{h.item, h.from}, docPos{h.item, h.to}, with)
				n++
			}
		})
		p.ed.note = fmt.Sprintf("Replaced %d", n)
		p.hits = p.hits[:0]
		return
	}
	h := p.hits[p.hit]
	from, to := docPos{h.item, h.from}, docPos{h.item, h.to}
	if lo, hi := p.selection(); lo != from || hi != to {
		p.showHit() // first show what will be replaced
		return
	}
	p.ed.sealed = true
	p.replace(from, to, with)
	p.wrap()
	p.toHit = true
	p.search()
	p.toHit = false
	p.showHit()
}

func (p *previewPane) layoutReplace(g *guiApp, gtx layout.Context, r image.Rectangle) {
	cy, h := (r.Min.Y+r.Max.Y)/2, gtx.Dp(28)
	x := r.Max.X - gtx.Dp(12)
	btn := func(name, label string) bool {
		w, hit := g.button(gtx, clickID{name: name}, label, image.Pt(x, cy), true, btnToast)
		x -= w + gtx.Dp(8)
		return hit
	}
	if btn("replace-all", "Replace all") {
		p.replaceHit(true)
	}
	if btn("replace-one", "Replace") {
		p.replaceHit(false)
	}
	f := image.Rect(max(r.Min.X+gtx.Dp(18), x-gtx.Dp(300)), cy-h/2, x, cy-h/2+h)
	on := g.focus == focusMain && p.typing == typeInReplace
	border := g.th.Border
	if on {
		border = g.th.Accent
	}
	g.surface(gtx, f, radMd, g.th.Surface, border)
	if g.fieldText(gtx, &p.with, image.Rect(f.Min.X+gtx.Dp(10), f.Min.Y, f.Max.X-gtx.Dp(10), f.Max.Y), g.th.SmallSize, "Replace with", on) {
		g.focus, p.typing = focusMain, typeInReplace
	}
}

// Drawing.

func (p *previewPane) shownIn(g *guiApp) bool {
	return g.preview == p || g.preview != nil && g.preview.page == p || p.inset > 0
}

// beside is whether the page is shown next to the text it is made of.
func (p *previewPane) beside(g *guiApp) bool {
	return p.doc != nil && p.doc.page() && p.raw && !g.settings.NoPageBeside
}

// layoutViews draws the choice between a page, its text and both, ending at
// right, and returns where it starts.
func (p *previewPane) layoutViews(g *guiApp, gtx layout.Context, right, cy int) int {
	views := []string{"Page", "Both", "Text"}
	cur := 0
	if p.raw {
		cur = map[bool]int{true: 1, false: 2}[p.beside(g)]
	}
	h, pad := gtx.Dp(24), gtx.Dp(9)
	widths, total := [3]int{}, 0
	for i, v := range views {
		_, w, _ := g.shape(gtx, g.th.SmallSize, font.Medium, v, 1<<20)
		widths[i] = w + 2*pad
		total += widths[i]
	}
	box := image.Rect(right-total, cy-h/2, right, cy-h/2+h)
	g.surface(gtx, box, radMd, g.th.Surface, g.th.Border)
	x := box.Min.X
	for i, v := range views {
		r := image.Rect(x, box.Min.Y, x+widths[i], box.Max.Y)
		x = r.Max.X
		c := g.clickable(clickID{name: "preview-view", i: i})
		if c.Clicked(gtx) && i != cur {
			p.showAs(g, i)
			gtx.Execute(op.InvalidateCmd{})
		}
		col := g.th.TextDim
		switch {
		case i == cur:
			col = g.th.Text
			g.surface(gtx, r, radMd, g.th.Selected, color.NRGBA{})
		case c.Hovered():
			col = g.th.Text
		}
		clickArea(gtx, c, r, func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
		g.drawTextMid(gtx, image.Pt(r.Min.X+pad, cy), g.th.SmallSize, font.Medium, col, v, widths[i])
	}
	return box.Min.X
}

// showAs shows the page (0), the text beside it (1) or the text alone (2).
func (p *previewPane) showAs(g *guiApp, view int) {
	if p.raw != (view > 0) {
		p.toggleRaw()
		if p.raw {
			p.typing, p.ed.follow = typeInText, true
		} else {
			p.selA, p.selB = docPos{}, docPos{}
		}
	}
	if alone := view == 2; view > 0 && g.settings.NoPageBeside != alone {
		g.settings.NoPageBeside = alone
		saveSettings(g.settings)
	}
}

// layoutEditor draws the document with what the editor has around it.
func (p *previewPane) layoutEditor(g *guiApp, gtx layout.Context, r image.Rectangle) {
	p.tick(g, gtx)
	hair := max(1, gtx.Dp(1))
	bar := func(h int, draw func(r image.Rectangle)) {
		b := image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+h)
		draw(b)
		paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(b.Min.X, b.Max.Y, b.Max.X, b.Max.Y+hair)).Op())
		r.Min.Y = b.Max.Y + hair
	}
	if p.finding && p.replacing && p.editable() {
		bar(gtx.Dp(40), func(b image.Rectangle) { p.layoutReplace(g, gtx, b) })
	}
	if p.ed.theirs != nil {
		bar(gtx.Dp(40), func(b image.Rectangle) { p.layoutChanged(g, gtx, b) })
	}
	if p.asksTrust(g) {
		bar(gtx.Dp(40), func(b image.Rectangle) { p.layoutTrust(g, gtx, b) })
	}
	if g.preview != p || r.Dy() < gtx.Dp(60) {
		return
	}
	if p.asText() {
		st := image.Rect(r.Min.X, r.Max.Y-gtx.Dp(statusDp)+gtx.Dp(6), r.Max.X, r.Max.Y+gtx.Dp(6))
		r.Max.Y = st.Min.Y
		paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(st.Min.X, st.Min.Y, st.Max.X, st.Min.Y+hair)).Op())
		p.layoutStatus(g, gtx, st)
	}
	if !p.beside(g) || r.Dx() < gtx.Dp(besideDp) {
		p.layoutBody(g, gtx, r)
		return
	}
	mid := (r.Min.X + r.Max.X) / 2
	if p.page == nil {
		p.page = &previewPane{ref: p.ref, host: p.host, path: p.path, opened: p.opened, asked: p.asked}
	}
	p.page.doc, p.page.err = p.doc, p.err
	was := p.scrollY
	p.layoutBody(g, gtx, image.Rect(r.Min.X, r.Min.Y, mid, r.Max.Y))
	if g.preview != p {
		return
	}
	if p.scrollY != was && p.contentH > p.viewH && p.page.contentH > p.page.viewH { // the page goes along
		p.page.scrollY = p.scrollY / (p.contentH - p.viewH) * (p.page.contentH - p.page.viewH)
	}
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(mid, r.Min.Y, mid+hair, r.Max.Y)).Op())
	p.page.layoutBody(g, gtx, image.Rect(mid+hair, r.Min.Y, r.Max.X, r.Max.Y))
}

// layoutStatus draws the line under the text: what is wrong where the caret
// is, and where that is.
func (p *previewPane) layoutStatus(g *guiApp, gtx layout.Context, r image.Rectangle) {
	cy, pad := (r.Min.Y+r.Max.Y)/2+gtx.Dp(1), gtx.Dp(18)
	x := r.Max.X - pad
	at := p.doc.clamp(p.selB)
	if p.editable() {
		where := fmt.Sprintf("Ln %d, Col %d", at.item+1, utf8.RuneCountInString(p.doc.lines[at.item][:at.off])+1)
		if p.hasSel {
			lo, hi := p.selection()
			where = fmt.Sprintf("%d selected  ·  ", utf8.RuneCountInString(p.doc.slice(lo, hi))) + where
		}
		x -= g.drawTextRightMid(gtx, image.Pt(x, cy), g.th.TinySize, g.th.TextDim, where) + gtx.Dp(14)
		if label := p.toolLabel(g); label != "" && x-r.Min.X > gtx.Dp(240) {
			_, w, _ := g.shape(gtx, g.th.TinySize, font.Normal, label, 1<<20)
			b := image.Rect(x-w-gtx.Dp(6), r.Min.Y+gtx.Dp(2), x+gtx.Dp(6), r.Max.Y)
			c := g.clickable(clickID{name: "preview-tools"})
			if c.Clicked(gtx) {
				g.openToolsFor(p)
			}
			col := g.th.TextDim
			if c.Hovered() {
				col = g.th.Text
			}
			clickArea(gtx, c, b, func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
			g.drawTextRightMid(gtx, image.Pt(x, cy), g.th.TinySize, col, label)
			x = b.Min.X - gtx.Dp(8)
		}
	}
	note, col := p.ed.note, g.th.TextDim
	switch d := p.problemAt(at); {
	case !p.editable():
		note = "Read only: " + p.doc.why
	case d != nil:
		note, col = firstLine(d.text), g.th.severity(d.severity)
	case p.ed.saving:
		note = "Saving…"
	}
	if w := x - r.Min.X - pad; note != "" && w > gtx.Dp(40) {
		g.drawTextMid(gtx, image.Pt(r.Min.X+pad, cy), g.th.TinySize, font.Normal, col, note, w)
	}
}

func (t *guiTheme) severity(s int) color.NRGBA {
	switch s {
	case 1:
		return t.Danger
	case 2:
		return t.Unread
	}
	return t.TextDim
}

// drawEditing draws the caret, what is being composed at it, what is marked
// as wrong, and the lists over the text.
func (p *previewPane) drawEditing(g *guiApp, gtx layout.Context, view image.Rectangle) {
	if !p.editable() || len(p.rows) == 0 {
		return
	}
	px := p.codePx(gtx)
	p.drawProblems(g, gtx)
	row := p.rowOf(p.selB.item, p.selB.off)
	r := p.rows[row]
	line := p.doc.lines[p.selB.item]
	x := p.origin.X + g.rowWidth(px, line[r.from:max(r.from, min(p.selB.off, len(line)))])
	top := int(p.origin.Y + float32(row)*p.rowH)
	caret := image.Rect(int(x+0.5), top+gtx.Dp(1), int(x+0.5)+max(1, gtx.Dp(2)), top+int(p.rowH)-gtx.Dp(1))
	if g.focus == focusMain && p.typing == typeInText && g.dlg() == nil {
		if pre := g.composer.preedit(); pre.text != "" {
			s := g.docShape(pre.text, px, false, false, true)
			box := image.Rect(caret.Min.X, top, caret.Min.X+int(s.w+1), top+int(p.rowH))
			paint.FillShape(gtx.Ops, g.th.Surface, clip.Rect(box).Op())
			g.paintDoc(gtx, s, x, top+int(p.rowH*0.71), g.th.Text)
			paint.FillShape(gtx.Ops, g.th.Accent, clip.Rect(image.Rect(box.Min.X, box.Max.Y-gtx.Dp(2), box.Max.X, box.Max.Y-gtx.Dp(1))).Op())
			runes := []rune(pre.text)
			caret = caret.Add(image.Pt(int(g.docShape(string(runes[:min(pre.caret, len(runes))]), px, false, false, true).w), 0))
		}
		g.caretAt(caret.Add(p.windowAt))
		paint.FillShape(gtx.Ops, g.th.Accent, clip.Rect(caret).Op())
	}
	p.drawCompletion(g, gtx, view, caret)
	p.drawTip(g, gtx, view)
}

// What goes on beside the typing.

func (p *previewPane) tick(g *guiApp, gtx layout.Context) {
	if p.doc == nil {
		return
	}
	now := time.Now()
	due := func(at time.Time) bool {
		if at.IsZero() || !now.Before(at) {
			return !at.IsZero()
		}
		gtx.Execute(op.InvalidateCmd{At: at})
		return false
	}
	if p.ed.rev != p.ed.drafted && due(p.ed.draftDue) {
		p.keepDraft(g)
	}
	if p.doc.page() && p.ed.seq != p.ed.pageRev && !p.ed.pageBusy && due(p.ed.pageDue) {
		p.makePage(g)
	}
	p.codeTick(g, due)
}

// makePage makes the page of the text as it is now.
func (p *previewPane) makePage(g *guiApp) {
	e, d := &p.ed, p.doc
	e.pageRev = e.seq
	of := e.seq
	text := d.text()
	if d.kind != previewLatex {
		d.data = text
		p.newPage()
		return
	}
	e.pageBusy = true
	files := d.files
	go func() {
		tex := parseLatex(text, files)
		g.onUI(func() {
			if p.doc != d {
				return
			}
			p.ed.pageBusy = false
			if p.ed.pageRev != of {
				return // the file was read again
			}
			d.data, d.tex = text, tex
			p.newPage()
		})
	}()
}

func (p *previewPane) newPage() {
	p.md = nil
	if p.asPage() {
		p.refind, p.hasSel, p.dragging = true, false, false
	}
	if q := p.page; q != nil {
		q.md, q.hits, q.hasSel, q.dragging = nil, nil, false, false
	}
}

func (p *previewPane) nextProblem(by int) {
	n := len(p.code.problems)
	if n == 0 {
		return
	}
	i := slices.IndexFunc(p.code.problems, func(d problem) bool { return p.selB.less(d.from) })
	switch {
	case by > 0 && i < 0:
		i = 0
	case by < 0:
		if i < 0 {
			i = n
		}
		for i--; i >= 0 && !p.code.problems[i].from.less(p.selB); i-- {
		}
		if i < 0 {
			i = n - 1
		}
	}
	p.goTo(p.code.problems[i].from)
}

func (p *previewPane) problemAt(at docPos) *problem {
	var line *problem
	for i := range p.code.problems {
		d := &p.code.problems[i]
		if !at.less(d.from) && !d.to.less(at) {
			return d
		}
		if line == nil && d.from.item == at.item {
			line = d
		}
	}
	return line
}

func (p *previewPane) drawProblems(g *guiApp, gtx layout.Context) {
	px := p.codePx(gtx)
	first, last := int(p.scrollY/p.rowH)-1, int((p.scrollY+p.viewH)/p.rowH)+1
	for _, d := range slices.Backward(p.code.problems) { // the worst are first, and drawn last
		for i := max(first, p.rowOf(d.from.item, d.from.off), 0); i <= last && i < len(p.rows); i++ {
			r := p.rows[i]
			if (docPos{r.line, r.from}) != d.from && !(docPos{r.line, r.from}).less(d.to) && i > p.rowOf(d.from.item, d.from.off) {
				break
			}
			s := p.rowText(i)
			from, to := 0, len(s)
			if r.line == d.from.item {
				from = min(max(0, d.from.off-r.from), len(s))
			}
			if r.line == d.to.item {
				to = min(max(from, d.to.off-r.from), len(s))
			}
			x0, x1 := p.origin.X+g.rowWidth(px, s[:from]), p.origin.X+g.rowWidth(px, s[:to])
			x1 = max(x1, x0+p.charW)
			wavy(gtx, x0, x1, p.origin.Y+float32(i)*p.rowH+p.rowH*0.86, g.th.severity(d.severity))
			if r.line > d.to.item {
				break
			}
		}
	}
}

func wavy(gtx layout.Context, from, to, y float32, c color.NRGBA) {
	step, amp := float32(gtx.Dp(2)), float32(gtx.Dp(1))
	var path clip.Path
	path.Begin(gtx.Ops)
	path.MoveTo(f32.Pt(from, y))
	for x, up := from+step, true; x < to+step; x, up = x+step, !up {
		dy := amp
		if up {
			dy = -amp
		}
		path.LineTo(f32.Pt(min(x, to), y+dy))
	}
	paint.FillShape(gtx.Ops, c, clip.Stroke{Path: path.End(), Width: float32(gtx.Dp(unit.Dp(1)))}.Op())
}
