//go:build gui

package app

import (
	"os/exec"
	"testing"
	"time"
)

// lam ssh HOST opens the window and connects from inside it: a host ssh does
// not know yet is logged in to in a pane running ssh, since the process has
// no terminal of its own.
func TestGUIAutoConnectLogsInInAPane(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	useTestBackend(t)
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())
	t.Cleanup(func() { guiSSHOptions = nil })

	g := newGUIState()
	g.settings = defaultSettings()
	g.windowFocused = true
	g.autoConnect = "tester@" + srv.addr
	d := &guiDriver{t: t, g: g}
	d.frame()
	deadline := time.Now().Add(10 * time.Second)
	for g.login == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		d.frame()
	}
	if g.login == nil {
		t.Fatalf("no login pane: dialog %d, %q", g.dlg.kind, g.dlg.err)
	}
	if g.autoConnect != "" {
		t.Error("the connection must be started only once")
	}
}
