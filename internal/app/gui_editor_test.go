//go:build gui

package app

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
)

func editing(t *testing.T, name, text string) (*guiApp, *previewPane) {
	t.Helper()
	d, err := newPreviewDoc(fileInfo{Path: name, Size: int64(len(text))}, []byte(text))
	if err != nil || !d.editable {
		t.Fatalf("%s: %v %q", name, err, d.why)
	}
	g := &guiApp{dirty: newDirtyFlag()}
	g.docFonts.shaper = newDocShaper(false)
	p := &previewPane{path: name, raw: true, rowCols: 80, rowH: 10, viewH: 200}
	g.preview = p
	p.arrive(g, d, nil)
	return g, p
}

func pressKey(g *guiApp, p *previewPane, name key.Name, mods key.Modifiers) {
	p.key(g, layout.Context{Ops: new(op.Ops)}, key.Event{Name: name, Modifiers: mods, State: key.Press})
}

// Whatever is done to a text, its colours are those of the text as it is, and
// taking everything back gives what it was, step by step.
func TestEditsAndUndoAgree(t *testing.T) {
	src := "package a // x\n/* one\ntwo */ var s = \"a\"\n\nfunc é() {\n\treturn `raw\nraw`\n}\n日本語"
	bits := []string{"a", "é", "\n", "/*", "*/", "`", "", "x\ny\nz", "\t", "\"", "日", " "}
	rnd := rand.New(rand.NewPCG(1, 2))
	for round := range 60 {
		_, p := editing(t, "/a.go", src)
		p.code.problems = []problem{{docPos{2, 1}, docPos{4, 3}, 1, "x"}}
		at := func() docPos { return p.doc.clamp(docPos{rnd.IntN(len(p.doc.lines)), rnd.IntN(24)}) }
		was := []string{src}
		check := func() {
			t.Helper()
			if want := p.doc.lang.highlight(p.doc.lines); !reflect.DeepEqual(want, p.doc.spans) {
				t.Fatalf("round %d: colours of %q\n%v\n%v", round, p.doc.text(), p.doc.spans, want)
			}
			for _, q := range []docPos{p.selA, p.selB, p.code.problems[0].from, p.code.problems[0].to} {
				if p.doc.clamp(q) != q {
					t.Fatalf("round %d: %v is not in %q", round, q, p.doc.text())
				}
			}
		}
		for range 40 {
			n := len(p.ed.undo)
			switch rnd.IntN(9) {
			case 0:
				p.selA, p.selB = at(), at()
				p.indent(rnd.IntN(2) == 0)
			case 1:
				p.selA, p.selB = at(), at()
				p.comment()
			case 2:
				p.selA, p.selB = at(), at()
				p.moveLines(rnd.IntN(2)*2 - 1)
			case 3:
				l := strings.Split(p.doc.text(), "\n")
				i := rnd.IntN(len(l))
				l[i] += "!"
				p.setText(strings.Join(append(l[:i:i], l[min(len(l), i+rnd.IntN(3)):]...), "\n"))
			case 4:
				p.selA = at()
				p.selB = p.selA
				p.newLine()
			default:
				p.replace(at(), at(), bits[rnd.IntN(len(bits))])
			}
			check()
			if len(p.ed.undo) > n {
				was = append(was, p.doc.text())
			}
		}
		last := p.doc.text()
		for i := len(was) - 2; i >= 0; i-- {
			p.undone(false)
			check()
			if p.doc.text() != was[i] {
				t.Fatalf("round %d: back to %q, not %q", round, p.doc.text(), was[i])
			}
		}
		if p.dirty() {
			t.Fatal("all is taken back, and it says there is something to save")
		}
		for range was {
			p.undone(true)
			check()
		}
		if p.doc.text() != last {
			t.Fatalf("round %d: done again it is %q, not %q", round, p.doc.text(), last)
		}
	}
}

func TestFilesAreSavedAsTheyWere(t *testing.T) {
	for _, s := range []string{"", "a", "a\n", "a\n\n", "a\r\nb\r\n", "a\r\nb\n", "\uFEFFa\r\n", "a\rb", "\n"} {
		d, _ := newPreviewDoc(fileInfo{Path: "/a.txt", Size: int64(len(s))}, []byte(s))
		if !d.editable || string(d.bytes()) != s {
			t.Errorf("%q would be saved as %q", s, d.bytes())
		}
	}
	for _, s := range []string{"a\xffb", "\xe9t\xe9"} {
		if d, _ := newPreviewDoc(fileInfo{Path: "/a.txt", Size: int64(len(s))}, []byte(s)); d.editable {
			t.Errorf("%q would be saved as %q", s, d.bytes())
		}
	}
}

