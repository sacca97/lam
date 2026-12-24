package app

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	gh "go.mitchellh.com/libghostty"
)

// rowsOf is every row of a terminal as shown, history too, and whether each
// goes on in the next.
func rowsOf(t *testing.T, term *gh.Terminal) []string {
	t.Helper()
	sb, err := term.Scrollbar()
	if err != nil {
		t.Fatal(err)
	}
	cols, _ := term.Cols()
	var rows []string
	for y := range sb.Total {
		var b strings.Builder
		var wrap bool
		for x := range cols {
			ref, err := term.GridRef(gh.Point{Tag: gh.PointTagScreen, X: x, Y: uint32(y)})
			if err != nil {
				t.Fatal(err)
			}
			if x == 0 {
				row, _ := ref.Row()
				wrap, _ = row.Wrap()
			}
			g, _ := ref.Graphemes()
			if len(g) == 0 {
				b.WriteByte(' ')
			}
			for _, r := range g {
				b.WriteRune(rune(r))
			}
		}
		rows = append(rows, fmt.Sprintf("%s|%v", strings.TrimRight(b.String(), " "), wrap))
	}
	for len(rows) > 0 && rows[len(rows)-1] == "|false" {
		rows = rows[:len(rows)-1]
	}
	return rows
}

// What a window is sent when it attaches draws the terminal as it is,
// whatever a program did to it. (Programs that insert or erase rows leave
// marks on rows that no longer go on; those need not come over.)
func TestAttachDrawsTheSameRows(t *testing.T) {
	pieces := []string{
		"short", strings.Repeat("a long line ", 12), "日本語のとても長い行です、折り返します。", "\x1b[31mred " + strings.Repeat("x", 45) + "\x1b[0m",
		"\r\n", "\r\n", "\r\n", "\x1b[44mblue ground\x1b[K\x1b[0m\r\n", "\x1b[3A", "\x1b[2K", "\x1b[10;5H", "\x1b[J", "\x1b[1P", "\x1b[4@", "\t", "👩‍💻", "\x1b[L", "\x1b[M",
		strings.Repeat("y", 40), strings.Repeat("z", 39) + "語", "  \x1b[5C trailing   ", "\x1b[?7l" + strings.Repeat("n", 60), "\x1b[?7h", "\x1b[4;8r", "\x1b[r", "\x1b[?6h", "\x1b[?6l", "\x1b[4h", "\x1b[4l", "\b\b",
	}
	r := rand.New(rand.NewSource(1))
	goOn := 0
	for n := range 2000 {
		h := &hostSession{cols: 40, rows: 12}
		var err error
		if h.term, err = newHostTerminal(40, 12, func([]byte) {}); err != nil {
			t.Fatal(err)
		}
		var said string
		for range 3 + r.Intn(60) {
			p := pieces[r.Intn(len(pieces))]
			said += p
			h.term.VTWrite([]byte(p))
		}
		sent := h.formatLocked(true, false)
		f, err := gh.NewFormatter(h.term, gh.WithFormatterFormat(gh.FormatterFormatVT), gh.WithFormatterTrim(false))
		if err != nil {
			t.Fatal(err)
		}
		plain, _ := f.FormatString()
		f.Close()
		for y, line := range strings.Split(plain, "\r\n") {
			if h.goesOn(gh.PointTagScreen, uint32(y)) {
				if goOn++; !mayFill([]byte(line), h.cols) {
					t.Errorf("%d: row %d goes on, but not by its text %q", n, y, line)
				}
			}
		}
		got, err := newHostTerminal(40, 12, func([]byte) {})
		if err != nil {
			t.Fatal(err)
		}
		got.VTWrite([]byte(hostSnapshotReset + sent))
		want, have := rowsOf(t, h.term), rowsOf(t, got)
		unmarked := strings.NewReplacer("|true", "", "|false", "")
		if unmarked.Replace(strings.Join(want, "\n")) != unmarked.Replace(strings.Join(have, "\n")) {
			t.Errorf("%d: after %q\nsent %q\nwant %q\ngot  %q", n, said, sent, want, have)
		}
		wx, _ := h.term.CursorX()
		wy, _ := h.term.CursorY()
		gx, _ := got.CursorX()
		gy, _ := got.CursorY()
		if wx != gx || wy != gy {
			t.Errorf("%d: the cursor is at %d,%d, want %d,%d", n, gx, gy, wx, wy)
		}
		h.term.Close()
		got.Close()
		if t.Failed() {
			t.FailNow()
		}
	}
	if goOn < 500 {
		t.Errorf("only %d rows go on", goOn)
	}
}

// A long line is one line in the window too: it wraps anew when the size
// changes, and is copied and found whole.
func TestAttachKeepsLinesWhole(t *testing.T) {
	long := strings.Repeat("0123456789", 13) + " end"
	wide := strings.Repeat("a", 39) + strings.Repeat("語", 30)
	h := &hostSession{cols: 40, rows: 6}
	var err error
	if h.term, err = newHostTerminal(40, 6, func([]byte) {}); err != nil {
		t.Fatal(err)
	}
	defer h.term.Close()
	full := strings.Repeat("f", 40)
	h.term.VTWrite([]byte(long + "\r\n" + full + "\r\nnext\r\n" + wide + "\r\n" + long + "\x1b[?7l"))
	got, err := newHostTerminal(40, 6, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	got.VTWrite([]byte(hostSnapshotReset + h.formatLocked(true, false)))
	if on, _ := got.Mode(gh.ModeWraparound); on {
		t.Error("the wrapping a program turned off is on")
	}
	got.VTWrite([]byte("\x1b[?7h")) // without it nothing wraps anew
	if err := got.Resize(200, 6, 8, 16); err != nil {
		t.Fatal(err)
	}
	want := []string{long, full, "next", wide, long}
	for i, r := range rowsOf(t, got) {
		if r = strings.TrimSuffix(strings.ReplaceAll(r, "語 ", "語"), "|false"); i >= len(want) || r != want[i] {
			t.Errorf("line %d is %q", i, r)
		}
	}
}

func BenchmarkAttachHistory(b *testing.B) {
	h := &hostSession{cols: 200, rows: 50}
	var err error
	if h.term, err = newHostTerminal(200, 50, func([]byte) {}); err != nil {
		b.Fatal(err)
	}
	defer h.term.Close()
	for i := range 6000 {
		h.term.VTWrite(fmt.Appendf(nil, "\x1b[3%dm%d %s\r\n", i%8, i, strings.Repeat("word ", i%70)))
	}
	b.Run("screen", func(b *testing.B) {
		for b.Loop() {
			h.formatLocked(true, true)
		}
	})
	b.Run("history", func(b *testing.B) {
		for b.Loop() {
			h.formatLocked(true, false)
		}
	})
}
