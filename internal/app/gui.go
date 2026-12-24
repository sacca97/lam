//go:build gui

package app

import (
	"cmp"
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
	"gioui.org/f32"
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
	defaultGUIFontSize = 13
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
	focusFiles // the file drawer's filter
)

type guiApp struct {
	watch        *sessionWatch // this machine's server, telling when its sessions change
	copyMu       sync.Mutex
	copySelected *string         // the selection on its way to wl-copy, to confirm
	copyFailed   *string         // the last text wl-copy could not copy, for the toolkit
	wlCopy       clipboardWriter // copies with wl-copy, when wlPaste
	copyText     *string         // the last text a program copied with OSC 52, for the next frame
	copyHooked   bool
	drawers      map[sessionRef]*fileDrawer // the file drawers, one a session
	filesEdge    bool                       // the tag of the drawer's edge
	servers      map[string]*lspServer      // the language servers running
	serverFails  map[string]int
	preview      *previewPane // the file shown over a session's panes, nil for none
	docFonts     docFonts     // the text of files
	th           guiTheme
	win          *app.Window // set before the application starts its workers
	dirty        *dirtyFlag
	shaper       *text.Shaper
	contrast     contrastCache
	shapes       [2]map[shapeKey]shapedLine // this generation and the last: see shape
	rowBuf       rowBuffers                 // reused by sidebarRows every frame
	fb           *fallbackFonts
	settings     uiSettings
	launchDir    string
	localHost    string                     // cached name of this machine
	autoConnect  string                     // a host to connect to once the window is up (lam ssh HOST)
	link         atomic.Pointer[remoteLink] // the host connected, nil when none
	upd          guiUpdate                  // the newer release, if any, and the install
	refreshMu    sync.Mutex                 // orders refresh commits and host switches
	refreshSeq   uint64
	appliedSeq   uint64
	lastRemote   []sessionInfo // the connected host's last successful listing
	// remoteListErr is why the connected host's sessions could not be
	// listed the last time, while its link is up: they would only be missing.
	remoteListErr string

	// Shared with the list refresher and notification callbacks.
	mu       sync.Mutex
	sessions []sessionInfo
	listed   bool // the list was read at least once
	// restorable are the sessions that ended and can be restored, on the
	// machines in restorableOn ("" is this one); a split keeps them.
	restorable    map[sessionRef]bool
	restorableOn  map[string]bool
	listErr       string
	windowFocused bool
	mute          bool
	nativeWindow                           // the platform's window handle, to style its title bar
	statusSince   map[sessionRef]time.Time // when each session's status last changed
	lastStatus    map[sessionRef]string
	seenStatus    map[sessionRef]bool
	staleServers  map[string]struct{} // machines whose server must be restarted, offered once ("" is this one)

	// Everything below belongs to the UI goroutine.
	openReq     sessionRef
	login       *sshLogin    // a pane where ssh asks to log in
	gen         atomic.Int64 // counts backend switches
	selected    sessionRef
	filter      string
	filterCache sessionFilter
	title       string // the window title now set
	titleName   string // and the session and unread count it was made from
	titleUnread int
	liveBuf     map[sessionRef]bool // pruneGone's, reused
	toasts      []toast
	filterEd    textField       // the search field's editor; filter is its text
	foldedHosts map[string]bool // machines folded in the sidebar
	focus       guiFocus

	layouts paneLayouts // the split layouts, kept by each machine (layouts_store.go)
	sync    layoutSync  // what each machine was last told or said of them
	wlPaste bool        // paste with wl-paste: see systemPaste
	// splits says some session is in a split: a refresh then also reads which
	// sessions that ended can be restored, as a split keeps those.
	splits         atomic.Bool
	layoutRevision uint64
	dividers       map[*paneSplit]*divider  // the splits' dividers under the pointer
	paneDrag       paneDragState            // in-progress split pane drag-to-move
	panes          map[sessionRef]paneState // the sessions started or attached for drawing
	zoomed         bool                     // the selected pane fills the main area
	probe          *termView                // measures the grid of a pane not attached yet
	termFont       *termFont                // shared terminal font across panes
	termFontPx     float64
	emptyTried     bool // a shell was started for an empty machine

	overlay overlay // the menu or dialog open, nil when none

	clicks      map[clickID]cachedClick
	clickFrame  uint64
	keyFilters  []event.Filter
	list        layout.List
	uiMu        sync.Mutex
	uiTasks     []func() // work that finished off the UI goroutine and must change UI state
	revealSel   bool     // the sidebar scrolls the selected row into view on the next layout
	keyTag      bool
	lastMods    key.Modifiers
	composer    composer        // what an input method is composing
	origin      image.Point     // where what is being drawn starts, in the window
	caretRect   image.Rectangle // the caret, in the window
	imeOpen     bool            // input methods were told text is wanted
	skipEdits   bool            // drop typed text until the next key press
	sideNarrow  bool            // the window has no room for the sidebar next to a terminal
	sideOver    bool            // the sidebar is shown over a window too narrow for both
	filesOver   bool            // and so is the file drawer
	filesNarrow bool            // the drawer has no room of its own
	hideSide    bool
	sideShown   bool                     // whether the sidebar is drawn in the current frame
	sideHost    string                   // the machine whose sessions the sidebar lists; "" is this one
	holdName    sessionRef               // a session read by selecting it stays under Unread until another is selected
	waitingSeen map[sessionRef]time.Time // the waiting sessions nextWaiting went to, and since when each waited
	rowHold     sessionRef               // holdName as this frame's rows show it (UI goroutine only)
	sideTag     bool                     // sidebar edge drag
	dragging    int                      // 0 none, 1 sidebar edge
	lastEdge    time.Time
	pressTag    bool
	rowDrag     rowDragState // a session row dragged onto another (gui_rowdrag.go)
	rowRects    []rowRect    // where the session rows were drawn last frame
	lastPress   image.Point  // window position of the last pointer press

	// The tooltip waiting to show: its text, since when, and the frame it was
	// last asked for; tipDelay is how long the pointer rests before it shows.
	tipText  string
	tipSince time.Time
	tipFrame uint64
	tipDelay time.Duration
	systemFollow
	fontList  fontList
	finishes  *finishWatcher
	notices   noticeWatcher
	maximized bool
}

// setTermFont changes the terminal's font family, "" for the bundled one.
func (g *guiApp) setTermFont(family string) {
	g.settings.GUIFont = family
	saveSettings(g.settings)
	go func() { // it asks fontconfig and reads the files
		useTermFont(family)
		saveFontCache()
		g.onUI(func() {
			if g.settings.GUIFont == family && g.termFont != nil {
				g.termFont.close()
				g.termFont = nil // made anew when the panes are next drawn
			}
			g.wake()
		})
	}()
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
	go func() { _ = upgradeServerIfOlder() }() // a newer lam takes the session server over
	go refreshFontCache(10 * time.Second)
	g := newGUIApp()
	if len(args) >= 2 && args[0] == sshSubcommand {
		// Connected from inside the window, so a host key, a password or a
		// failure is shown there: this process has no terminal of its own.
		g.autoConnect = args[1]
	}
	go func() {
		err := g.run()
		if l := g.link.Load(); l != nil {
			l.Close()
		}
		code := 0
		if err != nil {
			fmt.Fprintln(os.Stderr, "lam gui:", err)
			code = 1
		}
		os.Exit(code) //nolint:revive // deep-exit: app.Main never returns, so the window's goroutine ends the process
	}()
	app.Main()
}

