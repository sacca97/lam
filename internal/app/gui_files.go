//go:build gui

package app

import (
	"fmt"
	"image"
	"path"
	"slices"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
)

// The file drawer, at the right of the panes, lists the folder a session is
// in, on the machine it runs on. Each session has its own, which stays where
// it was put when the session's program moves. Folders are read when opened.

const (
	defaultFilesDp = 280
	minFilesDp     = 200
	fileRowH       = 26 // dp
	filesPoll      = 5 * time.Second
)

type fileDrawer struct {
	host   string
	root   string // "" while the session's folder is asked for
	err    string // why there is none
	dirs   map[string]*drawerDir
	open   map[string]bool
	asked  bool // the session's folder was asked for
	all    bool // hidden files too
	filter textField
	scroll float32
	show   string    // a file to scroll into view
	looked time.Time // when the folders shown were last read
}

// drawerDir is a folder read, or being read.
type drawerDir struct {
	entries []dirEntry
	more    int
	err     string
	read    bool
	loads   int // so the answer to an earlier load is dropped
}

// fileRow is a line of the drawer: an entry, or a note under a folder.
type fileRow struct {
	path  string
	label string
	depth int
	dir   bool
	note  bool
}

// drawerFor is the selected session's drawer, made the first time.
func (g *guiApp) drawerFor(s sessionInfo) *fileDrawer {
	if d := g.drawers[s.ref()]; d != nil {
		return d
	}
	live := map[sessionRef]bool{}
	for _, o := range g.allSessions() {
		live[o.ref()] = true
	}
	for ref := range g.drawers {
		if !live[ref] {
			delete(g.drawers, ref)
		}
	}
	d := &fileDrawer{host: s.Host, dirs: map[string]*drawerDir{}, open: map[string]bool{}}
	if g.drawers == nil {
		g.drawers = map[sessionRef]*fileDrawer{}
	}
	g.drawers[s.ref()] = d
	return d
}

func (g *guiApp) toggleFiles() {
	if g.filesNarrow {
		g.filesOver = !g.filesOver
	} else {
		g.settings.GUIFiles = !g.settings.GUIFiles
		saveSettings(g.settings)
	}
	if !g.filesShown() && g.focus == focusFiles {
		g.keyboardToPane()
	}
}

// filesShown is whether the drawer is wanted: in a window without room for it
// only when just asked for, as it hides what is under it.
func (g *guiApp) filesShown() bool {
	if g.filesNarrow {
		return g.filesOver
	}
	return g.settings.GUIFiles
}

// openDrawer is the drawer in the window, nil when there is none.
func (g *guiApp) openDrawer() *fileDrawer {
	s, ok := g.selectedInfo()
	if !ok || !g.filesShown() {
		return nil
	}
	return g.drawerFor(s)
}

// sessionFolders are the folders a session's files are looked for in: where
// its program is now, then where it started.
func sessionFolders(c *lamClient, s sessionInfo) []string {
	var dirs []string
	if st, err := c.Status(s.Name); err == nil && st.CWD != "" {
		dirs = append(dirs, st.CWD)
	}
	if s.CWD != "" && !slices.Contains(dirs, s.CWD) {
		dirs = append(dirs, s.CWD)
	}
	return dirs
}

// toSessionFolder roots the drawer where the session is now.
func (g *guiApp) toSessionFolder(d *fileDrawer, s sessionInfo) {
	d.err = ""
	go func() {
		c, err := g.clientFor(s.Host)
		var info fileInfo
		if err == nil {
			dirs := sessionFolders(c, s)
			err = fmt.Errorf("the folder of %s is not known", s.Name)
			for _, dir := range dirs {
				if info, err = c.StatPath(dir); err == nil {
					break
				}
			}
		}
		g.onUI(func() {
			if err != nil {
				d.err = err.Error()
				return
			}
			d.setRoot(g, info.Path)
		})
	}()
}

func (d *fileDrawer) setRoot(g *guiApp, dir string) {
	d.root, d.err, d.scroll = dir, "", 0
	d.filter.set("")
	d.load(g, dir)
}