func TestEditorKeys(t *testing.T) {
	g, p := editing(t, "/a.go", "func a() {\n\tone two\n}\n")
	do := func(name key.Name, mods key.Modifiers) { pressKey(g, p, name, mods) }
	want := func(text string, at docPos) {
		t.Helper()
		if p.doc.text() != text || p.selB != at {
			t.Fatalf("%q, caret %v; not %q, %v", p.doc.text(), p.selB, text, at)
		}
	}
	do(key.NameEnd, 0)
	do(key.NameReturn, 0)
	want("func a() {\n\t\n\tone two\n}\n", docPos{1, 1})
	for _, r := range "x (" {
		p.text(string(r))
	}
	want("func a() {\n\tx (\n\tone two\n}\n", docPos{1, 4})
	do("Z", cmdMod)
	do("Z", cmdMod)
	do("Z", cmdMod)
	want("func a() {\n\tone two\n}\n", docPos{0, 10})
	do(key.NameDownArrow, 0)
	do(key.NameHome, 0)
	do(key.NameHome, 0)
	want("func a() {\n\tone two\n}\n", docPos{1, 0})
	do(key.NameRightArrow, 0)
	do(key.NameRightArrow, wordMod|key.ModShift)
	if s := p.selectedText(g); s != "one " {
		t.Errorf("selected %q", s)
	}
	p.text("1")
	want("func a() {\n\t1two\n}\n", docPos{1, 2})
	do(key.NameDeleteBackward, wordMod)
	want("func a() {\n\ttwo\n}\n", docPos{1, 1})
	do("/", cmdMod)
	if p.doc.lines[1] != "\t// two" {
		t.Errorf("commented %q", p.doc.lines[1])
	}
	do("/", cmdMod)
	want("func a() {\n\ttwo\n}\n", docPos{1, 1})
	p.selectAll()
	p.text("a\r\nb")
	want("a\nb", docPos{1, 1})

	p.replacing, p.finding = true, true
	p.selectAll()
	p.text("Ab ab cab")
	p.find.set("AB")
	p.with.set("ab-")
	p.wrap()
	p.search()
	p.replaceHit(true)
	if p.doc.text() != "ab- ab- cab-" {
		t.Errorf("replaced %q", p.doc.text())
	}
	p.undone(false)
	if p.doc.text() != "Ab ab cab" {
		t.Errorf("one undo leaves %q", p.doc.text())
	}
	p.search()
	p.hit = 1
	p.showHit()
	p.replaceHit(false)
	if p.doc.text() != "Ab ab- cab" || p.selectedText(g) != "ab" {
		t.Errorf("replaced one: %q, then at %q", p.doc.text(), p.selectedText(g))
	}
}

func TestCaretStepsOverWholeCharacters(t *testing.T) {
	line := "ae\u0301👨‍👩‍👧z"
	d := &previewDoc{lines: []string{line}}
	var right, left []int
	for at := (docPos{}); at.off < len(line); {
		at = d.stepRight(at)
		right = append(right, at.off)
	}
	for at := (docPos{0, len(line)}); at.off > 0; {
		left = append([]int{at.off}, left...)
		at = d.stepLeft(at)
	}
	if len(right) != 4 || !reflect.DeepEqual(left, right) {
		t.Errorf("right %v, left %v", right, left)
	}
}

