package app

import (
	"bytes"
	"sync"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	gh "go.mitchellh.com/libghostty"
)

// termEmu is the terminal emulator behind each pane the UI shows. It wraps
// libghostty, the same engine the session hosts use, and exposes the handful
// of operations the interface needs. Scrolling the screen is orders of
// magnitude cheaper than in the pure-Go emulator it replaces, which let a
// program that floods the screen pin a CPU core.
//
// All methods are safe for concurrent use.
type termEmu struct {
	mu      sync.Mutex
	term    *gh.Terminal
	enc     *gh.MouseEncoder
	mouseEv *gh.MouseEvent

	cols, rows int
	modes      map[ansi.Mode]bool
	cb         termCallbacks
	tail       []byte // end of the previous write, for sequences split across reads
}

type termCallbacks struct {
	// WritePty receives what the interface itself sends to the program:
	// encoded mouse events. Terminal queries (cursor position, device
	// attributes, colors) are deliberately not answered here: this emulator
	// only mirrors a stream the session host already answers, so a second
	// answer would reach the program as stray input.
	WritePty func([]byte)
	// Pwd is called with the working directory the program reported (OSC 7).
	Pwd func(uri string)
	// ClipboardWrite is called when the program sets the clipboard (OSC 52).
	ClipboardWrite func(text string)
	// ModeChanged is called when one of the tracked modes changes.
	ModeChanged func(mode ansi.Mode, enabled bool)
}

const (
	// Scrollback is bounded by bytes, never by a line count: libghostty prunes
	// by lines about five times slower than by bytes, which made screens that
	// scroll fast (build logs, cat) cost a core. 4 MiB holds about 2000 rows of
	// a 200-column terminal.
	uiScrollbackBytes = 4 << 20
	cellPixelsX       = 8
	cellPixelsY       = 16
)

// trackedModes are the modes the UI needs to know about.
var trackedModes = []ansi.Mode{
	ansi.ModeMouseX10,
	ansi.ModeMouseNormal,
	ansi.ModeMouseHighlight,
	ansi.ModeMouseButtonEvent,
	ansi.ModeMouseAnyEvent,
	ansi.ModeBracketedPaste,
}

func newTermEmu(cols, rows int, cb termCallbacks) (*termEmu, error) {
	cols, rows = max(1, cols), max(1, rows)
	e := &termEmu{cols: cols, rows: rows, cb: cb, modes: make(map[ansi.Mode]bool)}
	opts := []gh.TerminalOption{
		gh.WithSize(uint16(cols), uint16(rows)),
		gh.WithMaxScrollbackBytes(uiScrollbackBytes),
		// Measure emoji sequences and variation selectors as one wide glyph, as
		// the terminal that displays them does. Without it cell widths disagree
		// with the layout and text lands in the wrong column.
		gh.WithModeDefault(gh.ModeGraphemeCluster, true),
		gh.WithPwdChanged(func(t *gh.Terminal) {
			if cb.Pwd == nil {
				return
			}
			if uri, err := t.Pwd(); err == nil && uri != "" {
				cb.Pwd(uri)
			}
		}),
		gh.WithClipboardWrite(func(_ *gh.Terminal, w gh.ClipboardWrite) gh.ClipboardWriteReply {
			if cb.ClipboardWrite == nil {
				return gh.ClipboardWriteReply{Result: gh.ClipboardWriteUnsupported}
			}
			for _, content := range w.Contents {
				if content.MIME == "text/plain" || content.MIME == "text/plain;charset=utf-8" {
					cb.ClipboardWrite(string(content.Data))
					return gh.ClipboardWriteReply{Result: gh.ClipboardWriteSuccess}
				}
			}
			return gh.ClipboardWriteReply{Result: gh.ClipboardWriteUnsupported}
		}),
	}
	term, err := gh.NewTerminal(opts...)
	if err != nil {
		return nil, err
	}
	enc, err := gh.NewMouseEncoder()
	if err != nil {
		term.Close()
		return nil, err
	}
	mouseEv, err := gh.NewMouseEvent()
	if err != nil {
		enc.Close()
		term.Close()
		return nil, err
	}
	enableImages(term, cols, rows)
	enc.SetOptTrackLastCell(true) // motion inside one cell is not reported again
	e.term, e.enc, e.mouseEv = term, enc, mouseEv
	e.setEncoderSize()
	return e, nil
}

func (e *termEmu) setEncoderSize() {
	e.enc.SetOptSize(gh.MouseEncoderSize{
		ScreenWidth:  uint32(e.cols * cellPixelsX),
		ScreenHeight: uint32(e.rows * cellPixelsY),
		CellWidth:    cellPixelsX,
		CellHeight:   cellPixelsY,
	})
}

// Write feeds program output to the terminal.
func (e *termEmu) Write(p []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.term == nil {
		return
	}
	e.term.VTWrite(p)
	if e.mayChangeModes(p) {
		e.syncModesLocked()
	}
}