// load reads a folder, keeping what is known of it until the answer.
func (d *fileDrawer) load(g *guiApp, dir string) {
	dd := d.dirs[dir]
	if dd == nil {
		dd = &drawerDir{}
		d.dirs[dir] = dd
	}
	dd.loads++
	n, all := dd.loads, d.all
	go func() {
		c, err := g.clientFor(d.host)
		var list dirListing
		if err == nil {
			list, err = c.ListDir(dir, all)
		}
		g.onUI(func() {
			if dd.loads != n {
				return
			}
			dd.read, dd.err = true, ""
			if err != nil {
				dd.err = err.Error()
			}
			dd.entries, dd.more = list.Entries, list.More
		})
	}()
}

// reveal opens the folders down to a file under the root, and scrolls to it.
func (d *fileDrawer) reveal(g *guiApp, file string) {
	if d.root == "" || !strings.HasPrefix(file, strings.TrimSuffix(d.root, "/")+"/") {
		return
	}
	for dir := path.Dir(file); dir != d.root && dir != "/"; dir = path.Dir(dir) {
		if !d.open[dir] {
			d.toggle(g, dir)
		}
	}
	d.show = file
}

// follow reads the folders shown again now and then: agents make files.
func (d *fileDrawer) follow(g *guiApp, gtx layout.Context) {
	if d.root == "" {
		return
	}
	next := d.looked.Add(filesPoll)
	if now := time.Now(); !now.Before(next) {
		if !d.looked.IsZero() {
			d.refresh(g)
		}
		d.looked = now
		next = now.Add(filesPoll)
	}
	gtx.Execute(op.InvalidateCmd{At: next})
}

// refresh reads the folders shown again and forgets the others.
func (d *fileDrawer) refresh(g *guiApp) {
	for dir := range d.dirs {
		if dir != d.root && !d.open[dir] {
			delete(d.dirs, dir)
			continue
		}
		d.load(g, dir)
	}
}

func (d *fileDrawer) toggle(g *guiApp, dir string) {
	d.open[dir] = !d.open[dir]
	if d.open[dir] {
		d.load(g, dir)
	}
}

// rows is the tree as it is listed; with a filter, the entries read so far
// whose name has it.
func (d *fileDrawer) rows() []fileRow {
	var rows []fileRow
	q := strings.ToLower(strings.TrimSpace(d.filter.String()))
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		dd := d.dirs[dir]
		note := func(s string) {
			if q == "" {
				rows = append(rows, fileRow{path: dir, label: s, depth: depth, note: true})
			}
		}
		switch {
		case dd == nil || !dd.read:
			note("Reading…")
			return
		case dd.err != "":
			note(dd.err)
			return
		case len(dd.entries) == 0:
			note("Empty")
		}
		for _, e := range dd.entries {
			p := path.Join(dir, e.Name)
			switch {
			case q == "":
				rows = append(rows, fileRow{path: p, label: e.Name, depth: depth, dir: e.Dir})
			case strings.Contains(strings.ToLower(e.Name), q):
				rows = append(rows, fileRow{path: p, label: strings.TrimPrefix(strings.TrimPrefix(p, d.root), "/"), dir: e.Dir})
			}
			if e.Dir && (d.open[p] || q != "" && d.dirs[p] != nil && d.dirs[p].read) {
				walk(p, depth+1)
			}
		}
		if dd.more > 0 {
			note(fmt.Sprintf("and %d more", dd.more))
		}
	}
	walk(d.root, 0)
	return rows
}

// filesKey handles a key while the drawer's filter has the keyboard.
func (g *guiApp) filesKey(ev key.Event) {
	d := g.openDrawer()
	if d == nil {
		g.keyboardToPane()
		return
	}
	switch ev.Name { //nolint:exhaustive // every other key edits the field
	case key.NameEscape:
		d.filter.set("")
		g.keyboardToPane()
	case key.NameReturn, key.NameEnter:
		for _, r := range d.rows() {
			if !r.dir && !r.note {
				g.openPreview(g.selected, r.path, 0)
				return
			}
		}
	default:
		d.filter.key(ev)
		d.scroll = 0
	}
}

