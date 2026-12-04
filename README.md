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

`lam` and `lam ssh` open the desktop window and give the terminal back, like `code .`; the
connection, host-key and password questions are asked in the window. They use the terminal interface
instead when `--tui` is given, when `LAM_UI=tui` or `"ui": "tui"` is in the settings file, or when no
window can open (a terminal-only build, no display, or a plain SSH login).

`lam-tui` (installed next to `lam`) is the same command with the terminal interface as its default.

`make install` puts one command, `lam`, on your PATH. On Linux it has the window built in when the
Wayland/EGL development files are there (otherwise it is terminal-only); on macOS it installs
`~/Applications/lam.app`, signed ad hoc, and `~/.local/bin/lam` points into it.

`Ctrl+Shift+K` (`⌘K` on a Mac) opens the command palette: type part of a session's name or of an action (new session, open a document, connect, settings, group by, rename, stop) and press Enter. A session can also be shown beside the one in front (its menu, or the palette: *Show … beside*), in the pane the terminal uses; `Ctrl+Shift+T` or the cross closes it. Messages stack at the bottom and go by themselves or when clicked, and the window title carries the number of sessions that are done and waiting for you. In a terminal, `Ctrl`-click (`⌘`-click on a Mac) on a web address opens the browser, and on a `.md` or `.pdf` path, such as one an agent just wrote, opens it in the viewer (a link is underlined while the pointer is over it): a relative path is looked for in the session's folder (where the agent is now, then where it started, then their parents) and then below it, so `main.pdf` finds `paper/main.pdf`; the file is read on the machine the session runs on. In the window, `Ctrl+Shift+D` (`⌘D` on a Mac) opens a small file browser, starting in the home folder, that lists its folders and its markdown and PDF files (click one, or type a path; the buttons and the path above the list, or `Alt+←`/`Alt+→`/`Alt+↑`, go back, forward and up a folder); the file opens as a tab next to the session's, from the machine
of the session you are looking at, including a host connected over SSH (the file is read over the same
connection). Markdown is drawn on a page that follows the theme (white in the light one) with tables, task lists and code blocks; drag to select text and `Ctrl+C` (`⌘C`) copies it, a `#heading` link scrolls to the heading, a relative link to
another `.md` or `.pdf` opens it in place and other links open in the browser. The scroll bar can be dragged, and a button in the title bar opens a document. PDFs are rendered page by
page (the renderer is PDFium, built into the window version of `lam`, nothing to install); scroll with the
wheel or the keys, zoom with `Ctrl` and the wheel or `Ctrl+=`/`Ctrl+-`, `R` reloads. Several files can be open at once; each is a tab with a cross (a click of the wheel on a tab closes it too), `Ctrl+W` (`⌘W` on a Mac) closes the one in front, and `Ctrl+Tab` goes round the tabs. Files up
to 2 MB (markdown) and 128 MB (PDF) open.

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
- The new-session choices include `Terminal`, which opens a shell instead of an agent.
- `t` (or `Alt+T` from any focus) toggles a terminal for the selected session. It starts in that session's working directory and is placed to the right of the session pane (40% of its width) by default. Click either pane or use `Ctrl+Space` to switch focus. Press `s` for settings: the terminal can sit on the right or below the session pane, at 30%, 40% or 50% of the width or height. The choice is saved. On narrow windows the terminal falls back to below.
- `Ctrl+Space` or `Ctrl+\` switches focus between the sidebar and main pane. When the integrated terminal is open, the shortcuts cycle through the sidebar, session, and terminal. Clicking a pane also focuses it.
- Sessions survive closing LAM. If their hosts were ended by a reboot, crash or logout, LAM offers to restore them on the next start (`y` restore, `n` discard), reopening each agent in its directory and resuming its last conversation (`claude --continue`, `codex resume --last`, `pi`/`omp`/`opencode`/`agy --continue`). This also works over `lam ssh`: the remote host keeps the list and restores on its own side. `lam restore` does the same locally from the command line and `lam restore --list` shows what it would do. Sessions you stop yourself or whose command exits are not offered.
- `F2` collapses or expands the sidebar. Hold `Shift` while dragging across the integrated terminal to select and copy text.
- `Ctrl+↑` / `Ctrl+↓` switch to the previous or next session from anywhere. `Ctrl+D` or `q` detaches: LAM closes and every session, including each session's terminal, keeps running. `Ctrl+Q` quits from anywhere and, after confirmation, stops all sessions. Both are intercepted before the focused program sees them.
- In the window, the sidebar has one tab per machine (this one, the host connected, and hosts connected to before, which stay as tabs to connect again). Sessions are grouped by state (done, working, idle) or by folder; the switch under the search box changes it. Each row has one dot for its state: green while the agent works, warm when it is done (it finished and you have not looked at it yet), a ring when idle; next to the name is what the agent says it is doing (the title it gives its terminal) or else its folder, and hovering a row shows its program and folder. Any agent becomes done when it rings the terminal bell or sends a terminal notification (OSC 9 or 777) (most agents can be set to do one or the other when they finish), with no hooks to install; the notification's text is shown on the desktop. With a session beside the one in front, a line along the top marks the pane the keys go to. The footer counts the working, done and idle sessions on every machine.
- Settings → Theme goes round Dark, Light, Catppuccin, Gruvbox, Nord and Dracula (or set `LAM_GUI_THEME`); the terminal colours follow the theme.
- Dragging the edge of the sidebar or of the terminal resizes it, and double-clicking the sidebar edge restores its default width; project headings in the sidebar fold with `←` or `Space`.
- `?` opens the shortcut help.

New sessions use a guided form in the main pane. Choose the working directory before the
provider; the last-used provider starts selected. Leave the directory empty to use LAM's
starting directory. `Tab` completes directory names, and `Esc` goes back or cancels. A
session's integrated terminal keeps running when LAM closes and is attached again the next time
you open it. If a command is still running in it when you close it with `t`, that shell remains
available in the session list.

Set `LAM_FOCUS_CHORD=off` to pass both focus shortcuts to the session, or set it to
`ctrl-space` or `ctrl-backslash` to reserve only one.

## Sessions

LAM runs a small host process for each session. It starts the command in a PTY, keeps terminal
screen state and scrollback, and exposes a local Unix socket for the interface. Sessions remain
available after LAM exits and can be reattached:

```sh
lam attach <session>
```

While attached, `Ctrl+Space` or `Ctrl+\` detaches and leaves the session running. A session
ends when its command exits or you stop it from LAM. A red `●` marks an agent session that has
finished since you last attached.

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

If the system service is installed, remove it first, then remove the binary:

```sh
lam uninstall-service
make uninstall
```

## License

MIT. See [LICENSE](LICENSE).
