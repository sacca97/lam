//go:build gui

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A font answer is asked once, reused at the next start, and asked again
// when something it depends on changed.
func TestFontCacheReusesAnswersUntilAChange(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LAM_GUI_FONT", "")
	calls := filepath.Join(t.TempDir(), "calls")
	ask := func() string {
		out, err := cachedFontTool("sh", "-c", "echo x >> "+calls+"; echo answer")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	restart := func() {
		saveFontCache()
		fontCache.Lock()
		fontCache.loaded = false
		fontCache.Unlock()
	}
	ran := func() int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), "x")
	}
	t.Cleanup(restart)
	restart()
	if ask() != "answer" || ask() != "answer" || ran() != 1 {
		t.Fatalf("asked %d times in one run", ran())
	}
	restart()
	if ask() != "answer" || ran() != 1 {
		t.Fatalf("the next start asked again (%d)", ran())
	}
	t.Setenv("LAM_GUI_FONT", "Other Mono") // part of what the answers depend on
	restart()
	if ask(); ran() != 2 {
		t.Fatalf("a change did not ask again (%d)", ran())
	}
}
