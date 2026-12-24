//go:build gui

package app

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/gpu/headless"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	gh "go.mitchellh.com/libghostty"
)

func TestGUILargeBracketedPaste(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	if err := peer.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	stream := newAttachment(nil, "paste", client, 80, 24)
	pane, err := startStreamPane("paste", stream, 80, 24, newDirtyFlag())
	if err != nil {
		t.Fatal(err)
	}
	defer pane.close()

	body := bytes.Repeat([]byte("x"), maxFramePayload+1)
	view := termView{pane: pane, modes: termModes{bracketed: true}}
	if err := view.pasteBytes(body); err != nil {
		t.Fatal(err)
	}
	const nextInput = "after paste"
	if err := pane.writeInput([]byte(nextInput)); err != nil {
		t.Fatal(err)
	}

	const start, end = "\x1b[200~", "\x1b[201~"
	want := io.MultiReader(strings.NewReader(start), bytes.NewReader(body), strings.NewReader(end))
	remaining := len(start) + len(body) + len(end)
	typ, payload, err := readFrame(peer)
	if err != nil || typ != framePasteStart || len(payload) != 4 || int(binary.BigEndian.Uint32(payload)) != remaining {
		t.Fatalf("paste start got type %v, payload %v, error %v", typ, payload, err)
	}
	var expected [inputChunkSize]byte
	for remaining > 0 {
		typ, payload, err := readFrame(peer)
		if err != nil {
			t.Fatal(err)
		}
		if typ != framePasteChunk || len(payload) == 0 || len(payload) > len(expected) || len(payload) > remaining {
			t.Fatalf("unexpected frame type %v and size %d with %d paste bytes remaining", typ, len(payload), remaining)
		}
		part := expected[:len(payload)]
		if _, err := io.ReadFull(want, part); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(payload, part) {
			t.Fatalf("paste differed with %d bytes remaining", remaining)
		}
		remaining -= len(payload)
	}
	typ, payload, err = readFrame(peer)
	if err != nil || typ != frameInput || string(payload) != nextInput {
		t.Fatalf("input after paste got type %v, payload %q, error %v", typ, payload, err)
	}
}

