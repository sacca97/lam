//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"io"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

// The preview shows one file over the panes: markdown laid out, a picture
// scaled to fit, or text with line numbers, which can be edited (gui_editor.go). The sidebar and the file
// drawer stay in reach beside it, so a click there shows the next file. It
// belongs to the session it was opened from, and follows the file as it
// changes. Esc closes it.

const (
	previewBodyDp   = 15
	previewCodeDp   = 13
	previewColumnDp = 760 // the widest a markdown page is set
	previewPoll     = 2 * time.Second
	previewPatience = 250 * time.Millisecond // before it says that it reads
	maxFindHits     = 10000
)

type previewPane struct {
	ref    sessionRef // the session it is shown over
	host   string
	path   string
	line   int // to scroll to and mark; 0 for none
	opened time.Time
	asked  time.Time // when the file shown was asked for
	loads  int       // so the answer to an earlier load is dropped
	busy   bool      // a load or a look at the file is under way
	looked time.Time // when the file was last looked at
	doc    *previewDoc
	err    string
	raw    bool // markdown shown as text

	scrim, card, body bool // tags

	bad     fileInfo // the newer version that could not be shown
	rows    []textRow
	rowCols int
	md      *mdLayout
	mdW     float32
	reveal  bool // scroll to line once laid out

	scrollY, contentH, viewH float32

	origin      f32.Point // of the text, scrolled
	rowH, charW float32
	codeSize    float32

	selA, selB docPos
	hasSel     bool
	dragging   bool
	dragBar    bool
	hover      f32.Point
	links      []previewLink

	finding bool
	find    textField
	hits    []findHit
	hit     int // the one gone to
	typing  typingIn
	refind  bool // the text or the query changed
	toHit   bool // scroll to it once laid out

	replacing bool
	with      textField // what takes the place of what is found

	ed       editor
	page     *previewPane // the page the text makes, beside it
	windowAt image.Point  // where in the window the view is
	inset    unit.Dp      // the margin of a page, 0 for the usual one
	clicks   int
	clicked  time.Time
	clickedY f32.Point
	code     codeHelp
}

// typingIn is where typed text goes.
type typingIn int

const (
	typeInText typingIn = iota
	typeInFind
	typeInReplace
)

type previewLink struct {
	r    image.Rectangle
	dest string
}

// findHit is where the query is: in a line of the text or an item of the
// markdown's layout, by bytes.
type findHit struct{ item, from, to int }

// shownPreview is the preview over the panes, nil when there is none.
func (g *guiApp) shownPreview() *previewPane {
	if p := g.preview; p != nil && p.ref == g.selected {
		return p
	}
	return nil
}

// openPreview shows a file of a session's machine, at a line when that is
// not 0. In a preview already open it takes the place of the file there.
func (g *guiApp) openPreview(ref sessionRef, file string, line int) {
	if p := g.shownPreview(); p != nil && p.ref == ref && p.path == file && p.doc != nil && p.dirty() {
		if line > 0 {
			p.goTo(docPos{line - 1, 0})
		}
		return // it is open, with changes to keep
	}
	g.leavePreview(func() { g.showPreview(ref, file, line) })
}

func (g *guiApp) showPreview(ref sessionRef, file string, line int) {
	old := g.focusedView()
	p := &previewPane{ref: ref, host: ref.Host, path: file, line: line, reveal: line > 0}
	p.raw = line > 0 // a line of the source, not of the page made of it
	if q := g.shownPreview(); q != nil {
		p.opened = q.opened
	}
	g.setPreview(p)
	g.focus = focusMain
	g.tellFocus(old)
	if d := g.openDrawer(); d != nil {
		d.reveal(g, file)
	}
	g.filesOver = false // it would hide the document
	p.load(g)
}

func (g *guiApp) closePreview() {
	g.leavePreview(func() {
		g.setPreview(nil)
		if v := g.focusedView(); v != nil {
			g.tellFocus(nil)
		}
		g.wake()
	})
}

func (p *previewPane) load(g *guiApp) {
	p.loads++
	p.busy, p.asked = true, time.Now()
	n, host, file, shaper, custom := p.loads, p.host, p.path, g.docFonts.shaper, g.settings.EditorTools
	go func() {
		c, err := g.clientFor(host)
		var doc *previewDoc
		var tools *fileTools
		var kept *draft
		if err == nil {
			looked := make(chan *fileTools, 1)
			go func() { looked <- lookForTools(c, file, custom) }()
			doc, err = readPreview(c, file)
			tools = <-looked
			kept = readDraft(host, file)
		}
		if err == nil && tools.old != "" {
			doc.editable, doc.why = false, tools.old
		}
		if shaper == nil {
			shaper = docShaperOnce()
		}
		g.onUI(func() {
			g.docFonts.shaper = shaper
			if p.loads != n {
				return
			}
			p.busy, p.looked = false, time.Now()
			if err != nil && p.doc != nil {
				if doc != nil {
					p.bad = doc.info // it was read, and cannot be shown
				}
				g.say("%v", err) // what was read stays
				return
			}
			p.err = ""
			if err != nil {
				p.err = err.Error()
			}
			p.code.tools = tools
			p.arrive(g, doc, kept)
		})
	}()
}

// show puts a file just read in place of what was shown. The matches go with
// the text they were in, until it is laid out and searched.
func (p *previewPane) show(doc *previewDoc) {
	p.doc, p.rows, p.md, p.hits = doc, nil, nil, nil
	p.hasSel, p.dragging, p.refind = false, false, true
	p.bad = fileInfo{}
}

// outdated is whether the file is no longer the one shown, nor one already
// found impossible to show.
func (p *previewPane) outdated(now fileInfo) bool {
	same := func(a fileInfo) bool { return a.Modified == now.Modified && a.Size == now.Size }
	return !same(p.doc.info) && !same(p.bad)
}

