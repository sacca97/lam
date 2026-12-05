package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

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
