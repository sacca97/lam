package app

// A server from another lam version. A newer lam takes an older server over
// live (handoff.go) when both speak one handoff version, on Linux. Otherwise
// the old server keeps running and cannot answer this lam: it is stale, and
// `lam server --restart` stops it, starts this lam's and brings its sessions
// back from the restore list (manifest.go). Their programs start again.

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

// staleServerError is this machine's server speaking another protocol, one
// this lam could not take over.
type staleServerError struct{ PID int }

func (e *staleServerError) Error() string {
	return fmt.Sprintf("the lam server running here (pid %d) is from another lam version and cannot hand its sessions over; "+
		"`lam server --restart` restarts it and brings its sessions back", e.PID)
}

// staleServerExit is how `lam remote` exits when the server on its host is
// stale, so the connecting lam tells it from other failures (sshStaleServer).
const staleServerExit = 3

// serverStale reports whether err means a server (here, or on a host) must
// be restarted before this lam can use it.
func serverStale(err error) bool {
	var stale *staleServerError
	var se *sshError
	return errors.As(err, &stale) || errors.As(err, &se) && se.kind == sshStaleServer
}

// restartServer stops this machine's server and starts this lam's, then
// restores the sessions the old one had. With no server running it starts
// one.
func restartServer() (restoreResult, error) {
	hello, err := localClient.hello(time.Second)
	if err != nil {
		return restoreResult{}, ensureServer()
	}
	// The sessions are read before the server stops: a server ended by a
	// signal keeps them in the restore list, but an older one may not.
	entries := sessionsOfServer()
	if err := stopProcess(hello.PID); err != nil {
		return restoreResult{}, err
	}
	if err := ensureServer(); err != nil {
		return restoreResult{}, err
	}
	restored, failures := restoreSessions(entries)
	return restoreResult{Restored: restored, Failures: failures}, nil
}

// sessionsOfServer are the restore entries of the sessions the server
// lists, or of every session in the restore list when it does not answer.
func sessionsOfServer() []manifestEntry {
	entries := readManifest()
	live, err := localClient.List()
	keep := func(e manifestEntry) bool { return !managedTerminalName(e.Name) }
	if err == nil {
		names := make(map[string]struct{}, len(live))
		for _, s := range live {
			names[s.Name] = struct{}{}
		}
		keep = func(e manifestEntry) bool { _, ok := names[e.Name]; return ok }
	}
	var out []manifestEntry
	for _, e := range entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// stopProcess ends the process pid: SIGTERM, and SIGKILL after five seconds.
func stopProcess(pid int) error {
	if pid <= 0 || pid == os.Getpid() {
		return fmt.Errorf("not stopping process %d", pid)
	}
	gone := func(within time.Duration) bool {
		for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				return true
			}
		}
		return false
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return fmt.Errorf("stop the lam server (pid %d): %w", pid, err)
	}
	if gone(5 * time.Second) {
		return nil
	}
	logEvent("server %d did not stop on SIGTERM: killing it", pid)
	_ = syscall.Kill(pid, syscall.SIGKILL)
	if gone(2 * time.Second) {
		return nil
	}
	return fmt.Errorf("the lam server (pid %d) did not stop", pid)
}

// restartSummary is the one line that tells how a restart went.
func restartSummary(r restoreResult) string {
	msg := fmt.Sprintf("Restarted the lam server; restored %d session(s)", r.Restored)
	if len(r.Failures) > 0 {
		msg += "; not restored: " + strings.Join(r.Failures, "; ")
	}
	return msg + "."
}

// upgradeServerNote takes the running server over if it is older than this
// lam and can hand its sessions over, and otherwise says how to restart it.
// It starts no server, stops no session, and says nothing when nothing is
// to be done.
func upgradeServerNote() string {
	hello, err := localClient.hello(time.Second)
	if err != nil {
		return ""
	}
	if serverOutdated(hello) {
		err := upgradeServer(hello)
		if err == nil {
			return "The lam server now runs this version; its sessions kept running."
		}
		logEvent("server upgrade: %v", err)
	}
	switch {
	case hello.Protocol != protocolVersion:
		return (&staleServerError{PID: hello.PID}).Error() + "."
	case serverOlder(hello):
		return fmt.Sprintf("The lam server running here (pid %d) is from an older lam and serves its sessions until it exits; "+
			"`lam server --restart` restarts it under this version and brings its sessions back.", hello.PID)
	}
	return ""
}
