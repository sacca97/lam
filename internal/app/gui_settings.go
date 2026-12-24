//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"slices"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
)

// The settings: pages at the left, the page's rows at the right. A change
// takes effect at once, and the sample of the terminal shows it. Typing
// anywhere searches all the pages.

type settingsPage int

const (
	pageAppearance settingsPage = iota
	pageTerminal
	pageEditor
	pageKeyboard
	pageSessions
	pageNotifications
	pageUpdates
)

var settingsPages = []struct {
	name string
	icon iconID
}{
	pageAppearance:    {"Appearance", icPalette},
	pageTerminal:      {"Terminal", icTerminal},
	pageEditor:        {"Editor", icPencil},
	pageKeyboard:      {"Keyboard", icKeyboard},
	pageSessions:      {"Sessions", icSidebar},
	pageNotifications: {"Notifications", icBell},
	pageUpdates:       {"Updates", icUpdate},
}

// settingKind is how a setting is shown and changed.
type settingKind int

const (
	settingStepper settingKind = iota // one of several: the value between arrows that step it
	settingToggle                     // on or off: a switch
	settingAction                     // a word in the accent that does something
	settingChoice                     // one of a few, all in view
	settingSample                     // the terminal as it looks now
	settingSchemes                    // the colour schemes, as cards
	settingFont                       // a font of the list
	settingKey                        // a shortcut
)

type settingRow struct {
	page    settingsPage
	section string // the heading over it, "" when it continues the group above
	label   string
	desc    string // short helper text under the label
	words   string // what else the search finds it by
	kind    settingKind
	value   func(g *guiApp) string // "On" or "Off" for a toggle
	change  func(g *guiApp, step int)
	choices []string // of a settingChoice; value is one of them
	pick    func(g *guiApp, i int)
	shown   func(g *guiApp) bool // nil: always
	dark    bool                 // which schemes a settingSchemes offers
	action  *guiAction           // of a settingKey
}

func onOff(on bool) string { return map[bool]string{true: "On", false: "Off"}[on] }

// settingInert says whether an action's value is a state, drawn quietly,
// rather than something a click does.
func settingInert(v string) bool {
	return v == "Checking…" || strings.HasPrefix(v, "Restart to use")
}

var themeChoices = []string{"System", "Light", "Dark"}

