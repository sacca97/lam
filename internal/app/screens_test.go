package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A server told to stop saves its sessions' screens, and a session restored
// shows its old one above what its program prints now, more than once.
func TestRestoredSessionShowsItsOldScreen(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := localClient.Create("job", t.TempDir(), `seq 1 300 | sed 's/^/row-/'; printf '\033[31mFINISH\033[0m\n'; sleep 60`); err != nil {
		t.Fatal(err)
	}
	history := func() string { s, _ := localClient.History("job"); return s }
	waitUntil(t, "the output", func() bool { return strings.Contains(history(), "FINISH") })
	for round := 1; round <= 2; round++ {
		if r, err := restartServer(); err != nil || r.Restored != 1 {
			t.Fatalf("restart %d: %+v, %v", round, r, err)
		}
		waitUntil(t, "the new output", func() bool { return strings.Count(history(), "FINISH") == round+1 })
		h := history()
		if strings.Count(h, "row-1\n") != round+1 || strings.Count(h, "restored; the output above") != round {
			t.Fatalf("restart %d shows:\n%s", round, h)
		}
	}
	files, _ := os.ReadDir(screensDir())
	if len(files) != 1 {
		t.Fatalf("%d saved screens, want the session's one", len(files))
	}
	st, err := os.Stat(filepath.Join(screensDir(), files[0].Name()))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("saved screen: %v, %v", st, err)
	}
	// Stopped on purpose, its screen goes with it.
	if err := localClient.Kill("job"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the screen gone", func() bool { f, _ := os.ReadDir(screensDir()); return len(f) == 0 })
	if hello, err := localClient.hello(time.Second); err == nil { // it writes to the folders removed next
		if err := stopProcess(hello.PID); err != nil {
			t.Error(err)
		}
	}
}

// While a full-screen program shows, the shell's screen saved before stays.
func TestFullScreenProgramIsNotSaved(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	h := newHostSessionState(sessionMeta{Name: "x", Pane: "P"}, nil, 80, 24)
	if err := h.openTerminal("shell text"); err != nil {
		t.Fatal(err)
	}
	defer h.closeTerminal()
	h.saveScreen()
	h.output([]byte("\x1b[?1049h\x1b[2Jeditor"))
	h.saveScreen()
	if s, ok := readScreen("P"); !ok || !strings.Contains(s.Text, "shell text") || strings.Contains(s.Text, "editor") {
		t.Fatalf("saved %q, %v", s.Text, ok)
	}
	h.output([]byte("\x1b[?1049l more"))
	h.dropScreen()
	h.saveScreen()
	if _, ok := readScreen("P"); ok {
		t.Fatal("a dropped screen was saved again")
	}
}

func TestStrayScreensAreRemoved(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, id := range []string{"KEPT", "STRAY"} {
		if err := writeScreen(id, savedScreen{Cols: 80, Rows: 24, At: time.Now(), Text: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	manifestRecord(manifestEntry{Name: "a", Command: "sh", Screen: "KEPT"})
	removeStrayScreens()
	_, kept := readScreen("KEPT")
	if _, stray := readScreen("STRAY"); !kept || stray {
		t.Fatalf("kept %v, stray %v", kept, stray)
	}
}

func BenchmarkTextToSave(b *testing.B) {
	h := newHostSessionState(sessionMeta{Name: "x", Pane: "P"}, nil, 120, 40)
	if err := h.openTerminal(strings.Repeat("\x1b[32msome\x1b[0m coloured output of a program, \x1b[1mbold\x1b[0m and long enough to fill it\r\n", 60000)); err != nil {
		b.Fatal(err)
	}
	defer h.closeTerminal()
	for b.Loop() {
		b.ReportMetric(float64(len(h.textToSaveLocked())), "bytes")
	}
}
