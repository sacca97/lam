//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"io"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/font/gofont"
	giofont "gioui.org/font/opentype"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/system"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"golang.org/x/image/math/fixed"
)

// The GUI offers what the TUI does, the way a desktop application does it:
// a click picks the pane that gets the keyboard, actions are buttons, menus
// and dialogs, and lam's own shortcuts use Ctrl+Shift so that every key a
// program understands (Ctrl+D, Ctrl+Q, Ctrl+arrows) reaches the program.

const (
	defaultGUIFontSize = 14
	minGUIFontSize     = 8
	maxGUIFontSize     = 32
	defaultSidebarDp   = 268
	minSidebarDp       = 160
)

// What receives the keyboard.
type guiFocus int

const (
	focusMain guiFocus = iota // the selected pane
	focusFilter
)

type guiApp struct {
	watch       *sessionWatch // this machine's server, telling when its sessions change
	copyMu      sync.Mutex
	copyQueue   []string // text programs copied with OSC 52, for the next frame
	copyHooked  bool
	th          guiTheme
	win         *app.Window
	dirty       *dirtyFlag
	shaper      *text.Shaper
	fb          *fallbackFonts
	settings    uiSettings
	launchDir   string
	localHost   string // cached name of this machine
	autoConnect string // a host to connect to once the window is up (lam ssh HOST)
	pathSource  sessionDirectorySource
	remote      atomic.Bool
	mb          *multiBackend // this machine's sessions and the connected host's
	restorer    sessionRestorer
	upd         guiUpdate // the newer release, if any, and the install

	// Shared with the list refresher and notification callbacks.
	mu            sync.Mutex
	sessions      []sessionInfo
	rowsVer       atomic.Uint64 // bumped when sessions change in place, for the row cache
	listed        bool          // the list was read at least once
	listErr       string
	openReq       string
	windowFocused bool
	mute          bool
	nsView        uintptr              // the macOS window's view, to style its title bar
	statusSince   map[string]time.Time // when each session's status last changed
	lastStatus    map[string]string
	connRes       *connectResult // a finished connection attempt
	login         *sshLogin      // a pane where ssh asks to log in
	loginTried    string         // the host just logged in to: if ssh still asks, say so

	// Everything below belongs to the UI goroutine.
	connID    int          // the connection attempt that counts
	gen       atomic.Int64 // counts backend switches
	selected  string
	filter    string
	title     string // the window title now set
	toasts    []toast
	sideAnim  float32 // how far the sidebar is out: 0 hidden, 1 shown
	sideAt    time.Time
	sideInit  bool
	filterEd  textField // the search field's editor; filter is its text
	collapsed map[string]bool
	focus     guiFocus
	rowCache  rowCache
	shapes    map[shapeKey]shapedLine
	shapesOld map[shapeKey]shapedLine

	layouts    paneLayouts          // the split layouts, saved in the settings
	single     *paneNode            // the layout of a session shown alone
	panes      map[string]*guiPane  // the sessions attached for drawing
	pending    map[string]time.Time // panes whose session was started but is not listed yet
	zoomed     bool                 // the selected pane fills the main area
	probe      *termView            // measures the grid of a pane not attached yet
	termFont   *termFont            // shared terminal font across panes
	termFontPx float64
	attachFail map[string]time.Time
	attaching  map[string]bool // remote panes whose attach is under way
	emptyTried bool            // a shell was started for an empty machine

	dlg     dialog
	message string

	rowClicks  map[string]*widget.Clickable
	rowTags    map[string]*bool
	keyFilters []event.Filter
	headers    map[string]*widget.Clickable
	buttons    map[string]*widget.Clickable
	hits       map[string]bool // buttons clicked, read before they are laid out
	list       layout.List
	pruned     struct {
		ver   uint64
		n     int
		first *sessionInfo
	}
	uiMu      sync.Mutex
	uiTasks   []func() // work that finished off the UI goroutine and must change UI state
	revealSel bool     // the sidebar scrolls the selected row into view on the next layout
	keyTag    bool
	lastMods  key.Modifiers
	skipEdits bool // drop typed text until the next key press
	hideSide  bool
	sideHost  string // the machine whose sessions the sidebar lists; "" is this one
	holdName  string // a session read by selecting it stays under Unread until another is selected
	sideTag   bool   // sidebar edge drag
	dragging  int    // 0 none, 1 sidebar edge
	lastEdge  time.Time
	menu      *rowMenu
	ctxMenu   *contextMenu
	pressTag  bool
	lastPress image.Point // window position of the last pointer press
	finishes  *finishWatcher
	notices   noticeWatcher
	maximized bool
}

// sharedTermFont returns the terminal font at px device pixels, recreating it
// when px changes and closing the previous one.
func (g *guiApp) sharedTermFont(px float64) *termFont {
	if g.termFont != nil && g.termFontPx == px {
		return g.termFont
	}
	if g.termFont != nil {
		g.termFont.close()
	}
	g.termFont, g.termFontPx = newTermFont(px, g.fb), px
	return g.termFont
}

// fontSize is the terminal text size in sp: the zoomed size, or 14. The
// desktop picks the font, not its size: desktop sizes are set for menus.
func (g *guiApp) fontSize() float32 {
	if g.settings.GUIFontSize > 0 {
		return g.settings.GUIFontSize
	}
	return defaultGUIFontSize
}

// guiBuilt says whether this binary can open the window.
const guiBuilt = true

