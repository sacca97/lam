# LAM — Little Agent Manager

LAM is a terminal session manager for Claude Code, Codex, OpenCode, Pi, Oh My Pi (`omp`), Antigravity (`agy`), and ordinary shell
commands. Sessions keep running when you leave the interface, and the session list is shared
across directories on the same host.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/sacca97/lam/main/install.sh | bash
```

This downloads the latest [GitHub release](https://github.com/sacca97/lam/releases) for your
OS and architecture (Linux x86_64 and arm64, macOS arm64), verifies its SHA-256 digest, and installs it to
`~/.local/bin` without `sudo`. On Linux it installs the build with the window; for the terminal-only build (a server or headless box) run it with `bash -s -- --no-gui` (or `LAM_DESKTOP=0`). Set `LAM_VERSION=v0.2.0` to pick a release or `PREFIX=/usr/local`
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
`make test-race`, `make bench` (speed, memory and start times against the last run; see
[docs/performance.md](docs/performance.md)), `make clean`, and `make help`.

## Development

The executable entry point is `cmd/lam`; implementation and tests are in `internal/app`.
See [CONTRIBUTING.md](CONTRIBUTING.md) for the local checks and
[docs/architecture.md](docs/architecture.md) for the process and package layout.

## Start LAM

```sh
lam                                      # open the shared session list
lam ~/Projects/api                       # the window, with new sessions starting there
lam start                                # create a shell session and open it
lam start codex ~/Projects/api           # start Codex in that directory
lam start claude ../repo --cmd --resume  # pass extra arguments to Claude
lam start ~/repo --cmd make test         # run a generic command
lam ssh device2                          # open the window with the sessions of an SSH host
```

`lam` and `lam ssh` open the desktop window and give the terminal back, like `code .`. lam has no
terminal interface: where no window can open (a build without the window, no display, or a plain SSH
login) `lam ls`, `lam attach`, `lam tail`, `lam send` and `lam start` work in the terminal, and
`lam ssh HOST` from a machine with a desktop shows that machine's sessions in a window.

lam connects with your `ssh`, as [herdr](https://github.com/ogulcancelik/herdr) does: your `~/.ssh/config`,
keys, agent, certificates and `ProxyJump` work as in a terminal. All connections to a host share one
login (an OpenSSH master of lam's own, kept for ten minutes after its last use), so reconnecting is
instant. When ssh needs to ask something (a password, a passphrase, whether to trust a new host), the
window opens a pane running ssh where you answer it, and connects once you are logged in.
The `ssh` used is the one your shell runs (the first on the `PATH` your login shell builds, as
`which ssh` finds it in a terminal), even in a window opened from the desktop. To use another, put
its folder first on your `PATH`. lam has no SSH client of its own on the desktop; OpenSSH is
required. The Android app, which has no `ssh`, keeps a built-in client.

`make install` puts one command, `lam`, on your PATH. On Linux it has the window built in when the
Wayland/EGL development files are there (otherwise it is terminal-only); on macOS it installs
`~/Applications/lam.app`, signed ad hoc, and `~/.local/bin/lam` points into it.

`Ctrl+Shift+K` (`⌘K` on a Mac) opens the command palette: type part of a session's name or of an action (new session, connect, settings, group by, rename, stop) and press Enter.

In the window every pane is a terminal and every terminal is a session, as in herdr: there is no separate terminal. `Ctrl+Shift+D` (`⌘D` on a Mac) splits the pane in front to the right and `Ctrl+Shift+T` (`⌘⇧D` or `⌘T`) splits it down, starting a shell in the folder that pane is in now; split again for more. The shell is a session like the others, listed in the sidebar; run an agent in it and lam recognises it from the program in the pane's foreground, with its state and Done, whatever the session was started with. An agent started as a session keeps a shell in its pane when it exits. Any other session can be put beside the one in front (its menu, or the palette: *Show … beside*). Selecting a session shows the split it is part of; click a pane or press `Ctrl+Alt+←/→/↑/↓` (`⌘⌥` and an arrow) to move between panes, drag a divider to resize, and `Ctrl+Shift+Z` (`⌘Z`) zooms the pane in front. The cross on a pane closes it: a shell at its prompt ends at once, anything else asks first. *Take out of the split* (a session's menu) keeps it running on its own. The splits are kept between runs.

 Messages stack at the bottom and go by themselves or when clicked, and the window title carries the number of sessions that are done and waiting for you. In a terminal, `Ctrl`-click (`⌘`-click on a Mac) on a web address opens it in the browser; the address is underlined while the pointer is over it. Links that programs name (OSC 8) work the same, and show where they go.

`lam ls --json` and `lam ps --json` list the sessions for scripts and agents; each has `"state"`: `"working"`, `"unread"` (done: finished, not looked at yet; the window calls it Done) or `"idle"`, and, when the program set them, `"title"` (what it says it is doing: its terminal title) and `"notice"` (the last desktop notification it sent). The state machines behind it are in [docs/state-machines.md](docs/state-machines.md).

`lam` opens the shared session list, so you do not need to name or attach to an existing session
to get back to it. `lam attach <session>` remains available when you want to connect directly to
one session without opening the interface. `lam new` is an alias for `lam start`.

For `lam start`, the provider and working directory are optional; the directory defaults to the
current one, and omitting the provider starts a shell. Sessions are named like `claude-myproject` unless you give `--name NAME`; use it to set a name and
`--cmd ARG...` to pass additional arguments to the provider or run a generic command. `--cmd`
consumes all remaining arguments, so put `--name` before it.

When there are no sessions, LAM opens a shell in its starting directory. In SSH mode, the shell
and sessions run on the remote host; `lam ssh setup HOST` installs
`lam` there (the window offers it too): it downloads the release for the host's system here, checks
it, and copies it to `~/.local/bin` over your SSH connection.
SSH mode prefers `~/.local/bin/lam`, then checks `PATH`. Remote mode supports sessions, attach,
rename, stop, new sessions (in the host's home folder), and restore.

Over `lam ssh`, lam runs `lam remote` on the host, which starts the host's lam server if it is not
running and prints where its socket is. lam's shared ssh connection then forwards that socket to
one on this machine (`ssh -O forward -L`, OpenSSH 6.7 or later; the host's sshd must allow stream
forwarding, `AllowStreamLocalForwarding`, which is on by default). From there the window talks to
the host's server exactly as to its own: every request and every attached session is a connection
to that socket, carried and encrypted by the one SSH connection, so switching sessions costs no
further logins. The host's server tells the window when its sessions change; when that watch is
lost, the window shows the host as reconnecting and makes the forward again, waiting longer after
each failed try. A failure waiting cannot cure (ssh would have to ask something, or the host key
changed) stops the retries until you click the host. Both ends must speak the same protocol; when
they do not, the window says which one is older, and `lam update` (or `make install`) there fixes it.

## The window

- Sessions are named as herdr names its panes: a terminal after its folder (`api`), and after the folder and the agent while an agent runs in it (`api-claude`), so a folder's sessions sit together when listed by name. When two or more would share a name on one machine they are numbered by age (`api-claude-1`, `api-claude-2`); one alone has no number. A session you rename keeps your name. `lam attach` takes these names too.
- The sidebar is laid out as herdr's window: the sidebar toggle at the top (beside the window's own buttons on macOS), *Search or run* (the command palette: settings, shortcuts, sorting, every session; ⇧⌘P or Ctrl+Shift+P), then *Spaces* with its + for a new session. Under it come the machines: *This computer*, the host connected, and the hosts connected to before. Each machine row has + (a new session there, or connect), a dot (green while connected) and a chevron that folds it; right-click a host to disconnect from it, or to forget one not connected. *Connect machine* at the bottom adds one. Each session shows its name and either the foreground agent’s icon or its own coloured square. The status dot on the right is yellow for working, red for blocked, and teal for done (finished and not looked at yet). Sessions are listed by name, or with *Sort sessions by: Recent* (in Settings or the palette) the ones typed into last first; the server keeps when each was last given input, so the order is the same in every window. The sessions of a split stay together, as one card; drag a session onto another to put them in one split (it leaves any split it was in). Each machine keeps the splits of its own sessions, so every window on them, here or connected from another machine, shows the same splits. Right-click a session for its menu. For Claude Code, Codex, OpenCode, Pi and Antigravity the state is read from the agent's screen with [herdr](https://github.com/ogulcancelik/herdr)'s detection rules, with no hooks to install. An agent that reports its state itself over the terminal (OSC 7501, the [Program Status Protocol](https://www.superlogical.com/rex/docs/build/program-status): recent Claude Code, Codex, pi, omp and OpenCode) is taken at its word instead, over SSH too. Any other agent becomes done when it rings the terminal bell or sends a terminal notification (OSC 9 or 777); the notification's text is shown on the desktop. At the bottom, as in herdr, is the machine you are on (click it to switch, connect or disconnect) and the settings wheel. Panes have no headings: with panes split, an outline marks the pane the keys go to, and the buttons at the top (split, close) act on it; rename and zoom are in the palette and on their shortcuts.
- The header shows what runs in the pane (`claude`, `agy`, `terminal`), the folder it is in and its git branch; clicking the folder or the branch copies it.
- Settings (`Ctrl+Shift+,`, `⌘,`) has pages for appearance, the terminal, the keyboard, sessions, notifications and updates; typing searches all of them. The theme is Dark, Light or the system's, followed as it changes (or set `LAM_GUI_THEME`), with a colour scheme for each: lam's own, Catppuccin, Dracula, GitHub, Gruvbox, Nord, One, Rosé Pine, Solarized or Tokyo Night. The terminal's font is any monospaced one installed, with or without its ligatures.
- In a small window the sidebar and the file drawer go over the terminal instead of beside it.
- Dragging the edge of the sidebar or a divider between panes resizes it, and double-clicking the sidebar edge restores its default width.
- Sessions survive closing LAM. If their hosts were ended by a reboot, crash or logout, LAM restores them by itself the next time the window opens (or connects to their host), reopening each agent in the folder it was running in, back in its split, and resuming its conversation. An agent goes back to its own conversation when its herdr integration reported it (Claude, Codex, pi and omp, with herdr's hooks or extensions installed: LAM answers on the socket they report to) or when it reported it over the terminal (Codex, pi and omp, OSC 7577, the [Program Resume Protocol](https://www.superlogical.com/rex/docs/build/program-resume), signed with a secret each pane has; LAM takes only which conversation it is, never the command), and Antigravity always, since LAM reads which conversation it holds open; any other resumes its last conversation in the folder (`claude --continue`, `codex resume --last`, `pi`/`omp`/`opencode`/`agy --continue`). This also works over `lam ssh`: the remote host keeps the list and restores on its own side. `lam restore` does the same locally from the command line and `lam restore --list` shows what it would do. A restored session shows what it printed before above what it prints now: the server saves each screen and its scrollback every half minute when it changed, and when it is told to stop, in `~/.local/state/lam/screens` (readable only by you, and removed with the session). Sessions you stop yourself or whose command exits are not restored.
- Selecting text with the mouse copies it when you let go (a brief "Copied" confirms it), on this computer's clipboard also for sessions on a host; right or middle click pastes. It works in agents that take the mouse too: a drag selects, and clicks and the wheel go to the agent. In any other program that takes the mouse (vim, htop), hold Shift to select. `Ctrl+C` always goes to the program; `Ctrl+Shift+C` and `Ctrl+Shift+V` (`⌘C`, `⌘V`) copy and paste too.
- `Ctrl+Shift+J` (`⌘J` on a Mac) goes to the next session waiting for you: the agents blocked on an answer first, then those done, the longest waiting first.
- `Ctrl+Shift+F` (`⌘F`) finds text in the terminal and its history, whatever the case of its letters: `Enter` goes to older matches, `Shift+Enter` to newer ones, and `Esc` closes it.
- A `.tex` file is read by lam itself: no LaTeX has to be installed and no PDF is made. Formulas, tables, numbers and references, citations from the `.bib`, the document's own macros, `\input` files and PNG or JPEG figures are shown. It is not the printed layout; TikZ drawings and PDF figures are only named, and packages are not loaded. A formula copies as its LaTeX.
- The keyboard shortcuts are in Settings → Keyboard (or F1): click one and press the keys to change it.
- Terminals show colour emoji and pictures sent with the [Kitty graphics protocol](https://sw.kovidgoyal.net/kitty/graphics-protocol/) in the program's output (not by file name), also from a host. Input methods compose at the cursor.

A new session is a shell in the home folder of its machine (this computer or the host), started at once with nothing to answer. A session is named after the folder of the program in front, so after `cd api` it is *api*, and once Claude runs there, *api-claude*. *New session here* in a session's menu starts one in that session's folder instead.

### Files

- `Ctrl`+click (`⌘`+click) a path in a terminal to preview it, at its line for `file.go:42`. A folder opens in the file drawer. Paths are looked for from the session's folder, then up to the top of its repository, then below it.
- `Ctrl+Shift+E` (`⌘E`) or the header's button opens the file drawer: the session's folder as a tree, on this computer or on the host. Right-click a file to copy its path, send the path to the terminal or, from a host, download it.
- The preview shows Markdown and LaTeX as a page, their text, or both side by side, pictures (PNG, JPEG, GIF, WebP) and text with line numbers and colours, and follows the file as it changes. Selecting on a page copies, `Ctrl+F` (`⌘F`) finds, the left and right arrows go through the drawer's files, and `Esc` closes it.
- Text is edited where it is shown, up to 2 MB: just type. `Ctrl+S` saves, `Ctrl+Z` undoes, `Ctrl+H` replaces; the rest is in Settings → Keyboard. With both views, the page follows what you type.
- A file that an agent changed meanwhile is never overwritten: the editor asks whether to keep yours, take the file's or put both together. Closing asks about changes that are not saved, and they are kept if the window goes.

### Language servers and formatters

The editor uses the language servers and formatters installed on the machine the file is on: errors, completion (`Ctrl+Space`), what a word means (rest the pointer on it), its definition (`F12` or `Ctrl`+click), renaming (`F2`) and formatting (`Alt+Shift+F`, or on each save if you turn it on). lam installs none; the line under the text says what is in use or what would help. It knows the usual ones, among them:

| Files | Language server | Formatter |
|---|---|---|
| LaTeX, BibTeX | texlab | texres, tex-fmt, latexindent |
| Go | gopls | goimports, gofmt |
| Rust | rust-analyzer | rustfmt |
| C, C++ | clangd | clang-format |
| Python | basedpyright, pyright, pylsp, ruff | ruff, black |
| JavaScript, TypeScript | typescript-language-server, vtsls | prettier, biome |
| Shell | bash-language-server | shfmt |

Any other works too: Settings → Editor takes a command for a kind of file. As such tools can run a project's own code, lam asks once for each project before it starts them.

- Hosts need this version's server too: update lam there and run `lam server --restart`.

## Sessions

One `lam server` per machine owns every session, as herdr's server does. For each session it
starts the command in a PTY and keeps the screen and scrollback; the interface asks for everything
on the server's one local Unix socket. The first session starts the server, and it exits a minute after the last one ends.
Sessions remain available after LAM exits and can be reattached:

```sh
lam attach <session>
```

While attached, `Ctrl+Space` or `Ctrl+\` detaches and leaves the session running. A session
ends when its command exits or you stop it from LAM. A red `●` marks an agent session that has
finished since you last attached.

A newer lam takes the server over without restarting anything. That happens when you update, or
when you open a newer lam's window or `lam ssh`. The old server finishes the requests it is
answering, and answers new ones that would change a session with "busy", so clients ask again
and the new server answers them. It hangs up on attached windows, writes the input they and
`lam send` gave it to each PTY, and stops reading. Then it passes every PTY and its listening
socket to the new server over a Unix socket (`SCM_RIGHTS`), along with each screen and its
scrollback, and exits. The programs in the sessions never notice. Open panes and `lam attach`
attach again by themselves and redraw, and output printed meanwhile waits in the PTY. If the
handover fails, the old server goes on serving every session as before. A server on macOS from
v0.4.1 or before cannot hand over: a newer lam uses it until it exits.

When an agent finishes something it worked on for at least 15 seconds, LAM shows a desktop
notification through the system's own mechanism: Notification Center on macOS (`osascript`),
`notify-send` (or D-Bus) on Linux, and a Windows toast under WSL. The notification comes from the
machine running the interface, so sessions on an SSH host notify where you are sitting. The session
on screen in a focused window does not notify. Turn notifications off in settings (`s`).

While an agent is working, as its screen says, the machine does not go to sleep: `caffeinate -i`
on macOS, `systemd-inhibit` on Linux. That holds with the window closed and while the agent
thinks without printing anything. It ends about 20 seconds after the agent is idle or waiting for
an answer. The display may still turn off. Other programs keep the machine awake while they print
steadily. Set `LAM_KEEP_AWAKE=0` to turn this off.

## Updating and releases

`lam update` installs the latest GitHub release for your OS and architecture; it checks the
download against its published SHA-256 and swaps the binary in place. `lam update --check`
only reports. When `lam ssh` finds the two ends speaking different protocols, it says which one
is older; update that one.

Installing a new lam does not restart the lam server that runs your sessions. When the
old and the new lam hand sessions over the same way, the new lam takes the server over live:
right after `make install`, `install.sh` or `lam update` (each runs `lam server --upgrade`), or
else with the next lam command, window or `lam ssh`. Nothing in the sessions restarts. That
cannot happen when the handover itself changed between the two versions, or from a macOS server of v0.4.1 or before. There a
server from an older lam that still speaks the new one's protocol keeps serving until it exits;
one that does not is reported ("the lam server running here … is from another lam version"),
by the commands, by `lam ssh`, and in the window, which offers to restart it. To restart it
yourself, on that machine:

```sh
lam server --restart
```

It reads the server's sessions, stops it, starts the new server and brings the sessions back from
the restore list, as after a reboot: their programs start again under
what the screens showed before, and agents resume their last conversation. `lam server --upgrade` never restarts anything:
it hands the server over when it can, and otherwise says to run `lam server --restart`.

The window shows its version in Settings and looks for a newer release once a day (it reads
GitHub's public release list and sends nothing about you; turn it off in Settings, or with
`LAM_UPDATE_CHECK=0`). A newer one appears as a button in the sidebar footer; clicking it and
confirming downloads the build with the window (`lam-linux-amd64-desktop`, or the app tarball on
a Mac), checks its digest and swaps it in. `lam update` does the same from the terminal. The
Android app shows its version and offers the release APK when there is a newer one.

Releases are built on your machine, because lam links libghostty through cgo, and published
by pushing a tag, with no `gh` login:

```sh
make release TAG=v0.2.0     # builds Linux x86_64, cross-builds Linux arm64 (with its window) and macOS arm64
git push origin v0.2.0
```

`make release` (from a clean tree) commits `release/lam-linux-amd64`,
`release/lam-linux-arm64` and `release/lam-darwin-arm64` to a commit that only the tag points at, so `main` never carries
binaries and the source tarball leaves them out (`.gitattributes`). The `release` workflow
(`.github/workflows/release.yml`) creates the GitHub release with those executables; GitHub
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