var settingRows = []settingRow{
	{page: pageAppearance, kind: settingSample},
	{
		page: pageAppearance, section: "Colours", label: "Theme", desc: "System follows the desktop when it changes", words: "dark light mode follow",
		kind: settingChoice, choices: themeChoices,
		value: func(g *guiApp) string {
			return map[string]string{themeSystem: "System", themeLight: "Light", themeDark: "Dark"}[g.themeChoice()]
		},
		pick: func(g *guiApp, i int) {
			g.settings.GUITheme = []string{themeSystem, themeLight, themeDark}[i]
			g.applyTheme()
		},
	},
	{
		page: pageAppearance, label: "Dark colours", words: "color scheme theme palette", kind: settingSchemes, dark: true,
		shown: func(g *guiApp) bool { return g.themeChoice() != themeLight },
	},
	{
		page: pageAppearance, label: "Light colours", words: "color scheme theme palette", kind: settingSchemes,
		shown: func(g *guiApp) bool { return g.themeChoice() != themeDark },
	},
	{
		page: pageAppearance, section: "Text", label: "Font", desc: "The terminal's, one of the monospaced fonts installed", words: "family typeface monospace",
		kind:  settingAction,
		value: func(g *guiApp) string { return g.termFontName() },
	},
	{
		page: pageAppearance, label: "Size", desc: "Of the terminal's text, in points", words: "font text zoom", kind: settingStepper,
		value: func(g *guiApp) string { return textSizeLabel(g.fontSize(), g.settings.GUIFontSize == 0) },
		change: func(g *guiApp, step int) {
			g.settings.GUIFontSize = min(max(g.fontSize()+float32(step)*0.5, minGUIFontSize), maxGUIFontSize)
		},
	},
	{
		page: pageAppearance, label: "Ligatures", desc: "Draw => and != as one sign, where the font has it", words: "font join", kind: settingToggle,
		value:  func(g *guiApp) string { return onOff(!g.settings.NoLigatures) },
		change: func(g *guiApp, _ int) { g.settings.NoLigatures = !g.settings.NoLigatures },
	},

	{
		page: pageTerminal, section: "Scrolling", label: "Smooth scrolling", desc: "Glide through the history instead of jumping", kind: settingToggle,
		value:  func(g *guiApp) string { return onOff(!g.settings.NoSmoothScroll) },
		change: func(g *guiApp, _ int) { g.settings.NoSmoothScroll = !g.settings.NoSmoothScroll },
	},
	{
		page: pageTerminal, label: "Scroll speed", desc: "How far the wheel and trackpad scroll", kind: settingStepper,
		value: func(g *guiApp) string {
			sp := g.settings.GUIScrollSpeed
			if sp <= 0 {
				return "1x (default)"
			}
			return fmt.Sprintf("%.2gx", sp)
		},
		change: func(g *guiApp, step int) {
			speeds := []float32{0.5, 0.75, 1, 1.25, 1.5, 2}
			cur := g.settings.GUIScrollSpeed
			if cur <= 0 {
				cur = 1
			}
			i := slices.Index(speeds, cur)
			if i < 0 {
				i = 2
			}
			g.settings.GUIScrollSpeed = speeds[min(max(i+step, 0), len(speeds)-1)]
			if g.settings.GUIScrollSpeed == 1 {
				g.settings.GUIScrollSpeed = 0
			}
		},
	},

	{
		page: pageEditor, section: "Files", label: "Page beside the text", desc: "Edit Markdown and LaTeX with the page they make next to them", words: "preview split latex markdown", kind: settingToggle,
		value:  func(g *guiApp) string { return onOff(!g.settings.NoPageBeside) },
		change: func(g *guiApp, _ int) { g.settings.NoPageBeside = !g.settings.NoPageBeside },
	},
	{
		page: pageEditor, label: "Format when saving", desc: "Run the formatter for the kind of file, when it is installed", words: "prettier gofmt black", kind: settingToggle,
		value:  func(g *guiApp) string { return onOff(g.settings.FormatOnSave) },
		change: func(g *guiApp, _ int) { g.settings.FormatOnSave = !g.settings.FormatOnSave },
	},
	{
		page: pageEditor, section: "Tools", label: "Language servers", desc: "Errors, completion and more, from the servers installed where the file is", words: "lsp errors completion", kind: settingToggle,
		value: func(g *guiApp) string { return onOff(!g.settings.NoLanguageServers) },
		change: func(g *guiApp, _ int) {
			g.settings.NoLanguageServers = !g.settings.NoLanguageServers
			g.stopServers()
			if p := g.preview; p != nil && p.doc != nil && !g.settings.NoLanguageServers {
				p.lookAgain(g)
			}
		},
	},
	{
		page: pageEditor, label: "Projects allowed to run tools", desc: "Each is asked about once", words: "trust forget", kind: settingAction,
		shown: func(g *guiApp) bool { return len(g.settings.EditorProjects) > 0 },
		value: func(*guiApp) string { return "Ask again" },
		change: func(g *guiApp, step int) {
			if step > 0 {
				g.settings.EditorProjects = nil
				g.stopServers()
			}
		},
	},
	{
		page: pageEditor, label: toolsRowLabel, desc: "Choose the language server and the formatter yourself", words: "lsp add custom", kind: settingAction,
		value: func(*guiApp) string { return "Add…" },
		change: func(g *guiApp, step int) {
			if step > 0 {
				g.editTools("")
			}
		},
	},

	{
		page: pageSessions, section: "Sidebar", label: "Sort sessions by", desc: "Alphabetically, or the ones typed into last first", words: "order", kind: settingChoice,
		choices: []string{"Name", "Recent"},
		value:   func(g *guiApp) string { return map[bool]string{false: "Name", true: "Recent"}[g.sortByRecentUse()] },
		pick:    func(g *guiApp, i int) { g.settings.GUISort = []string{"", sortByRecent}[i] },
	},

	{
		page: pageNotifications, section: "Agents", label: "Notify when an agent finishes", desc: "A desktop notification when it is done or needs you", words: "mute alert", kind: settingToggle,
		value: func(g *guiApp) string { return onOff(!g.settings.MuteNotifications) },
		change: func(g *guiApp, _ int) {
			g.settings.MuteNotifications = !g.settings.MuteNotifications
			g.mu.Lock()
			g.mute = g.settings.MuteNotifications
			g.mu.Unlock()
		},
	},

	{
		page: pageUpdates, section: "Releases", label: "Look for updates", desc: "Check GitHub for new releases once a day", kind: settingToggle,
		value: func(g *guiApp) string { return onOff(updateChecksOn(g.settings)) },
		change: func(g *guiApp, _ int) {
			s := &g.settings
			s.NoUpdateCheck = !s.NoUpdateCheck
			switch {
			case s.NoUpdateCheck:
				g.upd.forget() // an update it found no longer shows
			case time.Since(readUpdateRecord().CheckedAt) >= updateCheckEvery:
				g.checkUpdateAsync()
			default:
				g.upd.restore(readUpdateRecord().Tag)
			}
		},
	},
	{
		page: pageUpdates, label: "lam " + shownVersion(), desc: "Look for a newer release now, or install it", words: "version about", kind: settingAction,
		value: func(g *guiApp) string { return g.upd.versionStatus() },
		change: func(g *guiApp, step int) {
			switch _, ok := g.upd.available(); {
			case step < 0:
			case ok:
				g.openUpdate()
			default:
				g.checkUpdateAsync()
			}
		},
	},
}

type settingsDialog struct {
	dialogFrame
	page   settingsPage
	search textField
	row    int
	reveal bool // bring the row into view
	keyed  bool // the keys moved through the rows: the current one is marked

	fonts     bool       // the list of fonts is open
	recording *guiAction // the action whose new shortcut is the next key pressed
	note      string     // what the last change of a shortcut did, or why it did not
	noteFor   *guiAction
	sample    termSample
}

