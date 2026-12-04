package app

import (
	"image"
	"strings"
)

// The terminal interface lays out the same split layouts as the window, in
// screen cells. Among split panes each has a title row on top; a pane below
// another is separated by its title row, a pane beside another by a column
// of │.

// tuiLeaf is one pane on screen, in 1-based screen cells.
type tuiLeaf struct {
	name  string
	rect  image.Rectangle // the whole pane, title row included
	body  image.Rectangle // the terminal
	title bool            // the top row is a title
}

// tuiDivider is a split's handle: the │ column of a split to the right, or
// the title row of the lower pane of a split down.
type tuiDivider struct {
	node *paneNode
	rect image.Rectangle
}

// layoutCells places the panes of n in r.
func layoutCells(n *paneNode, r image.Rectangle, leaves *[]tuiLeaf, divs *[]tuiDivider) {
	n.rect = r
	if n.leaf() {
		body := r
		if r.Dy() > 1 {
			body.Min.Y++
		}
		*leaves = append(*leaves, tuiLeaf{name: n.Name, rect: r, body: body, title: r.Dy() > 1})
		return
	}
	ratio := min(max(n.Ratio, 0.1), 0.9)
	if n.Dir == splitRight {
		aw := min(max(int(float32(r.Dx())*ratio), 1), max(1, r.Dx()-2))
		div := image.Rect(r.Min.X+aw, r.Min.Y, r.Min.X+aw+1, r.Max.Y)
		*divs = append(*divs, tuiDivider{n, div})
		layoutCells(n.A, image.Rect(r.Min.X, r.Min.Y, div.Min.X, r.Max.Y), leaves, divs)
		layoutCells(n.B, image.Rect(div.Max.X, r.Min.Y, r.Max.X, r.Max.Y), leaves, divs)
		return
	}
	ah := min(max(int(float32(r.Dy())*ratio), 2), max(2, r.Dy()-2))
	*divs = append(*divs, tuiDivider{n, image.Rect(r.Min.X, r.Min.Y+ah, r.Max.X, r.Min.Y+ah+1)})
	layoutCells(n.A, image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+ah), leaves, divs)
	layoutCells(n.B, image.Rect(r.Min.X, r.Min.Y+ah, r.Max.X, r.Max.Y), leaves, divs)
}

// paneTitle is a pane's title row: its state, name and what it is doing,
// green on the pane that has the keyboard.
func paneTitle(s sessionInfo, known, focused bool, width int) string {
	name := s.Name
	if !known {
		name = s.Name + " · starting"
	}
	col := "\033[38;5;245m"
	if focused {
		col = "\033[1;38;5;108m"
	}
	text := " " + activityMarker(s) + " " + col + name + "\033[22;39m"
	note := s.Title
	if note == "" {
		note = s.CWD
	}
	if note != "" {
		text += "\033[38;5;243m · " + note + "\033[39m"
	}
	return "\033[48;5;235m" + fitCell(text, width) + "\033[0m"
}

// composeRows lays the panes' rows side by side: one string per row of the
// main area, each exactly area.Dx() cells wide. lines are each pane's
// rendered screen; titles its title row.
func composeRows(area image.Rectangle, leaves []tuiLeaf, divs []tuiDivider, lines map[string][]string, titles map[string]string, divColor string) []string {
	type seg struct {
		x, w int
		text string
	}
	rows := make([][]seg, area.Dy())
	put := func(y, x, w int, text string) {
		if i := y - area.Min.Y; i >= 0 && i < len(rows) {
			rows[i] = append(rows[i], seg{x, w, text})
		}
	}
	for _, l := range leaves {
		w := l.rect.Dx()
		if l.title {
			put(l.rect.Min.Y, l.rect.Min.X, w, fitCell(titles[l.name], w)+"\033[0m")
		}
		for y := l.body.Min.Y; y < l.body.Max.Y; y++ {
			text := ""
			if i := y - l.body.Min.Y; i < len(lines[l.name]) {
				text = lines[l.name][i]
			}
			put(y, l.rect.Min.X, w, "\033[0m"+fitCell(text, w)+"\033[0m")
		}
	}
	for _, d := range divs {
		if d.node.Dir != splitRight {
			continue
		}
		for y := d.rect.Min.Y; y < d.rect.Max.Y; y++ {
			put(y, d.rect.Min.X, 1, divColor+"│\033[0m")
		}
	}
	out := make([]string, len(rows))
	for i, segs := range rows {
		// Leaves and dividers tile the area; sort by column and join.
		for a := 1; a < len(segs); a++ {
			for b := a; b > 0 && segs[b].x < segs[b-1].x; b-- {
				segs[b], segs[b-1] = segs[b-1], segs[b]
			}
		}
		var sb strings.Builder
		at := area.Min.X
		for _, s := range segs {
			if s.x > at {
				sb.WriteString(strings.Repeat(" ", s.x-at))
			}
			sb.WriteString(s.text)
			at = s.x + s.w
		}
		if at < area.Max.X {
			sb.WriteString(strings.Repeat(" ", area.Max.X-at))
		}
		out[i] = sb.String()
	}
	return out
}
