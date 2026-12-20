//go:build gui

package app

import "gioui.org/layout"

// systemPaste reads the clipboard with wl-paste, off the UI goroutine, and
// hands its text to to on it. It reports false where the toolkit reads it.
func (g *guiApp) systemPaste(to func([]byte)) bool {
	if !g.wlPaste {
		return false
	}
	go func() {
		data, err := readWaylandClipboard()
		if err != nil || len(data) == 0 {
			return // no text on the clipboard: nothing to paste
		}
		g.onUI(func() { to(data) })
	}()
	return true
}

// copyIfSelected copies the focused pane's selection, if it has one, and
// clears it: a second Ctrl+C goes to the program.
func (g *guiApp) copyIfSelected(gtx layout.Context) bool {
	v := g.focusedView()
	if v == nil || v.selectionText() == "" {
		return false
	}
	v.copySelection(gtx)
	v.clearSelection()
	return true
}
