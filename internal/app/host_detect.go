package app

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The host watches its pane as herdr's detection task does (src/pane.rs and
// src/pane/agent_detection.rs): which agent is in the foreground, and what
// its live screen says it is doing (detect.go). The timings are herdr's.
// Each look also weighs what else the host can tell (activity.go) into the
// one state clients are shown.
const (
	paneWatchEvery       = 300 * time.Millisecond
	quietPaneEvery       = time.Second     // a pane with no agent and no output
	quietPaneAfter       = 2 * time.Second // of no output
	pendingIdleRecheck   = 100 * time.Millisecond
	pendingIdleConfirms  = 3                      // looks at idle before a working agent counts as idle
	pendingIdleCap       = 700 * time.Millisecond // or this long, whichever comes first
	agentStartupGrace    = 3 * time.Second        // an agent's first screens are its start-up
	agentMissConfirmLoss = 6                      // looks without the agent before it is gone
	// foregroundReuse is how long the program found in front of the pane is
	// trusted while its process group stays the same: reading every process's
	// command line on each look cost most of an idle server's time.
	foregroundReuse = 2 * time.Second
	// agyLookEvery is how often the files of the same agy are read for its
	// conversation, which it can switch.
	agyLookEvery = 10 * time.Second
)

// paneReading is what the last look made of the pane.
type paneReading struct {
	Program string     `json:"program,omitempty"` // the program in the foreground
	Agent   agentKind  `json:"agent,omitempty"`   // the agent in front; noAgent makes it a terminal
	Screen  agentState `json:"screen,omitempty"`  // the agent's state as its screen shows it
	State   agentState `json:"state,omitempty"`   // what the session is doing, every signal weighed
	// Reported is what the agent itself says it is doing (program_status.go).
	Reported agentState `json:"reported,omitempty"`
}

// reading is the last look's, or what the session's command says before the
// first look.
func (h *hostSession) currentReading() paneReading {
	if r := h.reading.Load(); r != nil {
		return *r
	}
	return paneReading{Agent: paneAgent("", h.metaSnapshot().Command)}
}

// screenWatch follows the screen of the agent in front between looks.
type screenWatch struct {
	agent      agentKind
	misses     int        // looks in a row without it
	graceUntil time.Time  // its start-up screens are not read until then
	state      agentState // as published
	reported   bool       // it reports its state itself: its screen makes nothing Done
	idleSince  time.Time  // a working agent first looked idle; zero when not pending
	idleLooks  int
	checked    bool
	lastGen    uint64 // what the last screen read saw, to skip reads of an unchanged pane
	lastTitle  *string
	lastProg   *string
}

// paneWatch is what the watch keeps between looks. Only its goroutine uses it.
type paneWatch struct {
	screen      screenWatch
	status      statusWatch
	cpu         cpuSampler
	recordedCmd string // the agent command line in the restore list
	agyPID      int    // the agy whose files were read last, when
	agyAt       time.Time
	agyConv     string // and the conversation they showed
	hookBusy    bool   // Claude's hooks last said it was working
	hookSeen    bool
	fgGroup     int // the foreground, as last read
	fgPID       int
	fgName      string
	fgAt        time.Time
	branchDir   string     // whose branch was read last,
	branchAt    time.Time  // when
	cwdPID      int        // whose folder was read last,
	cwdGen      uint64     // at which output
	shown       *paneShown // what clients were last told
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
	w := paneWatch{cpu: cpuSampler{pid: h.meta.PID}}
	if r := h.reading.Load(); r != nil && r.Screen != agentUnknown {
		// Handed over: the agent's state stands until its screen says otherwise.
		w.screen = screenWatch{agent: r.Agent, state: r.Screen}
	}
	if r := h.reading.Load(); r != nil && r.Reported != agentUnknown {
		w.status = statusWatch{agent: r.Agent, state: r.Reported}
	}
	every, quiet, recheck := paneWatchEvery, quietPaneEvery, pendingIdleRecheck
	if d, ok := watchIntervalOverride(); ok {
		every, quiet, recheck = d, d, min(d, recheck)
	}
	timer := time.NewTimer(every)
	defer timer.Stop()
	for {
		select {
		case <-h.exited:
			return
		case <-timer.C:
		}
		now := time.Now()
		r := h.look(&w, now)
		h.reading.Store(&r)
		if r.State == agentWorking {
			// Work that prints nothing, or with no window open, keeps the
			// machine up; once it stops, the assertion ends a grace period later.
			h.awake.Touch()
		}
		h.publish(&w, r)
		switch {
		case !w.screen.idleSince.IsZero():
			timer.Reset(recheck)
		case r.Agent == noAgent && now.Sub(time.Unix(0, h.lastOutputAt.Load())) > quietPaneAfter:
			// A shell at rest: starting an agent prints first, so a look a
			// second is soon enough, and twenty idle shells cost little.
			timer.Reset(quiet)
		default:
			timer.Reset(every)
		}
	}
}

