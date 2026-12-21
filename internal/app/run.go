package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// version is set at build time via -ldflags.
var version = "dev"

// Run executes the LAM command line interface and returns its exit code.
// sshSubcommand is `lam ssh HOST`, which opens the host in a window.
const sshSubcommand = "ssh"

func Run() int {
	enterLoginEnvironment()
	// An older lam's daemon service goes whenever lam runs: it would keep
	// lam listed among the login and background items.
	go removeOldDaemonService()
	// Started as lam-gui (the GUI build's name, as a desktop launcher runs it):
	// open the window. With arguments it is an ordinary lam, so session hosts
	// it spawns from its own executable keep working.
	if (strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "lam-gui" && (len(os.Args) == 1 || os.Args[1] == sshSubcommand)) || launchedAsApp() {
		guiCmd(os.Args[1:]) // lam-gui, or lam-gui ssh HOST
		return 0
	}
	if len(os.Args) > 1 {
		if code, ok := runSubcommand(os.Args[1], os.Args[2:]); ok {
			return code
		}
	}
	return openWindow(os.Args[1:])
}

// runSubcommand runs the subcommand cmd; ok is false when cmd is not one.
func runSubcommand(cmd string, args []string) (code int, ok bool) {
	switch cmd {
	case "daemon", "uninstall-service":
		// Left from older lams: both take the old daemon service away.
		oldDaemonCmd()
	case "update":
		return report(updateCmd(args), "lam update: "), true
	case "server":
		return serverCmd(args), true
	case "attach":
		if len(args) > 1 {
			return exitWith(2, "usage: lam attach [SESSION]"), true
		}
		return report(attachCmd(args), "  Error: "), true
	case "ls", "ps", "list", "tail", "send":
		verbs := map[string]func([]string) error{"ls": lsCmd, "ps": psCmd, "list": psCmd, "tail": tailCmd, "send": sendCmd}
		return report(verbs[cmd](args), "lam "+cmd+": "), true
	case "restore":
		return report(restoreCmd(args), "lam restore: "), true
	case "gui":
		guiCmd(args)
	case "start", "new":
		return startSessionCmd(args), true
	case sshSubcommand:
		return sshWindowCmd(args), true
	case "remote":
		// What `lam ssh` runs on the host: its server, and where it listens.
		if len(args) != 0 {
			return exitWith(2, "usage: lam remote (run by `lam ssh` on the remote host)"), true
		}
		err := remoteCmd(os.Stdout)
		if serverStale(err) {
			return exitWith(staleServerExit, "remote: "+err.Error()), true
		}
		return report(err, "remote: "), true
	default:
		return 0, false
	}
	return 0, true
}

// serverCmd is `lam server [--takeover | --restart | --upgrade]`. With no
// flag, or --takeover, it is the internal process that owns every session
// (see server.go); --restart and --upgrade act on the one running
// (server_restart.go).
func serverCmd(args []string) int {
	flag := ""
	if len(args) == 1 {
		flag = args[0]
	}
	switch {
	case len(args) > 1:
	case flag == "--restart":
		r, err := restartServer()
		if err != nil {
			return report(err, "lam server: ")
		}
		fmt.Println(restartSummary(r))
		return 0
	case flag == "--upgrade":
		if note := upgradeServerNote(); note != "" {
			fmt.Println(note)
		}
		return 0
	case flag == "" || flag == "--takeover":
		err := runServer(flag == "--takeover")
		if errors.Is(err, errServerCurrent) {
			err = nil
		}
		return report(err, "  Error: ")
	}
	return exitWith(2, "usage: lam server [--restart | --upgrade]")
}

// sshWindowCmd is `lam ssh HOST`: a window on the host's sessions.
func sshWindowCmd(args []string) int {
	if len(args) == 2 && args[0] == "setup" {
		return report(sshSetupCmd(args[1]), "lam ssh setup: ")
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return exitWith(2, "usage: lam ssh <host> | lam ssh setup <host>")
	}
	if !launchGUI("gui", sshSubcommand, args[0]) {
		return exitWith(1, noWindowMessage())
	}
	fmt.Fprintf(os.Stderr, "opened %s in a window\n", args[0])
	return 0
}