// follow reads the file again once it has changed.
func (p *previewPane) follow(g *guiApp, gtx layout.Context) {
	if p.doc == nil || p.busy || p.ed.saving {
		return
	}
	next := p.looked.Add(previewPoll)
	if now := time.Now(); now.Before(next) {
		gtx.Execute(op.InvalidateCmd{At: next})
		return
	}
	p.busy = true
	n, host, file := p.loads, p.host, p.path
	go func() {
		c, err := g.clientFor(host)
		var info fileInfo
		if err == nil {
			info, err = c.StatPath(file)
		}
		g.onUI(func() {
			if p.loads != n {
				return
			}
			p.busy, p.looked = false, time.Now()
			if err == nil && p.outdated(info) && !p.dragging {
				p.load(g)
			}
		})
	}()
}

// asPage is whether the page a markdown or LaTeX file makes is shown, not its text.
func (p *previewPane) asPage() bool {
	return p.doc != nil && p.doc.page() && !p.raw
}

func (p *previewPane) asText() bool {
	return p.doc != nil && (p.doc.kind == previewText || p.doc.page() && p.raw)
}

func (p *previewPane) toggleRaw() {
	p.raw = !p.raw
	p.scrollY, p.hits, p.hasSel, p.dragging, p.refind = 0, nil, false, false, true
}

// Keys.

func (p *previewPane) key(g *guiApp, gtx layout.Context, ev key.Event) {
	defer gtx.Execute(op.InvalidateCmd{})
	mods := ev.Modifiers
	cmd := mods&(key.ModCtrl|key.ModCommand) != 0
	page := max(p.viewH-p.rowH*2, p.rowH)
	if p.editKey(g, gtx, ev) {
		return
	}
	switch {
	case ev.Name == key.NameLeftArrow && mods.Contain(key.ModAlt):
		p.goBack(g)
	case ev.Name == key.NameEscape && p.finding:
		p.finding, p.hits = false, nil
	case ev.Name == key.NameEscape:
		g.closePreview()
	case cmd && ev.Name == "F":
		p.startFind(g)
	case cmd && ev.Name == "C", ev.Name == key.NameInsert && cmd:
		p.copySelection(g, gtx)
	case cmd && ev.Name == "A" && !p.finding:
		p.selectAll()
	case cmd && ev.Name == "G", p.finding && isEnter(ev), ev.Name == key.NameF3:
		p.step(map[bool]int{false: 1, true: -1}[mods.Contain(key.ModShift)])
	case ev.Name == key.NameDownArrow:
		p.scrollY += p.rowH * 3
	case ev.Name == key.NameUpArrow:
		p.scrollY -= p.rowH * 3
	case ev.Name == key.NamePageDown:
		p.scrollY += page
	case ev.Name == key.NamePageUp:
		p.scrollY -= page
	case p.finding:
		if p.find.key(ev) {
			p.refind, p.toHit = true, true
		}
	case cmd:
	case ev.Name == key.NameSpace && mods.Contain(key.ModShift):
		p.scrollY -= page
	case ev.Name == key.NameSpace:
		p.scrollY += page
	case ev.Name == key.NameHome:
		p.scrollY = 0
	case ev.Name == key.NameEnd:
		p.scrollY = p.contentH
	case ev.Name == key.NameLeftArrow:
		g.stepFile(-1)
	case ev.Name == key.NameRightArrow:
		g.stepFile(1)
	case ev.Name == "R":
		p.load(g)
	}
}

// text is what is typed, or pasted, over the preview.
func (p *previewPane) text(s string) {
	s1 := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	switch {
	case p.finding && p.replacing && p.typing == typeInReplace:
		p.with.insert(s1)
	case p.finding && (p.typing != typeInText || !p.editable()):
		p.find.insert(s1)
		p.refind, p.toHit = true, true
	case p.editable():
		p.typed(s)
	}
}

// Drawing.

func (p *previewPane) layout(g *guiApp, gtx layout.Context, area image.Rectangle) {
	p.follow(g, gtx)
	defer clip.Rect(area).Push(gtx.Ops).Pop()
	// A card on the ground split panes are on.
	paint.FillShape(gtx.Ops, g.th.Sidebar, clip.Rect(area).Op())
	// Closed before the card is drawn: what holds the card gets its presses too.
	ground := clip.Rect(area).Push(gtx.Ops)
	event.Op(gtx.Ops, &p.scrim)
	ground.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &p.scrim, Kinds: pointer.Press | pointer.Scroll, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Kind == pointer.Press {
			g.closePreview()
			return
		}
	}
	m := gtx.Dp(10)
	w := min(area.Dx()-2*m, gtx.Dp(1120))
	if p.beside(g) {
		w = area.Dx() - 2*m
	}
	x := area.Min.X + (area.Dx()-w)/2
	r := image.Rect(x, area.Min.Y+m, x+w, area.Max.Y-m)
	if r.Dx() < gtx.Dp(120) || r.Dy() < gtx.Dp(80) {
		return
	}
	defer g.appear(gtx, &p.opened, image.Pt((r.Min.X+r.Max.X)/2, r.Min.Y+r.Dy()/3))()
	p.layoutCard(g, gtx, r)
}

