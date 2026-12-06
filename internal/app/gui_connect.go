//go:build gui

package app

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// Connecting to another machine: the host is reached with your ssh
// (ssh_managed.go), in the background; the window stays usable and the
// dialog shows the outcome. What ssh asks (a password, a new host key) is
// asked in a login pane running ssh itself.

// connectResult is a finished connection attempt, waiting for the UI goroutine.
type connectResult struct {
	id   int
	host string
	link *remoteLink
	err  error
}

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

// listAll is this machine's sessions and the connected host's. A host that
// cannot be read does not hide the local ones: its last listing stays, so
// nothing is torn down while the link comes back.
func (g *guiApp) listAll() ([]sessionInfo, error) {
	l := g.link.Load()
	type result struct {
		list []sessionInfo
		err  error
	}
	done := make(chan result, 1)
	if l != nil {
		go func() {
			list, err := l.List()
			done <- result{list, err}
		}()
	}
	list, err := localClient.List()
	if err != nil || l == nil {
		return list, err
	}
	res := <-done
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.link.Load() != l {
		return list, nil // replaced while reading
	}
	if res.err == nil {
		g.lastRemote = res.list
	}
	return append(list, g.lastRemote...), nil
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
	if g.win != nil {
		g.win.Invalidate()
	}
}

func (g *guiApp) openConnect() {
	d := dialog{kind: dlgConnect}
	d.field.set(g.settings.GUILastHost)
	g.dlg = d
}

// startConnect connects to host from the connect dialog. An empty host, or
// "local", goes back to this machine's own sessions.
func (g *guiApp) startConnect(host string) {
	host = strings.TrimSpace(host)
	d := &g.dlg
	if host == "" || host == "local" {
		g.connID++
		g.closeDialog()
		g.switchLink(nil)
		return
	}
	if err := validateSSHHost(host); err != nil {
		d.err = err.Error()
		return
	}
	g.connID++
	id := g.connID
	d.busy, d.err = true, ""
	go func() {
		link, err := connectRemote(host, g.watch.signal)
		g.mu.Lock()
		g.connRes = &connectResult{id: id, host: host, link: link, err: err}
		g.mu.Unlock()
		g.wake()
	}()
}

// pollConnect brings the result of a connection attempt into the interface.
// It runs at the start of each frame.
func (g *guiApp) pollConnect() {
	g.mu.Lock()
	res := g.connRes
	g.connRes = nil
	g.mu.Unlock()
	if res == nil {
		return
	}
	if res.id != g.connID || res.err != nil && g.dlg.kind != dlgConnect {
		// Cancelled, or failed with the dialog already closed.
		if res.err == nil {
			res.link.Close()
		} else if res.id == g.connID {
			g.say("Connect %s: %v", res.host, res.err)
		}
		return
	}
	if sshNeedsLogin(res.err) && g.loginTried != res.host {
		// ssh has a question (a password, a new host): it asks it in a pane.
		g.closeDialog()
		g.openSSHLogin(res.host)
		return
	}
	g.loginTried = ""
	if res.err != nil {
		g.dlg.busy, g.dlg.err = false, res.err.Error()
		return
	}
	g.closeDialog()
	g.settings.GUILastHost = res.host
	g.settings.GUIHosts = append([]string{res.host}, slices.DeleteFunc(slices.Clone(g.settings.GUIHosts), func(h string) bool { return h == res.host })...)
	if len(g.settings.GUIHosts) > 8 {
		g.settings.GUIHosts = g.settings.GUIHosts[:8]
	}
	saveSettings(g.settings)
	g.switchLink(res.link)
	g.sideHost = res.host
	go func() { // sessions there that ended with a reboot or a crash
		entries, err := res.link.Restorable()
		if err != nil || len(entries) == 0 {
			return
		}
		g.onUI(func() {
			if g.dlg.kind == dlgNone && g.link.Load() == res.link {
				g.dlg = dialog{kind: dlgRestore, restore: entries, restoreOn: res.link.lamClient}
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
			g.pending[ref] = time.Now()
			g.selectSession(ref)
			g.setFocus(focusMain)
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
		g.loginTried = l.host // a second refusal is reported, not asked again
		g.dlg = dialog{kind: dlgConnect}
		g.dlg.field.set(l.host)
		g.startConnect(l.host)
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
		for n := range g.attachFail {
			if n.Host == old.host {
				delete(g.attachFail, n)
			}
		}
		g.mu.Lock()
		if g.selected.Host == old.host {
			g.selected = sessionRef{}
		}
		g.mu.Unlock()
	}
	g.gen.Add(1) // a refresh of the old host in flight must not land
	g.link.Store(l)
	g.gen.Add(1)
	if old != nil {
		old.Close()
	}
	g.finishes.reset()
	g.mu.Lock()
	g.lastRemote = nil
	g.sessions = slices.DeleteFunc(slices.Clone(g.sessions), func(s sessionInfo) bool { return s.Host != "" })
	g.rowsVer.Add(1)
	g.mu.Unlock()
	switch {
	case l != nil:
		g.say("Connected to %s", l.host)
	case old != nil:
		g.say("Disconnected from %s", old.host)
	}
	go g.refreshSessions()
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
