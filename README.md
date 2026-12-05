# LAM — Little Agent Manager

LAM is a terminal session manager for Claude Code, Codex, OpenCode, Pi, Oh My Pi (`omp`), Antigravity (`agy`), and ordinary shell
commands. Sessions keep running when you leave the interface, and the session list is shared
across directories on the same host.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/sacca97/lam/main/install.sh | bash
```

This downloads the latest [GitHub release](https://github.com/sacca97/lam/releases) for your
OS and architecture (Linux x86_64 and macOS arm64), verifies its SHA-256 digest, and installs it to
`~/.local/bin` without `sudo`. Set `LAM_VERSION=v0.2.0` to pick a release or `PREFIX=/usr/local`
to install elsewhere, for example `curl -fsSL … | PREFIX=/usr/local bash`. Later, `lam update`
upgrades it. If you would rather read the script first, download `install.sh` and run it.

### Build from source

LAM builds the libghostty-vt terminal backend on Linux x86_64 and macOS arm64. It handles
terminal emulation, screen restore, and scrollback. The first build downloads a
checksum-verified Zig toolchain and a pinned Ghostty revision, then caches the backend under
`~/.cache/lam`. Other platforms need a manual libghostty-vt build and `PKG_CONFIG_PATH` pointing
to it.

Requirements: Go 1.26+, a C compiler, `pkg-config`, `make`, `git`, `curl`, `tar`, `xz`, and
`sha256sum` (or macOS `shasum`).

```sh
git clone https://github.com/sacca97/lam.git
cd lam
make install
lam
```

The binary installs to `~/.local/bin` without requiring `sudo`; set `PREFIX=/usr/local` for a
system-wide install when you have permission to write there. `./install.sh` checks the build
dependencies and runs `make install`.

Other useful targets: `make build`, `make check` (format check, vet, and tests),
`make test-race`, `make clean`, and `make help`.

## Development

The executable entry point is `cmd/lam`; implementation and tests are in `internal/app`.
See [CONTRIBUTING.md](CONTRIBUTING.md) for the local checks and
[docs/architecture.md](docs/architecture.md) for the process and package layout.

## Start LAM

```sh
lam                                      # open the shared session list
lam ~/Projects/api                       # terminal interface, default directory for new sessions
lam start                                # create a shell session and open it
lam start codex ~/Projects/api           # start Codex in that directory
lam start claude ../repo --cmd --resume  # pass extra arguments to Claude
lam start ~/repo --cmd make test         # run a generic command
lam ssh device2                          # open the window with the sessions of an SSH host
lam ssh device2 --tui                    # the same in this terminal
```

`lam` and `lam ssh` open the desktop window and give the terminal back, like `code .`. They use the terminal interface
instead when `--tui` is given, when `LAM_UI=tui` or `"ui": "tui"` is in the settings file, or when no
window can open (a terminal-only build, no display, or a plain SSH login).

lam connects with your `ssh`, as [herdr](https://github.com/ogulcancelik/herdr) does: your `~/.ssh/config`,
keys, agent, certificates and `ProxyJump` work as in a terminal. All connections to a host share one
login (an OpenSSH master of lam's own, kept for ten minutes after its last use), so reconnecting is
instant. When ssh needs to ask something (a password, a passphrase, whether to trust a new host), the
window opens a pane running ssh where you answer it, and connects once you are logged in.
The `ssh` used is the one your shell runs (the first on the `PATH` your login shell builds, as
`which ssh` finds it in a terminal), even in a window opened from the desktop. To use another, put
its folder first on your `PATH`. lam has no SSH client of its own on the desktop; OpenSSH is
required. The Android app, which has no `ssh`, keeps a built-in client.

`lam-tui` (installed next to `lam`) is the same command with the terminal interface as its default.

`make install` puts one command, `lam`, on your PATH. On Linux it has the window built in when the
Wayland/EGL development files are there (otherwise it is terminal-only); on macOS it installs
`~/Applications/lam.app`, signed ad hoc, and `~/.local/bin/lam` points into it.

`Ctrl+Shift+K` (`⌘K` on a Mac) opens the command palette: type part of a session's name or of an action (new session, connect, settings, group by, rename, stop) and press Enter.

In the window every pane is a terminal and every terminal is a session, as in herdr: there is no separate terminal. `Ctrl+Shift+D` (`⌘D` on a Mac) splits the pane in front to the right and `Ctrl+Shift+T` (`⌘⇧D` or `⌘T`) splits it down, starting a shell in the folder that pane is in now; split again for more. The shell is a session like the others, listed in the sidebar; run an agent in it and lam recognises it from the program in the pane's foreground, with its state and Done, whatever the session was started with. An agent started as a session keeps a shell in its pane when it exits. Any other session can be put beside the one in front (its menu, or the palette: *Show … beside*). Selecting a session shows the split it is part of; click a pane or press `Ctrl+Alt+←/→/↑/↓` (`⌘⌥` and an arrow) to move between panes, drag a divider to resize, and `Ctrl+Shift+Z` (`⌘Z`) zooms the pane in front. The cross on a pane closes it: a shell at its prompt ends at once, anything else asks first. *Take out of the split* (a session's menu) keeps it running on its own. The splits are kept between runs.

 Messages stack at the bottom and go by themselves or when clicked, and the window title carries the number of sessions that are done and waiting for you. In a terminal, `Ctrl`-click (`⌘`-click on a Mac) on a web address opens it in the browser; the address is underlined while the pointer is over it.

`lam ls --json` and `lam ps --json` list the sessions for scripts and agents; each has `"state"`: `"working"`, `"unread"` (done: finished, not looked at yet; the window calls it Done) or `"idle"`, and, when the program set them, `"title"` (what it says it is doing: its terminal title) and `"notice"` (the last desktop notification it sent). The state machines behind it are in [docs/state-machines.md](docs/state-machines.md).

`lam` opens the shared session list, so you do not need to name or attach to an existing session
to get back to it. `lam attach <session>` remains available when you want to connect directly to
one session without opening the interface. `lam new` is an alias for `lam start`.

For `lam start`, the provider and working directory are optional; the directory defaults to the
current one, and omitting the provider starts a shell. Sessions are named like `claude-myproject` unless you give `--name NAME`; use it to set a name and
`--cmd ARG...` to pass additional arguments to the provider or run a generic command. `--cmd`
consumes all remaining arguments, so put `--name` before it.

When there are no sessions, LAM opens a shell in its starting directory. In SSH mode, the shell
and sessions run on the remote host; install `lam` there with `make install` or put it on `PATH`.
SSH mode prefers `~/.local/bin/lam`, then checks `PATH`. Remote mode currently
supports sessions, attach, rename, stop, and restore.

Over `lam ssh`, requests and every attached session share one SSH connection (compressed, with
flow control), so switching sessions costs a single round trip and no further logins, and
everything is encrypted by SSH. The connection is watched and re-established when it drops. Both
ends must run the same version of `lam`; when they differ, `lam ssh` says which is older and offers
to update it.

## Keyboard controls

In the Sessions view:

- `↑` / `↓` moves the selection; `Enter` focuses the selected session and `1`–`9` selects one directly.
- `/` filters by session name or directory. `n` creates a session, `r` renames it, and `k` stops it after confirmation.
- New sessions are named after the tool, `claude`, then `claude-1`, `claude-2`, … when that name is taken; the folder is shown beside the name. Rename with `r`.
- `n` asks for a folder and starts a shell there; run any agent in it.
- Panes work as in the window: every pane is a session. `v` (or `Alt+V` from any focus) splits the selected session's pane to the right and `t` (`Alt+T`) splits it down, starting a shell in the folder that pane is in now. Each pane of a split has a title row with its state and name. `Alt+Shift+←/→/↑/↓` or a click moves between panes, dragging a title row or a `│` divider resizes the split, `z` (`Alt+Z`) zooms the selected pane and `Alt+X` closes it: a shell at its prompt ends at once, anything else asks first. Splits are kept between runs and shared with the window.
- `Ctrl+Space` or `Ctrl+\` goes round the sidebar and the panes shown. Clicking a pane also focuses it.
- Sessions survive closing LAM. If their hosts were ended by a reboot, crash or logout, LAM offers to restore them on the next start (`y` restore, `n` discard), reopening each agent in its directory and resuming its last conversation (`claude --continue`, `codex resume --last`, `pi`/`omp`/`opencode`/`agy --continue`). This also works over `lam ssh`: the remote host keeps the list and restores on its own side. `lam restore` does the same locally from the command line and `lam restore --list` shows what it would do. Sessions you stop yourself or whose command exits are not offered.
- `F2` collapses or expands the sidebar. Drag across a pane to select and copy text; hold `Shift` when the program in it uses the mouse.
- `Ctrl+↑` / `Ctrl+↓` switch to the previous or next session from anywhere. `Ctrl+D` or `q` detaches: LAM closes and every session keeps running. `Ctrl+Q` quits from anywhere and, after confirmation, stops all sessions. Both are intercepted before the focused program sees them.
- Sessions are named as herdr names its panes: a terminal after its folder (`api`), and after the agent and the folder while an agent runs in it (`claude-api`). When two or more would share a name on one machine they are numbered by age (`claude-api-1`, `claude-api-2`); one alone has no number. A session you rename keeps your name. `lam attach` takes these names too.
- In the window, the sidebar is one list. With a host connected, each machine's sessions come under a heading with its name (this machine first); a click folds it, and hovering it offers a new session there or, for the host, to disconnect. The server button at the top connects to a host; hosts connected to before are offered there. On macOS the window's close, minimize and zoom buttons sit at the left of the sidebar's top row, as in herdr. As in herdr, sessions are listed by project: each folder is a numbered heading with a dot for its most pressing state, and under it each session has a dot and its name, with the state in a word when it calls for you: red *needs you* when the agent waits for an answer, green *working*, warm *done* (it finished and you have not looked at it yet); idle sessions have a ring and no word. The button with the filter icon at the bottom of the sidebar (or *group by state* in the palette) lists them under their state instead: needs you, done, working, idle, with each session's project beside it. Hovering a row shows its program and folder. For Claude Code, Codex, OpenCode, Pi and Antigravity the state is read from the agent's screen with [herdr](https://github.com/ogulcancelik/herdr)'s detection rules, with no hooks to install: the spinner means working, the prompt means idle, an approval or a question means it needs you. Any other agent becomes done when it rings the terminal bell or sends a terminal notification (OSC 9 or 777); the notification's text is shown on the desktop. Restoring after a reboot resumes the agent that was in each pane. Panes have no headings: with panes split, an outline marks the pane the keys go to, and the buttons at the top (split, rename, zoom, close) act on it.
- Settings → Theme goes round Dark, Light, Catppuccin, Gruvbox, Nord and Dracula (or set `LAM_GUI_THEME`); the terminal colours follow the theme.
- Dragging the edge of the sidebar or a divider between panes resizes it, and double-clicking the sidebar edge restores its default width; project headings in the sidebar fold with `←` or `Space`.
- `?` opens the shortcut help.

A new session is a shell: the form asks only for its folder. Leave it empty to use LAM's
starting directory; `Tab` completes directory names and `Esc` cancels.

Set `LAM_FOCUS_CHORD=off` to pass both focus shortcuts to the session, or set it to
`ctrl-space` or `ctrl-backslash` to reserve only one.

## Sessions

One `lam server` per machine owns every session, as herdr's server does. For each session it
starts the command in a PTY, keeps the screen and scrollback, and exposes a local Unix socket for
the interface. The first session starts the server, and it exits a minute after the last one ends.
Sessions remain available after LAM exits and can be reattached:

```sh
lam attach <session>
```

While attached, `Ctrl+Space` or `Ctrl+\` detaches and leaves the session running. A session
ends when its command exits or you stop it from LAM. A red `●` marks an agent session that has
finished since you last attached.

A newer lam takes the server over without restarting anything. That happens when you update, or
when you open a newer lam's window, terminal interface or `lam ssh`. The old server stops between
two reads and passes every PTY, socket and attached window to the new one over a Unix socket
(`SCM_RIGHTS`), along with each screen and its scrollback, then exits. The programs in the
sessions never notice. Open panes redraw and stay attached, and output printed meanwhile waits
in the PTY. If the handover fails, the old server keeps every session. Sessions started by a lam from before the server run in a
process of their own and keep working until they end.

When an agent finishes something it worked on for at least 15 seconds, LAM shows a desktop
notification through the system's own mechanism: Notification Center on macOS (`osascript`),
`notify-send` (or D-Bus) on Linux, and a Windows toast under WSL. The notification comes from the
machine running the interface, so sessions on an SSH host notify where you are sitting. The session
on screen in a focused window does not notify. Turn notifications off in settings (`s`).

## Updating and releases

`lam update` installs the latest GitHub release for your OS and architecture; it checks the
download against its published SHA-256 and swaps the binary in place. `lam update --check`
only reports. When `lam ssh` finds the two ends on different releases, it says which one is
older and offers to update it before connecting; nothing is changed without a `y`.

The window shows its version in Settings and looks for a newer release once a day (it reads
GitHub's public release list and sends nothing about you; turn it off in Settings, or with
`LAM_UPDATE_CHECK=0`). A newer one appears as a button in the sidebar footer; clicking it and
confirming downloads the build with the window (`lam-linux-amd64-desktop`, or the app tarball on
a Mac), checks its digest and swaps it in. `lam update` does the same from the terminal. The
Android app shows its version and offers the release APK when there is a newer one.

Releases are built on your machine, because lam links libghostty through cgo, and published
by pushing a tag, with no `gh` login:

```sh
make release TAG=v0.2.0     # builds Linux x86_64 and cross-builds macOS arm64 with Zig
git push origin v0.2.0
```

`make release` (from a clean tree) commits `release/lam-linux-amd64` and
`release/lam-darwin-arm64` to a commit that only the tag points at, so `main` never carries
binaries and the source tarball leaves them out (`.gitattributes`). The `release` workflow
(`.github/workflows/release.yml`) creates the GitHub release with those two executables; GitHub
adds the source tarball. `lam update` and `install.sh` download the `lam-<os>-<arch>` that matches
the system they run on and check it against the SHA-256 GitHub records for the asset. Nothing is
compiled in CI. Development builds (not an exact tag) are never compared by version.

## Uninstall

```sh
make uninstall
```

An older lam could install a `lam daemon` login service (systemd, or a launchd agent that macOS lists
under background items). The lam server does its work now: updating takes the service away, and so does
`lam uninstall-service`.

## License

MIT. See [LICENSE](LICENSE).