func (p *previewPane) layoutCard(g *guiApp, gtx layout.Context, r image.Rectangle) {
	g.panel(gtx, r)
	area := clip.Rect(r).Push(gtx.Ops)
	event.Op(gtx.Ops, &p.card)
	area.Pop()
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &p.card, Kinds: pointer.Press | pointer.Scroll, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok {
			if pe.Kind == pointer.Scroll {
				p.scrollY += pe.Scroll.Y
			} else {
				g.focus = focusMain // the keys are the preview's again
			}
		}
	}
	hair := max(1, gtx.Dp(1))
	headH := gtx.Dp(44)
	p.layoutHeader(g, gtx, image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+headH))
	if g.preview != p {
		return // closed, or another file
	}
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(r.Min.X, r.Min.Y+headH, r.Max.X, r.Min.Y+headH+hair)).Op())
	body := image.Rect(r.Min.X+hair, r.Min.Y+headH+hair, r.Max.X-hair, r.Max.Y-gtx.Dp(8))
	if p.doc != nil && p.doc.cut && p.doc.kind == previewText {
		body.Max.Y -= gtx.Dp(24)
		g.drawTextMid(gtx, image.Pt(r.Min.X+gtx.Dp(18), body.Max.Y+gtx.Dp(14)), g.th.SmallSize, font.Normal, g.th.TextDim,
			"The first "+byteSize(previewTextMax)+" of "+byteSize(p.doc.info.Size), r.Dx()-gtx.Dp(36))
	}
	p.layoutEditor(g, gtx, body)
}

// layoutHeader draws the file's name, the find field and the buttons.
func (p *previewPane) layoutHeader(g *guiApp, gtx layout.Context, r image.Rectangle) {
	cy, b := (r.Min.Y+r.Max.Y)/2, gtx.Dp(28)
	x := r.Max.X - gtx.Dp(8)
	btn := func(name, tip string, ic iconID) bool {
		br := image.Rect(x-b, cy-b/2, x, cy+b/2)
		x -= b + gtx.Dp(2)
		return g.iconButton(gtx, clickID{name: "preview-" + name}, br, tip, false, iconSmall(ic))
	}
	if btn("close", "Close  Esc", icX) {
		g.closePreview()
		return
	}
	if p.host != "" && r.Dx() > gtx.Dp(300) && btn("download", "Download", icDownload) {
		g.download(p.host, p.path)
	}
	if r.Dx() > gtx.Dp(360) && btn("copy", "Copy path", icRestore) {
		g.toClipboard(gtx, p.path)
	}
	// The name first: with little room, what else can be done with the file
	// gives way to it. Its keys work all the same.
	room := func(dp int) bool { return x-r.Min.X-gtx.Dp(18) > gtx.Dp(unit.Dp(dp)) }
	hasText := p.asPage() && p.doc.data != "" || p.asText()
	if hasText && room(140) && btn("find", "Find  "+macOr("⌘F", "Ctrl+F"), icSearch) {
		if p.finding {
			p.finding, p.hits = false, nil
		} else {
			p.startFind(g)
		}
	}
	if p.doc != nil && p.doc.page() && room(180) {
		x = p.layoutViews(g, gtx, x-gtx.Dp(4), cy) - gtx.Dp(8)
	}
	if p.dirty() && room(150) {
		bw, hit := g.button(gtx, clickID{name: "preview-save"}, "Save", image.Pt(x-gtx.Dp(4), cy), true, btnToast)
		x -= bw + gtx.Dp(8)
		if hit {
			p.save(g, nil)
		}
	}
	if hasText && p.finding {
		x = p.layoutFind(g, gtx, x-gtx.Dp(4), cy, r.Dx()/3)
	}
	left := r.Min.X + gtx.Dp(18)
	free := x - left - gtx.Dp(12)
	if free < gtx.Dp(20) {
		return
	}
	if p.dirty() { // a dot: not saved yet
		d := gtx.Dp(7)
		paint.FillShape(gtx.Ops, g.th.Accent, clip.Ellipse{Min: image.Pt(left, cy-d/2), Max: image.Pt(left+d, cy-d/2+d)}.Op(gtx.Ops))
		left, free = left+d+gtx.Dp(8), free-d-gtx.Dp(8)
	}
	tw := g.drawTextMid(gtx, image.Pt(left, cy), g.th.UISize, font.SemiBold, g.th.Text, path.Base(p.path), free)
	if rest := free - tw - gtx.Dp(12); rest > gtx.Dp(60) {
		g.drawTextMid(gtx, image.Pt(left+tw+gtx.Dp(12), cy), g.th.SmallSize, font.Normal, g.th.TextFaint, p.where(g), rest)
	}
}

// where says what the file is, after its name.
func (p *previewPane) where(g *guiApp) string {
	s := ""
	if p.doc != nil {
		s = byteSize(p.doc.info.Size)
		switch {
		case p.doc.kind == previewImage:
			s += fmt.Sprintf("  ·  %d × %d", p.doc.size.X, p.doc.size.Y)
		case p.asText() && !p.doc.cut && len(p.doc.lines) > 1:
			n := len(p.doc.lines)
			if p.doc.lines[n-1] == "" {
				n-- // what comes after the last line
			}
			s += fmt.Sprintf("  ·  %d lines", n)
		}
		s += "  ·  "
	}
	if p.host != "" {
		s += p.host + ":"
	}
	return s + shortenHomePath(path.Dir(p.path), g.sourceFor(p.host))
}

// layoutFind draws the find field ending at right, and returns where it
// starts.
func (p *previewPane) layoutFind(g *guiApp, gtx layout.Context, right, cy, maxW int) int {
	h := gtx.Dp(28)
	r := image.Rect(right-min(gtx.Dp(260), max(maxW, gtx.Dp(120))), cy-h/2, right, cy+h/2)
	g.surface(gtx, r, radMd, g.th.Surface, g.th.Accent)
	count, col := "", g.th.TextFaint
	switch {
	case len(p.find.buf) == 0:
	case len(p.hits) == 0:
		count, col = "None", g.th.Danger
	case len(p.hits) == maxFindHits:
		count = fmt.Sprintf("%d / %d+", p.hit+1, maxFindHits)
	default:
		count = fmt.Sprintf("%d / %d", p.hit+1, len(p.hits))
	}
	cw := 0
	if count != "" {
		cw = g.drawTextRightMid(gtx, image.Pt(r.Max.X-gtx.Dp(10), cy), g.th.TinySize, col, count) + gtx.Dp(8)
	}
	if g.fieldText(gtx, &p.find, image.Rect(r.Min.X+gtx.Dp(10), r.Min.Y, r.Max.X-gtx.Dp(10)-cw, r.Max.Y), g.th.SmallSize, "Find", g.focus == focusMain && (p.typing == typeInFind || !p.editable())) {
		p.typing = typeInFind
	}
	return r.Min.X
}

