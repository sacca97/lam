//go:build gui

package app

import (
	"fmt"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	gh "go.mitchellh.com/libghostty"
)

// findWindow is a window on a pane, and what draws a frame of it.
func findWindow(t *testing.T, e *embedded) (g *guiApp, v *termView, frame func()) {
	g = newTestApp(t, e)
	v = g.focusedPane().view
	t.Cleanup(v.detach)
	var ops op.Ops
	var router input.Router
	frame = func() {
		ops.Reset()
		gtx := layout.Context{Ops: &ops, Source: router.Source(), Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
		g.layoutPanes(gtx, image.Rect(0, 0, 1000, 600))
		router.Frame(&ops)
	}
	frame()
	return g, v, frame
}

func press(g *guiApp, name key.Name, mods key.Modifiers) {
	g.keyPress(layout.Context{Ops: new(op.Ops)}, key.Event{Name: name, Modifiers: mods, State: key.Press})
}

func typeText(g *guiApp, s string) {
	g.lastMods = 0
	g.edit(key.EditEvent{Text: s})
}

// settle draws frames until the search is over.
func settle(t *testing.T, v *termView, frame func()) {
	t.Helper()
	for range 2000 {
		if frame(); v.find == nil || !v.find.more {
			return
		}
	}
	t.Fatal("the search does not end")
}

// hitText is what the rows drawn show under each match.
func hitText(v *termView) (all []string, current string) {
	for _, h := range v.find.hits {
		s := ""
		for y := h.from.Y; y <= h.to.Y; y++ {
			if y+1 < 0 || y+1 >= len(v.lines) || !v.lines[y+1].valid {
				continue
			}
			for x, c := range v.lines[y+1].cells {
				if (y > h.from.Y || x >= h.from.X) && (y < h.to.Y || x <= h.to.X) {
					s += c.text
				}
			}
		}
		if h.current {
			current = s
		}
		all = append(all, s)
	}
	return all, current
}

func TestFindInTheHistory(t *testing.T) {
	e := testPane(t, 80, 24)
	e.out = make(chan hostFrame, 64)
	g, v, frame := findWindow(t, e)
	for i := range 3000 {
		if i%1000 == 7 {
			fmt.Fprintf(writerOf(e), "here is Needle%d ok\r\n", i)
		} else {
			fmt.Fprintf(writerOf(e), "line %d\r\n", i)
		}
	}
	frame()
	for len(e.out) > 0 {
		<-e.out // the size
	}
	press(g, "F", keyFind.mods)
	if g.findView() != v {
		t.Fatal("the shortcut opens no bar")
	}
	typeText(g, "needle")
	settle(t, v, frame)
	frame()
	if v.find.count != 3 || v.find.at != 0 {
		t.Fatalf("found %d, at %d", v.find.count, v.find.at)
	}
	if _, cur := hitText(v); cur != "Needle" || v.find.hits[0].to.Y >= v.rows {
		t.Errorf("the match shown is %q in %+v", cur, v.find.hits)
	}
	offset := v.scrollbar.Offset
	press(g, key.NameReturn, 0)
	frame()
	if v.find.at != 1 || v.scrollbar.Offset >= offset {
		t.Errorf("Enter goes to %d, row %d from %d", v.find.at, v.scrollbar.Offset, offset)
	}
	if _, cur := hitText(v); cur != "Needle" {
		t.Errorf("the older match shows %q", cur)
	}
	press(g, key.NameReturn, key.ModShift)
	if frame(); v.find.at != 0 {
		t.Errorf("Shift+Enter goes to %d", v.find.at)
	}
	if len(e.out) != 0 {
		t.Error("the program was sent what was typed in the bar")
	}
	typeText(g, "zz")
	if settle(t, v, frame); v.find.count != 0 || len(v.find.hits) != 0 {
		t.Errorf("found %d of nothing", v.find.count)
	}
	if s, none := v.find.status(); s != "None" || !none {
		t.Errorf("says %q", s)
	}
	press(g, key.NameEscape, 0)
	if v.find != nil || len(e.out) != 0 {
		t.Error("Escape does not close the bar, or reaches the program")
	}
	typeText(g, "a")
	if len(e.out) != 1 {
		t.Error("the keys do not go back to the program")
	}
}

func writerOf(e *embedded) emWriter { return emWriter{e} }

type emWriter struct{ e *embedded }

func (w emWriter) Write(p []byte) (int, error) { w.e.em.Write(p); return len(p), nil }

// A match over the end of a row, one in wide letters, a changed size, the
// other screen and a cleared history: the marks are always on the text.
func TestFindMarksTheTextWhateverHappens(t *testing.T) {
	e := testPane(t, 80, 24)
	g, v, frame := findWindow(t, e)
	cols := v.cols
	out := writerOf(e)
	fmt.Fprint(out, strings.Repeat("x", cols-3)+"needle\r\n日本needle\r\n")
	press(g, "F", keyFind.mods)
	typeText(g, "NEEDLE")
	check := func(when string, want int) {
		t.Helper()
		settle(t, v, frame)
		all, _ := hitText(v)
		if v.find.count != want || len(all) != want {
			t.Errorf("%s: %d found, shown %q, want %d", when, v.find.count, all, want)
		}
		for _, s := range all {
			if !strings.EqualFold(s, "needle") {
				t.Errorf("%s: a mark is on %q", when, s)
			}
		}
	}
	check("at first", 2)
	e.em.Resize(cols-20, v.rows)
	check("narrower", 2)
	fmt.Fprint(out, "\x1b[?1049h\x1b[Hone needle here")
	check("on the other screen", 1)
	fmt.Fprint(out, "\x1b[?1049l")
	check("back", 2)
	fmt.Fprint(out, "\x1b[H\x1b[2J\x1b[3Jneedle")
	check("cleared", 1)
	fmt.Fprint(out, "\r\x1b[K")
	check("erased", 0)
}

// Output goes on, the size changes and the pane is put away while it searches.
func TestFindWhileOutputGoesOn(t *testing.T) {
	e := testPane(t, 80, 24)
	g, v, frame := findWindow(t, e)
	press(g, "F", keyFind.mods)
	typeText(g, "needle")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				fmt.Fprintf(writerOf(e), "\x1b[3%dm%d needle %s\r\n", i%8, i, strings.Repeat("y", i%150))
			}
		}
	})
	for i := range 150 {
		frame()
		if all, _ := hitText(v); strings.TrimLeft(strings.ToLower(strings.Join(all, "")), "ndle") != "" {
			t.Fatalf("frame %d: marks on %q", i, all)
		}
		v.stepFind(i%3 != 0)
	}
	close(stop)
	wg.Wait()
	settle(t, v, frame)
	if v.find.count == 0 {
		t.Error("nothing found")
	}
	v.detach()
	v.attach(e)
	settle(t, v, frame)
	if v.find.count == 0 {
		t.Error("nothing found in what is attached again")
	}
}