func (g *guiApp) filesInsert(s string) {
	if d := g.openDrawer(); d != nil {
		d.filter.insert(s)
		d.scroll = 0
	}
}

// filesWidth is how wide the drawer is, and whether it goes over the panes
// for want of room next to them.
func (g *guiApp) filesWidth(gtx layout.Context, total int) (w int, over bool) {
	dp := g.settings.GUIFilesWidth
	if dp <= 0 {
		dp = defaultFilesDp
	}
	least := gtx.Dp(minFilesDp)
	w = max(gtx.Dp(unit.Dp(dp)), least)
	room := total - gtx.Dp(minMainDp)
	if room < least {
		return min(w, total*4/5), true
	}
	return min(w, room, total/2), false
}

// layoutFiles draws the drawer in the right of r, and returns what is left
// for the panes.
func (g *guiApp) layoutFiles(gtx layout.Context, r image.Rectangle, w int) image.Rectangle {
	d := g.openDrawer()
	if d == nil {
		return r
	}
	s, _ := g.selectedInfo()
	at := image.Rect(r.Max.X-w, r.Min.Y, r.Max.X, r.Max.Y)
	func() {
		defer clip.Rect(at).Push(gtx.Ops).Pop()
		defer g.shift(gtx, at.Min)()
		dg := gtx
		dg.Constraints = layout.Exact(at.Size())
		paint.FillShape(gtx.Ops, g.th.Sidebar, clip.Rect{Max: at.Size()}.Op())
		g.layoutDrawer(dg, d, s)
	}()
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(at.Min.X, at.Min.Y, at.Min.X+max(1, gtx.Dp(1)), at.Max.Y)).Op())
	g.dragFilesEdge(gtx, at, r.Max.X)
	return image.Rect(r.Min.X, r.Min.Y, at.Min.X, r.Max.Y)
}

// dragFilesEdge moves the drawer's edge; a double click gives it its default
// width back.
func (g *guiApp) dragFilesEdge(gtx layout.Context, at image.Rectangle, right int) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &g.filesEdge, Kinds: pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel})
		if !ok {
			break
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		switch pe.Kind { //nolint:exhaustive // the filter above delivers only these kinds
		case pointer.Press:
			if time.Since(g.lastEdge) < multiClick {
				g.settings.GUIFilesWidth = 0
			}
			g.lastEdge = time.Now()
		case pointer.Drag:
			g.settings.GUIFilesWidth = max(minFilesDp, (float32(right)-pe.Position.X)/gtx.Metric.PxPerDp)
			gtx.Execute(op.InvalidateCmd{})
		default:
			saveSettings(g.settings)
		}
	}
	edgeHandle(gtx, image.Rect(at.Min.X-gtx.Dp(3), at.Min.Y, at.Min.X+gtx.Dp(4), at.Max.Y), &g.filesEdge, pointer.CursorColResize)
}

func (g *guiApp) layoutDrawer(gtx layout.Context, d *fileDrawer, s sessionInfo) {
	d.follow(g, gtx)
	size := gtx.Constraints.Max
	pad := gtx.Dp(sp3)
	if d.root == "" && d.err == "" && !d.asked {
		d.asked = true
		g.toSessionFolder(d, s)
	}

	// The folder's name and the buttons.
	cy, b := gtx.Dp(22), gtx.Dp(26)
	x := size.X - gtx.Dp(8)
	btn := func(name, tip string, ic iconID) bool {
		r := image.Rect(x-b, cy-b/2, x, cy+b/2)
		x -= b
		return g.iconButton(gtx, clickID{name: "files-" + name}, r, tip, false, iconSmall(ic))
	}
	if btn("close", "Close  "+keyFiles.String(), icX) {
		g.toggleFiles()
	}
	if btn("refresh", "Read again", icRefresh) {
		if d.root == "" {
			g.toSessionFolder(d, s)
		}
		d.refresh(g)
	}
	if btn("hidden", map[bool]string{false: "Show hidden files", true: "Hide hidden files"}[d.all], icEye) {
		d.all = !d.all
		d.refresh(g)
	}
	if btn("session", "Go to the session's folder", icTerminal) {
		g.toSessionFolder(d, s)
	}
	g.drawTextMid(gtx, image.Pt(pad, cy), g.th.UISize, font.SemiBold, g.th.Text, "Files", x-pad)

	y := gtx.Dp(44)
	if d.root == "" {
		note := d.err
		if note == "" {
			note = "Looking for the session's folder…"
		}
		g.wrapText(gtx, image.Rect(pad, y, size.X-pad, size.Y), g.th.SmallSize, g.th.TextDim, note)
		return
	}
	g.layoutCrumbs(gtx, d, image.Rect(pad, y-gtx.Dp(4), size.X-pad, y+gtx.Dp(20)))
	y += gtx.Dp(26)
	field := image.Rect(pad, y, size.X-pad, y+gtx.Dp(28))
	g.layoutFilesFilter(gtx, d, field)
	y = field.Max.Y + gtx.Dp(6)
	g.layoutFileRows(gtx, d, image.Rect(0, y, size.X, size.Y))
}

