# State machines

Most of lam's behavior is a state machine, and most of them were never written
down: they live as a few booleans and strings that are only meaningful together.
This page lists them all. **Explicit** ones have a typed state, one place that
changes it and a test of the allowed moves; **implicit** ones are still flags,
with what to know before touching them. Rule for new code: if two fields can
disagree, make them one typed state.

## Explicit

### Session phase (`session_state.go`)

What a person sees of a session. `sessionInfo.Phase()` is the only reading of
`Activity` (the host's judgment, wire values `"active"`/`"quiet"`/`"blocked"`/`""`) and
`Unread`; the sidebar groups, the row dot, the tooltip, the "working · 4m"
timing and `lam ls --json` go through it. The window title counts `Unread`, and
the notifier and the footer count read `Activity` through the same named
constants (`activityActive`, `activityQuiet`) rather than `Phase`.

```
Working ──finishes, nobody looking──▶ Done ──selected / attached──▶ Idle
Idle ──works again──▶ Working            Done wins over Working
any ──agent asks for an answer──▶ Blocked   Blocked wins over everything
```

`lam ls --json` and `lam ps --json` carry it as `"state": "blocked" | "working" | "unread" | "idle"`
next to the older `activity` and `unread` fields, which are unchanged. The
window labels the unread phase "Done" (`Label`); the machine-readable name
stays `"unread"` (`String`). Agents
should read `state`.

Where Activity comes from: for an agent with detection rules (`detect_rules/`,
herdr's), the host's pane watch (`host_detect.go`) reads the live screen,
title and OSC 9;4 progress every 300 ms and the highest-priority matching rule
decides; working turns idle only after three looks or 700 ms, the first 3 s of
an agent are not read, and the agent is gone after six looks without it.
Other programs: output, CPU and whether the shell is at its prompt
(`classifyActivity`).

What marks a session Done (`Unread`, kept by the session server):
a detected agent going from working to idle, claude's status hook going from
working to waiting (the session server), and, for any
program, a desktop notification it sends through its terminal (OSC 9 or 777)
or, for an agent, the bell (`host_signals.go`; bursts count once per two
seconds, and a shell's bell, a failed completion, does not count). Selecting
the session clears it, and so does the window or terminal showing it with the
focus: a session that finishes while you watch is not Done.

### Remote link (`remote.go`)

`linkState` is a sum type: `*linkUp`, `*linkRetrying{Attempt, At, Err}` or
`*linkStopped{Err}`.

```
up ──watch lost──▶ retrying ──forward made again, watch heard──▶ up
retrying ──ssh failure waiting cannot cure──▶ stopped ──Reconnect──▶ retrying
```

ssh failures are judged once (`newSSHError`): transient, needs an answer
(the login pane), or refused (a changed host key).

### New-session form (`session_wizard.go`)

One step: the folder a shell starts in. `busy` is set while the folder is
being resolved or the session created in the background; Enter is ignored
then, and the answer is dropped if the dialog closed.

### Dialog kind, focus

`dialogKind` (`gui_dialogs.go`) and `guiFocus` (`gui.go`) are plain
enums: one value at a time, no flags beside them.

## Implicit (still flags)

| Machine | Where | States hidden in | What to know |
|---|---|---|---|
| Host lifecycle | `host.go` | `closing`, `exited`, `signaled`, `termClosed`, `ptyDone` | start → running → command exited → drain pty (≤1 s) → `closing` (listener closed, files removed) → pty closed → emulator freed under `mu` (`termClosed`). Nothing may touch `h.term` after `termClosed`; `signaled` only decides whether the session is offered for restore. |
| Attached pane | `pane.go` `embedded` | `done`, `started` | running → done; `paneRestartHold` stops a dying session being restarted in a loop, and a host's pane is not attached again while its link is down. |
| Connect dialog | `gui_connect.go` | `dlg.busy`, `connID`, `askReq`, `connRes` | idle → connecting → (asking a host-key/password question → connecting) → connected or failed; `connID` cancels an attempt by changing it. |
| Split start | `gui_panes.go` | `pending`, `layouts` | the shell is started off the UI goroutine → placed beside the pane (`pending` until it is listed, so it is not pruned) → attached when listed; the answer is dropped if the user moved on. |
| Sidebar slide, toasts, dialog fade | `gui.go` | `sideAnim/sideAt/sideInit`, `toasts`, `opened` | pure animation timers, driven from the frame clock. |
| Keep-awake helper | `keepawake.go` | `starting`, `busy` | one helper at a time. |
| Updates | `update_check.go`, `gui` | record file, chip | checked daily → newer found → downloaded → swapped. |

Why these were left alone: each is correct and covered by tests today, and
turning them into typed states touches concurrent code (host, panes) where a
refactor can break behavior without a test noticing. Convert one when you next
have to change it, and add its allowed-moves test with it.