// A frame's share of the search is short, however long the history.
func TestFindInALongHistory(t *testing.T) {
	e := testPane(t, 80, 24)
	g, v, frame := findWindow(t, e)
	b := strings.Repeat("some output that goes on, with a word in it and more after\r\n", 1000)
	for range 150 {
		e.em.Write([]byte(b))
	}
	frame()
	press(g, "F", keyFind.mods)
	typeText(g, "word")
	var worst, all time.Duration
	n := 0
	for n = 1; n < 5000; n++ {
		at := time.Now()
		e.em.withTerminal(func(term *gh.Terminal) { v.updateFind(term) })
		took := time.Since(at)
		worst, all = max(worst, took), all+took
		if !v.find.more {
			break
		}
	}
	at := time.Now()
	e.em.withTerminal(func(term *gh.Terminal) { v.updateFind(term); v.readHits(term) })
	idle := time.Since(at)
	at = time.Now()
	v.stepFind(true)
	t.Logf("%d matches in %v over %d frames, at most %v in one; then %v a frame, %v a step", v.find.count, all, n, worst, idle, time.Since(at))
	if v.find.count == 0 || v.find.more || worst > 200*time.Millisecond {
		t.Errorf("found %d, the longest frame %v", v.find.count, worst)
	}
}

// The bar never covers the match gone to.
func TestFindBarLeavesTheMatchInSight(t *testing.T) {
	e := testPane(t, 80, 24)
	g, v, frame := findWindow(t, e)
	out := writerOf(e)
	fmt.Fprintf(out, "\x1b[2;%dHneedle\x1b[%d;%dHneedle", v.cols-10, v.rows-1, v.cols-10)
	press(g, "F", keyFind.mods)
	typeText(g, "needle")
	settle(t, v, frame)
	for i, low := range []bool{false, true, false} {
		if frame(); v.find.low != low {
			t.Errorf("match %d, step %d: the bar at the bottom is %v", v.find.at, i, v.find.low)
		}
		v.stepFind(true)
	}
}