// layoutCrumbs draws the root's path, as much of its end as fits; a click on
// a folder above goes there.
func (g *guiApp) layoutCrumbs(gtx layout.Context, d *fileDrawer, r image.Rectangle) {
	type crumb struct {
		label, dir string
		w          int
	}
	var crumbs []crumb
	home, _ := g.sourceFor(d.host).HomeDirectory()
	for dir := path.Clean(d.root); ; dir = path.Dir(dir) {
		c := crumb{label: path.Base(dir), dir: dir}
		if dir == home && home != "" {
			c.label = "~"
		}
		_, c.w, _ = g.shape(gtx, g.th.SmallSize, font.Normal, c.label, 1<<20)
		crumbs = append(crumbs, c)
		if dir == "/" || dir == "." {
			break
		}
	}
	sep := gtx.Dp(16)
	n, w := 1, crumbs[0].w
	for n < len(crumbs) && w+sep+crumbs[n].w <= r.Dx() {
		w += sep + crumbs[n].w
		n++
	}
	x, cy := r.Min.X, (r.Min.Y+r.Max.Y)/2
	for i := n - 1; i >= 0; i-- {
		c := crumbs[i]
		cw := min(c.w, r.Max.X-x)
		col := g.th.TextFaint
		if i == 0 {
			col = g.th.TextDim
		} else {
			click := g.clickable(clickID{name: "crumb", i: i})
			if click.Clicked(gtx) {
				d.open[d.root] = true // still open under its parent
				for up := path.Dir(d.root); up != c.dir && up != path.Dir(up); up = path.Dir(up) {
					d.open[up] = true
					d.load(g, up)
				}
				d.setRoot(g, c.dir)
				gtx.Execute(op.InvalidateCmd{})
			}
			if click.Hovered() {
				col = g.th.Text
			}
			clickArea(gtx, click, image.Rect(x, r.Min.Y, x+cw, r.Max.Y), func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
		}
		g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, col, c.label, cw)
		x += cw
		if i > 0 {
			drawIcon(gtx, icChevronRight, image.Pt(x+sep/2, cy), gtx.Dp(10), g.th.TextFaint)
			x += sep
		}
	}
}

func (g *guiApp) layoutFilesFilter(gtx layout.Context, d *fileDrawer, r image.Rectangle) {
	focused := g.focus == focusFiles
	border := g.th.Border
	if focused {
		border = g.th.Accent
	}
	g.surface(gtx, r, radMd, g.th.Surface, border)
	is := iconSizeSmall(gtx)
	drawIcon(gtx, icSearch, image.Pt(r.Min.X+gtx.Dp(sp2)+is/2, (r.Min.Y+r.Max.Y)/2), is, g.th.TextFaint)
	area := image.Rect(r.Min.X+gtx.Dp(sp2+sp2)+is, r.Min.Y, r.Max.X-gtx.Dp(sp2), r.Max.Y)
	if g.fieldText(gtx, &d.filter, area, g.th.SmallSize, "Filter the folders opened", focused) && !focused {
		old := g.focusedView()
		g.focus = focusFiles
		g.tellFocus(old)
	}
}