func TestMergeLines(t *testing.T) {
	sp := func(s string) []string { return strings.Split(s, "") }
	for _, c := range []struct {
		base, mine, theirs, want string
		clashes                  int
	}{
		{"abcdef", "aXcdef", "abcdYf", "aXcdYf", 0},
		{"abcdef", "abcdef", "ace", "ace", 0},
		{"abc", "Zabc", "abcQ", "ZabcQ", 0},
		{"abc", "aXc", "aXc", "aXc", 0},
		{"", "a", "", "a", 0},
	} {
		got, n := mergeLines(sp(c.base), sp(c.mine), sp(c.theirs))
		if strings.Join(got, "") != c.want || n != c.clashes {
			t.Errorf("%+v gives %q, %d", c, got, n)
		}
	}
	got, n := mergeLines(sp("abc"), sp("aXc"), sp("aYc"))
	if want := "a|<<<<<<< yours|X|=======|Y|>>>>>>> on disk|c"; strings.Join(got, "|") != want || n != 1 {
		t.Errorf("a clash gives %q", got)
	}
	rnd := rand.New(rand.NewPCG(3, 4))
	for range 3000 {
		mk := func(n int) []string {
			s := make([]string, rnd.IntN(n))
			for i := range s {
				s[i] = string(rune('a' + rnd.IntN(4)))
			}
			return s
		}
		base, other := mk(9), mk(9)
		same := func(a, b []string) bool { return strings.Join(a, " ") == strings.Join(b, " ") }
		if got, n := mergeLines(base, other, base); n != 0 || !same(got, other) {
			t.Fatalf("%v and %v give %v", base, other, got)
		}
		if got, n := mergeLines(base, base, other); n != 0 || !same(got, other) {
			t.Fatalf("%v and %v give %v", base, other, got)
		}
	}
}

func TestPlacesOfTheProtocol(t *testing.T) {
	lines := []string{"aé𝒳z", ""}
	for _, enc := range []string{encUTF8, encUTF16} {
		for off := range lines[0] {
			at := docPos{0, off}
			if got := docAt(lines, lspPos(lines, at, enc), enc); got != at {
				t.Errorf("%s: %v came back as %v", enc, at, got)
			}
		}
	}
	if p := lspPos(lines, docPos{0, len("aé𝒳")}, encUTF16); p.Character != 4 {
		t.Errorf("the letter outside the first plane counts %d", p.Character)
	}
	e := func(l1, c1, l2, c2 int, s string) lspTextEdit {
		return lspTextEdit{Range: lspRange{lspPosition{l1, c1}, lspPosition{l2, c2}}, NewText: s}
	}
	got, err := withEdits([]string{"one", "two", ""}, []lspTextEdit{e(1, 0, 1, 3, "2"), e(0, 0, 0, 0, "zero\n"), e(9, 0, 9, 0, "end")}, encUTF16)
	if err != nil || got != "zero\none\n2\nend" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := withEdits([]string{"one"}, []lspTextEdit{e(0, 0, 0, 2, ""), e(0, 1, 0, 3, "")}, encUTF16); err == nil {
		t.Error("changes of the same place were made")
	}
}

