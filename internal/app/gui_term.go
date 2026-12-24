//go:build gui

package app

import (
	"errors"
	"image"
	"image/color"
	"image/draw"
	"io"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	"gioui.org/f32"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	uv "github.com/charmbracelet/ultraviolet"
	gh "go.mitchellh.com/libghostty"
)

// termView draws one pane's terminal and turns pointer, keyboard and
// clipboard input into what the program expects.
//
// Drawing goes through libghostty's render state, the API Ghostty's own
// renderers use: after an update it says which rows changed, and only those
// are rasterized again. Each row is one image, so a frame costs one texture
// per row however many glyphs the screen holds, and a screen that does not
// change costs nothing but the draw of the cached images.
type termView struct {
	th *guiTheme
	fb *fallbackFonts

	font  *termFont
	fbGen uint64

	cursorImg paint.ImageOp // the block cursor, as cursorKey describes it
	cursorKey cursorKey

	pane *embedded
	rs   *gh.RenderState
	ri   *gh.RenderStateRowIterator
	rc   *gh.RenderStateRowCells
	enc  *gh.KeyEncoder
	kev  *gh.KeyEvent

	cols, rows  int
	lines       []termLine
	prevLines   []termLine // last frame's rows, while the view scrolls
	rowHashHead map[uint64]int
	rowHashNext []int
	full        bool
	colors      gh.RenderStateColors
	cursor      gh.RenderStateCursor
	scrollbar   gh.Scrollbar
	modes       termModes

	// input
	tag          bool // pointer and clipboard events
	ptrFilters   []event.Filter
	scrollAcc    float32
	wheel        wheelState // scrolling a program does: see flushWheel
	lastScroll   time.Time
	sel          termSelection
	gesture      termGesture // what the press in progress does; nil when none
	hoverBar     bool
	blinkStart   time.Time
	gbuf         []byte
	graphemes    map[string]string // the non-ASCII cell texts seen, interned
	onPress      func()            // a click in the pane: it takes the keyboard
	onLink       func(string) bool // a Ctrl or Cmd click on a link: reports whether it opened
	onPasteError func(error)
	// readClipboard, when set, reads the clipboard in place of the toolkit
	// and hands the text to the function it is given (see systemPaste).
	readClipboard func(func([]byte)) bool
	// agentInFront, when set, tells whether the program is an agent.
	agentInFront func() bool
	// writeClipboard, when set, copies in place of the toolkit, unless it
	// reports false.
	writeClipboard func(string) bool
	onInputError   func(error)
	lastInputError time.Time
	link           *shownLink // the link under the pointer, nil when none
	showTarget     func(gtx layout.Context, size image.Point, dest string, top bool)
	linkKey        func() bool // whether Ctrl (or Cmd) is down now
	// Smooth scrolling: sub is how many pixels of the row above the viewport
	// show at the top, and pending is scrolling still to animate, in pixels
	// (positive towards the newest output).
	sub         float32
	pending     float32
	scrollFrame time.Time
	noSmooth    bool
	scrollSpeed float32

	contrast *contrastCache
	style    ghosttyStyle

	images    termImages
	preedit   preedit
	ligatures bool      // characters such as => are drawn joined, as the font has them
	find      *termFind // the search, nil without one (gui_find.go)
}

type termModes struct {
	mouse, buttonMouse, anyMouse  bool
	altScreen, altScroll, cursorK bool
	bracketed, focus              bool
}

// termLine is one screen row: its cells as last read, and the image they
// were drawn into. Two buffers alternate so the image the GPU may still be
// reading is never the one being drawn.
type termLine struct {
	buf   [2]*image.RGBA
	cur   int
	op    paint.ImageOp
	cells []termCell
	hash  uint64
	valid bool
}

type termCell struct {
	text    string
	style   uint8
	span    uint8
	skip    bool // the second half of a wide character
	fg, bg  color.NRGBA
	ul      gh.SGRUnderline
	ulColor color.NRGBA
	strike  bool
}

// termGesture is what a press in the pane does until it is released.
type termGesture interface{ isTermGesture() }

type (
	selecting   struct{}                          // drags out a selection
	draggingBar struct{}                          // moves the scrollbar's thumb
	toProgram   struct{ buttons pointer.Buttons } // goes to the program, which tracks the mouse
	// clickOrDrag is a press on an agent that tracks the mouse: the agent
	// gets it once it proves a click, and lam selects if it is dragged.
	clickOrDrag struct {
		cell image.Point
		mods key.Modifiers
	}
)

func (*selecting) isTermGesture()   {}
func (*draggingBar) isTermGesture() {}
func (*toProgram) isTermGesture()   {}
func (*clickOrDrag) isTermGesture() {}

// shownLink is the link under the pointer, in a row of the view.
type shownLink struct {
	termLink
	row int
}

// selUnit is what a selection grows by: one click selects characters, two
// words, three lines.
type selUnit int

const (
	selChars selUnit = iota + 1
	selWords
	selLines
)

// termSelection is a selection being made with the pointer. Points are in
// screen coordinates (scrollback included), so scrolling while dragging keeps
// the anchor where it was.
type termSelection struct {
	active       bool
	anchor, head screenPoint
	unit         selUnit
	lastClick    time.Time
	lastCell     image.Point
	clicks       int
}

type screenPoint struct {
	x int
	y uint64
}

func newTermView(th *guiTheme, fb *fallbackFonts, contrast *contrastCache) *termView {
	return &termView{th: th, fb: fb, contrast: contrast}
}

// attach shows p, or nothing when p is nil.
func (v *termView) attach(p *embedded) {
	if v.pane == p {
		return
	}
	v.detach()
	v.pane = p
	if p == nil {
		return
	}
	v.rs, _ = gh.NewRenderState()
	if v.rs != nil {
		// One row above the viewport, for the partly scrolled row at the top.
		_ = v.rs.SetOverscan(gh.RenderStateOverscan{Above: 1})
	}
	v.ri, _ = gh.NewRenderStateRowIterator()
	v.rc, _ = gh.NewRenderStateRowCells()
	v.enc, _ = gh.NewKeyEncoder()
	v.kev, _ = gh.NewKeyEvent()
	v.applyColors()
	v.sel, v.sub, v.pending, v.scrollFrame = termSelection{}, 0, 0, time.Time{}
	v.blinkStart = time.Now()
}

// applyColors makes the theme's colors the terminal's defaults; a program can
// still change them (OSC 4, 10, 11).
func (v *termView) applyColors() {
	if v.pane == nil {
		return
	}
	pal := gh.DefaultPalette()
	for i, c := range v.th.Palette16 {
		pal[i] = gh.ColorRGB{R: c.R, G: c.G, B: c.B}
	}
	fg, bg, cur := v.th.TermFg, v.th.TermBg, v.th.Cursor
	v.withTerminal(func(t *gh.Terminal) {
		_ = t.SetColorPalette(&pal)
		_ = t.SetColorForeground(&gh.ColorRGB{R: fg.R, G: fg.G, B: fg.B})
		_ = t.SetColorBackground(&gh.ColorRGB{R: bg.R, G: bg.G, B: bg.B})
		_ = t.SetColorCursor(&gh.ColorRGB{R: cur.R, G: cur.G, B: cur.B})
	})
	v.full = true
}

func (v *termView) detach() {
	v.dropSearch()
	v.images.close()
	v.preedit = preedit{}
	if v.kev != nil {
		v.kev.Close()
	}
	if v.enc != nil {
		v.enc.Close()
	}
	if v.rc != nil {
		v.rc.Close()
	}
	if v.ri != nil {
		v.ri.Close()
	}
	if v.rs != nil {
		v.rs.Close()
	}
	v.rs, v.ri, v.rc, v.enc, v.kev = nil, nil, nil, nil, nil
	v.pane = nil
	v.releaseRows()
}

