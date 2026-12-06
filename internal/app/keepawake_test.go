package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func newStubKeepAwake() (*keepAwake, *atomic.Int32) {
	var starts atomic.Int32
	k := newKeepAwake()
	k.command = func(int) *exec.Cmd { starts.Add(1); return exec.Command("sleep", "30") }
	return k, &starts
}

// waitHeld waits for the background start to settle.
func waitHeld(k *keepAwake, want bool) bool {
	return waitHeldFor(k, want, 2*time.Second)
}

func waitHeldFor(k *keepAwake, want bool, d time.Duration) bool {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if k.Held() == want {
			return true
		}
	}
	return k.Held() == want
}

func TestKeepAwakeHoldsWhileActiveAndReleasesAfterGrace(t *testing.T) {
	t.Parallel()
	k, starts := newStubKeepAwake()
	k.grace = 80 * time.Millisecond
	k.throttle = 50 * time.Millisecond
	defer k.Release()

	k.Touch()
	k.Touch() // within throttle: no second helper
	if !waitHeld(k, true) || starts.Load() != 1 {
		t.Fatalf("held=%v starts=%d", k.Held(), starts.Load())
	}
	if !waitHeld(k, false) {
		t.Fatal("assertion outlived the grace period")
	}
	time.Sleep(60 * time.Millisecond) // past the throttle
	k.Touch()
	if !waitHeld(k, true) || starts.Load() != 2 {
		t.Fatalf("not retaken: held=%v starts=%d", k.Held(), starts.Load())
	}
}

func TestKeepAwakeCanBeDisabled(t *testing.T) {
	t.Setenv("LAM_KEEP_AWAKE", "0")
	k, starts := newStubKeepAwake()
	k.Touch()
	if k.Held() || starts.Load() != 0 {
		t.Fatal("disabled keep-awake started a helper")
	}
}

func TestKeepAwakeWithoutHelperIsHarmless(t *testing.T) {
	t.Parallel()
	k := newKeepAwake()
	k.command = func(int) *exec.Cmd { return nil }
	k.Touch()
	if k.Held() {
		t.Fatal("held without a helper")
	}
}

func TestKeepAwakeReleaseEndsTheHelpersChildToo(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	k := newKeepAwake()
	k.command = func(int) *exec.Cmd {
		return exec.Command("sh", "-c", "sleep 30 & echo $! > "+pidFile+"; wait")
	}
	k.Touch()
	waitHeld(k, true)
	var child int
	for deadline := time.Now().Add(2 * time.Second); child == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(pidFile); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
	}
	if child == 0 {
		t.Fatal("the helper never started its child")
	}
	k.Release()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if syscall.Kill(child, 0) != nil {
			return
		}
	}
	_ = syscall.Kill(child, syscall.SIGKILL)
	t.Fatal("the helper's child outlived Release")
}

func TestKeepAwakeRestartsAHelperThatEndedByItself(t *testing.T) {
	t.Parallel()
	var starts atomic.Int32
	k := newKeepAwake()
	k.command = func(int) *exec.Cmd {
		if starts.Add(1) == 1 {
			return exec.Command("true") // refused: exits at once
		}
		return exec.Command("sleep", "30")
	}
	k.throttle = 50 * time.Millisecond
	defer k.Release()
	k.Touch()
	if !waitHeld(k, false) {
		t.Fatal("a helper that exited is still counted as holding")
	}
	time.Sleep(60 * time.Millisecond)
	k.Touch()
	if !waitHeld(k, true) || starts.Load() != 2 {
		t.Fatalf("not restarted: held=%v starts=%d", k.Held(), starts.Load())
	}
}

// An agent read from its screen does not keep the machine awake by its
// output once it is idle or waiting for an answer: it redraws then too.
func TestKeepAwakeIgnoresAScreenJudgedAgentsRedraws(t *testing.T) {
	t.Parallel()
	k, _ := newStubKeepAwake()
	k.grace = 80 * time.Millisecond
	k.throttle = 50 * time.Millisecond
	defer k.Release()
	h := &hostSession{termClosed: true, awake: k}

	for _, state := range []agentState{agentIdle, agentBlocked} {
		h.reading.Store(&paneReading{Agent: claudeAgent, Screen: state, State: state})
		h.output([]byte(strings.Repeat("x", 4*activityOutputBytes)))
	}
	if waitHeldFor(k, true, 150*time.Millisecond) {
		t.Fatal("an idle or blocked agent's redraws kept the machine awake")
	}

	// A program lam cannot read keeps it awake by its output.
	h.reading.Store(nil)
	h.output([]byte(strings.Repeat("x", 4*activityOutputBytes)))
	if !waitHeld(k, true) {
		t.Fatal("output of a program not judged from its screen was ignored")
	}
}

func TestServerSharesOneKeepAwakeHelperAcrossSessions(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	k, starts := newStubKeepAwake()
	s := newLamServer()
	s.awake = k
	t.Cleanup(func() {
		k.Release()
		s.mu.Lock()
		if s.idle != nil {
			s.idle.Stop()
		}
		s.mu.Unlock()
	})
	for _, name := range []string{"awake-first", "awake-second"} {
		if err := s.create(createRequest{Name: name, CWD: t.TempDir(), Command: "cat"}); err != nil {
			t.Fatal(err)
		}
		h := s.find(name)
		t.Cleanup(func() {
			h.kill()
			waitFor(t, "session cleanup", 5*time.Second, func() bool { return s.find(name) == nil })
		})
		if h.awake != k {
			t.Fatal("the session did not use the server's inhibitor")
		}
		h.output([]byte(strings.Repeat("x", 4*activityOutputBytes)))
	}
	if !waitHeld(k, true) || starts.Load() != 1 {
		t.Fatalf("held=%v, helper starts=%d", k.Held(), starts.Load())
	}
}