func TestGUIMultipartPasteInterruptedOnReconnect(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	replacement, next := net.Pipe()
	defer next.Close()
	for _, conn := range []net.Conn{peer, next} {
		if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	c := &lamClient{dial: func(time.Duration) (net.Conn, error) { return replacement, nil }}
	stream := newAttachment(c, "paste", client, 80, 24)
	pane, err := startStreamPane("paste", stream, 80, 24, newDirtyFlag())
	if err != nil {
		t.Fatal(err)
	}
	defer pane.close()

	view := termView{pane: pane, modes: termModes{bracketed: true}}
	if err := view.pasteBytes(bytes.Repeat([]byte("x"), maxFramePayload+1)); err != nil {
		t.Fatal(err)
	}
	if typ, _, err := readFrame(peer); err != nil || typ != framePasteStart {
		t.Fatalf("paste start got frame type %v, error %v", typ, err)
	}
	if typ, _, err := readFrame(peer); err != nil || typ != framePasteChunk {
		t.Fatalf("first paste chunk got frame type %v, error %v", typ, err)
	}
	peer.Close()

	if typ, _, err := readFrame(next); err != nil || byte(typ) != byte(reqAttach) {
		t.Fatalf("reattach got request type %v, error %v", typ, err)
	}
	if err := writeFrame(next, answerOK, nil); err != nil {
		t.Fatal(err)
	}
	const typed = "after interruption"
	if err := pane.writeInput([]byte(typed)); err != nil {
		t.Fatal(err)
	}
	typ, payload, err := readFrame(next)
	if err != nil || typ != frameInput || string(payload) != typed {
		t.Fatalf("replacement got frame type %v, size %d, error %v", typ, len(payload), err)
	}
	if !pane.pasteInterrupted.Load() {
		t.Fatal("pane did not report the interrupted paste")
	}
}

func TestGUIRefreshDiscardsOlderResponses(t *testing.T) {
	g := &guiApp{
		statusSince: map[sessionRef]time.Time{}, lastStatus: map[sessionRef]string{},
		finishes: newFinishWatcher(), mute: true,
	}
	live := []sessionInfo{{Name: "current", Host: "remote"}}
	if !g.commitSessionRefresh(2, 0, sessionListing{remote: live, remoteAsked: true}) {
		t.Fatal("new response did not update the list")
	}
	old := []sessionInfo{{Name: "stopped", Host: "remote"}}
	if g.commitSessionRefresh(1, 0, sessionListing{remote: old, remoteAsked: true}) {
		t.Fatal("old response changed the list")
	}
	g.commitSessionRefresh(3, 0, sessionListing{})
	if len(g.sessions) != 1 || g.sessions[0].Name != "current" {
		t.Fatalf("remote fallback used stale data: %v", g.sessions)
	}
}

func TestGUIHiddenPaneReleasesRowsAndRedraws(t *testing.T) {
	e := testPane(t, 200, 60)
	g := newTestApp(t, e)
	ref, gp := g.selected, g.focusedPane()
	v := gp.view
	defer v.detach()
	var ops op.Ops
	var router input.Router
	gtx := layout.Context{
		Ops: &ops, Source: router.Source(), Now: time.Now(),
		Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	frame := func() {
		ops.Reset()
		g.layoutPanes(gtx, image.Rect(0, 0, 1800, 1140))
		router.Frame(&ops)
	}
	frame()
	if len(v.lines) < 2 || !v.lines[1].valid {
		t.Fatal("the pane did not draw its rows")
	}
	// Exercise the second row set retained by scroll reuse as well.
	v.prepareRowReuse()
	frame()
	if len(v.prevLines) == 0 {
		t.Fatal("the pane did not keep its previous rows")
	}
	g.selected = sessionRef{}
	gtx.Now = gtx.Now.Add(10 * time.Minute) // a long idle period while visible
	frame()
	if g.pane(ref) != gp || len(v.prevLines) == 0 {
		t.Fatal("the just-hidden pane lost its attachment or row cache")
	}
	if at, ok := router.WakeupTime(); !ok || !at.Equal(gtx.Now.Add(hiddenRowCacheKeep)) {
		t.Fatalf("row eviction wakeup = %v, %v", at, ok)
	}
	gtx.Now = gtx.Now.Add(hiddenRowCacheKeep)
	frame()
	if g.pane(ref) != gp || v.lines != nil || v.prevLines != nil || !v.full {
		t.Fatal("the hidden pane retained rows or lost its attachment")
	}
	e.em.Write([]byte("\x1b[Hupdated"))
	g.selected = ref
	frame()
	if g.pane(ref) != gp || len(v.lines) < 2 || !v.lines[1].valid || v.lines[1].cells[0].text != "u" {
		t.Fatal("the pane did not redraw from its existing terminal")
	}
}

func TestGUIContrastCacheSharesEntriesAndEvictsOneAtATime(t *testing.T) {
	g := newGUIState()
	a := newTermView(&g.th, g.fb, &g.contrast)
	b := newTermView(&g.th, g.fb, &g.contrast)
	bg := color.NRGBA{A: 255}
	for i := 0; i <= contrastCacheLimit; i++ {
		fg := color.NRGBA{R: uint8(i), G: uint8(i >> 8), A: 255}
		a.contrast.legible(fg, bg, 3)
	}
	hot := color.NRGBA{R: 1, A: 255}
	want, ok := g.contrast.colors[contrastKey{hot, bg, 3}]
	if len(g.contrast.colors) != contrastCacheLimit || !ok {
		t.Fatal("adding a color at capacity evicted more than one entry")
	}
	next := g.contrast.next
	if got := b.contrast.legible(hot, bg, 3); got != want || g.contrast.next != next {
		t.Fatal("the other view missed a shared contrast result")
	}
}

func testPane(t testing.TB, cols, rows int) *embedded {
	t.Helper()
	e, stop, err := newEmbedded("t", cols, rows, newDirtyFlag(), func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return e
}

func newTestApp(_ testing.TB, e *embedded) *guiApp {
	g := newGUIState()
	g.settings = defaultSettings()
	g.settings.GUIFontSize = defaultGUIFontSize
	// Folds other tests saved to the shared settings file do not carry over.
	g.foldedHosts = map[string]bool{}
	g.sessions = []sessionInfo{
		{Name: "claude-api", CWD: "/home/user/src/api", Command: "claude", Activity: agentWorking},
		{Name: "codex-api", CWD: "/home/user/src/api", Command: "codex", Activity: agentIdle, Unread: true},
		{Name: "claude-lam", CWD: "/home/user/src/lam", Command: "claude", Activity: agentWorking},
		{Name: "shell-lam", CWD: "/home/user/src/lam", Activity: agentIdle},
		{Name: "opencode-notes", CWD: "/tmp/notes", Command: "opencode", Activity: agentIdle},
	}
	now := time.Now()
	for name, ago := range map[sessionRef]time.Duration{localRef("claude-api"): 4 * time.Minute, localRef("codex-api"): 12 * time.Minute, localRef("claude-lam"): 30 * time.Second, localRef("shell-lam"): 2 * time.Hour, localRef("opencode-notes"): 26 * time.Hour} {
		g.statusSince[name] = now.Add(-ago)
	}
	g.listed, g.selected = true, localRef("claude-lam")
	e.name = "claude-lam"
	e.identity = sessionIdentity(g.sessions[2])
	g.adoptPane(localRef("claude-lam"), e)
	return g
}

// renderGUI lays out and draws one frame of the whole window.
func renderGUI(t *testing.T, g *guiApp, w, h int, scale float32) {
	win, err := headless.NewWindow(w, h)
	if err != nil {
		t.Skipf("no headless GPU: %v", err)
	}
	defer win.Release()
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Constraints: layout.Exact(image.Pt(w, h)), Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale}}
	for range 2 { // the first frame sizes the grid, the second draws it
		ops.Reset()
		g.layout(gtx)
	}
	if err := win.Frame(&ops); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if err := win.Screenshot(img); err != nil {
		t.Fatal(err)
	}
}

func TestEncodeKey(t *testing.T) {
	term, err := gh.NewTerminal(gh.WithSize(80, 24))
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	enc, _ := gh.NewKeyEncoder()
	defer enc.Close()
	ev, _ := gh.NewKeyEvent()
	defer ev.Close()
	cases := []struct {
		name key.Name
		mods key.Modifiers
		want string
	}{
		{key.NameReturn, 0, "\r"},
		{key.NameDeleteBackward, 0, "\x7f"},
		{key.NameTab, 0, "\t"},
		{key.NameTab, key.ModShift, "\x1b[Z"},
		{key.NameEscape, 0, "\x1b"},
		{key.NameUpArrow, 0, "\x1b[A"},
		{key.NameLeftArrow, key.ModCtrl, "\x1b[1;5D"},
		{key.NameDeleteForward, 0, "\x1b[3~"},
		{key.NamePageDown, 0, "\x1b[6~"},
		{"C", key.ModCtrl, "\x03"},
		{"D", key.ModCtrl, "\x04"},
		{"[", key.ModCtrl, "\x1b"},
		{key.NameSpace, key.ModCtrl, "\x00"},
		{"B", key.ModAlt, "\x1bb"},
		{"F1", 0, "\x1bOP"},
		{"F5", 0, "\x1b[15~"},
		{"A", key.ModCtrl | key.ModShift, "\x01"},
		{"I", key.ModCtrl, "\t"},
		{"[", key.ModCtrl | key.ModAlt, "\x1b\x1b"},
		{"é", key.ModAlt, "\x1bé"},
	}
	for _, c := range cases {
		got, ok := encodeKey(enc, ev, term, c.name, c.mods)
		if !ok || string(got) != c.want {
			t.Errorf("encodeKey(%q,%v) = %q,%v; want %q", c.name, c.mods, got, ok, c.want)
		}
	}
	// Application cursor mode (DECCKM) switches the arrows to SS3.
	term.VTWrite([]byte("\x1b[?1h"))
	if got, _ := encodeKey(enc, ev, term, key.NameUpArrow, 0); string(got) != "\x1bOA" {
		t.Errorf("up arrow in application cursor mode = %q", got)
	}
}

// TestScrollbackAndSelection scrolls the view into scrollback and selects a
// word there, as the pointer would.
func TestScrollbackAndSelection(t *testing.T) {
	e := testPane(t, 40, 5)
	g := newTestApp(t, e)
	g.focusedPane().view.setFont(newTermFont(14, g.fb))
	for i := range 30 {
		e.em.Write([]byte(fmt.Sprintf("line-%02d alpha beta\r\n", i)))
	}
	v := g.focusedPane().view
	v.update()
	if v.scrollbar.Total <= v.scrollbar.Len {
		t.Fatalf("no scrollback: %+v", v.scrollbar)
	}
	v.scrollLines(-10)
	v.update()
	first := ""
	for _, c := range v.lines[1].cells[:7] {
		first += c.text
	}
	if !strings.HasPrefix(first, "line-1") {
		t.Fatalf("top row after scrolling back = %q", first)
	}
	// Double click on the first word of the top row selects it.
	v.sel = termSelection{}
	v.sel.anchor = v.toScreen(image.Pt(2, 0))
	v.sel.head = v.sel.anchor
	v.sel.unit, v.sel.active = selWords, true
	v.applySelection()
	if got := v.selectionText(); got != first {
		t.Fatalf("selected %q, want %q", got, first)
	}
	v.update()
	cells := v.lines[1].cells
	if cells[0].bg != v.th.Selection || cells[len(first)-1].bg != v.th.Selection || cells[len(first)].bg == v.th.Selection {
		t.Error("the row selection did not highlight the inclusive cell range")
	}
	v.typed()
	v.update()
	if v.scrollbar.Offset+v.scrollbar.Len != v.scrollbar.Total || v.sel.active {
		t.Errorf("typing did not return to the bottom and clear the selection: %+v", v.scrollbar)
	}
}

func TestTerminalWideAndCombiningCells(t *testing.T) {
	e := testPane(t, 12, 3)
	g := newTestApp(t, e)
	v := g.focusedPane().view
	f := newTermFont(14, g.fb)
	defer f.close()
	defer v.detach()
	v.setFont(f)
	e.em.Write([]byte("界語e\u0301x"))
	v.update()
	cells := v.lines[1].cells
	if cells[0].text != "界" || cells[0].span != 2 || !cells[1].skip ||
		cells[2].text != "語" || cells[2].span != 2 || !cells[3].skip ||
		cells[4].text != "e\u0301" || cells[4].span != 1 || cells[5].text != "x" {
		t.Fatalf("unexpected cells for wide and combining glyphs: %+v", cells[:6])
	}
}

func TestTightGlyphMaskPreservesOverhang(t *testing.T) {
	mask := image.NewAlpha(image.Rect(0, 0, 10, 8))
	mask.SetAlpha(1, 2, color.Alpha{A: 120})
	mask.SetAlpha(6, 5, color.Alpha{A: 255})
	ink := alphaBounds(mask)
	if ink != image.Rect(1, 2, 7, 6) {
		t.Fatalf("ink bounds = %v", ink)
	}
	offset := image.Pt(-3, 0)
	base, tight := image.NewRGBA(image.Rect(0, 0, 12, 8)), image.NewRGBA(image.Rect(0, 0, 12, 8))
	bg, fg := color.NRGBA{B: 75, A: 255}, color.NRGBA{R: 125, G: 50, A: 255}
	for _, origin := range []int{0, 3} {
		fillRGBA(base, base.Rect, bg)
		fillRGBA(tight, tight.Rect, bg)
		stamp(base, &glyphMask{mask: mask, off: offset}, origin, fg)
		stamp(tight, &glyphMask{mask: mask.SubImage(ink).(*image.Alpha), off: offset}, origin, fg)
		if !bytes.Equal(base.Pix, tight.Pix) {
			t.Fatalf("cropping moved or clipped ink at x=%d", origin)
		}
	}
}

func TestMergedRowBackgroundMatchesCellFills(t *testing.T) {
	base, merged := image.NewRGBA(image.Rect(0, 0, 32, 3)), image.NewRGBA(image.Rect(0, 0, 32, 3))
	bg := color.NRGBA{A: 255}
	red, blue := color.NRGBA{R: 180, A: 255}, color.NRGBA{B: 180, A: 255}
	cells := []termCell{
		{bg: red, span: 2},
		{bg: bg, skip: true},
		{bg: red, span: 1},
		{bg: bg, span: 1},
		{bg: red, span: 1},
		{bg: blue, span: 1},
		{bg: blue, span: 1},
		{bg: bg, span: 1},
	}
	fillRGBA(base, base.Rect, bg)
	const cellW = 4
	for x, c := range cells {
		if c.bg != bg && !c.skip {
			fillRGBA(base, image.Rect(x*cellW, 0, (x+int(c.span))*cellW, 3), c.bg)
		}
	}
	fillRowBackground(merged, cells, cellW, bg)
	if !bytes.Equal(base.Pix, merged.Pix) {
		t.Fatal("merged backgrounds changed the rendered pixels")
	}
}

func TestBoxGlyphsCoverTheirCell(t *testing.T) {
	// Lines must reach the cell edges so that they join across cells.
	for _, r := range []rune{0x2500, 0x2502, 0x253c, 0x2550, 0x2551, 0x256c, 0x2501, 0x254b} {
		m := boxGlyph(r, 9, 19, 1)
		if m == nil {
			t.Fatalf("%U not drawn", r)
		}
		arms := boxArmsOf(r)
		edge := func(x, y int) bool { return m.AlphaAt(x, y).A > 0 }
		rowHas := func(y int) bool {
			for x := range 9 {
				if edge(x, y) {
					return true
				}
			}
			return false
		}
		colHas := func(x int) bool {
			for y := range 19 {
				if edge(x, y) {
					return true
				}
			}
			return false
		}
		if (arms[0] > 0) != rowHas(0) || (arms[2] > 0) != rowHas(18) || (arms[3] > 0) != colHas(0) || (arms[1] > 0) != colHas(8) {
			t.Errorf("%U arms %v do not match the edges it reaches", r, arms)
		}
	}
}

// TestGUIAttachLive attaches to a throwaway session (isolated socket dir),
// types into it, and resizes it.
func TestGUIAttachLive(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	if err := b.Create("gui-cat", t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "gui-cat")
	dirty := newDirtyFlag()
	p, err := startEmbedded(localClient, "gui-cat", 60, 20, dirty)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if err := p.writeInput([]byte("hello-gui\r")); err != nil {
		t.Fatal(err)
	}
	read := func(y int) string {
		p.terminalMu.RLock()
		defer p.terminalMu.RUnlock()
		var sb strings.Builder
		for x := 0; x < p.em.Width(); x++ {
			sb.WriteString(cellText(p.em, x, y))
		}
		return sb.String()
	}
	ok := false
	for i := 0; i < 250 && !ok; i++ {
		ok = strings.Contains(read(0), "hello-gui")
		if !ok {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !ok {
		t.Fatalf("typed text never echoed; row0 = %q", read(0))
	}
	if !dirty.Load() {
		t.Error("dirty flag not set by output")
	}
	p.resize(90, 30)
	if w := p.em.Width(); w != 90 {
		t.Errorf("emulator width = %d, want 90", w)
	}
}

// guiDriver runs frames of the whole window through Gio's input router, so
// tests deliver the same events a real window does.
type guiDriver struct {
	t      *testing.T
	g      *guiApp
	router input.Router
	ops    op.Ops
}

func (d *guiDriver) frame() {
	d.ops.Reset()
	gtx := layout.Context{
		Ops: &d.ops, Now: time.Now(), Source: d.router.Source(),
		Constraints: layout.Exact(image.Pt(1100, 700)), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	d.g.layout(gtx)
	d.router.Frame(&d.ops)
	// Panes attach aside; a window would draw again once they did.
	if d.attaching() {
		for deadline := time.Now().Add(5 * time.Second); d.attaching() && time.Now().Before(deadline); {
			time.Sleep(2 * time.Millisecond)
			d.g.uiMu.Lock()
			queued := len(d.g.uiTasks) > 0
			d.g.uiMu.Unlock()
			if queued {
				d.g.runUITasks()
			}
		}
		d.frame()
	}
}

func (d *guiDriver) attaching() bool {
	for _, st := range d.g.panes {
		if _, ok := st.(*paneAttaching); ok {
			return true
		}
	}
	return false
}

// TestGUITypingReachesTheSession types into a throwaway session (isolated
// socket directory) the way a window delivers keys: text as EditEvents,
// Enter as a key press.
func TestGUITypingReachesTheSession(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	b := localClient
	if err := b.Create("gui-cat", t.TempDir(), "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "gui-cat")
	g := newGUIState()
	g.settings = defaultSettings()
	g.settings.GUIFontSize = defaultGUIFontSize
	g.applySessions(listSessionsWithError())
	g.selected = localRef("gui-cat")
	g.windowFocused = true
	d := &guiDriver{t: t, g: g}
	defer g.shutdown()
	d.frame()
	d.frame()
	if g.focusedPane().p == nil {
		t.Fatalf("session not attached: %v", g.toasts)
	}
	d.router.Queue(key.EditEvent{Text: "hello-gui"})
	d.router.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	d.frame()
	screen := func() string {
		var sb strings.Builder
		for y := 0; y < g.focusedPane().p.em.Height(); y++ {
			for x := 0; x < g.focusedPane().p.em.Width(); x++ {
				sb.WriteString(cellText(g.focusedPane().p.em, x, y))
			}
			sb.WriteByte('\n')
		}
		return sb.String()
	}
	for i := 0; i < 150 && strings.Count(screen(), "hello-gui") < 2; i++ {
		time.Sleep(15 * time.Millisecond)
	}
	if n := strings.Count(screen(), "hello-gui"); n < 2 {
		t.Fatalf("typed text not echoed by cat (seen %d times):\n%s", n, screen())
	}
	// Ctrl+C reaches the program: lam's shortcuts need Ctrl+Shift.
	d.router.Queue(key.Event{Name: "C", Modifiers: key.ModCtrl, State: key.Press})
	d.frame()
	for i := 0; i < 150 && !g.focusedPane().p.done.Load(); i++ {
		time.Sleep(15 * time.Millisecond)
	}
	if !g.focusedPane().p.done.Load() {
		t.Error("Ctrl+C did not end cat")
	}
}

func TestGUIShortcutsOpenDialogs(t *testing.T) {
	e := testPane(t, 80, 24)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	d.frame()
	for _, c := range []struct {
		name key.Name
		want string
	}{{"R", "*app.renameDialog"}, {"W", "*app.stopDialog"}, {"Q", "*app.quitAllDialog"}, {",", "*app.settingsDialog"}} {
		d.router.Queue(key.Event{Name: c.name, Modifiers: key.ModCtrl | key.ModShift, State: key.Press})
		d.frame()
		if got := fmt.Sprintf("%T", g.overlay); got != c.want {
			t.Errorf("Ctrl+Shift+%s opened %s, want %s", c.name, got, c.want)
		}
		d.router.Queue(key.Event{Name: key.NameEscape, State: key.Press})
		d.frame()
		if g.overlay != nil {
			t.Errorf("Esc left %T open", g.overlay)
		}
	}
	// Typing into the rename field edits it.
	d.router.Queue(key.Event{Name: "R", Modifiers: key.ModCtrl | key.ModShift, State: key.Press})
	d.frame()
	d.router.Queue(key.Event{Name: key.NameDeleteBackward, State: key.Press}, key.EditEvent{Text: "X"})
	d.frame()
	if got := g.overlay.(*renameDialog).field.String(); got != "claude-laX" {
		t.Errorf("rename field = %q", got)
	}
}

// TestGUIMouseReachesProgram clicks in a pane whose program asked for mouse
// reports (SGR mode) and checks the press and the release it receives.
func TestGUIMouseReachesProgram(t *testing.T) {
	e := testPane(t, 80, 24)
	sent := make(chan []byte, 16)
	e.send = func(b []byte) { sent <- append([]byte(nil), b...) }
	g := newTestApp(t, e)
	e.em.Write([]byte("\x1b[?1000h\x1b[?1006h"))
	d := &guiDriver{t: t, g: g}
	d.frame()
	d.frame()
	cw, ch := g.focusedPane().view.font.cellW, g.focusedPane().view.font.cellH
	// The terminal starts below the header; aim at cell (5, 3) of the pane.
	sideW, _ := g.sidebarWidth(layout.Context{Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}, 1100)
	origin := f32.Pt(float32(sideW+1+gtx14()), float32(int(g.th.HeaderH)+int(g.th.TermPad)/2))
	at := origin.Add(f32.Pt(float32(5*cw+cw/2), float32(3*ch+ch/2)))
	d.router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: at},
	)
	d.frame()
	d.router.Queue(
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: at},
	)
	d.frame()
	var got []string
	timeout := time.After(2 * time.Second)
	for len(got) < 2 {
		select {
		case b := <-sent:
			got = append(got, string(b))
		case <-timeout:
			t.Fatalf("program received %q, want a press and a release", got)
		}
	}
	if got[0] != "\x1b[<0;6;4M" || got[1] != "\x1b[<0;6;4m" {
		t.Errorf("mouse reports = %q, want press and release at column 6, row 4", got)
	}
}

func gtx14() int { return int(defaultGUITheme().TermPad) }

// TestSmoothScrollMovesByPixels scrolls back by less than a row and checks
// that the view shifts by pixels, then settles on whole rows.
func TestSmoothScrollMovesByPixels(t *testing.T) {
	e := testPane(t, 40, 6)
	g := newTestApp(t, e)
	v := g.focusedPane().view
	v.setFont(newTermFont(14, g.fb))
	for i := range 40 {
		e.em.Write([]byte(fmt.Sprintf("row %02d\r\n", i)))
	}
	v.update()
	bottom := v.scrollbar.Offset
	v.scrollPixels(-float32(v.font.cellH) / 2)
	v.update()
	if v.subPx() == 0 || v.scrollbar.Offset != bottom {
		t.Fatalf("half a row up: sub %d, offset %d (bottom %d)", v.subPx(), v.scrollbar.Offset, bottom)
	}
	if !v.lines[0].valid {
		t.Error("the row above the viewport is not drawn while it partly shows")
	}
	v.scrollPixels(-float32(v.font.cellH))
	v.update()
	if v.scrollbar.Offset != bottom-1 {
		t.Errorf("a row and a half up: offset %d, want %d", v.scrollbar.Offset, bottom-1)
	}
	v.scrollPixels(1e6)
	v.update()
	if v.subPx() != 0 || v.scrollbar.Offset != bottom {
		t.Errorf("scrolling far down did not stop at the bottom: sub %d offset %d", v.subPx(), v.scrollbar.Offset)
	}
}

// TestGUIButtonsRespondToClicks clicks the header and sidebar buttons the
// way a mouse does.
func TestGUIButtonsRespondToClicks(t *testing.T) {
	e := testPane(t, 80, 24)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	d.frame()
	d.frame()
	// Where each button is, from its hover state.
	find := func(id string) (f32.Point, bool) {
		ys, xs := [2]float32{4, 120}, [2]float32{0, 1100}
		for y := ys[0]; y < ys[1]; y += 6 {
			for x := xs[0]; x < xs[1]; x += 6 {
				d.router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(x, y)})
				d.frame()
				if g.clickable(clickID{name: id}).Hovered() {
					return f32.Pt(x+3, y), true
				}
			}
		}
		return f32.Point{}, false
	}
	click := func(p f32.Point) {
		d.router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p},
		)
		d.frame()
		d.frame()
	}
	for _, c := range []struct {
		id   string
		want string
	}{{"stop", "*app.stopDialog"}} {
		p, ok := find(c.id)
		if !ok {
			t.Fatalf("button %q not found", c.id)
		}
		click(p)
		if got := fmt.Sprintf("%T", g.overlay); got != c.want {
			t.Errorf("clicking %q opened %s, want %s", c.id, got, c.want)
		}
		g.closeDialog()
		d.frame()
	}
}

