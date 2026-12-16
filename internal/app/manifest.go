package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// The manifest remembers sessions so they can be reopened after their hosts
// are gone (reboot, crash, logout). A host removes its entry when the session
// is stopped on purpose or its command exits by itself, and keeps it when the
// host is ended by a signal.

type manifestEntry struct {
	Name    string `json:"name"`
	CWD     string `json:"cwd"`
	Command string `json:"command"`
	Agent   string `json:"agent,omitempty"` // the agent last seen in the pane's foreground, as its command line
	// AgentSession is that agent's own conversation, as its integration
	// reported it (report.go) or, for agy, as its open files show.
	AgentSession *agentSession `json:"agentSession,omitempty"`
	Created      time.Time     `json:"created"`
}

func manifestPath() string { return filepath.Join(stateDir(), "sessions.json") }

// managedTerminalName reports whether name is an integrated-terminal session,
// which is scratch space and never restored.
func managedTerminalName(name string) bool { return strings.HasPrefix(name, "term-") }

func readManifest() []manifestEntry {
	data, err := os.ReadFile(manifestPath())
	if err != nil {
		return nil
	}
	var entries []manifestEntry
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	return entries
}

// updateManifest applies fn to the manifest under an exclusive lock, since
// every session host writes to it.
func updateManifest(fn func([]manifestEntry) []manifestEntry) error {
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(manifestPath()+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	// Closing lock releases the lock.

	entries := fn(readManifest())
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(manifestPath(), data, 0o600)
}

func manifestRecord(entry manifestEntry) {
	if managedTerminalName(entry.Name) {
		return
	}
	_ = updateManifest(func(entries []manifestEntry) []manifestEntry {
		for i := range entries {
			if entries[i].Name == entry.Name {
				entry.Created = entries[i].Created // keep the original order
				entries[i] = entry
				return entries
			}
		}
		return append(entries, entry)
	})
}

// manifestSetAgent notes the agent running in a session's pane ("" for none).
// The conversation noted for another agent, or for none, is forgotten.
func manifestSetAgent(name, agent string) {
	manifestEdit(name, func(e *manifestEntry) {
		e.Agent = agent
		if e.AgentSession != nil && e.AgentSession.Agent != agentByName(commandName(agent)) {
			e.AgentSession = nil
		}
	})
}

// manifestSetAgentSession notes the conversation of the agent in a
// session's pane.
func manifestSetAgentSession(name string, s agentSession) {
	manifestEdit(name, func(e *manifestEntry) { e.AgentSession = &s })
}

// manifestEdit applies edit to the entry of the session called name.
func manifestEdit(name string, edit func(*manifestEntry)) {
	_ = updateManifest(func(entries []manifestEntry) []manifestEntry {
		for i := range entries {
			if entries[i].Name == name {
				edit(&entries[i])
			}
		}
		return entries
	})
}

// restoreCommand is what a restored session runs: the agent last seen in
// its pane, or the command it was started with, resumed: in its own
// conversation when that is known, else in its last one in the folder.
func (e manifestEntry) restoreCommand() string {
	command := e.Agent
	if command == "" {
		command = e.Command
	}
	if resumed, ok := resumeSessionCommand(command, e.AgentSession); ok {
		return resumed
	}
	return resumeCommand(command)
}

func manifestForget(names ...string) {
	drop := make(map[string]struct{}, len(names))
	for _, name := range names {
		drop[name] = struct{}{}
	}
	_ = updateManifest(func(entries []manifestEntry) []manifestEntry {
		kept := entries[:0]
		for _, e := range entries {
			if _, ok := drop[e.Name]; !ok {
				kept = append(kept, e)
			}
		}
		return kept
	})
}

func manifestRename(oldName, newName string) {
	manifestEdit(oldName, func(e *manifestEntry) { e.Name = newName })
}

// restorableSessions are manifest entries with no live session, oldest first.
func restorableSessions() []manifestEntry {
	live, err := listSessionsWithError()
	if err != nil {
		return nil
	}
	running := make(map[string]struct{}, len(live))
	for _, s := range live {
		running[s.Name] = struct{}{}
	}
	var out []manifestEntry
	for _, e := range readManifest() {
		if _, ok := running[e.Name]; !ok && !managedTerminalName(e.Name) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// restoreSessions recreates sessions from the manifest. Sessions whose
// directory no longer exists are dropped from it.
func restoreSessions(entries []manifestEntry) (restored int, failures []string) {
	for _, e := range entries {
		if e.CWD != "" {
			if st, err := os.Stat(e.CWD); err != nil || !st.IsDir() {
				failures = append(failures, e.Name+": directory is gone")
				manifestForget(e.Name)
				continue
			}
		}
		if err := newSession(e.Name, e.CWD, e.restoreCommand()); err != nil {
			failures = append(failures, e.Name+": "+err.Error())
			continue
		}
		restored++
	}
	return restored, failures
}

func restoreCmd(args []string) error {
	list := false
	for _, a := range args {
		if a != "--list" {
			return fmt.Errorf("usage: lam restore [--list]")
		}
		list = true
	}
	entries := restorableSessions()
	if len(entries) == 0 {
		fmt.Println("Nothing to restore.")
		return nil
	}
	if list {
		for _, e := range entries {
			fmt.Printf("%s\t%s\t%s\n", e.Name, e.CWD, e.restoreCommand())
		}
		return nil
	}
	restored, failures := restoreSessions(entries)
	fmt.Printf("Restored %d session(s).\n", restored)
	for _, f := range failures {
		fmt.Fprintln(os.Stderr, "  "+f)
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d session(s) could not be restored", len(failures))
	}
	return nil
}

// restoreNamed restores the restorable sessions called names. The commands
// come from this machine's manifest, never from the caller.
func restoreNamed(names []string) (restored int, failures []string) {
	want := make(map[string]struct{}, len(names))
	for _, name := range names {
		want[name] = struct{}{}
	}
	var entries []manifestEntry
	for _, e := range restorableSessions() {
		if _, ok := want[e.Name]; ok {
			entries = append(entries, e)
		}
	}
	return restoreSessions(entries)
}
