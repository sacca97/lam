//go:build gui

package app

import (
	"cmp"
	"image"
	"slices"
	"strings"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
)

// The command palette: one box to reach a session or anything lam can do.

type paletteItem struct {
	label, detail string
	search        string
	keys          string       // its shortcut, drawn as keys
	icon          iconID       // an action's icon
	s             *sessionInfo // a session, drawn with its agent's mark and its state's dot
	heading       bool         // a heading over a run of rows: nothing to choose
	run           func(gtx layout.Context)
}

// The headings the palette shows over its sessions and its commands while
// nothing is typed.
var (
	paletteSessionsHead = paletteItem{label: "Sessions", heading: true}
	paletteCommandsHead = paletteItem{label: "Commands", heading: true}
)

// selectable is the row from i on, going by dir, that is not a heading; i
// itself when there is none that way.
func selectable(items []paletteItem, i, dir int) int {
	for j := i; j >= 0 && j < len(items); j += dir {
		if !items[j].heading {
			return j
		}
	}
	return i
}

const paletteRows = 9

type paletteDialog struct {
	dialogFrame
	field    textField
	row      int
	reveal   bool // bring the row into view
	sessions []sessionInfo
	context  paletteContext
	items    []paletteItem
	query    string
	scored   []paletteScore
	hits     []paletteItem
}

type paletteContext struct {
	selected              sessionRef
	filter                string
	layoutRevision        uint64
	link                  *remoteLink
	remoteHome            string
	sortByRecent, hasView bool
}

type paletteScore struct {
	index, score int
}

func (g *guiApp) openPalette() { g.overlay = &paletteDialog{} }

// paletteAll is everything the palette offers now: the sessions on every
// machine, then the actions that make sense for what is on screen.
func (g *guiApp) paletteAll(sessions []sessionInfo) []paletteItem {
	items := make([]paletteItem, 0, 2*len(sessions)+len(guiActions))
	add := func(ic iconID, label string, run func()) {
		items = append(items, paletteItem{label: label, icon: ic, run: func(layout.Context) { run() }})
	}
	for i := range sessions {
		s := &sessions[i]
		name := s.ref()
		where := providerName(*s)
		if s.CWD != "" {
			where += " · " + shortenHomePath(s.CWD, g.sourceFor(s.Host))
		}
		items = append(items, paletteItem{
			label: displayName(*s), detail: where, s: s,
			run: func(layout.Context) { g.selectSession(name); g.keyboardToPane() },
		})
	}
	sel, selOK := g.selectedInfo()
	for i := range guiActions {
		a := &guiActions[i]
		if a.label == "" || !a.available(g) {
			continue
		}
		label := a.label
		if a.named {
			label += " " + displayName(sel)
		}
		items = append(items, paletteItem{
			label: label, keys: a.keys[0].String(), icon: a.icon,
			run: func(gtx layout.Context) { a.run(g, gtx, key.Event{}) },
		})
	}
	if host := g.remoteHost(); host != "" {
		add(icServer, "Disconnect from "+host, g.openConnect)
	}
	if selOK && g.layouts.of(sel.ref()) != nil {
		add(icTakeOut, "Take "+displayName(sel)+" out of the split", func() { g.dropFromLayouts(sel.ref()) })
	}
	shown := paneNames(g.currentLayout())
	for _, o := range sessions {
		if name := o.ref(); g.selected.Name != "" && !slices.Contains(shown, name) {
			add(icSplitRight, "Show "+displayName(o)+" beside", func() { g.placeBeside(name, splitRight) })
		}
	}
	if g.sortByRecentUse() {
		add(icSortName, "Sort sessions by name", func() { g.setSortByRecentUse(false) })
	} else {
		add(icSortRecent, "Sort sessions by recent use", func() { g.setSortByRecentUse(true) })
	}
	for i := range items {
		item := &items[i]
		item.search = strings.ToLower(item.label + " " + item.detail)
	}
	return items
}

// fuzzyScore measures how well lowercase q matches lowercase s. Lower is
// better, with -1 for no match.
// A substring beats letters spread through the text, and an earlier one beats
// a later one.
func fuzzyScore(q, s string) int {
	if q == "" {
		return 0
	}
	if i := strings.Index(s, q); i >= 0 {
		return i
	}
	at := 0
	for _, r := range q {
		if r == ' ' {
			continue
		}
		i := strings.IndexRune(s[at:], r)
		if i < 0 {
			return -1
		}
		at += i + len(string(r))
	}
	return 1000 + len(s)
}

