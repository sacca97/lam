package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// A session counts as producing output only when it printed at least this
	// much within the meter window: a prompt clock or a blinking cursor stays
	// well below it while a spinner or streamed text is far above.
	activityOutputBytes = 512
	activityMeterWindow = 10
	// What an agent that is computing must also have printed in the window: a
	// spinner or a stream of text, far less than the 512 bytes that count alone.
	activityCPUOutputBytes = 64
	activityCPUInterval    = 2 * time.Second
	// A share of one core over the interval. Idle agents do background work of
	// their own (an opencode tick used about 9% of a core for two seconds every
	// minute), which must not look like work; builds and agents thinking use
	// far more.
	activityCPUThreshold = 0.15
	activityCPUStreak    = 2 // consecutive busy samples before CPU counts
	// Output within this long after a resize is the program redrawing.
	resizeRedrawQuiet   = 1500 * time.Millisecond
	clockTicksPerSecond = 100
)

// activitySignals is everything the host can cheaply tell about a session.
type activitySignals struct {
	Now          time.Time
	LastOutputAt time.Time
	RecentBytes  int    // output within the meter window
	IdlePrompt   bool   // a shell with nothing running in it
	CPUBusy      bool   // the process tree is computing
	Agent        bool   // a coding agent, as opposed to a shell or another program
	AgentStatus  string // what an agent reported about itself, if anything
}

// classifyActivity folds the signals into "active", "quiet" or "" (unknown).
//
//   - Work that burns CPU is active even if it prints nothing, such as a build
//     or a loop inside the shell itself. An agent's CPU counts only with output.
//   - A shell sitting at its prompt is quiet however much its prompt redraws.
//   - An agent that reports it is waiting or idle is quiet unless work runs.
//   - Otherwise sustained output means active; a trickle does not.
func classifyActivity(s activitySignals) string {
	// Agents run helper processes that several sessions share (a server one
	// session started, language servers, MCP servers): their CPU says nothing
	// about which session is working. What a session prints is its own, so for
	// an agent CPU only counts together with some output; a shell's children
	// are its own and CPU alone is enough.
	if s.CPUBusy && (!s.Agent || s.RecentBytes >= activityCPUOutputBytes) {
		return activityActive
	}
	if s.IdlePrompt {
		return activityQuiet
	}
	switch strings.ToLower(s.AgentStatus) {
	case "waiting", "idle":
		return activityQuiet
	case "":
	default:
		return activityActive
	}
	if s.LastOutputAt.IsZero() {
		return ""
	}
	if s.Now.Sub(s.LastOutputAt) < activeOutputWindow && s.RecentBytes >= activityOutputBytes {
		return activityActive
	}
	return activityQuiet
}

// outputMeter counts bytes per second over a short sliding window.
type outputMeter struct {
	mu      sync.Mutex
	seconds [activityMeterWindow]int64 // unix second each bucket belongs to
	bytes   [activityMeterWindow]int
}

func (m *outputMeter) add(n int, now time.Time) int {
	sec := now.Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	i := int(sec % activityMeterWindow)
	if m.seconds[i] != sec {
		m.seconds[i], m.bytes[i] = sec, 0
	}
	m.bytes[i] += n
	return m.sumLocked(sec)
}

func (m *outputMeter) recent(now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sumLocked(now.Unix())
}

func (m *outputMeter) sumLocked(sec int64) int {
	total := 0
	for i := range m.bytes {
		if sec-m.seconds[i] < activityMeterWindow {
			total += m.bytes[i]
		}
	}
	return total
}

// cpuSampler reports whether a process tree used CPU since it last looked. It
// only reads /proc when asked, and at most once per activityCPUInterval.
type cpuSampler struct {
	mu    sync.Mutex
	pid   int
	at    time.Time
	ticks int64
	busy  bool
	run   int // consecutive samples over the threshold
}

func (c *cpuSampler) Busy(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pid <= 0 {
		return false
	}
	if !c.at.IsZero() && now.Sub(c.at) < activityCPUInterval {
		return c.busy
	}
	if now.Sub(c.at) > 3*activityCPUInterval {
		// Too long since the last look: an average over the gap would hide a
		// burst or invent one. Start over and answer from the next sample.
		c.at, c.busy, c.run = time.Time{}, false, 0
	}
	ticks, ok := processTreeTicks(c.pid)
	if !ok {
		c.busy = false
		return false
	}
	if !c.at.IsZero() {
		elapsed := now.Sub(c.at).Seconds()
		if float64(ticks-c.ticks) > activityCPUThreshold*elapsed*clockTicksPerSecond {
			c.run++
		} else {
			c.run = 0
		}
		c.busy = c.run >= activityCPUStreak
	}
	c.at, c.ticks = now, ticks
	return c.busy
}

// processTreeTicks adds up the CPU time of pid and its descendants, including
// the children they already reaped, so short-lived commands still register.
// It is Linux-only; elsewhere ok is false and CPU is simply not a signal.
func processTreeTicks(pid int) (total int64, ok bool) {
	seen := map[int]bool{}
	var walk func(int, int)
	walk = func(p, depth int) {
		if seen[p] || depth > 8 {
			return
		}
		seen[p] = true
		t, good := procStatTicks(p)
		if !good {
			return
		}
		ok = true
		total += t
		children, _ := procChildren(p)
		for _, child := range children {
			walk(child, depth+1)
		}
	}
	walk(pid, 0)
	return total, ok
}

// procStatFields returns the fields of /proc/<pid>/stat that follow the command
// name (the first is the process state). The name is parenthesized and may
// contain spaces, so parsing starts after its final closing parenthesis. A
// zombie or dead process reports ok false.
func procStatFields(pid int) (fields []string, ok bool) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil, false
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return nil, false
	}
	fields = strings.Fields(string(data[end+1:]))
	if len(fields) == 0 || fields[0] == "Z" || fields[0] == "X" {
		return nil, false
	}
	return fields, true
}

// procStatTicks is the CPU time of one process and the children it reaped:
// utime, stime, cutime and cstime are fields 11 to 14.
func procStatTicks(pid int) (int64, bool) {
	f, ok := procStatFields(pid)
	if !ok || len(f) < 15 {
		return 0, false
	}
	var sum int64
	for _, i := range []int{11, 12, 13, 14} {
		v, err := strconv.ParseInt(f[i], 10, 64)
		if err != nil {
			return 0, false
		}
		sum += v
	}
	return sum, true
}

// procChildren lists the children of pid. A child is listed under the thread
// that forked it, so every thread's list is read.
func procChildren(pid int) ([]int, error) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "task")
	tasks, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, task := range tasks {
		data, err := os.ReadFile(filepath.Join(dir, task.Name(), "children"))
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(data)) {
			if n, err := strconv.Atoi(field); err == nil {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

// agentStatus reads what Claude, running in session name, reported about
// itself. The report only counts when it is newer than the session.
func agentStatus(name, agent string, created time.Time) string {
	if agent != "claude" {
		return ""
	}
	path := fmt.Sprintf("/tmp/claude-status-%s", name)
	info, err := os.Stat(path)
	if err != nil || info.ModTime().Before(created) {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// isAgentCommand says whether a session runs one of the coding agents lam knows.
func isAgentCommand(command string) bool {
	return slices.Contains(supportedLaunchers, commandName(command))
}

// paneAgent is the agent in a pane: the program in its foreground when that
// is known, else the command the session was started with. Empty for none.
func paneAgent(program, command string) string {
	if program != "" {
		if isAgentProgram(program) {
			return program
		}
		return ""
	}
	if isAgentCommand(command) {
		return commandName(command)
	}
	return ""
}