// newGUIState builds the application without touching any session.
func newGUIState() *guiApp {
	g := &guiApp{
		tipDelay:    450 * time.Millisecond,
		th:          defaultGUITheme(),
		dirty:       newDirtyFlag(),
		settings:    loadSettings(),
		finishes:    newFinishWatcher(),
		list:        layout.List{Axis: layout.Vertical},
		foldedHosts: map[string]bool{},
		panes:       map[sessionRef]paneState{},
		dividers:    map[*paneSplit]*divider{},
		clicks:      map[clickID]cachedClick{},
		statusSince: map[sessionRef]time.Time{},
		lastStatus:  map[sessionRef]string{},
	}
	if g.settings.GUIFontSize < minGUIFontSize || g.settings.GUIFontSize > maxGUIFontSize {
		g.settings.GUIFontSize = 0 // follow the desktop
	}
	termFontFiles.Lock()
	if termFontFiles.family != g.settings.GUIFont {
		termFontFiles.family, termFontFiles.read = g.settings.GUIFont, false
	}
	termFontFiles.Unlock()
	g.mute = g.settings.MuteNotifications
	g.th = g.currentTheme()
	applyShortcuts(g.settings.GUIKeys)
	for _, host := range g.settings.FoldedHosts {
		g.foldedHosts[host] = true
	}
	g.shaper = newUIShaper()
	go func() {
		termFonts() // the terminal font too, before the answers are saved
		saveFontCache()
	}()
	g.fb = newFallbackFonts(g.wake)
	g.layouts = loadLayouts(g.settings.Layouts)
	g.splits.Store(len(g.layouts) > 0)
	return g
}

// newGUIApp builds the application on this machine's sessions.
func newGUIApp() *guiApp {
	g := newGUIState()
	g.sync.on = true // the machines keep the splits
	g.wlPaste = waylandClipboard()
	g.wlCopy.copy = g.writeWayland
	g.win = new(app.Window)
	if dir, err := startDirectory(); err == nil {
		g.launchDir = dir
	}
	g.selected = sessionRef{Name: lastSelectedSession()}
	g.applySessions(listSessionsWithError())
	if entries, err := localClient.Restorable(); err == nil && len(entries) > 0 {
		g.restoreAll(entries, localClient)
	}
	return g
}

// applySessions installs a freshly read list and reports whether anything the
// window shows changed.
func (g *guiApp) applySessions(list []sessionInfo, err error) (changed bool) {
	labelSessions(list)
	if err == nil {
		slices.SortStableFunc(list, sessionsByName)
	}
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
	}
	// Note when each session's status changes, for "working · 4m". A status
	// seen for the first time has no known start.
	now := time.Now()
	if g.seenStatus == nil {
		g.seenStatus = make(map[sessionRef]bool, len(list))
	}
	seen := g.seenStatus
	clear(seen)
	for _, s := range list {
		seen[s.ref()] = true
		status := s.Phase().String()
		if prev, ok := g.lastStatus[s.ref()]; ok && prev != status {
			g.statusSince[s.ref()] = now
		}
		g.lastStatus[s.ref()] = status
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
func (g *guiApp) refreshSessions() (changed bool) { return g.refreshFrom(false) }

// refreshFrom is refreshSessions; after an event a host is not asked for what
// it sent.
func (g *guiApp) refreshFrom(event bool) (changed bool) {
	g.refreshMu.Lock()
	g.refreshSeq++
	seq := g.refreshSeq
	gen := g.gen.Load()
	link := g.link.Load()
	g.refreshMu.Unlock()
	return g.commitSessionRefresh(seq, gen, listSessionsOn(link, g.splits.Load(), event))
}

type sessionListing struct {
	local, remote []sessionInfo
	remoteAsked   bool  // the connected host was asked too
	remoteErr     error // why it did not answer
	err           error
	// Asked for while sessions are in splits.
	restorable   map[sessionRef]bool
	restorableOn map[string]bool
	// Each machine's splits, from the machines that keep them.
	layouts map[string]layoutsState
}

func (g *guiApp) commitSessionRefresh(seq uint64, gen int64, listing sessionListing) (changed bool) {
	g.refreshMu.Lock()
	defer g.refreshMu.Unlock()
	if g.gen.Load() != gen || seq <= g.appliedSeq {
		return false
	}
	g.appliedSeq = seq
	list, err := listing.local, listing.err
	if err == nil {
		if listing.remoteAsked && listing.remoteErr == nil {
			g.lastRemote = listing.remote
		}
		list = append(list, g.lastRemote...)
		g.noteRemoteListing(listing)
		g.mu.Lock()
		g.restorable, g.restorableOn = listing.restorable, listing.restorableOn
		g.mu.Unlock()
		for host, st := range listing.layouts {
			g.onUI(func() { g.applyMachineLayouts(host, st, seq) })
		}
	}
	changed = g.applySessions(list, err)
	g.noteStaleServers(g.link.Load(), err)
	if err != nil {
		return changed
	}
	g.mu.Lock()
	selected, focused, mute := g.selected, g.windowFocused, g.mute
	g.mu.Unlock()
	// The agents run elsewhere; this machine must stay up to keep the link.
	if g.link.Load() != nil && slices.ContainsFunc(list, func(s sessionInfo) bool { return s.Host != "" && s.Working() }) {
		guiAwake.Touch()
	}
	if focused && g.clearSeen(selected) {
		changed = true
	}
	// The session in front of the person needs no notification.
	g.notifyChanges(list, func(s sessionInfo) bool { return mute || (focused && s.ref() == selected) })
	return changed
}

// notifyChanges posts the notices and finishes in list, except for the
// sessions skip says the person sees already.
func (g *guiApp) notifyChanges(list []sessionInfo, skip func(sessionInfo) bool) {
	now := time.Now()
	for _, s := range g.notices.update(list) {
		if !skip(s) {
			g.notifyOpen(s.ref(), s.Name, s.Notice)
		}
	}
	for _, s := range g.finishes.update(list, now) {
		if skip(s) || noticedRecently(s, now) {
			continue
		}
		title, body := finishNotification(s, shortenHomePath(s.CWD, g.sourceFor(s.Host)), hostOrNative(s.Host))
		g.notifyOpen(s.ref(), title, body)
	}
}

// notifyOpen posts a notification that brings the window up on the session.
func (g *guiApp) notifyOpen(name sessionRef, title, body string) {
	notify(title, body, func() {
		g.onUI(func() {
			g.openReq = name
			g.win.Perform(system.ActionRaise)
		})
	})
}

// clearSeen drops the Done mark of the session in front of the person: it
// finished while they watched.
func (g *guiApp) clearSeen(name sessionRef) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.IndexFunc(g.sessions, func(s sessionInfo) bool { return s.ref() == name && s.Unread })
	if i < 0 {
		return false
	}
	sessions := slices.Clone(g.sessions)
	sessions[i].Unread = false
	g.sessions = sessions
	g.holdName = name // it stays where it was in the list
	go g.clearUnread(name)
	return true
}