// mayChangeModes reports whether the written bytes can have changed a mode:
// a private-mode sequence (CSI ?), a soft reset (CSI ! p) or a full reset
// (ESC c). Checking first keeps the common case, plain output, cheap.
func (e *termEmu) mayChangeModes(p []byte) bool {
	changed := hasModeSequence(p)
	if !changed && len(e.tail) > 0 { // a sequence split across two writes
		var joined [7]byte // the 3 kept bytes and the first 4 of p
		n := copy(joined[:], e.tail)
		n += copy(joined[n:], p[:min(len(p), 4)])
		changed = hasModeSequence(joined[:n])
	}
	e.tail = append(e.tail[:0], p[max(0, len(p)-3):]...)
	return changed
}

// hasModeSequence reports whether p holds CSI ?, CSI ! p or ESC c, in one
// pass from escape to escape.
func hasModeSequence(p []byte) bool {
	for {
		i := bytes.IndexByte(p, 0x1b)
		if i < 0 {
			return false
		}
		p = p[i+1:]
		switch {
		case len(p) >= 1 && p[0] == 'c':
			return true
		case len(p) >= 2 && p[0] == '[' && p[1] == '?':
			return true
		case len(p) >= 3 && p[0] == '[' && p[1] == '!' && p[2] == 'p':
			return true
		}
	}
}

// syncModesLocked reports tracked modes that changed during the last write.
func (e *termEmu) syncModesLocked() {
	if e.cb.ModeChanged == nil {
		return
	}
	for _, m := range trackedModes {
		on, err := e.term.Mode(gh.NewMode(uint16(m.Mode()), false))
		if err != nil || on == e.modes[m] {
			continue
		}
		e.modes[m] = on
		e.cb.ModeChanged(m, on)
	}
}

func (e *termEmu) Resize(cols, rows int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.term == nil || cols < 1 || rows < 1 {
		return
	}
	e.cols, e.rows = cols, rows
	_ = e.term.Resize(uint16(cols), uint16(rows), cellPixelsX, cellPixelsY)
	e.setEncoderSize()
}

func (e *termEmu) Width() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cols
}

func (e *termEmu) Height() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.rows
}

// SendMouse encodes a mouse event for the program, as its mouse mode asks,
// and sends it back through the pty. Nothing is sent when the program is not
// tracking the mouse.
func (e *termEmu) SendMouse(ev uv.MouseEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.term == nil || e.cb.WritePty == nil {
		return
	}
	m := ev.Mouse()
	var action gh.MouseAction
	switch ev.(type) { //nolint:exhaustive // uv's mouse events also come as pointers; lam is sent only the four value kinds, and clicks and wheel steps share the default
	case uv.MouseReleaseEvent:
		action = gh.MouseActionRelease
	case uv.MouseMotionEvent:
		action = gh.MouseActionMotion
	default: // clicks and wheel steps
		action = gh.MouseActionPress
	}
	button, ok := ghMouseButton(m.Button)
	event := e.mouseEv
	event.SetAction(action)
	if ok {
		event.SetButton(button)
	} else {
		event.ClearButton()
	}
	var mods gh.Mods
	if m.Mod.Contains(uv.ModShift) {
		mods |= gh.ModShift
	}
	if m.Mod.Contains(uv.ModAlt) {
		mods |= gh.ModAlt
	}
	if m.Mod.Contains(uv.ModCtrl) {
		mods |= gh.ModCtrl
	}
	event.SetMods(mods)
	event.SetPosition(gh.MousePosition{
		X: float32(m.X*cellPixelsX + cellPixelsX/2),
		Y: float32(m.Y*cellPixelsY + cellPixelsY/2),
	})
	e.enc.SetOptFromTerminal(e.term)
	e.enc.SetOptAnyButtonPressed(action == gh.MouseActionMotion && ok)
	if out, err := e.enc.Encode(event); err == nil && len(out) > 0 {
		e.cb.WritePty(out)
	}
}

func ghMouseButton(b uv.MouseButton) (gh.MouseButton, bool) {
	switch b { //nolint:exhaustive // ultraviolet names eleven buttons; libghostty encodes the seven here and the rest are unknown
	case uv.MouseLeft:
		return gh.MouseButtonLeft, true
	case uv.MouseMiddle:
		return gh.MouseButtonMiddle, true
	case uv.MouseRight:
		return gh.MouseButtonRight, true
	case uv.MouseWheelUp:
		return gh.MouseButtonFour, true
	case uv.MouseWheelDown:
		return gh.MouseButtonFive, true
	case uv.MouseWheelLeft:
		return gh.MouseButtonSix, true
	case uv.MouseWheelRight:
		return gh.MouseButtonSeven, true
	}
	return gh.MouseButtonUnknown, false
}

// withTerminal runs fn with exclusive use of the libghostty terminal, for a
// renderer that reads the screen through its own render state, scrolls the
// viewport or sets the selection. fn is not called once the emulator closed.
func (e *termEmu) withTerminal(fn func(t *gh.Terminal)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.term != nil {
		fn(e.term)
	}
}

func (e *termEmu) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.mouseEv != nil {
		e.mouseEv.Close()
		e.mouseEv = nil
	}
	if e.enc != nil {
		e.enc.Close()
		e.enc = nil
	}
	if e.term != nil {
		e.term.Close()
		e.term = nil
	}
}
