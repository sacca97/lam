package app

import "time"

// What clients show of a session changes in the host: its state, title,
// notice, foreground program, unread mark or attached clients. The host
// notices on each look at the pane and tells its server, which tells every
// window watching (server.go), so no one has to ask every second.

// paneShown is what clients show of a session.
type paneShown struct {
	reading paneReading
	cwd     string
	branch  string
	title   string
	notice  string
	unread  bool
	clients int
}

// publish tells the server when what clients show of the session changed.
func (h *hostSession) publish(w *paneWatch, r paneReading) {
	h.mu.Lock()
	clients := len(h.clients)
	h.mu.Unlock()
	now := paneShown{reading: r, cwd: h.metaSnapshot().CWD, title: h.shownTitle(r), unread: h.unread.Load(), clients: clients}
	if b := h.branch.Load(); b != nil {
		now.branch = *b
	}
	if n := h.notice.Load(); n != nil {
		now.notice = n.Text
	}
	h.noteWaiting(r.State == agentBlocked || now.unread)
	if w.shown == nil || *w.shown != now {
		w.shown = &now
		h.changed()
	}
}

// noteWaiting keeps since when the session waits for someone.
func (h *hostSession) noteWaiting(waiting bool) {
	if !waiting {
		h.waitingSince.Store(0)
		return
	}
	h.waitingSince.CompareAndSwap(0, time.Now().UnixNano())
}

// changed tells the session's server, if it has one, that clients should
// look again.
func (h *hostSession) changed() {
	if f := h.onChange.Load(); f != nil {
		(*f)()
	}
}