// TestGUIConnectLogsInInAPane connects to an SSH test server whose host key
// ssh does not know: as herdr does, lam does not answer for ssh. It opens a
// pane running ssh, where the question is asked and answered as in a
// terminal, and connects when that pane is done.
func TestGUIConnectLogsInInAPane(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())

	g := newGUIState()
	g.settings = defaultSettings()
	g.windowFocused = true
	d := &guiDriver{t: t, g: g}
	d.frame()
	g.connectTo("tester@" + srv.addr)
	deadline := time.Now().Add(10 * time.Second)
	for g.login == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		d.frame()
	}
	if g.login == nil {
		t.Fatalf("no login pane: %#v", g.overlay)
	}
	if e := createdEntry(t, g.login.session.Name); !strings.Contains(e.Command, "BatchMode=no") || !strings.Contains(e.Command, "/ssh' ") {
		t.Fatalf("the login pane runs %q", e.Command)
	}
	if g.overlay != nil || g.selected != g.login.session {
		t.Fatalf("the login pane is not in front: %T, selected %q", g.overlay, g.selected)
	}
	killAndWait(t, localClient, g.login.session.Name)

	// autoConnect (lam ssh HOST) starts the same login flow once on the first frame.
	g2 := newGUIState()
	g2.settings = defaultSettings()
	g2.windowFocused = true
	g2.autoConnect = "tester@" + srv.addr
	d2 := &guiDriver{t: t, g: g2}
	d2.frame()
	deadline = time.Now().Add(10 * time.Second)
	for g2.login == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		d2.frame()
	}
	if g2.login == nil {
		t.Fatalf("autoConnect: no login pane: %#v, %v", g2.overlay, g2.toasts)
	}
	defer killAndWait(t, localClient, g2.login.session.Name)
	if g2.autoConnect != "" {
		t.Error("the connection must be started only once")
	}
}

// A circle drawn as two arcs comes back to where it started, through the far
// side.
func TestArcToCubics(t *testing.T) {
	segs, err := parseSVGPath(lucideCircle(12, 12, 8))
	if err != nil {
		t.Fatal(err)
	}
	minX := float32(math.MaxFloat32)
	for _, s := range segs {
		if s.op != 'Z' {
			minX = min(minX, s.p.X)
		}
	}
	if last := segs[len(segs)-2].p; math.Abs(float64(last.X-20)) > 1e-3 || math.Abs(float64(last.Y-12)) > 1e-3 {
		t.Fatalf("the circle ends at %v", last)
	}
	if math.Abs(float64(minX-4)) > 1e-3 {
		t.Fatalf("the circle reaches x=%v, want 4", minX)
	}
}

// Every icon's path data parses.
func TestIconsParse(t *testing.T) {
	for id, src := range iconSource {
		for _, d := range src {
			if _, err := parseSVGPath(d); err != nil {
				t.Errorf("icon %d: %v", id, err)
			}
		}
	}
	if _, err := parseSVGPath("M1 2 Q3 4 5 6"); err == nil {
		t.Error("an unsupported command parsed")
	}
}

