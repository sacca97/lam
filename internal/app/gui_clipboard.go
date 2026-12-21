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

// writeWayland makes a copy for wlCopy, and leaves one wl-copy refuses to
// the toolkit, with the next frame.
func (g *guiApp) writeWayland(text string) bool {
	if copyToSystemClipboard(text) {
		return true
	}
	g.copyMu.Lock()
	g.copyFailed = &text
	g.copyMu.Unlock()
	g.wake()
	return false
}
