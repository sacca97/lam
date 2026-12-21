package app

// What programs report of themselves over their terminal with OSC 7501, the
// Program Status Protocol
// (https://www.superlogical.com/rex/docs/build/program-status): idle,
// working, blocked, done or failed. Claude Code, Codex, pi, omp and opencode
// send it, over ssh too, with no hooks installed. libghostty parses the
// reports and answers the query for support.
//
// Anything printed can carry a report, so one counts only while an agent lam
// knows is in front, and only if it names that agent or none. The worst a
// forged one does is show a wrong state.

import (
	"slices"
	"strings"
	"time"

	gh "go.mitchellh.com/libghostty"
)

const (
	maxStatusRecords = 64 // the least the protocol asks for
	// statusBeforeAgent is how long before an agent was seen in front a
	// report can have been its own: older ones are of what ran before it.
	statusBeforeAgent = 5 * time.Second
)

// statusRecord is the last report for one ID; "" is the program itself, and
// a slash puts one record under another.
type statusRecord struct {
	ID       string     `json:"id,omitempty"`
	App      string     `json:"app,omitempty"`
	State    agentState `json:"state,omitempty"`
	Finished bool       `json:"finished,omitempty"` // done or failed, rather than at rest
	Error    string     `json:"error,omitempty"`    // why it failed
	At       time.Time  `json:"at"`
	Noted    bool       `json:"noted,omitempty"` // its finish made the session Done already
}

// programReport keeps a report. It runs inside VTWrite, under h.mu.
func (h *hostSession) programReport(_ *gh.Terminal, p gh.ProgramStatus) {
	r := statusRecord{ID: p.ID, App: p.App, At: time.Now()}
	switch p.State {
	case gh.ProgramStatusStateIdle:
		r.State = agentIdle
	case gh.ProgramStatusStateWorking:
		r.State = agentWorking
	case gh.ProgramStatusStateBlocked:
		r.State = agentBlocked
	case gh.ProgramStatusStateDone:
		r.State, r.Finished = agentIdle, true
	case gh.ProgramStatusStateError:
		r.State, r.Finished, r.Error = agentIdle, true, "Failed"
		if msg := cleanSignalText(p.Message); msg != "" {
			r.Error += ": " + msg
		}
	case gh.ProgramStatusStateClear:
		h.statusMu.Lock()
		h.statuses = slices.DeleteFunc(h.statuses, func(old statusRecord) bool {
			return r.ID == "" || old.ID == r.ID || strings.HasPrefix(old.ID, r.ID+"/")
		})
		h.statusMu.Unlock()
		return
	default:
		return // from a later version of the protocol
	}
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	h.statuses = append(slices.DeleteFunc(h.statuses, func(old statusRecord) bool { return old.ID == r.ID }), r)
	if len(h.statuses) > maxStatusRecords { // the last updated are at the end
		h.statuses = slices.Delete(h.statuses, 0, 1)
	}
}

// statusWatch is what the pane's watch keeps of the reports between looks.
type statusWatch struct {
	agent  agentKind // whose reports they are
	misses int       // looks in a row without it
	state  agentState
}

// reportedState is what the agent in front says it is doing, agentUnknown
// when it reports nothing. A finish it had not reported before makes the
// session Done.
func (h *hostSession) reportedState(w *statusWatch, agent agentKind, now time.Time) agentState {
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	if agent == noAgent {
		// It may be gone for a moment, while a program it runs is in front.
		if w.misses++; w.agent != noAgent && w.misses >= agentMissConfirmLoss {
			h.statuses, *w = nil, statusWatch{}
		}
		return agentUnknown
	}
	w.misses = 0
	if agent != w.agent {
		h.statuses = slices.DeleteFunc(h.statuses, func(r statusRecord) bool { return now.Sub(r.At) > statusBeforeAgent })
		*w = statusWatch{agent: agent}
	}
	r := decidingRecord(h.statuses, agent)
	if r == nil {
		w.state = agentUnknown
		return agentUnknown
	}
	stopped := w.state == agentWorking && r.State == agentIdle && agent.spec().endsIdle
	if r.Finished && !r.Noted || stopped {
		r.Noted = true
		h.needsAttention(r.Error)
	}
	w.state = r.State
	return r.State
}

// decidingRecord is the record that says what the agent is doing: one that
// is blocked, whichever it is, else the program's own, else one working,
// else the last. nil when none is the agent's.
func decidingRecord(records []statusRecord, agent agentKind) *statusRecord {
	var best *statusRecord
	rank := func(r *statusRecord) int {
		switch {
		case r.State == agentBlocked:
			return 3
		case r.ID == "":
			return 2
		case r.State == agentWorking:
			return 1
		}
		return 0
	}
	for i := range records {
		r := &records[i]
		if app := recordApp(records, r); app != "" && agentByName(app) != agent {
			continue
		}
		if best == nil || rank(r) >= rank(best) {
			best = r
		}
	}
	return best
}

// recordApp is the program a record names, or the nearest one above it does.
func recordApp(records []statusRecord, r *statusRecord) string {
	for id, app := r.ID, r.App; ; {
		if app != "" || id == "" {
			return app
		}
		id = id[:max(0, strings.LastIndexByte(id, '/'))]
		if i := slices.IndexFunc(records, func(p statusRecord) bool { return p.ID == id }); i >= 0 {
			app = records[i].App
		}
	}
}