// A font answer is asked once, reused at the next start, and asked again
// when something it depends on changed.
func TestFontCacheReusesAnswersUntilAChange(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LAM_GUI_FONT", "")
	calls := filepath.Join(t.TempDir(), "calls")
	ask := func() string {
		out, err := cachedFontTool("sh", "-c", "echo x >> "+calls+"; echo answer")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	restart := func() {
		saveFontCache()
		fontCache.Lock()
		fontCache.loaded = false
		fontCache.Unlock()
	}
	ran := func() int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), "x")
	}
	t.Cleanup(restart)
	restart()
	first, second := ask(), ask()
	if first != "answer" || second != "answer" || ran() != 1 {
		t.Fatalf("asked %d times in one run", ran())
	}
	restart()
	if ask() != "answer" || ran() != 1 {
		t.Fatalf("the next start asked again (%d)", ran())
	}
	t.Setenv("LAM_GUI_FONT", "Other Mono") // part of what the answers depend on
	restart()
	ask()
	if ran() != 2 {
		t.Fatalf("a change did not ask again (%d)", ran())
	}
}

// With no sessions at all the window starts a shell, once: when it is
// stopped, the window stays empty rather than starting another.
func TestGUIStartsOneShellOnAnEmptyMachine(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "lam-empty")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("LAM_SOCKET_DIR", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	g := newGUIState()
	g.settings = defaultSettings()
	g.listed = true
	g.launchDir = dir
	g.ensureShell()
	var list []sessionInfo
	for i := 0; i < 250 && len(list) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
		list, _ = localClient.List()
	}
	if len(list) != 1 || list[0].agent() != noAgent || list[0].CWD != dir {
		t.Fatalf("sessions = %+v", list)
	}
	if err := localClient.Kill(list[0].Name); err != nil {
		t.Fatal(err)
	}
	for range 250 {
		if l, _ := localClient.List(); len(l) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.runUITasks()
	g.refreshSessions()
	g.ensureShell()
	time.Sleep(100 * time.Millisecond)
	if l, _ := localClient.List(); len(l) != 0 {
		t.Fatalf("a stopped shell was replaced: %+v", l)
	}
}

// A button at the bottom edge shows its tooltip above itself: below there is
// no window left to draw it in.
func TestTooltipAtTheBottomEdgeGoesAbove(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	const w, h = 300, 200
	win, err := headless.NewWindow(w, h)
	if err != nil {
		t.Skipf("no headless GPU: %v", err)
	}
	defer win.Release()
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Constraints: layout.Exact(image.Pt(w, h)), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	button := image.Rect(40, h-38, 70, h-8)
	g.tipDelay = 0
	g.tooltip(gtx, button, "Settings")
	if err := win.Frame(&ops); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if err := win.Screenshot(img); err != nil {
		t.Fatal(err)
	}
	painted := func(r image.Rectangle) bool {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if img.RGBAAt(x, y).A != 0 {
					return true
				}
			}
		}
		return false
	}
	if !painted(image.Rect(30, button.Min.Y-40, 90, button.Min.Y-4)) {
		t.Fatal("no tooltip above the button")
	}
}

// A newer release shows as a button in the footer and a row in Settings, and
// the dialog it opens asks before it replaces anything.
func TestGUIUpdateIsOffered(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	if _, ok := g.upd.available(); ok {
		t.Fatal("an update is offered before any check")
	}
	g.upd.tag = "v9.9.9"

	g.settings.NoUpdateCheck = false
	row := settingRows[len(settingRows)-1]
	if !strings.HasPrefix(row.label, "lam ") || row.value(g) != "Update to v9.9.9" {
		t.Fatalf("version row = %q %q", row.label, row.value(g))
	}

	g.openUpdate()
	if _, ok := g.overlay.(*updateDialog); !ok {
		t.Fatal("the update dialog did not open")
	}
	c := g.updateCard()
	if c.title != "Update lam" || c.ok != "Update" || !strings.Contains(c.body[0], "v9.9.9") {
		t.Fatalf("dialog = %q %q %q", c.title, c.ok, c.body)
	}
}

