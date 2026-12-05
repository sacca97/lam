package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

// Older lams ran `lam daemon` as a login service (a systemd user unit or a
// launchd agent) to mark finished Claude sessions unread. The session server
// does that now, so the service is only taken away: by `lam daemon` itself,
// which is what an old service starts after an update, by
// `lam uninstall-service`, and by every update.

const (
	oldSystemdUnit  = "lam-daemon.service"
	oldLaunchdLabel = "com.lam.daemon"
)

func oldDaemonServicePath() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "linux":
		return filepath.Join(home, ".config", "systemd", "user", oldSystemdUnit)
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents", oldLaunchdLabel+".plist")
	}
	return ""
}

// removeOldDaemonService takes the daemon's service away, if there is one,
// and says whether there was. The file goes first: stopping the service may
// stop this very process, when the service is what ran it.
func removeOldDaemonService() bool {
	path := oldDaemonServicePath()
	if path == "" {
		return false
	}
	if _, err := os.Lstat(path); err != nil {
		return false
	}
	_ = os.Remove(path)
	switch runtime.GOOS {
	case "linux":
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		_ = exec.Command("systemctl", "--user", "reset-failed", oldSystemdUnit).Run()
		_ = exec.Command("systemctl", "--user", "stop", oldSystemdUnit).Run()
	case "darwin":
		_ = exec.Command("launchctl", "remove", oldLaunchdLabel).Run()
	}
	return true
}

// oldDaemonCmd is `lam daemon` and `lam uninstall-service`.
func oldDaemonCmd() {
	if removeOldDaemonService() {
		fmt.Println("Removed the lam daemon service; the lam server does its work now.")
	}
}

// writeUnreadMarker creates the unread marker without following a link someone
// left at that path in /tmp.
func writeUnreadMarker(name string) {
	f, err := os.OpenFile(fmt.Sprintf("/tmp/claude-unread-%s", name), os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err == nil {
		f.Close()
	}
}