// releaseRows drops rasterized rows and their reuse state. The terminal and
// viewport stay in place, and the next draw repaints the whole grid.
func (v *termView) releaseRows() {
	v.lines, v.prevLines = nil, nil
	v.rowHashHead, v.rowHashNext = nil, nil
	v.full = true
}

// key sends a key press to the program. It returns false when the key has
// no meaning for a terminal.
func (v *termView) key(name key.Name, mods key.Modifiers) bool {
	if v.pane == nil {
		return false
	}
	var out []byte
	var ok bool
	v.withTerminal(func(t *gh.Terminal) { out, ok = encodeKey(v.enc, v.kev, t, name, mods) })
	if !ok {
		return false
	}
	if v.sendInput(out) {
		v.typed()
	}
	return true
}

// text sends typed text (from the keyboard or an input method).
func (v *termView) text(s string) {
	if v.pane == nil || s == "" {
		return
	}
	if v.sendInput([]byte(s)) {
		v.typed()
	}
}

func (v *termView) sendInput(data []byte) bool {
	if err := v.pane.writeInput(data); err != nil {
		if v.onInputError != nil && time.Since(v.lastInputError) >= time.Second {
			v.lastInputError = time.Now()
			v.onInputError(err)
		}
		return false
	}
	return true
}

// setFont switches to a terminal font, which guiApp owns.
func (v *termView) setFont(f *termFont) {
	if v.font != f {
		v.font, v.full = f, true
	}
}

// gridSize is how many cells fit in an area of the given pixel size.
func (v *termView) gridSize(area image.Point) (cols, rows int) {
	return max(2, area.X/v.font.cellW), max(1, area.Y/v.font.cellH)
}

var asciiText = func() (t [128]string) {
	for i := range t {
		t[i] = string(rune(i))
	}
	return t
}()

// update reads the screen from libghostty and redraws the rows that changed.
func (v *termView) update() {
	if v.pane == nil || v.rs == nil || v.font == nil {
		return
	}
	var dirty gh.RenderStateDirty
	v.withTerminal(func(t *gh.Terminal) {
		v.updateFind(t) // may scroll to a match
		v.images.animate(t)
		_ = v.rs.Update(t)
		dirty, _ = v.rs.Dirty()
		v.images.read(v.rs, t)
		v.readModes(t)
		v.readHits(t)
	})
	if g := v.fb.gen.Load(); g != v.fbGen {
		v.fbGen, v.full = g, true
		clear(v.font.glyphs) // missing glyphs may have a font now
	}
	if c, err := v.rs.Colors(); err == nil {
		if *c != v.colors {
			v.colors = *c
			v.full = true
		}
	}
	if dirty == gh.RenderStateDirtyFalse && !v.full && v.rows > 0 && len(v.lines) == v.rows+1 {
		// Dirty tracks rows, not the cursor: moving it along a line (the
		// arrow keys at a prompt) changes no cell and leaves the state
		// clean, so the cursor is read on every frame regardless.
		if c, err := v.rs.Cursor(); err == nil {
			v.cursor = *c
		}
		return
	}
	v.readScreenState()
	if err := v.rs.RowIterator(v.ri); err != nil {
		return
	}
	v.full = !v.redrawRows(dirty) || v.rs.Clean() != nil
}

// readScreenState reads the colours, the cursor and the size of the screen.
func (v *termView) readScreenState() {
	if c, err := v.rs.Colors(); err == nil {
		if c.Background != v.colors.Background || c.Foreground != v.colors.Foreground {
			v.full = true
		}
		v.colors = *c
	}
	if c, err := v.rs.Cursor(); err == nil {
		v.cursor = *c
	}
	cols, _ := v.rs.Cols()
	rows, _ := v.rs.Rows()
	if int(cols) != v.cols || int(rows) != v.rows || len(v.lines) != int(rows)+1 {
		v.cols, v.rows = int(cols), int(rows)
		v.lines = make([]termLine, v.rows+1) // [0] is the row above the viewport
		v.full = true
	}
}

// redrawRows draws the rows that changed. Every row may have moved (the view
// scrolled): rows drawn before are reused where their cells are the same.
// After a change of ours (font, colours, size) every row is drawn afresh.
func (v *termView) redrawRows(dirty gh.RenderStateDirty) bool {
	reuse := !v.full && dirty == gh.RenderStateDirtyFull
	all := v.full || reuse
	if reuse {
		v.prepareRowReuse()
	}
	v.lines[0].valid = false // the row above exists only while scrolled back
	next := v.ri.Next
	onlyDirty := !all && v.canSkipCleanRows(dirty)
	if onlyDirty {
		next = func() bool {
			_, ok := v.ri.NextDirty()
			return ok
		}
	}
	for next() {
		vy, err := v.ri.ViewportY()
		if err != nil || vy < -1 || int(vy) >= v.rows {
			return false
		}
		if !v.redrawRow(&v.lines[vy+1], onlyDirty || all, reuse) {
			return false
		}
	}
	return true
}

func (v *termView) redrawRow(line *termLine, force, reuse bool) bool {
	if !force && line.valid {
		dirty, err := v.ri.Dirty()
		if err != nil || !dirty {
			return err == nil
		}
	}
	if !v.readRow(line) {
		return false
	}
	line.hash = hashCells(line.cells)
	if !reuse || !v.reuseRow(line) {
		v.drawRow(line)
	}
	return true
}

// At the bottom the overscan row is not drawn. Missing cached rows and
// scrollback still need the full iterator.
func (v *termView) canSkipCleanRows(dirty gh.RenderStateDirty) bool {
	if dirty != gh.RenderStateDirtyPartial || v.sub != 0 ||
		v.scrollbar.Offset+v.scrollbar.Len < v.scrollbar.Total {
		return false
	}
	for i := 1; i < len(v.lines); i++ {
		if !v.lines[i].valid {
			return false
		}
	}
	return true
}

// readModes notes the terminal modes the view acts on.
func (v *termView) readModes(t *gh.Terminal) {
	v.scrollbar, _ = t.Scrollbar()
	mode := func(m gh.Mode) bool { on, _ := t.Mode(m); return on }
	screen, _ := t.ActiveScreen()
	v.modes = termModes{
		buttonMouse: mode(gh.ModeButtonMouse),
		anyMouse:    mode(gh.ModeAnyMouse),
		altScroll:   mode(gh.ModeAltScroll),
		cursorK:     mode(gh.ModeDECCKM),
		bracketed:   mode(gh.ModeBracketedPaste),
		focus:       mode(gh.ModeFocusEvent),
		altScreen:   screen == gh.ScreenAlternate,
	}
	v.modes.mouse = v.modes.buttonMouse || v.modes.anyMouse || mode(gh.ModeNormalMouse) || mode(gh.ModeX10Mouse)
}

func (v *termView) prepareRowReuse() {
	if len(v.prevLines) != len(v.lines) {
		v.prevLines = make([]termLine, len(v.lines))
	}
	v.lines, v.prevLines = v.prevLines, v.lines
	for i := range v.lines {
		v.lines[i].valid = false
	}
	if v.rowHashHead == nil {
		v.rowHashHead = make(map[uint64]int, len(v.prevLines))
	} else {
		clear(v.rowHashHead)
	}
	if cap(v.rowHashNext) < len(v.prevLines) {
		v.rowHashNext = make([]int, len(v.prevLines))
	} else {
		v.rowHashNext = v.rowHashNext[:len(v.prevLines)]
	}
	for i := range v.prevLines {
		if !v.prevLines[i].valid {
			continue
		}
		h := v.prevLines[i].hash
		v.rowHashNext[i] = v.rowHashHead[h]
		v.rowHashHead[h] = i + 1
	}
}

// reuseRow takes the image of a row drawn last frame with the same cells.
func (v *termView) reuseRow(line *termLine) bool {
	for cur := v.rowHashHead[line.hash]; cur != 0; cur = v.rowHashNext[cur-1] {
		prev := &v.prevLines[cur-1]
		if prev.valid && slices.Equal(prev.cells, line.cells) {
			prev.valid = false
			line.buf, prev.buf = prev.buf, line.buf
			line.cur = prev.cur
			line.op = prev.op
			line.valid = true
			return true
		}
	}
	return false
}