func TestCommandWords(t *testing.T) {
	got := commandWords(`a  "b c" 'd "e' f\ g "" {file}`)
	if want := []string{"a", "b c", `d "e`, "f g", "", "{file}"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	seen := map[string]bool{}
	for _, s := range toolSets {
		for _, k := range strings.Fields(s.kinds) {
			if seen[k] {
				t.Errorf("%s is there twice", k)
			}
			seen[k] = true
		}
	}
}

// opened is a file opened as the window does it, on this machine.
func opened(t *testing.T, file string, allow bool) (*guiApp, *previewPane) {
	t.Helper()
	g := newTestApp(t, testPane(t, 80, 24))
	g.settings.EditorProjects = map[string]bool{}
	g.openPreview(g.selected, file, 0)
	p := g.preview
	until(t, g, "the file is read", func() bool { return p.doc != nil })
	p.raw = true
	if allow && p.asksTrust(g) {
		p.trust(g, true)
	}
	t.Cleanup(func() { g.stopServers(); flushDrafts() })
	return g, p
}

func until(t *testing.T, g *guiApp, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(40 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		g.runUITasks()
		if time.Now().After(end) {
			said := []string{}
			for _, m := range g.toasts {
				said = append(said, m.text)
			}
			err := ""
			if g.preview != nil {
				err = g.preview.err
			}
			t.Fatalf("it never came to: %s; said %q, %s", what, said, err)
		}
	}
}

func TestEditingAFileOthersChange(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "a.txt")
	putFile(t, file, "one\ntwo\nthree\n")
	disk := func() string { b, _ := os.ReadFile(file); return string(b) }
	g, p := opened(t, file, false)

	p.text("1 ")
	p.save(g, nil)
	until(t, g, "saved", func() bool { return !p.dirty() })
	if disk() != "1 one\ntwo\nthree\n" {
		t.Fatalf("saved %q", disk())
	}

	// Changed by another with nothing typed: it is followed, the caret stays.
	p.setCaret(docPos{2, 3})
	putFile(t, file, "zero\n1 one\ntwo\nthree\n")
	p.load(g)
	until(t, g, "followed", func() bool { return len(p.doc.lines) == 5 })
	if p.selB != (docPos{3, 3}) || p.dirty() {
		t.Errorf("caret at %v", p.selB)
	}

	// Changed by both: saving asks, and both can be had.
	p.text("X")
	putFile(t, file, "ZERO\n1 one\ntwo\nthree\n")
	p.save(g, nil)
	until(t, g, "asked", func() bool { return p.ed.theirs != nil })
	if disk() != "ZERO\n1 one\ntwo\nthree\n" {
		t.Fatalf("the other's change was overwritten: %q", disk())
	}
	p.merge(g)
	if got := p.doc.text(); got != "ZERO\n1 one\ntwo\nthrXee\n" {
		t.Fatalf("together: %q", got)
	}
	p.save(g, nil)
	until(t, g, "saved both", func() bool { return !p.dirty() })
	if disk() != "ZERO\n1 one\ntwo\nthrXee\n" {
		t.Fatalf("saved %q", disk())
	}

	// Closing asks; Cancel keeps all.
	p.text("Y")
	g.closePreview()
	if d, ok := g.overlay.(*unsavedDialog); !ok || g.preview != p {
		t.Fatal("closed without asking")
	} else {
		g.closeDialog()
		g.closePreview()
		g.overlay.(*unsavedDialog).confirm(g)
		_ = d
	}
	until(t, g, "closed", func() bool { return g.preview == nil })
	if !strings.Contains(disk(), "XYee") {
		t.Fatalf("closed with %q", disk())
	}

	// The window goes: what was not saved is back the next time.
	g.openPreview(g.selected, file, 0)
	p = g.preview
	until(t, g, "read", func() bool { return p.doc != nil })
	p.text("draft ")
	g.shutEditor()
	g2, q := opened(t, file, false)
	if !strings.HasPrefix(q.doc.text(), "draft ZERO") || !q.dirty() {
		t.Fatalf("back with %q", q.doc.text())
	}
	q.save(g2, nil)
	until(t, g2, "saved", func() bool { return !q.dirty() })
	flushDrafts()
	if left, _ := os.ReadDir(draftsDir()); len(left) > 0 {
		t.Error("the draft stayed")
	}

	// Deleted meanwhile: the second save writes it again.
	os.Remove(file)
	q.text("!")
	q.save(g2, nil)
	until(t, g2, "told", func() bool { return q.ed.force })
	q.save(g2, nil)
	until(t, g2, "written again", func() bool { return !q.dirty() })
	if disk() != q.doc.text() {
		t.Errorf("wrote %q", disk())
	}
}

func need(t *testing.T, tool string) {
	t.Helper()
	if _, err := exec.LookPath(tool); err != nil {
		t.Skip(tool + " is not installed")
	}
	if exec.Command(tool, "--version").Run() != nil {
		t.Skip(tool + " does not run")
	}
}

func TestNothingRunsUnasked(t *testing.T) {
	need(t, "clangd")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "a.c")
	putFile(t, file, "int x;\n")
	g, p := opened(t, file, false)
	if !p.asksTrust(g) || len(g.servers) > 0 || p.canFormat(g) {
		t.Error("a tool runs that was not allowed")
	}
	p.trust(g, false)
	if p.asksTrust(g) || len(g.servers) > 0 {
		t.Error("No is not taken for an answer")
	}
}

