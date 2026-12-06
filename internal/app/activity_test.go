package app

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestClassifyActivity(t *testing.T) {
	t.Parallel()
	now := time.Now()
	recent := now.Add(-2 * time.Second)
	stale := now.Add(-time.Minute)
	for name, tc := range map[string]struct {
		in   activitySignals
		want agentState
	}{
		"unknown before any output":        {activitySignals{Now: now}, agentUnknown},
		"sustained output":                 {activitySignals{Now: now, LastOutputAt: recent, RecentBytes: 4000}, agentWorking},
		"a trickle is not activity":        {activitySignals{Now: now, LastOutputAt: recent, RecentBytes: 40}, agentIdle},
		"old output":                       {activitySignals{Now: now, LastOutputAt: stale, RecentBytes: 4000}, agentIdle},
		"idle prompt beats redraws":        {activitySignals{Now: now, LastOutputAt: recent, RecentBytes: 4000, IdlePrompt: true}, agentIdle},
		"silent build is active":           {activitySignals{Now: now, LastOutputAt: stale, CPUBusy: true}, agentWorking},
		"waiting agent is quiet":           {activitySignals{Now: now, LastOutputAt: recent, RecentBytes: 4000, AgentStatus: "waiting"}, agentIdle},
		"waiting agent with busy children": {activitySignals{Now: now, LastOutputAt: recent, CPUBusy: true, AgentStatus: "waiting"}, agentWorking},
		"an agent's CPU alone is not work": {activitySignals{Now: now, LastOutputAt: stale, CPUBusy: true, Agent: true}, agentIdle},
		"an agent computing and printing":  {activitySignals{Now: now, LastOutputAt: recent, RecentBytes: 100, CPUBusy: true, Agent: true}, agentWorking},
		"agent reports work":               {activitySignals{Now: now, LastOutputAt: stale, AgentStatus: "working"}, agentWorking},
		"busy shell with no child":         {activitySignals{Now: now, IdlePrompt: true, CPUBusy: true}, agentWorking},
	} {
		if got := classifyActivity(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestOutputMeterSlidesOffOldBytes(t *testing.T) {
	t.Parallel()
	var m outputMeter
	t0 := time.Unix(1000, 0)
	m.add(300, t0)
	if got := m.add(300, t0.Add(3*time.Second)); got != 600 {
		t.Fatalf("sum = %d", got)
	}
	if got := m.recent(t0.Add(11 * time.Second)); got != 300 {
		t.Fatalf("after the first bucket expired: %d", got)
	}
	if got := m.recent(t0.Add(30 * time.Second)); got != 0 {
		t.Fatalf("after everything expired: %d", got)
	}
}

func TestCPUSamplerSeesBusyAndIdleProcesses(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	spin := exec.Command("sh", "-c", "while :; do :; done")
	if err := spin.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = spin.Process.Kill(); _ = spin.Wait() }()
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()

	busy := &cpuSampler{pid: spin.Process.Pid}
	idle := &cpuSampler{pid: sleeper.Process.Pid}
	now := time.Now()
	busy.Busy(now)
	idle.Busy(now)
	time.Sleep(400 * time.Millisecond)
	later := now.Add(activityCPUInterval) // the sampler's own clock
	busy.Busy(later)
	idle.Busy(later)
	time.Sleep(400 * time.Millisecond)
	later = later.Add(activityCPUInterval)
	if !busy.Busy(later) { // two busy samples in a row
		t.Error("a spinning process was not seen as busy")
	}
	if idle.Busy(later) {
		t.Error("a sleeping process was seen as busy")
	}
}

func TestCPUSamplerDoesNotAverageOverALongGap(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	spin := exec.Command("sh", "-c", "while :; do :; done")
	if err := spin.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = spin.Process.Kill(); _ = spin.Wait() }()
	s := &cpuSampler{pid: spin.Process.Pid}
	now := time.Now()
	s.Busy(now)
	time.Sleep(100 * time.Millisecond)
	// Five minutes later the old sample is worthless: start over rather than
	// dividing a few CPU seconds by the whole gap.
	if s.Busy(now.Add(5 * time.Minute)) {
		t.Error("answered from an average over the gap")
	}
	time.Sleep(400 * time.Millisecond)
	at := now.Add(5*time.Minute + activityCPUInterval)
	s.Busy(at)
	time.Sleep(400 * time.Millisecond)
	if !s.Busy(at.Add(activityCPUInterval)) {
		t.Error("the spinning process was not seen after the fresh baseline")
	}
}
