package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// A machine keeps the splits of its own sessions, so every window on its
// sessions shows the same ones: one on this machine, one connected to it
// from another. A window reads them with the session list and writes the
// whole set back when it changes one; the server then tells the windows
// watching it, which read them again.

// layoutsState is a machine's splits. Known is false until one was saved
// here: a window then offers the splits it kept itself.
type layoutsState struct {
	Known   bool         `json:"known"`
	Layouts []*savedPane `json:"layouts"`
}

var layoutsMu sync.Mutex

func layoutsPath() string { return filepath.Join(stateDir(), "layouts.json") }

// readLayoutsFile is this machine's splits.
func readLayoutsFile() layoutsState {
	layoutsMu.Lock()
	defer layoutsMu.Unlock()
	return readLayoutsLocked()
}

func readLayoutsLocked() layoutsState {
	data, err := os.ReadFile(layoutsPath())
	if err != nil {
		return layoutsState{}
	}
	var ls []*savedPane
	if json.Unmarshal(data, &ls) != nil {
		return layoutsState{}
	}
	return layoutsState{Known: true, Layouts: ls}
}

// writeLayoutsFile saves this machine's splits. Their sessions are this
// machine's, so they are saved without a host.
func writeLayoutsFile(ls []*savedPane) error {
	layoutsMu.Lock()
	defer layoutsMu.Unlock()
	return writeLayoutsLocked(ls)
}

func writeLayoutsLocked(ls []*savedPane) error {
	ls = layoutsOnHost(ls, "")
	if ls == nil {
		ls = []*savedPane{}
	}
	data, err := json.Marshal(ls)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(layoutsPath(), data, 0o644)
}

// renameInLayouts follows a session renamed on this machine.
func renameInLayouts(old, name string) {
	layoutsMu.Lock()
	defer layoutsMu.Unlock()
	st := readLayoutsLocked()
	if !st.Known {
		return
	}
	changed := false
	var visit func(p *savedPane)
	visit = func(p *savedPane) {
		if p == nil {
			return
		}
		if p.A == nil && p.Name == old {
			p.Name = name
			changed = true
		}
		visit(p.A)
		visit(p.B)
	}
	for _, p := range st.Layouts {
		visit(p)
	}
	if changed {
		_ = writeLayoutsLocked(st.Layouts)
	}
}

// layoutsOnHost is a copy of ls with every session on host.
func layoutsOnHost(ls []*savedPane, host string) []*savedPane {
	var on func(p *savedPane) *savedPane
	on = func(p *savedPane) *savedPane {
		if p == nil {
			return nil
		}
		c := *p
		c.Host = host
		c.A, c.B = on(p.A), on(p.B)
		return &c
	}
	out := make([]*savedPane, 0, len(ls))
	for _, p := range ls {
		if p != nil {
			out = append(out, on(p))
		}
	}
	return out
}

// Layouts is the splits of the machine's sessions. This machine's are read
// here.
func (c *lamClient) Layouts() (layoutsState, error) {
	if c.local() {
		return readLayoutsFile(), nil
	}
	var st layoutsState
	resp, err := c.ask(reqLayouts, nil, 5*time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &st)
	}
	return st, err
}

// SetLayouts saves the splits of the machine's sessions, and its server tells
// the windows watching it. With no server here they are saved all the same.
func (c *lamClient) SetLayouts(ls []*savedPane) error {
	req, err := json.Marshal(layoutsOnHost(ls, ""))
	if err != nil {
		return err
	}
	_, err = c.ask(reqSetLayouts, req, 5*time.Second)
	if err != nil && c.local() {
		return writeLayoutsFile(ls)
	}
	return err
}
