package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// lam talks to other machines with your ssh, as herdr does: your
// ~/.ssh/config, keys, agent, certificates, ProxyJump and the rest work as
// they do in a terminal. Every connection to a host goes through one shared
// master connection of lam's own (ControlMaster, kept for 10 minutes after
// the last use), so a password is typed once, in a pane running ssh, and
// every connection after that, reconnects included, reuses the login.

const sshControlPersist = "600" // seconds a master stays after its last use

var (
	sshBinaryOnce sync.Once
	sshBinaryPath string
)

// sshProgram is the ssh client lam runs.
const sshProgram = "ssh"

// sshBinary is the ssh your shell runs: the first one on the PATH your login
// shell builds, as `which ssh` in a terminal finds it. A window opened from
// the desktop has a shorter PATH than your terminal, and with two ssh
// programs (Apple's and Homebrew's, say) it would find the other one. lam's
// own PATH is the fallback when the shell cannot be asked.
func sshBinary() (string, error) {
	sshBinaryOnce.Do(func() {
		for _, dir := range filepath.SplitList(loginShellPATH()) {
			if dir == "" {
				continue
			}
			p := filepath.Join(dir, sshProgram)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				sshBinaryPath = p
				return
			}
		}
		sshBinaryPath, _ = exec.LookPath(sshProgram)
	})
	if sshBinaryPath == "" {
		return "", fmt.Errorf("ssh not found: install OpenSSH")
	}
	return sshBinaryPath, nil
}

var managedSSHMu sync.Mutex

// managedSSHArgs are the options that put an ssh command on lam's shared
// connection. The config lam writes includes yours and the system's, so
// their settings come first; lam's own control socket is always used, never
// one of yours, so lam does not stop or take over a master you started.
// Keepalives make the master give up on a dead link in about 15 seconds,
// which ends what it forwards; and it replaces a forwarded socket left over
// from a master that ended.
func managedSSHArgs() ([]string, error) {
	dir := filepath.Join(socketDir(), "ssh")
	var b strings.Builder
	if home, err := os.UserHomeDir(); err == nil {
		if user := filepath.Join(home, ".ssh", "config"); fileExists(user) {
			fmt.Fprintf(&b, "Include %s\n", sshConfigQuote(user))
		}
	}
	if fileExists("/etc/ssh/ssh_config") {
		b.WriteString("Include /etc/ssh/ssh_config\n")
	}
	cfg := filepath.Join(dir, "config")
	managedSSHMu.Lock()
	defer managedSSHMu.Unlock()
	if old, err := os.ReadFile(cfg); err != nil || string(old) != b.String() {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if err := writeFileAtomic(cfg, []byte(b.String()), 0o600); err != nil {
			return nil, err
		}
	}
	// Without a tty ssh marks its packets as bulk traffic (DSCP CS1), which
	// Wi-Fi puts in the background queue; this connection carries keystrokes.
	return []string{
		"-F", cfg,
		"-S", filepath.Join(dir, "%C"),
		"-o", "ControlMaster=auto",
		"-o", "ControlPersist=" + sshControlPersist,
		"-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=3",
		"-o", "IPQoS=af21",
		"-o", "StreamLocalBindUnlink=yes",
	}, nil
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func sshConfigQuote(path string) string {
	if strings.ContainsAny(path, " \t\"") {
		return `"` + strings.ReplaceAll(path, `"`, `\"`) + `"`
	}
	return path
}

// sshDestination is host as ssh takes it: lam's host:port spelling becomes
// -p port.
func sshDestination(host string) (args []string, dest string) {
	if t, err := parseSSHHost(host); err == nil && t.port != "" {
		if t.user != "" {
			t.hostname = t.user + "@" + t.hostname
		}
		return []string{"-p", t.port}, t.hostname
	}
	return nil, host
}

// sshLoginCommand is what a login pane runs: ssh on lam's shared connection,
// free to ask for a password, a passphrase or whether to trust the host, in
// the pane, where you answer it as in any terminal. When it is done the
// master stays, and lam connects through it.
// It runs the same ssh lam connects with, not whichever the pane's shell
// finds first: two ssh programs (Apple's and Homebrew's, say) read the same
// config differently.
func sshLoginCommand(host string) string {
	ssh, err := sshBinary()
	if err != nil {
		ssh = sshProgram
	}
	managed, _ := managedSSHArgs() // without them, plain ssh with your config
	args := append([]string{ssh}, managed...)
	port, dest := sshDestination(host)
	args = append(args, port...)
	args = append(args, "-o", "BatchMode=no", "-T", "--", dest, "true")
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return "printf 'Log in to %s; lam connects when this is done.\\n\\n' " + shellQuote(host) + " && " + strings.Join(quoted, " ")
}