// pollInterval is how long to wait between session list reads: a window nobody
// is looking at polls less often.
//
// This machine's sessions are not polled while its server says when they
// change (server.go): then the list is read on each change, and every 30s
// in case. A host's server always says (remoteLink.supervise).
func (g *guiApp) pollInterval() time.Duration {
	d := time.Second
	g.mu.Lock()
	if !g.windowFocused {
		d = 3 * time.Second
	}
	g.mu.Unlock()
	if g.watch != nil {
		d = max(d, g.watch.listEvery())
	}
	return d
}

var guiAwake = newKeepAwake()

func (g *guiApp) run() error {
	// It opens filling the screen; 1240×780 is the size it goes back to.
	g.win.Option(app.Title("lam"), app.Size(1240, 780), app.MinSize(560, 340))
	if os.Getenv("SWAYSOCK") == "" {
		// Sway leaves the first size to the window, and Gio has none for one
		// that opens maximized: it crashed. Sway tiles it anyway.
		g.win.Option(app.Maximized.Option())
	}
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
	finished := make(chan struct{})
	defer close(finished)
	g.watch = newSessionWatchUntil(finished)
	g.offerDrafts("")
	go g.pollSessions(finished)
	g.startUpdateChecks()
	if g.themeChoice() == themeSystem {
		g.followSystem()
	}
	// Killed rather than closed: close the window the normal way, so the
	// temporary shell is still cleaned up.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(stop)
	go func() {
		select {
		case <-stop:
			g.onUI(func() { g.win.Perform(system.ActionClose) })
		case <-finished:
		}
	}()
	var stall stallWatch
	go stall.watch(finished)
	var ops op.Ops
	for {
		stall.idle()
		ev := g.win.Event()
		stall.busy()
		g.platformEvent(ev)
		switch e := ev.(type) { //nolint:exhaustive // other events can wake UI tasks without drawing
		case app.DestroyEvent:
			g.shutdown()
			return e.Err
		case app.ConfigEvent:
			g.configure(e.Config)
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			g.layout(gtx)
			e.Frame(gtx.Ops)
		}
		// A minimized window can receive a wake without a frame.
		g.runUITasks()
	}
}

// pollSessions re-reads the session list when the server says it changed, or
// every pollInterval.
func (g *guiApp) pollSessions(done <-chan struct{}) {
	timer := time.NewTimer(g.pollInterval())
	defer timer.Stop()
	for {
		event := false
		select {
		case <-done:
			return
		case <-g.watch.events: // a server says something changed
			event = true
		case <-timer.C:
		}
		if g.refreshFrom(event) {
			g.wake()
		}
		timer.Reset(g.pollInterval())
	}
}

// configure follows the window's focus and size mode.
func (g *guiApp) configure(c app.Config) {
	g.mu.Lock()
	changed := g.windowFocused != c.Focused
	g.windowFocused = c.Focused
	g.mu.Unlock()
	g.maximized = c.Mode == app.Maximized || c.Mode == app.Fullscreen
	if !changed {
		return
	}
	if v := g.focusedView(); v != nil { // only the pane that has the keyboard
		v.windowFocus(c.Focused)
	}
}

