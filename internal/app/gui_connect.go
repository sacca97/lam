//go:build gui

package app

import (
	"fmt"
	"image"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// Connecting to another machine: the host is reached with your ssh
// (ssh_managed.go), in the background; the window stays usable and the
// dialog shows the outcome. What ssh asks (a password, a new host key) is
// asked in a login pane running ssh itself.

// remoteHost is the host connected, "" when none.
func (g *guiApp) remoteHost() string {
	if l := g.link.Load(); l != nil {
		return l.host
	}
	return ""
}

// clientFor is the server of a machine: this one's, or the host connected.
func (g *guiApp) clientFor(host string) (*lamClient, error) {
	if host == "" {
		return localClient, nil
	}
	if l := g.link.Load(); l != nil && l.host == host {
		return l.lamClient, nil
	}
	return nil, fmt.Errorf("not connected to %s", host)
}

// remoteListing is what a host has, as far as it said.
type remoteListing struct {
	pushedState
	err           error
	restOK, layOK bool
}

// listing reads what the host has, which takes a few round trips.
func (l *remoteLink) listing(restorable bool) (r remoteListing) {
	start := time.Now()
	last := l.lastPushed()
	// Which can be restored is read before which run: one restored in
	// between is then in one of the two, not dropped from its split as ended.
	if restorable || last != nil {
		var err error
		r.Restorable, err = l.Restorable()
		r.restOK = err == nil
	}
	r.Sessions, r.err = l.List()
	r.restOK = r.restOK && r.err == nil
	if r.err == nil {
		var err error
		r.Layouts, err = l.Layouts()
		r.layOK = err == nil // an older server keeps none
	}
	if r.restOK && r.layOK {
		st := r.pushedState
		l.asked(start, &st)
	}
	return r
}

// listSessionsOn reads both machines before the refresh commits either list.
// With restorable it also reads which sessions that ended each can restore.
// After an event, what the host sent stands for asking it.
func listSessionsOn(l *remoteLink, restorable, event bool) sessionListing {
	done := make(chan remoteListing, 1)
	if l != nil {
		if st := l.lastPushed(); event && st != nil {
			done <- remoteListing{pushedState: *st, restOK: restorable, layOK: true}
		} else {
			go func() { done <- l.listing(restorable) }()
		}
	}
	local, err := localClient.List()
	listing := sessionListing{local: local, err: err, layouts: map[string]layoutsState{}}
	if err == nil {
		listing.layouts[""] = readLayoutsFile()
	}
	if restorable {
		listing.restorable, listing.restorableOn = map[sessionRef]bool{}, map[string]bool{"": true}
		for _, e := range readManifest() { // the ones running are in it too
			listing.restorable[sessionRef{Name: e.Name}] = true
		}
	}
	if err != nil || l == nil {
		return listing
	}
	res := <-done
	listing.remote, listing.remoteErr, listing.remoteAsked = res.Sessions, res.err, true
	if res.layOK {
		listing.layouts[l.host] = res.Layouts
	}
	if restorable && res.restOK {
		listing.restorableOn[l.host] = true
		for _, e := range res.Restorable {
			listing.restorable[sessionRef{Host: l.host, Name: e.Name}] = true
		}
	}
	return listing
}

// stopAll stops sessions, each on its machine, and describes each failure.
func (g *guiApp) stopAll(sessions []sessionInfo) (failed []string) {
	for _, s := range sessions {
		c, err := g.clientFor(s.Host)
		if err == nil {
			err = c.killIdentity(s)
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", s.Name, err))
		}
	}
	return failed
}

// clearUnread takes a session's unread mark away, on its machine.
func (g *guiApp) clearUnread(name sessionRef) {
	if c, err := g.clientFor(name.Host); err == nil {
		_ = c.ClearUnread(name.Name)
	}
}

// wake redraws the window after something happened off the UI goroutine.
func (g *guiApp) wake() {
	g.dirty.Store(true)
	if g.win != nil {
		g.win.Invalidate()
	}
}

// connectDialog connects to a host; while it is open it shows the attempt
// under way.
type connectDialog struct {
	dialogFrame
	field      textField
	err        string
	dialing    bool // an attempt is under way; closing the dialog drops it
	afterLogin bool // the host was just logged in to in a pane: if ssh still asks, it is said
}

func (g *guiApp) openConnect() {
	d := &connectDialog{}
	d.field.set(g.settings.GUILastHost)
	g.overlay = d
}

// connectTo connects to host as the connect dialog does, in the dialog.
func (g *guiApp) connectTo(host string) *connectDialog {
	d := &connectDialog{}
	d.field.set(host)
	g.overlay = d
	d.connect(g, host)
	return d
}

func (d *connectDialog) layout(g *guiApp, gtx layout.Context) {
	ok, hint := "Connect", "user@host, or a ~/.ssh/config alias"
	if d.dialing {
		ok, hint = "", "Connecting…"
	}
	host := g.remoteHost()
	bannerH := 0
	if host != "" {
		bannerH = gtx.Dp(48)
	}
	labelH := gtx.Dp(20)
	fieldH := gtx.Dp(38)
	totalH := bannerH + labelH + fieldH + gtx.Dp(8) + d.savedHostsHeight(g, gtx)

	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Connect to a machine", ok: ok, cancel: "Close", note: d.err,
		contentH: totalH,
		onOK:     func() { d.confirm(g) },
		content: func(at image.Point, w int, _ image.Rectangle) {
			y := at.Y
			if host != "" {
				br := image.Rect(at.X, y, at.X+w, y+gtx.Dp(38))
				g.surface(gtx, br, radMd, g.th.Surface, g.th.Border)
				cy := (br.Min.Y + br.Max.Y) / 2
				dotR := gtx.Dp(4)
				dot := image.Rect(br.Min.X+gtx.Dp(12)-dotR, cy-dotR, br.Min.X+gtx.Dp(12)+dotR, cy+dotR)
				paint.FillShape(gtx.Ops, g.th.Accent, clip.UniformRRect(dot, dotR).Op(gtx.Ops))
				if !d.dialing {
					dw, hit := g.button(gtx, clickID{name: "disconnect-host"}, "Disconnect", image.Pt(br.Max.X-gtx.Dp(6), cy), true, btnSecondary)
					if hit {
						g.closeDialog()
						g.switchLink(nil)
						return
					}
					g.drawTextMid(gtx, image.Pt(br.Min.X+gtx.Dp(24), cy), g.th.SmallSize, font.Medium, g.th.Text, "Connected to "+host, max(1, br.Dx()-dw-gtx.Dp(38)))
				} else {
					g.drawTextMid(gtx, image.Pt(br.Min.X+gtx.Dp(24), cy), g.th.SmallSize, font.Medium, g.th.Text, "Connected to "+host, max(1, br.Dx()-gtx.Dp(32)))
				}
				y += bannerH
			}
			g.drawTextMid(gtx, image.Pt(at.X+gtx.Dp(2), y+gtx.Dp(8)), g.th.TinySize, font.Medium, g.th.TextDim, "SSH host", w)
			y += labelH
			g.drawField(gtx, image.Rect(at.X, y, at.X+w, y+fieldH), &d.field, hint, d.dialing)
			y += fieldH + gtx.Dp(8)
			d.layoutSavedHosts(g, gtx, at.X, y, w)
		},
	})
}