func guiCmd(args []string) {
	// Started from the Dock or Finder, the window has no shell's PATH, and the
	// agents installed in ~/.local/bin or ~/.bun/bin would not be found.
	go useLoginShellPATH()
	go upgradeServerIfOlder() // a newer lam takes the session server over
	go refreshFontCache(10 * time.Second)
	g := newGUIApp(nil)
	if len(args) >= 2 && args[0] == "ssh" {
		// Connected from inside the window, so a host key, a password or a
		// failure is shown there: this process has no terminal of its own.
		g.autoConnect = args[1]
	}
	go func() {
		err := g.run()
		if c, ok := backend().(interface{ Close() }); ok {
			c.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "lam gui:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}()
	app.Main()
}

// newGUIState builds the application without touching any session.
func newGUIState() *guiApp {
	g := &guiApp{
		th:          defaultGUITheme(),
		dirty:       newDirtyFlag(),
		settings:    loadSettings(),
		finishes:    newFinishWatcher(),
		list:        layout.List{Axis: layout.Vertical},
		collapsed:   map[string]bool{},
		attachFail:  map[string]time.Time{},
		attaching:   map[string]bool{},
		panes:       map[string]*guiPane{},
		pending:     map[string]time.Time{},
		rowClicks:   map[string]*widget.Clickable{},
		rowTags:     map[string]*bool{},
		headers:     map[string]*widget.Clickable{},
		buttons:     map[string]*widget.Clickable{},
		hits:        map[string]bool{},
		statusSince: map[string]time.Time{},
		lastStatus:  map[string]string{},
		pathSource:  localDirectorySource{},
		mb:          newMultiBackend(nativeBackend{}),
	}
	if g.settings.GUIFontSize < minGUIFontSize || g.settings.GUIFontSize > maxGUIFontSize {
		g.settings.GUIFontSize = 0 // follow the desktop
	}
	g.mute = g.settings.MuteNotifications
	name := g.settings.GUITheme
	if env := os.Getenv("LAM_GUI_THEME"); env != "" {
		name = env
	}
	g.th = themeNamed(name)
	for _, cwd := range g.settings.CollapsedProjects {
		g.collapsed[cwd] = true
	}
	g.shaper = newUIShaper()
	go func() {
		termFonts() // the terminal font too, before the answers are saved
		saveFontCache()
	}()
	g.fb = newFallbackFonts(func() {
		if g.win != nil {
			g.win.Invalidate()
		}
	})
	g.layouts = loadLayouts(g.settings.Layouts)
	return g
}

// newGUIApp builds the application on this machine's sessions, plus a remote
// host's when one is given.
func newGUIApp(remote SessionBackend) *guiApp {
	g := newGUIState()
	if remote != nil {
		g.mb.SetRemote(remote)
		g.remote.Store(true)
	}
	setBackend(g.mb)
	if src, ok := g.mb.local.(sessionDirectorySource); ok {
		g.pathSource = src
	}
	if dir, err := g.pathSource.WorkingDirectory(); err == nil {
		g.launchDir = dir
	}
	g.selected = lastSelectedSession()
	g.applySessions(listSessionsWithError())
	if r, ok := g.mb.local.(sessionRestorer); ok {
		g.restorer = r
		if entries, err := r.RestorableSessions(); err == nil && len(entries) > 0 {
			g.dlg = dialog{kind: dlgRestore, restore: entries}
		}
	}
	return g
}

// applySessions installs a freshly read list and reports whether anything the
// window shows changed.
func (g *guiApp) applySessions(list []sessionInfo, err error) (changed bool) {
	if err == nil {
		slices.SortStableFunc(list, func(a, b sessionInfo) int {
			switch {
			case sessionLess(a, b):
				return -1
			case sessionLess(b, a):
				return 1
			}
			return 0
		})
	}
	labelSessions(list)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		changed = g.listErr != err.Error()
		g.listErr = err.Error()
		return changed
	}
	changed = g.listErr != "" || !g.listed || !slices.Equal(g.sessions, list)
	g.listErr, g.listed = "", true
	if changed {
		g.sessions = list
		g.rowsVer.Add(1)
	}
	// Note when each session's status changes, for "working · 4m". A status
	// seen for the first time has no known start.
	now := time.Now()
	seen := map[string]bool{}
	for _, s := range list {
		seen[s.Name] = true
		status := s.Phase().String()
		if prev, ok := g.lastStatus[s.Name]; ok && prev != status {
			g.statusSince[s.Name] = now
		}
		g.lastStatus[s.Name] = status
	}
	for name := range g.lastStatus {
		if !seen[name] {
			delete(g.lastStatus, name)
			delete(g.statusSince, name)
		}
	}
	return changed
}

// refreshAsync is refreshSessions for the UI goroutine: the list is read in
// the background, so a slow host does not freeze the window.
func (g *guiApp) refreshAsync() {
	go func() {
		if g.refreshSessions() {
			g.dirty.Store(true)
			g.wake()
		}
	}()
}

// refreshSessions re-reads the session list and reports whether the window
// needs a redraw because of it.
func (g *guiApp) refreshSessions() (changed bool) {
	gen := g.gen.Load()
	list, err := listSessionsWithError()
	if g.gen.Load() != gen {
		return false // the window moved to another host meanwhile
	}
	changed = g.applySessions(list, err)
	if err != nil {
		return changed
	}
	g.mu.Lock()
	selected, focused, mute := g.selected, g.windowFocused, g.mute
	g.mu.Unlock()
	if g.remote.Load() {
		// The agents run elsewhere; this machine must stay up to keep the link.
		for _, s := range list {
			if s.Host != "" && s.Working() {
				guiAwake.Touch()
				break
			}
		}
	}
	if focused && g.clearSeen(selected) {
		changed = true
	}
	now := time.Now()
	visible := list
	for _, s := range g.notices.update(visible) {
		if !mute && !(focused && s.Name == selected) {
			g.notifyOpen(s.Name, s.Name, s.Notice)
		}
	}
	for _, s := range g.finishes.update(visible, now) {
		if mute || (focused && s.Name == selected) || noticedRecently(s, now) {
			continue
		}
		title, body := finishNotification(s, shortenHomePath(s.CWD, g.sourceFor(s.Host)), hostOrNative(s.Host))
		g.notifyOpen(s.Name, title, body)
	}
	return changed
}

// notifyOpen posts a notification that brings the window up on the session.
func (g *guiApp) notifyOpen(name, title, body string) {
	notify(title, body, func() {
		g.mu.Lock()
		g.openReq = name
		g.mu.Unlock()
		g.win.Perform(system.ActionRaise)
		g.win.Invalidate()
	})
}

// clearSeen drops the Done mark of the session in front of the person: it
// finished while they watched.
func (g *guiApp) clearSeen(name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range g.sessions {
		if g.sessions[i].Name == name && g.sessions[i].Unread {
			sessions := slices.Clone(g.sessions)
			sessions[i].Unread = false
			g.sessions = sessions
			g.holdName = name // it stays where it was in the list
			g.rowsVer.Add(1)
			go clearUnread(name)
			return true
		}
	}
	return false
}

// pollInterval is how long to wait between session list reads: a window nobody
// is looking at polls less often, and so does a remote host, where each read
// costs a round trip.
//
// This machine's sessions are not polled while its server says when they
// change (server.go): then the list is read on each change, and every 30s
// in case.
func (g *guiApp) pollInterval() time.Duration {
	usual := time.Second
	g.mu.Lock()
	if !g.windowFocused {
		usual = 3 * time.Second
	}
	g.mu.Unlock()
	var local, remote []sessionInfo
	for _, s := range g.allSessions() {
		if s.Host == "" {
			local = append(local, s)
		} else {
			remote = append(remote, s)
		}
	}
	d := usual
	if g.watch != nil && g.watch.listEvery(local) > time.Second {
		d = g.watch.listEvery(local)
	}
	if !g.remote.Load() {
		return d
	}
	// A remote host's list costs a round trip: twice the usual pace, unless
	// its server says when it changes (remoteSessionBackend.Watch).
	r := 2 * usual
	if rb, _ := g.mb.Remote(); rb != nil {
		if sb, ok := rb.(*sshSessionBackend); ok {
			if every := sb.listEvery(remote); every > 0 {
				r = every
			}
		}
	}
	return min(d, r)
}

var guiAwake = newKeepAwake()

// setTheme switches between the dark and the light look while running.
func (g *guiApp) setTheme(name string) {
	g.th = themeNamed(name)
	for _, gp := range g.panes {
		gp.view.applyColors()
	}
	g.styleWindow()
	g.win.Invalidate()
}

func (g *guiApp) run() error {
	g.win = new(app.Window)
	g.win.Option(app.Title("lam"), app.Size(1240, 780), app.MinSize(560, 340))
	if guiOwnTitleBar || guiMac {
		// On macOS this keeps the native buttons, moved into the sidebar's top
		// row (see gui_style_darwin.go), and drops the bar they sat in.
		g.win.Option(app.Decorated(false))
	}
	go func() {
		for range g.dirty.wake {
			g.win.Invalidate()
		}
	}()
	g.watch = newSessionWatch()
	go func() {
		for {
			select {
			case <-g.watch.events: // the server says something changed
			case <-time.After(g.pollInterval()):
			}
			if g.refreshSessions() {
				g.win.Invalidate()
			}
		}
	}()
	g.startUpdateChecks()
	// Killed rather than closed: close the window the normal way, so the
	// temporary shell is still cleaned up.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(stop)
	go func() {
		for range stop {
			g.win.Perform(system.ActionClose)
		}
	}()
	var ops op.Ops
	for {
		ev := g.win.Event()
		g.platformEvent(ev)
		switch e := ev.(type) {
		case app.DestroyEvent:
			g.shutdown()
			return e.Err
		case app.ConfigEvent:
			g.mu.Lock()
			changed := g.windowFocused != e.Config.Focused
			g.windowFocused = e.Config.Focused
			g.mu.Unlock()
			g.maximized = e.Config.Mode == app.Maximized || e.Config.Mode == app.Fullscreen
			if changed {
				if v := g.focusedView(); v != nil { // only the pane that has the keyboard
					v.windowFocus(e.Config.Focused)
				}
			}
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			g.layout(gtx)
			e.Frame(gtx.Ops)
		}
	}
}

// shutdown leaves every session running, as detaching from the TUI does.
func (g *guiApp) shutdown() {
	saveFontCache() // fallback fonts found while it ran
	for name := range g.panes {
		g.dropPane(name)
	}
	if g.termFont != nil {
		g.termFont.close()
		g.termFont = nil
	}
	guiAwake.Release()
}

func (g *guiApp) allSessions() []sessionInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sessions
}

func (g *guiApp) visible() []sessionInfo { return filteredSessions(g.allSessions(), g.filter) }

func (g *guiApp) selectedInfo() (sessionInfo, bool) {
	for _, s := range g.visible() {
		if s.Name == g.selected {
			return s, true
		}
	}
	return sessionInfo{}, false
}