func TestClangd(t *testing.T) {
	need(t, "clangd")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	file := filepath.Join(dir, "a.c")
	putFile(t, filepath.Join(dir, "compile_commands.json"), fmt.Sprintf(`[{"directory":%q,"file":"a.c","arguments":["cc","-Wall","-c","a.c"]}]`, dir))
	putFile(t, filepath.Join(dir, "b.h"), "/** Adds é. */\nint add_numbers(int a, int b);\n")
	putFile(t, file, "#include \"b.h\"\nint main(void) {\n  /* 𝒳é */ return add_numbers(1, 2) + nope;\n}\n")
	g, p := opened(t, file, true)
	until(t, g, "an error", func() bool { return len(p.code.problems) > 0 })
	d := p.code.problems[0]
	if p.doc.slice(d.from, d.to) != "nope" || d.severity != 1 {
		t.Errorf("%+v is at %q", d, p.doc.slice(d.from, d.to))
	}
	p.replace(d.from, d.to, "0")
	until(t, g, "no error", func() bool { return len(p.code.problems) == 0 })

	line := p.doc.lines[2]
	p.setCaret(docPos{2, strings.Index(line, "return")})
	for _, r := range "add_nu" {
		p.text(string(r))
	}
	p.complete("")
	until(t, g, "a completion", func() bool { return p.code.comp != nil })
	pressKey(g, p, key.NameReturn, 0)
	if !strings.Contains(p.doc.lines[2], "add_numbers") || strings.Count(p.doc.lines[2], "add_numbers") != 2 {
		t.Errorf("completed to %q", p.doc.lines[2])
	}
	for p.dirty() {
		p.undone(false)
	}
	p.setCaret(docPos{2, strings.Index(line, "add_") + 2})
	p.askRename(g)
	rd := g.overlay.(*renameSymbolDialog)
	rd.field.set("plus")
	rd.confirm(g)
	until(t, g, "renamed", func() bool { return g.overlay == nil || rd.err != "" })
	if rd.err != "" {
		t.Fatal(rd.err)
	}
	h, _ := os.ReadFile(filepath.Join(dir, "b.h"))
	if !strings.Contains(string(h), "int plus(") || !strings.Contains(p.doc.lines[2], "return plus(1, 2)") {
		t.Errorf("renamed to %q and %q", h, p.doc.lines[2])
	}
	asked := time.Time{}
	until(t, g, "asked to save or gone there", func() bool {
		if time.Since(asked) > 500*time.Millisecond { // it reads the header again first
			asked = time.Now()
			p.goToDefinition(g, docPos{2, strings.Index(p.doc.lines[2], "plus")})
		}
		return g.overlay != nil || g.preview != p
	})
	g.overlay.(*unsavedDialog).confirm(g)
	until(t, g, "the definition", func() bool { return g.preview != p && g.preview.doc != nil })
	if q := g.preview; filepath.Base(q.path) != "b.h" || q.selB.item != 1 {
		t.Errorf("went to %s %v", q.path, q.selB)
	} else {
		q.goBack(g)
		if g.preview.path != file {
			t.Error("not back")
		}
	}
}

func TestTexlab(t *testing.T) {
	need(t, "texlab")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "a.tex")
	putFile(t, file, "\\documentclass{article}\n\\begin{document}\n\\section{One}\\label{sec:one}\n\n\\end{document}\n")
	g, p := opened(t, file, true)
	until(t, g, "texlab", func() bool { return p.code.srv.can("completionProvider") })
	p.setCaret(docPos{3, 0})
	for _, r := range `\ref{` {
		p.text(string(r))
	}
	p.complete("{")
	until(t, g, "labels", func() bool { return p.code.comp != nil })
	pressKey(g, p, key.NameTab, 0)
	if p.doc.lines[3] != `\ref{sec:one` {
		t.Errorf("completed to %q", p.doc.lines[3])
	}
	// The page follows what is typed.
	p.makePage(g)
	until(t, g, "the page", func() bool { return strings.Contains(p.doc.data, `\ref{sec:one`) })
}

func TestFormatters(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, c := range []struct{ tool, name, bad, good string }{
		{"gofmt", "a.go", "package a\nfunc  a( ) { }\nvar x =1\n", "package a\n\nfunc a() {}\n\nvar x = 1\n"},
		{"texres", "a.tex", "\\begin{itemize}\n\\item x\n\\end{itemize}\n", "\n\\begin{itemize}\n  \\item x\n\\end{itemize}\n"},
		{"black", "a.py", "x = [ 1,2 ]\n", "x = [1, 2]\n"},
		{"clang-format", "a.c", "int  x ;\n", "\nint x;\n"},
		{"rustfmt", "a.rs", "fn  a( ) { }\n", "fn a() {}\n"},
	} {
		t.Run(c.tool, func(t *testing.T) {
			if _, err := exec.LookPath(c.tool); err != nil {
				t.Skip("not installed")
			}
			if c.tool != "gofmt" {
				need(t, c.tool)
			}
			file := filepath.Join(t.TempDir(), c.name)
			putFile(t, file, c.bad)
			g, p := opened(t, file, false)
			g.settings.NoLanguageServers = true
			g.settings.FormatOnSave = true
			g.settings.EditorProjects[p.projectKey()] = true
			p.setCaret(docPos{0, 0})
			p.text("\n")
			p.save(g, nil)
			until(t, g, "saved", func() bool { return !p.dirty() && !p.ed.saving })
			if b, _ := os.ReadFile(file); string(b) != c.good {
				t.Errorf("saved %q: %s", b, p.ed.note)
			}
		})
	}
}