func (d *connectDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	switch {
	case isEnter(ev):
		d.confirm(g)
	case d.dialing:
	case d.field.key(ev):
		d.err = ""
	}
}

func (d *connectDialog) text(_ *guiApp, s string) {
	if !d.dialing {
		d.field.insert(s)
		d.err = ""
	}
}

func (d *connectDialog) confirm(g *guiApp) {
	if !d.dialing {
		d.connect(g, d.field.String())
	}
}

const maxSavedHostRows = 6

// savedHostsHeight is the room the saved hosts take in the dialog.
func (d *connectDialog) savedHostsHeight(g *guiApp, gtx layout.Context) int {
	n := min(len(g.settings.GUIHosts), maxSavedHostRows)
	if d.dialing || n == 0 {
		return 0
	}
	return gtx.Dp(26) + n*gtx.Dp(listRowH)
}

// layoutSavedHosts lists the hosts connected to before: a click connects,
// the × forgets. It is also the way to reach a host whose tab did not fit in
// the sidebar.
func (d *connectDialog) layoutSavedHosts(g *guiApp, gtx layout.Context, x, y, w int) {
	if d.savedHostsHeight(g, gtx) == 0 {
		return
	}
	g.sectionLabel(gtx, image.Pt(x+gtx.Dp(rowInset), y+gtx.Dp(13)), "Saved hosts", w)
	y += gtx.Dp(26)
	for i, host := range slices.Clone(g.settings.GUIHosts[:min(len(g.settings.GUIHosts), maxSavedHostRows)]) {
		r := image.Rect(x, y+i*gtx.Dp(listRowH), x+w, y+(i+1)*gtx.Dp(listRowH))
		c := g.clickable(clickID{name: "saved-host", ref: sessionRef{Host: host}})
		if c.Clicked(gtx) {
			d.field.set(host)
			d.connect(g, host)
			return
		}
		clickArea(gtx, c, r, func(gtx layout.Context) {
			g.rowBackground(gtx, r.Size(), false, c.Hovered())
			pointer.CursorPointer.Add(gtx.Ops)
		})
		is := iconSizeSmall(gtx)
		drawIcon(gtx, icServer, image.Pt(r.Min.X+gtx.Dp(rowInset)+is/2, r.Min.Y+r.Dy()/2), is, g.th.TextDim)
		g.drawTextMid(gtx, image.Pt(r.Min.X+gtx.Dp(rowInset)+is+gtx.Dp(10), r.Min.Y+r.Dy()/2), g.th.UISize, font.Normal, g.th.Text, host, r.Dx()-gtx.Dp(80))
		xr := image.Rect(r.Max.X-gtx.Dp(30), r.Min.Y+gtx.Dp(3), r.Max.X-gtx.Dp(4), r.Max.Y-gtx.Dp(3))
		if g.iconButton(gtx, clickID{name: "forget-host", ref: sessionRef{Host: host}}, xr, "Forget "+host, false, iconSmall(icX)) {
			g.forgetHost(host)
			return
		}
	}
}

