package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func stateDir() string {
	xdg := os.Getenv("XDG_STATE_HOME")
	if xdg == "" {
		home, _ := os.UserHomeDir()
		xdg = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(xdg, "lam")
}

var supportedLaunchers = []string{"claude", "codex", "opencode", "pi", "omp", "agy"}

func installedLaunchers() []string {
	launchers := make([]string, 0, len(supportedLaunchers))
	for _, launcher := range supportedLaunchers {
		if _, err := exec.LookPath(launcher); err == nil {
			launchers = append(launchers, launcher)
		}
	}
	return launchers
}

func orderedSupportedLaunchers(available []string) []string {
	set := make(map[string]struct{}, len(available))
	for _, launcher := range available {
		set[launcher] = struct{}{}
	}
	ordered := make([]string, 0, len(available))
	for _, launcher := range supportedLaunchers {
		if _, ok := set[launcher]; ok {
			ordered = append(ordered, launcher)
		}
	}
	return ordered
}

// autoApproveFlag is the launcher's automatic-approval mode (classifier /
// automatic review, still sandboxed or gated; never the "bypass everything" flags).
func autoApproveFlag(launcher string) string {
	if launcher == "codex" {
		return "--approve-for-me"
	}
	if launcher == "claude" {
		return "--permission-mode auto"
	}
	if launcher == "agy" {
		return "--mode auto"
	}
	return ""
}

func launcherCmd(launcher, prompt string) string {
	cmd := launcher
	if flags := autoApproveFlag(launcher); flags != "" {
		cmd += " " + flags
	}
	if prompt != "" {
		switch launcher {
		case "claude":
			cmd += " " + shellQuote(prompt)
		case "pi":
			cmd += " -- " + shellQuote(prompt)
		case "omp":
			cmd += " " + shellQuote(prompt)
		case "agy":
			cmd += " --prompt-interactive " + shellQuote(prompt)
		case "codex":
			cmd += " " + shellQuote(prompt)
		case "opencode":
			cmd += " --prompt " + shellQuote(prompt)
		}
	}
	return cmd
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func hasUnread(name string) bool {
	_, err := os.Stat(fmt.Sprintf("/tmp/claude-unread-%s", name))
	return err == nil
}

func clearUnread(name string) {
	if remote, ok := backend().(interface{ ClearUnread(string) error }); ok {
		_ = remote.ClearUnread(name)
		return
	}
	os.Remove(fmt.Sprintf("/tmp/claude-unread-%s", name))
}

// expandHomePath replaces a leading ~ or ~/ with the user's home directory.
func expandHomePath(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, path[1:]), nil
}

// resolveDir expands ~ and returns the absolute path of an existing directory.
func resolveDir(arg string) (string, error) {
	if expanded, err := expandHomePath(arg); err == nil {
		arg = expanded
	}
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", arg)
	}
	return abs, nil
}