func (g *guiApp) openSettings() { g.openSettingsAt(pageAppearance) }

// openHelp shows the shortcuts, which are a page of the settings.
func (g *guiApp) openHelp() { g.openSettingsAt(pageKeyboard) }

func (g *guiApp) openSettingsAt(p settingsPage) {
	g.overlay = &settingsDialog{page: p}
	g.fontList.read(g)
}

// rows are those in view: of the page, or what the search finds on all.
func (d *settingsDialog) rows(g *guiApp) []settingRow {
	query := strings.ToLower(strings.TrimSpace(d.search.String()))
	var out []settingRow
	add := func(r settingRow) {
		if query == "" && r.page == d.page || query != "" && r.matches(query) {
			out = append(out, r)
		}
	}
	section := ""
	for _, r := range settingRows {
		if r.shown != nil && !r.shown(g) {
			continue
		}
		if r.section != "" {
			section = r.section
		}
		n := len(out)
		add(r)
		if len(out) > n && r.kind != settingSample && (n == 0 || out[n-1].kind == settingSample || query != "") {
			out[n].section = section
		}
		if len(out) > n && r.label == toolsRowLabel {
			for _, e := range g.settings.EditorTools {
				out = append(out, settingRow{
					page: r.page, label: "." + e.Kind, desc: strings.Join(slices.DeleteFunc([]string{e.Server, e.Formatter}, func(s string) bool { return s == "" }), "  ·  "),
					kind:  settingAction,
					value: func(*guiApp) string { return "Change…" },
					change: func(g *guiApp, step int) {
						if step > 0 {
							g.editTools(e.Kind)
						}
					},
				})
			}
		}
		if len(out) > n && r.label == "Font" && d.fonts {
			for _, name := range append([]string{bundledFontName}, g.fontList.names...) {
				out = append(out, settingRow{page: r.page, label: name, kind: settingFont})
			}
		}
	}
	if len(g.settings.GUIKeys) > 0 {
		add(settingRow{
			page: pageKeyboard, section: "Changed", label: "Changed shortcuts", desc: "Give every action the key it came with", words: "reset default", kind: settingAction,
			value:  func(*guiApp) string { return "Reset all" },
			change: func(g *guiApp, _ int) { g.useShortcuts(nil) },
		})
	}
	section = ""
	for i := range guiActions {
		a := &guiActions[i]
		if a.section != "" {
			section = a.section
		}
		if a.help == "" {
			continue
		}
		var keys []string
		for _, c := range a.keys {
			keys = append(keys, c.String())
		}
		n := len(out)
		add(settingRow{page: pageKeyboard, label: a.help, words: "shortcut key " + section + " " + strings.Join(keys, " "), kind: settingKey, action: a})
		if len(out) > n && (section != "" || query != "") {
			out[n].section = section
		}
		if query == "" {
			section = ""
		}
	}
	if query != "" {
		// Found on several pages: each heading once, with its page.
		last := ""
		for i := range out {
			h := settingsPages[out[i].page].name
			if out[i].section != "" {
				h += " · " + out[i].section
			}
			if out[i].section = h; h == last {
				out[i].section = ""
			}
			last = h
		}
	}
	return out
}

func (r *settingRow) matches(query string) bool {
	if r.kind == settingSample {
		return false
	}
	all := strings.ToLower(strings.Join([]string{r.label, r.desc, r.words, settingsPages[r.page].name}, " "))
	for w := range strings.FieldsSeq(query) {
		if !strings.Contains(all, w) {
			return false
		}
	}
	return true
}

func (d *settingsDialog) goTo(p settingsPage) {
	d.page, d.row, d.scroll, d.keyed = p, 0, 0, false
	d.search.set("")
	d.fonts, d.recording, d.note, d.noteFor = false, nil, "", nil
}

// activate does what Enter, a click or the arrows do to a row.
func (d *settingsDialog) activate(g *guiApp, r settingRow, step int) {
	switch r.kind {
	case settingChoice:
		i := slices.Index(r.choices, r.value(g))
		r.pick(g, (i+max(step, -1)+len(r.choices))%len(r.choices))
	case settingSchemes:
		d.stepScheme(g, r.dark, step)
	case settingFont:
		g.chooseTermFont(r.label)
		return
	case settingKey:
		if r.action.id != "" {
			d.recording, d.note, d.noteFor = r.action, "", nil
		}
		return
	case settingSample:
		return
	case settingStepper, settingToggle, settingAction:
		if r.label == "Font" {
			d.fonts = !d.fonts
			return
		}
		r.change(g, step)
	}
	saveSettings(g.settings)
	if g.win != nil {
		g.win.Invalidate()
	}
}

func (d *settingsDialog) stepScheme(g *guiApp, dark bool, step int) {
	list := schemesFor(dark)
	cur := schemeNamed(dark, *g.schemeSetting(dark))
	i := slices.Index(list, cur)
	*g.schemeSetting(dark) = list[(i+step+len(list))%len(list)].id
	g.applyTheme()
}

