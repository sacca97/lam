//go:build gui

package app

import (
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Connecting to another machine: the host is reached over SSH with lam's own
// client, so what ssh would ask on a terminal (an unknown host key, a key's
// passphrase, a password) is asked in a dialog. The connection is made in the
// background; the window stays usable and the dialog shows the outcome.

// sshAsk is a question the SSH client has for the person.
type sshAsk struct {
	id          int // the connection attempt asking
	title       string
	text        string
	yesNo       bool   // a yes/no question; otherwise a secret to type
	yesLabel    string // the yes button's text; "Trust" when empty
	canRemember bool   // offer to keep the answer in the keychain
	reply       chan sshAnswer
	answer      bool // replied already
}

type sshAnswer struct {
	remember bool
	text     string
	yes      bool
	cancel   bool
}

// connectResult is a finished connection attempt, waiting for the UI goroutine.
type connectResult struct {
	id       int
	host     string
	b        *sshSessionBackend
	err      error
	tailnet  string // the host's name when it is a machine of the tailnet
	autoTSUp bool   // the person said to turn Tailscale on without asking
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
	usedStored := new(atomic.Value) // the keychain account tried
	sshGlobalsMu.Lock()
	guiSSHOptions = func(unattended bool) SSHOptions { return g.sshOptions(id, unattended, usedStored) }
	sshGlobalsMu.Unlock()
	knownTailnet := append([]string(nil), g.settings.TailnetHosts...)
	autoUp := g.settings.TailscaleAutoUp
	go func() {
		tailnet, enableAuto, err := g.prepareTailnet(id, host, knownTailnet, autoUp)
		var b *sshSessionBackend
		if err == nil {
			b, err = newSSHSessionBackendKeysFirst(host)
		}
		if account, _ := usedStored.Load().(string); err != nil && account != "" && strings.Contains(err.Error(), "unable to authenticate") {
			vaultDelete(account) // the remembered password was refused: forget it
		}
		g.mu.Lock()
		g.connRes = &connectResult{id: id, host: host, b: b, err: err, tailnet: tailnet, autoTSUp: enableAuto}
		g.mu.Unlock()
		g.wake()
	}()
}

// prepareTailnet makes sure Tailscale can carry the connection when the host is
// on a tailnet: an offline peer is reported at once, and a stopped Tailscale is
// turned on, after asking unless the person allowed it before. It returns the
// host's name when it is a tailnet machine, so later connects know it even
// while Tailscale is off. Without Tailscale, or when its state cannot be read,
// it does nothing and the connection is tried as it is.
func (g *guiApp) prepareTailnet(id int, spec string, known []string, auto bool) (tailnet string, enableAuto bool, err error) {
	if !tailscaleInstalled() {
		return "", false, nil
	}
	name := hostnameOf(spec)
	isTailnet := looksTailnet(name) || slices.Contains(known, name)
	st, rerr := readTailscale()
	if rerr != nil {
		return "", false, nil
	}
	switch st.Backend {
	case "Running":
		if p, ok := st.peerFor(name); ok {
			if !p.Online {
				return name, false, fmt.Errorf("%s is offline in your tailnet", name)
			}
			return name, false, nil
		}
		return "", false, nil
	case "NeedsLogin", "NeedsMachineAuth":
		if isTailnet {
			return "", false, fmt.Errorf("Tailscale needs you to log in: open the Tailscale app, then connect again")
		}
		return "", false, nil
	}
	if !isTailnet {
		return "", false, nil
	}
	tailnet = name
	if !auto {
		a := g.ask(&sshAsk{
			id:       id,
			title:    "Tailscale is off",
			yesLabel: "Turn on",
			text:     name + " is on your tailnet, which needs Tailscale. Turn it on? lam will do this by itself next time.",
			yesNo:    true,
		})
		if a.cancel || !a.yes {
			return "", false, fmt.Errorf("Tailscale is off")
		}
		enableAuto = true
	}
	if err := tailscaleUp(); err != nil {
		return "", false, err
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s, err := readTailscale(); err == nil && s.Backend == "Running" {
			return tailnet, enableAuto, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return "", false, fmt.Errorf("Tailscale did not come up: open the Tailscale app to see why")
}

// sshOptions are the client's questions, asked in the window. They are called
// from the connecting goroutine and block until answered.
func (g *guiApp) sshOptions(id int, unattended bool, usedStored *atomic.Value) SSHOptions {
	// A remembered password, when there is one; public keys come first anyway.
	stored := func(user, host string) (string, bool) {
		if !vaultAvailable() {
			return "", false
		}
		account := vaultAccount(user, host)
		pw, ok := vaultLookup(account)
		if ok {
			usedStored.Store(account)
		}
		return pw, ok
	}
	if unattended {
		return SSHOptions{Password: func(user, host string) (string, error) {
			if pw, ok := stored(user, host); ok {
				return pw, nil
			}
			return "", fmt.Errorf("no remembered password")
		}}
	}
	return SSHOptions{
		ConfirmHost: func(host string, key ssh.PublicKey) (bool, error) {
			a := g.ask(&sshAsk{
				id:    id,
				title: "Unknown host",
				text:  fmt.Sprintf("%s has not been seen before. Its %s key fingerprint is %s. Trust it?", host, key.Type(), ssh.FingerprintSHA256(key)),
				yesNo: true,
			})
			if a.cancel {
				return false, fmt.Errorf("host key not confirmed")
			}
			return a.yes, nil
		},
		Passphrase: func(path string) ([]byte, error) {
			a := g.ask(&sshAsk{id: id, title: "Key passphrase", text: "Passphrase for " + path})
			if a.cancel {
				return nil, fmt.Errorf("no passphrase given")
			}
			return []byte(a.text), nil
		},
		Password: func(user, host string) (string, error) {
			if pw, ok := stored(user, host); ok {
				return pw, nil
			}
			a := g.ask(&sshAsk{id: id, title: "Password", text: fmt.Sprintf("Password for %s@%s. Your keys were not accepted, or none was found.", user, host), canRemember: vaultAvailable()})
			if a.cancel {
				return "", fmt.Errorf("no password given")
			}
			if a.remember {
				_ = vaultStore(vaultAccount(user, host), a.text)
			}
			return a.text, nil
		},
	}
}

func (g *guiApp) ask(a *sshAsk) sshAnswer {
	a.reply = make(chan sshAnswer, 1)
	g.mu.Lock()
	g.askReq = a
	g.mu.Unlock()
	g.wake()
	return <-a.reply
}

// answerAsk replies to the open question, once.
func (g *guiApp) answerAsk(a sshAnswer) {
	q := g.dlg.ask
	if q == nil || q.answer {
		return
	}
	q.answer = true
	q.reply <- a
}

// pollConnect brings questions and results from the connecting goroutine into
// the interface. It runs at the start of each frame.
func (g *guiApp) pollConnect() {
	g.mu.Lock()
	q, res := g.askReq, g.connRes
	g.askReq, g.connRes = nil, nil
	g.mu.Unlock()
	if q != nil {
		if q.id != g.connID || g.dlg.kind != dlgConnect {
			// An abandoned attempt, or something else is open: say no.
			q.answer = true
			q.reply <- sshAnswer{cancel: true}
		} else {
			g.askPrev = g.dlg
			g.dlg = dialog{kind: dlgAsk, ask: q}
		}
	}
	if res == nil {
		return
	}
	if res.id != g.connID || res.err != nil && g.dlg.kind != dlgConnect && g.dlg.kind != dlgAsk {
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
		if g.dlg.kind == dlgAsk {
			g.dlg = g.askPrev
		}
		g.dlg.busy, g.dlg.err = false, res.err.Error()
		return
	}
	g.closeDialog()
	g.settings.GUILastHost = res.host
	g.settings.GUIHosts = append([]string{res.host}, slices.DeleteFunc(slices.Clone(g.settings.GUIHosts), func(h string) bool { return h == res.host })...)
	if len(g.settings.GUIHosts) > 8 {
		g.settings.GUIHosts = g.settings.GUIHosts[:8]
	}
	if res.tailnet != "" && !slices.Contains(g.settings.TailnetHosts, res.tailnet) {
		g.settings.TailnetHosts = append(g.settings.TailnetHosts, res.tailnet)
	}
	if res.autoTSUp {
		g.settings.TailscaleAutoUp = true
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
	g.finishes.reset()
	g.mu.Lock()
	g.sessions = slices.DeleteFunc(slices.Clone(g.sessions), func(s sessionInfo) bool { return s.Host != "" })
	g.rowsVer.Add(1)
	g.mu.Unlock()
	if b != nil {
		if src, ok := b.(sessionDirectorySource); ok {
			go src.HomeDirectory()
		}
		if sb, ok := b.(*sshSessionBackend); ok && sb.builtin {
			g.say("Connected to %s with lam's own SSH client (ssh needed a password or to trust the host)", strings.TrimPrefix(b.Name(), "ssh:"))
		} else {
			g.say("Connected to %s", strings.TrimPrefix(b.Name(), "ssh:"))
		}
	} else {
		g.say("Disconnected from %s", oldHost)
	}
	go g.refreshSessions()
	g.wake()
}