func hashCells(cells []termCell) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for _, c := range cells {
		for i := 0; i < len(c.text); i++ {
			h ^= uint64(c.text[i])
			h *= prime64
		}
		h ^= uint64(c.style) | uint64(c.span)<<8 | uint64(c.ul)<<16
		if c.skip {
			h ^= 1 << 24
		}
		if c.strike {
			h ^= 1 << 25
		}
		h *= prime64
		h ^= uint64(c.fg.R) | uint64(c.fg.G)<<8 | uint64(c.fg.B)<<16 | uint64(c.fg.A)<<24 |
			uint64(c.bg.R)<<32 | uint64(c.bg.G)<<40 | uint64(c.bg.B)<<48 | uint64(c.bg.A)<<56
		h *= prime64
		if c.ul != gh.UnderlineNone {
			h ^= uint64(c.ulColor.R) | uint64(c.ulColor.G)<<8 | uint64(c.ulColor.B)<<16 | uint64(c.ulColor.A)<<24
			h *= prime64
		}
	}
	return h
}

func rgbOf(c gh.ColorRGB) color.NRGBA { return color.NRGBA{R: c.R, G: c.G, B: c.B, A: 255} }

func mix(a, b color.NRGBA, t float32) color.NRGBA {
	m := func(x, y uint8) uint8 { return uint8(float32(x)*(1-t) + float32(y)*t + 0.5) }
	return color.NRGBA{R: m(a.R, b.R), G: m(a.G, b.G), B: m(a.B, b.B), A: 255}
}

func (v *termView) readRow(line *termLine) bool {
	line.cells = line.cells[:0]
	if v.ri.Cells(v.rc) != nil {
		return false
	}
	defFg, defBg := rgbOf(v.colors.Foreground), rgbOf(v.colors.Background)
	var st gh.RenderCellStyle
	var selected *gh.RenderStateRowSelection
	if v.sel.active {
		selected, _ = v.ri.Selection()
	}
	var raw gh.CellsView
	var readRaw bool
	wideTail := false
	for x := 0; v.rc.Next(); x++ {
		c := termCell{span: 1, fg: defFg, bg: defBg}
		if v.readCellText(&c) && v.cellIsWide(x, &raw, &readRaw) {
			c.span = 2
		}
		c.skip = wideTail && c.text == ""
		wideTail = c.span == 2
		v.styleCell(&c, &st)
		if selected != nil && x >= int(selected.StartX) && x <= int(selected.EndX) {
			c.bg = v.th.Selection
			if c.fg == c.bg {
				c.fg = defFg
			}
		}
		line.cells = append(line.cells, c)
	}
	return true
}

// Borrow the packed cells once per row when width checks are needed.
func (v *termView) cellIsWide(x int, raw *gh.CellsView, readRaw *bool) bool {
	if !*readRaw {
		*raw, _ = v.ri.CellsRaw()
		*readRaw = true
	}
	var cell *gh.Cell
	if x < raw.Len() {
		cell = raw.Cell(x)
	} else {
		cell, _ = v.rc.Raw()
	}
	if cell == nil {
		return false
	}
	wide, _ := cell.Wide()
	return wide == gh.CellWideWide
}

// readCellText reports whether the characters need a width check.
func (v *termView) readCellText(c *termCell) bool {
	v.gbuf, _ = v.rc.AppendGraphemes(v.gbuf[:0])
	switch {
	case len(v.gbuf) == 1 && v.gbuf[0] < 0x80:
		c.text = asciiText[v.gbuf[0]]
	case len(v.gbuf) > 0:
		// Kept once per distinct text: a screen of CJK or box drawing
		// would otherwise make a string per cell on every redraw.
		t, ok := v.graphemes[string(v.gbuf)] // looking up does not allocate
		if !ok {
			if strings.HasPrefix(string(v.gbuf), imagePlaceholder) {
				return false // a picture is drawn there
			}
			if v.graphemes == nil || len(v.graphemes) >= 4096 {
				v.graphemes = make(map[string]string)
			}
			t = string(v.gbuf)
			v.graphemes[t] = t
		}
		c.text = t
		return true
	}
	return false
}

// styleCell gives the current cell its colours and style, and makes its
// text legible on its background.
func (v *termView) styleCell(c *termCell, st *gh.RenderCellStyle) {
	faint := false
	if v.rc.StyleInto(st) == nil {
		faint = v.applyStyle(c, st)
	}
	if c.text != "" && c.fg != c.bg { // the same colour is hidden on purpose
		want := 3.0
		if faint {
			want = 2
		}
		c.fg = v.contrast.legible(c.fg, c.bg, want)
	}
}

// applyStyle applies a cell's style to c and reports whether it is faint.
func (v *termView) applyStyle(c *termCell, st *gh.RenderCellStyle) (faint bool) {
	// An erased cell can carry only a background (\e[41m\e[K): that
	// is not "styling", but it still has to be drawn.
	if st.HasForeground {
		c.fg = rgbOf(st.Foreground)
	}
	if st.HasBackground {
		c.bg = rgbOf(st.Background)
	}
	if !st.HasStyling {
		return false
	}
	if st.Bold {
		c.style |= styleBold
	}
	if st.Italic {
		c.style |= styleItalic
	}
	if st.Inverse {
		c.fg, c.bg = c.bg, c.fg
	}
	if st.Faint {
		c.fg = mix(c.fg, c.bg, 0.45)
	}
	c.strike = st.Strikethrough
	if st.Underline {
		c.ul, c.ulColor = v.underlineStyle(c.fg)
	}
	return st.Faint
}

// ghosttyStyle mirrors libghostty's GhosttyStyle, so that the underline of
// a cell is read without Style()'s allocations.
type ghosttyStyle struct {
	size   uintptr
	colors [3]struct {
		tag, _ int32
		value  [8]byte
	} // foreground, background, underline
	flags     [8]bool // bold to overline
	underline int32
}

// underlineStyle is the cell's underline and its colour, def when it has none.
func (v *termView) underlineStyle(def color.NRGBA) (gh.SGRUnderline, color.NRGBA) {
	st := &v.style
	*st = ghosttyStyle{size: unsafe.Sizeof(*st)}
	keys, vals := [1]gh.RenderStateRowCellsData{gh.RenderStateRowCellsDataStyle}, [1]unsafe.Pointer{unsafe.Pointer(st)}
	if v.rc.GetMulti(keys[:], vals[:]) != nil {
		return gh.UnderlineNone, def
	}
	switch c := st.colors[2]; gh.StyleColorTag(c.tag) {
	case gh.StyleColorRGB:
		def = color.NRGBA{R: c.value[0], G: c.value[1], B: c.value[2], A: 255}
	case gh.StyleColorPalette:
		def = rgbOf(v.colors.Palette[c.value[0]])
	case gh.StyleColorNone:
	}
	return gh.SGRUnderline(st.underline), def
}

const contrastCacheLimit = 4096

type contrastKey struct {
	fg, bg  color.NRGBA
	minimum float64
}

// contrastCache is shared by the GUI's terminal views. When it fills, new
// entries replace the oldest ones individually.
type contrastCache struct {
	colors map[contrastKey]color.NRGBA
	order  []contrastKey
	next   int
}