// connect connects to host. An empty host, or "local", goes back to this
// machine's own sessions.
func (d *connectDialog) connect(g *guiApp, host string) {
	host = strings.TrimSpace(host)
	if host == "" || host == "local" {
		g.closeDialog()
		g.switchLink(nil)
		return
	}
	if err := validateSSHHost(host); err != nil {
		d.err = err.Error()
		return
	}
	d.dialing, d.err = true, ""
	go func() {
		link, err := connectRemote(host, g.watch.signal)
		g.onUI(func() { d.connected(g, host, link, err) })
	}()
}

// connected brings the outcome of an attempt into the window.
func (d *connectDialog) connected(g *guiApp, host string, link *remoteLink, err error) {
	if g.overlay != d || !d.dialing { // cancelled
		if err == nil {
			link.Close()
		}
		return
	}
	d.dialing = false
	switch {
	case serverStale(err):
		g.closeDialog()
		g.markStale(host, true)
		g.offerServerRestart(host)
		return
	case sshNeedsLogin(err) && !d.afterLogin:
		// ssh has a question (a password, a new host): it asks it in a pane.
		g.closeDialog()
		g.openSSHLogin(host)
		return
	case hostLacksLam(err):
		g.overlay = &installLamDialog{host: host}
		return
	case err != nil:
		d.err = err.Error()
		return
	}
	g.closeDialog()
	g.settings.GUILastHost = host
	g.settings.GUIHosts = append([]string{host}, slices.DeleteFunc(slices.Clone(g.settings.GUIHosts), func(h string) bool { return h == host })...)
	if len(g.settings.GUIHosts) > 8 {
		g.settings.GUIHosts = g.settings.GUIHosts[:8]
	}
	saveSettings(g.settings)
	g.switchLink(link)
	g.sideHost = host
	go func() { // sessions there that ended with a reboot or a crash
		entries, err := link.Restorable()
		if err != nil || len(entries) == 0 {
			return
		}
		g.onUI(func() {
			if g.link.Load() == link {
				g.restoreAll(entries, link.lamClient)
			}
		})
	}()
}

// sshLogin is a pane where ssh asks what it needs to log in to a host; when
// its session ends the window connects through the login.
type sshLogin struct {
	host    string
	session sessionRef
	listed  bool // the session showed up in the list
	started time.Time
}

// openSSHLogin starts a session on this machine running ssh to host, free to
// ask, and shows it: you log in there, with ssh itself, as in a terminal.
func (g *guiApp) openSSHLogin(host string) {
	taken := g.sessionsOn("")
	home, _ := os.UserHomeDir()
	go func() {
		name := generatedSessionName("ssh "+host, taken)
		err := newSession(name, home, sshLoginCommand(host))
		g.onUI(func() {
			if err != nil {
				g.say("Log in to %s: %v", host, err)
				return
			}
			ref := sessionRef{Name: name}
			g.login = &sshLogin{host: host, session: ref, started: time.Now()}
			g.panes[ref] = &paneStarting{time.Now()}
			g.selectSession(ref)
			g.keyboardToPane()
			g.say("Log in to %s in this pane; lam connects when it is done", host)
			g.refreshAsync()
		})
	}()
}

// watchSSHLogin connects once the login pane's session has ended. It runs at
// the start of each frame.
func (g *guiApp) watchSSHLogin() {
	l := g.login
	if l == nil {
		return
	}
	live := slices.ContainsFunc(g.allSessions(), func(s sessionInfo) bool { return s.ref() == l.session })
	switch {
	case live:
		l.listed = true
	case l.listed || time.Since(l.started) > 10*time.Second:
		g.login = nil
		g.connectTo(l.host).afterLogin = true // a second refusal is reported, not asked again
	}
}