// Typing exit in a shell closes its pane at once, with nothing to say about
// it: no attach error for the session that just ended.
func TestGUIExitClosesThePaneQuietly(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	b := localClient
	if err := b.Create("bye", t.TempDir(), "sh"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "bye")
	g := newGUIState()
	// It saves the fonts it found aside: not while the test's folder goes.
	defer func() { termFonts(); saveFontCache() }()
	g.settings = defaultSettings()
	g.settings.GUIFontSize = defaultGUIFontSize
	g.applySessions(listSessionsWithError())
	g.selected = localRef("bye")
	g.windowFocused = true
	d := &guiDriver{t: t, g: g}
	defer g.shutdown()
	d.frame()
	d.frame()
	if g.focusedPane().p == nil {
		t.Fatalf("session not attached: %v", g.toasts)
	}
	g.focusedPane().p.started = time.Now().Add(-paneRestartHold - time.Second) // an old pane, as one you have used a while
	d.router.Queue(key.EditEvent{Text: "exit"})
	d.router.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	start := time.Now()
	for time.Since(start) < 3*time.Second {
		d.frame()
		if len(g.toasts) > 0 {
			t.Fatalf("after exit the window says %q", g.toasts[0].text)
		}
		gone := true
		for _, s := range g.allSessions() {
			if s.Name == "bye" {
				gone = false
			}
		}
		if gone && g.pane(localRef("bye")) == nil {
			t.Logf("pane closed %v after exit", time.Since(start))
			if time.Since(start) > 500*time.Millisecond {
				t.Errorf("closing took %v", time.Since(start))
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the pane never closed")
}

// textCells is a terminal row of one cell per character.
func textCells(s string) []termCell {
	var cells []termCell
	for _, r := range s {
		cells = append(cells, termCell{text: string(r)})
	}
	return cells
}

func TestLinkAt(t *testing.T) {
	for _, c := range []struct {
		row  string
		x    int
		want string
	}{
		{"a  b", 2, ""},
		{"wrote docs/plan.md.", 8, "docs/plan.md"},
		{"wrote docs/plan.md", 2, ""}, // on the word before it
		{"see (/tmp/a.txt)", 8, "/tmp/a.txt"},
		{"at src/x.go:42:7: undefined", 5, "src/x.go:42:7"},
		{"read @README.md please", 7, "README.md"},
		{"Update(internal/app/gui.go)", 12, "internal/app/gui.go"},
		{"version 1.5.2 of 3/4", 10, ""},
		{"version 1.5.2 of 3/4", 18, ""},
		{"it is main.go, then", 8, "main.go"},
		{"see https://en.wikipedia.org/wiki/Foo_(bar). ok", 20, "https://en.wikipedia.org/wiki/Foo_(bar)"},
		{"(see https://a.io/x)", 10, "https://a.io/x"},
		{"open https://example.com/a?b=1. now", 10, "https://example.com/a?b=1"},
		{"open https://example.com/a. now", 30, ""},
		{"mail mailto:me@x.org", 8, "mailto:me@x.org"},
	} {
		if got, _ := linkAtCells(textCells(c.row), c.x); got.tok != c.want {
			t.Errorf("%q at %d = %q, want %q", c.row, c.x, got.tok, c.want)
		}
	}
}

func TestLinkAtColumns(t *testing.T) {
	l, ok := linkAtCells(textCells("go to https://a.io/x. ok"), 8)
	if !ok || l.lo != 6 || l.hi != 19 {
		t.Fatalf("link = %+v %v", l, ok)
	}
	if isWebLink("https://") || !isWebLink("HTTP://a") || isWebLink("ftp://a") {
		t.Fatal("isWebLink")
	}
}

// The agent's pane underlines a link under the pointer, so Ctrl+click can open it.
func TestAgentPaneHighlightsLinks(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	e.em.Write([]byte("\x1b[2J\x1b[Hsee https://example.com/page here\r\n"))
	d := &guiDriver{t: t, g: g}
	d.frame()
	d.frame()
	d.frame()
	at := time.Duration(0)
	found := false
	for y := float32(50); y < 120 && !found; y += 6 {
		for x := float32(300); x < 700 && !found; x += 6 {
			at += time.Millisecond
			d.router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(x, y), Time: at})
			d.frame()
			found = g.focusedPane().view.link != nil
		}
	}
	if !found {
		t.Fatalf("no link was highlighted in the agent pane; rows: %v", len(g.focusedPane().view.lines))
	}
}

// Every theme is complete and readable: body text, the terminal and
// secondary text clear 7:1, the faint labels 4.5:1 and the state colours
// 3:1, on the grounds they are drawn on.
func TestGUIThemesAreReadable(t *testing.T) {
	for _, scheme := range colorSchemes {
		name, th := scheme.name, scheme.theme()
		term := 7.0
		if scheme.id != "" {
			term = 4 // as its author made it
		}
		if luminance(th.Bg) < 0.2 != th.Dark {
			t.Errorf("%s: Dark = %v on a ground of luminance %.2f", name, th.Dark, luminance(th.Bg))
		}
		for _, c := range []struct {
			what   string
			fg, bg color.NRGBA
			min    float64
		}{
			{"text", th.Text, th.Bg, 7},
			{"text on the sidebar", th.Text, th.Sidebar, 7},
			{"terminal text", th.TermFg, th.TermBg, term},
			{"secondary text", th.TextDim, th.Sidebar, 7},
			{"secondary text on a selected row", th.TextDim, th.Selected, 7},
			{"text on a raised panel", th.Text, th.Raised, 7},
			{"secondary text on a raised panel", th.TextDim, th.Raised, 7},
			{"faint labels on a raised panel", th.TextFaint, th.Raised, 4.5},
			{"faint labels", th.TextFaint, th.Sidebar, 4.5},
			{"faint labels on the terminal", th.TextFaint, th.TermBg, 4.5},
			{"working", th.Accent, th.Sidebar, 3},
			{"done", th.Unread, th.Sidebar, 3},
			{"danger", th.Danger, th.Surface, 3},
			{"primary button label", th.AccentText, th.Accent, 4.5},
		} {
			if got := contrast(c.fg, c.bg); got < c.min {
				t.Errorf("%s: %s contrast %.2f, want %.1f", name, c.what, got, c.min)
			}
		}
	}
	if s := schemeNamed(false, "gone"); s.name != "Paper" {
		t.Errorf("an unknown scheme gave %q", s.name)
	}
}

func TestFuzzyScore(t *testing.T) {
	if fuzzyScore("set", "settings") < 0 || fuzzyScore("stg", "settings") < 0 || fuzzyScore("xyz", "settings") >= 0 {
		t.Fatal("matching")
	}
	if fuzzyScore("set", "settings") >= fuzzyScore("stg", "settings") {
		t.Fatal("a substring should beat scattered letters")
	}
	if fuzzyScore("", "anything") != 0 {
		t.Fatal("an empty query matches everything")
	}
}

func TestPaletteCacheTracksQuerySessionsAndLayout(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	e := testPane(t, 40, 5)
	g := newTestApp(t, e)
	d := &paletteDialog{}
	d.field.set("CODEX-API")
	has := func(label string) bool {
		for _, it := range d.matches(g) {
			if it.label == label {
				return true
			}
		}
		return false
	}
	if !has("codex-api") || !has("Show codex-api beside") {
		t.Fatal("uppercase query did not find the session and its split action")
	}
	first := &d.items[0]
	d.field.set("shell-lam")
	if !has("shell-lam") || &d.items[0] != first {
		t.Fatal("query change did not reuse the item list")
	}
	d.field.set("codex-api")
	g.layouts.place(g.selected, localRef("codex-api"), splitRight)
	g.saveLayouts()
	if has("Show codex-api beside") || !has("codex-api") {
		t.Fatal("a split mutation did not refresh the available actions")
	}
	g.applySessions([]sessionInfo{{Name: "replacement"}}, nil)
	if has("codex-api") {
		t.Fatal("a replaced session list left stale results")
	}
}

func TestSessionFilterRefreshesAndHidesSelectedSession(t *testing.T) {
	g := &guiApp{
		sessions: []sessionInfo{{Name: "old", Label: "Upper Label"}, {Name: "other", CWD: "/other"}},
		selected: localRef("old"),
		filter:   "  LABEL ",
	}
	if list := g.visible(); len(list) != 1 || list[0].Name != "old" {
		t.Fatalf("filtered sessions = %v", list)
	}
	if _, ok := g.selectedInfo(); !ok {
		t.Fatal("filter hid a matching selection")
	}
	g.sessions = []sessionInfo{{Name: "old", Label: "Different"}, {Name: "new", CWD: "/Label"}}
	if list := g.visible(); len(list) != 1 || list[0].Name != "new" {
		t.Fatalf("filtered replacement sessions = %v", list)
	}
	if _, ok := g.selectedInfo(); ok {
		t.Fatal("a filtered-out selection was still available")
	}
}

func TestPaletteRunsAnAction(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	g.openPalette()
	pal := g.overlay.(*paletteDialog)
	d.frame()
	d.frame()
	if n := len(pal.matches(g)); n < 8 {
		t.Fatalf("palette offers %d items", n)
	}
	g.dialogText("shortcuts")
	if got := pal.matches(g); len(got) == 0 || got[0].label != "Keyboard shortcuts" {
		t.Fatalf("matches for shortcuts = %v", got)
	}
	g.dialogKey(d.gtx(), key.Event{Name: key.NameReturn, State: key.Press})
	if d, ok := g.overlay.(*settingsDialog); !ok || d.page != pageKeyboard {
		t.Fatalf("%T after Enter", g.overlay)
	}
}

func TestPaletteGoesToASession(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	g.openPalette()
	d.frame()
	g.dialogText("opencode")
	m := g.overlay.(*paletteDialog).matches(g)
	if len(m) == 0 || m[0].label != "opencode-notes" {
		t.Fatalf("matches = %v", m)
	}
	g.dialogKey(d.gtx(), key.Event{Name: key.NameReturn, State: key.Press})
	if g.selected != localRef("opencode-notes") {
		t.Fatalf("selected %q", g.selected)
	}
}

// localRef names a session of this machine.
func localRef(name string) sessionRef { return sessionRef{Name: name} }

func (*guiDriver) gtx() layout.Context { return layout.Context{} }

// Every pane is a session: another one can be put beside the one in front,
// a split starts a shell next to it, and closing a pane closes the gap.
func TestGUISplitsPanes(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	b := localClient
	for _, n := range []string{"gui-one", "gui-two"} {
		if err := b.Create(n, t.TempDir(), "cat"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { killAndWait(t, b, n) })
	}
	g := newGUIState()
	g.settings = defaultSettings()
	g.settings.GUIFontSize = defaultGUIFontSize
	g.applySessions(listSessionsWithError())
	g.selected = localRef("gui-one")
	g.windowFocused = true
	d := &guiDriver{t: t, g: g}
	defer g.shutdown()
	d.frame()
	d.frame()
	found := false
	for _, it := range g.paletteAll(g.allSessions()) {
		found = found || it.label == "Show gui-two beside"
	}
	if !found {
		t.Fatal("the palette does not offer the other session")
	}
	g.placeBeside(localRef("gui-two"), splitRight)
	d.frame()
	d.frame()
	if g.pane(localRef("gui-one")) == nil || g.pane(localRef("gui-two")) == nil || g.selected != localRef("gui-two") {
		t.Fatalf("panes = %v, selected %q", g.panes, g.selected)
	}
	if len(loadSettings().Layouts) != 1 {
		t.Fatal("the layout was not saved")
	}
	// Selecting either session shows the split; Ctrl+Alt+← goes back.
	g.moveFocus(-1, 0)
	if g.selected != localRef("gui-one") {
		t.Fatalf("focus went to %q", g.selected)
	}
	// A split starts a shell in the pane's folder, beside it.
	g.splitPane(splitDown)
	var shell sessionRef
	for i := 0; i < 200 && shell.Name == ""; i++ {
		d.frame()
		time.Sleep(20 * time.Millisecond)
		if g.selected != localRef("gui-one") {
			shell = g.selected
		}
	}
	if shell.Name == "" {
		t.Fatal("no shell was split off")
	}
	defer killAndWait(t, b, shell.Name)
	for i := 0; i < 200 && g.pane(shell) == nil; i++ {
		g.refreshSessions()
		d.frame()
		time.Sleep(20 * time.Millisecond)
	}
	if got := paneNames(g.currentLayout()); len(got) != 3 || g.pane(shell) == nil {
		t.Fatalf("layout = %v", got)
	}
	g.dropFromLayouts(localRef("gui-two"))
	if got := paneNames(g.currentLayout()); len(got) != 2 {
		t.Fatalf("after taking one out: %v", got)
	}
	d.frame()
	// A pane no longer shown stays attached for a while, so going back is
	// instant; one hidden for long is let go.
	if g.pane(localRef("gui-two")) == nil {
		t.Fatal("a pane just hidden was let go")
	}
	g.pane(localRef("gui-two")).hiddenSince = time.Now().Add(-hiddenPaneKeep - time.Second)
	d.frame()
	if g.pane(localRef("gui-two")) != nil {
		t.Fatal("a pane hidden for long stayed attached")
	}
}

// The sidebar is one list: with a host connected each machine's sessions
// come under its heading, this machine's first, even when the same folder
// is open on both. A folded machine keeps only its heading.
func TestGUISidebarListsEveryMachine(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	local := len(g.sidebarRows())
	for _, r := range g.sidebarRows()[2:] {
		if _, ok := r.(*machineRow); ok {
			t.Fatal("a second machine with no host connected")
		}
	}
	g.link.Store(newRemoteLink("build-box", "/nonexistent.sock", func() {}))
	g.sessions = append(g.sessions,
		sessionInfo{Name: "claude-api", Host: "build-box", CWD: "/home/user/src/api", Command: "claude", Activity: agentWorking, Unread: true},
		sessionInfo{Name: "shell-data", Host: "build-box", CWD: "/srv/data", Activity: agentIdle},
	)
	g.sessions = sortedCopy(g.sessions)
	rows := g.sidebarRows()
	var machines []*machineRow
	host := "?"
	for _, r := range rows {
		if m, ok := r.(*machineRow); ok {
			machines, host = append(machines, m), m.host
		} else if s, ok := r.(*sessionRow); ok && s.s.Host != host {
			t.Fatalf("%s listed under machine %q", s.s.Name, host)
		}
	}
	if len(machines) != 2 || machines[0].host != "" || machines[1].host != "build-box" {
		t.Fatalf("machine rows = %+v", machines)
	}
	if !isSpaces(rows[0]) || len(rows) != local+1+2 { // the host's row and its two sessions
		t.Fatalf("rows = %d, want %d", len(rows), local+3)
	}
	g.toggleHost("build-box")
	if got := len(g.sidebarRows()); got != local+1 {
		t.Fatalf("rows with the host folded = %d, want %d", got, local+1)
	}
	g.toggleHost("build-box")
}

// As herdr's window lists its spaces: under "Spaces", this computer and then
// the hosts connected to before, each a machine row; a connected machine's
// sessions are one row each under it, a host not connected has none.
func TestGUISidebarListsMachinesAndTheirSessions(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	g.settings.GUIHosts = []string{"fedora"}
	g.mu.Lock()
	g.sessions = []sessionInfo{
		{Name: "claude-a", CWD: "/x/a", Command: "claude", Activity: agentWorking},
		{Name: "codex-a", CWD: "/x/a", Command: "codex", Activity: agentBlocked},
		{Name: "shell-b", CWD: "/x/b", Activity: agentIdle},
	}
	g.mu.Unlock()
	rows := g.sidebarRows()
	if len(rows) != 6 || !isSpaces(rows[0]) {
		t.Fatalf("rows = %+v", rows)
	}
	if m, ok := rows[1].(*machineRow); !ok || m.host != "" || m.kind != machineLocal || m.label() != "This computer" {
		t.Fatalf("this computer = %+v", rows[1])
	}
	for _, r := range rows[2:5] {
		if !isSessionRow(r) {
			t.Fatalf("not a session row: %+v", r)
		}
	}
	if m, ok := rows[5].(*machineRow); !ok || m.host != "fedora" || m.kind != machineSaved {
		t.Fatalf("a host connected to before = %+v", rows[5])
	}
	g.toggleHost("")
	if got := len(g.sidebarRows()); got != 3 { // folded: Spaces and the two machines
		t.Fatalf("rows with this computer folded = %d", got)
	}
}

func isSpaces(r guiRow) bool { _, ok := r.(*spacesRow); return ok }

func sortedCopy(list []sessionInfo) []sessionInfo {
	out := append([]sessionInfo(nil), list...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && sessionLess(out[j], out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// A host connected to before is kept for the connect dialog until it is
// forgotten.
func TestForgetHost(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	g.settings.GUIHosts = []string{"fedora", "lab-box"}
	g.forgetHost("fedora")
	if got := g.settings.GUIHosts; len(got) != 1 || got[0] != "lab-box" {
		t.Fatalf("after forgetting: %v", got)
	}
}

func TestGUINewSessionFollowsTheSelectedMachine(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	home := t.TempDir()
	t.Setenv("HOME", home) // the server started for this test takes it as its home
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	g.link.Store(newRemoteLink("build-box", "/nonexistent.sock", func() {}))
	g.mu.Lock()
	g.sessions = append(g.sessions, sessionInfo{Name: "claude", Host: "build-box", CWD: "/srv/api", Command: "claude"})
	g.mu.Unlock()

	// With a session of this machine in front, the shell starts here, in its
	// home folder, at once: there is nothing to answer first.
	g.selectSession(g.sessions[0].ref())
	g.openNewSession()
	if g.overlay != nil {
		t.Fatalf("New session opened %T", g.overlay)
	}
	var made sessionInfo
	waitFor(t, "the new session", 5*time.Second, func() bool {
		g.runUITasks()
		list, _ := localClient.List()
		if len(list) == 0 {
			return false
		}
		made = list[0]
		return g.selected == made.ref()
	})
	defer killAndWait(t, localClient, made.Name)
	if made.CWD != home {
		t.Errorf("the new session is in %q, want the home folder %q", made.CWD, home)
	}

	// With the host's tab in front, it is the host that is asked.
	g.selectSession(sessionRef{Host: "build-box", Name: "claude"})
	g.openNewSession()
	waitFor(t, "the host's answer", 5*time.Second, func() bool {
		g.runUITasks()
		return len(g.toasts) > 0
	})
	if list, _ := localClient.List(); len(list) != 1 {
		t.Errorf("a session for build-box started here: %+v", list)
	}
}

// A card taller than the window keeps its title and buttons and scrolls its
// content: the last setting can be reached on a short window.
func TestGUISettingsScrollOnAShortWindow(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	sd := &settingsDialog{page: pageKeyboard}
	g.overlay = sd
	renderGUI(t, g, 900, 330, 1)
	if sd.scroll != 0 {
		t.Fatalf("scrolled before anything moved: %d", sd.scroll)
	}
	sd.row, sd.reveal = len(sd.rows(g))-1, true
	for range 3 {
		renderGUI(t, g, 900, 330, 1)
	}
	if sd.scroll == 0 {
		t.Fatal("the last row was not scrolled into view")
	}
}

// The sidebar's own button hides it, and the header's brings it back.
func TestGUISidebarToggleButtons(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	d.frame()
	d.frame()
	if _, ok := g.clicks[clickID{name: "side-toggle"}]; !ok {
		t.Fatal("no hide button in the sidebar")
	}
	g.hideSide = true
	d.frame()
	d.frame()
	if _, ok := g.clicks[clickID{name: "side-show"}]; !ok {
		t.Fatal("no show button in the header")
	}
}

// Messages stack, go by themselves, can be clicked away, and may carry an action.
func TestGUIToastsStackAndAct(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	ran := false
	g.say("first")
	g.say("first") // the same message is not stacked twice
	g.sayAction(&toastAction{"Retry", func() { ran = true }}, "second")
	if len(g.toasts) != 2 {
		t.Fatalf("toasts = %d", len(g.toasts))
	}
	d.frame()
	d.frame()
	// The newest message is the lowest; its button is at its right end.
	p := f32.Pt(550, 665)
	for ; p.X < 1100 && !g.clickable(clickID{name: "toast-act", i: 1}).Hovered(); p.X += 4 {
		d.router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
		d.frame()
	}
	d.router.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p})
	d.frame()
	if !ran || len(g.toasts) != 1 {
		t.Fatalf("action ran %v, toasts left %d", ran, len(g.toasts))
	}
	g.toasts[0].until = time.Now().Add(-time.Second)
	d.frame()
	if len(g.toasts) != 0 {
		t.Fatal("an expired toast stayed")
	}
}

// By recent use the sessions typed into last come first, a split by its
// latest; never used ones by when they started, ties by name. Selecting one
// does not move it.
func TestGUISidebarSortsByRecentUse(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	g.settings.GUISort = sortByRecent
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g.mu.Lock()
	g.sessions = []sessionInfo{
		{Name: "a", CWD: "/x/a", Created: t0},
		{Name: "b", CWD: "/x/b", Created: t0, LastInput: t0.Add(3 * time.Minute)},
		{Name: "c", CWD: "/x/c", Created: t0.Add(2 * time.Minute)},
		{Name: "d", CWD: "/x/d", Created: t0, LastInput: t0.Add(time.Minute)},
		{Name: "e", CWD: "/x/e", Created: t0},
	}
	g.mu.Unlock()
	order := func() (names []string) {
		for _, r := range g.sidebarRows() {
			if r, ok := r.(*sessionRow); ok {
				names = append(names, r.s.Name)
			}
		}
		return names
	}
	if got, want := order(), []string{"b", "c", "d", "a", "e"}; !slices.Equal(got, want) {
		t.Fatalf("by recent use: %v, want %v", got, want)
	}
	g.selectSession(localRef("e"))
	if got := order(); got[0] != "b" {
		t.Fatalf("selecting e moved it: %v", got)
	}
	g.layouts.place(localRef("a"), localRef("b"), splitRight) // a split goes by b, its latest
	if got, want := order(), []string{"a", "b", "c", "d", "e"}; !slices.Equal(got, want) {
		t.Fatalf("with a split: %v, want %v", got, want)
	}
	g.settings.GUISort = ""
	g.layouts = nil
	if got, want := order(), []string{"a", "b", "c", "d", "e"}; !slices.Equal(got, want) {
		t.Fatalf("by name: %v, want %v", got, want)
	}
}

// waitUITask waits for work handed to the UI goroutine, and runs it.
func waitUITask(t *testing.T, g *guiApp) {
	t.Helper()
	waitFor(t, "a UI task", 5*time.Second, func() bool {
		g.uiMu.Lock()
		defer g.uiMu.Unlock()
		return len(g.uiTasks) > 0
	})
	g.runUITasks()
}

// A server from another lam version, here or on the host, is offered once
// for a restart; confirming restarts it and connects again.
func TestGUIOffersToRestartAStaleServer(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	var restarted []string
	old := restartServerOn
	restartServerOn = func(host string) (string, error) {
		restarted = append(restarted, host)
		return "Restarted the lam server; restored 2 session(s).", nil
	}
	t.Cleanup(func() { restartServerOn = old })
	g := newGUIState()
	offered := func(host string) *toastAction {
		t.Helper()
		for _, ts := range g.toasts {
			if ts.action != nil && ts.action.label == "Restart server" && strings.Contains(ts.text, g.machineName(host)) {
				return ts.action
			}
		}
		t.Fatalf("no restart offered for %q: %+v", host, g.toasts)
		return nil
	}
	confirm := func(host string) {
		t.Helper()
		offered(host).run()
		d, ok := g.overlay.(*restartServerDialog)
		if !ok || d.host != host {
			t.Fatalf("the action opened %T", g.overlay)
		}
		d.confirm(g)
		if g.overlay != nil {
			t.Fatal("the dialog stayed open")
		}
		waitUITask(t, g)
		if restarted[len(restarted)-1] != host || !strings.Contains(g.toasts[len(g.toasts)-1].text, "restored 2 session(s)") {
			t.Fatalf("restarted %q, toasts %+v", restarted, g.toasts)
		}
	}

	stale := &staleServerError{PID: 42}
	g.noteStaleServers(nil, stale)
	g.runUITasks()
	g.toasts = nil
	g.noteStaleServers(nil, stale) // offered once, not on every refresh
	g.runUITasks()
	if len(g.toasts) != 0 {
		t.Fatal("the restart was offered again")
	}
	g.markStale("", false)
	g.noteStaleServers(nil, stale)
	g.runUITasks()
	confirm("")

	l := newRemoteLink("build-box", "/nonexistent.sock", func() {})
	g.link.Store(l)
	l.setState(&linkStopped{Err: newSSHError("build-box", staleServerExit, "exit status 3")})
	g.noteStaleServers(l, nil)
	g.runUITasks()
	confirm("build-box")
	select {
	case <-l.wake: // the link tries again at once
	default:
		t.Error("the link was not told to reconnect")
	}
}

// A connected host's sessions are listed under it in the sidebar, and when
// the host cannot list them the window says why instead of showing none.
func TestGUIListsTheHostsSessions(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	sock := otherServer(t)
	host := newRemoteLink("box", sock, func() {})
	if err := host.Create("work", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, host.lamClient, "work")
	g := newTestApp(t, testPane(t, 100, 30))
	done := make(chan struct{})
	defer close(done)
	g.watch = newSessionWatchUntil(done)
	go g.pollSessions(done)
	l := newRemoteLink("box", sock, g.watch.signal)
	defer l.Close()
	go l.supervise()
	g.switchLink(l)
	waitFor(t, "the host's session in the sidebar", 5*time.Second, func() bool {
		g.runUITasks()
		return slices.ContainsFunc(g.sidebarRows(), func(r guiRow) bool {
			s, ok := r.(*sessionRow)
			return ok && s.s.ref() == sessionRef{Host: "box", Name: "work"}
		})
	})

	// A host whose server hangs up on every request.
	dead := filepath.Join(shortTempDir(t), "dead.sock")
	ln, err := net.Listen("unix", dead)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	g.switchLink(newRemoteLink("mute", dead, func() {}))
	g.refreshSessions()
	g.runUITasks()
	if !slices.ContainsFunc(g.toasts, func(t toast) bool { return strings.Contains(t.text, "Cannot list the sessions on mute") }) {
		t.Fatalf("toasts = %+v", g.toasts)
	}
	g.refreshMu.Lock() // a refresh the switch started may still run
	listErr := g.remoteListErr
	g.refreshMu.Unlock()
	if tip := machineTip(&machineRow{host: "mute", kind: machineConnected}, &linkUp{}, listErr); !strings.Contains(tip, "Cannot list its sessions") {
		t.Fatalf("tip = %q", tip)
	}
}

// A split whose sessions ended with their server, a reboot say, is kept
// while they can be restored, shows the session in front alone meanwhile,
// and is whole again once they are back. One stopped on purpose leaves it.
func TestGUISplitComesBackWithItsSessions(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	names := []string{"split-a", "split-b"}
	for _, n := range names {
		if err := localClient.Create(n, t.TempDir(), "sleep 60"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, n := range names {
			if _, err := localClient.Status(n); err == nil {
				killAndWait(t, localClient, n)
			}
		}
		if h, err := localClient.hello(time.Second); err == nil {
			_ = stopProcess(h.PID) // nothing may write to the state folder as it goes
		}
	})
	g := newGUIState()
	g.settings = defaultSettings()
	g.refreshSessions()
	g.selected = localRef("split-a")
	g.placeBeside(localRef("split-b"), splitRight)
	if !g.splits.Load() {
		t.Fatal("the split is not noted")
	}
	if err := stopProcess(serverPID(t)); err != nil {
		t.Fatal(err)
	}
	g.refreshSessions()
	g.pruneGone()
	if len(g.layouts) != 1 {
		t.Fatalf("the split was dropped with its sessions: %v", g.layouts)
	}
	g.selected = localRef("split-b")
	if _, alone := g.currentLayout().(*paneLeaf); !alone {
		t.Fatal("a split with a session missing is shown")
	}
	if _, failures := restoreSessions(restorableSessions()); len(failures) > 0 {
		t.Fatal(failures)
	}
	g.refreshSessions()
	g.pruneGone()
	if got := paneNames(g.currentLayout()); len(got) != 2 {
		t.Fatalf("after the restore the layout is %v", got)
	}

	// Stopped on purpose, a session is not restored: it leaves the split.
	if err := localClient.Kill("split-b"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the split to go", 5*time.Second, func() bool {
		g.refreshSessions()
		g.pruneGone()
		return len(g.layouts) == 0
	})
}

// The sessions of a split are listed together, in its order, in either
// order of the sidebar.
func TestGUISidebarListsASplitTogether(t *testing.T) {
	g := newTestApp(t, testPane(t, 100, 30))
	g.layouts.place(localRef("shell-lam"), localRef("claude-api"), splitRight)
	g.layouts.place(localRef("claude-api"), localRef("opencode-notes"), splitDown)
	want := []string{"shell-lam:1", "claude-api:2", "opencode-notes:3"}
	for _, recent := range []bool{false, true} {
		g.settings.GUISort = map[bool]string{true: sortByRecent}[recent]
		var got []string
		for _, r := range g.sidebarRows() {
			switch r := r.(type) {
			case *sessionRow:
				if r.split != splitNone {
					got = append(got, fmt.Sprintf("%s:%d", r.s.Name, r.split))
				} else if len(got) > 0 && len(got) < len(want) {
					t.Fatalf("by recent %v: %s splits the run %v", recent, r.s.Name, got)
				}
			case *machineRow, *spacesRow:
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("by recent %v: split rows %v, want %v", recent, got, want)
		}
	}
}

// With no room for panes (every session searched away) the selected one is
// not laid out: its terminal keeps its size rather than shrinking to a few
// pixels.
func TestGUIPanesInNoRoomKeepTheirSize(t *testing.T) {
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Constraints: layout.Exact(image.Pt(800, 600)), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	g.layoutPanes(gtx, image.Rectangle{})
	if w, h := e.em.Width(), e.em.Height(); w != 100 || h != 30 {
		t.Fatalf("the terminal became %dx%d", w, h)
	}
}

// In Settings the first key only marks the current row: Enter does not
// change a setting that was not shown as chosen.
func TestGUISettingsFirstKeyOnlyMarksTheRow(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	g := newTestApp(t, testPane(t, 100, 30))
	sd := &settingsDialog{page: pageTerminal}
	g.overlay = sd
	dark := g.settings.NoSmoothScroll
	sd.key(g, layout.Context{}, key.Event{Name: key.NameReturn, State: key.Press})
	if g.settings.NoSmoothScroll != dark || !sd.keyed || sd.row != 0 {
		t.Fatalf("first Enter: smooth scrolling changed, keyed %v, row %d", sd.keyed, sd.row)
	}
	sd.key(g, layout.Context{}, key.Event{Name: key.NameDownArrow, State: key.Press})
	if sd.row != 1 {
		t.Fatalf("Down after the row was marked went to row %d", sd.row)
	}
}

// A session row dragged onto another in the sidebar joins it in a split,
// whatever folder either is in; a press without a move is only a click.
func TestGUIDragARowOntoAnotherSplitsThem(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t)) // no real server is asked
	g := newTestApp(t, testPane(t, 100, 30))
	for _, s := range g.sessions { // every made-up session has a terminal: none is attached
		if g.pane(s.ref()) == nil {
			e := testPane(t, 60, 20)
			e.name, e.identity = s.Name, sessionIdentity(s)
			g.adoptPane(s.ref(), e)
		}
	}
	g.listed = false // the sessions are made up: nothing is pruned
	d := &guiDriver{t: t, g: g}
	d.frame()
	d.frame()
	centre := func(name string) f32.Point {
		for _, r := range g.rowRects {
			if r.ref == localRef(name) {
				c := r.r.Min.Add(r.r.Max).Div(2)
				return f32.Pt(float32(c.X), float32(c.Y))
			}
		}
		t.Fatalf("no row for %s in %v", name, g.rowRects)
		return f32.Point{}
	}
	press := func(at f32.Point, kind pointer.Kind) {
		d.router.Queue(pointer.Event{Kind: kind, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: at})
		d.frame()
	}

	from := centre("shell-lam")
	press(from, pointer.Press)
	press(from, pointer.Release)
	if g.layouts.of(localRef("shell-lam")) != nil {
		t.Fatal("a click split the session")
	}

	to := centre("opencode-notes")
	press(from, pointer.Press)
	press(from.Add(f32.Pt(0, 10)), pointer.Move)
	press(to, pointer.Move)
	if !g.rowDrag.active || g.rowDrag.target != localRef("opencode-notes") {
		t.Fatalf("while dragging: %+v", g.rowDrag)
	}
	press(to, pointer.Release)
	l := g.layouts.of(localRef("opencode-notes"))
	if l == nil || g.layouts.of(localRef("shell-lam")) != l {
		t.Fatalf("not split together: %v", g.layouts)
	}
	if got := paneNames(l); !slices.Equal(got, []sessionRef{localRef("opencode-notes"), localRef("shell-lam")}) {
		t.Fatalf("split order %v", got)
	}
	if g.selected != localRef("shell-lam") || g.rowDrag.pressed.Name != "" {
		t.Fatalf("after the drop: selected %v, drag %+v", g.selected, g.rowDrag)
	}

	// Dragged onto a session already in another split, it moves into that one.
	g.layouts.place(localRef("claude-api"), localRef("codex-api"), splitRight)
	d.frame()
	press(centre("shell-lam"), pointer.Press)
	press(centre("shell-lam").Add(f32.Pt(0, 10)), pointer.Move)
	press(centre("codex-api"), pointer.Move)
	press(centre("codex-api"), pointer.Release)
	if l := g.layouts.of(localRef("codex-api")); l == nil || g.layouts.of(localRef("shell-lam")) != l || len(paneNames(l)) != 3 {
		t.Fatalf("not moved into the other split: %v", g.layouts)
	}
	if g.layouts.of(localRef("opencode-notes")) != nil {
		t.Fatal("the split it left still has opencode-notes in it")
	}
}