// legible is fg, moved toward black or white until it reads on bg: a program
// that picks white text on a coloured ground for a dark terminal stays
// readable in a light theme, and the other way round (Ghostty's and iTerm's
// "minimum contrast"). Answers are kept, as a screen has few colour pairs.
func (c *contrastCache) legible(fg, bg color.NRGBA, want float64) color.NRGBA {
	k := contrastKey{fg, bg, want}
	if result, ok := c.colors[k]; ok {
		return result
	}
	out := fg
	if contrast(fg, bg) < want {
		black, white := color.NRGBA{A: 255}, color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		to := white
		if contrast(black, bg) > contrast(white, bg) {
			to = black
		}
		for t := float32(0.1); t <= 1; t += 0.1 {
			if out = mix(fg, to, t); contrast(out, bg) >= want {
				break
			}
		}
	}
	if c.colors == nil {
		c.colors = make(map[contrastKey]color.NRGBA)
	}
	if len(c.order) < contrastCacheLimit {
		c.order = append(c.order, k)
	} else {
		delete(c.colors, c.order[c.next])
		c.order[c.next] = k
		c.next = (c.next + 1) % contrastCacheLimit
	}
	c.colors[k] = out
	return out
}

// drawRow rasterizes a row into the image its next frame shows.
func (v *termView) drawRow(line *termLine) {
	f := v.font
	cw, ch := f.cellW, f.cellH
	w, h := max(1, v.cols*cw), ch
	line.cur ^= 1
	img := line.buf[line.cur]
	if img == nil || img.Rect.Dx() != w || img.Rect.Dy() != h {
		img = image.NewRGBA(image.Rect(0, 0, w, h))
		line.buf[line.cur] = img
	}
	fillRowBackground(img, line.cells, cw, rgbOf(v.colors.Background))
	joined := 0 // cells before it are part of a ligature drawn already
	for x, c := range line.cells {
		if c.skip || c.text == "" || x < joined {
			continue
		}
		if v.ligatures && ligates(c.text) {
			if g, n := f.ligature(line.cells[x:]); g != nil {
				stamp(img, g, x*cw, c.fg)
				joined = x + n
				continue
			} else if n > 1 { // looked at whole: none of it joins
				joined = v.drawCells(img, line.cells, x, x+n)
				continue
			}
		}
		if g := f.glyph(c.text, c.style, int(c.span)); g != nil {
			stamp(img, g, x*cw, c.fg)
		}
	}
	for x, c := range line.cells {
		x0, x1 := x*cw, (x+int(c.span))*cw
		if c.ul != gh.UnderlineNone {
			v.underline(img, x0, x1, c.ul, c.ulColor)
		}
		if c.strike {
			y := f.baseline - f.cellH*3/10
			fillRGBA(img, image.Rect(x0, y, x1, y+f.thin), c.fg)
		}
	}
	line.op = paint.NewImageOp(img)
	line.op.Filter = paint.FilterNearest
	line.valid = true
}

// drawCells draws the characters of cells from to to, and returns to.
func (v *termView) drawCells(img *image.RGBA, cells []termCell, from, to int) int {
	for x := from; x < to; x++ {
		if g := v.font.glyph(cells[x].text, cells[x].style, 1); g != nil {
			stamp(img, g, x*v.font.cellW, cells[x].fg)
		}
	}
	return to
}

// fillRowBackground paints adjacent cells with the same color in one pass.
func fillRowBackground(img *image.RGBA, cells []termCell, cellW int, bg color.NRGBA) {
	fillRGBA(img, img.Rect, bg)
	start, end := 0, 0
	var runColor color.NRGBA
	for x, c := range cells {
		if c.bg == bg || c.skip {
			continue
		}
		if x != end || c.bg != runColor {
			if start < end {
				fillRGBA(img, image.Rect(start*cellW, 0, end*cellW, img.Rect.Max.Y), runColor)
			}
			start, runColor = x, c.bg
		}
		end = x + int(c.span)
	}
	if start < end {
		fillRGBA(img, image.Rect(start*cellW, 0, end*cellW, img.Rect.Max.Y), runColor)
	}
}

// stamp draws a glyph mask in color c with its cell's left edge at x. It
// gives the same pixels as draw.DrawMask over an opaque destination with a
// uniform source, without the per-pixel generality or boxing c into an
// interface for every glyph.
func stamp(img *image.RGBA, g *glyphMask, x int, c color.NRGBA) {
	at := image.Pt(x+g.off.X, g.off.Y)
	if g.img != nil {
		draw.Draw(img, g.img.Rect.Add(at), g.img, image.Point{}, draw.Over)
		return
	}
	r := g.mask.Rect.Add(at).Intersect(img.Rect)
	if r.Empty() {
		return
	}
	const m = 1<<16 - 1
	mp := r.Min.Sub(at)
	sr, sg, sb := uint32(c.R)*0x101, uint32(c.G)*0x101, uint32(c.B)*0x101
	i0 := img.PixOffset(r.Min.X, r.Min.Y)
	mi0 := g.mask.PixOffset(mp.X, mp.Y)
	w := r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := img.Pix[i0 : i0+w*4]
		mrow := g.mask.Pix[mi0 : mi0+w]
		for j, ma8 := range mrow {
			switch ma8 {
			case 0:
				continue
			case 255:
				d := row[j*4 : j*4+4 : j*4+4]
				d[0], d[1], d[2], d[3] = c.R, c.G, c.B, 255
				continue
			}
			ma := uint32(ma8) * 0x101
			a := (m - ma) * 0x101
			d := row[j*4 : j*4+4 : j*4+4]
			d[0] = uint8((uint32(d[0])*a + sr*ma) / m >> 8)
			d[1] = uint8((uint32(d[1])*a + sg*ma) / m >> 8)
			d[2] = uint8((uint32(d[2])*a + sb*ma) / m >> 8)
			d[3] = 255
		}
		i0 += img.Stride
		mi0 += g.mask.Stride
	}
}

func (v *termView) underline(img *image.RGBA, x0, x1 int, style gh.SGRUnderline, c color.NRGBA) {
	f := v.font
	t := f.thin
	y := min(f.baseline+max(1, (f.cellH-f.baseline)/3), f.cellH-t)
	switch style { //nolint:exhaustive // single, and any kind libghostty adds later, is the default plain line; none is never drawn
	case gh.UnderlineDouble:
		y = min(y, f.cellH-3*t)
		fillRGBA(img, image.Rect(x0, y, x1, y+t), c)
		fillRGBA(img, image.Rect(x0, y+2*t, x1, y+3*t), c)
	case gh.UnderlineCurly:
		amp := float64(max(1, t))
		y = min(y, f.cellH-int(2*amp)-t)
		for x := x0; x < x1; x++ {
			wy := float64(y) + amp + amp*math.Sin(float64(x)/float64(f.cellW)*2*math.Pi)
			yy := int(math.Round(wy))
			fillRGBA(img, image.Rect(x, yy, x+1, yy+t), c)
		}
	case gh.UnderlineDotted:
		for x := x0; x < x1; x += 2 * t {
			fillRGBA(img, image.Rect(x, y, min(x+t, x1), y+t), c)
		}
	case gh.UnderlineDashed:
		dash := max(2, f.cellW/3)
		for x := x0; x < x1; x += 2 * dash {
			fillRGBA(img, image.Rect(x, y, min(x+dash, x1), y+t), c)
		}
	default:
		fillRGBA(img, image.Rect(x0, y, x1, y+t), c)
	}
}

func fillRGBA(img *image.RGBA, r image.Rectangle, c color.NRGBA) {
	r = r.Intersect(img.Rect)
	if r.Empty() {
		return
	}
	px := [4]uint8{c.R, c.G, c.B, c.A}
	first := img.Pix[img.PixOffset(r.Min.X, r.Min.Y):]
	for i := 0; i < r.Dx(); i++ {
		copy(first[i*4:], px[:])
	}
	n := r.Dx() * 4
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		copy(img.Pix[img.PixOffset(r.Min.X, y):], first[:n])
	}
}