func (g *guiApp) layoutFileRows(gtx layout.Context, d *fileDrawer, r image.Rectangle) {
	defer clip.Rect(r).Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, &d.scroll)
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &d.scroll, Kinds: pointer.Scroll, ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok {
			d.scroll += pe.Scroll.Y
		}
	}
	rows, h, pad := d.rows(), gtx.Dp(fileRowH), gtx.Dp(6)
	if d.show != "" {
		if i := slices.IndexFunc(rows, func(r fileRow) bool { return r.path == d.show }); i >= 0 {
			d.scroll = min(max(d.scroll, float32((i+2)*h-r.Dy())), float32(max(0, i-1)*h))
			d.show = ""
		} // else once its folder is read
	}
	total := len(rows)*h + pad
	maxScroll := max(0, total-r.Dy())
	d.scroll = max(0, min(d.scroll, float32(maxScroll)))
	if len(rows) == 0 {
		g.wrapText(gtx, image.Rect(r.Min.X+gtx.Dp(sp3), r.Min.Y+gtx.Dp(sp2), r.Max.X-gtx.Dp(sp3), r.Max.Y), g.th.SmallSize, g.th.TextFaint, "No match in the folders opened")
		return
	}
	for i := int(d.scroll) / h; i < len(rows); i++ {
		y := r.Min.Y + i*h - int(d.scroll)
		if y > r.Max.Y {
			break
		}
		g.layoutFileRow(gtx, d, rows[i], i, image.Rect(r.Min.X+pad, y, r.Max.X-pad, y+h))
	}
	if maxScroll > 0 {
		g.scrollThumb(gtx, image.Rect(r.Min.X, r.Min.Y, r.Max.X-gtx.Dp(2), r.Max.Y), int(d.scroll), maxScroll, total)
	}
}

func (g *guiApp) layoutFileRow(gtx layout.Context, d *fileDrawer, row fileRow, i int, r image.Rectangle) {
	x := r.Min.X + gtx.Dp(6) + row.depth*gtx.Dp(14)
	cy, is := (r.Min.Y+r.Max.Y)/2, iconSizeSmall(gtx)
	if row.note {
		g.drawTextMid(gtx, image.Pt(x+gtx.Dp(14), cy), g.th.SmallSize, font.Normal, g.th.TextFaint, row.label, r.Max.X-x-gtx.Dp(16))
		return
	}
	c := g.clickable(clickID{name: "file", i: i})
	g.fileRowClicks(gtx, d, row, c)
	hovered := c.Hovered()
	pv := g.shownPreview()
	shown := pv != nil && pv.path == row.path
	func() {
		defer clickAt(gtx, c, r, func(gtx layout.Context) {
			g.rowBackground(gtx, r.Size(), shown, hovered)
			pointer.CursorPointer.Add(gtx.Ops)
			event.Op(gtx.Ops, (*rightClick)(c))
		}).Pop()
	}()
	ic, col := icFile, g.th.TextDim
	if row.dir {
		ic = icFolder
		chev := icChevronRight
		if d.open[row.path] {
			chev = icChevronDown
		}
		drawIcon(gtx, chev, image.Pt(x+gtx.Dp(5), cy), gtx.Dp(11), g.th.TextFaint)
	}
	x += gtx.Dp(14)
	drawIcon(gtx, ic, image.Pt(x+is/2, cy), is, g.th.TextFaint)
	x += is + gtx.Dp(7)
	if hovered || row.dir || shown {
		col = g.th.Text
	}
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, col, row.label, r.Max.X-x-gtx.Dp(6))
}

func (g *guiApp) fileRowClicks(gtx layout.Context, d *fileDrawer, row fileRow, c *widget.Clickable) {
	if c.Clicked(gtx) {
		if row.dir {
			d.toggle(g, row.path)
		} else {
			g.openPreview(g.selected, row.path, 0)
		}
		gtx.Execute(op.InvalidateCmd{})
	}
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: (*rightClick)(c), Kinds: pointer.Press})
		if !ok {
			return
		}
		if pe, ok := ev.(pointer.Event); ok && pe.Buttons.Contain(pointer.ButtonSecondary) {
			g.openFileMenu(gtx, d, row)
			gtx.Execute(op.InvalidateCmd{})
		}
	}
}