// escape undoes the innermost thing before the settings close.
func (d *settingsDialog) escape(*guiApp) bool {
	switch {
	case d.recording != nil:
		d.recording = nil
	case len(d.search.buf) > 0:
		d.search.set("")
		d.row, d.scroll = 0, 0
	default:
		return false
	}
	return true
}

func (d *settingsDialog) text(_ *guiApp, s string) {
	if d.recording != nil || strings.TrimSpace(s) == "" && len(d.search.buf) == 0 {
		return
	}
	d.search.insert(s)
	d.row, d.scroll, d.keyed = 0, 0, false
}

func (d *settingsDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	pages := len(settingsPages)
	switch {
	case ev.Name == key.NameTab && ev.Modifiers.Contain(key.ModShift), ev.Name == key.NamePageUp:
		d.goTo((d.page + settingsPage(pages) - 1) % settingsPage(pages))
		return
	case ev.Name == key.NameTab, ev.Name == key.NamePageDown:
		d.goTo((d.page + 1) % settingsPage(pages))
		return
	}
	typing := len(d.search.buf) > 0
	if typing && !d.keyed && ev.Name != key.NameDownArrow && ev.Name != key.NameUpArrow && !isEnter(ev) {
		if d.search.key(ev) {
			d.row, d.scroll = 0, 0
		}
		return
	}
	if typing && ev.Name == key.NameDeleteBackward {
		d.search.key(ev)
		d.row, d.scroll, d.keyed = 0, 0, false
		return
	}
	rows := d.rows(g)
	d.row = min(d.row, max(0, len(rows)-1))
	if len(rows) == 0 {
		return
	}
	move := func(by int) {
		for i := d.row + by; i >= 0 && i < len(rows); i += by {
			if rows[i].kind != settingSample {
				d.row = i
				return
			}
		}
	}
	if !d.keyed {
		// The first key marks the current row; only then do keys move or change it.
		d.keyed, d.reveal = true, true
		if rows[d.row].kind == settingSample {
			move(1)
		}
		return
	}
	switch {
	case ev.Name == key.NameUpArrow:
		move(-1)
		d.reveal = true
	case ev.Name == key.NameDownArrow:
		move(1)
		d.reveal = true
	case ev.Name == key.NameLeftArrow:
		d.activate(g, rows[d.row], -1)
	case ev.Name == key.NameRightArrow, isEnter(ev), ev.Name == key.NameSpace:
		d.activate(g, rows[d.row], 1)
	}
}

// recordKey takes a key for the shortcut being chosen in the settings, and
// reports whether one was. A modifier by itself is no key yet.
func (g *guiApp) recordKey(ev key.Event) bool {
	d, ok := g.overlay.(*settingsDialog)
	if !ok || d.recording == nil || ev.Name == key.NameEscape {
		return false
	}
	switch ev.Name { //nolint:exhaustive // the modifiers' own names
	case key.NameCtrl, key.NameShift, key.NameAlt, key.NameSuper, key.NameCommand:
		return true
	}
	a := d.recording
	g.skipEdits = true // the character the key also types
	c := chord{ev.Modifiers & chordMods, ev.Name}
	d.noteFor = a
	if (ev.Name == key.NameDeleteBackward || ev.Name == key.NameDeleteForward) && c.mods == 0 {
		c = chord{}
	} else if d.note = usableChord(c); d.note != "" {
		return true // still waiting for one
	}
	d.recording, d.note = nil, ""
	if from := g.setShortcut(a, c); from != nil {
		d.note = "Taken from “" + from.help + "”."
	}
	if g.win != nil {
		g.win.Invalidate()
	}
	return true
}

// Sizes, in dp.
const (
	settingsW, settingsH = 880, 640
	settingsNavW         = 196
	settingsNavNarrow    = 52  // icons only
	settingsNarrow       = 660 // a dialog less wide than this has the narrow one
	settingRowH          = 52
	settingLineH         = 38 // a row without helper text
	settingHeadH         = 30
	settingGroupGap      = 14
	schemeCardH          = 62
)

// rowHeight is how tall a row is in a column w pixels wide.
func (d *settingsDialog) rowHeight(g *guiApp, gtx layout.Context, r settingRow, w int) int {
	switch r.kind {
	case settingSample:
		return d.sample.height(g, gtx) + 2*gtx.Dp(sp1)
	case settingSchemes:
		cols := schemeColumns(gtx, w)
		n := (len(schemesFor(r.dark)) + cols - 1) / cols
		return gtx.Dp(settingLineH) + n*gtx.Dp(schemeCardH+sp2) + gtx.Dp(sp1)
	case settingKey:
		if d.noteFor == r.action && d.note != "" {
			return gtx.Dp(settingLineH + 18)
		}
		return gtx.Dp(settingLineH)
	case settingFont:
		return gtx.Dp(settingLineH)
	case settingStepper, settingToggle, settingAction, settingChoice:
	}
	if r.desc == "" {
		return gtx.Dp(settingLineH)
	}
	return gtx.Dp(settingRowH)
}

