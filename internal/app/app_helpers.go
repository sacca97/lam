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

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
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