// Layout draws the terminal in an area of gtx.Constraints.Max and handles
// its pointer input. focused is whether keyboard input goes to it.
func (v *termView) Layout(gtx layout.Context, focused bool) layout.Dimensions {
	size := gtx.Constraints.Max
	v.handlePointer(gtx, size)
	if v.scrollAcc != 0 {
		v.flushWheel(gtx) // steps held back until the program answered
	}
	if v.pending != 0 && v.font != nil {
		dt := 1.0 / 60.0
		if !v.scrollFrame.IsZero() {
			if d := gtx.Now.Sub(v.scrollFrame).Seconds(); d > 0 && d < 0.1 {
				dt = d
			}
		}
		v.scrollFrame = gtx.Now
		frac := float32(1 - math.Exp(-18*dt))
		step := v.pending * frac
		if abs32(v.pending) < 0.75 {
			step = v.pending
		}
		v.pending -= step
		v.scrollPixels(step)
		if v.pending != 0 {
			gtx.Execute(op.InvalidateCmd{})
		} else {
			v.scrollFrame = time.Time{}
		}
	} else {
		v.scrollFrame = time.Time{}
	}
	v.update()
	paint.FillShape(gtx.Ops, rgbOf(v.colors.Background), clip.Rect{Max: size}.Op())
	if v.pane == nil || v.font == nil {
		return layout.Dimensions{Size: size}
	}
	defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()

	// The pointer area: text selection cursor over the grid.
	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, &v.tag)
	if !v.modes.mouse {
		pointer.CursorText.Add(gtx.Ops)
	}
	area.Pop()

	cw, ch := v.font.cellW, v.font.cellH
	sub := v.subPx()
	for i := range v.lines {
		line := &v.lines[i]
		if !line.valid || (i == 0 && sub == 0) {
			continue
		}
		st := op.Offset(image.Pt(0, (i-1)*ch+sub)).Push(gtx.Ops)
		cl := clip.Rect{Max: line.op.Size()}.Push(gtx.Ops)
		line.op.Add(gtx.Ops)
		paint.PaintOp{}.Add(gtx.Ops)
		cl.Pop()
		st.Pop()
	}
	v.drawImages(gtx, cw, ch, sub)
	v.drawHits(gtx, cw, ch, sub)
	v.drawLink(gtx, cw, ch, sub)
	if v.preedit.text == "" {
		v.drawCursor(gtx, focused, cw, ch)
	}
	v.drawPreedit(gtx, cw, ch)
	v.drawLinkTarget(gtx, size)
	v.drawScrollbar(gtx, size)
	return layout.Dimensions{Size: size}
}

const cursorBlink = 530 * time.Millisecond

func (v *termView) drawCursor(gtx layout.Context, focused bool, cw, ch int) {
	c := v.cursor
	if !c.ViewportHasValue || !c.Visible || int(c.ViewportY)+1 >= len(v.lines) {
		return
	}
	if focused && c.Blinking && v.blinkOff(gtx) {
		return
	}
	x, y := int(c.ViewportX), int(c.ViewportY)
	if c.WideTail && x > 0 {
		x--
	}
	cell := termCell{span: 1}
	if cells := v.lines[y+1].cells; x < len(cells) {
		cell = cells[x]
	}
	col := v.cursorColor()
	r := image.Rect(x*cw, y*ch, (x+int(cell.span))*cw, (y+1)*ch).Add(image.Pt(0, v.subPx()))
	style := c.VisualStyle
	if !focused {
		style = gh.CursorVisualStyleBlockHollow
	}
	t := max(1, gtx.Dp(1.5))
	switch style {
	case gh.CursorVisualStyleBar:
		paint.FillShape(gtx.Ops, col, clip.Rect{Min: r.Min, Max: image.Pt(r.Min.X+t, r.Max.Y)}.Op())
	case gh.CursorVisualStyleUnderline:
		paint.FillShape(gtx.Ops, col, clip.Rect{Min: image.Pt(r.Min.X, r.Max.Y-t), Max: r.Max}.Op())
	case gh.CursorVisualStyleBlockHollow:
		paint.FillShape(gtx.Ops, col, clip.Stroke{Path: clip.Rect(r).Path(), Width: float32(t)}.Op())
	case gh.CursorVisualStyleBlock:
		v.blockCursor(gtx, r, col, cell)
	}
}

// cursorColor is the colour the program set for the cursor, or the theme's.
func (v *termView) cursorColor() color.NRGBA {
	if v.colors.CursorHasValue {
		return rgbOf(v.colors.Cursor)
	}
	return v.th.Cursor
}

// blinkOff reports whether a blinking cursor is in its hidden half, and asks
// for a frame when it next changes.
func (v *termView) blinkOff(gtx layout.Context) bool {
	phase := gtx.Now.Sub(v.blinkStart) / cursorBlink
	gtx.Execute(op.InvalidateCmd{At: v.blinkStart.Add((phase + 1) * cursorBlink)})
	return phase%2 == 1
}

// blockCursor is a block, with the character under it drawn in the
// background color.
// blockCursor draws the cursor as a block with the character under it in
// the background colour. The image is made again only when what it shows
// changes, so a still cursor costs neither memory nor a texture upload.
func (v *termView) blockCursor(gtx layout.Context, r image.Rectangle, col color.NRGBA, cell termCell) {
	want := cursorKey{size: r.Size(), col: col, bg: rgbOf(v.colors.Background), cell: cell, font: v.font, gen: v.fbGen}
	if v.cursorImg == (paint.ImageOp{}) || want != v.cursorKey {
		img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
		fillRGBA(img, img.Rect, col)
		if g := v.font.glyph(cell.text, cell.style, max(1, int(cell.span))); g != nil {
			stamp(img, g, 0, want.bg)
		}
		v.cursorImg, v.cursorKey = paint.NewImageOp(img), want
		v.cursorImg.Filter = paint.FilterNearest
	}
	defer op.Offset(r.Min).Push(gtx.Ops).Pop()
	defer clip.Rect{Max: r.Size()}.Push(gtx.Ops).Pop()
	v.cursorImg.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
}

// cursorKey is everything the block cursor's image depends on; gen counts
// the fallback fonts loaded, after which a missing glyph may draw.
type cursorKey struct {
	size    image.Point
	col, bg color.NRGBA
	cell    termCell
	font    *termFont
	gen     uint64
}

// The scrollbar is a thin overlay that shows while scrolled back, just after
// scrolling, or with the pointer over it.
func (v *termView) scrollbarRect(gtx layout.Context, size image.Point) (track, thumb image.Rectangle, ok bool) {
	sb := v.scrollbar
	if sb.Total <= sb.Len || sb.Len == 0 {
		return track, thumb, ok
	}
	w := gtx.Dp(6)
	inset := gtx.Dp(3)
	track = image.Rect(size.X-w-inset, inset, size.X-inset, size.Y-inset)
	h := track.Dy()
	th := max(gtx.Dp(28), int(float64(h)*float64(sb.Len)/float64(sb.Total)))
	top := track.Min.Y + int(float64(h-th)*float64(sb.Offset)/float64(sb.Total-sb.Len))
	thumb = image.Rect(track.Min.X, top, track.Max.X, top+th)
	return track, thumb, true
}

// scrollbarAt is the scrollbar's track and thumb, and whether p is on it.
func (v *termView) scrollbarAt(gtx layout.Context, size image.Point, p f32.Point) (track, thumb image.Rectangle, on bool) {
	track, thumb, ok := v.scrollbarRect(gtx, size)
	return track, thumb, ok && p.X >= float32(track.Min.X-gtx.Dp(6))
}

func (v *termView) drawScrollbar(gtx layout.Context, size image.Point) {
	_, thumb, ok := v.scrollbarRect(gtx, size)
	if !ok {
		return
	}
	atBottom := v.scrollbar.Offset+v.scrollbar.Len >= v.scrollbar.Total
	recent := gtx.Now.Sub(v.lastScroll) < 900*time.Millisecond
	_, dragged := v.gesture.(*draggingBar)
	if atBottom && !recent && !v.hoverBar && !dragged {
		return
	}
	if recent {
		gtx.Execute(op.InvalidateCmd{At: v.lastScroll.Add(900 * time.Millisecond)})
	}
	col := v.th.TextDim
	col.A = 110
	if v.hoverBar || dragged {
		col.A = 200
	}
	paint.FillShape(gtx.Ops, col, clip.UniformRRect(thumb, thumb.Dx()/2).Op(gtx.Ops))
}

