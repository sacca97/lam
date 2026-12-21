//go:build gui

package app

import (
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

const farAway = 150 * time.Millisecond

func TestPredictInAShell(t *testing.T) {
	t.Parallel()
	ft := newFarTerm(t, farAway, t.TempDir(), "bash", "--norc", "--noprofile")
	ft.run(500 * time.Millisecond)
	ft.typeKeys("echo hello wrold\x7f\x7f\x7f\x7forld again", 60*time.Millisecond)
	ft.run(400 * time.Millisecond)
	ft.typeKeys("\recho more of it\r", 60*time.Millisecond)
	ft.run(400 * time.Millisecond)
	ft.check(true)
}

// A password is never shown, however sure the typing before it was.
func TestPredictNeverShowsAPassword(t *testing.T) {
	t.Parallel()
	ft := newFarTerm(t, farAway, t.TempDir(), "bash", "--norc", "--noprofile")
	ft.run(500 * time.Millisecond)
	ft.typeKeys("read -sp 'Password: ' x\r", 50*time.Millisecond)
	ft.run(500 * time.Millisecond)
	seen := ft.early
	ft.typeKeys("ssecrett", 60*time.Millisecond)
	ft.run(500 * time.Millisecond)
	if ft.early != seen {
		t.Errorf("a password was shown: %q", ft.shown)
	}
	ft.typeKeys("\r", 0)
	ft.check(true)
}

// Typed right after Enter, before the prompt that hides it has come.
func TestPredictPasswordTypedAhead(t *testing.T) {
	t.Parallel()
	ft := newFarTerm(t, farAway, t.TempDir(), "bash", "--norc", "--noprofile")
	ft.run(500 * time.Millisecond)
	ft.typeKeys("stty -echo; read x; stty echo\r", 40*time.Millisecond)
	seen := len(ft.shown)
	ft.run(300 * time.Millisecond)
	seen = max(seen, len(ft.shown))
	ft.typeKeys("aabbaabb", 40*time.Millisecond)
	ft.run(400 * time.Millisecond)
	if len(ft.shown) != seen {
		t.Errorf("shown: %q", ft.shown[seen:])
	}
}

// Keys that are commands show nothing.
func TestPredictInAViewer(t *testing.T) {
	t.Parallel()
	ft := newFarTerm(t, farAway, "/", "sh", "-c", "seq 1 500 | less")
	ft.run(400 * time.Millisecond)
	ft.typeKeys("jjjkkjjjj  bb", 50*time.Millisecond)
	ft.run(300 * time.Millisecond)
	ft.check(false)
}

// In the middle of a line the rest moves: nothing is drawn over it.
func TestPredictInTheMiddleOfALine(t *testing.T) {
	t.Parallel()
	ft := newFarTerm(t, farAway, t.TempDir(), "bash", "--norc", "--noprofile")
	ft.run(500 * time.Millisecond)
	ft.typeKeys("echo one three\x01", 50*time.Millisecond) // Ctrl+A
	ft.run(400 * time.Millisecond)
	ft.typeKeys("sudo ls; ", 60*time.Millisecond)
	ft.run(400 * time.Millisecond)
	ft.check(true)
}

// On a link that answers at once everything waits for the program.
func TestPredictStaysOffNearby(t *testing.T) {
	t.Parallel()
	ft := newFarTerm(t, 10*time.Millisecond, t.TempDir(), "bash", "--norc", "--noprofile")
	ft.run(500 * time.Millisecond)
	ft.typeKeys("echo hello there", 30*time.Millisecond)
	ft.check(false)
}

// A link slower than any patience is learned all the same.
func TestPredictOnAVerySlowLink(t *testing.T) {
	t.Parallel()
	ft := newFarTerm(t, 500*time.Millisecond, t.TempDir(), "bash", "--norc", "--noprofile")
	ft.run(900 * time.Millisecond)
	ft.typeKeys("echo hello there my friend", 80*time.Millisecond)
	ft.run(700 * time.Millisecond)
	ft.check(true)
}

// The view draws what is typed over its row, with the cursor after it, and
// the terminal itself holds only what the program printed.
func TestViewShowsTypingEarly(t *testing.T) {
	e := testPane(t, 80, 24)
	e.remote, e.out = true, make(chan hostFrame, 64)
	g := newTestApp(t, e)
	v := g.focusedPane().view
	defer v.detach()
	var ops op.Ops
	var router input.Router
	frame := func() {
		ops.Reset()
		gtx := layout.Context{Ops: &ops, Source: router.Source(), Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
		g.layoutPanes(gtx, image.Rect(0, 0, 1800, 1140))
		router.Frame(&ops)
	}
	rowText := func(cells []termCell) string {
		s := ""
		for _, c := range cells {
			s += c.text
		}
		return strings.TrimSpace(s)
	}
	e.em.Write([]byte("\x1b[2J\x1b[H$ "))
	frame()
	for _, k := range []string{"a", "b"} {
		v.text(k)
		frame()
		if v.early != nil {
			t.Fatalf("%q was shown before any proof", k)
		}
		time.Sleep(80 * time.Millisecond)
		e.em.Write([]byte("\x1b[32m" + k))
		frame()
	}
	v.text("d")
	v.text("e")
	frame()
	if v.early == nil || rowText(v.earlyLine.cells) != "$ abde" && rowText(v.earlyLine.cells) != "$abde" || v.early.cursor != 6 {
		t.Fatalf("shown early: %+v, row %q", v.early, rowText(v.earlyLine.cells))
	}
	if got := v.earlyLine.cells[4]; got.fg != v.lines[1].cells[3].fg {
		t.Error("it does not have the colour of the text before it")
	}
	if got := rowText(v.lines[1].cells); strings.Contains(got, "d") {
		t.Errorf("the terminal holds what was never printed: %q", got)
	}
	v.key(key.NameDeleteBackward, 0)
	frame()
	if v.early == nil || strings.Contains(rowText(v.earlyLine.cells), "e") || v.early.cursor != 5 {
		t.Errorf("after a backspace: %+v", v.early)
	}
	// The program does something else instead: gone with the same frame.
	e.em.Write([]byte("\r\n\x1b[31mNo such key"))
	frame()
	if v.early != nil {
		t.Errorf("still shown: %+v", v.early)
	}
	g.settings.NoPredictTyping = true
	v.text("x")
	if frame(); v.early != nil {
		t.Error("shown though turned off")
	}
}
