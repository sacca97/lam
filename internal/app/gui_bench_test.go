//go:build gui

package app

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

type benchTerm struct {
	e    *embedded
	g    *guiApp
	ops  op.Ops
	gtx  layout.Context
	cols int
	rows int
}

func newBenchTerm(b *testing.B, cols, rows int) *benchTerm {
	e := testPane(b, cols, rows)
	g := newTestApp(b, e)
	g.focusedPane().view.setFont(newTermFont(14, g.fb))
	bt := &benchTerm{e: e, g: g, cols: cols, rows: rows}
	bt.gtx = layout.Context{Ops: &bt.ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	cw, ch := g.focusedPane().view.font.cellW, g.focusedPane().view.font.cellH
	bt.gtx.Constraints = layout.Exact(image.Pt(cols*cw, rows*ch))
	return bt
}

func (bt *benchTerm) frame() {
	bt.ops.Reset()
	bt.g.focusedPane().view.Layout(bt.gtx, true)
}

// fill writes a screen of styled text: colors, bold, italic, underline,
// a wide character and a background run per row.
func (bt *benchTerm) fill(seed int) {
	var sb strings.Builder
	sb.WriteString("\x1b[H")
	for y := 0; y < bt.rows; y++ {
		fmt.Fprintf(&sb, "\x1b[%dm", 31+(y+seed)%6)
		for x := 0; x < bt.cols/10; x++ {
			switch x % 5 {
			case 1:
				sb.WriteString("\x1b[1m")
			case 2:
				sb.WriteString("\x1b[3;38;5;108m")
			case 3:
				sb.WriteString("\x1b[4;48;5;236m")
			case 4:
				sb.WriteString("\x1b[0;7m")
			}
			fmt.Fprintf(&sb, "%09d ", (seed*7919+y*31+x)%1000000007)
		}
		sb.WriteString("\x1b[0m\r\n")
	}
	bt.e.em.Write([]byte(sb.String()))
}

func BenchmarkTermFullRedraw(b *testing.B) {
	bt := newBenchTerm(b, 200, 60)
	bt.fill(0)
	bt.frame()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bt.fill(i + 1)
		bt.frame()
	}
}

func BenchmarkTermOneRow(b *testing.B) {
	bt := newBenchTerm(b, 200, 60)
	bt.fill(0)
	bt.frame()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bt.e.em.Write([]byte(fmt.Sprintf("\x1b[10;1Hline %d", i)))
		bt.frame()
	}
}

func BenchmarkTermIdle(b *testing.B) {
	bt := newBenchTerm(b, 200, 60)
	bt.fill(0)
	bt.frame()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bt.frame()
	}
}

// BenchmarkTermScroll scrolls the screen a line at a time, as a program
// printing output does.
func BenchmarkTermScroll(b *testing.B) {
	bt := newBenchTerm(b, 200, 60)
	bt.fill(0)
	bt.frame()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bt.e.em.Write([]byte(fmt.Sprintf("\x1b[%dmscrolling line %09d with some styled text\x1b[0m\r\n", 31+i%6, i)))
		bt.frame()
	}
}

// BenchmarkTermScrollback scrolls back and forth through history, so every
// row changes each frame.
func BenchmarkTermScrollback(b *testing.B) {
	bt := newBenchTerm(b, 200, 60)
	for i := 0; i < 200; i++ {
		bt.fill(i)
	}
	bt.frame()
	v := bt.g.focusedPane().view
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v.scrollLines(1 - 2*(i&1))
		bt.frame()
	}
}

func benchSidebarApp(n int) *guiApp {
	g := newGUIState()
	g.settings = defaultSettings()
	g.settings.GUIFontSize = defaultGUIFontSize
	var list []sessionInfo
	for i := 0; i < n; i++ {
		s := sessionInfo{
			Name:     fmt.Sprintf("agent-%03d", i),
			CWD:      fmt.Sprintf("/home/u/proj%d", i%12),
			Identity: "claude",
			Command:  "claude",
			Created:  time.Now().Add(-time.Duration(i) * time.Minute),
		}
		switch i % 4 {
		case 0:
			s.Activity = agentWorking
		case 1:
			s.Unread = true
		}
		list = append(list, s)
	}
	g.applySessions(list, nil)
	g.selected = localRef("agent-005")
	return g
}

func BenchmarkLayoutSidebar200(b *testing.B) {
	g := benchSidebarApp(200)
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Constraints: layout.Exact(image.Pt(300, 800)),
		Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	g.layoutSidebar(gtx)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ops.Reset()
		g.layoutSidebar(gtx)
	}
}

func BenchmarkSidebarRows200(b *testing.B) {
	g := benchSidebarApp(200)
	vis := g.visible()
	var rows []guiRow
	rows = g.sidebarRowsInto(rows[:0], vis)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows = g.sidebarRowsInto(rows[:0], vis)
	}
	_ = rows
}

func BenchmarkHoverLink(b *testing.B) {
	bt := newBenchTerm(b, 200, 60)
	var sb strings.Builder
	sb.WriteString("\x1b[H")
	for y := 0; y < bt.rows; y++ {
		fmt.Fprintf(&sb, "row %02d: see https://example.com/project/issues/%d and /home/user/src/file_%d.go for details\r\n", y, y, y)
	}
	bt.e.em.Write([]byte(sb.String()))
	bt.frame()
	v := bt.g.focusedPane().view
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Alternate between hovering a URL and hovering plain text.
		if i&1 == 0 {
			_, _ = v.linkAtCell(20, i%bt.rows)
		} else {
			_, _ = v.linkAtCell(2, i%bt.rows)
		}
	}
}

func BenchmarkPaletteMatches200(b *testing.B) {
	g := benchSidebarApp(200)
	g.openPalette()
	d := g.overlay.(*paletteDialog)
	d.field.set("agent-1")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d.cache.valid = false
		_ = d.matches(g)
	}
}
