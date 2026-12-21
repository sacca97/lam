//go:build gui

package app

// systemPaste reads the clipboard with wl-paste, off the UI goroutine, and
// hands its text to to on it. It reports false where the toolkit reads it.
func (g *guiApp) systemPaste(to func([]byte)) bool {
	if !g.wlPaste {
		return false
	}
	go func() {
		g.wlCopy.wait() // what was copied just now is what is pasted
		data, err := readWaylandClipboard()
		if err != nil || len(data) == 0 {
			return // no text on the clipboard: nothing to paste
		}
		g.onUI(func() { to(data) })
	}()
	return true
}

// systemCopy copies text with wl-copy, off the UI goroutine. It reports
// false where the toolkit writes the clipboard. Only one of the two may: the
// last to finish has the clipboard.
func (g *guiApp) systemCopy(text string) bool {
	if g.wlPaste {
		g.wlCopy.write(text)
	}
	return g.wlPaste
}

// copySelection copies what was selected in a pane, and says so once it is
// on the clipboard. It reports false where the toolkit is to copy it.
func (g *guiApp) copySelection(text string) bool {
	if !g.wlPaste {
		g.sayCopied()
		return false
	}
	g.copyMu.Lock()
	g.copySelected = &text
	g.copyMu.Unlock()
	return g.systemCopy(text)
}

// writeWayland makes a copy for wlCopy, and leaves one wl-copy refuses to
// the toolkit, with the next frame.
func (g *guiApp) writeWayland(text string) bool {
	if copyToSystemClipboard(text) {
		g.copyMu.Lock()
		selected := g.copySelected != nil && *g.copySelected == text
		g.copySelected = nil
		g.copyMu.Unlock()
		if selected {
			g.onUI(g.sayCopied)
		}
		return true
	}
	g.copyMu.Lock()
	g.copyFailed = &text
	g.copyMu.Unlock()
	g.wake()
	return false
}