// openWindow takes lam's flags and opens the window detached, so the
// terminal is free again. New sessions start in the folder given, which the
// window inherits as its own.
func openWindow(args []string) int {
	startDir := ""
	for _, arg := range args {
		switch {
		case arg == "--version" || arg == "-v":
			fmt.Println("lam", version)
			return 0
		case arg == "--help" || arg == "-h":
			printHelp()
			return 0
		case !strings.HasPrefix(arg, "-") && startDir == "":
			dir, err := resolveDir(arg)
			if err != nil {
				return report(err, "  Error: ")
			}
			startDir = dir
		default:
			return exitWith(2, fmt.Sprintf("unknown option %q (lam --help)", arg))
		}
	}
	if startDir != "" {
		if err := os.Chdir(startDir); err != nil {
			return report(err, "  Error: ")
		}
	}
	if !launchGUI("gui") {
		return exitWith(1, noWindowMessage())
	}
	return 0
}

// report prints err after prefix and returns exit code 1; without an error it returns 0.
func report(err error, prefix string) int {
	if err == nil {
		return 0
	}
	return exitWith(1, prefix+err.Error())
}

// exitWith prints msg on stderr and returns code.
func exitWith(code int, msg string) int {
	fmt.Fprintln(os.Stderr, msg)
	return code
}

// noWindowHere is what lam says where it cannot open its window: in an SSH
// login, on a machine without a desktop, or in a build without the window.
const noWindowHere = "lam: no window can open here: there is no display.\n" +
	"From a machine with a desktop, `lam ssh HOST` shows this machine's sessions; here,\n" +
	"`lam ls`, `lam attach SESSION` and `lam start` work in the terminal."

// noWindowBuilt is for a desktop where this lam has no window built in.
const noWindowBuilt = "lam: this lam was built without its window.\n" +
	"Install the build with the window:\n" +
	"  curl -fsSL https://raw.githubusercontent.com/sacca97/lam/main/install.sh | LAM_DESKTOP=1 bash\n" +
	"or from source, `make install`. Meanwhile `lam ls`, `lam attach SESSION` and `lam start` work in the terminal."

// noWindowMessage says why the window did not open.
func noWindowMessage() string {
	if haveDisplay() && guiExecutable() == "" && macAppBundle() == "" {
		return noWindowBuilt
	}
	return noWindowHere
}

func printHelp() {
	fmt.Println("Usage: lam [dir] [flags]   (opens the window)")
	fmt.Println()
	fmt.Println("Arguments:")
	fmt.Println("  dir                 Folder new sessions open in (default: current directory)")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  update [--check] [VERSION]  Install the latest GitHub release (checksum verified)")
	fmt.Println("  attach [SESSION]    Attach to a session (Ctrl+Space or Ctrl+\\ detaches); with no argument, the only or last-selected session; '.' means the session in this directory")
	fmt.Println("  start [PROVIDER] [PATH] [--name NAME] [--cmd ARG...]")
	fmt.Println("                      Create a session and open the window on it; provider defaults to shell")
	fmt.Println("  new                 Alias for start; accepts the same arguments")
	fmt.Println("  ls [--json]         List sessions (name and directory, or JSON)")
	fmt.Println("  ps [--json]         List sessions with state, PID, age and directory (list is an alias)")
	fmt.Println("  tail <session> [-f] Print session scrollback and screen as plain text")
	fmt.Println("  send <session> <text>  Type text into a session and press Enter")
	fmt.Println("  restore [--list]    Reopen sessions that ended with a reboot or crash, resuming their agents")
	fmt.Println("  server --restart    Restart the lam server (one from another lam version) and bring its sessions back")
	fmt.Println("  server --upgrade    Have this lam take the running server over, if it can; else say how to restart it")
	fmt.Println("  gui                 Open the window and stay attached to this terminal")
	fmt.Println("  ssh <host>          Open the window for sessions on an SSH host")
	fmt.Println("  ssh setup <host>    Install lam on an SSH host, in ~/.local/bin")
	fmt.Println()
	fmt.Println("Flags:")
	fmt.Println("  --version           Print version and exit")
}