func (p *previewPane) layoutBody(g *guiApp, gtx layout.Context, r image.Rectangle) {
	p.viewH = float32(r.Dy())
	note := ""
	switch {
	case p.err != "":
		note = p.err
	case p.doc == nil:
		if at := p.asked.Add(previewPatience); time.Now().Before(at) {
			gtx.Execute(op.InvalidateCmd{At: at})
			return
		}
		note = "Reading…"
	case p.doc.kind == previewBinary:
		note = "This file is not text or a picture"
	case p.doc.kind != previewImage && p.doc.data == "" && !p.editable():
		note = "The file is empty"
	}
	if note != "" {
		pad := gtx.Dp(18)
		g.wrapText(gtx, image.Rect(r.Min.X+pad, r.Min.Y+pad, r.Max.X-pad, r.Max.Y), g.th.UISize, g.th.TextDim, note)
		return
	}
	defer clip.Rect(r).Push(gtx.Ops).Pop()
	defer op.Offset(r.Min).Push(gtx.Ops).Pop()
	p.windowAt = r.Min
	view := image.Rectangle{Max: r.Size()}
	switch {
	case p.doc.kind == previewImage:
		p.contentH = 0
		p.drawImage(gtx, view)
		return
	case p.asPage():
		p.layoutMarkdown(g, gtx, view)
	default:
		p.layoutRows(g, gtx, view)
	}
	if p.refind {
		p.search()
	}
	if p.toHit {
		p.toHit = false
		p.showHit()
	}
	p.input(g, gtx, view)
	if !p.shownIn(g) {
		return // a link led elsewhere
	}
	p.scrollY = max(0, min(p.scrollY, p.contentH-p.viewH))
	p.origin.Y = float32(p.top(gtx)) - float32(int(p.scrollY))
	p.links = p.links[:0]
	if p.asPage() {
		p.drawMarkdown(g, gtx)
	} else {
		p.drawRows(g, gtx, view)
		p.drawEditing(g, gtx, view)
	}
	if maxY := int(p.contentH - p.viewH); maxY > 0 {
		g.scrollThumb(gtx, image.Rect(0, 0, view.Max.X-gtx.Dp(3), view.Max.Y), int(p.scrollY), maxY, int(p.contentH))
	}
}

// top is the room over the first line.
func (p *previewPane) top(gtx layout.Context) int {
	if p.asPage() {
		return gtx.Dp(24)
	}
	return gtx.Dp(10)
}

func (p *previewPane) drawImage(gtx layout.Context, view image.Rectangle) {
	pad := gtx.Dp(18)
	s := p.doc.op.Size()
	if s.X == 0 || s.Y == 0 {
		return
	}
	// Scaled down to fit; a small one is shown as big as it is.
	k := min(float32(max(1, view.Dx()-2*pad))/float32(s.X), float32(max(1, view.Dy()-2*pad))/float32(s.Y), max(1, gtx.Metric.PxPerDp))
	at := f32.Pt(float32(int((float32(view.Dx())-float32(s.X)*k)/2)), float32(int((float32(view.Dy())-float32(s.Y)*k)/2)))
	drawScaled(gtx, p.doc.op, at, k)
}

func drawScaled(gtx layout.Context, img paint.ImageOp, at f32.Point, k float32) {
	defer op.Affine(f32.AffineId().Scale(f32.Point{}, f32.Pt(k, k)).Offset(at)).Push(gtx.Ops).Pop()
	defer clip.Rect{Max: img.Size()}.Push(gtx.Ops).Pop()
	img.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
}

// Text.

func (p *previewPane) codePx(gtx layout.Context) float32 { return float32(gtx.Dp(previewCodeDp)) }

func (p *previewPane) layoutRows(g *guiApp, gtx layout.Context, view image.Rectangle) {
	px := p.codePx(gtx)
	p.codeSize = px
	p.charW = g.docShape(strings.Repeat("0", 100), px, false, false, true).w / 100
	p.rowH = float32(int(px*1.55 + 0.5))
	digits := max(3, len(fmt.Sprint(len(p.doc.lines))))
	p.origin.X = float32(int(float32(gtx.Dp(34)) + float32(digits)*p.charW))
	cols := max(10, int((float32(view.Dx()-gtx.Dp(18))-p.origin.X)/p.charW))
	if cols != p.rowCols && len(p.rows) > 0 { // the line at the top stays there
		top := p.rows[max(0, min(int(p.scrollY/p.rowH), len(p.rows)-1))]
		p.rows, p.rowCols = wrapRows(p.doc.lines, cols), cols
		if p.scrollY > 0 {
			p.scrollY = float32(p.rowOf(top.line, top.from)) * p.rowH
		}
	}
	p.rowCols = cols
	p.wrap()
	p.contentH = float32(len(p.rows))*p.rowH + float32(2*p.top(gtx))
	if p.reveal {
		p.reveal = false
		p.scrollY = float32(p.rowOf(p.line-1, 0))*p.rowH - p.viewH/3
		p.ed.follow = false
	}
	p.followCaret()
}

// rowOf is the row that shows a byte of a line.
func (p *previewPane) rowOf(line, at int) int {
	i := sort.Search(len(p.rows), func(i int) bool {
		r := p.rows[i]
		return r.line > line || r.line == line && r.from > at
	})
	return max(0, i-1)
}