// updateTitle names the window after the session in front, with how many
// sessions wait unread, so the taskbar says so while lam is in the background.
func (g *guiApp) updateTitle() {
	title := "lam"
	if s, ok := g.selectedInfo(); ok {
		title += " · " + displayName(s)
	}
	unread := 0
	for _, s := range g.allSessions() {
		if s.Unread {
			unread++
		}
	}
	if unread > 0 {
		title = fmt.Sprintf("(%d) %s", unread, title)
	}
	if title != g.title {
		g.title = title
		if g.win != nil {
			g.win.Option(app.Title(title))
			g.placeWindowButtons() // setting an option hides them again
		}
	}
}

func (g *guiApp) say(format string, args ...any) {
	g.sayAction("", nil, format, args...)
}

// toast is a message over the window: it goes by itself, or when clicked, and
// may offer one action.
type toast struct {
	text   string
	until  time.Time
	action string
	run    func()
}

const maxToasts = 4

// sayAction shows a message with a button that runs act (none when label is empty).
func (g *guiApp) sayAction(label string, act func(), format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	g.message = text
	t := toast{text: text, until: time.Now().Add(6 * time.Second), action: label, run: act}
	for i := range g.toasts {
		if g.toasts[i].text == text { // the same thing again: keep one, refreshed
			g.toasts[i] = t
			return
		}
	}
	g.toasts = append(g.toasts, t)
	if len(g.toasts) > maxToasts {
		g.toasts = g.toasts[len(g.toasts)-maxToasts:]
	}
}

func (g *guiApp) selectSession(name string) {
	if name == "" {
		return
	}
	g.sideHost = hostOfName(name)
	g.mu.Lock()
	hold := ""
	if name == g.selected {
		hold = g.holdName
	}
	g.selected = name
	g.revealSel = true
	cloned := false
	for i := range g.sessions {
		if g.sessions[i].Name == name && g.sessions[i].Unread {
			if !cloned {
				g.sessions = slices.Clone(g.sessions)
				cloned = true
			}
			g.sessions[i].Unread = false
			hold = name // it stays where it was, so the list does not move under the pointer or the keys
			g.rowsVer.Add(1)
		}
	}
	if hold != g.holdName {
		g.holdName = hold
		g.rowsVer.Add(1)
	}
	g.mu.Unlock()
	rememberSelectedSessionAsync(name)
	go clearUnread(name)
}

func (g *guiApp) stepSession(step int) {
	var list []sessionInfo
	for _, r := range g.cachedRows() {
		if r.isSession() {
			list = append(list, r.s)
		}
	}
	if len(list) == 0 {
		return
	}
	i := slices.IndexFunc(list, func(s sessionInfo) bool { return s.Name == g.selected })
	if i < 0 {
		g.selectSession(list[0].Name)
		return
	}
	g.selectSession(list[(i+step+len(list))%len(list)].Name)
}

func (g *guiApp) toggleProject(cwd string) {
	if g.collapsed[cwd] {
		delete(g.collapsed, cwd)
	} else {
		g.collapsed[cwd] = true
	}
	g.rowCache.collapsedVer++
	g.settings.CollapsedProjects = g.settings.CollapsedProjects[:0]
	for folder := range g.collapsed {
		g.settings.CollapsedProjects = append(g.settings.CollapsedProjects, folder)
	}
	slices.Sort(g.settings.CollapsedProjects)
	saveSettings(g.settings)
}

// ensureShell starts a shell when the machine has no sessions at all, so the
// window opens on a terminal, as any terminal does. Once only: if it is
// stopped, the window stays empty with its starters.
func (g *guiApp) ensureShell() {
	g.mu.Lock()
	empty := g.listed && g.listErr == "" && len(g.sessions) == 0
	g.mu.Unlock()
	if !empty || g.emptyTried || g.remote.Load() {
		return
	}
	g.emptyTried = true
	dir := g.launchDir
	go func() {
		name, err := newShellSession("", g.sessionsOn(""), dir)
		g.onUI(func() {
			if err != nil {
				g.say("Start shell: %v", err)
				return
			}
			g.pending[name] = time.Now()
			g.selectSession(name)
			g.refreshAsync()
		})
	}()
}

// setFocus gives the keyboard to a pane and tells the programs (mode 1004).
func (g *guiApp) setFocus(f guiFocus) {
	old := g.focusedView()
	g.focus = f
	if nw := g.focusedView(); nw != old {
		g.mu.Lock()
		focused := g.windowFocused
		g.mu.Unlock()
		if focused {
			if old != nil {
				old.windowFocus(false)
			}
			if nw != nil {
				nw.windowFocus(true)
			}
		}
	}
}

func (g *guiApp) focusedView() *termView {
	if g.focus == focusFilter {
		return nil
	}
	if gp := g.focusedPane(); gp != nil {
		return gp.view
	}
	return nil
}

// onUI queues f to run on the UI goroutine at the start of the next frame.
func (g *guiApp) onUI(f func()) {
	g.uiMu.Lock()
	g.uiTasks = append(g.uiTasks, f)
	g.uiMu.Unlock()
	g.dirty.Store(true)
	g.wake()
}

func (g *guiApp) runUITasks() {
	g.uiMu.Lock()
	tasks := g.uiTasks
	g.uiTasks = nil
	g.uiMu.Unlock()
	for _, f := range tasks {
		f()
	}
}

func (g *guiApp) layout(gtx layout.Context) layout.Dimensions {
	g.runUITasks()
	g.flushProgramCopies(gtx)
	g.pollConnect()
	g.watchSSHLogin()
	if g.autoConnect != "" && g.dlg.kind == dlgNone {
		host := g.autoConnect
		g.autoConnect = ""
		g.openConnect()
		g.dlg.field.set(host)
		g.startConnect(host)
	}
	g.pruneGone()
	g.updateTitle()
	// Cleared before the terminals are read: output that arrives while this
	// frame is drawn sets it again and wakes the next one.
	g.dirty.Store(false)
	g.mu.Lock()
	req := g.openReq
	g.openReq = ""
	g.mu.Unlock()
	if req != "" {
		g.filter = ""
		g.selectSession(req)
	}
	g.ensureShell()
	size := gtx.Constraints.Max

	// Every press anywhere: where context menus open, and outside clicks close them.
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &g.pressTag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if pe, ok := ev.(pointer.Event); ok {
			g.lastPress = image.Pt(int(pe.Position.X), int(pe.Position.Y))
			if g.menu != nil && !g.lastPress.In(g.menu.rect.Add(g.menu.at)) {
				g.menu = nil // a press outside the menu closes it
			}
			if g.ctxMenu != nil && !g.lastPress.In(g.ctxMenu.rect.Add(g.ctxMenu.at)) {
				g.ctxMenu = nil
			}
		}
	}

	paint.Fill(gtx.Ops, g.th.Bg)
	g.handleKeys(gtx)
	// The sidebar slides away and back instead of jumping.
	target := float32(1)
	if g.hideSide {
		target = 0
	}
	now := time.Now()
	if !g.sideInit {
		g.sideInit, g.sideAnim = true, target
	} else if g.sideAnim != target {
		dt := min(now.Sub(g.sideAt), 32*time.Millisecond)
		step := float32(dt) / float32(140*time.Millisecond)
		if g.sideAnim < target {
			g.sideAnim = min(g.sideAnim+step, target)
		} else {
			g.sideAnim = max(g.sideAnim-step, target)
		}
		if g.sideAnim != target {
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	g.sideAt = now
	full, sideW := 0, 0
	if g.sideAnim > 0 {
		full = g.sidebarWidth(gtx, size.X)
		// Smooth ease-out curve so the slide doesn't feel abrupt.
		p := g.sideAnim
		eased := 1 - (1-p)*(1-p)*(1-p)
		sideW = int(float32(full)*eased + 0.5)
		func() {
			defer clip.Rect{Max: image.Pt(sideW, size.Y)}.Push(gtx.Ops).Pop()
			defer op.Offset(image.Pt(sideW-full, 0)).Push(gtx.Ops).Pop()
			sg := gtx
			sg.Constraints = layout.Exact(image.Pt(full, size.Y))
			g.layoutSidebar(sg)
		}()
		paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(sideW, 0), Max: image.Pt(sideW+max(1, gtx.Dp(1)), size.Y)}.Op())
		if g.sideAnim == 1 {
			g.edgeHandle(gtx, image.Rect(sideW-gtx.Dp(3), 0, sideW+gtx.Dp(4), size.Y), &g.sideTag, pointer.CursorColResize)
		}
	}
	x := 0
	if g.sideAnim > 0 {
		x = sideW + max(1, gtx.Dp(1))
	}
	func() {
		defer op.Offset(image.Pt(x, 0)).Push(gtx.Ops).Pop()
		mg := gtx
		mg.Constraints = layout.Exact(image.Pt(size.X-x, size.Y))
		g.layoutMain(mg)
	}()
	if g.dlg.kind != dlgNone {
		g.menu = nil // a dialog opened over it: nothing is to be picked from the menu
		g.ctxMenu = nil
	}
	if g.menu != nil {
		g.layoutMenu(gtx)
	}
	if g.ctxMenu != nil {
		g.layoutContextMenu(gtx)
	}
	g.layoutToasts(gtx, size)
	if g.dlg.kind != dlgNone {
		// A dialog fades in rather than cutting in.
		now := time.Now()
		if g.dlg.opened.IsZero() {
			g.dlg.opened = now
		}
		const fade = 110 * time.Millisecond
		t := min(float32(now.Sub(g.dlg.opened))/float32(fade), 1)
		stack := paint.PushOpacity(gtx.Ops, 0.15+0.85*t)
		g.layoutDialog(gtx)
		stack.Pop()
		if t < 1 {
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	g.handleDrags(gtx)
	// Watch presses without taking them from what is under the pointer.
	// Pass-through must be set before the area exists, or the area blocks.
	pt := pointer.PassOp{}.Push(gtx.Ops)
	st := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, &g.pressTag)
	st.Pop()
	pt.Pop()
	return layout.Dimensions{Size: size}
}