// cellAt is the grid cell under a pixel position, clamped to the grid.
func (v *termView) cellAt(p f32.Point) image.Point {
	x := int(p.X) / v.font.cellW
	y := int(math.Floor(float64(p.Y-float32(v.subPx())) / float64(v.font.cellH)))
	return image.Pt(min(max(x, 0), max(v.cols-1, 0)), min(max(y, 0), max(v.rows-1, 0)))
}

func (v *termView) toScreen(c image.Point) screenPoint {
	return screenPoint{x: c.X, y: v.scrollbar.Offset + uint64(c.Y)}
}

func mouseMods(m key.Modifiers) uv.KeyMod {
	var mod uv.KeyMod
	if m.Contain(key.ModShift) {
		mod |= uv.ModShift
	}
	if m.Contain(key.ModAlt) {
		mod |= uv.ModAlt
	}
	if m.Contain(key.ModCtrl) {
		mod |= uv.ModCtrl
	}
	return mod
}

func uvButton(b pointer.Buttons) uv.MouseButton {
	switch {
	case b.Contain(pointer.ButtonPrimary):
		return uv.MouseLeft
	case b.Contain(pointer.ButtonSecondary):
		return uv.MouseRight
	case b.Contain(pointer.ButtonTertiary):
		return uv.MouseMiddle
	}
	return uv.MouseNone
}

func (v *termView) handlePointer(gtx layout.Context, size image.Point) {
	if v.pane == nil || v.font == nil {
		return
	}
	if v.ptrFilters == nil {
		v.ptrFilters = []event.Filter{
			pointer.Filter{
				Target:  &v.tag,
				Kinds:   pointer.Press | pointer.Release | pointer.Drag | pointer.Move | pointer.Scroll | pointer.Leave | pointer.Cancel,
				ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20},
			},
			transfer.TargetFilter{Target: &v.tag, Type: mimeText},
		}
	}
	for {
		ev, ok := gtx.Event(v.ptrFilters...)
		if !ok {
			return
		}
		switch ev := ev.(type) { //nolint:exhaustive // the filters above deliver only pointer events and dropped or pasted text
		case transfer.DataEvent:
			r := ev.Open()
			data, err := io.ReadAll(io.LimitReader(r, maxPendingInput+1))
			r.Close()
			if err == nil {
				err = v.pasteBytes(data)
			}
			if err != nil && v.onPasteError != nil {
				v.onPasteError(err)
			}
		case pointer.Event:
			v.pointerEvent(gtx, ev, size)
		}
	}
}

func (v *termView) pointerEvent(gtx layout.Context, ev pointer.Event, size image.Point) {
	cell := v.cellAt(ev.Position)
	switch ev.Kind {
	case pointer.Move, pointer.Leave:
		v.hover(gtx, ev, cell, size)
	case pointer.Scroll:
		v.scroll(gtx, ev, cell)
	case pointer.Press:
		v.press(gtx, ev, size)
	case pointer.Drag:
		v.drag(gtx, ev, size)
	case pointer.Release, pointer.Cancel:
		if p, ok := v.gesture.(*toProgram); ok {
			v.pane.sendMouse(uv.MouseReleaseEvent{X: cell.X, Y: cell.Y, Button: uvButton(p.buttons), Mod: mouseMods(ev.Modifiers)})
		}
		if ev.Kind == pointer.Release {
			v.letGo(gtx)
		}
		v.gesture = nil
	case pointer.Enter:
	}
}

// letGo ends a press that lam kept: a selection is copied, and a click on
// an agent reaches it.
func (v *termView) letGo(gtx layout.Context) {
	switch g := v.gesture.(type) {
	case *selecting:
		v.copySelection(gtx)
	case *clickOrDrag:
		v.clearSelection()
		v.pane.sendMouse(uv.MouseClickEvent{X: g.cell.X, Y: g.cell.Y, Button: uv.MouseLeft, Mod: mouseMods(g.mods)})
		v.pane.sendMouse(uv.MouseReleaseEvent{X: g.cell.X, Y: g.cell.Y, Button: uv.MouseLeft, Mod: mouseMods(g.mods)})
	case *draggingBar, *toProgram, nil:
	}
}

// hover follows the pointer over the view: links, the scrollbar, and a
// program that tracks every motion.
func (v *termView) hover(gtx layout.Context, ev pointer.Event, cell, size image.Point) {
	v.hoverLink(gtx, ev, cell)
	_, _, onBar := v.scrollbarAt(gtx, size, ev.Position)
	if hover := ev.Kind == pointer.Move && onBar; hover != v.hoverBar {
		v.hoverBar = hover
		gtx.Execute(op.InvalidateCmd{})
	}
	if ev.Kind == pointer.Move && v.modes.anyMouse && !ev.Modifiers.Contain(key.ModShift) {
		v.pane.sendMouse(uv.MouseMotionEvent{X: cell.X, Y: cell.Y, Button: uv.MouseNone, Mod: mouseMods(ev.Modifiers)})
	}
}

// press starts what a press does: moving the scrollbar, opening a link,
// reaching the program, or selecting, which copies when the button is let go
// (right and middle click paste).
func (v *termView) press(gtx layout.Context, ev pointer.Event, size image.Point) {
	if v.onPress != nil {
		v.onPress()
	}
	if v.find != nil {
		v.find.typing = false // the bar stays, with its matches
	}
	cell, primary := v.cellAt(ev.Position), ev.Buttons.Contain(pointer.ButtonPrimary)
	if track, thumb, onBar := v.scrollbarAt(gtx, size, ev.Position); onBar && primary {
		v.gesture = &draggingBar{}
		v.dragScrollbar(ev.Position.Y, track, thumb)
		return
	}
	if v.onLink != nil && primary && ev.Modifiers&(key.ModCtrl|key.ModCommand) != 0 {
		if l, ok := v.linkAtCell(cell.X, cell.Y); ok && v.onLink(l.tok) {
			return
		}
	}
	if v.modes.mouse && !ev.Modifiers.Contain(key.ModShift) {
		if primary && v.agentInFront != nil && v.agentInFront() {
			// Agents differ in whether and how a drag copies, and cannot reach
			// this computer's clipboard from every host: lam selects instead.
			v.gesture = &clickOrDrag{cell, ev.Modifiers}
			return
		}
		v.gesture = &toProgram{ev.Buttons}
		v.pane.sendMouse(uv.MouseClickEvent{X: cell.X, Y: cell.Y, Button: uvButton(ev.Buttons), Mod: mouseMods(ev.Modifiers)})
		return
	}
	switch {
	case primary:
		v.gesture = &selecting{}
		v.beginSelection(gtx, cell, ev.Modifiers)
	case ev.Buttons&(pointer.ButtonSecondary|pointer.ButtonTertiary) != 0:
		v.paste(gtx)
	}
}

// drag continues the press in progress. Press, drag and release belong
// together: Shift pressed or released half way does not move them to the
// other side.
func (v *termView) drag(gtx layout.Context, ev pointer.Event, size image.Point) {
	cell := v.cellAt(ev.Position)
	if g, ok := v.gesture.(*clickOrDrag); ok && cell != g.cell {
		v.sel.lastClick = time.Time{} // a drag selects characters, however soon after another
		v.beginSelection(gtx, g.cell, 0)
		v.gesture = &selecting{}
	}
	switch g := v.gesture.(type) {
	case *draggingBar:
		track, thumb, _ := v.scrollbarAt(gtx, size, ev.Position)
		v.dragScrollbar(ev.Position.Y, track, thumb)
	case *toProgram:
		if v.modes.buttonMouse || v.modes.anyMouse {
			v.pane.sendMouse(uv.MouseMotionEvent{X: cell.X, Y: cell.Y, Button: uvButton(g.buttons), Mod: mouseMods(ev.Modifiers)})
		}
	case *selecting:
		// Past the top or bottom edge the view scrolls along.
		switch {
		case ev.Position.Y < 0:
			v.scrollLines(-1)
		case ev.Position.Y > float32(size.Y):
			v.scrollLines(1)
		}
		v.extendSelection(cell)
		gtx.Execute(op.InvalidateCmd{})
	case *clickOrDrag, nil:
	}
}

