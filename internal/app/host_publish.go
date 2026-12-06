package app

import (
	"os"
	"strings"
	"sync"
	"time"
)

// What clients show of a session changes in the host: its state, title,
// notice, foreground program, unread mark or attached clients. The host
// notices on each look at the pane and tells its server, which tells every
// window watching (server.go), so no one has to ask every second.

type panePublishKey struct {
	state   string
	agent   string
	program string
	title   string
	notice  string
	unread  bool
	clients int
}

// paneSeen is what was last published of a session.
type paneSeen struct {
	hasKey       bool
	key          panePublishKey
	claude       bool
	claudeStatus string
}

// publish tells the server when what clients show of the session changed. It
// also marks a Claude session unread when its hooks report that it finished
// working (what `lam daemon` did by asking every two seconds).
func (h *hostSession) publish(seen *paneSeen) {
	snap := h.activitySnapshot()
	h.signals(&snap)
	h.mu.Lock()
	clients := len(h.clients)
	h.mu.Unlock()
	name := h.currentName()
	h.markClaudeUnread(seen, name, snap.Program)
	key := panePublishKey{
		state:   snap.State,
		agent:   snap.Agent,
		program: snap.Program,
		title:   snap.Title,
		notice:  snap.Notice,
		unread:  hasUnread(name),
		clients: clients,
	}
	if !seen.hasKey || key != seen.key {
		seen.hasKey = true
		seen.key = key
		h.changed()
	}
}

// markClaudeUnread follows Claude's hook status: working to waiting marks
// the session unread, waiting to working clears it.
func (h *hostSession) markClaudeUnread(seen *paneSeen, name, program string) {
	if program != "claude" {
		seen.claude = false
		return
	}
	status := ""
	if data, err := os.ReadFile(claudeStatusPath(name)); err == nil {
		status = strings.TrimSpace(string(data))
	}
	prev, had := seen.claudeStatus, seen.claude
	seen.claude, seen.claudeStatus = true, status
	if !had {
		return
	}
	prevIdle := prev == "waiting" || prev == ""
	nowIdle := status == "waiting" || status == ""
	switch {
	case !prevIdle && nowIdle:
		writeUnreadMarker(name)
	case prevIdle && !nowIdle:
		_ = os.Remove(claudeUnreadPath(name))
	}
}

// changed tells the session's server, if it has one, that clients should
// look again.
func (h *hostSession) changed() {
	if f := h.onChange.Load(); f != nil {
		(*f)()
	}
}

// foregroundReuse is how long the program found in front of the pane is
// trusted while its process group stays the same: reading every process's
// command line on each look cost most of an idle server's time.
const foregroundReuse = 2 * time.Second

type foregroundCache struct {
	mu    sync.Mutex
	group int
	pid   int
	name  string
	at    time.Time
}

// foreground is foregroundProgram for the session's pty, reused while the
// foreground process group has not changed.
func (h *hostSession) foreground() (int, string) {
	group := foregroundPID(h.ptmx)
	c := &h.fg
	c.mu.Lock()
	defer c.mu.Unlock()
	reuse := foregroundReuse
	if d, ok := watchIntervalOverride(); ok && d < reuse {
		reuse = d
	}
	if group != 0 && group == c.group && time.Since(c.at) < reuse {
		return c.pid, c.name
	}
	pid, name := foregroundProgram(h.ptmx)
	c.group, c.pid, c.name, c.at = group, pid, name, time.Now()
	return pid, name
}