func (g *guiApp) setHideSide(hide bool) {
	if g.hideSide == hide {
		return
	}
	g.hideSide = hide
	g.sideAt = time.Now()
	if g.win != nil {
		g.win.Invalidate()
	}
}

func (g *guiApp) sidebarWidth(gtx layout.Context, total int) int {
	w := g.settings.GUISidebarWidth
	if w <= 0 {
		w = defaultSidebarDp
	}
	px := gtx.Dp(unit.Dp(w))
	return min(max(px, gtx.Dp(minSidebarDp)), total/2)
}

// edgeHandle is a draggable strip with a resize cursor.
func (g *guiApp) edgeHandle(gtx layout.Context, r image.Rectangle, tag *bool, cursor pointer.Cursor) {
	st := clip.Rect(r).Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	cursor.Add(gtx.Ops)
	st.Pop()
}

// handleDrags moves the sidebar edge. The dividers between panes are
// dragged in layoutNode.
func (g *guiApp) handleDrags(gtx layout.Context) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &g.sideTag, Kinds: pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel})
		if !ok {
			return
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		switch pe.Kind {
		case pointer.Press:
			g.dragging = 1
			if time.Since(g.lastEdge) < multiClick {
				g.settings.GUISidebarWidth = 0 // double click: back to the default width
				saveSettings(g.settings)
				g.dragging = 0
			}
			g.lastEdge = time.Now()
		case pointer.Drag:
			if g.dragging == 1 {
				g.settings.GUISidebarWidth = max(minSidebarDp, pe.Position.X/gtx.Metric.PxPerDp)
			}
			gtx.Execute(op.InvalidateCmd{})
		case pointer.Release, pointer.Cancel:
			if g.dragging != 0 {
				saveSettings(g.settings)
			}
			g.dragging = 0
		}
	}
}

// layoutMain draws the panes of the layout shown under a header with the
// selected session's actions.
func (g *guiApp) layoutMain(gtx layout.Context) {
	size := gtx.Constraints.Max
	paint.FillShape(gtx.Ops, g.th.TermBg, clip.Rect{Max: size}.Op())
	headerH := gtx.Dp(g.th.HeaderH)
	if _, ok := g.selectedInfo(); !ok {
		if _, starting := g.pending[g.selected]; !starting || g.selected == "" {
			if list := g.visible(); len(list) > 0 {
				g.selectSession(list[0].Name)
			}
		}
	}
	g.layoutHeader(gtx, size.X, headerH)
	body := image.Rect(0, headerH, size.X, size.Y)
	if _, ok := g.selectedInfo(); ok || g.pending[g.selected] != (time.Time{}) {
		g.layoutPanes(gtx, body)
		return
	}
	g.layoutPanes(gtx, image.Rectangle{}) // puts away what was attached
	pad := gtx.Dp(g.th.TermPad)
	mr := image.Rect(body.Min.X+pad, body.Min.Y+pad/2, body.Max.X-pad/2, body.Max.Y-pad/2)
	g.mu.Lock() // the poller writes these
	listed, listErr := g.listed, g.listErr
	g.mu.Unlock()
	none := listed && len(g.allSessions()) == 0
	msg := "No session selected"
	if none {
		msg = "No sessions"
	}
	if listErr != "" {
		msg = listErr
	}
	if listErr == "" && none {
		g.layoutEmptyMain(gtx, mr)
	} else {
		g.drawText(gtx, image.Pt(mr.Min.X+pad, mr.Min.Y+pad), g.th.UISize, font.Normal, g.th.TextDim, msg, mr.Dx()-2*pad)
	}
}

func (g *guiApp) drawView(gtx layout.Context, v *termView, r image.Rectangle, focused bool) {
	defer op.Offset(r.Min).Push(gtx.Ops).Pop()
	vg := gtx
	vg.Constraints = layout.Exact(r.Size())
	g.mu.Lock()
	windowFocused := g.windowFocused
	g.mu.Unlock()
	v.Layout(vg, focused && windowFocused && g.dlg.kind == dlgNone)
}