// Only a session of the same machine is somewhere to drop a row.
func TestGUIRowDropStaysOnOneMachine(t *testing.T) {
	g := newTestApp(t, testPane(t, 100, 30))
	g.rowRects = []rowRect{
		{sessionRef{Host: "box", Name: "far"}, image.Rect(0, 0, 100, 30)},
		{localRef("near"), image.Rect(0, 30, 100, 60)},
	}
	if got := g.rowDropTarget(localRef("me"), image.Pt(10, 10)); got.Name != "" {
		t.Fatalf("a session of another machine is a target: %v", got)
	}
	if got := g.rowDropTarget(localRef("me"), image.Pt(10, 40)); got != localRef("near") {
		t.Fatalf("target = %v, want near", got)
	}
}

// The splits a machine keeps replace the window's for that machine, and only
// those; a list read while a write of the window's own is pending, or asked
// for before it was answered, does not undo it.
func TestGUITakesTheSplitsAMachineKeeps(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	g := newTestApp(t, testPane(t, 100, 30))
	g.sync.on = true
	box := func(name string) sessionRef { return sessionRef{Host: "box", Name: name} }
	g.layouts.place(localRef("claude-api"), localRef("codex-api"), splitRight)
	g.layouts.place(box("a"), box("b"), splitDown)

	kept := layoutsState{Known: true, Layouts: []*savedPane{{Dir: splitRight, Ratio: 0.3,
		A: &savedPane{sessionRef: sessionRef{Name: "shell-lam"}},
		B: &savedPane{sessionRef: sessionRef{Name: "opencode-notes"}}}}}

	g.sync.writing = map[string]int{"": 1}
	g.applyMachineLayouts("", kept, 7)
	if g.layouts.of(localRef("shell-lam")) != nil {
		t.Fatal("taken while the window's own write was pending")
	}
	g.sync.writing[""] = 0
	g.sync.wrote = map[string]uint64{"": 7}
	g.applyMachineLayouts("", kept, 7)
	if g.layouts.of(localRef("shell-lam")) != nil {
		t.Fatal("taken from a list asked for before the write was answered")
	}

	g.applyMachineLayouts("", kept, 8)
	l := g.layouts.of(localRef("shell-lam"))
	if l == nil || g.layouts.of(localRef("opencode-notes")) != l || l.ratio != 0.3 {
		t.Fatalf("the machine's split is not shown: %v", g.layouts)
	}
	if g.layouts.of(localRef("claude-api")) != nil {
		t.Fatal("the window's old split of this machine is still there")
	}
	if g.layouts.of(box("a")) == nil {
		t.Fatal("the split of the other machine went too")
	}
}

