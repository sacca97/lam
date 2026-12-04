package app

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// uiSettings are the interface preferences kept between runs.
type uiSettings struct {
	SidebarWidth      int         `json:"sidebarWidth,omitempty"`      // 0 keeps the default
	CollapsedProjects []string    `json:"collapsedProjects,omitempty"` // folders folded in the sidebar
	MuteNotifications bool        `json:"muteNotifications,omitempty"` // no desktop notification when an agent finishes
	GUIFontSize       float32     `json:"guiFontSize,omitempty"`       // terminal text size in lam-gui, in sp
	GUILastHost       string      `json:"guiLastHost,omitempty"`       // the host lam-gui last connected to
	GUIGroup          string      `json:"guiGroup,omitempty"`          // the sidebar lists sessions by project (default) or by "state"
	GUIHosts          []string    `json:"guiHosts,omitempty"`          // hosts lam-gui connected to, latest first: shown in the sidebar to connect again
	NoUpdateCheck     bool        `json:"noUpdateCheck,omitempty"`     // do not look for a newer release in the window
	UI                string      `json:"ui,omitempty"`                // "tui" makes lam ssh use the terminal interface instead of the window
	TailscaleAutoUp   bool        `json:"tailscaleAutoUp,omitempty"`   // turn Tailscale on without asking before reaching a tailnet host
	TailnetHosts      []string    `json:"tailnetHosts,omitempty"`      // hosts seen as machines of the tailnet
	GUITheme          string      `json:"guiTheme,omitempty"`          // "dark" (default), "light", "catppuccin", "gruvbox", "nord" or "dracula"
	GUISidebarWidth   float32     `json:"guiSidebarWidth,omitempty"`   // lam-gui sidebar width in dp; 0 keeps the default
	Layouts           []*paneNode `json:"layouts,omitempty"`           // the split panes, by session name, in the window and the terminal interface
}

// settingsCount is the number of rows in the settings box.
const settingsCount = 1

func settingsPath() string { return filepath.Join(stateDir(), "settings.json") }

func defaultSettings() uiSettings {
	return uiSettings{}
}

func loadSettings() uiSettings {
	s := defaultSettings()
	if data, err := os.ReadFile(settingsPath()); err == nil {
		_ = json.Unmarshal(data, &s)
	}
	return s
}

func saveSettings(s uiSettings) {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil || os.MkdirAll(stateDir(), 0755) != nil {
		return
	}
	_ = writeFileAtomic(settingsPath(), data, 0644)
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Dragging the sidebar's edge can leave any width between these.
const minSidebarWidth = 16

// clampSidebarWidth keeps the sidebar usable and leaves room for the panes.
func clampSidebarWidth(width, cols int) int {
	return max(1, min(max(minSidebarWidth, min(width, cols/2)), cols-3))
}

// writeFileAtomic replaces path with data through a temporary file and a
// rename, so a crash or a second lam writing at the same time never leaves a
// half-written file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
