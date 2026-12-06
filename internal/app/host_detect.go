package app

import (
	"os"
	"time"

	gh "go.mitchellh.com/libghostty"
)

// The host watches its pane as herdr's detection task does (src/pane.rs and
// src/pane/agent_detection.rs): which agent is in the foreground, and what
// its live screen says it is doing (detect.go). The timings are herdr's.
const (
	paneWatchEvery       = 300 * time.Millisecond
	quietPaneEvery       = time.Second     // a pane with no agent and no output
	quietPaneAfter       = 2 * time.Second // of no output
	pendingIdleRecheck   = 100 * time.Millisecond
	pendingIdleConfirms  = 3                      // looks at idle before a working agent counts as idle
	pendingIdleCap       = 700 * time.Millisecond // or this long, whichever comes first
	agentStartupGrace    = 3 * time.Second        // an agent's first screens are its start-up
	agentMissConfirmLoss = 6                      // looks without the agent before it is gone
)

// paneAgentState is the agent in a pane and its state, as last published.
// State is empty while it is not known yet.
type paneAgentState struct {
	Agent string
	State string
}

// screenText is the live screen as plain text, as herdr's detection reads it.
func (h *hostSession) screenText() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.termClosed {
		return ""
	}
	start, err1 := h.term.GridRef(gh.Point{Tag: gh.PointTagActive, X: 0, Y: 0})
	end, err2 := h.term.GridRef(gh.Point{Tag: gh.PointTagActive, X: uint16(h.cols - 1), Y: uint32(h.rows - 1)})
	if err1 != nil || err2 != nil {
		return ""
	}
	f, err := gh.NewFormatter(h.term,
		gh.WithFormatterFormat(gh.FormatterFormatPlain),
		gh.WithFormatterSelection(&gh.Selection{Start: *start, End: *end}),
		gh.WithFormatterTrim(true))
	if err != nil {
		return ""
	}
	defer f.Close()
	s, _ := f.FormatString()
	return s
}

// paneWatch is the state the watch keeps between looks.
type paneWatch struct {
	agent       string    // the agent in the foreground
	misses      int       // looks in a row without it
	graceUntil  time.Time // its start-up screens are not read until then
	state       string    // as published
	idleSince   time.Time // a working agent first looked idle; zero when not pending
	idleLooks   int
	checked     bool
	lastGen     uint64 // what the last screen read saw, to skip reads of an unchanged pane
	lastTitle   *string
	lastProg    *string
	recordedCmd string // the agent command line in the restore list
}

func watchIntervalOverride() (time.Duration, bool) {
	if s := os.Getenv("LAM_WATCH_INTERVAL"); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d, true
		}
	}
	return 0, false
}

// watchPane looks at the pane until the session ends.
func (h *hostSession) watchPane() {
	var w paneWatch
	var seen paneSeen
	every, quiet, recheck := paneWatchEvery, quietPaneEvery, pendingIdleRecheck
	if d, ok := watchIntervalOverride(); ok {
		every, quiet = d, d
		if d < recheck {
			recheck = d
		}
	}
	timer := time.NewTimer(every)
	defer timer.Stop()
	for {
		select {
		case <-h.exited:
			return
		case <-h.handed:
			return
		case <-timer.C:
		}
		now := time.Now()
		h.lookAtPane(&w, now)
		h.publish(&seen)
		h.keepAwakeWhileWorking()
		switch {
		case !w.idleSince.IsZero():
			timer.Reset(recheck)
		case w.agent == "" && now.Sub(time.Unix(0, h.lastOutputAt.Load())) > quietPaneAfter:
			// A shell at rest: starting an agent prints first, so a look a
			// second is soon enough, and twenty idle shells cost little.
			timer.Reset(quiet)
		default:
			timer.Reset(every)
		}
	}
}