// layoutToasts stacks the messages up from the bottom centre of the window.
func (g *guiApp) layoutToasts(gtx layout.Context, size image.Point) {
	now := time.Now()
	g.toasts = slices.DeleteFunc(g.toasts, func(t toast) bool { return !now.Before(t.until) })
	if len(g.toasts) == 0 {
		return
	}
	next := g.toasts[0].until
	padX, h, gap := gtx.Dp(14), gtx.Dp(34), gtx.Dp(8)
	y := size.Y - gtx.Dp(18)
	var dismiss, act = -1, -1
	for i := len(g.toasts) - 1; i >= 0; i-- {
		t := g.toasts[i]
		next = minTime(next, t.until)
		gl, w, _ := g.shape(gtx, g.th.SmallSize, font.Normal, t.text, size.X*2/3)
		aw := 0
		if t.action != "" {
			_, aw, _ = g.shape(gtx, g.th.SmallSize, font.Medium, t.action, 1<<20)
			aw += gtx.Dp(32)
		}
		r := image.Rect(size.X/2-(w+aw)/2-padX, y-h, size.X/2+(w+aw)/2+padX, y)
		y -= h + gap
		rr := clip.UniformRRect(r, h/2)
		for k := 3; k >= 1; k-- { // a soft shadow
			sh := color.NRGBA{A: uint8(float32(10+5*(3-k)) * g.th.Shadow)}
			paint.FillShape(gtx.Ops, sh, clip.UniformRRect(r.Inset(-gtx.Dp(unit.Dp(k))).Add(image.Pt(0, gtx.Dp(unit.Dp(k)))), h/2+gtx.Dp(unit.Dp(k))).Op(gtx.Ops))
		}
		paint.FillShape(gtx.Ops, g.th.Surface, rr.Op(gtx.Ops))
		paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		id := fmt.Sprintf("toast-%d", i)
		c := g.clickable(id)
		if c.Clicked(gtx) {
			dismiss = i
		}
		clickArea(gtx, c, r, func(gtx layout.Context) {
			pointer.CursorPointer.Add(gtx.Ops)
		})
		if len(gl) > 0 {
			asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
			g.paintGlyphs(gtx, gl, image.Pt(r.Min.X+padX, r.Min.Y+h/2+(asc-desc)/2), g.th.Text)
		}
		if t.action != "" {
			bid := "toast-act-" + fmt.Sprint(i)
			g.toastActionButton(gtx, bid, t.action, image.Pt(r.Max.X-gtx.Dp(6), r.Min.Y+h/2))
			if g.clicked(gtx, bid) {
				act = i
			}
		}
	}
	gtx.Execute(op.InvalidateCmd{At: next})
	switch {
	case act >= 0:
		run := g.toasts[act].run
		g.toasts = slices.Delete(g.toasts, act, act+1)
		if run != nil {
			run()
		}
	case dismiss >= 0:
		g.toasts = slices.Delete(g.toasts, dismiss, dismiss+1)
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// guiOwnTitleBar is whether lam draws the window's title bar itself. GNOME
// and other Wayland desktops leave that to the application, and Gio's
// fallback bar does not belong in a designed window. macOS keeps its own.
var guiOwnTitleBar = runtime.GOOS == "linux"

// layoutHeader is the title bar over the panes: the session, its state and
// its actions, and the window controls. The empty part drags the window.
func (g *guiApp) layoutHeader(gtx layout.Context, width, h int) {
	pad := gtx.Dp(g.th.TermPad)
	cy := h / 2
	moveArea(gtx, image.Rect(0, 0, width, h))
	paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(0, h-max(1, gtx.Dp(1))), Max: image.Pt(width, h)}.Op())
	if g.hideSide {
		// With the sidebar away, the button that brings it back is at the left,
		// after the window's own buttons on macOS.
		b := gtx.Dp(30)
		x0 := gtx.Dp(8)
		if guiMac {
			x0 = gtx.Dp(macButtonsW)
		}
		r := image.Rect(x0, cy-b/2, x0+b, cy+b/2)
		if g.ghostButton(gtx, "side-show", r, "Show sidebar  "+g.sideToggleKey(), false, icon(icSidebar)) {
			g.setHideSide(false)
			gtx.Execute(op.InvalidateCmd{})
		}
		pad = r.Max.X + gtx.Dp(8)
	}

	x := width - gtx.Dp(8)
	b := gtx.Dp(30)
	btn := func(id, tip string, hover color.NRGBA, icon func(layout.Context, image.Point, color.NRGBA)) bool {
		r := image.Rect(x-b, cy-b/2, x, cy-b/2+b)
		x -= b + gtx.Dp(2)
		return g.ghostButtonTinted(gtx, id, r, tip, false, hover, icon)
	}
	if guiOwnTitleBar {
		if btn("win-close", "", g.th.Danger, iconSmall(icX)) {
			g.win.Perform(system.ActionClose)
		}
		maximized := g.maximized
		if btn("win-max", "", color.NRGBA{}, iconSmall(map[bool]iconID{false: icMaximize, true: icRestore}[maximized])) {
			if maximized {
				g.win.Perform(system.ActionUnmaximize)
			} else {
				g.win.Perform(system.ActionMaximize)
			}
		}
		if btn("win-min", "", color.NRGBA{}, iconSmall(icMinimize)) {
			g.win.Perform(system.ActionMinimize)
		}
		x -= gtx.Dp(6)
		paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(x, cy-gtx.Dp(9)), Max: image.Pt(x+max(1, gtx.Dp(1)), cy+gtx.Dp(9))}.Op())
		x -= gtx.Dp(8)
	}

	mod := "Ctrl+Shift+"
	if guiMac {
		mod = "⌘"
	}
	s, ok := g.selectedInfo()
	if !ok {
		return
	}
	if btn("stop", "Close pane  "+mod+"W", color.NRGBA{}, icon(icClosePane)) {
		g.closePane(s)
	}
	if root := g.currentLayout(); root != nil && !root.leaf() {
		if btn("zoom", "Zoom  "+mod+"Z", color.NRGBA{}, icon(map[bool]iconID{false: icZoomIn, true: icZoomOut}[g.zoomed])) {
			g.zoomed = !g.zoomed
		}
	}
	if btn("rename", "Rename  "+mod+"R", color.NRGBA{}, icon(icPencil)) {
		g.openRename(s)
	}
	splitDownKey := mod + "T"
	if guiMac {
		splitDownKey = "⌘⇧D"
	}
	if btn("split-down", "Split down  "+splitDownKey, color.NRGBA{}, icon(icSplitDown)) {
		g.splitPane(splitDown)
	}
	if btn("split-right", "Split right  "+mod+"D", color.NRGBA{}, icon(icSplitRight)) {
		g.splitPane(splitRight)
	}

	// The session's name, as herdr names its tab; its state is in the sidebar.
	g.drawTextMid(gtx, image.Pt(pad, cy), g.th.UISize, font.SemiBold, g.th.Text, displayName(s), x-pad-gtx.Dp(20))
}

// button draws a pill button with its right (alignRight) or left edge at
// pt.X, centred on pt.Y, and returns its width.
func (g *guiApp) button(gtx layout.Context, id, label string, pt image.Point, alignRight, danger bool) int {
	return g.buttonStyled(gtx, id, label, pt, alignRight, danger, false)
}

func (g *guiApp) buttonStyled(gtx layout.Context, id, label string, pt image.Point, alignRight, danger, primary bool) int {
	gl, tw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, label, 1<<20)
	padX, h := gtx.Dp(14), gtx.Dp(32)
	w := tw + 2*padX
	x0 := pt.X
	if alignRight {
		x0 = pt.X - w
	}
	r := image.Rect(x0, pt.Y-h/2, x0+w, pt.Y-h/2+h)
	c := g.clickable(id)
	// Layout consumes the click events, so they are read first.
	if c.Clicked(gtx) {
		g.hits[id] = true
	}
	// Primary buttons are filled (red when they destroy something);
	// secondary ones are outlined.
	hov := c.Hovered()
	bg, fg, border := color.NRGBA{}, g.th.TextDim, g.th.Border
	switch {
	case primary && danger:
		bg, fg, border = g.th.Danger, g.th.AccentText, color.NRGBA{}
		if hov {
			bg = mix(g.th.Danger, g.th.AccentText, 0.15)
		}
	case primary:
		bg, fg, border = g.th.Accent, g.th.AccentText, color.NRGBA{}
		if hov {
			bg = mix(g.th.Accent, g.th.Text, 0.2)
		}
	case danger:
		fg, border = g.th.Danger, g.th.Danger
		if hov {
			bg, fg = g.th.Danger, g.th.AccentText
		}
	case hov:
		bg, fg = g.th.Hover, g.th.Text
	}
	clickArea(gtx, c, r, func(gtx layout.Context) {
		rr := clip.UniformRRect(image.Rectangle{Max: r.Size()}, gtx.Dp(g.th.ItemRadius))
		if bg.A > 0 {
			paint.FillShape(gtx.Ops, bg, rr.Op(gtx.Ops))
		}
		if border.A > 0 {
			paint.FillShape(gtx.Ops, border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		}
		pointer.CursorPointer.Add(gtx.Ops)
	})
	if len(gl) > 0 {
		asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
		g.paintGlyphs(gtx, gl, image.Pt(r.Min.X+padX, pt.Y+(asc-desc)/2), fg)
	}
	return w
}

// toastActionButton draws a compact 24dp pill button inside a 34dp pill toast.
func (g *guiApp) toastActionButton(gtx layout.Context, id, label string, pt image.Point) int {
	gl, tw, _ := g.shape(gtx, g.th.SmallSize, font.Medium, label, 1<<20)
	padX, h := gtx.Dp(10), gtx.Dp(24)
	w := tw + 2*padX
	r := image.Rect(pt.X-w, pt.Y-h/2, pt.X, pt.Y-h/2+h)
	c := g.clickable(id)
	if c.Clicked(gtx) {
		g.hits[id] = true
	}
	bg, fg := color.NRGBA{}, g.th.TextDim
	if c.Hovered() {
		bg, fg = g.th.Hover, g.th.Text
	}
	clickArea(gtx, c, r, func(gtx layout.Context) {
		rr := clip.UniformRRect(image.Rectangle{Max: r.Size()}, h/2)
		if bg.A > 0 {
			paint.FillShape(gtx.Ops, bg, rr.Op(gtx.Ops))
		}
		paint.FillShape(gtx.Ops, g.th.Border, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(max(1, gtx.Dp(1)))}.Op())
		pointer.CursorPointer.Add(gtx.Ops)
	})
	if len(gl) > 0 {
		asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
		g.paintGlyphs(gtx, gl, image.Pt(r.Min.X+padX, pt.Y+(asc-desc)/2), fg)
	}
	return w
}

