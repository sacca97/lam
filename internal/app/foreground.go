package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// Every session is a terminal; what makes one an agent is the program in the
// foreground of its terminal, read from the pty's foreground process group.

// foregroundPID is the leader of the pty's foreground process group, or 0.
func foregroundPID(ptmx *os.File) int {
	if ptmx == nil {
		return 0
	}
	// Through SyscallConn: Fd would put the pty in blocking mode, and a
	// blocking pty's reader cannot be stopped for a handoff.
	raw, err := ptmx.SyscallConn()
	if err != nil {
		return 0
	}
	pgid := 0
	_ = raw.Control(func(fd uintptr) {
		if n, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP); err == nil {
			pgid = n
		}
	})
	return max(pgid, 0)
}

// interpreters run a program named by their first argument: `node .../bin/pi`
// is pi. So does a shell given a script, which is how a #! script runs.
var interpreters = []string{"node", "nodejs", "bun", "deno", "python", "python3", "ruby"}

// programName is what argv says the process is: the base name of the
// program, or of the script an interpreter runs.
func programName(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	name := strings.TrimPrefix(filepath.Base(argv[0]), "-") // a login shell is "-zsh"
	if slices.Contains(interpreters, name) || isShellProgram(name) && !slices.Contains(argv, "-c") {
		for _, a := range argv[1:] {
			if !strings.HasPrefix(a, "-") {
				return strings.TrimSuffix(strings.TrimSuffix(filepath.Base(a), ".js"), ".mjs")
			}
		}
	}
	return name
}

// commandLine is the command argv runs, as it would be typed: the program by
// its name (an interpreter's script by the script's), then its arguments,
// quoted where the shell would need it.
func commandLine(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	rest := argv[1:]
	name := strings.TrimPrefix(filepath.Base(argv[0]), "-")
	if program := programName(argv); program != name {
		for i, a := range argv[1:] {
			if !strings.HasPrefix(a, "-") {
				rest = argv[i+2:]
				break
			}
		}
		name = program
	}
	words := []string{name}
	for _, a := range rest {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\$`|&;<>()*?[]{}~#!") {
			a = shellQuote(a)
		}
		words = append(words, a)
	}
	return strings.Join(words, " ")
}

// foregroundProgram names the program in the foreground of the terminal and
// its process. A `sh -c` running a command list (how sessions start) leads
// its group without job control, so the program is the child it runs.
func foregroundProgram(ptmx *os.File) (pid int, name string) {
	group := foregroundPID(ptmx)
	if group == 0 {
		return 0, ""
	}
	pid = group
	for range 4 {
		argv := processArgv(pid)
		name = programName(argv)
		if !isShellProgram(name) || !slices.Contains(argv, "-c") {
			break
		}
		kids := groupChildren(group, pid)
		if len(kids) == 0 {
			break
		}
		pid = slices.Max(kids)
	}
	return pid, name
}

// isAgentProgram says whether a program name is one of the agents lam knows.
func isAgentProgram(name string) bool { return slices.Contains(supportedLaunchers, name) }

// isShellProgram says whether a program name is an interactive shell.
func isShellProgram(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "fish", "dash", "ksh", "tcsh", "csh", "nu", "elvish", "xonsh":
		return true
	}
	return false
}