// look is one look at the pane: the program in front, the agent's screen,
// then the session's state from all of it. An agent whose screen lam can
// read is judged from it, as herdr does, unless its hooks report. What an
// agent reports of itself over its terminal goes before both.
func (h *hostSession) look(w *paneWatch, now time.Time) paneReading {
	meta := h.metaSnapshot()
	fg, program := h.foreground(w, now)
	if fg != 0 {
		h.noteAgentForRestore(w, fg, program)
		h.noteAgyConversation(w, fg, program, now)
		h.followFolder(w, fg)
		h.followBranch(w, now)
	}
	r := paneReading{Program: program, Agent: paneAgent(program, meta.Command)}
	h.noteResumeReports(r.Agent)
	r.Reported = h.reportedState(&w.status, r.Agent, now)
	w.screen.reported = r.Reported != agentUnknown
	r.Screen = h.readScreen(&w.screen, r.Agent, now)

	hook := claudeHookStatus(meta.Name, r.Agent, meta.Created)
	h.followHook(w, r.Agent, hook)
	if r.Reported != agentUnknown {
		r.State = r.Reported
		return r
	}
	if r.Screen != agentUnknown && hook == "" {
		r.State = r.Screen
		return r
	}
	idle := false
	cpuBusy := w.cpu.Busy(now)
	switch {
	case fg != 0:
		// The shell itself in front: at its prompt, whatever it redraws.
		idle = isShellProgram(program) && fg == meta.PID
	case isFallbackShellCommand(meta.Command):
		busy, ok := w.cpu.children, w.cpu.at.Equal(now)
		if !ok {
			busy, ok = processChildrenLive(meta.PID, false)
		}
		idle = ok && !busy
	}
	var lastOutput time.Time
	if t := h.lastOutputAt.Load(); t != 0 {
		lastOutput = time.Unix(0, t)
	}
	r.State = classifyActivity(activitySignals{
		Now:          now,
		LastOutputAt: lastOutput,
		RecentBytes:  h.meter.recent(now),
		IdlePrompt:   idle,
		CPUBusy:      cpuBusy,
		Agent:        r.Agent != noAgent,
		AgentStatus:  hook,
	})
	return r
}

// readScreen follows the screen of the agent in front and returns its state
// as published: unknown while it starts up, for an agent with no rules, and
// for a pane with none.
func (h *hostSession) readScreen(w *screenWatch, agent agentKind, now time.Time) agentState {
	switch {
	case agent == noAgent:
		w.misses++
		if w.misses >= agentMissConfirmLoss {
			*w = screenWatch{}
		}
		return agentUnknown
	case agent != w.agent:
		// A new agent: its state starts unknown and its first screens wait.
		*w = screenWatch{agent: agent, graceUntil: now.Add(agentStartupGrace), reported: w.reported}
		return agentUnknown
	}
	w.misses = 0
	if now.Before(w.graceUntil) {
		return agentUnknown
	}
	in, changed := h.newScreen(w)
	if !changed { // nothing new on screen: the last reading stands
		return w.state
	}
	d := detectAgentState(agent, in)
	if d.Skip || d.State == agentUnknown {
		w.idleSince = time.Time{}
		return w.state
	}
	if w.waitForIdle(d, now) {
		return w.state
	}
	w.idleSince = time.Time{}
	if w.state == agentWorking && d.State == agentIdle && !w.reported {
		h.needsAttention("") // a working agent that stops makes the session Done, as herdr's done
	}
	w.state = d.State
	return w.state
}

// newScreen is what detection reads on screen, and false when nothing
// changed there since the last look.
func (h *hostSession) newScreen(w *screenWatch) (detectInput, bool) {
	gen, title, prog := h.termGen.Load(), h.rawTitle.Load(), h.progress.Load()
	if w.idleSince.IsZero() && w.checked && gen == w.lastGen && title == w.lastTitle && prog == w.lastProg {
		return detectInput{}, false
	}
	w.checked, w.lastGen, w.lastTitle, w.lastProg = true, gen, title, prog
	in := detectInput{Screen: h.screenText()}
	if title != nil {
		in.Title = *title
	}
	if prog != nil {
		in.Progress = *prog
	}
	return in, true
}