// lookAtPane is one look: the agent in front, then its screen.
func (h *hostSession) lookAtPane(w *paneWatch, now time.Time) {
	fg, program := h.foreground()
	h.program.Store(&program)
	if fg != 0 {
		h.noteAgentForRestore(w, fg, program)
	}
	agent := ""
	if isAgentProgram(program) {
		agent = program
	}
	switch {
	case agent != "" && agent != w.agent:
		// A new agent: its state starts unknown and its first screens wait.
		*w = paneWatch{agent: agent, graceUntil: now.Add(agentStartupGrace), recordedCmd: w.recordedCmd}
		h.publishAgent(w, "")
		return
	case agent == "" && w.agent != "":
		if w.misses++; w.misses < agentMissConfirmLoss {
			return
		}
		*w = paneWatch{recordedCmd: w.recordedCmd}
		h.paneAgent.Store(nil)
		return
	case agent == "":
		return
	}
	w.misses = 0
	if now.Before(w.graceUntil) {
		return
	}
	// Nothing new on screen: the last reading stands.
	gen, title, prog := h.termGen.Load(), h.rawTitle.Load(), h.progress.Load()
	if w.idleSince.IsZero() && w.checked && gen == w.lastGen && title == w.lastTitle && prog == w.lastProg {
		return
	}
	w.checked, w.lastGen, w.lastTitle, w.lastProg = true, gen, title, prog
	in := detectInput{Screen: h.screenText()}
	if title != nil {
		in.Title = *title
	}
	if prog != nil {
		in.Progress = *prog
	}
	d := detectAgentState(agent, in)
	if d.Skip || d.State == agentUnknown {
		w.idleSince = time.Time{}
		return
	}
	// Working to idle without the prompt in view waits for a few more looks:
	// between two steps the spinner can be gone for a moment.
	if w.state == agentWorking && d.State == agentIdle && !d.Visible {
		if w.idleSince.IsZero() {
			w.idleSince, w.idleLooks = now, 0
			return
		}
		if w.idleLooks++; w.idleLooks < pendingIdleConfirms && now.Sub(w.idleSince) < pendingIdleCap {
			return
		}
	}
	w.idleSince = time.Time{}
	h.publishAgent(w, d.State)
}

// publishAgent records the agent's state; a working agent that stops makes
// the session Done, as herdr's done.
func (h *hostSession) publishAgent(w *paneWatch, state string) {
	prev := w.state
	w.state = state
	h.paneAgent.Store(&paneAgentState{Agent: w.agent, State: state})
	if prev != state {
		h.snapMu.Lock()
		h.snapAt = time.Time{} // the next list sees it at once
		h.snapMu.Unlock()
	}
	if prev == agentWorking && state == agentIdle {
		h.needsAttention("")
	}
}

// noteAgentForRestore keeps in the restore list the command line of the
// agent in the foreground, so a pane that ends with a reboot comes back with
// its agent resumed. A shell back in front clears it; any other program (an
// editor, a build) leaves it.
func (h *hostSession) noteAgentForRestore(w *paneWatch, fg int, program string) {
	line := w.recordedCmd
	switch {
	case isAgentProgram(program):
		if line != "" && commandName(line) == program {
			return // the same agent: its arguments are read once
		}
		line = commandLine(processArgv(fg))
	case isShellProgram(program):
		line = ""
	}
	if line != w.recordedCmd {
		w.recordedCmd = line
		manifestSetAgent(h.currentName(), line)
	}
}

// keepAwakeWhileWorking keeps the machine from sleeping while the agent in the
// pane is working, as its screen says: thinking that prints nothing counts,
// and so does an agent working with no window open. Once it is idle or waiting
// for an answer, the assertion ends a grace period later.
func (h *hostSession) keepAwakeWhileWorking() {
	if st := h.paneAgent.Load(); st != nil && st.State == agentWorking {
		h.awake.Touch()
	}
}

// screenJudged reports whether the pane's agent is judged from its screen:
// then its output alone does not keep the machine awake, since an idle agent
// redraws too.
func (h *hostSession) screenJudged() bool {
	st := h.paneAgent.Load()
	return st != nil && st.State != ""
}