func (v *termView) dragScrollbar(y float32, track, thumb image.Rectangle) {
	sb := v.scrollbar
	span := float64(track.Dy() - thumb.Dy())
	if span <= 0 {
		return
	}
	frac := (float64(y) - float64(track.Min.Y) - float64(thumb.Dy())/2) / span
	row := uint(math.Round(math.Min(1, math.Max(0, frac)) * float64(sb.Total-sb.Len)))
	v.withTerminal(func(t *gh.Terminal) { t.ScrollViewportRow(row) })
	v.sub, v.pending = 0, 0 // the thumb decides where the view is, not a glide
	v.lastScroll = time.Now()
}

// scroll handles a wheel or trackpad scroll: the program gets it when it
// tracks the mouse, a full-screen program without mouse support gets arrow
// keys (alternate scroll), and otherwise the view moves through scrollback.
// waylandScroll: Gio gives Wayland's scroll distances in the compositor's
// logical pixels, everything else in the window's pixels (macOS scales them
// itself). On a HiDPI screen, a MacBook's under Omarchy, scrolling moved a
// fraction of the way the fingers did.
var waylandScroll = runtime.GOOS == "linux" && os.Getenv("WAYLAND_DISPLAY") != ""

func (v *termView) scroll(gtx layout.Context, ev pointer.Event, cell image.Point) {
	if waylandScroll && gtx.Metric.PxPerDp > 1 {
		ev.Scroll = ev.Scroll.Mul(gtx.Metric.PxPerDp)
	}
	shift := ev.Modifiers.Contain(key.ModShift)
	toProgram := v.modes.mouse && !shift
	altScroll := v.modes.altScreen && v.modes.altScroll && !shift
	if !toProgram && !altScroll {
		dy := ev.Scroll.Y
		if v.scrollSpeed > 0 {
			dy *= v.scrollSpeed
		}
		if v.noSmooth {
			v.pending, v.scrollFrame = 0, time.Time{}
			v.scrollPixels(dy)
		} else {
			// Scrollback moves by pixels, animated, so wheel steps glide too.
			v.pending += dy
		}
		v.lastScroll = time.Now()
		return
	}
	// What has not been sent yet is kept to a few steps: a touchpad's
	// glide must not queue a long run of redraws on a slow link.
	limit := float32(maxWheelSteps * v.font.cellH)
	v.scrollAcc = min(max(v.scrollAcc+ev.Scroll.Y, -limit), limit)
	v.wheel.cell, v.wheel.mods, v.wheel.toProgram = cell, ev.Modifiers, toProgram
	v.flushWheel(gtx)
}

// maxWheelSteps is the most wheel steps sent to a program at once, and the
// most kept back while it redraws: each step redraws its whole screen.
const maxWheelSteps = 3

// wheelAnswerWait is how long the wheel waits for the program to answer the
// steps sent before it sends more anyway.
const wheelAnswerWait = 250 * time.Millisecond

// wheelSettle is how long output must have stopped for a redraw to count as
// done: a working agent also redraws its spinner, which is no answer.
const wheelSettle = 20 * time.Millisecond

type wheelState struct {
	cell      image.Point
	mods      key.Modifiers
	toProgram bool      // as mouse reports; otherwise as arrow keys
	sent      time.Time // when steps were last sent; zero once answered
	outputs   uint64    // the pane's output count then
}

// flushWheel sends the wheel steps gathered to the program (a full-screen
// one scrolls itself), once it answered the steps sent before: each step
// redraws its screen, and over a slow link steps sent at the rate a
// touchpad makes them pile up into seconds of lag.
func (v *termView) flushWheel(gtx layout.Context) {
	if v.pane == nil || v.font == nil {
		return
	}
	lines := int(v.scrollAcc / float32(v.font.cellH))
	if lines == 0 {
		return
	}
	outputs := v.pane.outputs.Load()
	if !v.wheel.sent.IsZero() && gtx.Now.Before(v.wheel.sent.Add(wheelAnswerWait)) {
		last := time.Unix(0, v.pane.lastOutput.Load())
		if outputs == v.wheel.outputs || gtx.Now.Sub(last) < wheelSettle {
			gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(wheelSettle / 2)})
			return
		}
	}
	steps := min(abs(lines), maxWheelSteps)
	signedSteps := steps
	if lines < 0 {
		signedSteps = -steps
	}
	v.scrollAcc -= float32(signedSteps * v.font.cellH)
	v.wheel.sent, v.wheel.outputs = gtx.Now, outputs
	if v.wheel.toProgram {
		button := uv.MouseWheelDown
		if lines < 0 {
			button = uv.MouseWheelUp
		}
		for range steps {
			v.pane.sendMouse(uv.MouseClickEvent{X: v.wheel.cell.X, Y: v.wheel.cell.Y, Button: button, Mod: mouseMods(v.wheel.mods)})
		}
		return
	}
	seq := "\x1b[B" // alternate scroll: arrow keys
	if lines < 0 {
		seq = "\x1b[A"
	}
	if v.modes.cursorK {
		seq = "\x1bO" + seq[2:]
	}
	v.sendInput([]byte(strings.Repeat(seq, steps)))
}

// withTerminal runs f on the pane's terminal; with no pane attached (a session
// that failed to attach, no sessions yet) the keys that scroll do nothing.
func (v *termView) withTerminal(f func(*gh.Terminal)) {
	if v.pane != nil {
		v.pane.em.withTerminal(f)
	}
}

func (v *termView) scrollLines(n int) {
	v.sub, v.pending = 0, 0
	v.withTerminal(func(t *gh.Terminal) {
		t.ScrollViewportDelta(n)
		v.scrollbar, _ = t.Scrollbar()
	})
	v.lastScroll = time.Now()
}

func (v *termView) subPx() int { return int(math.Round(float64(v.sub))) }

func abs32(f float32) float32 {
	if f < 0 {
		return -f
	}
	return f
}

// scrollPixels moves the view by d pixels (positive towards the newest
// output). The position in pixels is the viewport's top row times the row
// height, minus how much of the row above shows.
func (v *termView) scrollPixels(d float32) {
	ch := float32(v.font.cellH)
	v.withTerminal(func(t *gh.Terminal) {
		sb, err := t.Scrollbar()
		if err != nil || sb.Total <= sb.Len {
			v.sub, v.pending = 0, 0
			return
		}
		limit := float32(sb.Total-sb.Len) * ch
		pos := float32(sb.Offset)*ch - v.sub + d
		pos = min(max(pos, 0), limit)
		row := float32(math.Ceil(float64(pos / ch)))
		v.sub = row*ch - pos
		if uint64(row) != sb.Offset {
			t.ScrollViewportRow(uint(row))
		}
		if v.sub < 0.01 {
			v.sub = 0
		}
		if v.sub == 0 && d > 0 && uint64(row)+sb.Len >= sb.Total {
			v.pending = 0 // reached the bottom
		}
	})
}

// scrollPage moves the view a screen up (-1) or down (1), keeping a line.
func (v *termView) scrollPage(dir int) { v.scrollLines(dir * max(1, v.rows-1)) }

func (v *termView) scrollToBottom() {
	v.sub, v.pending = 0, 0
	if v.scrollbar.Offset+v.scrollbar.Len < v.scrollbar.Total {
		v.withTerminal(func(t *gh.Terminal) { t.ScrollViewportBottom() })
	}
}

func (v *termView) scrollToTop() {
	v.sub, v.pending = 0, 0
	v.withTerminal(func(t *gh.Terminal) { t.ScrollViewportTop() })
	v.lastScroll = time.Now()
}