// matches are the items that match the query, best first.
func (d *paletteDialog) matches(g *guiApp) []paletteItem {
	sessions := g.allSessions()
	ctx := paletteContext{
		selected: g.selected, filter: g.filter, layoutRevision: g.layoutRevision,
		link: g.link.Load(), sortByRecent: g.sortByRecentUse(), hasView: g.focusedView() != nil,
	}
	if ctx.link != nil {
		ctx.link.mu.Lock()
		ctx.remoteHome = ctx.link.home
		ctx.link.mu.Unlock()
	}
	// Published session slices are immutable. Replacements also cover
	// status changes, which affect the state dots on cached rows.
	rebuild := d.items == nil || d.context != ctx || len(d.sessions) != len(sessions) ||
		(len(sessions) > 0 && &d.sessions[0] != &sessions[0])
	if rebuild {
		d.sessions, d.context = sessions, ctx
		d.items = g.paletteAll(sessions)
	} else if string(d.field.buf) == d.query {
		return d.hits
	}
	d.query = d.field.String()
	q := strings.ToLower(d.query)
	d.scored = d.scored[:0]
	for i, it := range d.items {
		if sc := fuzzyScore(q, it.search); sc >= 0 {
			if strings.HasSuffix(it.label, " beside") {
				sc += 10 // going to a session is the likelier wish
			}
			d.scored = append(d.scored, paletteScore{i, sc})
		}
	}
	slices.SortFunc(d.scored, func(a, b paletteScore) int {
		if n := cmp.Compare(a.score, b.score); n != 0 {
			return n
		}
		return cmp.Compare(a.index, b.index)
	})
	clear(d.hits)
	d.hits = d.hits[:0]
	for k, hit := range d.scored {
		it := d.items[hit.index]
		if q == "" { // with nothing typed, the sessions and the commands under headings
			switch prevSession := k > 0 && d.items[d.scored[k-1].index].s != nil; {
			case it.s != nil && k == 0:
				d.hits = append(d.hits, paletteSessionsHead)
			case it.s == nil && (k == 0 || prevSession):
				d.hits = append(d.hits, paletteCommandsHead)
			}
		}
		d.hits = append(d.hits, it)
	}
	return d.hits
}

func (d *paletteDialog) text(_ *guiApp, s string) {
	d.field.insert(s)
	d.row, d.scroll = 0, 0
}

func (d *paletteDialog) key(g *guiApp, gtx layout.Context, ev key.Event) {
	switch {
	case ev.Name == key.NameUpArrow, ev.Name == key.NameTab && ev.Modifiers.Contain(key.ModShift):
		d.row, d.reveal = selectable(d.matches(g), max(0, d.row-1), -1), true
	case ev.Name == key.NameDownArrow, ev.Name == key.NameTab:
		items := d.matches(g)
		d.row, d.reveal = selectable(items, min(max(len(items)-1, 0), d.row+1), 1), true
	case isEnter(ev):
		items := d.matches(g)
		if d.row < len(items) && !items[d.row].heading {
			g.closeDialog()
			items[d.row].run(gtx)
		}
	case d.field.key(ev):
		d.row, d.scroll = 0, 0
	}
}