func (p *previewPane) rowText(i int) string {
	r := p.rows[i]
	return p.doc.lines[r.line][r.from:r.to]
}

func (p *previewPane) drawRows(g *guiApp, gtx layout.Context, view image.Rectangle) {
	px := p.codePx(gtx)
	lo, hi := p.selection()
	hit := sort.Search(len(p.hits), func(i int) bool {
		return len(p.rows) > 0 && p.hits[i].item >= p.rows[min(max(0, int((p.scrollY)/p.rowH)-1), len(p.rows)-1)].line
	})
	for i := max(0, int(-p.origin.Y/p.rowH)); i < len(p.rows); i++ {
		top := int(p.origin.Y + float32(i)*p.rowH)
		if float32(top) > p.viewH {
			return
		}
		bottom, base := top+int(p.rowH), top+int(p.rowH*0.71)
		row, s := p.rows[i], p.rowText(i)
		band := func(from, to float32, c color.NRGBA) {
			paint.FillShape(gtx.Ops, c, clip.Rect(image.Rect(int(p.origin.X+from), top, int(p.origin.X+to+0.5), bottom)).Op())
		}
		if row.line == p.line-1 {
			mark := g.th.Accent
			mark.A = 14
			paint.FillShape(gtx.Ops, mark, clip.Rect(image.Rect(0, top, view.Max.X, bottom)).Op())
		}
		if row.from == 0 {
			n := g.docShape(fmt.Sprint(row.line+1), px, false, false, true)
			col := g.th.TextFaint
			if row.line == p.line-1 {
				col = g.th.Text
			}
			g.paintDoc(gtx, n, p.origin.X-n.w-float32(gtx.Dp(18)), base, col)
		}
		for hit < len(p.hits) && (p.hits[hit].item < row.line || p.hits[hit].item == row.line && p.hits[hit].to <= row.from) {
			hit++
		}
		for h := hit; h < len(p.hits) && p.hits[h].item == row.line && p.hits[h].from < row.to; h++ {
			from, to := max(p.hits[h].from-row.from, 0), min(p.hits[h].to, row.to)-row.from
			band(g.rowWidth(px, s[:from]), g.rowWidth(px, s[:to]), p.hitColor(g, h))
		}
		if p.hasSel && lo.less(docPos{row.line, row.to + 1}) && (docPos{row.line, row.from}).less(hi) {
			from, to := float32(0), g.rowWidth(px, s)
			if lo.item == row.line && lo.off > row.from {
				from = g.rowWidth(px, s[:lo.off-row.from])
			}
			if hi.item == row.line && hi.off < row.to {
				to = g.rowWidth(px, s[:hi.off-row.from])
			} else if hi.item > row.line {
				to += p.charW / 2 // the end of the line too
			}
			band(from, to, g.th.Selection)
		}
		p.drawRow(g, gtx, row, s, base)
	}
}

// drawRow draws a row's text, each piece of it in its colour.
func (p *previewPane) drawRow(g *guiApp, gtx layout.Context, row textRow, s string, base int) {
	px := p.codePx(gtx)
	piece := func(from, to int, c color.NRGBA) {
		// Its tabs go as far as they do in the whole row.
		shown := shownText(s[:to])[len(shownText(s[:from])):]
		if strings.TrimSpace(shown) != "" {
			g.paintDoc(gtx, g.docShape(shown, px, false, false, true), p.origin.X+g.rowWidth(px, s[:from]), base, c)
		}
	}
	if p.doc.spans == nil {
		piece(0, len(s), g.th.Text)
		return
	}
	for _, sp := range p.doc.spans[row.line] {
		if from, to := max(sp.from, row.from), min(sp.to, row.to); from < to {
			piece(from-row.from, to-row.from, g.th.synColor(sp.kind))
		}
	}
}

func (t *guiTheme) synColor(k synKind) color.NRGBA {
	switch k {
	case synComment:
		return t.TextFaint
	case synString:
		return t.Palette16[2]
	case synNumber:
		return t.Palette16[3]
	case synKeyword:
		return t.Palette16[5]
	case synPlain:
	}
	return t.Text
}

func (p *previewPane) hitColor(g *guiApp, i int) color.NRGBA {
	c := g.th.Palette16[3]
	if g.th.Raised.R > 128 { // on a light page a marker's yellow, more of it
		c = color.NRGBA{R: 255, G: 200, B: 0, A: 80}
		if i == p.hit {
			c.A = 190
		}
		return c
	}
	c.A = 26
	if i == p.hit {
		c.A = 90
	}
	return c
}

func (g *guiApp) rowWidth(px float32, s string) float32 {
	return g.docShape(shownText(s), px, false, false, true).w
}

// Markdown.

func (p *previewPane) layoutMarkdown(g *guiApp, gtx layout.Context, view image.Rectangle) {
	px := float32(gtx.Dp(previewBodyDp))
	p.rowH = px * 1.5
	inset := p.inset
	if inset == 0 {
		inset = 28
	}
	w := min(view.Dx()-2*gtx.Dp(inset), gtx.Dp(previewColumnDp))
	w = max(w, gtx.Dp(120))
	p.origin.X = float32((view.Dx() - w) / 2)
	if p.md == nil || float32(w) != p.mdW {
		p.mdW, p.hasSel, p.dragging, p.refind = float32(w), false, false, true
		ruler := func(s string, size float32, bold, italic, mono bool) float32 {
			return g.docShape(s, size, bold, italic, mono).w
		}
		if p.doc.tex != nil {
			p.md = layoutLatex(p.doc.tex, p.mdW, px, ruler, newTexSetter())
		} else {
			p.md = layoutMarkdown([]byte(p.doc.data), p.mdW, px, ruler)
		}
	}
	p.contentH = p.md.Height + float32(2*p.top(gtx))
}

