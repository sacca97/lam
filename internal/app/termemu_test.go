package app

import (
	"strings"
	"sync"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	gh "go.mitchellh.com/libghostty"
)

type emuRecorder struct {
	mu     sync.Mutex
	pty    []byte
	pwd    string
	clip   string
	modes  map[ansi.Mode]bool
	events int
}

func newTestEmu(t *testing.T, cols, rows int) (*termEmu, *emuRecorder) {
	t.Helper()
	rec := &emuRecorder{modes: map[ansi.Mode]bool{}}
	e, err := newTermEmu(cols, rows, termCallbacks{
		WritePty:       func(b []byte) { rec.mu.Lock(); rec.pty = append(rec.pty, b...); rec.mu.Unlock() },
		Pwd:            func(u string) { rec.pwd = u },
		ClipboardWrite: func(s string) { rec.clip = s },
		ModeChanged:    func(m ansi.Mode, on bool) { rec.modes[m] = on; rec.events++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e, rec
}

func TestTermEmuModesAndMouse(t *testing.T) {
	e, rec := newTestEmu(t, 40, 10)
	e.Write([]byte("\x1b[?1000h\x1b[?1006h\x1b[?2004h"))
	if !rec.modes[ansi.ModeMouseNormal] || !rec.modes[ansi.ModeBracketedPaste] {
		t.Fatalf("modes = %v", rec.modes)
	}
	e.SendMouse(uv.MouseClickEvent(uv.Mouse{X: 3, Y: 2, Button: uv.MouseLeft}))
	if got := string(rec.pty); got != "\x1b[<0;4;3M" {
		t.Fatalf("click report = %q", got)
	}
	rec.pty = nil
	e.SendMouse(uv.MouseReleaseEvent(uv.Mouse{X: 3, Y: 2, Button: uv.MouseLeft}))
	if got := string(rec.pty); got != "\x1b[<0;4;3m" {
		t.Fatalf("release report = %q", got)
	}
	rec.pty = nil
	e.SendMouse(uv.MouseWheelEvent(uv.Mouse{X: 0, Y: 0, Button: uv.MouseWheelUp}))
	if got := string(rec.pty); got != "\x1b[<64;1;1M" {
		t.Fatalf("wheel report = %q", got)
	}
	e.Write([]byte("\x1b[?1000l\x1b[?2004l"))
	if rec.modes[ansi.ModeMouseNormal] || rec.modes[ansi.ModeBracketedPaste] {
		t.Fatalf("modes still on: %v", rec.modes)
	}
	rec.pty = nil
	e.SendMouse(uv.MouseClickEvent(uv.Mouse{X: 1, Y: 1, Button: uv.MouseLeft}))
	if len(rec.pty) != 0 {
		t.Fatalf("mouse report sent while not tracking: %q", rec.pty)
	}
}

func TestTermEmuModeSequenceSplitAcrossWrites(t *testing.T) {
	e, rec := newTestEmu(t, 40, 10)
	e.Write([]byte("text \x1b"))
	e.Write([]byte("[?1000h more"))
	if !rec.modes[ansi.ModeMouseNormal] {
		t.Fatalf("mode set by a split sequence was missed: %v", rec.modes)
	}
	e.Write([]byte("\x1bc")) // full reset clears it again
	if rec.modes[ansi.ModeMouseNormal] {
		t.Fatalf("reset did not clear the mode: %v", rec.modes)
	}
}

func TestTermEmuRepliesAndCallbacks(t *testing.T) {
	e, rec := newTestEmu(t, 40, 10)
	// The session host already answers terminal queries; answering them here
	// too would hand the program every reply twice.
	e.Write([]byte("ab\x1b[6n\x1b[c\x1b[>0q\x1b[?2026$p\x1b]11;?\x07"))
	if len(rec.pty) != 0 {
		t.Fatalf("the interface answered terminal queries: %q", rec.pty)
	}
	e.Write([]byte("\x1b]7;file://host/home/me/work\x07"))
	if rec.pwd != "file://host/home/me/work" {
		t.Fatalf("pwd = %q", rec.pwd)
	}
	e.Write([]byte("\x1b]52;c;aGVsbG8=\x07"))
	if rec.clip != "hello" {
		t.Fatalf("clipboard = %q", rec.clip)
	}
}

func TestTermEmuResize(t *testing.T) {
	e, _ := newTestEmu(t, 20, 5)
	e.Resize(30, 8)
	if e.Width() != 30 || e.Height() != 8 {
		t.Fatalf("size = %dx%d", e.Width(), e.Height())
	}
	e.Write([]byte(strings.Repeat("x", 30)))
	if c := cellText(e, 29, 0); c != "x" {
		t.Fatalf("last column = %q", c)
	}
}

func BenchmarkTermEmuScroll(b *testing.B) {
	e, err := newTermEmu(200, 48, termCallbacks{})
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	chunk := []byte(strings.Repeat("\x1b[38;5;108msome streaming output line that keeps scrolling the screen\r\n", 500))
	b.SetBytes(int64(len(chunk)))
	for i := 0; i < b.N; i++ {
		e.Write(chunk)
	}
}

func TestTermEmuMeasuresEmojiSequencesAsOneGlyph(t *testing.T) {
	for _, sample := range []string{"⚠️", "✔️", "❤️", "👨‍👩‍👧", "🇮🇹", "🧑🏽‍💻", "日本", "e\u0301"} {
		e, _ := newTestEmu(t, 30, 2)
		e.Write([]byte(sample + "|"))
		col := -1
		for x := 0; x < 10; x++ {
			if cellText(e, x, 0) == "|" {
				col = x
			}
		}
		if want := ansi.StringWidth(sample); col != want {
			t.Errorf("%q takes %d cells in the emulator but the layout measures %d", sample, col, want)
		}
	}
}

// cellText is the text of one cell of the visible screen.
func cellText(e *termEmu, x, y int) string {
	var sb strings.Builder
	e.withTerminal(func(t *gh.Terminal) {
		ref, err := t.GridRef(gh.Point{Tag: gh.PointTagActive, X: uint16(x), Y: uint32(y)})
		if err != nil || ref == nil {
			return
		}
		if graphemes, err := ref.Graphemes(); err == nil {
			for _, r := range graphemes {
				sb.WriteRune(rune(r))
			}
		}
	})
	return sb.String()
}