// shutdown leaves every session running, as detaching from the TUI does.
func (g *guiApp) shutdown() {
	saveFontCache() // fallback fonts found while it ran
	g.shutEditor()
	if g.stopSystem != nil {
		g.stopSystem()
	}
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

func (g *guiApp) visible() []sessionInfo { return g.filterCache.visible(g.allSessions(), g.filter) }

func (g *guiApp) selectedInfo() (sessionInfo, bool) {
	for _, s := range g.allSessions() {
		if s.ref() == g.selected {
			query := normalizeSessionQuery(g.filter)
			if query == "" || searchFields(s).matches(query) {
				return s, true
			}
			break
		}
	}
	return sessionInfo{}, false
}

// updateTitle names the window after the session in front, with how many
// sessions wait unread, so the taskbar says so while lam is in the background.
func (g *guiApp) updateTitle() {
	g.mu.Lock()
	list := g.sessions
	g.mu.Unlock()
	name, unread := "", 0
	query := normalizeSessionQuery(g.filter)
	for _, s := range list {
		if s.Unread {
			unread++
		}
		if s.ref() == g.selected && (query == "" || searchFields(s).matches(query)) {
			name = displayName(s)
		}
	}
	if name == g.titleName && unread == g.titleUnread && g.title != "" {
		return // the title is made again only when it changes
	}
	g.titleName, g.titleUnread = name, unread
	title := "lam"
	if name != "" {
		title += " · " + name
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
	g.sayAction(nil, format, args...)
}

// toast is a message over the window: it goes by itself, or when clicked, and
// may offer one action.
type toast struct {
	text   string
	until  time.Time
	action *toastAction
}

type toastAction struct {
	label string
	run   func()
}

const maxToasts = 4

// sayAction shows a message with a button that runs act, when there is one.
func (g *guiApp) sayAction(act *toastAction, format string, args ...any) {
	g.showToast(toast{text: fmt.Sprintf(format, args...), until: time.Now().Add(6 * time.Second), action: act})
}

// sayCopied confirms briefly that a selection is on the clipboard.
func (g *guiApp) sayCopied() {
	g.showToast(toast{text: "Copied", until: time.Now().Add(1200 * time.Millisecond)})
}

func (g *guiApp) showToast(t toast) {
	for i := range g.toasts {
		if g.toasts[i].text == t.text { // the same thing again: keep one, refreshed
			g.toasts[i] = t
			return
		}
	}
	g.toasts = append(g.toasts, t)
	if len(g.toasts) > maxToasts {
		g.toasts = g.toasts[len(g.toasts)-maxToasts:]
	}
}

func (g *guiApp) selectSession(name sessionRef) {
	if name.Name == "" {
		return
	}
	g.sideHost = name.Host
	g.mu.Lock()
	var hold sessionRef
	if name == g.selected {
		hold = g.holdName
	}
	g.selected = name
	g.sideOver, g.filesOver = false, false
	g.revealSel = true
	cloned := false
	for i := range g.sessions {
		if g.sessions[i].ref() == name && g.sessions[i].Unread {
			if !cloned {
				g.sessions = slices.Clone(g.sessions)
				cloned = true
			}
			g.sessions[i].Unread = false
			hold = name // it stays where it was, so the list does not move under the pointer or the keys
		}
	}
	g.holdName = hold
	g.rowHold = hold
	g.mu.Unlock()
	if name.Host == "" {
		rememberSelectedSessionAsync(name.Name)
	}
	go g.clearUnread(name)
	if g.win != nil {
		g.win.Invalidate()
	}
}

func (g *guiApp) stepSession(step int) {
	var list []sessionInfo
	for _, r := range g.sidebarRows() {
		if r, ok := r.(*sessionRow); ok {
			list = append(list, *r.s)
		}
	}
	if len(list) == 0 {
		return
	}
	i := slices.IndexFunc(list, func(s sessionInfo) bool { return s.ref() == g.selected })
	if i < 0 {
		g.selectSession(list[0].ref())
		return
	}
	g.selectSession(list[(i+step+len(list))%len(list)].ref())
}

// nextWaiting shows the session that has waited longest for someone: the
// agents blocked on an answer first, then those done. One it went to already
// comes again only after the others, unless it began waiting anew.
func (g *guiApp) nextWaiting() {
	var waiting []sessionInfo
	for _, s := range g.allSessions() {
		if p := s.Phase(); (p == stateBlocked || p == stateUnread) && s.ref() != g.selected {
			waiting = append(waiting, s)
		}
	}
	if len(waiting) == 0 {
		g.say("No other session is waiting for you")
		return
	}
	slices.SortStableFunc(waiting, func(a, b sessionInfo) int {
		return cmp.Or(cmp.Compare(a.Phase(), b.Phase()), a.WaitingSince.Compare(b.WaitingSince))
	})
	i := slices.IndexFunc(waiting, func(s sessionInfo) bool {
		at, seen := g.waitingSeen[s.ref()]
		return !seen || !at.Equal(s.WaitingSince)
	})
	if i < 0 || g.waitingSeen == nil { // all seen: around again
		g.waitingSeen, i = map[sessionRef]time.Time{}, 0
	}
	next := waiting[i]
	g.waitingSeen[next.ref()] = next.WaitingSince
	g.filter = "" // it may hide the session
	g.selectSession(next.ref())
	g.keyboardToPane()
}

// toggleHost folds or unfolds a machine in the sidebar and remembers it.
func (g *guiApp) toggleHost(host string) {
	g.foldedHosts[host] = !g.foldedHosts[host]
	g.settings.FoldedHosts = g.settings.FoldedHosts[:0]
	for h, folded := range g.foldedHosts {
		if folded {
			g.settings.FoldedHosts = append(g.settings.FoldedHosts, h)
		}
	}
	slices.Sort(g.settings.FoldedHosts)
	saveSettings(g.settings)
	if g.win != nil {
		g.win.Invalidate()
	}
}

// ensureShell starts a shell when the machine has no sessions at all, so the
// window opens on a terminal, as any terminal does. Once only: if it is
// stopped, the window stays empty with its starters.
func (g *guiApp) ensureShell() {
	g.mu.Lock()
	empty := g.listed && g.listErr == "" && len(g.sessions) == 0
	g.mu.Unlock()
	if !empty || g.emptyTried || g.link.Load() != nil {
		return
	}
	g.emptyTried = true
	dir := g.launchDir
	go func() {
		name, err := newShellSession(localClient, g.sessionsOn(""), dir)
		g.onUI(func() {
			if err != nil {
				g.say("Start shell: %v", err)
				return
			}
			ref := sessionRef{Name: name}
			g.panes[ref] = &paneStarting{time.Now()}
			g.selectSession(ref)
			g.refreshAsync()
		})
	}()
}

// keyboardToPane gives the keyboard back to the selected pane.
func (g *guiApp) keyboardToPane() {
	old := g.focusedView()
	g.focus = focusMain
	g.tellFocus(old)
}

// tellFocus tells the programs in old and in the pane that has the keyboard
// now that it moved (mode 1004), while the window has the focus.
func (g *guiApp) tellFocus(old *termView) {
	nw := g.focusedView()
	if nw == old {
		return
	}
	g.mu.Lock()
	focused := g.windowFocused
	g.mu.Unlock()
	if !focused {
		return
	}
	if old != nil {
		old.windowFocus(false)
	}
	if nw != nil {
		nw.windowFocus(true)
	}
}

func (g *guiApp) focusedView() *termView {
	if g.focus != focusMain || g.shownPreview() != nil {
		return nil
	}
	if gp := g.focusedPane(); gp != nil {
		return gp.view
	}
	return nil
}

// onUI queues f for the window's event loop and wakes it.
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

func (g *guiApp) layout(gtx layout.Context) {
	g.clickFrame++
	g.runUITasks()
	g.flushProgramCopies(gtx)
	g.watchSSHLogin()
	if g.autoConnect != "" && g.overlay == nil {
		host := g.autoConnect
		g.autoConnect = ""
		g.connectTo(host)
	}
	g.pruneGone()
	g.updateTitle()
	// Cleared before the terminals are read: output that arrives while this
	// frame is drawn sets it again and wakes the next one.
	g.dirty.Store(false)
	req := g.openReq
	g.openReq = sessionRef{}
	if req.Name != "" {
		g.filter = ""
		g.selectSession(req)
	}
	g.ensureShell()
	size := gtx.Constraints.Max

	// Every press anywhere: where context menus open, and outside clicks
	// close them; what follows a press on a session row may drag it.
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &g.pressTag, Kinds: pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel})
		if !ok {
			break
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		if pe.Kind != pointer.Press {
			g.rowDragEvent(gtx, pe)
			continue
		}
		g.rowDrag = rowDragState{} // a row pressed says so as it is laid out
		g.lastPress = image.Pt(int(pe.Position.X), int(pe.Position.Y))
		if m, ok := g.overlay.(*menu); ok && !g.lastPress.In(m.rect.Add(m.at)) {
			g.overlay = nil // a press outside the menu closes it
		}
	}

	paint.Fill(gtx.Ops, g.th.Bg)
	g.origin, g.caretRect = image.Point{}, image.Rectangle{}
	g.handleKeys(gtx)
	x := 0
	sideW, over := g.sidebarWidth(gtx, size.X)
	if g.sideNarrow = over; !over {
		g.sideOver = false
	}
	g.sideShown = !g.hideSide && !over
	drawSide := func() {
		func() {
			defer clip.Rect{Max: image.Pt(sideW, size.Y)}.Push(gtx.Ops).Pop()
			sg := gtx
			sg.Constraints = layout.Exact(image.Pt(sideW, size.Y))
			g.layoutSidebar(sg)
		}()
		paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(sideW, 0), Max: image.Pt(sideW+max(1, gtx.Dp(1)), size.Y)}.Op())
		edgeHandle(gtx, image.Rect(sideW-gtx.Dp(3), 0, sideW+gtx.Dp(4), size.Y), &g.sideTag, pointer.CursorColResize)
	}
	if g.sideShown {
		drawSide()
		x = sideW + max(1, gtx.Dp(1))
	}
	func() {
		defer g.shift(gtx, image.Pt(x, 0))()
		mg := gtx
		mg.Constraints = layout.Exact(image.Pt(size.X-x, size.Y))
		g.layoutMain(mg)
	}()
	if g.sideOver {
		if g.coverMain(gtx, image.Rect(sideW, 0, size.X, size.Y)) {
			g.sideOver = false
		}
		blockArea(gtx, image.Rect(0, 0, sideW, size.Y))
		drawSide()
	}
	if m, ok := g.overlay.(*menu); ok {
		stop := g.appear(gtx, &m.opened, m.at)
		g.layoutMenu(gtx, m)
		stop()
	}
	g.layoutToasts(gtx, size)
	if d := g.dlg(); d != nil {
		// Its panel sits a sixth of the way down: it grows from about there.
		stop := g.appear(gtx, &d.frame().opened, image.Pt(size.X/2, size.Y/4))
		d.layout(g, gtx)
		stop()
	}
	g.tellInputMethod(gtx)
	g.layoutRowDrag(gtx)
	g.handleDrags(gtx)
	// Watch presses without taking them from what is under the pointer.
	// Pass-through must be set before the area exists, or the area blocks.
	pt := pointer.PassOp{}.Push(gtx.Ops)
	st := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, &g.pressTag)
	st.Pop()
	pt.Pop()
	g.pruneClickables()
}

