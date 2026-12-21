//go:build gui

package app

import (
	"strings"
	"testing"
)

func TestPreviewDocKinds(t *testing.T) {
	for _, c := range []struct {
		name, data string
		kind       previewKind
		lines      int
	}{
		{"/a.md", "# hi\r\nthere\r\n", previewMarkdown, 2},
		{"/a.go", "package a\n", previewText, 1},
		{"/a", "\x7fELF\x00\x00", previewBinary, 0},
		{"/a.txt", "", previewText, 1},
	} {
		d, err := newPreviewDoc(fileInfo{Path: c.name, Size: int64(len(c.data))}, []byte(c.data))
		if err != nil || d.kind != c.kind || len(d.lines) != c.lines {
			t.Errorf("%s: %v kind %d, %d lines", c.name, err, d.kind, len(d.lines))
		}
	}
	d, _ := newPreviewDoc(fileInfo{Path: "/a.txt", Size: 100}, []byte("caff\xc3"))
	if d.data != "caff" || !d.cut {
		t.Errorf("a cut text is %q", d.data)
	}
}

func TestWrapRows(t *testing.T) {
	lines := []string{"", "abcdefgh", "\tab", "日本語"}
	for _, r := range [][]textRow{wrapRows(lines, 5)} {
		at := map[int]int{}
		for _, row := range r {
			if row.from != at[row.line] || row.to < row.from {
				t.Fatalf("rows leave a gap: %+v", r)
			}
			at[row.line] = row.to
		}
		for i, l := range lines {
			if at[i] != len(l) {
				t.Errorf("line %d ends at %d, not %d", i, at[i], len(l))
			}
		}
	}
}

// Copying joins the pieces, so the colours must cover every byte.
func TestHighlightCoversLines(t *testing.T) {
	src := "package a // x\n/* one\ntwo */ var s = \"a\\\"b\" + `raw\nraw` + 0x1f\n\nfunc é() {}\n# '\n'''x\n"
	lines := strings.Split(src, "\n")
	for name, l := range languages {
		spans := l.highlight(lines)
		if len(spans) != len(lines) {
			t.Fatalf("%s: %d lines coloured of %d", name, len(spans), len(lines))
		}
		for i, line := range lines {
			at := 0
			for _, sp := range spans[i] {
				if sp.from != at || sp.to <= sp.from {
					t.Fatalf("%s line %d: spans %+v", name, i, spans[i])
				}
				at = sp.to
			}
			if at != len(line) {
				t.Fatalf("%s line %d: covered to %d of %d", name, i, at, len(line))
			}
		}
	}
	kinds := map[synKind]string{}
	for _, sp := range languageOf("a.go").highlight([]string{`return "x" + 12 // c`})[0] {
		kinds[sp.kind] = `return "x" + 12 // c`[sp.from:sp.to]
	}
	if kinds[synKeyword] != "return" || kinds[synString] != `"x"` || kinds[synNumber] != "12" || kinds[synComment] != "// c" {
		t.Errorf("go is coloured %q", kinds)
	}
}

func TestPreviewFindAndCopy(t *testing.T) {
	g := &guiApp{}
	g.docFonts.shaper = newDocShaper(false)
	d, _ := newPreviewDoc(fileInfo{Path: "/a.txt"}, []byte("one Path\nlong long line\npath"))
	p := &previewPane{doc: d, finding: true, rowH: 10, viewH: 100}
	p.rows = wrapRows(d.lines, 6)
	p.find.set("PATH")
	p.search()
	if len(p.hits) != 2 || p.hits[0] != (findHit{0, 4, 8}) || p.hits[1] != (findHit{2, 0, 4}) {
		t.Errorf("hits %+v", p.hits)
	}
	if p.step(-1); p.hit != 1 {
		t.Errorf("back from the first match goes to %d", p.hit)
	}
	p.selectAll()
	if got := p.selectedText(g); got != d.data {
		t.Errorf("copied %q", got)
	}
}

func TestMarkdownCopiesCodeAsItIs(t *testing.T) {
	g := &guiApp{}
	g.docFonts.shaper = newDocShaper(false)
	code := "func main() {\n    fmt.Println(\"hello\")\n}"
	d, _ := newPreviewDoc(fileInfo{Path: "/a.md"}, []byte("```go\n"+code+"\n```\n"))
	p := &previewPane{doc: d}
	p.md = layoutMarkdown([]byte(d.data), 700, 15, func(s string, size float32, b, i, m bool) float32 { return g.docShape(s, size, b, i, m).w })
	p.selectAll()
	if got := strings.TrimSpace(p.selectedText(g)); got != code {
		t.Errorf("copied %q", got)
	}
}
