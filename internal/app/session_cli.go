package app

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

type cliSessionRequest struct {
	Provider string
	Path     string
	Name     string
	Command  []string
}

func parseSessionStartArgs(args []string) (cliSessionRequest, error) {
	var request cliSessionRequest
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--path", "--name":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return request, fmt.Errorf("%s requires a value", arg)
			}
			i++
			field, value := &request.Path, args[i]
			if arg == "--name" {
				field, value = &request.Name, strings.TrimSpace(value)
			}
			if *field != "" {
				return request, fmt.Errorf("%s specified more than once", arg[2:])
			}
			*field = value
		case "--cmd":
			if i+1 >= len(args) {
				return request, fmt.Errorf("--cmd requires a command")
			}
			request.Command = append(request.Command, args[i+1:]...)
			return request, nil
		default:
			if err := request.addPositional(arg); err != nil {
				return request, err
			}
		}
	}
	return request, nil
}

// addPositional takes an argument that is not an option: a provider or the path.
func (r *cliSessionRequest) addPositional(arg string) error {
	switch {
	case strings.HasPrefix(arg, "-"):
		return fmt.Errorf("unknown option %q", arg)
	case slices.Contains(supportedLaunchers, arg):
		if r.Provider != "" {
			return fmt.Errorf("provider specified more than once")
		}
		r.Provider = arg
	case r.Path != "":
		return fmt.Errorf("unexpected positional argument %q", arg)
	default:
		r.Path = arg
	}
	return nil
}

// startSessionCmd runs lam start (and its alias lam new) and returns the exit code.
func startSessionCmd(args []string) int {
	request, err := parseSessionStartArgs(args)
	if err != nil {
		return exitWith(2, fmt.Sprintf("lam start: %v\n%s", err, sessionStartUsage()))
	}
	created, err := createCLISession(request)
	if err != nil {
		return report(err, "lam start: ")
	}
	// The window opens on it: it was remembered as the session last selected.
	if launchGUI("gui") {
		fmt.Fprintf(os.Stderr, "started %s; opened the window\n", created.Name)
		return 0
	}
	fmt.Fprintf(os.Stderr, "started %s (lam attach %s)\n", created.Name, created.Name)
	return 0
}

func sessionStartUsage() string {
	return "Usage: lam start [PROVIDER] [PATH] [--name NAME] [--cmd ARG...]\n       lam new   (alias for lam start)\nCreates a persistent session and opens LAM focused on it. PATH defaults to the current directory. PROVIDER is optional; use --cmd to pass arguments to the provider or to run a generic command. --cmd consumes all remaining arguments."
}

func createCLISession(request cliSessionRequest) (sessionInfo, error) {
	path := request.Path
	if path == "" {
		path = "."
	}
	cwd, err := resolveDir(path)
	if err != nil {
		return sessionInfo{}, err
	}

	commandArgs := make([]string, 0, len(request.Command)+1)
	if request.Provider != "" {
		if !slices.Contains(supportedLaunchers, request.Provider) {
			return sessionInfo{}, fmt.Errorf("unsupported provider %q", request.Provider)
		}
		commandArgs = append(commandArgs, request.Provider)
	}
	commandArgs = append(commandArgs, request.Command...)
	shell := request.Provider == "" && len(request.Command) == 0
	command := sessionCommand(commandArgs)
	nameKind := kindSession
	if shell {
		nameKind = kindShell
	} else if request.Provider != "" {
		nameKind = request.Provider
	}

	name := strings.TrimSpace(request.Name)
	named := name != ""
	if !named {
		sessions, err := listSessionsWithError()
		if err != nil {
			return sessionInfo{}, fmt.Errorf("list sessions: %w", err)
		}
		name = generatedSessionName(nameKind, sessions)
	}
	if err := validSessionName(name); err != nil {
		return sessionInfo{}, err
	}
	if err := serverCreateNamed(name, cwd, command, named); err != nil {
		return sessionInfo{}, fmt.Errorf("create session: %w", err)
	}
	rememberSelectedSession(name)
	return sessionInfo{Name: name, CWD: cwd, Command: command, Named: named}, nil
}

func sessionCommand(args []string) string {
	if len(args) == 0 {
		return fallbackShellCommand
	}
	if len(args) == 1 {
		return args[0]
	}
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

// The kinds a generated session name starts with besides a launcher's name,
// and the launcher that starts a plain shell.
const (
	kindShell        = "shell"
	kindSession      = "session"
	launcherTerminal = "terminal"
)

// launcherSessionName names a session started with a launcher after the tool:
// claude, claude-1, claude-2. The folder is shown beside the name, so it is not
// part of it. A plain terminal is called "shell".
func launcherSessionName(launcher string, sessions []sessionInfo) string {
	if launcher == launcherTerminal {
		launcher = kindShell
	}
	return generatedSessionName(launcher, sessions)
}

// newShellSession starts a shell in dir on c's machine, named after the
// names in taken (shell, shell-1, ...). A name the list did not show as taken
// (a session that started meanwhile, or a list not loaded yet) is passed
// over for the next one.
func newShellSession(c *lamClient, taken []sessionInfo, dir string) (string, error) {
	taken = slices.Clone(taken)
	for range 64 {
		name := launcherSessionName(launcherTerminal, taken)
		err := c.Create(name, dir, fallbackShellCommand)
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			return name, err
		}
		taken = append(taken, sessionInfo{Name: name})
	}
	return "", fmt.Errorf("no free session name")
}

// generatedSessionName is kind, with -1, -2, ... added when a session of that
// name exists.
func generatedSessionName(kind string, sessions []sessionInfo) string {
	kind = sessionNameSlug(kind)
	if kind == "" {
		kind = kindSession
	}
	used := make(map[string]struct{}, len(sessions))
	for _, session := range sessions {
		used[session.Name] = struct{}{}
	}
	for suffix := 0; ; suffix++ {
		name := kind
		if suffix > 0 {
			name = fmt.Sprintf("%s-%d", kind, suffix)
		}
		if _, exists := used[name]; !exists {
			return name
		}
	}
}

func sessionNameSlug(value string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(value) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