func BenchmarkTypingInALongFile(b *testing.B) {
	var src strings.Builder
	for i := range 40000 {
		fmt.Fprintf(&src, "\tvalue%d := compute(%d) // some words\n", i, i)
	}
	d, _ := newPreviewDoc(fileInfo{Path: "/a.go", Size: int64(src.Len())}, []byte(src.String()))
	p := &previewPane{doc: d, raw: true, rowCols: 100}
	p.startEditor()
	p.selB = docPos{20000, 3}
	p.selA = p.selB
	for b.Loop() {
		p.typeIn("x", true)
		p.wrap()
	}
}

func TestLinesBreakBetweenWords(t *testing.T) {
	line := "some words and averyveryverylongone here"
	got := []string{}
	for _, r := range wrapRows([]string{line}, 12) {
		got = append(got, line[r.from:r.to])
	}
	if strings.Join(got, "") != line {
		t.Errorf("%q", got)
	}
	if got[0] != "some words " {
		t.Errorf("a word is broken: %q", got)
	}
}

func TestMarkdownEscapes(t *testing.T) {
	g := &guiApp{}
	g.docFonts.shaper = newDocShaper(false)
	l := layoutMarkdown([]byte(`a \*b\* &amp; c`), 700, 15, func(s string, size float32, b, i, m bool) float32 { return g.docShape(s, size, b, i, m).w })
	var all []string
	for _, it := range l.Items {
		all = append(all, it.Text)
	}
	if s := strings.Join(all, " "); !strings.Contains(s, "*b*") || strings.Contains(s, `\`) || strings.Contains(s, "amp") {
		t.Errorf("shown as %q", s)
	}
}

func TestAFormatterThatHangsHoldsNoSave(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "a.zzz")
	putFile(t, file, "x\n")
	g, p := opened(t, file, false)
	g.settings.FormatOnSave = true
	g.settings.EditorProjects[p.projectKey()] = true
	p.code.tools.formatter = []string{"sleep", "8"}
	p.text("y")
	p.save(g, nil)
	until(t, g, "saved", func() bool { return !p.dirty() })
	if b, _ := os.ReadFile(file); string(b) != "yx\n" {
		t.Errorf("saved %q", b)
	}
}

// After any edit the rows and the colours are those of the text made anew.
func TestEditsKeepRowsAndColours(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	pieces := []string{"x", "\n", "\n\n\n", "\t", " ", "some words that are long enough to wrap", "/* open", "close */", "`", "\"text\"", "func f() int {\n\treturn 1\n}\n", "語", ""}
	src := strings.Repeat("func value(n int) string { return \"n\" } // some words\n\tx := 1\n\n", 20)
	d, err := newPreviewDoc(fileInfo{Path: "/a.go", Size: int64(len(src))}, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	p := &previewPane{doc: d, raw: true, rowCols: 24}
	p.startEditor()
	p.wrap()
	for n := range 3000 {
		at := func(line int) docPos {
			line = max(0, min(line, len(d.lines)-1))
			return docPos{line, r.IntN(len(d.lines[line]) + 1)}
		}
		from := at(r.IntN(len(d.lines)))
		p.selA, p.selB = from, from
		if r.IntN(3) == 0 {
			p.selB = at(from.item + r.IntN(5) - 2)
		}
		p.typeIn(pieces[r.IntN(len(pieces))], true)
		if want := wrapRows(d.lines, 24); !slices.Equal(p.rows, want) {
			t.Fatalf("edit %d: rows %v, want %v", n, p.rows, want)
		}
		want := d.lang.highlight(d.lines)
		for i := range want {
			if !slices.Equal(d.spans[i], want[i]) {
				t.Fatalf("edit %d: line %d %q is coloured %v, want %v", n, i, d.lines[i], d.spans[i], want[i])
			}
		}
	}
}