func (p *previewPane) drawMarkdown(g *guiApp, gtx layout.Context) {
	lo, hi := p.selection()
	hit := 0
	slack := p.rowH * 3
	for i, it := range p.md.Items {
		y := it.Y + p.origin.Y
		over, under := float32(0), it.H
		if it.Math != nil {
			over, under = it.Math.Asc, it.Math.Desc
		}
		if y+under < -slack || y-over > p.viewH+slack {
			continue
		}
		if it.Kind == mdPicture {
			drawScaled(gtx, it.Pic.op, f32.Pt(p.origin.X+it.X, y), it.W/float32(max(1, it.Pic.op.Size().X)))
			continue
		}
		col := g.th.docColor(it.Color)
		if it.Kind == mdBox {
			r := image.Rect(int(p.origin.X+it.X+0.5), int(y+0.5), int(p.origin.X+it.X+max(it.W, 1)+0.5), int(y+max(it.H, 1)+0.5))
			paint.FillShape(gtx.Ops, col, clip.UniformRRect(r, int(it.Radius+0.5)).Op(gtx.Ops))
			continue
		}
		x, base := p.origin.X+it.X, int(y+0.5)
		line := image.Rect(int(x), base-int(it.Size), int(x+g.itemWidth(it, len(it.Text))+0.5), base+int(it.Size*0.32))
		if m := it.Math; m != nil {
			line.Min.Y, line.Max.Y = min(line.Min.Y, base-int(m.Asc)), max(line.Max.Y, base+int(m.Desc+1))
		}
		band := func(from, to int, c color.NRGBA) {
			if it.whole() && to > from {
				from, to = 0, len(it.Text)
			}
			r := image.Rect(int(x+g.itemWidth(it, from)), line.Min.Y, int(x+g.itemWidth(it, to)+0.5), line.Max.Y)
			paint.FillShape(gtx.Ops, c, clip.Rect(r).Op())
		}
		for ; hit < len(p.hits) && p.hits[hit].item <= i; hit++ {
			if h := p.hits[hit]; h.item == i {
				band(h.from, h.to, p.hitColor(g, hit))
			}
		}
		if p.hasSel && i >= lo.item && i <= hi.item {
			from, to := 0, len(it.Text)
			if i == lo.item {
				from = lo.off
			}
			if i == hi.item {
				to = hi.off
			}
			band(from, to, g.th.Selection)
		}
		if it.Math != nil {
			it.Math.draw(gtx, x, float32(base), col, g.th.Danger)
		} else if !it.Emoji || !g.drawDocEmoji(gtx, it, line) {
			g.paintDoc(gtx, g.docShape(it.Text, it.Size, it.Bold, it.Italic, it.Mono), x, base, col)
		}
		rule := func(y int) {
			paint.FillShape(gtx.Ops, col, clip.Rect(image.Rect(line.Min.X, y, line.Max.X, y+max(1, gtx.Dp(1)))).Op())
		}
		if it.Strike {
			rule(base - int(it.Size*0.3))
		}
		if it.Link != "" {
			p.links = append(p.links, previewLink{line, it.Link})
			if p.hover.Round().In(line) {
				rule(base + gtx.Dp(2))
			}
		}
	}
}

// itemWidth is how far into a text item its first off bytes reach.
func (g *guiApp) itemWidth(it mdItem, off int) float32 {
	if it.whole() {
		if off <= 0 {
			return 0
		}
		return it.W
	}
	return g.docShape(it.Text[:max(0, min(off, len(it.Text)))], it.Size, it.Bold, it.Italic, it.Mono).w
}

// docColor is a colour of the light page in the window's theme.
func (t *guiTheme) docColor(c color.NRGBA) color.NRGBA {
	switch c {
	case mdPage:
		return t.Raised
	case mdText:
		return t.Text
	case mdDim:
		return t.TextDim
	case mdLink:
		return t.Accent
	case mdCodeBg, mdInlineB:
		return t.Hover
	case mdRule:
		return t.Border
	}
	if k, ok := mdSyn[c]; ok {
		return t.synColor(k)
	}
	return readableOn(c, t.Raised, t.Text)
}

// readableOn is a colour a document chose, nearer to the text's until it can
// be read on the page.
func readableOn(c, page, text color.NRGBA) color.NRGBA {
	lum := func(c color.NRGBA) float32 {
		return 0.2126*float32(c.R) + 0.7152*float32(c.G) + 0.0722*float32(c.B)
	}
	mix := func(a, b uint8) uint8 { return uint8((int(a)*3 + int(b)) / 4) }
	for range 6 {
		if d := lum(c) - lum(page); d > 95 || d < -95 {
			break
		}
		c = color.NRGBA{R: mix(c.R, text.R), G: mix(c.G, text.G), B: mix(c.B, text.B), A: 255}
	}
	return c
}

// followLink opens a link of the page: a place in it, a file beside it, or a
// web address, and nothing else a handler may be installed for.
func (p *previewPane) followLink(g *guiApp, dest string) {
	if frag, ok := strings.CutPrefix(dest, "#"); ok {
		if un, err := url.PathUnescape(frag); err == nil {
			frag = un
		}
		if y, ok := p.md.Anchors[strings.ToLower(frag)]; ok {
			p.scrollY = y
		}
		return
	}
	if isWebLink(dest) {
		openInBrowser(dest)
		return
	}
	if i := strings.Index(dest, ":"); i > 0 && !strings.ContainsAny(dest[:i], "/.#?") {
		g.say("Not opening a %s: link", dest[:i])
		return
	}
	dest, _, _ = strings.Cut(dest, "?")
	target, line := splitPathLine(dest)
	target, _, _ = strings.Cut(target, "#")
	if un, err := url.PathUnescape(target); err == nil {
		target = un
	}
	if !path.IsAbs(target) {
		target = path.Join(path.Dir(p.path), target)
	}
	g.openPath(p.ref, target, line)
}

