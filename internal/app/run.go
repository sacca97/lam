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

// Run executes the LAM command line interface.
func Run() {
	enterLoginEnvironment()
	// lam-tui is lam with the terminal interface as its default.
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "lam-tui" {
		os.Setenv("LAM_UI", "tui")
	}
	// Started as lam-gui (the GUI build's name, as a desktop launcher runs it):
	// open the window. With arguments it is an ordinary lam, so session hosts
	// it spawns from its own executable keep working.
	if (strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "lam-gui" && (len(os.Args) == 1 || os.Args[1] == "ssh")) || launchedAsApp() {
		guiCmd(os.Args[1:]) // lam-gui, or lam-gui ssh HOST
		return
	}
	// Subcommands
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "daemon":
			runDaemon()
			return
		case "install-service":
			if err := installService(); err != nil {
				fmt.Fprintf(os.Stderr, "  Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "uninstall-service":
			if err := uninstallService(); err != nil {
				fmt.Fprintf(os.Stderr, "  Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "update":
			if err := updateCmd(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "lam update: %v\n", err)
				os.Exit(1)
			}
			return
		case "host":
			// Internal: runs one session's host process (see host.go).
			if len(os.Args) != 5 {
				fmt.Fprintln(os.Stderr, "usage: lam host <name> <cwd> <command>")
				os.Exit(2)
			}
			if err := runHost(os.Args[2], os.Args[3], os.Args[4]); err != nil {
				fmt.Fprintf(os.Stderr, "  Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "server":
			// Internal: the process that owns every session (see server.go).
			takeover := len(os.Args) == 3 && os.Args[2] == "--takeover"
			if len(os.Args) > 3 || len(os.Args) == 3 && !takeover {
				fmt.Fprintln(os.Stderr, "usage: lam server [--takeover]")
				os.Exit(2)
			}
			if err := runServer(takeover); err != nil && !errors.Is(err, errServerCurrent) {
				fmt.Fprintf(os.Stderr, "  Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "attach":
			if len(os.Args) != 2 && len(os.Args) != 3 {
				fmt.Fprintln(os.Stderr, "usage: lam attach [SESSION]")
				os.Exit(2)
			}
			if err := attachCmd(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "  Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "ls", "ps", "list", "tail", "send":
			verbs := map[string]func([]string) error{"ls": lsCmd, "ps": psCmd, "list": psCmd, "tail": tailCmd, "send": sendCmd}
			if err := verbs[os.Args[1]](os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "lam %s: %v\n", os.Args[1], err)
				os.Exit(1)
			}
			return
		case "forget-password":
			if err := forgetPasswordCmd(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "lam forget-password: %v\n", err)
				os.Exit(2)
			}
			return
		case "restore":
			if err := restoreCmd(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "lam restore: %v\n", err)
				os.Exit(1)
			}
			return
		case "gui":
			guiCmd(os.Args[2:])
			return
		case "start":
			startSessionCmd(os.Args[2:])
			return
		case "new":
			newSessionCmd(os.Args[2:])
			return
		case "ssh":
			usage := "usage: lam ssh <host> [--tui] [--builtin]"
			tui, host := false, ""
			for _, arg := range os.Args[2:] { // options may come before or after the host
				if arg == "--builtin" {
					builtinSSH = true
					os.Setenv("LAM_SSH", "builtin") // the window is a new process
				} else if arg == "--tui" {
					tui = true
				} else if host == "" && !strings.HasPrefix(arg, "-") {
					host = arg
				} else {
					fmt.Fprintf(os.Stderr, "unknown lam ssh option %q\n", arg)
					os.Exit(2)
				}
			}
			if host == "" {
				fmt.Fprintln(os.Stderr, usage)
				os.Exit(2)
			}
			// The window is the default; it opens detached and the terminal is
			// free again. The terminal interface is for --tui, a "ui": "tui"
			// setting, or where no window can open.
			if !tui && preferGUI() && launchGUI("gui", "ssh", host) {
				fmt.Fprintf(os.Stderr, "opened %s in a window (lam ssh %s --tui for the terminal)\n", host, host)
				return
			}
			if err := runSSH(host); err != nil {
				fmt.Fprintf(os.Stderr, "  SSH: %v\n", err)
				os.Exit(1)
			}
			return
		case "remote":
			// The other end of `lam ssh`: speaks the protocol on stdin and stdout.
			if len(os.Args) != 2 && !(len(os.Args) == 3 && os.Args[2] == "--stdio") {
				fmt.Fprintln(os.Stderr, "usage: lam remote [--stdio] (run by `lam ssh` on the remote host)")
				os.Exit(2)
			}
			go upgradeServerIfOlder() // a newer lam takes the session server over
			if err := serveRemote(os.Stdin, os.Stdout); err != nil {
				fmt.Fprintf(os.Stderr, "remote: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	// Flags
	tui := false
	startDir := ""
	for _, arg := range os.Args[1:] {
		if !strings.HasPrefix(arg, "-") && startDir == "" {
			dir, err := resolveDir(arg)
			if err != nil {
				fmt.Fprintf(os.Stderr, "  Error: %v\n", err)
				os.Exit(1)
			}
			startDir = dir
			continue
		}
		if arg == "--tui" {
			tui = true
		}
		if arg == "--version" || arg == "-v" {
			fmt.Println("lam", version)
			return
		}
		if arg == "--help" || arg == "-h" {
			printHelp()
			return
		}
	}

	// The window is the default: it opens detached and the terminal is free
	// again. --tui, LAM_UI=tui, a "ui": "tui" setting or a folder argument
	// keep the terminal interface, as does a machine where no window can open.
	if !tui && startDir == "" && preferGUI() && launchGUI("gui") {
		return
	}
	runIDE(startDir)
}

func printHelp() {
	fmt.Println("Usage: lam [dir] [flags]   (opens the window; lam --tui for the terminal interface)")
	fmt.Println()
	fmt.Println("Arguments:")
	fmt.Println("  dir                 Folder new sessions open in (default: current directory)")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  daemon              Run background unread detection service")
	fmt.Println("  install-service     Install and start as system service")
	fmt.Println("  uninstall-service   Stop and remove system service")
	fmt.Println("  update [--check] [VERSION]  Install the latest GitHub release (checksum verified)")
	fmt.Println("  attach [SESSION]    Attach to a session (Ctrl+Space or Ctrl+\\ detaches); with no argument, the only or last-selected session; '.' means the session in this directory")
	fmt.Println("  start [PROVIDER] [PATH] [--name NAME] [--cmd ARG...]")
	fmt.Println("                      Create a session and open LAM focused on it; provider defaults to shell")
	fmt.Println("  new                 Alias for start; accepts the same arguments")
	fmt.Println("  ls [--json]         List sessions (name and directory, or JSON)")
	fmt.Println("  ps [--json]         List sessions with state, PID, age and directory (list is an alias)")
	fmt.Println("  tail <session> [-f] Print session scrollback and screen as plain text")
	fmt.Println("  send <session> <text>  Type text into a session and press Enter")
	fmt.Println("  forget-password [user@host | --all]  List or forget the SSH passwords lam saved in the keychain")
	fmt.Println("  restore [--list]    Reopen sessions that ended with a reboot or crash, resuming their agents")
	fmt.Println("  gui                 Open the window and stay attached to this terminal")
	fmt.Println("  ssh <host>          Open the window for sessions on an SSH host")
	fmt.Println("                      --tui uses the terminal interface instead")
	fmt.Println("                      --builtin uses the built-in SSH client (or LAM_SSH=builtin)")
	fmt.Println()
	fmt.Println("Flags:")
	fmt.Println("  --tui               Use the terminal interface instead of the window")
	fmt.Println("  --version           Print version and exit")
}
