package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// launchedAsApp says the program was started as the macOS app, by Finder, the
// Dock, Spotlight or open(1), and not from a terminal: it lives in an app
// bundle, its parent is launchd, and it was given nothing but what the window
// takes (lam ssh HOST). The command line tool inside the bundle, run from a
// shell, and the session hosts it starts, are none of these.
func launchedAsApp() bool {
	if runtime.GOOS != "darwin" || os.Getppid() != 1 {
		return false
	}
	if len(os.Args) > 1 && os.Args[1] != sshSubcommand {
		return false
	}
	exe, err := os.Executable()
	return err == nil && strings.Contains(exe, ".app/Contents/MacOS/")
}

var envLine = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

// enterLoginEnvironment gives the macOS app the environment of the user's login
// shell. Started from Finder or Spotlight it has launchd's bare one: no PATH
// from the shell profile, so no ssh agent, tailscale or agents. It reads the
// environment in place rather than starting the program again through the
// shell, because a process that was replaced that way is no longer recognised
// as the app (generic Dock icon, no notifications). Variables already set win.
// LAM_LOGIN_ENV marks it done for the session hosts the app starts.
func enterLoginEnvironment() {
	if os.Getenv("LAM_LOGIN_ENV") != "" || !launchedAsApp() {
		return
	}
	os.Setenv("LAM_LOGIN_ENV", "1")
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	// A profile that loads nvm or conda takes a second or two. The last
	// answer is used at once, and the shell is asked again in the background
	// for anything new; a stale or missing one is waited for.
	if env, ok := cachedLoginEnv(shell); ok {
		applyLoginEnv(env)
		go func() {
			if env, err := readLoginEnv(shell); err == nil {
				applyLoginEnv(env)
			}
		}()
		return
	}
	if env, err := readLoginEnv(shell); err == nil {
		applyLoginEnv(env)
	}
}

// loginEnvMaxAge is how old a remembered login environment may be and still
// be used without waiting for the shell.
const loginEnvMaxAge = 7 * 24 * time.Hour

func loginEnvCacheFile() string { return filepath.Join(stateDir(), "login-env") }

// cachedLoginEnv is the environment the shell gave last time. The file is
// readable by you only: a profile may export tokens.
func cachedLoginEnv(shell string) (string, bool) {
	st, err := os.Stat(loginEnvCacheFile())
	if err != nil || time.Since(st.ModTime()) > loginEnvMaxAge {
		return "", false
	}
	data, err := os.ReadFile(loginEnvCacheFile())
	if err != nil {
		return "", false
	}
	first, env, ok := strings.Cut(string(data), "\n")
	return env, ok && first == shell
}

// readLoginEnv runs the login shell for its environment, and remembers it.
func readLoginEnv(shell string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", "/usr/bin/env")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	if os.MkdirAll(stateDir(), 0o755) == nil {
		_ = writeFileAtomic(loginEnvCacheFile(), []byte(shell+"\n"+string(out)), 0o600)
	}
	return string(out), nil
}

// applyLoginEnv sets what env has that this process lacks; PATH is merged.
func applyLoginEnv(env string) {
	for line := range strings.SplitSeq(env, "\n") {
		m := envLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		switch name := m[1]; name {
		case "PATH":
			os.Setenv("PATH", mergePATH(os.Getenv("PATH"), strings.Split(m[2], ":")))
		case "PWD", "OLDPWD", "SHLVL", "_":
		default:
			if _, set := os.LookupEnv(name); !set {
				os.Setenv(name, m[2])
			}
		}
	}
}