func (g *guiApp) clickable(id string) *widget.Clickable {
	c := g.buttons[id]
	if c == nil {
		if len(g.buttons) > 2048 { // ids of closed tabs and gone rows pile up; clickables hold no state worth keeping
			clear(g.buttons)
		}
		c = new(widget.Clickable)
		g.buttons[id] = c
	}
	return c
}

// clicked reports whether the button drawn as id was clicked.
func (g *guiApp) clicked(gtx layout.Context, id string) bool {
	hit := g.hits[id]
	delete(g.hits, id)
	return hit
}

// handleKeys routes the keyboard: an open dialog or the filter field first,
// then lam's own shortcuts, then the pane clicked last.
func (g *guiApp) handleKeys(gtx layout.Context) {
	tag := &g.keyTag
	area := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	key.InputHintOp{Tag: tag, Hint: key.HintText}.Add(gtx.Ops)
	area.Pop()
	gtx.Execute(key.FocusCmd{Tag: tag})

	if g.keyFilters == nil {
		mods := key.ModCtrl | key.ModAlt | key.ModShift | key.ModSuper | key.ModCommand
		g.keyFilters = []event.Filter{
			transfer.TargetFilter{Target: tag, Type: "application/text"}, // pasted into a dialog or the filter
			key.FocusFilter{Target: tag},                                 // typed text arrives as EditEvents through this
			key.Filter{Focus: tag, Optional: mods},
			key.Filter{Focus: tag, Name: key.NameTab, Optional: mods},
		}
	}
	for {
		ev, ok := gtx.Event(g.keyFilters...)
		if !ok {
			return
		}
		switch ev := ev.(type) {
		case transfer.DataEvent:
			r := ev.Open()
			data, _ := io.ReadAll(io.LimitReader(r, 1<<20))
			r.Close()
			text := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(string(data))
			switch {
			case g.dlg.kind != dlgNone:
				g.dialogText(text)
			case g.focus == focusFilter:
				g.filterInsert(text)
			}
		case key.Event:
			g.lastMods = ev.Modifiers
			g.skipEdits = false
			if ev.State != key.Press {
				continue
			}
			ctrlAltSuper := ev.Modifiers&keyMods() != 0
			pasteKey := ev.Name == "V" && ev.Modifiers&(key.ModCtrl|key.ModCommand) != 0
			dialogBefore := g.dlg.kind
			switch {
			case pasteKey && (g.dlg.kind != dlgNone || g.focus == focusFilter):
				gtx.Execute(clipboard.ReadCmd{Tag: tag})
			case g.dlg.kind != dlgNone:
				g.dialogKey(gtx, ev)
			case g.menu != nil && ev.Name == key.NameEscape:
				g.menu = nil
			case g.ctxMenu != nil && ev.Name == key.NameEscape:
				g.ctxMenu = nil
			case g.shortcut(gtx, ev):
			case g.focus == focusFilter:
				g.filterKey(ev)
			case guiMac && ev.Modifiers.Contain(key.ModCommand):
				// Cmd combinations are the application's, never the program's.
			case printable(ev.Name) && !ctrlAltSuper:
				// The character arrives as an EditEvent.
			default:
				if v := g.focusedView(); v != nil {
					v.key(ev.Name, ev.Modifiers)
				}
			}
			// The character of the key that closed a dialog is not for the program.
			g.skipEdits = dialogBefore != dlgNone && g.dlg.kind == dlgNone
		case key.EditEvent:
			if g.skipEdits {
				continue
			}
			if g.lastMods&(keyMods()|key.ModCommand) != 0 {
				continue // already sent as a key
			}
			switch {
			case g.dlg.kind != dlgNone:
				g.dialogText(ev.Text)
			case g.focus == focusFilter:
				g.filterInsert(ev.Text)
			default:
				if v := g.focusedView(); v != nil {
					v.text(ev.Text)
				}
			}
		}
	}
}

// guiMac is whether lam runs as a Mac application: its shortcuts use Cmd,
// and Option types characters (é, ™) as in Terminal.app, unless
// LAM_MAC_OPTION_AS_ALT=1 makes it the terminal's Alt (Meta) key.
var guiMac = runtime.GOOS == "darwin"

var macOptionAsAlt = os.Getenv("LAM_MAC_OPTION_AS_ALT") == "1"

// keyMods are the modifiers that make a key press something other than
// typing: those keys go to the program as key presses, not as text.
func keyMods() key.Modifiers {
	if guiMac && !macOptionAsAlt {
		return key.ModCtrl | key.ModSuper
	}
	return key.ModCtrl | key.ModAlt | key.ModSuper
}

// printable reports whether a key types a character, which then arrives as
// an EditEvent. Gio names the other keys with symbols (⏎, ←, ⌫) or words.
func printable(n key.Name) bool {
	switch n {
	case key.NameSpace:
		return true
	case key.NameLeftArrow, key.NameRightArrow, key.NameUpArrow, key.NameDownArrow,
		key.NameReturn, key.NameEnter, key.NameEscape, key.NameHome, key.NameEnd,
		key.NameDeleteBackward, key.NameDeleteForward, key.NamePageUp, key.NamePageDown,
		key.NameCommand:
		return false
	}
	r := []rune(string(n))
	return len(r) == 1 && r[0] >= ' '
}

// shortcut handles lam's own keys and reports whether it took the event.
// They need Ctrl+Shift (or Shift with the page keys), which terminals leave
// unused, so nothing a program understands is taken from it.
func (g *guiApp) shortcut(gtx layout.Context, ev key.Event) bool {
	m := ev.Modifiers
	ctrl, shift := m.Contain(key.ModCtrl), m.Contain(key.ModShift)
	// cs is the modifier of lam's own shortcuts: Ctrl+Shift, or Cmd on a Mac,
	// where Cmd never reaches a terminal program anyway. zm is the zoom key's.
	cs, zm := ctrl && shift, ctrl && shift // Ctrl+- alone is the shell's undo
	if guiMac {
		cs, zm = m.Contain(key.ModCommand), m.Contain(key.ModCommand)
		ctrl = false // Ctrl+PgUp/PgDn stay the program's
	}
	v := g.focusedView()
	zoom := func(delta float32) {
		if delta == 0 {
			g.settings.GUIFontSize = 0 // back to the default size
		} else {
			g.settings.GUIFontSize = min(max(g.fontSize()+delta, minGUIFontSize), maxGUIFontSize)
		}
		saveSettings(g.settings)
	}
	switch {
	case cs && ev.Name == "C":
		if v != nil {
			v.copySelection(gtx)
		}
	case cs && ev.Name == "V":
		if v != nil {
			v.paste(gtx)
		}
	case cs && ev.Name == "T", guiMac && cs && shift && ev.Name == "D":
		g.splitPane(splitDown)
	case cs && ev.Name == "D":
		g.splitPane(splitRight)
	case cs && ev.Name == "Z":
		g.zoomed = !g.zoomed
	case ctrl && m.Contain(key.ModAlt) && !shift || guiMac && cs && m.Contain(key.ModAlt):
		switch ev.Name {
		case key.NameLeftArrow:
			g.moveFocus(-1, 0)
		case key.NameRightArrow:
			g.moveFocus(1, 0)
		case key.NameUpArrow:
			g.moveFocus(0, -1)
		case key.NameDownArrow:
			g.moveFocus(0, 1)
		default:
			return false
		}
	case cs && ev.Name == "N":
		g.openNewSession()
	case cs && ev.Name == "O":
		g.openConnect()
	case cs && ev.Name == "F":
		g.focus = focusFilter
		g.setHideSide(false)
	case cs && ev.Name == "R":
		if s, ok := g.selectedInfo(); ok {
			g.openRename(s)
		}
	case cs && ev.Name == "W":
		if s, ok := g.selectedInfo(); ok {
			g.openStop(s)
		}
	case guiMac && cs && !shift && ev.Name == "Q":
		g.win.Perform(system.ActionClose) // quit; the sessions keep running
	case cs && ev.Name == "Q":
		g.openQuitAll()
	case cs && ev.Name == ",":
		g.dlg = dialog{kind: dlgSettings}
	case cs && ev.Name == "K", cs && ev.Name == "P" && (shift || !guiMac):
		g.openPalette()
	case cs && ev.Name == "B", ev.Name == key.NameF2 && m == 0:
		g.setHideSide(!g.hideSide)
	case cs && ev.Name == "/", ev.Name == key.NameF1 && m == 0:
		g.dlg = dialog{kind: dlgHelp}
	case cs && ev.Name == key.NameUpArrow, ctrl && !shift && ev.Name == key.NamePageUp, guiMac && cs && (ev.Name == "[" || ev.Name == "{"):
		g.stepSession(-1)
	case cs && ev.Name == key.NameDownArrow, ctrl && !shift && ev.Name == key.NamePageDown, guiMac && cs && (ev.Name == "]" || ev.Name == "}"):
		g.stepSession(1)
	case shift && !cs && ev.Name == key.NamePageUp && v != nil:
		v.scrollPage(-1)
	case shift && !cs && ev.Name == key.NamePageDown && v != nil:
		v.scrollPage(1)
	case shift && !cs && ev.Name == key.NameHome && v != nil:
		v.scrollToTop()
	case shift && !cs && ev.Name == key.NameEnd && v != nil:
		v.scrollToBottom()
	case zm && (ev.Name == "=" || ev.Name == "+"):
		zoom(1)
	case zm && ev.Name == "-":
		zoom(-1)
	case zm && ev.Name == "0":
		zoom(0)
	default:
		return false
	}
	gtx.Execute(op.InvalidateCmd{})
	return true
}

