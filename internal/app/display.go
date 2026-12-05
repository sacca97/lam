package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func sessionActivity(s sessionInfo) (active, known bool) {
	switch s.Activity {
	case activityQuiet, activityBlocked:
		return false, true
	case activityActive:
		return true, true
	default:
		return false, false
	}
}

// activityMarker resets only the foreground, so a selected row keeps its
// background after it.
func activityMarker(s sessionInfo) string {
	// herdr's dots: filled for a state that wants a look, in its colour;
	// hollow when idle; a middle dot when the state is not known.
	switch s.Phase() {
	case stateBlocked:
		return "\033[38;5;167m●\033[39m"
	case stateUnread:
		return "\033[38;5;209m●\033[39m"
	case stateWorking:
		return "\033[38;5;108m●\033[39m"
	}
	if _, known := sessionActivity(s); !known {
		return "\033[38;5;240m·\033[39m"
	}
	return "\033[38;5;240m○\033[39m"
}

// fitCell truncates terminal text by display cells, preserving complete ANSI
// sequences and grapheme clusters, then pads it to exactly width cells.
func fitCell(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if ansi.StringWidth(s) > width {
		s = ansi.Truncate(s, width, "…")
	}
	if n := width - ansi.StringWidth(s); n > 0 {
		s += spaces(n)
	}
	return s
}

func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(" ", n)
}

// sessionIdentity includes a process identity when available, so a session
// removed and recreated under the same name does not inherit an old selection.
func sessionIdentity(s sessionInfo) string {
	if s.Identity != "" {
		return s.Identity
	}
	return s.Name + "\x00" + s.PanePID
}

func filteredSessions(sessions []sessionInfo, query string) []sessionInfo {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return sessions
	}
	var out []sessionInfo
	for _, s := range sessions {
		if strings.Contains(strings.ToLower(s.Name), query) || strings.Contains(strings.ToLower(s.Label), query) || strings.Contains(strings.ToLower(s.CWD), query) {
			out = append(out, s)
		}
	}
	return out
}

// preserveSessionSelection keeps the same session selected across sorted list
// refreshes. If that session vanished or was replaced, it clears selection.
func preserveSessionSelection(previous []sessionInfo, selected int, next []sessionInfo) int {
	if len(next) == 0 {
		return -1
	}
	if selected >= 0 && selected < len(previous) {
		want := sessionIdentity(previous[selected])
		for i := range next {
			if sessionIdentity(next[i]) == want {
				return i
			}
		}
		// The selected process disappeared or was replaced under the same name.
		// Leave selection empty until the user chooses another row.
		return -1
	}
	if len(previous) == 0 {
		return 0
	}
	return -1
}

func preferredSessionIndex(sessions []sessionInfo, name string) int {
	if len(sessions) == 0 {
		return -1
	}
	for i := range sessions {
		if sessions[i].Name == name {
			return i
		}
	}
	return 0
}

func sidebarWidthFor(cols int) int {
	if cols <= 0 {
		return sidebarWidth
	}
	w := sidebarWidth
	if cols < 54 {
		w = cols / 3
		if cols >= 18 && w < 12 {
			w = 12
		}
	}
	if w > cols-3 {
		w = cols - 3
	}
	if w < 1 {
		w = 1
	}
	return w
}

func compactSidebarWidthFor(cols int) int {
	const compactWidth = 10
	if cols <= 0 {
		return compactWidth
	}
	w := compactWidth
	if w > cols-3 {
		w = cols - 3
	}
	if w < 1 {
		w = 1
	}
	return w
}

// groupKey identifies a project in the collapsed set: its folder, qualified by
// the host when it is not on this machine.
func groupKey(s sessionInfo) string {
	if s.Host == "" {
		return s.CWD
	}
	return s.Host + "\x00" + s.CWD
}

// sidebarRow is one entry of the session list: a project heading or a session.
type sidebarRow struct {
	header    bool
	label     string // project name, for a heading
	cwd       string // the folder a heading stands for
	host      string // the machine that folder is on; empty for this one
	count     int    // sessions under a heading
	collapsed bool   // a heading whose sessions are hidden
	session   int    // index into the visible sessions, for a session
	height    int    // screen lines
}

// sessionProject names the folder a session belongs to.
func sessionProject(s sessionInfo) string {
	if s.CWD == "" {
		return "other"
	}
	return folderName(s.CWD)
}

// folderName is a folder as the sidebar names it: its last part, or ~ for a
// home folder (on this machine, or one that looks like a home elsewhere).
func folderName(dir string) string {
	dir = filepath.Clean(dir)
	if isHomeDir(dir) {
		return "~"
	}
	if base := filepath.Base(dir); base != "." && base != string(filepath.Separator) {
		return base
	}
	return dir
}

// isHomeDir says whether dir is a home folder: this machine's, or on a host
// one of the usual /home/NAME, /Users/NAME or /root.
func isHomeDir(dir string) bool {
	if home, err := os.UserHomeDir(); err == nil && home != "" && dir == filepath.Clean(home) {
		return true
	}
	if dir == "/root" {
		return true
	}
	for _, parent := range []string{"/home", "/Users"} {
		if filepath.Dir(dir) == parent {
			return true
		}
	}
	return false
}

// What a session is called on screen, as herdr names its panes: a terminal
// is called after its folder (api); once an agent runs in it, after the
// agent and the folder (claude-api). Two or more of one name on a machine
// are numbered by age (claude-api-1, claude-api-2); one alone has no number.
// A session someone named keeps that name.