// switchLink connects the window to l's host (nil leaves the current one).
// This machine's sessions stay where they are. The sessions on a host being
// left keep running; only this window's views of them are dropped.
func (g *guiApp) switchLink(l *remoteLink) {
	old := g.link.Load()
	if old == l {
		return
	}
	g.sideHost = "" // a host connected next sets it again
	if old != nil {
		for name := range g.panes {
			if name.Host == old.host {
				g.dropPane(name)
			}
		}
		g.mu.Lock()
		if g.selected.Host == old.host {
			g.selected = sessionRef{}
		}
		g.mu.Unlock()
	}
	if old != nil {
		// What it was last told is forgotten: connected again, its own
		// splits are shown, not what was left here meanwhile.
		delete(g.sync.known, old.host)
	}
	g.refreshMu.Lock()
	g.gen.Add(1) // a refresh of the old host in flight must not land
	g.link.Store(l)
	if l != nil {
		g.offerDrafts(l.host)
	}
	g.finishes.reset()
	g.lastRemote, g.remoteListErr = nil, ""
	g.mu.Lock()
	g.sessions = slices.DeleteFunc(slices.Clone(g.sessions), func(s sessionInfo) bool { return s.Host != "" })
	if old != nil && g.restorableOn[old.host] {
		// Its sessions leave the list, not their splits: which ended is no
		// longer known there until it is connected again.
		on := maps.Clone(g.restorableOn)
		delete(on, old.host)
		g.restorableOn = on
	}
	g.mu.Unlock()
	g.refreshMu.Unlock()
	if old != nil {
		old.Close()
	}
	switch {
	case l != nil:
		g.say("Connected to %s", l.host)
	case old != nil:
		g.say("Disconnected from %s", old.host)
	}
	g.refreshAsync()
	g.wake()
}

// linkUp is whether the machine is reachable now: this one always is.
func (g *guiApp) linkUp(host string) bool {
	if host == "" {
		return true
	}
	l := g.link.Load()
	if l == nil || l.host != host {
		return false
	}
	_, up := l.State().(*linkUp)
	return up
}

// restartServerOn restarts the lam server of a machine ("" for this one) and
// says how it went; a variable for tests.
var restartServerOn = func(host string) (string, error) {
	if host == "" {
		r, err := restartServer()
		return restartSummary(r), err
	}
	return restartRemoteServer(host)
}

// machineName is what a machine is called in messages.
func (g *guiApp) machineName(host string) string {
	if host == "" {
		return g.hostLabel()
	}
	return host
}

// markStale notes whether the server of host must be restarted, and reports
// whether it just became so: the restart is offered once each time.
func (g *guiApp) markStale(host string, stale bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, was := g.staleServers[host]
	switch {
	case stale == was:
		return false
	case stale:
		if g.staleServers == nil {
			g.staleServers = map[string]struct{}{}
		}
		g.staleServers[host] = struct{}{}
	default:
		delete(g.staleServers, host)
	}
	return stale
}

// noteStaleServers offers to restart a server found stale by a refresh: this
// machine's, as its listing failed with err, or the host's, as its link
// stopped.
func (g *guiApp) noteStaleServers(link *remoteLink, err error) {
	if g.markStale("", serverStale(err)) {
		g.onUI(func() { g.offerServerRestart("") })
	}
	if link == nil {
		return
	}
	st, stopped := link.State().(*linkStopped)
	if g.markStale(link.host, stopped && serverStale(st.Err)) {
		g.onUI(func() { g.offerServerRestart(link.host) })
	}
}

// offerServerRestart says that the server of host is from another lam
// version, with a button that asks to restart it.
func (g *guiApp) offerServerRestart(host string) {
	g.sayAction(&toastAction{"Restart server", func() { g.overlay = &restartServerDialog{host: host} }},
		"The lam server on %s is from another lam version", g.machineName(host))
}

// restarted brings the outcome of a server restart into the window, and
// connects to the host again.
func (g *guiApp) restarted(host, summary string, err error) {
	g.markStale(host, false) // one still stale is offered again
	if err != nil {
		g.say("Restart the lam server on %s: %v", g.machineName(host), err)
	} else {
		g.say("%s: %s", g.machineName(host), summary)
	}
	if host != "" {
		if l := g.link.Load(); l != nil && l.host == host {
			l.Reconnect()
		} else if err == nil {
			g.connectTo(host)
		}
	}
	g.refreshAsync()
}

// noteRemoteListing says once why the connected host's sessions cannot be
// listed, while its link is up; the host row's tooltip keeps saying it.
func (g *guiApp) noteRemoteListing(listing sessionListing) {
	if !listing.remoteAsked {
		return
	}
	msg := ""
	if listing.remoteErr != nil {
		msg = listing.remoteErr.Error()
	}
	if msg == g.remoteListErr {
		return
	}
	g.remoteListErr = msg
	if l := g.link.Load(); l != nil && msg != "" {
		if _, up := l.State().(*linkUp); up {
			g.onUI(func() { g.say("Cannot list the sessions on %s: %s", l.host, msg) })
		}
	}
}
