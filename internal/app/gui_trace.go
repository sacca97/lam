//go:build gui

package app

import (
	"encoding/json"
	"os"
	"strings"
	"time"
)

// guiTrace notes when the window reached each point of its start and how long
// its frames took, for scripts/perf.py: LAM_GUI_TRACE names the file it writes,
// once the terminal shows something and again as the window closes. It is nil,
// and costs nothing, without it.
type guiTrace struct {
	path   string
	Main   int64        `json:"main"`        // these are unix nanoseconds
	Ready  int64        `json:"ready"`       // the fonts, settings and sessions are read
	First  int64        `json:"first_frame"` // the first frame was handed to the display
	Shown  int64        `json:"terminal"`    // so was one with the session's screen
	Frames []traceFrame `json:"frames"`
}

type traceFrame struct {
	At int64 `json:"at"`
	NS int64 `json:"ns"` // to lay it out and hand it over
}

// traceFrames bounds what a window left open keeps.
const traceFrames = 100_000

func newGUITrace() *guiTrace {
	path := os.Getenv("LAM_GUI_TRACE")
	if path == "" {
		return nil
	}
	os.Unsetenv("LAM_GUI_TRACE") // not for the sessions, nor a server it starts
	return &guiTrace{path: path, Main: time.Now().UnixNano()}
}

func (t *guiTrace) ready() {
	if t != nil {
		t.Ready = time.Now().UnixNano()
	}
}

// frame notes a frame begun at start and handed over now.
func (t *guiTrace) frame(g *guiApp, start time.Time) {
	if t == nil {
		return
	}
	now := time.Now().UnixNano()
	if t.First == 0 {
		t.First = now
	}
	if len(t.Frames) < traceFrames {
		t.Frames = append(t.Frames, traceFrame{now, now - start.UnixNano()})
	}
	if t.Shown == 0 && terminalShown(g) {
		t.Shown = now
		t.save()
	}
}

func (t *guiTrace) save() {
	if t == nil {
		return
	}
	if data, err := json.Marshal(t); err == nil {
		_ = writeFileAtomic(t.path, data, 0o600)
	}
}

func terminalShown(g *guiApp) bool {
	gp := g.focusedPane()
	if gp == nil || gp.view == nil {
		return false
	}
	for _, l := range gp.view.lines {
		for _, c := range l.cells {
			if strings.TrimSpace(c.text) != "" {
				return true
			}
		}
	}
	return false
}