func (d *paletteDialog) layout(g *guiApp, gtx layout.Context) {
	g.snapshotHold()
	if g.dialogScrim(gtx, &d.dialogFrame) {
		g.closeDialog()
		return
	}
	size := gtx.Constraints.Max
	items := d.matches(g)
	d.row = selectable(items, min(d.row, max(len(items)-1, 0)), 1)
	rowH, pad, fieldH := gtx.Dp(listRowH), gtx.Dp(8), gtx.Dp(48)
	visible := min(max(len(items), 1), paletteRows, max(1, (size.Y-gtx.Dp(140))/rowH))
	maxTop := max(len(items)-visible, 0)
	if d.reveal { // keep the chosen row in view
		d.scroll = min(max(d.scroll, d.row-visible+1), d.row)
		d.reveal = false
	}
	w := min(size.X-gtx.Dp(32), gtx.Dp(600))
	h := fieldH + pad + visible*rowH + pad
	top := panelTop(gtx, size.Y, h)
	card := image.Rect((size.X-w)/2, top, (size.X+w)/2, top+h)
	step := 0
	if sy := g.dialogCard(gtx, &d.dialogFrame, card); sy != 0 {
		step = map[bool]int{true: 1, false: -1}[sy > 0]
	}
	d.scroll = max(0, min(d.scroll+step, maxTop))

	defer op.Offset(card.Min).Push(gtx.Ops).Pop()
	inner := w - 2*pad
	// The query, unboxed, over a rule: the panel is the field.
	is := iconSize(gtx)
	drawIcon(gtx, icSearch, image.Pt(pad+gtx.Dp(rowInset)+is/2, fieldH/2), is, g.th.TextFaint)
	tx := pad + gtx.Dp(rowInset) + is + gtx.Dp(sp3)
	g.fieldText(gtx, &d.field, image.Rect(tx, 0, w-pad-gtx.Dp(rowInset), fieldH), g.th.UISize+1, "Search sessions and commands", true)
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(0, fieldH), Max: image.Pt(w, fieldH+max(1, gtx.Dp(1)))}.Op())
	y := fieldH + pad
	if len(items) == 0 {
		g.drawTextMid(gtx, image.Pt(pad+gtx.Dp(rowInset), y+rowH/2), g.th.UISize, font.Normal, g.th.TextFaint, "Nothing matches", inner)
		return
	}
	var chosen func(layout.Context)
	for i := 0; i < visible && d.scroll+i < len(items); i++ {
		idx := d.scroll + i
		it := items[idx]
		r := image.Rect(pad, y+i*rowH, pad+inner, y+(i+1)*rowH)
		if it.heading {
			g.sectionLabel(gtx, image.Pt(r.Min.X+gtx.Dp(rowInset), r.Min.Y+rowH/2+gtx.Dp(2)), it.label, r.Dx())
			continue
		}
		c := g.clickable(clickID{name: "palette", i: i})
		if c.Clicked(gtx) {
			chosen = it.run
		}
		g.paletteRow(gtx, it, r, c, idx == d.row)
	}
	if len(items) > visible {
		g.scrollThumb(gtx, image.Rect(0, y, w-gtx.Dp(3), y+visible*rowH), d.scroll, maxTop, len(items))
	}
	if chosen != nil {
		g.closeDialog()
		chosen(gtx)
	}
}

// paletteRow draws one of the palette's rows: as in the sidebar and the
// menus, the mark, then the words, then the keys.
func (g *guiApp) paletteRow(gtx layout.Context, it paletteItem, r image.Rectangle, c *widget.Clickable, current bool) {
	defer clickAt(gtx, c, r, func(gtx layout.Context) {
		g.rowBackground(gtx, r.Size(), current, c.Hovered())
		pointer.CursorPointer.Add(gtx.Ops)
	}).Pop()
	col := g.th.TextDim
	if current {
		col = g.th.Text
	}
	cy, is := r.Dy()/2, gtx.Dp(16)
	x := gtx.Dp(rowInset)
	right := r.Dx() - gtx.Dp(rowInset)
	if it.s != nil {
		// A session as the sidebar shows it: its agent's mark, and its state at the right.
		g.sessionMark(gtx, *it.s, image.Pt(x, cy), is)
		if st := g.rowPhase(*it.s); st != stateIdle {
			g.stateDot(gtx, image.Pt(right-gtx.Dp(4), cy), st)
			right -= gtx.Dp(16)
		}
	} else {
		drawIcon(gtx, it.icon, image.Pt(x+is/2, cy), iconSizeSmall(gtx), col)
	}
	x += is + gtx.Dp(sp2)
	if it.keys != "" {
		right -= g.keyChips(gtx, right, cy, it.keys, true) + gtx.Dp(12)
	}
	lw := g.drawTextMid(gtx, image.Pt(x, cy), g.th.UISize, font.Normal, col, it.label, right-x)
	if it.detail != "" && right-x-lw > gtx.Dp(40) {
		g.drawTextMid(gtx, image.Pt(x+lw+gtx.Dp(10), cy), g.th.TinySize, font.Normal, g.th.TextFaint, it.detail, right-x-lw-gtx.Dp(10))
	}
}