func (g *guiApp) filterKey(ev key.Event) {
	switch ev.Name {
	case key.NameEscape:
		g.filter, g.focus = "", focusMain
	case key.NameReturn, key.NameEnter:
		if list := g.visible(); len(list) > 0 && !slices.ContainsFunc(list, func(s sessionInfo) bool { return s.Name == g.selected }) {
			g.selectSession(list[0].Name)
		}
		g.focus = focusMain
	case key.NameDownArrow:
		g.stepSession(1)
	case key.NameUpArrow:
		g.stepSession(-1)
	default:
		g.filterEd.sync(g.filter)
		if g.filterEd.key(ev) {
			g.filter = g.filterEd.String()
		}
	}
}

// filterInsert types text into the search field at its caret.
func (g *guiApp) filterInsert(text string) {
	g.filterEd.sync(g.filter)
	g.filterEd.insert(text)
	g.filter = g.filterEd.String()
}

// guiRow is one line of the session list, as herdr's window lists its
// spaces: the "Spaces" label, a machine, the label over one state (grouped
// by state), or a session.
type guiRow struct {
	section   bool         // the "Spaces" label over the list
	machine   bool         // a machine: this computer, the host connected, or one connected to before
	connected bool         // a machine whose sessions are listed
	stateHead bool         // the label over the sessions in one state, when grouped by state
	state     sessionPhase // a state label's state
	host      string       // the machine
	first     bool         // a state label first under its machine: no air above it
	label     string
	folded    bool
	s         sessionInfo
}

// rowCache remembers the built sidebar rows until something they depend on
// changes, so an idle frame does not rebuild them.
type rowCache struct {
	rows         []guiRow
	first        *sessionInfo
	n            int
	filter       string
	selected     string
	hostLabel    string
	remoteHost   string
	tabHost      string
	guiGroup     string
	ver          uint64
	collapsedVer int
	seenCollapse int
	valid        bool
}

// cachedRows is sidebarRows(visible()), rebuilt only when its inputs change.
func (g *guiApp) cachedRows() []guiRow {
	all := g.allSessions()
	c := &g.rowCache
	var first *sessionInfo
	if len(all) > 0 {
		first = &all[0]
	}
	_, rhost := g.mb.Remote()
	hostLabel, tabHost, guiGroup, ver := g.hostLabel(), g.tabHost(), g.settings.GUIGroup, g.rowsVer.Load()
	if c.valid && c.first == first && c.n == len(all) && c.filter == g.filter && c.selected == g.selected &&
		c.hostLabel == hostLabel && c.remoteHost == rhost && c.tabHost == tabHost && c.guiGroup == guiGroup &&
		c.ver == ver && c.seenCollapse == c.collapsedVer {
		return c.rows
	}
	c.rows = g.sidebarRowsInto(c.rows[:0], filteredSessions(all, g.filter))
	c.first, c.n, c.filter, c.selected = first, len(all), g.filter, g.selected
	c.hostLabel, c.remoteHost, c.tabHost, c.guiGroup = hostLabel, rhost, tabHost, guiGroup
	c.ver, c.valid = ver, true
	c.seenCollapse = c.collapsedVer
	return c.rows
}

// tabHost is the machine of the session last selected: "" for this one. A
// new session opens there. A host that is no longer connected falls back to
// this machine.
func (g *guiApp) tabHost() string {
	if g.sideHost != "" {
		if r, h := g.mb.Remote(); r != nil && h == g.sideHost {
			return h
		}
	}
	return ""
}

// isSession is whether the row is a session, not a heading.
func (r guiRow) isSession() bool { return !r.stateHead && !r.machine && !r.section }

// groupByState is whether the sidebar lists the sessions by state rather
// than by project.
func (g *guiApp) groupByState() bool { return g.settings.GUIGroup == "state" }

// setGroupByState switches the sidebar's grouping and remembers it.
func (g *guiApp) setGroupByState(on bool) {
	g.settings.GUIGroup = map[bool]string{true: "state"}[on]
	saveSettings(g.settings)
	g.rowsVer.Add(1)
}

// sidebarRows lists the sessions as herdr's window lists its spaces: under
// "Spaces", each machine (this computer, the host connected, then hosts
// connected to before) with its sessions under it, by folder or by state.
func (g *guiApp) sidebarRows(list []sessionInfo) []guiRow {
	return g.sidebarRowsInto(nil, list)
}

func (g *guiApp) sidebarRowsInto(dst []guiRow, list []sessionInfo) []guiRow {
	_, remote := g.mb.Remote()
	var hostBuf [8]string
	hosts := hostBuf[:0]
	hosts = append(hosts, "")
	if remote != "" {
		hosts = append(hosts, remote)
	}
	for _, h := range g.settings.GUIHosts {
		if h != remote {
			hosts = append(hosts, h)
		}
	}
	want := 1 + len(hosts) + len(list) + len(sessionPhaseNames)
	rows := dst[:0]
	if cap(rows) < want {
		rows = make([]guiRow, 0, want)
	}
	rows = append(rows, guiRow{section: true, label: "Spaces"})
	groupByState := g.groupByState()
	for _, host := range hosts {
		connected := host == "" || host == remote
		label := host
		if host == "" {
			label = "This computer"
		}
		folded := g.collapsed[machineKey(host)]
		rows = append(rows, guiRow{machine: true, host: host, label: label, folded: folded, connected: connected})
		if !connected || folded {
			continue
		}
		if groupByState {
			rows = g.appendStateRows(rows, list, host)
			continue
		}
		for i := range list {
			if list[i].Host == host {
				rows = append(rows, guiRow{s: list[i]})
			}
		}
	}
	return rows
}

// machineKey is a machine's entry in the folded set, apart from any folder.
func machineKey(host string) string { return "\x01machine\x00" + host }

// appendStateRows appends the sessions for host under their state, the most
// pressing first, and the ones that changed last first within each.
func (g *guiApp) appendStateRows(rows []guiRow, list []sessionInfo, host string) []guiRow {
	var buckets [len(sessionPhaseNames)][]int
	g.mu.Lock()
	hold := g.holdName
	for i := range list {
		if list[i].Host != host {
			continue
		}
		st := list[i].Phase()
		if list[i].Name == hold && st == stateIdle {
			st = stateUnread // read by selecting it: it stays until another is selected, or it works again
		}
		buckets[st] = append(buckets[st], i)
	}
	for _, b := range buckets {
		slices.SortStableFunc(b, func(x, y int) int { return g.statusSince[list[y].Name].Compare(g.statusSince[list[x].Name]) })
	}
	g.mu.Unlock()
	first := true
	for i, b := range buckets {
		if len(b) == 0 {
			continue
		}
		st := sessionPhase(i)
		rows = append(rows, guiRow{stateHead: true, state: st, label: st.Label(), first: first})
		first = false
		for _, idx := range b {
			rows = append(rows, guiRow{s: list[idx]})
		}
	}
	return rows
}

