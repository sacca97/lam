//go:build gui

package app

import (
	"image"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// Moving the cursor along a line changes no cell, so libghostty reports the
// screen clean; the cursor must follow anyway.
func TestGUICursorFollowsMovesThatChangeNoCell(t *testing.T) {
	e := testPane(t, 80, 24)
	g := newTestApp(t, e)
	v := g.focusedPane().view
	defer v.detach()
	var ops op.Ops
	var router input.Router
	gtx := layout.Context{Ops: &ops, Source: router.Source(), Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	frame := func() { ops.Reset(); g.layoutPanes(gtx, image.Rect(0, 0, 1800, 1140)); router.Frame(&ops) }
	e.em.Write([]byte("\x1b[2J\x1b[Habc"))
	frame()
	for _, step := range []struct {
		seq  string
		want uint16
	}{{"", 3}, {"\x1b[D", 2}, {"\b", 1}, {"\x1b[C", 2}} {
		e.em.Write([]byte(step.seq))
		frame()
		if v.cursor.ViewportX != step.want {
			t.Fatalf("after %q the cursor is at column %d, want %d", step.seq, v.cursor.ViewportX, step.want)
		}
	}
}