// waitForIdle reports whether a reading of idle waits for a few more looks:
// working to idle without the prompt in view, since between two steps the
// spinner can be gone for a moment.
func (w *screenWatch) waitForIdle(d agentDetection, now time.Time) bool {
	if w.state != agentWorking || d.State != agentIdle || d.Visible {
		return false
	}
	if w.idleSince.IsZero() {
		w.idleSince, w.idleLooks = now, 0
	}
	w.idleLooks++
	return w.idleLooks <= pendingIdleConfirms && now.Sub(w.idleSince) < pendingIdleCap
}

// followHook follows what Claude's hooks report: finishing work marks the
// session unread, starting again clears it.
func (h *hostSession) followHook(w *paneWatch, agent agentKind, hook string) {
	if agent != claudeAgent {
		w.hookSeen = false
		return
	}
	busy := hookSaysWorking(hook)
	if w.hookSeen && busy != w.hookBusy && !w.screen.reported {
		h.unread.Store(!busy)
	}
	w.hookSeen, w.hookBusy = true, busy
}

// noteAgentForRestore keeps in the restore list the command line of the
// agent in the foreground, so a pane that ends with a reboot comes back with
// its agent resumed. A shell back in front clears it; any other program (an
// editor, a build) leaves it.
func (h *hostSession) noteAgentForRestore(w *paneWatch, fg int, program string) {
	line := w.recordedCmd
	switch {
	case agentByName(program) != noAgent:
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

// noteAgyConversation keeps in the restore list the conversation of the agy
// in front. agy has no integration to report it, but holds the lock file
// of its conversation open: antigravity-cli/presence/<conversation>.lock.
func (h *hostSession) noteAgyConversation(w *paneWatch, fg int, program string, now time.Time) {
	if agentByName(program) != agyAgent {
		w.agyPID, w.agyConv = 0, ""
		return
	}
	if fg == w.agyPID && now.Sub(w.agyAt) < agyLookEvery {
		return
	}
	w.agyPID, w.agyAt = fg, now
	id := agyConversation(processOpenFiles(fg))
	if id == "" || id == w.agyConv {
		return
	}
	w.agyConv = id
	manifestSetAgentSession(h.currentName(), agentSession{Agent: agyAgent, ID: id})
}

// agyConversation is the conversation whose presence lock is among the
// paths of open files, or "".
func agyConversation(paths []string) string {
	for _, p := range paths {
		dir, file := filepath.Split(p)
		id, lock := strings.CutSuffix(file, ".lock")
		if lock && strings.HasSuffix(dir, "/antigravity-cli/presence/") && validAgentSession(agyAgent, id) {
			return id
		}
	}
	return ""
}

// followFolder makes the folder of the program in front, the shell after a
// cd or the agent started there, the session's: it is named after it and
// restored in it.
//
// The folder is read again only when the program in front or the screen
// changed: a cd at a prompt prints the next prompt.
func (h *hostSession) followFolder(w *paneWatch, fg int) {
	gen := h.termGen.Load()
	if fg == w.cwdPID && gen == w.cwdGen {
		return
	}
	w.cwdPID, w.cwdGen = fg, gen
	dir := processWorkingDirectory(fg)
	if dir == "" {
		return
	}
	h.metaMu.Lock()
	moved := dir != h.meta.CWD
	h.meta.CWD = dir
	name := h.meta.Name
	h.metaMu.Unlock()
	if moved {
		manifestEdit(name, func(e *manifestEntry) { e.CWD = dir })
	}
}

// branchEvery is how often the git branch is read again.
const branchEvery = 2 * time.Second

// followBranch keeps the git branch of the session's folder.
func (h *hostSession) followBranch(w *paneWatch, now time.Time) {
	dir := h.metaSnapshot().CWD
	if dir == w.branchDir && now.Sub(w.branchAt) < branchEvery {
		return
	}
	w.branchDir, w.branchAt = dir, now
	branch := gitBranch(dir)
	h.branch.Store(&branch)
}

// foreground is foregroundProgram for the session's pty, reused while the
// foreground process group has not changed.
func (h *hostSession) foreground(w *paneWatch, now time.Time) (pid int, name string) {
	group := foregroundPID(h.ptmx)
	reuse := foregroundReuse
	if d, ok := watchIntervalOverride(); ok {
		reuse = min(d, reuse)
	}
	if group == 0 || group != w.fgGroup || now.Sub(w.fgAt) >= reuse {
		w.fgPID, w.fgName = foregroundProgram(h.ptmx)
		w.fgGroup, w.fgAt = group, now
	}
	return w.fgPID, w.fgName
}

// screenJudged reports whether the pane's agent is judged from its screen, or
// from what it reports:
// then its output alone does not keep the machine awake, since an idle agent
// redraws too.
func (h *hostSession) screenJudged() bool {
	r := h.reading.Load()
	return r != nil && (r.Screen != agentUnknown || r.Reported != agentUnknown)
}