var uiTypeface = font.Typeface("UI")

func (g *guiApp) params(size unit.Sp, weight font.Weight, maxW int, gtx layout.Context) text.Parameters {
	return text.Parameters{
		Font:     font.Font{Typeface: uiTypeface, Weight: weight},
		PxPerEm:  fixed.I(gtx.Sp(size)),
		MaxLines: 1,
		MaxWidth: max(1, maxW),
	}
}

// shape lays out one line and returns its glyphs, width and ascent.
//
// Results are cached by text, size, weight and width; callers must not modify
// the returned glyphs.
func (g *guiApp) shape(gtx layout.Context, size unit.Sp, weight font.Weight, s string, maxW int) ([]text.Glyph, int, int) {
	p := g.params(size, weight, maxW, gtx)
	key := shapeKey{s: s, px: p.PxPerEm, weight: weight, maxW: p.MaxWidth}
	if l, ok := g.shapes[key]; ok {
		return l.gl, l.width, l.asc
	}
	if l, ok := g.shapesOld[key]; ok { // used since the last turnover: keep it
		g.shapes[key] = l
		return l.gl, l.width, l.asc
	}
	g.shaper.LayoutString(p, s)
	var gl []text.Glyph
	width, asc := 0, 0
	for gg, ok := g.shaper.NextGlyph(); ok; gg, ok = g.shaper.NextGlyph() {
		gl = append(gl, gg)
		width = max(width, (gg.X + gg.Advance).Ceil())
		asc = gg.Ascent.Ceil()
	}
	if g.shapes == nil || len(g.shapes) >= 2048 { // two generations: what is in use survives a turnover
		g.shapesOld, g.shapes = g.shapes, map[shapeKey]shapedLine{}
	}
	g.shapes[key] = shapedLine{gl, width, asc}
	return gl, width, asc
}

type shapeKey struct {
	s      string
	px     fixed.Int26_6
	weight font.Weight
	maxW   int
}

type shapedLine struct {
	gl         []text.Glyph
	width, asc int
}

func (g *guiApp) paintGlyphs(gtx layout.Context, gl []text.Glyph, at image.Point, c color.NRGBA) {
	if len(gl) == 0 {
		return
	}
	off := op.Offset(at).Push(gtx.Ops)
	cl := clip.Outline{Path: g.shaper.Shape(gl)}.Op().Push(gtx.Ops)
	paint.ColorOp{Color: c}.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
	cl.Pop()
	off.Pop()
}

// drawText draws one line with its top at pt and returns its width.
func (g *guiApp) drawText(gtx layout.Context, pt image.Point, size unit.Sp, weight font.Weight, c color.NRGBA, s string, maxW int) int {
	gl, w, asc := g.shape(gtx, size, weight, s, maxW)
	g.paintGlyphs(gtx, gl, image.Pt(pt.X, pt.Y+asc), c)
	return w
}

// drawTextMid draws one line vertically centred on pt.Y.
func (g *guiApp) drawTextMid(gtx layout.Context, pt image.Point, size unit.Sp, weight font.Weight, c color.NRGBA, s string, maxW int) int {
	gl, w, _ := g.shape(gtx, size, weight, s, maxW)
	if len(gl) == 0 {
		return 0
	}
	asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
	g.paintGlyphs(gtx, gl, image.Pt(pt.X, pt.Y+(asc-desc)/2), c)
	return w
}

// drawTextRightMid draws one line ending at pt.X, centred on pt.Y, and
// returns its width.
func (g *guiApp) drawTextRightMid(gtx layout.Context, pt image.Point, size unit.Sp, c color.NRGBA, s string) int {
	gl, w, _ := g.shape(gtx, size, font.Medium, s, 1<<20)
	if len(gl) == 0 {
		return 0
	}
	asc, desc := gl[0].Ascent.Ceil(), gl[0].Descent.Ceil()
	g.paintGlyphs(gtx, gl, image.Pt(pt.X-w, pt.Y+(asc-desc)/2), c)
	return w
}

// newUIShaper shapes interface text in the desktop's sans serif, with Go's
// fonts behind it for anything it lacks.
func newUIShaper() *text.Shaper {
	var faces []font.FontFace
	for _, data := range uiFontFiles() {
		if face, err := giofont.Parse(data); err == nil {
			f := face.Font()
			f.Typeface = uiTypeface
			faces = append(faces, font.FontFace{Font: f, Face: face})
		}
	}
	for _, ff := range gofont.Collection() {
		if len(faces) == 0 {
			ff.Font.Typeface = uiTypeface
		}
		faces = append(faces, ff)
	}
	return text.NewShaper(text.NoSystemFonts(), text.WithCollection(faces))
}

// pruneGone drops per-session UI state for sessions that no longer exist,
// including terminals whose session was stopped from outside this window.
// It does nothing until the first listing, or while the last one failed, so a
// dropped link does not tear anything down.
func (g *guiApp) pruneGone() {
	g.mu.Lock()
	list, ok := g.sessions, g.listed && g.listErr == ""
	g.mu.Unlock()
	if !ok {
		return
	}
	var first *sessionInfo
	if len(list) > 0 {
		first = &list[0]
	}
	if ver := g.rowsVer.Load(); g.pruned.ver == ver && g.pruned.n == len(list) && g.pruned.first == first {
		return // the list is the one already pruned against
	} else {
		g.pruned.ver, g.pruned.n, g.pruned.first = ver, len(list), first
	}
	live := make(map[string]bool, len(list))
	machines := map[string]bool{machineKey(""): true}
	if _, remote := g.mb.Remote(); remote != "" {
		machines[machineKey(remote)] = true
	}
	for _, h := range g.settings.GUIHosts {
		machines[machineKey(h)] = true
	}
	for _, s := range list {
		live[s.Name] = true
		machines[machineKey(s.Host)] = true
	}
	for n := range g.rowClicks {
		if !live[n] {
			delete(g.rowClicks, n)
			delete(g.rowTags, n)
		}
	}
	for k := range g.headers {
		if !machines[k] {
			delete(g.headers, k)
		}
	}
	for n := range g.attachFail {
		if !live[n] {
			delete(g.attachFail, n)
		}
	}
	g.pruneLayouts(live)
	for n := range g.panes {
		if _, starting := g.pending[n]; !live[n] && !starting && hostOfName(n) == "" {
			g.dropPane(n) // a session of this machine that ended: nothing to go back to
		}
	}
}

// sourceFor is where folders are browsed for the machine a session is on.
func (g *guiApp) sourceFor(host string) sessionDirectorySource {
	if host != "" {
		if r, h := g.mb.Remote(); r != nil && h == host {
			if src, ok := r.(sessionDirectorySource); ok {
				return src
			}
		}
	}
	return g.pathSource
}

func hostOrNative(host string) string {
	if host == "" {
		return "native"
	}
	return "ssh:" + host
}

// flushProgramCopies writes what programs copied with OSC 52 to the clipboard.
func (g *guiApp) flushProgramCopies(gtx layout.Context) {
	if !g.copyHooked {
		g.copyHooked = true
		hook := func(text string) {
			g.copyMu.Lock()
			g.copyQueue = append(g.copyQueue, text)
			g.copyMu.Unlock()
			g.wake()
		}
		programCopyHook.Store(&hook)
	}
	g.copyMu.Lock()
	queue := g.copyQueue
	g.copyQueue = nil
	g.copyMu.Unlock()
	for _, text := range queue {
		gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(text))})
		gtx.Execute(op.InvalidateCmd{}) // see copySelection
	}
}

// clickAt lays c out over r, with draw painting inside it in r's own
// coordinates, and leaves r's offset pushed for whatever is drawn on top.
func clickAt(gtx layout.Context, c *widget.Clickable, r image.Rectangle, draw func(gtx layout.Context)) op.TransformStack {
	st := op.Offset(r.Min).Push(gtx.Ops)
	gtx.Constraints = layout.Exact(r.Size())
	c.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		draw(gtx)
		return layout.Dimensions{Size: gtx.Constraints.Max}
	})
	return st
}

// clickArea is clickAt for a row with nothing drawn over it afterwards.
func clickArea(gtx layout.Context, c *widget.Clickable, r image.Rectangle, draw func(gtx layout.Context)) {
	clickAt(gtx, c, r, draw).Pop()
}
