package app

import (
	"fmt"
	"strings"
	"testing"

	gh "go.mitchellh.com/libghostty"
)

// placed lists the pictures on a terminal's screen as "id size @col,row".
func placed(t *testing.T, term *gh.Terminal) []string {
	t.Helper()
	rs, err := gh.NewRenderState()
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.Update(term); err != nil {
		t.Fatal(err)
	}
	it, err := gh.NewRenderStateImageIterator()
	if err != nil {
		t.Fatal(err)
	}
	defer it.Close()
	if err := rs.ImageIterator(it); err != nil {
		t.Fatal(err)
	}
	var out []string
	for it.Next() {
		i, err := it.Info()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %dx%d @%d,%d of %d+%d", i.ImageID, i.PixelWidth, i.PixelHeight, i.ViewportCol, i.ViewportRow, i.SourceY, i.SourceHeight))
	}
	return out
}

// A window that attaches gets the pictures on the screen where they are,
// also one whose top has scrolled off, and the cursor where it was.
func TestAttachDrawsPictures(t *testing.T) {
	term, err := newHostTerminal(40, 10, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	h := &hostSession{term: term, cols: 40, rows: 10}
	defer term.Close()
	px := &gh.KittyGraphicsImageInfo{ID: 7, Width: 16, Height: 64}
	var b strings.Builder
	writeImage(&b, px, make([]byte, 16*64*4))
	term.VTWrite([]byte(b.String() + "one\r\n\x1b[3;5H\x1b_Ga=p,q=2,i=7,p=1,C=1\x1b\\\x1b[9;2Hx"))
	check := func(want string) {
		t.Helper()
		if got := placed(t, term); len(got) != 1 || got[0] != want {
			t.Fatalf("on the host: %q, want %q", got, want)
		}
		other, err := newTermEmu(40, 10, termCallbacks{})
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		other.Write([]byte(h.formatLocked(true, true)))
		got := placed(t, other.term)
		cut := strings.Contains(want, "@4,-")
		if cut {
			want = "7 16x32 @4,0 of 32+32"
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("in the window: %q, want %q", got, want)
		}
		x1, _ := term.CursorX()
		y1, _ := term.CursorY()
		x2, _ := other.term.CursorX()
		y2, _ := other.term.CursorY()
		if x1 != x2 || y1 != y2 {
			t.Errorf("cursor at %d,%d, want %d,%d", x2, y2, x1, y1)
		}
	}
	check("7 16x64 @4,2 of 0+64")
	term.VTWrite([]byte("\r\n\n\n\n\n"))
	check("7 16x64 @4,-2 of 0+64")
}

// Programs ask whether pictures can be shown, and get their answer from the
// host.
func TestHostSpeaksKittyGraphics(t *testing.T) {
	var got []byte
	term, err := newHostTerminal(40, 10, func(b []byte) { got = append(got, b...) })
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	term.VTWrite([]byte("\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\"))
	if !strings.Contains(string(got), "i=31;OK") {
		t.Errorf("graphics query: %q", got)
	}
	got = nil
	term.VTWrite([]byte("\x1b[16t"))
	if want := "\x1b[6;16;8t"; string(got) != want {
		t.Errorf("cell size: %q, want %q", got, want)
	}
}

// Links a program named (OSC 8) still go where they went after attaching.
func TestAttachKeepsNamedLinks(t *testing.T) {
	term, err := newHostTerminal(40, 5, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	h := &hostSession{term: term, cols: 40, rows: 5}
	term.VTWrite([]byte("see \x1b]8;;https://example.com/x\x1b\\here\x1b]8;;\x1b\\ now"))
	other, err := newTermEmu(40, 5, termCallbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.Write([]byte(h.formatLocked(true, true)))
	for x, want := range map[int]string{0: "", 4: "https://example.com/x", 7: "https://example.com/x", 8: ""} {
		ref, err := other.term.GridRef(gh.Point{Tag: gh.PointTagActive, X: uint16(x)})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := ref.HyperlinkURI(); got != want {
			t.Errorf("column %d: %q, want %q", x, got, want)
		}
	}
}
