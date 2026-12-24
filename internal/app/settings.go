package app

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// uiSettings are the interface preferences kept between runs.
type uiSettings struct {
	SidebarWidth      int               `json:"sidebarWidth,omitempty"`      // 0 keeps the default
	FoldedHosts       []string          `json:"foldedHosts,omitempty"`       // machines folded in the sidebar, "" for this one
	MuteNotifications bool              `json:"muteNotifications,omitempty"` // no desktop notification when an agent finishes
	GUIFontSize       float32           `json:"guiFontSize,omitempty"`       // terminal text size in lam-gui, in sp
	GUILastHost       string            `json:"guiLastHost,omitempty"`       // the host lam-gui last connected to
	GUISort           string            `json:"guiSort,omitempty"`           // the sidebar lists sessions by name (default) or used last first ("recent")
	GUIGroup          string            `json:"guiGroup,omitempty"`          // replaced by GUISort: "state" was read as "recent", then dropped
	GUIHosts          []string          `json:"guiHosts,omitempty"`          // hosts lam-gui connected to, latest first: shown in the sidebar to connect again
	NoUpdateCheck     bool              `json:"noUpdateCheck,omitempty"`     // do not look for a newer release in the window
	GUITheme          string            `json:"guiTheme,omitempty"`          // "dark" (default), "light" or "system"
	GUISchemeDark     string            `json:"guiSchemeDark,omitempty"`     // the colours of the dark look; "" is lam's own
	GUISchemeLight    string            `json:"guiSchemeLight,omitempty"`    // and of the light one
	GUISidebarWidth   float32           `json:"guiSidebarWidth,omitempty"`   // lam-gui sidebar width in dp; 0 keeps the default
	GUIFiles          bool              `json:"guiFiles,omitempty"`          // the file drawer is open
	GUIFilesWidth     float32           `json:"guiFilesWidth,omitempty"`     // its width in dp; 0 keeps the default
	NoSmoothScroll    bool              `json:"noSmoothScroll,omitempty"`    // disable animated scrollback glide in lam-gui
	GUIScrollSpeed    float32           `json:"guiScrollSpeed,omitempty"`    // scroll wheel multiplier in lam-gui; 0 keeps 1.0
	GUIFont           string            `json:"guiFont,omitempty"`           // the terminal's font family; "" is the bundled JetBrains Mono
	NoLigatures       bool              `json:"noLigatures,omitempty"`       // draw characters such as => apart
	GUIKeys           map[string]string `json:"guiKeys,omitempty"`           // shortcuts that were changed, by action; "" is none
	NoPageBeside      bool              `json:"noPageBeside,omitempty"`      // edit a markdown or LaTeX file without its page next to it
	FormatOnSave      bool              `json:"formatOnSave,omitempty"`      // run the formatter before each save
	NoLanguageServers bool              `json:"noLanguageServers,omitempty"` // edit without errors and completion
	EditorTools       []editorTool      `json:"editorTools,omitempty"`       // the programs chosen for some kinds of file
	EditorProjects    map[string]bool   `json:"editorProjects,omitempty"`    // projects ("host:folder") whose tools may run, or not
	Layouts           []*savedPane      `json:"layouts,omitempty"`           // the split panes, by session name, in the window
}

// editorTool is what the editor runs for a kind of file, as typed in.
type editorTool struct {
	Kind      string `json:"kind"`                // the ending of the names, or a whole name
	Server    string `json:"server,omitempty"`    // the language server
	Formatter string `json:"formatter,omitempty"` // reads the text and writes it formatted
}

func settingsPath() string { return filepath.Join(stateDir(), "settings.json") }

func defaultSettings() uiSettings {
	return uiSettings{}
}

func loadSettings() uiSettings {
	s := defaultSettings()
	if data, err := os.ReadFile(settingsPath()); err == nil {
		_ = json.Unmarshal(data, &s)
	}
	// The sidebar no longer groups by state; who grouped by it saw what moved
	// last first, which is now the order by recent use.
	if s.GUIGroup == "state" && s.GUISort == "" {
		s.GUISort = "recent"
	}
	s.GUIGroup = ""
	return s
}

func saveSettings(s uiSettings) {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil || os.MkdirAll(stateDir(), 0o755) != nil {
		return
	}
	_ = writeFileAtomic(settingsPath(), data, 0o644)
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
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
