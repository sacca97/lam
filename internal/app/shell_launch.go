package app

import (
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const fallbackShellCommand = `exec "${SHELL:-/bin/sh}" -l -i`

func isFallbackShellCommand(command string) bool {
	return strings.TrimSpace(command) == fallbackShellCommand
}

func terminalWorkingDirectory(value string) string {
	if strings.HasPrefix(value, "file://") {
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "file" || u.Path == "" {
			return ""
		}
		return filepath.Clean(u.Path)
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	return ""
}

func processWorkingDirectory(pid int) string {
	if pid <= 0 {
		return ""
	}
	path, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "cwd"))
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}
	path = filepath.Clean(path)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return ""
	}
	return path
}

// processHasLiveChildren is used for the fallback shell's exit policy. A
// command started from the shell remains its child while it runs; a zombie no
// longer represents work that should keep the shell session alive.
func processHasLiveChildren(pid int) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	children, err := procChildren(pid)
	if err != nil {
		return false, err
	}
	for _, child := range children {
		if _, alive := procStatFields(child); alive {
			return true, nil
		}
	}
	return false, nil
}
