# Architecture

LAM is a single Go module with a small executable entry point and an internal
application package:

```text
cmd/lam/       executable entry point
internal/app/  command handling, session management, terminal UI, and tests
site/          static project page
scripts/       pinned native dependency build
```

One `lam server` process owns every session: the command's PTY, libghostty-vt screen
state and scrollback. The UI lists, attaches to and stops sessions through the server's one
local Unix socket, so sessions continue after the UI exits. A remote host is reached the same
way (`lam ssh`): `lam remote` on the host makes sure its server runs and prints its socket, and
lam's shared OpenSSH connection forwards that socket to one on this machine (the Android app opens
it over its own SSH connection instead). One client type speaks the protocol to either socket. SSH
provides authentication and encryption.

The `internal/app` package is intentionally private to this module. Keep the public
executable interface in `cmd/lam`; add a package boundary only when it gives a subsystem
an independently useful API or ownership model.