// appearFor is how long a dialog or a menu takes to come in.
const appearFor = 120 * time.Millisecond

// appear brings in what is drawn until the returned func is called, opened
// at *opened (set now when zero): it fades in and grows from 97% about
// origin, easing out, so it does not cut in. A frame without a clock (as
// the tests lay one out) draws it in full.
func (g *guiApp) appear(gtx layout.Context, opened *time.Time, origin image.Point) (stop func()) {
	if gtx.Now.IsZero() {
		return func() {}
	}
	if opened.IsZero() {
		*opened = gtx.Now
	}
	t := min(float32(gtx.Now.Sub(*opened))/float32(appearFor), 1)
	if t >= 1 {
		return func() {}
	}
	gtx.Execute(op.InvalidateCmd{})
	e := 1 - (1-t)*(1-t)*(1-t) // ease out
	s := 0.97 + 0.03*e
	o := f32.Pt(float32(origin.X), float32(origin.Y))
	tr := op.Affine(f32.AffineId().Scale(o, f32.Pt(s, s))).Push(gtx.Ops)
	fade := paint.PushOpacity(gtx.Ops, e)
	return func() {
		fade.Pop()
		tr.Pop()
	}
}

func (g *guiApp) pruneClickables() {
	if g.clickFrame%64 != 0 {
		return
	}
	for id, c := range g.clicks {
		if g.clickFrame-c.lastUsed > 2 {
			delete(g.clicks, id)
		}
	}
}

func (g *guiApp) setHideSide(hide bool) {
	if g.sideNarrow {
		g.sideOver = !hide
		if g.win != nil {
			g.win.Invalidate()
		}
		return
	}
	if g.hideSide == hide {
		return
	}
	g.hideSide = hide
	if g.win != nil {
		g.win.Invalidate()
	}
}

// minMainDp is the least room a terminal is left: some 50 columns.
const minMainDp = 420

// sidebarWidth is how wide the sidebar is. In a small window it gives way to
// the terminal, and below its least width it goes over it, when asked for.
func (g *guiApp) sidebarWidth(gtx layout.Context, total int) (w int, over bool) {
	dp := g.settings.GUISidebarWidth
	if dp <= 0 {
		dp = defaultSidebarDp
	}
	least := gtx.Dp(minSidebarDp)
	w = max(gtx.Dp(unit.Dp(dp)), least)
	room := total - gtx.Dp(minMainDp)
	if room < least {
		return min(w, total*4/5), true
	}
	return min(w, room, total/2), false
}

// coverMain dims r, under something shown over it, and reports a press there.
func (g *guiApp) coverMain(gtx layout.Context, r image.Rectangle) (pressed bool) {
	paint.FillShape(gtx.Ops, color.NRGBA{A: 90}, clip.Rect(r).Op())
	c := g.clickable(clickID{name: "cover"})
	if pressed = c.Clicked(gtx); pressed {
		gtx.Execute(op.InvalidateCmd{})
	}
	clickArea(gtx, c, r, func(layout.Context) {})
	return pressed
}

// blockArea keeps the pointer from what was drawn under r.
func blockArea(gtx layout.Context, r image.Rectangle) {
	defer clip.Rect(r).Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, new(int))
}

// edgeHandle is a draggable strip with a resize cursor.
func edgeHandle(gtx layout.Context, r image.Rectangle, tag event.Tag, cursor pointer.Cursor) {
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
		switch pe.Kind { //nolint:exhaustive // the filter above delivers only these kinds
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
		if !g.starting(g.selected) || g.selected.Name == "" {
			if list := g.visible(); len(list) > 0 {
				g.selectSession(list[0].ref())
			}
		}
	}
	g.layoutHeader(gtx, size.X, headerH)
	body := image.Rect(0, headerH, size.X, size.Y)
	if _, ok := g.selectedInfo(); ok || g.starting(g.selected) {
		all := body
		filesW, over := g.filesWidth(gtx, body.Dx())
		if g.filesNarrow = over; !over {
			g.filesOver = false
			body = g.layoutFiles(gtx, body, filesW)
		}
		g.layoutPanes(gtx, body)
		if p := g.shownPreview(); p != nil {
			p.layout(g, gtx, body)
		}
		if over && g.openDrawer() != nil {
			if g.coverMain(gtx, image.Rect(all.Min.X, all.Min.Y, all.Max.X-filesW, all.Max.Y)) {
				g.toggleFiles()
			}
			blockArea(gtx, image.Rect(all.Max.X-filesW, all.Min.Y, all.Max.X, all.Max.Y))
			g.layoutFiles(gtx, all, filesW)
		}
		return
	}
	g.layoutPanes(gtx, image.Rectangle{}) // puts away what was attached
	pad := gtx.Dp(g.th.TermPad)
	mr := image.Rect(body.Min.X+pad, body.Min.Y+pad/2, body.Max.X-pad/2, body.Max.Y-pad/2)
	g.mu.Lock() // the poller writes these
	listed, listErr := g.listed, g.listErr
	g.mu.Unlock()
	switch {
	case listErr != "":
		g.layoutNotice(gtx, mr, "Sessions unavailable", listErr, true)
	case !listed:
		g.layoutNotice(gtx, mr, "", "Loading sessions…", false)
	case len(g.allSessions()) == 0:
		g.layoutEmptyMain(gtx, mr)
	case g.filter != "":
		g.layoutNotice(gtx, mr, "No matches", "No session is called “"+g.filter+"”.", false)
	default: // all of them folded away
		g.layoutNotice(gtx, mr, "No session selected", "Pick one in the sidebar, or start another.", true)
	}
}

