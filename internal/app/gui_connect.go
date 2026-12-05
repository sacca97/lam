//go:build gui

package app

import (
	"errors"
	"os"
	"slices"
	"time"

	"strings"
)

// Connecting to another machine: the host is reached with your ssh
// (ssh_managed.go), in the background; the window stays usable and the
// dialog shows the outcome. What ssh asks (a password, a new host key) is
// asked in a login pane running ssh itself.

// connectResult is a finished connection attempt, waiting for the UI goroutine.
type connectResult struct {
	id   int
	host string
	b    *sshSessionBackend
	err  error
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
		g.switchBackend(nil)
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
		b, err := newSSHSessionBackendKeysFirst(host)
		g.mu.Lock()
		g.connRes = &connectResult{id: id, host: host, b: b, err: err}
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
			go res.b.Close()
		} else if res.id == g.connID {
			g.say("Connect %s: %v", res.host, res.err)
		}
		return
	}
	var login *errSSHNeedsLogin
	if errors.As(res.err, &login) && g.loginTried != res.host {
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
	g.switchBackend(res.b)
	g.sideHost = res.host
}

// sshLogin is a pane where ssh asks what it needs to log in to a host; when
// its session ends the window connects through the login.
type sshLogin struct {
	host, session string
	listed        bool // the session showed up in the list
	started       time.Time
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
			g.login = &sshLogin{host: host, session: name, started: time.Now()}
			g.pending[name] = time.Now()
			g.selectSession(name)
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
	live := slices.ContainsFunc(g.allSessions(), func(s sessionInfo) bool { return s.Name == l.session })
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

// switchBackend connects the window to b as its remote host (nil leaves the
// current one). This machine's sessions stay where they are. The sessions on a
// host being left keep running; only this window's views of them are dropped.
func (g *guiApp) switchBackend(b SessionBackend) {
	if cur, _ := g.mb.Remote(); cur == b {
		return
	}
	_, oldHost := g.mb.Remote()
	g.sideHost = "" // a host connected next sets it again
	if oldHost != "" {
		for name := range g.panes {
			if strings.HasPrefix(name, hostPrefix(oldHost)) {
				g.dropPane(name)
			}
		}
		for n := range g.attachFail {
			if strings.HasPrefix(n, hostPrefix(oldHost)) {
				delete(g.attachFail, n)
			}
		}
		g.mu.Lock()
		if strings.HasPrefix(g.selected, hostPrefix(oldHost)) {
			g.selected = ""
		}
		g.mu.Unlock()
	}
	g.gen.Add(1) // a refresh of the old host in flight must not land
	old := g.mb.SetRemote(b)
	g.gen.Add(1)
	if c, ok := old.(interface{ Close() }); ok {
		go c.Close()
	}
	g.remote.Store(b != nil)
	if sb, ok := b.(*sshSessionBackend); ok && g.watch != nil {
		sb.Watch(g.watch.signal) // its changes arrive as this machine's do
	}
	g.finishes.reset()
	g.mu.Lock()
	g.sessions = slices.DeleteFunc(slices.Clone(g.sessions), func(s sessionInfo) bool { return s.Host != "" })
	g.rowsVer.Add(1)
	g.mu.Unlock()
	if b != nil {
		if src, ok := b.(sessionDirectorySource); ok {
			go src.HomeDirectory()
		}
		g.say("Connected to %s", strings.TrimPrefix(b.Name(), "ssh:"))
	} else {
		g.say("Disconnected from %s", oldHost)
	}
	go g.refreshSessions()
	g.wake()
}