func schemeColumns(gtx layout.Context, w int) int { return max(2, min(4, w/gtx.Dp(150))) }

func (d *settingsDialog) layout(g *guiApp, gtx layout.Context) {
	if g.dialogScrim(gtx, &d.dialogFrame) {
		g.closeDialog()
		return
	}
	size := gtx.Constraints.Max
	w, h := min(size.X-gtx.Dp(32), gtx.Dp(settingsW)), min(size.Y-gtx.Dp(32), gtx.Dp(settingsH))
	r := image.Rectangle{Max: image.Pt(w, h)}.Add(image.Pt((size.X-w)/2, (size.Y-h)/2))
	scrolled, done := g.dialogCard(gtx, &d.dialogFrame, r, 1)
	defer done()
	defer g.shift(gtx, r.Min)()

	narrow := w < gtx.Dp(settingsNarrow)
	navW := gtx.Dp(settingsNavW)
	if narrow {
		navW = gtx.Dp(settingsNavNarrow)
	}
	d.layoutNav(g, gtx, image.Pt(navW, h), narrow)

	// The page's name and the way out.
	pad, headH := gtx.Dp(20), gtx.Dp(52)
	title := settingsPages[d.page].name
	if len(d.search.buf) > 0 {
		title = "Results for “" + d.search.String() + "”"
	}
	b := gtx.Dp(28)
	x := image.Rect(w-gtx.Dp(12)-b, headH/2-b/2, w-gtx.Dp(12), headH/2-b/2+b)
	if g.iconButton(gtx, clickID{name: "set-close"}, x, "", false, iconSmall(icX)) {
		g.closeDialog()
		return
	}
	g.drawTextMid(gtx, image.Pt(navW+pad, headH/2), g.th.TitleSize, font.SemiBold, g.th.Text, title, x.Min.X-navW-2*pad)

	view := image.Rect(navW, headH, w, h-gtx.Dp(1))
	d.layoutRows(g, gtx, view, pad, scrolled)
}

// layoutNav draws the search and the pages.
func (d *settingsDialog) layoutNav(g *guiApp, gtx layout.Context, size image.Point, narrow bool) {
	rad := gtx.Dp(panelRadius)
	line := max(1, gtx.Dp(1))
	paint.FillShape(gtx.Ops, g.th.Sidebar, clip.RRect{Rect: image.Rect(line, line, size.X, size.Y-line), NW: rad, SW: rad}.Op(gtx.Ops))
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(size.X-line, line, size.X, size.Y-line)).Op())
	pad := gtx.Dp(sp2 + 2)
	y := pad
	if !narrow {
		f := image.Rect(pad, y, size.X-pad, y+gtx.Dp(fieldH))
		searching := len(d.search.buf) > 0
		border := g.th.Border
		if searching {
			border = g.th.Accent
		}
		g.surface(gtx, f, radMd, g.th.Surface, border)
		is := iconSizeSmall(gtx)
		drawIcon(gtx, icSearch, image.Pt(f.Min.X+gtx.Dp(9)+is/2, (f.Min.Y+f.Max.Y)/2), is, g.th.TextFaint)
		g.fieldText(gtx, &d.search, image.Rect(f.Min.X+gtx.Dp(16)+is, f.Min.Y, f.Max.X-gtx.Dp(8), f.Max.Y), g.th.SmallSize, "Search settings", true)
		y = f.Max.Y + gtx.Dp(sp2)
	}
	for i, p := range settingsPages {
		row := image.Rect(pad, y, size.X-pad, y+gtx.Dp(listRowH))
		y = row.Max.Y + gtx.Dp(2)
		c := g.clickable(clickID{name: "set-page", i: i})
		if c.Clicked(gtx) {
			d.goTo(settingsPage(i))
			gtx.Execute(op.InvalidateCmd{})
		}
		on := settingsPage(i) == d.page && len(d.search.buf) == 0
		func() {
			defer clickAt(gtx, c, row, func(gtx layout.Context) {
				g.rowBackground(gtx, row.Size(), on, c.Hovered())
				pointer.CursorPointer.Add(gtx.Ops)
			}).Pop()
			col, icol := g.th.TextDim, g.th.TextFaint
			if on {
				col, icol = g.th.Text, g.th.Accent
			}
			is, x := iconSize(gtx), gtx.Dp(sp2)
			drawIcon(gtx, p.icon, image.Pt(x+is/2, row.Dy()/2), is, icol)
			if !narrow {
				x += is + gtx.Dp(10)
				g.drawTextMid(gtx, image.Pt(x, row.Dy()/2), g.th.UISize, font.Medium, col, p.name, row.Dx()-x-gtx.Dp(sp1))
			}
		}()
		if narrow && c.Hovered() {
			g.tooltip(gtx, row, p.name)
		}
	}
}