// displayName is a session's name on screen: its label when labelSessions
// gave it one, otherwise its own name without the host.
func displayName(s sessionInfo) string {
	if s.Label != "" {
		return s.Label
	}
	return shortName(s.Name)
}

// labelSessions sets the Label of every session in list, numbering those
// that would share a name on one machine.
func labelSessions(list []sessionInfo) {
	groups := map[string][]int{}
	for i := range list {
		base := autoName(list[i])
		if base == "" {
			list[i].Label = shortName(list[i].Name)
			continue
		}
		list[i].Label = base
		key := list[i].Host + "\x00" + base
		groups[key] = append(groups[key], i)
	}
	for _, idx := range groups {
		if len(idx) < 2 {
			continue
		}
		slices.SortFunc(idx, func(a, b int) int {
			if c := list[a].Created.Compare(list[b].Created); c != 0 {
				return c
			}
			return strings.Compare(list[a].Name, list[b].Name)
		})
		for n, i := range idx {
			list[i].Label = fmt.Sprintf("%s-%d", list[i].Label, n+1)
		}
	}
}

// autoName is the name a session goes by when nobody named it: its folder,
// or agent-folder while an agent runs in it. It is "" for a session that
// was named, by a rename or by a name lam would not have made up.
func autoName(s sessionInfo) string {
	if s.Named || s.CWD == "" || !generatedName(shortName(s.Name), s.CWD) {
		return ""
	}
	folder := folderName(s.CWD)
	if !s.Shell && isAgentProgram(s.Command) {
		return s.Command + "-" + folder
	}
	return folder
}

// generatedName says whether name is one lam makes up for a new session:
// a kind (shell, a launcher) or kind-folder, with -N when it was taken.
func generatedName(name, cwd string) bool {
	if i := strings.LastIndexByte(name, '-'); i > 0 && strings.Trim(name[i+1:], "0123456789") == "" {
		name = name[:i]
	}
	folder := sessionNameSlug(filepath.Base(filepath.Clean(cwd)))
	for _, kind := range append([]string{"shell", "terminal", "session"}, supportedLaunchers...) {
		if name == kind || folder != "" && name == kind+"-"+folder {
			return true
		}
	}
	return false
}

// sessionLess orders sessions by project, then name, so those in one folder
// are next to each other.
func sessionLess(a, b sessionInfo) bool {
	if a.Host != b.Host {
		return a.Host < b.Host
	}
	if pa, pb := sessionProject(a), sessionProject(b); pa != pb {
		return pa < pb
	}
	if a.CWD != b.CWD {
		return a.CWD < b.CWD
	}
	return a.Name < b.Name
}

// buildSidebarRows lays the sessions out under their project headings, one
// line each. The sessions must already be sorted so that each project is
// contiguous. A collapsed project shows its heading and, if it holds it, the
// selected session. A collapsed sidebar has no room for headings and shows one
// line per session.
func buildSidebarRows(sessions []sessionInfo, narrow bool, collapsed map[string]bool, selected int) []sidebarRow {
	rows := make([]sidebarRow, 0, len(sessions)*2)
	hidden := ""
	for i := 0; i < len(sessions); i++ {
		if !narrow && (i == 0 || sessions[i-1].CWD != sessions[i].CWD || sessions[i-1].Host != sessions[i].Host) {
			count := 1
			for j := i + 1; j < len(sessions) && sessions[j].CWD == sessions[i].CWD && sessions[j].Host == sessions[i].Host; j++ {
				count++
			}
			folded := collapsed[groupKey(sessions[i])]
			hidden = ""
			if folded {
				hidden = groupKey(sessions[i])
			}
			rows = append(rows, sidebarRow{header: true, label: sessionProject(sessions[i]), cwd: sessions[i].CWD, host: sessions[i].Host, count: count, collapsed: folded, height: 1})
		}
		if hidden != "" && hidden == groupKey(sessions[i]) && i != selected {
			continue
		}
		rows = append(rows, sidebarRow{session: i, height: 1})
	}
	return rows
}

// nextSession is the session an arrow key reaches from the current one. A
// collapsed project is a single stop, so the keys do not wander through
// sessions that are not shown.
func nextSession(sessions []sessionInfo, cursor, step int, collapsed map[string]bool) int {
	if cursor < 0 || cursor >= len(sessions) {
		return cursor + step
	}
	here := groupKey(sessions[cursor])
	next := cursor + step
	for next >= 0 && next < len(sessions) && collapsed[here] && groupKey(sessions[next]) == here {
		next += step
	}
	return next
}

// sidebarViewport picks the rows to show in the given number of lines so that
// the selected session, and its heading when it is the first of its project,
// are visible. It returns the half-open row range.
func sidebarViewport(rows []sidebarRow, cursor, lines int) (int, int) {
	if len(rows) == 0 || lines < 1 {
		return 0, 0
	}
	target, top := -1, -1 // the selected row, and the first row to keep with it
	for i, r := range rows {
		if !r.header && r.session == cursor {
			target, top = i, i
			if i > 0 && rows[i-1].header {
				top = i - 1
			}
			break
		}
	}
	span := func(from, to int) int {
		n := 0
		for _, r := range rows[from:to] {
			n += r.height
		}
		return n
	}
	start := 0
	if target >= 0 {
		for start < top && span(start, target+1) > lines {
			start++
		}
	}
	end := start
	for end < len(rows) && span(start, end+1) <= lines {
		end++
	}
	for start > 0 && span(start-1, end) <= lines { // no blank space below the last row
		start--
	}
	return start, end
}
