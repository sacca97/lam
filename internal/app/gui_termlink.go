//go:build gui

package app

import (
	"os/exec"
	"strings"
)

// Ctrl+click (⌘+click on a Mac) on a web address in a terminal opens the
// browser. With the key held, the link under the pointer is underlined.

// termLink is a link found in a row: what it names and the columns it covers.
type termLink struct {
	tok    string
	lo, hi int
}

// isWebLink is whether tok is an address for the browser.
func isWebLink(tok string) bool {
	for _, p := range []string{"http://", "https://", "mailto:"} {
		if len(tok) > len(p) && strings.EqualFold(tok[:len(p)], p) {
			return true
		}
	}
	return false
}

// linkAtCells is the web address under column x of a terminal row's cells,
// without the punctuation a sentence puts after it.
func linkAtCells(cells []termCell, x int) (termLink, bool) {
	if x < 0 || x >= len(cells) {
		return termLink{}, false
	}
	blank := func(i int) bool {
		if cells[i].skip {
			return false
		}
		c := cells[i].text
		return c == "" || strings.TrimSpace(c) == "" || strings.ContainsAny(c, "\"'<>|`")
	}
	if blank(x) {
		return termLink{}, false
	}
	lo, hi := x, x
	for lo > 0 && !blank(lo-1) {
		lo--
	}
	for hi+1 < len(cells) && !blank(hi+1) {
		hi++
	}
	var sb strings.Builder
	sb.Grow(hi - lo + 1)
	for i := lo; i <= hi; i++ {
		if !cells[i].skip {
			sb.WriteString(cells[i].text)
		}
	}
	tok := sb.String()
	if !isWebLink(tok) {
		return termLink{}, false
	}
	for hi > lo {
		c := cells[hi]
		if c.skip {
			hi--
			continue
		}
		if strings.ContainsAny(c.text, ".,;:!?") ||
			c.text == ")" && strings.Count(tok, ")") > strings.Count(tok, "(") ||
			c.text == "]" && strings.Count(tok, "]") > strings.Count(tok, "[") {
			tok = strings.TrimSuffix(tok, c.text)
			hi--
			continue
		}
		break
	}
	if x <= hi {
		return termLink{tok, lo, hi}, true
	}
	return termLink{}, false
}

// linkAtCell is the link under a cell of the view, if there is one.
func (v *termView) linkAtCell(cell, row int) (termLink, bool) {
	if row+1 < 0 || row+1 >= len(v.lines) {
		return termLink{}, false
	}
	return linkAtCells(v.lines[row+1].cells, cell)
}

// openTerminalLink opens a clicked web address in the browser.
func (g *guiApp) openTerminalLink(tok string) bool {
	if isWebLink(tok) {
		openInBrowser(tok)
		return true
	}
	return false
}

func openInBrowser(dest string) {
	name := "xdg-open"
	if guiMac {
		name = "open"
	}
	cmd := exec.Command(name, dest)
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}
