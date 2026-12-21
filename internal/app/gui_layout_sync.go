//go:build gui

package app

import (
	"encoding/json"
	"slices"
)

// The window shows the splits each machine keeps (layouts_store.go): those
// it reads with the session list replace the ones it had for that machine,
// and a split changed here is written back to its machine. The settings keep
// a copy, for a machine whose server is older and keeps none.

// layoutSync is what each machine was last told or said of its splits.
type layoutSync struct {
	on      bool              // off in tests: nothing is written to a server
	known   map[string]string // per machine: its splits as last read or written
	writing map[string]int    // per machine: writes not answered yet
	wrote   map[string]uint64 // per machine: the refresh asked for last when a write was answered
}

// layoutsOf is the splits of the sessions on host, in the form a machine
// keeps them, and its encoding to compare.
func (g *guiApp) layoutsOf(host string) ([]*savedPane, string) {
	var on paneLayouts
	for _, l := range g.layouts {
		for ref := range paneLeaves(l) {
			if ref.Host == host {
				on = append(on, l)
			}
			break // a split is on one machine: its first session says which
		}
	}
	saved := layoutsOnHost(on.saved(), "")
	data, _ := json.Marshal(saved)
	return saved, string(data)
}

// layoutClient is the client of the machine host, while the window reaches it.
func (g *guiApp) layoutClient(host string) *lamClient {
	if host == "" {
		return localClient
	}
	if l := g.link.Load(); l != nil && l.host == host {
		return l.lamClient
	}
	return nil
}

// pushLayouts writes the splits that changed here to their machines.
func (g *guiApp) pushLayouts() {
	if !g.sync.on {
		return
	}
	hosts := map[string]bool{"": true}
	for host := range g.sync.known {
		hosts[host] = true
	}
	for _, l := range g.layouts {
		for ref := range paneLeaves(l) {
			hosts[ref.Host] = true
			break
		}
	}
	for host := range hosts {
		g.pushLayoutsTo(host)
	}
}

func (g *guiApp) pushLayoutsTo(host string) {
	c := g.layoutClient(host)
	if c == nil {
		return
	}
	saved, data := g.layoutsOf(host)
	if known, ok := g.sync.known[host]; ok && known == data {
		return
	}
	if g.sync.known == nil {
		g.sync.known, g.sync.writing, g.sync.wrote = map[string]string{}, map[string]int{}, map[string]uint64{}
	}
	g.sync.known[host] = data
	g.sync.writing[host]++
	go func() {
		err := c.SetLayouts(saved)
		if l := g.link.Load(); l != nil && l.host == host {
			l.setPushed(nil) // it may have the old ones: asked until the next push
		}
		g.onUI(func() {
			g.sync.writing[host]--
			// A list asked for before the machine had them may still show
			// the old ones: only one asked for later counts.
			g.refreshMu.Lock()
			g.sync.wrote[host] = g.refreshSeq
			g.refreshMu.Unlock()
			if err != nil {
				delete(g.sync.known, host) // an older server: the settings keep them
			}
		})
	}()
}

// applyMachineLayouts shows the splits host keeps, read by the refresh seq.
func (g *guiApp) applyMachineLayouts(host string, st layoutsState, seq uint64) {
	if !g.sync.on || g.sync.writing[host] > 0 || seq <= g.sync.wrote[host] {
		return
	}
	if g.paneDrag.active || g.rowDrag.active || g.draggingDivider() {
		return // the next refresh brings them, once the drag is done
	}
	if !st.Known {
		// The machine has never kept splits: it gets the ones kept here.
		if _, ok := g.sync.known[host]; !ok {
			g.pushLayoutsTo(host)
		}
		return
	}
	saved := layoutsOnHost(st.Layouts, "")
	enc, _ := json.Marshal(saved)
	data := string(enc)
	if _, here := g.layoutsOf(host); here == data {
		g.noteKnown(host, data)
		return
	}
	if known, ok := g.sync.known[host]; ok && known == data {
		return
	}
	g.noteKnown(host, data)
	g.layouts = slices.DeleteFunc(g.layouts, func(l *paneSplit) bool {
		for ref := range paneLeaves(l) {
			return ref.Host == host
		}
		return false
	})
	g.layouts = append(g.layouts, loadLayouts(layoutsOnHost(st.Layouts, host))...)
	g.pruneDividers()
	g.splits.Store(len(g.layouts) > 0)
	g.layoutRevision++
	g.settings.Layouts = g.layouts.saved()
	saveSettings(g.settings)
}

func (g *guiApp) noteKnown(host, data string) {
	if g.sync.known == nil {
		g.sync.known, g.sync.writing, g.sync.wrote = map[string]string{}, map[string]int{}, map[string]uint64{}
	}
	g.sync.known[host] = data
}

// draggingDivider is whether a split's divider is being dragged.
func (g *guiApp) draggingDivider() bool {
	for _, d := range g.dividers {
		if d.drag {
			return true
		}
	}
	return false
}