// Ctrl+Insert copies and Shift+Insert pastes, as in other terminals: they are
// what Omarchy's Super+C and Super+V send (Cmd+C and Cmd+V on a Mac keyboard).
func TestGUIInsertKeysCopyAndPaste(t *testing.T) {
	first := func(ev key.Event) int {
		for i, a := range guiActions {
			if a.run != nil && slices.ContainsFunc(a.keys, func(c chord) bool { return c.matches(ev) }) {
				return i
			}
		}
		return -1
	}
	for _, c := range []struct {
		ev   key.Event
		like key.Name
	}{
		{key.Event{Name: key.NameInsert, Modifiers: key.ModCtrl}, "C"},
		{key.Event{Name: key.NameInsert, Modifiers: key.ModShift}, "V"},
	} {
		got, want := first(c.ev), first(key.Event{Name: c.like, Modifiers: appKey(c.like).mods})
		if got < 0 || got != want {
			t.Errorf("%v %v runs action %d, want %d (%q)", c.ev.Modifiers, c.ev.Name, got, want, guiActions[max(want, 0)].help)
		}
	}
	if _, ok := ghosttyKeys[key.NameInsert]; !ok {
		t.Error("a plain Insert does not reach the program")
	}
}

// TestGUIStallWritesTheStacks: a window loop stuck past stallLimit leaves a
// file saying where every goroutine was.
func TestGUIStallWritesTheStacks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	var s stallWatch
	s.busySince.Store(time.Now().Add(-2 * stallLimit).UnixNano())
	done := make(chan struct{})
	go s.watch(done)
	defer close(done)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		found, _ := filepath.Glob(filepath.Join(stateDir(), "stall-*.txt"))
		if len(found) == 1 {
			data, err := os.ReadFile(found[0])
			if err != nil || !strings.Contains(string(data), "goroutine") {
				t.Fatalf("stall report: %q, %v", data, err)
			}
			return
		}
	}
	t.Fatal("no stall report written")
}

