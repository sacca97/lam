//go:build gui

package app

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// benchWindow lays the whole window out, as each frame does.
type benchWindow struct {
	g      *guiApp
	router input.Router
	ops    op.Ops
}

func newBenchWindow(b *testing.B) *benchWindow {
	bt := newBenchTerm(b)
	bt.fill(0)
	return &benchWindow{g: bt.g}
}

func (w *benchWindow) frame() {
	w.ops.Reset()
	w.g.layout(layout.Context{
		Ops: &w.ops, Now: time.Now(), Source: w.router.Source(),
		Constraints: layout.Exact(image.Pt(1600, 1000)), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
	})
	w.router.Frame(&w.ops)
}

func (w *benchWindow) run(b *testing.B) {
	w.frame()
	w.frame()
	b.ReportAllocs()
	for b.Loop() {
		w.frame()
	}
}

// BenchmarkWindowFrame is a frame of the whole window with nothing new in it.
func BenchmarkWindowFrame(b *testing.B) { newBenchWindow(b).run(b) }

// BenchmarkSettingsFrame is one with the settings open.
func BenchmarkSettingsFrame(b *testing.B) {
	w := newBenchWindow(b)
	w.g.openSettingsAt(pageKeyboard)
	w.run(b)
}

// BenchmarkPreviewFrame is one with a long Markdown file open.
func BenchmarkPreviewFrame(b *testing.B) {
	w := newBenchWindow(b)
	file := filepath.Join(b.TempDir(), "a.md")
	if err := os.WriteFile(file, []byte(benchMarkdown), 0o600); err != nil {
		b.Fatal(err)
	}
	w.g.openPreview(w.g.selected, file, 0)
	for end := time.Now().Add(10 * time.Second); w.g.preview.doc == nil; time.Sleep(time.Millisecond) {
		if w.g.runUITasks(); time.Now().After(end) {
			b.Fatal("the file was not read")
		}
	}
	w.run(b)
}

// BenchmarkPreviewOpen reads and lays out a file for the preview.
func BenchmarkPreviewOpen(b *testing.B) {
	source := strings.Repeat("func value(n int) string { return \"n\" } // some words\n", 5000)
	for _, f := range []struct{ name, path, text string }{
		{"Markdown", "/a.md", benchMarkdown}, {"Go", "/a.go", source},
	} {
		b.Run(f.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := newPreviewDoc(fileInfo{Path: f.path, Size: int64(len(f.text))}, []byte(f.text)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

var benchMarkdown = func() string {
	var s strings.Builder
	for i := range 300 {
		fmt.Fprintf(&s, "## Section %d\n\nSome *words* with `code` and a [link](https://example.com/%d).\n\n- one\n- two\n\n```go\nfunc f%d() {}\n```\n\n", i, i, i)
	}
	return s.String()
}()
