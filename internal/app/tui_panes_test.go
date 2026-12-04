package app

import (
	"image"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestLayoutCellsTilesTheArea(t *testing.T) {
	// a | (b over c)
	root := &paneNode{Dir: splitRight, Ratio: 0.5,
		A: &paneNode{Name: "a"},
		B: &paneNode{Dir: splitDown, Ratio: 0.5, A: &paneNode{Name: "b"}, B: &paneNode{Name: "c"}},
	}
	area := image.Rect(21, 1, 101, 21) // 80×20, beside a 20-column sidebar
	var leaves []tuiLeaf
	var divs []tuiDivider
	layoutCells(root, area, &leaves, &divs)
	if len(leaves) != 3 || len(divs) != 2 {
		t.Fatalf("leaves %v, dividers %v", leaves, divs)
	}
	byName := map[string]tuiLeaf{}
	for _, l := range leaves {
		byName[l.name] = l
		if !l.title || l.body.Min.Y != l.rect.Min.Y+1 || l.body.Max != l.rect.Max {
			t.Errorf("%s: the body is the pane under its title row: %+v", l.name, l)
		}
	}
	a, b, c := byName["a"], byName["b"], byName["c"]
	if a.rect != image.Rect(21, 1, 61, 21) {
		t.Errorf("a = %v", a.rect)
	}
	if divs[0].rect != image.Rect(61, 1, 62, 21) {
		t.Errorf("the │ column = %v", divs[0].rect)
	}
	if b.rect != image.Rect(62, 1, 101, 11) || c.rect != image.Rect(62, 11, 101, 21) {
		t.Errorf("b = %v, c = %v", b.rect, c.rect)
	}
	// The lower pane's title row is the handle of the split down.
	if divs[1].rect != image.Rect(62, 11, 101, 12) {
		t.Errorf("the split down's handle = %v", divs[1].rect)
	}

	lines := map[string][]string{"a": {"left"}, "b": {"\033[31mtop\033[0m"}, "c": {"bottom"}}
	titles := map[string]string{"a": "A", "b": "B", "c": "C"}
	rows := composeRows(area, leaves, divs, lines, titles, "")
	if len(rows) != area.Dy() {
		t.Fatalf("%d rows, want %d", len(rows), area.Dy())
	}
	for i, row := range rows {
		if w := ansi.StringWidth(row); w != area.Dx() {
			t.Errorf("row %d is %d cells wide, want %d: %q", i, w, area.Dx(), row)
		}
	}
	if plain := ansi.Strip(rows[1]); !strings.HasPrefix(plain, "left") || !strings.Contains(plain, "│top") {
		t.Errorf("row 1 = %q", plain)
	}
	if plain := ansi.Strip(rows[10]); !strings.Contains(plain, "│C") {
		t.Errorf("row 10 holds c's title: %q", plain)
	}
}