// layoutRows draws the rows in groups, each on a card under its heading.
func (d *settingsDialog) layoutRows(g *guiApp, gtx layout.Context, view image.Rectangle, pad, scrolled int) {
	rows := d.rows(g)
	w := view.Dx() - 2*pad
	if len(rows) == 0 {
		g.drawTextMid(gtx, image.Pt(view.Min.X+pad, view.Min.Y+gtx.Dp(sp5)), g.th.UISize, font.Normal, g.th.TextDim, "No setting is called that.", w)
		return
	}
	heights := make([]int, len(rows))
	total := gtx.Dp(sp4)
	for i, r := range rows {
		heights[i] = d.rowHeight(g, gtx, r, w)
		total += heights[i]
		if r.section != "" {
			total += gtx.Dp(settingHeadH)
			if i > 0 {
				total += gtx.Dp(settingGroupGap)
			}
		}
	}
	maxScroll := max(0, total-view.Dy())
	d.scroll = max(0, min(d.scroll+scrolled, maxScroll))

	st := clip.Rect(view).Push(gtx.Ops)
	x, y := view.Min.X+pad, view.Min.Y-d.scroll
	for i := 0; i < len(rows); {
		if rows[i].section != "" {
			if i > 0 {
				y += gtx.Dp(settingGroupGap)
			}
			g.sectionLabel(gtx, image.Pt(x+gtx.Dp(2), y+gtx.Dp(settingHeadH)/2), rows[i].section, w)
			y += gtx.Dp(settingHeadH)
		}
		end, gh := i+1, heights[i]
		for rows[i].kind != settingSample && end < len(rows) && rows[end].section == "" {
			gh += heights[end]
			end++
		}
		group := image.Rect(x, y, x+w, y+gh)
		if rows[i].kind != settingSample {
			g.surface(gtx, group, radMd, g.th.Surface, color.NRGBA{})
		}
		func() {
			defer clip.UniformRRect(group, gtx.Dp(radMd)).Push(gtx.Ops).Pop()
			for ; i < end; i++ {
				r := image.Rect(x, y, x+w, y+heights[i])
				y = r.Max.Y
				if d.reveal && i == d.row {
					if by := revealDelta(r, view, gtx.Dp(sp2)); by != 0 {
						d.scroll += by
						gtx.Execute(op.InvalidateCmd{})
					}
					d.reveal = false
				}
				if !r.Overlaps(view) {
					continue
				}
				d.layoutRow(g, gtx, i, rows[i], r)
				if i+1 < end && rows[i].kind != settingFont {
					paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect(image.Rect(r.Min.X+gtx.Dp(rowInset), r.Max.Y-max(1, gtx.Dp(1)), r.Max.X-gtx.Dp(rowInset), r.Max.Y)).Op())
				}
			}
		}()
		if group.Overlaps(view) && rows[end-1].kind != settingSample {
			g.surface(gtx, group, radMd, color.NRGBA{}, g.th.Border)
		}
	}
	st.Pop()
	if maxScroll > 0 {
		g.scrollThumb(gtx, image.Rect(0, view.Min.Y, view.Max.X-gtx.Dp(6), view.Max.Y), d.scroll, maxScroll, total)
	}
}

func (d *settingsDialog) layoutRow(g *guiApp, gtx layout.Context, i int, row settingRow, r image.Rectangle) {
	switch row.kind {
	case settingSample:
		d.sample.draw(g, gtx, r)
		return
	case settingSchemes:
		d.layoutSchemes(g, gtx, i, row, r)
		return
	case settingStepper, settingToggle, settingAction, settingChoice, settingFont, settingKey:
	}
	c := g.clickable(clickID{name: "setting", i: i})
	pressable := row.kind != settingStepper && row.kind != settingChoice && (row.kind != settingKey || row.action.id != "")
	if c.Clicked(gtx) && pressable {
		d.row = i
		d.activate(g, row, 1)
		gtx.Execute(op.InvalidateCmd{})
	}
	defer clickAt(gtx, c, r, func(gtx layout.Context) {
		if i == d.row && d.keyed {
			paint.FillShape(gtx.Ops, g.th.Selected, clip.Rect{Max: r.Size()}.Op())
		} else if c.Hovered() && pressable {
			paint.FillShape(gtx.Ops, g.th.Hover, clip.Rect{Max: r.Size()}.Op())
		}
		if pressable {
			pointer.CursorPointer.Add(gtx.Ops)
		}
	}).Pop()
	inset := gtx.Dp(rowInset)
	cy, right := r.Dy()/2, r.Dx()-inset
	ctrlW := 0
	switch row.kind {
	case settingToggle:
		on := row.value(g) == "On"
		g.toggleSwitch(gtx, right, cy, on)
		ctrlW = gtx.Dp(32)
	case settingAction:
		ctrlW = d.layoutAction(g, gtx, row, right, cy)
	case settingStepper:
		ctrlW = d.layoutStepper(g, gtx, i, row, right, cy)
	case settingChoice:
		ctrlW = d.layoutChoice(g, gtx, i, row, right, cy)
	case settingFont:
		d.layoutFont(g, gtx, row, r.Size())
		return
	case settingKey:
		cy = gtx.Dp(settingLineH) / 2
		ctrlW = d.layoutKey(g, gtx, i, row.action, right, cy)
		if d.noteFor == row.action && d.note != "" {
			g.drawTextMid(gtx, image.Pt(inset, cy+gtx.Dp(20)), g.th.TinySize, font.Normal, g.th.Unread, d.note, r.Dx()-2*inset)
		}
	case settingSample, settingSchemes:
	}
	// The words take the room the control at the right leaves.
	labelMax := max(1, right-ctrlW-gtx.Dp(sp4)-inset)
	if row.desc != "" {
		g.drawTextMid(gtx, image.Pt(inset, cy-gtx.Dp(9)), g.th.UISize, font.Medium, g.th.Text, row.label, labelMax)
		g.drawTextMid(gtx, image.Pt(inset, cy+gtx.Dp(9)), g.th.TinySize, font.Normal, g.th.TextDim, row.desc, labelMax)
	} else {
		g.drawTextMid(gtx, image.Pt(inset, cy), g.th.UISize, font.Normal, g.th.Text, row.label, labelMax)
	}
}

