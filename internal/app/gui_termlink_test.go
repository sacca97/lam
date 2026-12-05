//go:build gui

package app

import (
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/pointer"
)

func TestLinkAt(t *testing.T) {
	cols := func(s string) []string { return strings.Split(s, "") }
	for _, c := range []struct {
		row  string
		x    int
		want string
	}{
		{"a  b", 2, ""},
		{"wrote docs/plan.md.", 8, ""}, // paths are not links
		{"see https://en.wikipedia.org/wiki/Foo_(bar). ok", 20, "https://en.wikipedia.org/wiki/Foo_(bar)"},
		{"(see https://a.io/x)", 10, "https://a.io/x"},
		{"open https://example.com/a?b=1. now", 10, "https://example.com/a?b=1"},
		{"open https://example.com/a. now", 30, ""},
		{"mail mailto:me@x.org", 8, "mailto:me@x.org"},
	} {
		if got, _ := linkAt(cols(c.row), c.x); got.tok != c.want {
			t.Errorf("%q at %d = %q, want %q", c.row, c.x, got.tok, c.want)
		}
	}
}

func TestLinkAtColumns(t *testing.T) {
	row := strings.Split("go to https://a.io/x. ok", "")
	l, ok := linkAt(row, 8)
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
			found = g.focusedPane().view.linkOn
		}
	}
	if !found {
		t.Fatalf("no link was highlighted in the agent pane; rows: %v", len(g.focusedPane().view.lines))
	}
}