func (g *guiApp) drawView(gtx layout.Context, v *termView, r image.Rectangle, focused bool) {
	defer g.shift(gtx, r.Min)()
	v.preedit = preedit{}
	if focused {
		v.preedit = g.composer.preedit()
	}
	vg := gtx
	vg.Constraints = layout.Exact(r.Size())
	g.mu.Lock()
	windowFocused := g.windowFocused
	g.mu.Unlock()
	v.Layout(vg, focused && windowFocused && g.dlg() == nil)
	if focused && v.font != nil {
		x, y := v.caretCell()
		cw, ch := v.font.cellW, v.font.cellH
		g.caretAt(image.Rect(x*cw, y*ch, x*cw+1, (y+1)*ch))
	}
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
	dismiss, act := -1, -1
	for i, t := range slices.Backward(g.toasts) {

		next = minTime(next, t.until)
		gl, w, _ := g.shape(gtx, g.th.SmallSize, font.Normal, t.text, size.X*2/3)
		aw := 0
		if t.action != nil {
			_, aw, _ = g.shape(gtx, g.th.SmallSize, font.Medium, t.action.label, 1<<20)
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
		c := g.clickable(clickID{name: "toast", i: i})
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
		if t.action != nil {
			if _, hit := g.button(gtx, clickID{name: "toast-act", i: i}, t.action.label, image.Pt(r.Max.X-gtx.Dp(6), r.Min.Y+h/2), true, btnToast); hit {
				act = i
			}
		}
	}
	gtx.Execute(op.InvalidateCmd{At: next})
	switch {
	case act >= 0:
		run := g.toasts[act].action.run
		g.toasts = slices.Delete(g.toasts, act, act+1)
		run()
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
	if !g.sideShown {
		pad = g.layoutShowSidebar(gtx, cy)
	}

	x := width - gtx.Dp(8)
	b := gtx.Dp(30)
	btn := func(id clickID, tip string, danger bool, icon func(layout.Context, image.Point, color.NRGBA)) bool {
		r := image.Rect(x-b, cy-b/2, x, cy-b/2+b)
		x -= b + gtx.Dp(2)
		return g.iconButton(gtx, id, r, tip, danger, icon)
	}
	if guiOwnTitleBar {
		if btn(clickID{name: "win-close"}, "", true, iconSmall(icX)) {
			g.win.Perform(system.ActionClose)
		}
		maximized := g.maximized
		if btn(clickID{name: "win-max"}, "", false, iconSmall(map[bool]iconID{false: icMaximize, true: icRestore}[maximized])) {
			g.win.Perform(map[bool]system.Action{false: system.ActionMaximize, true: system.ActionUnmaximize}[maximized])
		}
		if btn(clickID{name: "win-min"}, "", false, iconSmall(icMinimize)) {
			g.win.Perform(system.ActionMinimize)
		}
		x -= gtx.Dp(6)
		paint.FillShape(gtx.Ops, g.th.Divider, clip.Rect{Min: image.Pt(x, cy-gtx.Dp(9)), Max: image.Pt(x+max(1, gtx.Dp(1)), cy+gtx.Dp(9))}.Op())
		x -= gtx.Dp(8)
	}

	s, ok := g.selectedInfo()
	if !ok {
		return
	}
	if btn(clickID{name: "files"}, "Files  "+keyFiles.String(), false, icon(icFiles)) {
		g.toggleFiles()
	}
	if btn(clickID{name: "stop"}, "Close pane  "+keyStop.String(), false, icon(icClosePane)) {
		g.closePane(s)
	}
	if _, split := g.currentLayout().(*paneSplit); split {
		if btn(clickID{name: "zoom"}, "Zoom  "+keyZoom.String(), false, icon(map[bool]iconID{false: icZoomIn, true: icZoomOut}[g.zoomed])) {
			g.zoomed = !g.zoomed
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	if btn(clickID{name: "rename"}, "Rename  "+keyRename.String(), false, icon(icPencil)) {
		g.openRename(s)
	}
	if btn(clickID{name: "split-down"}, "Split down  "+keySplitDown.String(), false, icon(icSplitDown)) {
		g.splitPane(splitDown)
	}
	if btn(clickID{name: "split-right"}, "Split right  "+keySplitRight.String(), false, icon(icSplitRight)) {
		g.splitPane(splitRight)
	}

	g.layoutHeaderInfo(gtx, s, pad, x-gtx.Dp(16), cy)
}

// layoutShowSidebar draws, with the sidebar away, the button that brings it
// back: at the left, after the window's own buttons on macOS. It returns
// where the header's text starts.
func (g *guiApp) layoutShowSidebar(gtx layout.Context, cy int) int {
	b := gtx.Dp(30)
	x0 := gtx.Dp(8)
	if guiMac {
		x0 = gtx.Dp(macButtonsW)
	}
	r := image.Rect(x0, cy-b/2, x0+b, cy+b/2)
	if g.iconButton(gtx, clickID{name: "side-show"}, r, "Show sidebar  "+keySidebar.String(), false, icon(icSidebar)) {
		g.setHideSide(false)
		gtx.Execute(op.InvalidateCmd{})
	}
	return r.Max.X + gtx.Dp(8)
}

// clickID names a clickable: what it is, and the session, machine (Host
// alone) or index it belongs to.
type clickID struct {
	name string
	ref  sessionRef
	i    int
}

type cachedClick struct {
	widget   *widget.Clickable
	lastUsed uint64
}

func (g *guiApp) clickable(id clickID) *widget.Clickable {
	c := g.clicks[id]
	if c.widget == nil {
		c.widget = new(widget.Clickable)
	}
	c.lastUsed = g.clickFrame
	g.clicks[id] = c
	return c.widget
}

// rightClick is a clickable's tag for the right clicks on it, which open
// menus; widget.Clickable takes only left clicks.
type rightClick widget.Clickable

// handleKeys routes the keyboard: an open dialog or the filter field first,
// then lam's own shortcuts, then the pane clicked last.
func (g *guiApp) handleKeys(gtx layout.Context) {
	tag := &g.keyTag
	area := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	key.InputHintOp{Tag: tag, Hint: key.HintText}.Add(gtx.Ops)
	area.Pop()
	gtx.Execute(key.FocusCmd{Tag: tag})
	if !g.imeOpen { // on Wayland they stay away otherwise
		g.imeOpen = true
		gtx.Execute(key.SoftKeyboardCmd{Show: true})
	}

	if g.keyFilters == nil {
		mods := key.ModCtrl | key.ModAlt | key.ModShift | key.ModSuper | key.ModCommand
		g.keyFilters = []event.Filter{
			transfer.TargetFilter{Target: tag, Type: mimeText}, // pasted into a dialog or the filter
			key.FocusFilter{Target: tag},                       // typed text arrives as EditEvents through this
			key.Filter{Focus: tag, Optional: mods},
			key.Filter{Focus: tag, Name: key.NameTab, Optional: mods},
		}
	}
	for {
		ev, ok := gtx.Event(g.keyFilters...)
		if !ok {
			g.settle()
			return
		}
		switch ev := ev.(type) { //nolint:exhaustive // focus and snippet events need nothing from lam
		case transfer.DataEvent:
			g.paste(ev)
		case key.Event:
			g.settle()
			g.keyPress(gtx, ev)
		case key.EditEvent:
			g.composer.replace(ev.Range, ev.Text)
		case key.CompositionEvent:
			g.composer.setCompose(key.Range(ev))
		case key.SelectionEvent:
			g.composer.caret = ev.End
		}
	}
}

// paste types pasted text into a dialog or the filter, on one line.
func (g *guiApp) paste(ev transfer.DataEvent) {
	r := ev.Open()
	data, _ := io.ReadAll(io.LimitReader(r, 1<<20))
	r.Close()
	g.pasteText(data)
}

// pasteText types pasted text into a dialog or the filter, on one line.
func (g *guiApp) pasteText(data []byte) {
	data = data[:min(len(data), 1<<20)]
	pasted := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(string(data))
	switch {
	case g.dlg() != nil:
		g.dialogText(pasted)
	case g.focus == focusFilter:
		g.filterInsert(pasted)
	case g.focus == focusFiles:
		g.filesInsert(pasted)
	case g.shownPreview() != nil:
		g.shownPreview().text(string(data))
	case g.findView() != nil:
		g.findView().find.field.insert(pasted)
	}
}

// keyPress routes a key: an open dialog or the filter field first, then
// lam's own shortcuts, then the pane clicked last.
func (g *guiApp) keyPress(gtx layout.Context, ev key.Event) {
	g.lastMods = ev.Modifiers
	g.skipEdits = false
	if ev.State != key.Press {
		return
	}
	pasteKey := ev.Name == "V" && ev.Modifiers&(key.ModCtrl|key.ModCommand) != 0 ||
		ev.Name == key.NameInsert && ev.Modifiers&chordMods == key.ModShift
	inDialog, preview := g.dlg() != nil, g.preview
	switch {
	case g.recordKey(ev): // a shortcut being chosen in the settings
	case pasteKey && (inDialog || g.focus != focusMain || g.shownPreview() != nil || g.findView() != nil):
		if !g.systemPaste(g.pasteText) {
			gtx.Execute(clipboard.ReadCmd{Tag: &g.keyTag})
		}
	case inDialog:
		g.dialogKey(gtx, ev)
	case g.overlay != nil && ev.Name == key.NameEscape:
		g.overlay = nil // the menu
	case g.editorTakes(ev):
		g.shownPreview().key(g, gtx, ev)
	case g.shortcut(gtx, ev):
	case g.focus == focusFilter:
		g.filterKey(ev)
	case g.focus == focusFiles:
		g.filesKey(ev)
	case g.shownPreview() != nil:
		g.shownPreview().key(g, gtx, ev)
	case g.findView() != nil:
		g.findView().findKey(gtx, ev)
	default:
		g.keyToPane(ev)
	}
	// The character of the key that closed a dialog is not for the program.
	g.skipEdits = inDialog && g.dlg() == nil || g.preview != preview
}

// keyToPane sends a key nothing else took to the focused pane's program.
func (g *guiApp) keyToPane(ev key.Event) {
	switch {
	case guiMac && ev.Modifiers.Contain(key.ModCommand):
		// Cmd combinations are the application's, never the program's.
	case printable(ev.Name) && ev.Modifiers&keyMods() == 0:
		// The character arrives as an EditEvent.
	default:
		if v := g.focusedView(); v != nil {
			v.key(ev.Name, ev.Modifiers)
		}
	}
}

// typeText types text into a dialog, the filter or the pane.
func (g *guiApp) typeText(text string, composed bool) {
	if !composed && (g.skipEdits || g.lastMods&(keyMods()|key.ModCommand) != 0) {
		return // the key that closed a dialog, or already sent as a key
	}
	switch {
	case g.dlg() != nil:
		g.dialogText(text)
	case g.focus == focusFilter:
		g.filterInsert(text)
	case g.focus == focusFiles:
		g.filesInsert(text)
	case g.shownPreview() != nil:
		g.shownPreview().text(text)
	case g.findView() != nil:
		g.findView().find.field.insert(text)
	default:
		if v := g.focusedView(); v != nil {
			v.text(text)
		}
	}
}

// mimeText is the type of the text lam pastes and copies.
const mimeText = "application/text"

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
	switch n { //nolint:exhaustive // the other names are words (Tab, F1) or characters, told apart below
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

func (g *guiApp) filterKey(ev key.Event) {
	switch ev.Name { //nolint:exhaustive // every other key edits the field
	case key.NameEscape:
		g.filter, g.focus = "", focusMain
	case key.NameReturn, key.NameEnter:
		if list := g.visible(); len(list) > 0 && !slices.ContainsFunc(list, func(s sessionInfo) bool { return s.ref() == g.selected }) {
			g.selectSession(list[0].ref())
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
func (g *guiApp) filterInsert(typed string) {
	g.filterEd.sync(g.filter)
	g.filterEd.insert(typed)
	g.filter = g.filterEd.String()
}

// guiRow is one line of the sidebar, as herdr's window lists its spaces:
// the "Spaces" label, a machine, the label over one state (grouped by
// state), or a session.
type guiRow interface{ isGuiRow() }

type (
	spacesRow  struct{}
	machineRow struct {
		host   string
		kind   machineKind
		folded bool
	}
	sessionRow struct {
		s     *sessionInfo
		split splitMark // its place among the sessions of one split, listed together
	}
)

// splitMark is where a session sits in the run of sessions of one split:
// the sidebar joins them with a line.
type splitMark uint8

const (
	splitNone splitMark = iota
	splitFirst
	splitMiddle
	splitLast
)

func (*spacesRow) isGuiRow()  {}
func (*machineRow) isGuiRow() {}
func (*sessionRow) isGuiRow() {}

// machineKind is which machine a row is.
type machineKind int

const (
	machineLocal     machineKind = iota // this computer
	machineConnected                    // the host connected
	machineSaved                        // a host connected to before, whose sessions are not listed
)

func (r machineRow) label() string {
	if r.kind == machineLocal {
		return "This computer"
	}
	return r.host
}

func isSessionRow(r guiRow) bool { _, ok := r.(*sessionRow); return ok }

// tabHost is the machine of the session last selected: "" for this one. A
// new session opens there. A host that is no longer connected falls back to
// this machine.
func (g *guiApp) tabHost() string {
	if g.sideHost != "" && g.sideHost == g.remoteHost() {
		return g.sideHost
	}
	return ""
}

// sidebarRows lists the sessions shown as herdr's window lists its spaces:
// under "Spaces", each machine (this computer, the host connected, then hosts
// connected to before) with its sessions under it, by name or used last
// first; the sessions of a split together.
func (g *guiApp) sidebarRows() []guiRow {
	list := g.visible()
	remote := g.remoteHost()
	machines := []machineRow{{kind: machineLocal}}
	if remote != "" {
		machines = append(machines, machineRow{host: remote, kind: machineConnected})
	}
	for _, h := range g.settings.GUIHosts {
		if h != remote {
			machines = append(machines, machineRow{host: h, kind: machineSaved})
		}
	}
	b := &g.rowBuf
	b.reset(len(machines), len(list))
	b.rows = append(b.rows, &spacesRow{})
	rows := b.rows
	for _, m := range machines {
		m.folded = g.foldedHosts[m.host]
		rows = append(rows, b.machine(m))
		if m.kind == machineSaved || m.folded {
			continue
		}
		units := g.sidebarUnits(list, m.host)
		if g.sortByRecentUse() {
			g.sortUnitsByRecentUse(units, list)
		}
		for _, u := range units {
			rows = b.appendUnit(rows, list, u)
		}
	}
	b.rows = rows
	return rows
}

// rowBuffers hold the sidebar's rows between frames, so laying the sidebar out
// again allocates nothing while the list stays the same size. The rows of a
// frame are only valid until the next sidebarRows.
type rowBuffers struct {
	rows     []guiRow
	machines []machineRow
	sessions []sessionRow
	units    []sidebarUnit
	members  []int              // the sessions of the units, as indexes in the list
	placed   []bool             // per session in the list: in a unit already
	index    map[sessionRef]int // where each session is in the list
	layoutOf map[sessionRef]*paneSplit
}

// sidebarUnit is what the sidebar lists as one: a session, or the sessions
// of one split, in its order: members[start:start+n] of the row buffers.
type sidebarUnit struct{ start, n int }

// sidebarUnits groups the sessions of host in list into units, in list
// order: a split's sessions where its first one is.
func (g *guiApp) sidebarUnits(list []sessionInfo, host string) []sidebarUnit {
	b := &g.rowBuf
	b.units = b.units[:0]
	if cap(b.placed) < len(list) {
		b.placed = make([]bool, len(list), len(list)*2)
	}
	b.placed = b.placed[:len(list)]
	clear(b.placed)
	if b.index == nil {
		b.index = make(map[sessionRef]int, len(list))
	}
	clear(b.index)
	for i := range list {
		b.index[list[i].ref()] = i
	}
	if b.layoutOf == nil {
		b.layoutOf = make(map[sessionRef]*paneSplit)
	}
	clear(b.layoutOf)
	for _, l := range g.layouts {
		for name := range paneLeaves(l) {
			if _, seen := b.layoutOf[name]; !seen { // as layouts.of: the first
				b.layoutOf[name] = l
			}
		}
	}
	for i := range list {
		if list[i].Host != host || b.placed[i] {
			continue
		}
		u := sidebarUnit{start: len(b.members)}
		if l := b.layoutOf[list[i].ref()]; l != nil {
			for name := range paneLeaves(l) {
				if j, ok := b.index[name]; ok && !b.placed[j] && list[j].Host == host {
					b.placed[j] = true
					b.members = append(b.members, j)
				}
			}
		} else {
			b.placed[i] = true
			b.members = append(b.members, i)
		}
		u.n = len(b.members) - u.start
		b.units = append(b.units, u)
	}
	return b.units
}

// appendUnit appends the rows of a unit, marking those of a split.
func (b *rowBuffers) appendUnit(rows []guiRow, list []sessionInfo, u sidebarUnit) []guiRow {
	for k, idx := range b.members[u.start : u.start+u.n] {
		mark := splitMiddle
		switch {
		case u.n == 1:
			mark = splitNone
		case k == 0:
			mark = splitFirst
		case k == u.n-1:
			mark = splitLast
		}
		rows = append(rows, b.session(&list[idx], mark))
	}
	return rows
}

// reset empties the buffers, sized so no append moves the rows handed out.
func (b *rowBuffers) reset(machines, sessions int) {
	grow := func(n int) int { return max(n, 8) * 2 }
	if cap(b.machines) < machines {
		b.machines = make([]machineRow, 0, grow(machines))
	}
	if cap(b.sessions) < sessions {
		b.sessions = make([]sessionRow, 0, grow(sessions))
	}
	b.rows, b.machines, b.sessions, b.members = b.rows[:0], b.machines[:0], b.sessions[:0], b.members[:0]
}

func (b *rowBuffers) machine(m machineRow) *machineRow {
	b.machines = append(b.machines, m)
	return &b.machines[len(b.machines)-1]
}

func (b *rowBuffers) session(s *sessionInfo, mark splitMark) *sessionRow {
	b.sessions = append(b.sessions, sessionRow{s, mark})
	return &b.sessions[len(b.sessions)-1]
}

var uiTypeface = font.Typeface("UI")

func textParams(gtx layout.Context, size unit.Sp, weight font.Weight, maxW int) text.Parameters {
	return text.Parameters{
		Font:     font.Font{Typeface: uiTypeface, Weight: weight},
		PxPerEm:  fixed.I(gtx.Sp(size)),
		MaxLines: 1,
		MaxWidth: max(1, maxW),
	}
}

// shape lays out one line and returns its glyphs, width and ascent. The
// shape lays out one line of UI text, keeping the lines it laid out recently.
func (g *guiApp) shape(gtx layout.Context, size unit.Sp, weight font.Weight, s string, maxW int) (gl []text.Glyph, width, asc int) {
	p := textParams(gtx, size, weight, maxW)
	k := shapeKey{s: s, px: p.PxPerEm, weight: weight, maxW: p.MaxWidth}
	if l, ok := g.shapes[0][k]; ok {
		return l.gl, l.width, l.asc
	}
	if l, ok := g.shapes[1][k]; ok { // still in use: it survives the turnover
		g.shapes[0][k] = l
		return l.gl, l.width, l.asc
	}
	g.shaper.LayoutString(p, s)
	for gg, ok := g.shaper.NextGlyph(); ok; gg, ok = g.shaper.NextGlyph() {
		gl = append(gl, gg)
		width = max(width, (gg.X + gg.Advance).Ceil())
		asc = gg.Ascent.Ceil()
	}
	if g.shapes[0] == nil || len(g.shapes[0]) >= 2048 {
		g.shapes = [2]map[shapeKey]shapedLine{{}, g.shapes[0]}
	}
	g.shapes[0][k] = shapedLine{gl, width, asc}
	return gl, width, asc
}

// shapeKey is a line of UI text as laid out: the sidebar and dialogs show
// the same few hundred lines every frame.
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
//
//nolint:revive // argument-limit: place, size, weight, colour, text and width are what its ~40 callers each set
func (g *guiApp) drawText(gtx layout.Context, pt image.Point, size unit.Sp, weight font.Weight, c color.NRGBA, s string, maxW int) int {
	gl, w, asc := g.shape(gtx, size, weight, s, maxW)
	g.paintGlyphs(gtx, gl, image.Pt(pt.X, pt.Y+asc), c)
	return w
}

// drawTextMid draws one line vertically centred on pt.Y.
//
//nolint:revive // argument-limit: place, size, weight, colour, text and width are what its ~40 callers each set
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
	if g.liveBuf == nil {
		g.liveBuf = make(map[sessionRef]bool, len(list))
	}
	live := g.liveBuf // kept between frames: this runs on every one
	clear(live)
	for _, s := range list {
		live[s.ref()] = true
	}
	g.prunePanes(live)
	if g.selected.Name != "" && !live[g.selected] && !g.starting(g.selected) {
		g.selectReplacement(g.selected, live)
	}
}

// sourceFor is where folders are browsed for the machine a session is on.
func (g *guiApp) sourceFor(host string) sessionDirectorySource {
	if l := g.link.Load(); host != "" && l != nil && l.host == host {
		return l
	}
	return localDirectorySource{}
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
			g.copyText = &text // of copies between two frames, the last wins
			g.copyMu.Unlock()
			g.wake()
		}
		programCopyHook.Store(&hook)
	}
	g.copyMu.Lock()
	text := g.copyText
	g.copyText = nil
	failed := g.copyFailed
	g.copyFailed = nil
	g.copyMu.Unlock()
	if text != nil && g.systemCopy(*text) {
		text = nil
	}
	if text == nil {
		text = failed
	}
	if text != nil {
		gtx.Execute(clipboard.WriteCmd{Type: mimeText, Data: io.NopCloser(strings.NewReader(*text))})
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