func (d *settingsDialog) layoutAction(g *guiApp, gtx layout.Context, row settingRow, right, cy int) int {
	value := row.value(g)
	if row.label == "Font" {
		is := iconSizeSmall(gtx)
		drawIcon(gtx, map[bool]iconID{false: icChevronDown, true: icChevronUp}[d.fonts], image.Pt(right-is/2, cy), is, g.th.TextFaint)
		return is + gtx.Dp(6) + g.drawTextRightMid(gtx, image.Pt(right-is-gtx.Dp(6), cy), g.th.SmallSize, g.th.Text, value)
	}
	col := g.th.Accent
	if settingInert(value) {
		col = g.th.TextFaint
	}
	return g.drawTextRightMid(gtx, image.Pt(right, cy), g.th.SmallSize, col, value)
}

func (d *settingsDialog) layoutStepper(g *guiApp, gtx layout.Context, i int, row settingRow, right, cy int) int {
	b, valueW := gtx.Dp(28), gtx.Dp(92)
	box := image.Rect(right-2*b-valueW, cy-b/2, right, cy-b/2+b)
	g.surface(gtx, box, radSm, g.th.Raised, g.th.Border)
	arrow := func(name string, step int, ic iconID, r image.Rectangle) {
		c := g.clickable(clickID{name: name, i: i})
		if c.Clicked(gtx) {
			d.row = i
			d.activate(g, row, step)
			gtx.Execute(op.InvalidateCmd{})
		}
		col := g.th.TextDim
		if c.Hovered() {
			col = g.th.Text
		}
		clickArea(gtx, c, r, func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
		drawIcon(gtx, ic, r.Min.Add(r.Max).Div(2), iconSizeSmall(gtx), col)
	}
	arrow("setting-prev", -1, icChevronLeft, image.Rect(box.Min.X, box.Min.Y, box.Min.X+b, box.Max.Y))
	arrow("setting-next", 1, icChevronRight, image.Rect(box.Max.X-b, box.Min.Y, box.Max.X, box.Max.Y))
	value := row.value(g)
	_, vw, _ := g.shape(gtx, g.th.SmallSize, font.Normal, value, valueW)
	g.drawTextMid(gtx, image.Pt(box.Min.X+b+(valueW-vw)/2, cy), g.th.SmallSize, font.Normal, g.th.Text, value, valueW)
	return box.Dx()
}

func (d *settingsDialog) layoutChoice(g *guiApp, gtx layout.Context, i int, row settingRow, right, cy int) int {
	h, padX, in := gtx.Dp(28), gtx.Dp(12), gtx.Dp(2)
	widths, total := make([]int, len(row.choices)), 2*in
	for k, s := range row.choices {
		_, tw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, s, 1<<20)
		widths[k] = tw + 2*padX
		total += widths[k]
	}
	box := image.Rect(right-total, cy-h/2, right, cy-h/2+h)
	g.surface(gtx, box, radSm+2, g.th.Raised, g.th.Border)
	x, value := box.Min.X+in, row.value(g)
	for k, s := range row.choices {
		r := image.Rect(x, box.Min.Y+in, x+widths[k], box.Max.Y-in)
		x = r.Max.X
		c := g.clickable(clickID{name: "setting-choice", i: i*8 + k})
		if c.Clicked(gtx) {
			d.row = i
			row.pick(g, k)
			saveSettings(g.settings)
			gtx.Execute(op.InvalidateCmd{})
		}
		col := g.th.TextDim
		if s == value {
			col = g.th.AccentText
			g.surface(gtx, r, radSm, g.th.Accent, color.NRGBA{})
		} else if c.Hovered() {
			col = g.th.Text
		}
		clickArea(gtx, c, r, func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
		g.drawTextMid(gtx, image.Pt(r.Min.X+padX, cy), g.th.SmallSize, font.Medium, col, s, widths[k])
	}
	return total
}

// layoutKey draws an action's keys, and what gives it back its own.
func (d *settingsDialog) layoutKey(g *guiApp, gtx layout.Context, i int, a *guiAction, right, cy int) int {
	start := right
	if _, changed := g.settings.GUIKeys[a.id]; changed && a.id != "" {
		b := gtx.Dp(24)
		r := image.Rect(right-b, cy-b/2, right, cy-b/2+b)
		right = r.Min.X - gtx.Dp(6)
		if g.iconButton(gtx, clickID{name: "key-reset", i: i}, r, "", false, iconSmall(icUndo)) {
			g.resetShortcut(a.id)
			d.note, d.noteFor = "", nil
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	if d.recording == a {
		w := g.drawTextRightMid(gtx, image.Pt(right-gtx.Dp(8), cy), g.th.TinySize, g.th.Accent, "Press the keys · Backspace for none")
		h := gtx.Dp(24)
		g.surface(gtx, image.Rect(right-w-gtx.Dp(16), cy-h/2, right, cy-h/2+h), radSm, color.NRGBA{}, g.th.Accent)
		return start - right + w + gtx.Dp(16)
	}
	var keys []string
	for _, c := range a.keys {
		keys = append(keys, c.String())
	}
	if len(keys) == 0 {
		return start - right + g.drawTextRightMid(gtx, image.Pt(right, cy), g.th.TinySize, g.th.TextFaint, "None")
	}
	return start - right + g.keyChips(gtx, right, cy, strings.Join(keys[:min(2, len(keys))], ", "), true)
}

// layoutSchemes draws the colour schemes, each in its own colours.
func (d *settingsDialog) layoutSchemes(g *guiApp, gtx layout.Context, i int, row settingRow, r image.Rectangle) {
	inset, gap := gtx.Dp(rowInset), gtx.Dp(sp2)
	if i == d.row && d.keyed {
		paint.FillShape(gtx.Ops, g.th.Selected, clip.Rect(r).Op())
	}
	g.drawTextMid(gtx, image.Pt(r.Min.X+inset, r.Min.Y+gtx.Dp(settingLineH)/2), g.th.UISize, font.Medium, g.th.Text, row.label, r.Dx())
	cols := schemeColumns(gtx, r.Dx())
	cw, ch := (r.Dx()-2*inset-(cols-1)*gap)/cols, gtx.Dp(schemeCardH)
	cur := schemeNamed(row.dark, *g.schemeSetting(row.dark))
	base := 0
	if row.dark {
		base = 64
	}
	for k, s := range schemesFor(row.dark) {
		at := image.Pt(r.Min.X+inset+k%cols*(cw+gap), r.Min.Y+gtx.Dp(settingLineH)+k/cols*(ch+gap))
		cr := image.Rectangle{Min: at, Max: at.Add(image.Pt(cw, ch))}
		c := g.clickable(clickID{name: "scheme", i: base + k})
		if c.Clicked(gtx) {
			d.row = i
			*g.schemeSetting(row.dark) = s.id
			g.applyTheme()
			saveSettings(g.settings)
			gtx.Execute(op.InvalidateCmd{})
		}
		g.schemeCard(gtx, c, cr, s, s == cur)
	}
}

func (g *guiApp) schemeCard(gtx layout.Context, c *widget.Clickable, r image.Rectangle, s *colorScheme, chosen bool) {
	th := s.theme()
	border := mix(th.Bg, th.TermFg, 0.2)
	if c.Hovered() {
		border = mix(th.Bg, th.TermFg, 0.5)
	}
	if chosen {
		border = g.th.Accent
	}
	g.surface(gtx, r, radMd, th.Bg, border)
	if chosen { // twice as thick
		g.surface(gtx, r.Inset(max(1, gtx.Dp(1))), radMd, color.NRGBA{}, border)
	}
	clickArea(gtx, c, r, func(gtx layout.Context) { pointer.CursorPointer.Add(gtx.Ops) })
	pad := gtx.Dp(10)
	nameW := r.Dx() - 2*pad
	if chosen {
		is := iconSizeSmall(gtx)
		drawIcon(gtx, icCheck, image.Pt(r.Max.X-pad-is/2, r.Min.Y+gtx.Dp(20)), is, readable(rgbOr(s.accent, th.Accent), th.Bg, 3))
		nameW -= is + gtx.Dp(4)
	}
	g.drawTextMid(gtx, image.Pt(r.Min.X+pad, r.Min.Y+gtx.Dp(20)), g.th.SmallSize, font.Medium, readable(th.TermFg, th.Bg, 4.5), s.name, nameW)
	dot, x := float32(gtx.Dp(4)), float32(r.Min.X+pad)
	for _, k := range []int{1, 3, 2, 6, 4, 5} {
		fillCircle(gtx, layout.FPt(image.Pt(int(x+dot), r.Max.Y-gtx.Dp(18))), dot, th.Palette16[k])
		x += 2*dot + float32(gtx.Dp(5))
	}
}

func rgbOr(c uint32, other color.NRGBA) color.NRGBA {
	if c == 0 {
		return other
	}
	return rgb(c)
}

// textSizeLabel says a size, and that it is the default.
func textSizeLabel(size float32, desktop bool) string {
	label := strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.1f", size), "0"), ".")
	if desktop {
		label += " (default)"
	}
	return label
}