const multiClick = 400 * time.Millisecond

func (v *termView) beginSelection(gtx layout.Context, cell image.Point, mods key.Modifiers) {
	now := gtx.Now
	if now.Sub(v.sel.lastClick) < multiClick && cell == v.sel.lastCell {
		v.sel.clicks = v.sel.clicks%3 + 1
	} else {
		v.sel.clicks = 1
	}
	v.sel.lastClick, v.sel.lastCell = now, cell
	p := v.toScreen(cell)
	if mods.Contain(key.ModShift) && v.sel.active {
		v.extendSelection(cell)
		return
	}
	v.clearSelection()
	v.sel.anchor, v.sel.head, v.sel.unit = p, p, selUnit(v.sel.clicks)
	if v.sel.unit != selChars {
		v.sel.active = true
		v.applySelection()
	}
}

func (v *termView) extendSelection(cell image.Point) {
	p := v.toScreen(cell)
	if p == v.sel.head && v.sel.active {
		return
	}
	if !v.sel.active && v.sel.unit == selChars && p == v.sel.anchor {
		return // a click that moved a pixel is still a click
	}
	v.sel.head = p
	v.sel.active = true
	v.applySelection()
}

func before(a, b screenPoint) bool { return a.y < b.y || (a.y == b.y && a.x < b.x) }

// applySelection gives libghostty the selection between anchor and head,
// widened to whole words or lines for double and triple clicks.
func (v *termView) applySelection() {
	a, b := v.sel.anchor, v.sel.head
	if before(b, a) {
		a, b = b, a
	}
	unit := v.sel.unit
	v.withTerminal(func(t *gh.Terminal) {
		ra, rb := screenRef(t, a), screenRef(t, b)
		if ra == nil || rb == nil {
			return
		}
		_ = t.SetSelection(widenSelection(t, ra, rb, unit))
	})
}

func screenRef(t *gh.Terminal, p screenPoint) *gh.GridRef {
	r, err := t.GridRef(gh.Point{Tag: gh.PointTagScreen, X: uint16(p.x), Y: uint32(p.y)})
	if err != nil {
		return nil
	}
	return r
}

// widenSelection is the selection from ra to rb, widened to whole words or
// lines.
func widenSelection(t *gh.Terminal, ra, rb *gh.GridRef, unit selUnit) *gh.Selection {
	sel := &gh.Selection{Start: *ra, End: *rb}
	switch unit {
	case selChars:
	case selWords:
		if wa, err := t.SelectWord(gh.SelectWordOptions{Ref: ra}); err == nil && wa != nil {
			sel.Start = wa.Start
		}
		if wb, err := t.SelectWord(gh.SelectWordOptions{Ref: rb}); err == nil && wb != nil {
			sel.End = wb.End
		}
	case selLines:
		if la, err := t.SelectLine(gh.SelectLineOptions{Ref: ra}); err == nil && la != nil {
			sel.Start = la.Start
		}
		if lb, err := t.SelectLine(gh.SelectLineOptions{Ref: rb}); err == nil && lb != nil {
			sel.End = lb.End
		}
	}
	return sel
}

func (v *termView) clearSelection() {
	if v.sel.active && v.pane != nil {
		v.withTerminal(func(t *gh.Terminal) { _ = t.SetSelection(nil) })
	}
	v.sel.active = false
}

func (v *termView) selectionText() string {
	if !v.sel.active || v.pane == nil {
		return ""
	}
	var text string
	v.withTerminal(func(t *gh.Terminal) {
		text, _ = t.SelectionFormatString(gh.WithSelectionTrim(true), gh.WithSelectionUnwrap(true))
	})
	return text
}

// copySelection copies what is selected; blank space alone is not worth
// what the clipboard holds.
func (v *termView) copySelection(gtx layout.Context) {
	text := v.selectionText()
	if strings.TrimSpace(text) == "" {
		return
	}
	if v.writeClipboard != nil && v.writeClipboard(text) {
		return
	}
	gtx.Execute(clipboard.WriteCmd{Type: mimeText, Data: io.NopCloser(strings.NewReader(text))})
	// The write is carried out with the next frame, and an idle window draws
	// none: the text then reached the clipboard only after something else
	// (a paste, typically) woke the window.
	gtx.Execute(op.InvalidateCmd{})
	if guiMac {
		go copyToSystemClipboard(text) // pbcopy as well, should the toolkit's write not land
	}
}

// paste asks for the clipboard; the text arrives as a transfer.DataEvent.
func (v *termView) paste(gtx layout.Context) {
	if v.readClipboard != nil && v.readClipboard(func(data []byte) {
		if err := v.pasteBytes(data); err != nil && v.onPasteError != nil {
			v.onPasteError(err)
		}
	}) {
		return
	}
	gtx.Execute(clipboard.ReadCmd{Tag: &v.tag})
}

func (v *termView) pasteBytes(data []byte) error {
	if v.pane == nil || len(data) == 0 {
		return nil
	}
	if len(data) > maxPendingInput {
		return errors.New("clipboard text exceeds the 64 MiB input limit")
	}
	// PasteEncode turns newlines into carriage returns and, in bracketed
	// paste mode, wraps the text and strips anything that would end the
	// bracket early.
	out, err := gh.PasteEncode(data, v.modes.bracketed)
	if err != nil {
		return err
	}
	if len(out) > maxPendingInput {
		return errors.New("encoded paste exceeds the 64 MiB input limit")
	}
	if err := v.pane.queueFrame(framePasteStart, out); err != nil {
		return err
	}
	v.clearSelection()
	v.scrollToBottom()
	return nil
}

// windowFocus tells a program that asked (mode 1004) about focus changes.
func (v *termView) windowFocus(focused bool) {
	if v.pane == nil || !v.modes.focus {
		return
	}
	seq := "\x1b[O"
	if focused {
		seq = "\x1b[I"
	}
	_ = v.pane.writeInput([]byte(seq))
}

// typed is called for keyboard input that reaches the program: the view
// returns to the bottom, the selection goes, and the cursor shows at once.
func (v *termView) typed() {
	v.clearSelection()
	v.scrollToBottom()
	v.blinkStart = time.Now()
}

// hoverLink notes the link under the pointer.
func (v *termView) hoverLink(gtx layout.Context, ev pointer.Event, cell image.Point) {
	var shown *shownLink
	if _, selecting := v.gesture.(*selecting); ev.Kind == pointer.Move && !selecting {
		if l, ok := v.linkAtCell(cell.X, cell.Y); ok {
			shown = &shownLink{l, cell.Y}
		}
	}
	if (shown == nil) != (v.link == nil) || shown != nil && *shown != *v.link {
		v.link = shown
		gtx.Execute(op.InvalidateCmd{})
	}
}

// drawLink underlines the link under the pointer, and shows the hand while
// Ctrl (or Cmd) is down, which is what a click needs to open it.
func (v *termView) drawLink(gtx layout.Context, cw, ch, sub int) {
	l := v.link
	if l == nil {
		return
	}
	r := image.Rect(l.lo*cw, l.row*ch+sub, (l.hi+1)*cw, (l.row+1)*ch+sub)
	paint.FillShape(gtx.Ops, v.th.Accent, clip.Rect(image.Rect(r.Min.X, r.Max.Y-max(1, gtx.Dp(1)), r.Max.X, r.Max.Y)).Op())
	if v.linkKey != nil && v.linkKey() {
		area := clip.Rect(r).Push(gtx.Ops)
		pointer.CursorPointer.Add(gtx.Ops)
		area.Pop()
	}
}

// drawLinkTarget says where the link under the pointer goes, in the pane's
// corner, when its text need not say so.
func (v *termView) drawLinkTarget(gtx layout.Context, size image.Point) {
	if l := v.link; l != nil && l.named && v.showTarget != nil {
		v.showTarget(gtx, size, l.tok, l.row >= v.rows-2)
	}
}