// Finding.

func (p *previewPane) startFind(g *guiApp) {
	if !p.asText() && !p.asPage() {
		return
	}
	g.focus, p.typing = focusMain, typeInFind
	if s := p.selectedText(g); s != "" && !strings.Contains(s, "\n") {
		p.find.set(s)
	}
	p.finding, p.refind, p.toHit = true, true, true
}

// search finds the query in what is shown, whatever the case.
func (p *previewPane) search() {
	p.refind = false
	p.hits = p.hits[:0]
	q := strings.ToLower(p.find.String())
	if !p.finding || q == "" {
		return
	}
	look := func(i int, s string) bool {
		low := strings.ToLower(s)
		if len(low) != len(s) { // rare letters change length: as they are, then
			low = s
		}
		for at := 0; len(p.hits) < maxFindHits; {
			n := strings.Index(low[at:], q)
			if n < 0 {
				return true
			}
			p.hits = append(p.hits, findHit{i, at + n, at + n + len(q)})
			at += n + len(q)
		}
		return false
	}
	if p.asText() {
		for i, l := range p.doc.lines {
			if !look(i, l) {
				break
			}
		}
	} else {
		for i, it := range p.md.Items {
			if it.Kind == mdText_ && !look(i, it.Text) {
				break
			}
		}
	}
	if p.toHit { // the first one from where the view is
		p.hit = 0
		lo, _ := p.selection()
		for p.hit < len(p.hits)-1 && (p.editable() && (docPos{p.hits[p.hit].item, p.hits[p.hit].from}).less(lo) || !p.editable() && p.hitY(p.hit) < p.scrollY) {
			p.hit++
		}
	}
	p.hit = max(0, min(p.hit, len(p.hits)-1))
}

// step goes to the next match, or the one before, round the ends.
func (p *previewPane) step(by int) {
	if n := len(p.hits); n > 0 {
		p.hit = (p.hit + by + n) % n
		p.showHit()
	}
}

// hitY is how far down a match is.
func (p *previewPane) hitY(i int) float32 {
	h := p.hits[i]
	if p.asText() {
		return float32(p.rowOf(h.item, h.from)) * p.rowH
	}
	return p.md.Items[h.item].Y - p.rowH
}

func (p *previewPane) showHit() {
	if len(p.hits) == 0 {
		return
	}
	if h := p.hits[p.hit]; p.editable() {
		p.selA, p.selB, p.hasSel = docPos{h.item, h.from}, docPos{h.item, h.to}, true
	}
	if y := p.hitY(p.hit); y < p.scrollY || y+p.rowH*2 > p.scrollY+p.viewH {
		p.scrollY = y - p.viewH/3
	}
}

// Selecting and scrolling.

func (p *previewPane) selection() (lo, hi docPos) {
	if p.selB.less(p.selA) {
		return p.selB, p.selA
	}
	return p.selA, p.selB
}

func (p *previewPane) input(g *guiApp, gtx layout.Context, view image.Rectangle) {
	area := clip.Rect(view).Push(gtx.Ops)
	event.Op(gtx.Ops, &p.body)
	overBar := p.contentH > p.viewH && int(p.hover.X) > view.Max.X-gtx.Dp(12)
	cursor := pointer.CursorText
	switch {
	case p.dragBar, overBar && !p.dragging:
		cursor = pointer.CursorDefault
	case slices.ContainsFunc(p.links, func(l previewLink) bool { return p.hover.Round().In(l.r) }):
		cursor = pointer.CursorPointer
	}
	cursor.Add(gtx.Ops)
	area.Pop()
	toBar := func(y float32) { p.scrollY = y/max(1, p.viewH)*p.contentH - p.viewH/2 }
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &p.body, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}, Kinds: pointer.Scroll | pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel | pointer.Move | pointer.Leave})
		if !ok {
			return
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		p.hover = pe.Position
		switch pe.Kind { //nolint:exhaustive // the filter above delivers only these kinds
		case pointer.Scroll:
			p.scrollY += pe.Scroll.Y
		case pointer.Leave:
			p.hover = f32.Pt(-1, -1)
		case pointer.Press:
			g.focus = focusMain
			if p.asText() && p.pressed(g, gtx, pe, view) {
				break
			}
			switch {
			case !pe.Buttons.Contain(pointer.ButtonPrimary):
			case p.contentH > p.viewH && int(pe.Position.X) > view.Max.X-gtx.Dp(12):
				p.dragBar = true
				toBar(pe.Position.Y)
			case pe.Modifiers.Contain(key.ModShift) && p.selA != (docPos{}):
				p.dragging = true
				p.selB = p.place(g, gtx, pe.Position)
				p.hasSel = p.selA != p.selB
			default:
				p.dragging, p.hasSel = true, false
				p.selA = p.place(g, gtx, pe.Position)
				p.selB = p.selA
			}
		case pointer.Drag:
			switch {
			case p.dragBar:
				toBar(pe.Position.Y)
			case p.dragging:
				if pe.Position.Y < 0 {
					p.scrollY += pe.Position.Y / 4
				} else if pe.Position.Y > p.viewH {
					p.scrollY += (pe.Position.Y - p.viewH) / 4
				}
				p.selB = p.place(g, gtx, pe.Position)
				p.widen()
				p.hasSel = p.selA != p.selB
			}
		case pointer.Release:
			dragged := p.dragging
			p.dragging, p.dragBar = false, false
			if dragged && p.hasSel && p.editable() {
				// Not copied: what is selected here is often to be pasted over.
			} else if dragged && p.hasSel {
				p.copySelection(g, gtx)
			} else if dragged {
				for _, l := range p.links {
					if pe.Position.Round().In(l.r) {
						p.followLink(g, l.dest)
						break
					}
				}
			}
		case pointer.Cancel:
			p.dragging, p.dragBar = false, false
		}
		gtx.Execute(op.InvalidateCmd{})
	}
}