func (g *guiApp) openFileMenu(gtx layout.Context, d *fileDrawer, row fileRow) {
	m := &menu{w: 220, items: []menuItem{
		{label: "Copy path", icon: icRestore, run: func() { g.toClipboard(gtx, row.path) }},
		{label: "Send path to terminal", icon: icTerminal, run: func() { g.sendPath(row.path) }},
	}}
	switch {
	case row.dir:
		m.items = append(m.items, menuItem{label: "Show only this folder", icon: icFolder, run: func() { d.setRoot(g, row.path) }})
	case d.host != "":
		m.items = append(m.items, menuItem{label: "Download", icon: icDownload, run: func() { g.download(d.host, row.path) }})
	}
	g.openMenu(m)
}

// sendPath types a path into the focused pane, quoted when a shell needs it,
// and does not enter it.
func (g *guiApp) sendPath(p string) {
	gp := g.focusedPane()
	if gp == nil {
		return
	}
	if err := gp.view.pasteBytes([]byte(pathForShell(p) + " ")); err != nil {
		g.say("Cannot send the path: %v", err)
	}
	g.keyboardToPane()
}

// pathForShell quotes a path that has anything but plain characters.
func pathForShell(p string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+@%,:", r)
	}
	if p != "" && strings.IndexFunc(p, func(r rune) bool { return !plain(r) }) < 0 {
		return p
	}
	return shellQuote(p)
}

// openPath opens a path a session's program printed: a file in the preview,
// a folder in the drawer. It is looked for on the session's machine.
func (g *guiApp) openPath(ref sessionRef, p string, line int) {
	all := g.allSessions()
	s := sessionInfo{Host: ref.Host, Name: ref.Name}
	if i := slices.IndexFunc(all, func(o sessionInfo) bool { return o.ref() == ref }); i >= 0 {
		s = all[i]
	}
	go func() {
		c, err := g.clientFor(s.Host)
		var info fileInfo
		if err == nil {
			var dirs []string
			if !path.IsAbs(p) && !strings.HasPrefix(p, "~") {
				dirs = sessionFolders(c, s)
			}
			info, err = c.StatPath(p, dirs...)
			// git names the two sides of a change a/ and b/.
			if rest, ok := cutDiffSide(p); err != nil && ok {
				if i, e := c.StatPath(rest, dirs...); e == nil {
					info, err = i, nil
				}
			}
		}
		g.onUI(func() {
			switch {
			case err != nil:
				g.say("Cannot open %s: %v", p, err)
			case info.Dir:
				g.showFolder(ref, info.Path)
			default:
				if g.selected == ref { // not over another one, picked meanwhile
					g.openPreview(ref, info.Path, line)
				}
			}
		})
	}()
}

// stepFile shows the next file the drawer lists, or the one before.
func (g *guiApp) stepFile(by int) {
	d, p := g.openDrawer(), g.shownPreview()
	if d == nil || p == nil {
		return
	}
	rows := slices.DeleteFunc(d.rows(), func(r fileRow) bool { return r.dir || r.note })
	i := slices.IndexFunc(rows, func(r fileRow) bool { return r.path == p.path })
	if i < 0 || i+by < 0 || i+by >= len(rows) {
		return
	}
	g.openPreview(p.ref, rows[i+by].path, 0)
}

func cutDiffSide(p string) (string, bool) {
	if rest, ok := strings.CutPrefix(p, "a/"); ok {
		return rest, true
	}
	return strings.CutPrefix(p, "b/")
}

// showFolder opens the drawer of a session at a folder.
func (g *guiApp) showFolder(ref sessionRef, dir string) {
	if g.selected != ref {
		return // another session was picked meanwhile
	}
	g.leavePreview(func() {
		g.setPreview(nil)
		if !g.filesShown() {
			g.toggleFiles()
		}
		if d := g.openDrawer(); d != nil {
			d.asked = true
			d.setRoot(g, dir)
		}
	})
}
