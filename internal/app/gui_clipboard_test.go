//go:build gui

package app

import (
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
)

// On Wayland a selection and a program's copy both go to wl-copy and not to
// the toolkit too, a paste waits for them, and the toolkit takes over only
// when wl-copy fails.
func TestGUICopiesWithWlCopyAlone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	clip, wlCopy := filepath.Join(dir, "clip"), filepath.Join(dir, "wl-copy")
	// Like the real one it leaves a child behind that serves the copy.
	if err := os.WriteFile(wlCopy, []byte("#!/bin/sh\n/bin/sleep 0.05\n/bin/cat >"+clip+"\n/bin/sleep 2 &\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := readWaylandClipboard
	readWaylandClipboard = func() ([]byte, error) { return os.ReadFile(clip) }
	defer func() { readWaylandClipboard = old }()

	g := newTestApp(t, testPane(t, 80, 24))
	g.wlPaste, g.wlCopy.copy = true, g.writeWayland
	d := &guiDriver{t: t, g: g}
	d.frame()
	toolkit := func() string {
		if _, data, ok := d.router.WriteClipboard(); ok {
			return string(data)
		}
		return ""
	}
	pasted := func() string {
		got := make(chan string, 1)
		g.systemPaste(func(b []byte) { got <- string(b) })
		waitUntil(t, "the paste", func() bool { g.runUITasks(); return len(got) > 0 })
		return <-got
	}
	v := g.focusedPane().view
	v.pane.em.Write([]byte("hello world"))
	v.update()
	gtx := layout.Context{Ops: new(op.Ops), Now: time.Now()}
	for range 3 { // a triple click: the line
		v.beginSelection(gtx, image.Pt(1, 0), 0)
	}
	v.copySelection(gtx)
	if got := pasted(); got != "hello world" {
		t.Errorf("a selection pasted %q", got)
	}
	if len(g.toasts) != 1 || g.toasts[0].text != "Copied" {
		t.Errorf("after a selection the window says %+v", g.toasts)
	}
	g.toasts = nil
	programCopy("from the program")
	d.frame()
	if got := pasted(); got != "from the program" {
		t.Errorf("a program's copy pasted %q", got)
	}
	if len(g.toasts) != 0 {
		t.Errorf("a program's copy says %+v", g.toasts)
	}
	if got := toolkit(); got != "" {
		t.Errorf("the toolkit copied %q too", got)
	}
	if err := os.WriteFile(wlCopy, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	programCopy("another way")
	d.frame()
	g.wlCopy.wait()
	d.frame()
	if got := toolkit(); got != "another way" {
		t.Errorf("with wl-copy failing the toolkit copied %q", got)
	}
}

// In an agent that takes the mouse a drag selects and copies without the
// agent seeing it, and a click still reaches it. Another program gets both.
func TestGUISelectingInAnAgentThatTakesTheMouse(t *testing.T) {
	input := make(chan string, 64)
	e, stop, err := newEmbedded("t", 80, 24, newDirtyFlag(), func(b []byte) { input <- string(b) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	g := newTestApp(t, e)
	d := &guiDriver{t: t, g: g}
	d.frame()
	v := g.focusedPane().view
	var copied []string
	v.writeClipboard = func(s string) bool { copied = append(copied, s); return true }
	agent := true
	v.agentInFront = func() bool { return agent }
	e.em.Write([]byte("\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[Hhello world"))
	v.update()
	gtx := layout.Context{Ops: new(op.Ops), Now: time.Now()}
	mouse := func(kind pointer.Kind, col int) {
		pos := f32.Pt((float32(col)+0.5)*float32(v.font.cellW), float32(v.font.cellH)/2)
		v.pointerEvent(gtx, pointer.Event{Kind: kind, Position: pos, Buttons: pointer.ButtonPrimary}, image.Pt(800, 480))
	}
	sent := func() (s string) {
		for {
			select {
			case b := <-input:
				s += b
			case <-time.After(100 * time.Millisecond):
				return s
			}
		}
	}
	sent()
	dragged := func() {
		mouse(pointer.Press, 0)
		mouse(pointer.Drag, 0)
		mouse(pointer.Drag, 4)
		mouse(pointer.Release, 4)
	}
	dragged()
	if got := sent(); got != "" || len(copied) != 1 || copied[0] != "hello" {
		t.Fatalf("a drag copied %q and sent %q", copied, got)
	}
	mouse(pointer.Press, 2)
	mouse(pointer.Release, 2)
	if got := sent(); got != "\x1b[<0;3;1M\x1b[<0;3;1m" || len(copied) != 1 || v.sel.active {
		t.Errorf("a click sent %q, copied %q", got, copied[1:])
	}
	agent = false
	dragged()
	if got := sent(); got == "" || len(copied) != 1 {
		t.Errorf("a drag in another program sent %q, copied %q", got, copied[1:])
	}
}