// place is the place in the text nearest to a point of the view.
func (p *previewPane) place(g *guiApp, gtx layout.Context, at f32.Point) docPos {
	x, y := at.X-p.origin.X, at.Y-p.origin.Y
	if p.asText() {
		if len(p.rows) == 0 {
			return docPos{}
		}
		px := p.codePx(gtx)
		i := max(0, min(int(y/p.rowH), len(p.rows)-1))
		s := p.rowText(i)
		return docPos{p.rows[i].line, p.rows[i].from + nearestOffset(s, x, func(n int) float32 { return g.rowWidth(px, s[:n]) })}
	}
	best, bestDY, bestDX := -1, float32(1e9), float32(1e9)
	for i, it := range p.md.Items {
		if it.Kind != mdText_ || it.Text == "" {
			continue
		}
		asc, desc := it.Size, it.Size*0.3
		if it.Math != nil {
			asc, desc = max(asc, it.Math.Asc), max(desc, it.Math.Desc)
		}
		dy := max(it.Y-asc-y, y-it.Y-desc, 0)
		if dy > bestDY+0.5 {
			continue // a farther line cannot win: do not measure it
		}
		dx := max(it.X-x, x-it.X-g.itemWidth(it, len(it.Text)), 0)
		if dy < bestDY-0.5 || dx < bestDX {
			best, bestDY, bestDX = i, dy, dx
		}
	}
	if best < 0 {
		return docPos{}
	}
	it := p.md.Items[best]
	if it.whole() {
		if x-it.X < it.W/2 {
			return docPos{best, 0}
		}
		return docPos{best, len(it.Text)}
	}
	return docPos{best, nearestOffset(it.Text, x-it.X, func(n int) float32 { return g.itemWidth(it, n) })}
}

func (p *previewPane) selectAll() {
	switch {
	case p.asText():
		last := len(p.doc.lines) - 1
		p.selA, p.selB = docPos{}, docPos{last, len(p.doc.lines[last])}
	case p.asPage() && p.md != nil && len(p.md.Items) > 0:
		last := len(p.md.Items) - 1
		p.selA, p.selB = docPos{}, docPos{last, len(p.md.Items[last].Text)}
	default:
		return
	}
	p.hasSel = p.selA != p.selB
}

// selectedText is what is selected, as the file has it: rows of one line are
// joined. Of a markdown page it is what the page shows.
func (p *previewPane) selectedText(g *guiApp) string {
	if !p.hasSel {
		return ""
	}
	lo, hi := p.selection()
	piece := func(i int, s string) string {
		if i == hi.item {
			s = s[:min(hi.off, len(s))]
		}
		if i == lo.item {
			s = s[min(lo.off, len(s)):]
		}
		return s
	}
	if p.asText() {
		return p.doc.slice(p.doc.clamp(lo), p.doc.clamp(hi))
	}
	var b strings.Builder
	lastY, lastEnd := float32(0), float32(0)
	for i := lo.item; i <= hi.item && i < len(p.md.Items); i++ {
		it := p.md.Items[i]
		if it.Kind != mdText_ {
			continue
		}
		t := piece(i, it.Text)
		switch gap := it.X - lastEnd; {
		case b.Len() == 0:
		case it.Y-lastY > it.Size*0.5:
			b.WriteByte('\n')
		case gap > it.Size*1.5:
			b.WriteByte('\t') // the next cell of a table
		case gap > it.Size*0.15 && !strings.HasSuffix(b.String(), " ") && !strings.HasPrefix(t, " "):
			b.WriteByte(' ')
		}
		lastY, lastEnd = it.Y, it.X+g.itemWidth(it, len(it.Text))
		b.WriteString(t)
	}
	return b.String()
}

func (p *previewPane) copySelection(g *guiApp, gtx layout.Context) {
	if s := p.selectedText(g); strings.TrimSpace(s) != "" {
		g.toClipboard(gtx, s)
	}
}

// toClipboard copies text and says so.
func (g *guiApp) toClipboard(gtx layout.Context, s string) {
	if g.copySelection(s) {
		return
	}
	gtx.Execute(clipboard.WriteCmd{Type: mimeText, Data: io.NopCloser(strings.NewReader(s))})
	gtx.Execute(op.InvalidateCmd{}) // see termView.copySelection
	if guiMac {
		go copyToSystemClipboard(s)
	}
}

// download copies a host's file to this machine's downloads.
func (g *guiApp) download(host, p string) {
	g.say("Downloading %s…", path.Base(p))
	go func() {
		c, err := g.clientFor(host)
		var to string
		if err == nil {
			to, err = c.downloadFile(p, downloadsDir())
		}
		g.onUI(func() {
			if err != nil {
				g.say("Download of %s failed: %v", path.Base(p), err)
				return
			}
			g.say("Downloaded to %s", shortenHomePath(to, localDirectorySource{}))
		})
	}()
}

// wrapText draws text over as many lines as it needs in r.
func (g *guiApp) wrapText(gtx layout.Context, r image.Rectangle, size unit.Sp, c color.NRGBA, s string) {
	y, lh := r.Min.Y, gtx.Sp(size)*3/2
	line := ""
	flush := func() {
		g.drawText(gtx, image.Pt(r.Min.X, y), size, font.Normal, c, line, r.Dx())
		y += lh
	}
	for _, w := range strings.Fields(s) {
		next := strings.TrimSpace(line + " " + w)
		if _, tw, _ := g.shape(gtx, size, font.Normal, next, 1<<20); tw > r.Dx() && line != "" {
			flush()
			next = w
		}
		line = next
	}
	flush()
}