// TestGUIWheelWaitsForTheProgram: wheel steps for a program that scrolls
// itself go once it answered the last ones, so a touchpad glide cannot queue
// a long run of redraws on a slow link.
func TestGUIWheelWaitsForTheProgram(t *testing.T) {
	e := testPane(t, 80, 24)
	sent := make(chan []byte, 64)
	e.send = func(b []byte) { sent <- append([]byte(nil), b...) }
	g := newTestApp(t, e)
	e.em.Write([]byte("\x1b[?1000h\x1b[?1006h"))
	v := g.focusedPane().view
	v.setFont(newTermFont(14, g.fb))
	v.update()
	ch := float32(v.font.cellH)
	now := time.Now()
	gtx := layout.Context{Ops: new(op.Ops), Now: now}
	wheel := func(dy float32) {
		v.scroll(gtx, pointer.Event{Kind: pointer.Scroll, Scroll: f32.Pt(0, dy)}, image.Pt(1, 1))
	}
	count := func() (n int) {
		for {
			select {
			case <-sent:
				n++
			case <-time.After(100 * time.Millisecond):
				return n
			}
		}
	}
	wheel(2 * ch)
	if n := count(); n != 2 {
		t.Fatalf("first scroll sent %d steps, want 2", n)
	}
	for range 50 { // a glide, before the program redrew
		wheel(ch)
	}
	if n := count(); n != 0 {
		t.Fatalf("sent %d steps before the program answered", n)
	}
	e.outputs.Add(1) // the program redrew, just now: not done yet
	e.lastOutput.Store(now.UnixNano())
	gtx.Now = now.Add(wheelSettle / 2)
	v.flushWheel(gtx)
	if n := count(); n != 0 {
		t.Fatalf("sent %d steps while the redraw still came in", n)
	}
	gtx.Now = now.Add(wheelSettle)
	v.flushWheel(gtx)
	if n := count(); n != maxWheelSteps {
		t.Fatalf("after the answer sent %d steps, want the %d held", n, maxWheelSteps)
	}
	// No answer at all: it goes on after wheelAnswerWait.
	sentAt := gtx.Now
	wheel(ch)
	gtx.Now = sentAt.Add(wheelAnswerWait)
	v.flushWheel(gtx)
	if n := count(); n != 1 {
		t.Fatalf("after waiting sent %d steps, want 1", n)
	}
}

// TestGUILeavingAHostKeepsItsSplits: disconnecting takes a host's sessions
// out of the list; its splits stay, for when it is connected again.
func TestGUILeavingAHostKeepsItsSplits(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	g.link.Store(newRemoteLink("build-box", "/nonexistent.sock", func() {}))
	a, b := sessionRef{Host: "build-box", Name: "claude-api"}, sessionRef{Host: "build-box", Name: "shell-data"}
	g.sessions = append(g.sessions,
		sessionInfo{Name: a.Name, Host: a.Host, CWD: "/srv/api", Command: "claude"},
		sessionInfo{Name: b.Name, Host: b.Host, CWD: "/srv/data"},
	)
	g.layouts.place(a, b, splitRight)
	// The last listing asked build-box which of its sessions can be restored.
	g.restorable, g.restorableOn = map[sessionRef]bool{}, map[string]bool{"": true, "build-box": true}
	g.switchLink(nil)
	d := &guiDriver{t: t, g: g}
	d.frame()
	if l := g.layouts.of(a); l == nil || g.layouts.of(b) != l {
		t.Fatalf("the split of build-box went with the connection: %v", g.layouts.saved())
	}
}

// TestGUIAHostConnectedAgainShowsItsSplits: what a host keeps wins over
// what this window was left with while it was away.
func TestGUIAHostConnectedAgainShowsItsSplits(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	e := testPane(t, 100, 30)
	g := newTestApp(t, e)
	g.sync.on = true
	a, b := sessionRef{Host: "build-box", Name: "claude-api"}, sessionRef{Host: "build-box", Name: "shell-data"}
	g.layouts.place(a, b, splitRight)
	kept := layoutsState{Known: true, Layouts: layoutsOnHost(g.layouts.saved(), "")}
	g.link.Store(newRemoteLink("build-box", "/nonexistent.sock", func() {}))
	_, data := g.layoutsOf("build-box")
	g.noteKnown("build-box", data) // agreed with build-box
	g.switchLink(nil)
	g.layouts = nil // lost here while it was away
	g.switchLink(newRemoteLink("build-box", "/nonexistent.sock", func() {}))
	g.applyMachineLayouts("build-box", kept, 1<<40)
	if l := g.layouts.of(a); l == nil || g.layouts.of(b) != l {
		t.Fatalf("build-box's split was not taken back: %v", g.layouts.saved())
	}
}

// Letting go of a selection copies it and keeps it; a click copies nothing,
// and Ctrl+C is the program's, selection or not.
func TestGUISelectingCopies(t *testing.T) {
	e := testPane(t, 80, 24)
	e.out = make(chan hostFrame, 16)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	d.frame()
	v := g.focusedPane().view
	var copied []string
	v.writeClipboard = func(s string) bool { copied = append(copied, s); return true }
	e.em.Write([]byte("hello world"))
	v.update()
	gtx := layout.Context{Ops: new(op.Ops), Now: time.Now()}
	size := image.Pt(800, 480)
	mouse := func(kind pointer.Kind, col int) {
		t.Helper()
		pos := f32.Pt((float32(col)+0.5)*float32(v.font.cellW), float32(v.font.cellH)/2)
		v.pointerEvent(gtx, pointer.Event{Kind: kind, Position: pos, Buttons: pointer.ButtonPrimary}, size)
	}
	mouse(pointer.Press, 2)
	mouse(pointer.Release, 2)
	if len(copied) != 0 {
		t.Fatalf("a click copied %q", copied)
	}
	gtx.Now = gtx.Now.Add(time.Second)
	mouse(pointer.Press, 0)
	mouse(pointer.Drag, 4)
	if len(copied) != 0 {
		t.Fatalf("copied %q before the button was let go", copied)
	}
	mouse(pointer.Release, 4)
	if len(copied) != 1 || copied[0] != "hello" || !v.sel.active {
		t.Fatalf("copied %q, still selected %v", copied, v.sel.active)
	}
	gtx.Now = gtx.Now.Add(time.Second)
	for range 2 { // a double click on blank space
		mouse(pointer.Press, 40)
		mouse(pointer.Release, 40)
	}
	if len(copied) != 1 {
		t.Errorf("blank space copied %q", copied[1:])
	}
	mouse(pointer.Press, 0)
	mouse(pointer.Drag, 4)
	d.router.Queue(key.Event{Name: "C", Modifiers: key.ModCtrl, State: key.Press})
	d.frame()
	for {
		select {
		case f := <-e.out:
			if f.typ == frameResize {
				continue
			}
			if string(f.payload) != "\x03" {
				t.Errorf("Ctrl+C sent %q, want ^C", f.payload)
			}
		case <-time.After(time.Second):
			t.Error("Ctrl+C with a selection did not reach the program")
		}
		return
	}
}

// TestGUIPastesWithWlPaste: on Wayland every paste (Ctrl+Shift+V,
// Shift+Insert, into the filter) reads the clipboard with wl-paste.
func TestGUIPastesWithWlPaste(t *testing.T) {
	e := testPane(t, 80, 24)
	e.out = make(chan hostFrame, 16)
	g := newTestApp(t, e)
	g.wlPaste = true
	clip := "from the clipboard"
	old := readWaylandClipboard
	readWaylandClipboard = func() ([]byte, error) { return []byte(clip), nil }
	defer func() { readWaylandClipboard = old }()
	d := &guiDriver{t: t, g: g}
	d.frame()
	g.focusedPane().view.readClipboard = g.systemPaste // as adoptPane sets it
	settle := func() {
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			g.uiMu.Lock()
			n := len(g.uiTasks)
			g.uiMu.Unlock()
			if n > 0 {
				d.frame()
				return
			}
		}
	}
	for _, ev := range []key.Event{
		{Name: "V", Modifiers: appKey("V").mods, State: key.Press},
		{Name: key.NameInsert, Modifiers: key.ModShift, State: key.Press},
	} {
		d.router.Queue(ev)
		d.frame()
		settle()
		var f hostFrame
	wait:
		for {
			select {
			case f = <-e.out:
				if f.typ != frameResize {
					break wait
				}
			case <-time.After(time.Second):
				break wait
			}
		}
		if f.typ != framePasteStart || string(f.payload) != clip {
			t.Errorf("%v %v pasted %v %q, want the clipboard", ev.Modifiers, ev.Name, f.typ, f.payload)
		}
	}
	g.focus = focusFilter
	d.router.Queue(key.Event{Name: "V", Modifiers: key.ModCtrl, State: key.Press})
	d.frame()
	settle()
	if g.filter != clip {
		t.Errorf("filter = %q after a paste", g.filter)
	}
}
