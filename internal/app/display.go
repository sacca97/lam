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

type sessionSearchFields struct{ name, label, cwd string }

func searchFields(s sessionInfo) sessionSearchFields {
	return sessionSearchFields{strings.ToLower(s.Name), strings.ToLower(s.Label), strings.ToLower(s.CWD)}
}

func (s sessionSearchFields) matches(query string) bool {
	return strings.Contains(s.name, query) || strings.Contains(s.label, query) || strings.Contains(s.cwd, query)
}

func normalizeSessionQuery(query string) string { return strings.ToLower(strings.TrimSpace(query)) }

// sessionFilter keeps search fields for the current immutable session list.
type sessionFilter struct {
	sessions []sessionInfo
	fields   []sessionSearchFields
	query    string
	matches  []sessionInfo
}

func (f *sessionFilter) visible(sessions []sessionInfo, query string) []sessionInfo {
	query = strings.TrimSpace(query)
	if query == "" {
		*f = sessionFilter{}
		return sessions
	}
	if len(sessions) != len(f.sessions) || (len(sessions) > 0 && &sessions[0] != &f.sessions[0]) {
		f.sessions = sessions
		clear(f.fields)
		f.fields = slices.Grow(f.fields[:0], len(sessions))
		for _, s := range sessions {
			f.fields = append(f.fields, searchFields(s))
		}
		f.query = ""
	}
	if f.query == query {
		return f.matches
	}
	f.query = query
	needle := strings.ToLower(query)
	// Sidebar rows can hold pointers into the previous result until rebuilt.
	var matches []sessionInfo
	for i, s := range f.fields {
		if s.matches(needle) {
			matches = append(matches, sessions[i])
		}
	}
	f.matches = matches
	return f.matches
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

// What a session is called on screen: a terminal is called after its folder
// (api); once an agent runs in it, after the folder and the agent
// (api-claude), so listed by name those of one folder are together. Two or
// more of one name on a machine are numbered by age (api-claude-1,
// api-claude-2); one alone has no number.
// A session someone named keeps that name.

// displayName is a session's name on screen: its label when labelSessions
// gave it one, otherwise its own name.
func displayName(s sessionInfo) string {
	if s.Label != "" {
		return s.Label
	}
	return s.Name
}

// labelSessions sets the Label of every session in list, numbering those
// that would share a name on one machine.
func labelSessions(list []sessionInfo) {
	groups := map[string][]int{}
	taken := map[string]bool{}
	for i := range list {
		base := autoName(list[i])
		if base == "" {
			list[i].Label = list[i].Name
			taken[list[i].Host+"\x00"+list[i].Label] = true
			continue
		}
		list[i].Label = base
		key := list[i].Host + "\x00" + base
		groups[key] = append(groups[key], i)
	}
	for key, idx := range groups {
		if len(idx) < 2 && !taken[key] {
			continue
		}
		slices.SortFunc(idx, func(a, b int) int {
			if c := list[a].Created.Compare(list[b].Created); c != 0 {
				return c
			}
			return strings.Compare(list[a].Name, list[b].Name)
		})
		n := 1
		for _, i := range idx {
			for {
				candidate := fmt.Sprintf("%s-%d", list[i].Label, n)
				n++
				if !taken[list[i].Host+"\x00"+candidate] {
					list[i].Label = candidate
					break
				}
			}
		}
	}
}

// autoName is the name a session goes by when nobody named it: its folder,
// or folder-agent while an agent runs in it. It is "" for a session that
// was named, by a rename or by a name lam would not have made up.
func autoName(s sessionInfo) string {
	if s.Named || s.CWD == "" || !generatedName(s.Name, s.CWD) {
		return ""
	}
	folder := folderName(s.CWD)
	if a := s.agent(); a != noAgent {
		return folder + "-" + a.String()
	}
	return folder
}

// generatedName says whether name is one lam makes up for a new session:
// a kind (shell, a launcher) or kind-<anything> (e.g. kind-folder, kind-N).
// Matching any kind- prefix ensures auto-labeling stays dynamic even after
// the session's folder or foreground agent changes.
func generatedName(name, _ string) bool {
	if i := strings.LastIndexByte(name, '-'); i > 0 && strings.Trim(name[i+1:], "0123456789") == "" {
		name = name[:i]
	}
	for _, kind := range append([]string{kindShell, launcherTerminal, kindSession}, supportedLaunchers...) {
		if name == kind || strings.HasPrefix(name, kind+"-") {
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
