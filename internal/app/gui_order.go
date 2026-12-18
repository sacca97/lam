//go:build gui

package app

import (
	"slices"
	"strings"
	"time"
)

// The order of the sessions under each machine in the sidebar: by name (the
// default) or the ones used last first. Used means typed into, pasted or
// sent text to, as the session's server records it (LastInput), or started:
// selecting a session to look at it does not move it, so a row never jumps
// away from under the pointer.

const sortByRecent = "recent" // GUISort; "" sorts by name

// sortByRecentUse is whether the sidebar lists the sessions used last first.
func (g *guiApp) sortByRecentUse() bool { return g.settings.GUISort == sortByRecent }

// setSortByRecentUse switches the sidebar's order and remembers it.
func (g *guiApp) setSortByRecentUse(on bool) {
	g.settings.GUISort = map[bool]string{true: sortByRecent}[on]
	saveSettings(g.settings)
	if g.win != nil {
		g.win.Invalidate()
	}
}

// sessionsByName orders sessions by machine, then by the name they show:
// with names that start with their folder, those of one folder are together.
func sessionsByName(a, b sessionInfo) int {
	if c := strings.Compare(a.Host, b.Host); c != 0 {
		return c
	}
	if c := strings.Compare(strings.ToLower(displayName(a)), strings.ToLower(displayName(b))); c != 0 {
		return c
	}
	return strings.Compare(a.Name, b.Name)
}

// lastUse is when a session was last given input, or started if it was not
// since.
func lastUse(s sessionInfo) time.Time {
	if s.LastInput.After(s.Created) {
		return s.LastInput
	}
	return s.Created
}

// sortUnitsByRecentUse puts the units used last first: a split by the latest
// use of its sessions. Units used at the same time keep their order (by name).
func (g *guiApp) sortUnitsByRecentUse(units []sidebarUnit, list []sessionInfo) {
	b := &g.rowBuf
	last := func(u sidebarUnit) time.Time {
		var t time.Time
		for _, idx := range b.members[u.start : u.start+u.n] {
			if at := lastUse(list[idx]); at.After(t) {
				t = at
			}
		}
		return t
	}
	slices.SortStableFunc(units, func(x, y sidebarUnit) int { return last(y).Compare(last(x)) })
}
