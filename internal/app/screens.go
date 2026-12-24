package app

// The saved screens. The server writes each session's screen and scrollback
// to a file now and then, and once more when it is told to stop, so a session
// restored after a reboot or a crash comes back under what it showed before.
// A file holds whatever was printed, so only this user can read it, and it
// goes with the session: the restore list names it, and writing the list
// removes the files it no longer names (manifest.go).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	gh "go.mitchellh.com/libghostty"
)

// screenSaveEvery is how often a screen that changed is saved: what a crash
// can lose of it. Told to stop, the server saves them all.
const screenSaveEvery = 30 * time.Second

// savedScreen is a session's scrollback and screen, as VT text that draws it
// on a terminal Cols wide.
type savedScreen struct {
	Cols int       `json:"cols"`
	Rows int       `json:"rows"`
	At   time.Time `json:"at"`
	Text string    `json:"-"` // follows the line of the others in the file
}

func screensDir() string { return filepath.Join(stateDir(), "screens") }

// screenPath is the file of the screen called id, the pane ID of its session.
func screenPath(id string) string { return filepath.Join(screensDir(), filepath.Base(id)) }

func writeScreen(id string, s savedScreen) error {
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return err
	}
	if err := ensurePrivateDir(screensDir()); err != nil {
		return err
	}
	head, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFileAtomic(screenPath(id), append(append(head, '\n'), s.Text...), 0o600)
}

// readScreen is the screen saved as id; false when there is none.
func readScreen(id string) (savedScreen, bool) {
	var s savedScreen
	if id == "" {
		return s, false
	}
	data, err := os.ReadFile(screenPath(id))
	if err != nil {
		return s, false
	}
	head, text, ok := bytes.Cut(data, []byte("\n"))
	if !ok || json.Unmarshal(head, &s) != nil || s.Cols < 1 || s.Rows < 1 || s.Cols > 0xffff || s.Rows > 0xffff {
		return savedScreen{}, false
	}
	s.Text = string(text)
	return s, s.Text != ""
}

// screenToRestore is the screen saved for the session called name when it
// last ran.
func screenToRestore(name string) (savedScreen, bool) {
	for _, e := range readManifest() {
		if e.Name == name {
			return readScreen(e.Screen)
		}
	}
	return savedScreen{}, false
}

// restored is what a restored session's terminal starts with: the old
// screen, then a line that tells it from what comes next.
func (s savedScreen) restored() string {
	return s.Text + "\x1b[0m\r\n\x1b[2m── restored; the output above is from " + s.At.Local().Format("2 Jan 15:04") + " ──\x1b[0m\r\n"
}

// screensOf are the saved screens entries name.
func screensOf(entries []manifestEntry) map[string]struct{} {
	ids := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if e.Screen != "" {
			ids[e.Screen] = struct{}{}
		}
	}
	return ids
}

// removeStrayScreens removes the files no session to restore names: a crash
// can leave them. For a server that starts, before it has sessions.
func removeStrayScreens() {
	files, err := os.ReadDir(screensDir())
	if err != nil {
		return
	}
	kept := screensOf(readManifest())
	for _, f := range files {
		if _, ok := kept[f.Name()]; !ok {
			os.Remove(filepath.Join(screensDir(), f.Name()))
		}
	}
}

// saveScreens saves the session's screen whenever it changed, until the
// session ends.
func (h *hostSession) saveScreens() {
	ticker := time.NewTicker(screenSaveEvery)
	defer ticker.Stop()
	for {
		select {
		case <-h.exited:
			return
		case <-ticker.C:
		}
		if h.currentState() == hostLive {
			h.saveScreen()
		}
	}
}

// saveScreen saves the session's screen, if it changed since it last was. A
// full-screen program's is not: what the shell under it showed stays saved.
func (h *hostSession) saveScreen() {
	meta := h.metaSnapshot()
	if meta.Pane == "" || managedTerminalName(meta.Name) {
		return
	}
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	gen := h.termGen.Load()
	if gen == h.savedGen || h.screenDropped {
		return
	}
	s := savedScreen{At: time.Now()}
	h.mu.Lock()
	s.Cols, s.Rows = h.cols, h.rows
	s.Text = h.textToSaveLocked()
	h.mu.Unlock()
	if s.Text == "" {
		return
	}
	if err := writeScreen(meta.Pane, s); err != nil {
		logEvent("save the screen of %s: %v", meta.Name, err)
		return
	}
	if h.savedGen == 0 {
		manifestEditLater(meta.Name, func(e *manifestEntry) { e.Screen = meta.Pane })
	}
	h.savedGen = gen
}

// dropScreen removes the saved screen of a session that ended for good.
func (h *hostSession) dropScreen() {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	h.screenDropped = true
	if pane := h.metaSnapshot().Pane; pane != "" {
		os.Remove(screenPath(pane))
	}
}

// textToSaveLocked is the scrollback and screen with their colours, but none
// of the program's modes: another program will draw below them. It is ""
// while a full-screen program shows. h.mu must be held.
func (h *hostSession) textToSaveLocked() string {
	if h.termClosed {
		return ""
	}
	if screen, err := h.term.ActiveScreen(); err != nil || screen != gh.ScreenPrimary {
		return ""
	}
	f, err := gh.NewFormatter(h.term, gh.WithFormatterFormat(gh.FormatterFormatVT),
		gh.WithFormatterTrim(true), gh.WithFormatterUnwrap(true))
	if err != nil {
		return ""
	}
	defer f.Close()
	s, err := f.Format()
	if err != nil {
		return ""
	}
	return textOf(s)
}
