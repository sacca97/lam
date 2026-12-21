//go:build gui

package app

import (
	"os/exec"
	"regexp"
	"strings"
	"unicode"
)

// Ctrl+click (⌘+click on a Mac) on a web address in a terminal opens the
// browser, on a file the preview, on a folder the file drawer. With the key
// held, the link under the pointer is underlined.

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

// linkAtCells is the web address or path under column x of a terminal row's
// cells, without the punctuation a sentence puts after it.
func linkAtCells(cells []termCell, x int) (termLink, bool) {
	if x < 0 || x >= len(cells) || linkBreak(cells[x]) {
		return termLink{}, false
	}
	lo, hi := x, x
	for lo > 0 && !linkBreak(cells[lo-1]) {
		lo--
	}
	for hi+1 < len(cells) && !linkBreak(cells[hi+1]) {
		hi++
	}
	var sb strings.Builder
	sb.Grow(hi - lo + 1)
	for _, c := range cells[lo : hi+1] {
		if !c.skip {
			sb.WriteString(c.text)
		}
	}
	tok := sb.String()
	if !isWebLink(tok) {
		return pathAtCells(cells, x)
	}
	tok, hi = trimLinkEnd(cells, tok, lo, hi)
	if x > hi {
		return termLink{}, false
	}
	return termLink{tok, lo, hi}, true
}

// pathAtCells is the path under column x. Brackets and commas end one, as a
// sentence or a program puts them around it. Whether there is such a file is
// asked when it is opened.
func pathAtCells(cells []termCell, x int) (termLink, bool) {
	ends := func(c termCell) bool { return linkBreak(c) || !c.skip && strings.ContainsAny(c.text, "()[]{},=│") }
	if ends(cells[x]) {
		return termLink{}, false
	}
	lo, hi := x, x
	for lo > 0 && !ends(cells[lo-1]) {
		lo--
	}
	for hi+1 < len(cells) && !ends(cells[hi+1]) {
		hi++
	}
	for lo < hi && cells[lo].text == "@" { // how agents mention files
		lo++
	}
	for hi > lo && !cells[hi].skip && strings.ContainsAny(cells[hi].text, ".:;!?") {
		hi--
	}
	if x < lo || x > hi {
		return termLink{}, false
	}
	var sb strings.Builder
	for _, c := range cells[lo : hi+1] {
		if !c.skip {
			sb.WriteString(c.text)
		}
	}
	tok := strings.TrimPrefix(sb.String(), "file://")
	if !looksLikePath(tok) {
		return termLink{}, false
	}
	return termLink{tok, lo, hi}, true
}

// fileName is a name with an extension that starts with a letter: main.go,
// not 1.5.
var fileName = regexp.MustCompile(`^[\pL\pN_.+-]*[\pL\pN_-]\.[A-Za-z][A-Za-z0-9]{0,9}$`)

func looksLikePath(tok string) bool {
	p, _ := splitPathLine(tok)
	if strings.Contains(p, "://") {
		return false
	}
	if strings.Contains(p, "/") {
		return strings.IndexFunc(p, unicode.IsLetter) >= 0 && !strings.HasPrefix(p, "//")
	}
	return fileName.MatchString(p)
}

// linkBreak reports whether a cell ends a link: a blank, or a quote or
// bracket that surrounds one.
func linkBreak(c termCell) bool {
	return !c.skip && (strings.TrimSpace(c.text) == "" || strings.ContainsAny(c.text, "\"'<>|`"))
}

// trimLinkEnd drops the punctuation a sentence puts after the link tok,
// which spans cells lo to hi, and a closing bracket it did not open.
func trimLinkEnd(cells []termCell, tok string, lo, hi int) (link string, end int) {
	for ; hi > lo; hi-- {
		c := cells[hi]
		if c.skip {
			continue
		}
		trailing := strings.ContainsAny(c.text, ".,;:!?") ||
			c.text == ")" && strings.Count(tok, ")") > strings.Count(tok, "(") ||
			c.text == "]" && strings.Count(tok, "]") > strings.Count(tok, "[")
		if !trailing {
			break
		}
		tok = strings.TrimSuffix(tok, c.text)
	}
	return tok, hi
}

// linkAtCell is the link under a cell of the view, if there is one.
func (v *termView) linkAtCell(cell, row int) (termLink, bool) {
	if row+1 < 0 || row+1 >= len(v.lines) {
		return termLink{}, false
	}
	return linkAtCells(v.lines[row+1].cells, cell)
}

// openTerminalLink opens what was clicked in a session's terminal.
func (g *guiApp) openTerminalLink(ref sessionRef, tok string) bool {
	if isWebLink(tok) {
		openInBrowser(tok)
		return true
	}
	p, line := splitPathLine(tok)
	g.openPath(ref, p, line)
	return true
}

func openInBrowser(dest string) {
	name := "xdg-open"
	if guiMac {
		name = "open"
	}
	cmd := exec.Command(name, dest)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }() // reap it; the browser reports its own errors
	}
}
