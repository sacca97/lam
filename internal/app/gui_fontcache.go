//go:build gui

package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The window asks gsettings and fc-match which fonts to use: about ten
// processes, 80ms before the first frame. Their answers are kept in a file
// and reused while nothing they depend on changed (the desktop's settings,
// fontconfig's cache and the font folders). In case a change slips past that
// check, the answers are asked again in the background a little after the
// window opens, and the next start uses what they say then.

type fontCacheFile struct {
	Stamp   string                    `json:"stamp"`
	Answers map[string]fontCacheEntry `json:"answers"`
}

type fontCacheEntry struct {
	Out    string `json:"out"`
	Failed bool   `json:"failed,omitempty"`
}

var fontCache struct {
	sync.Mutex
	loaded  bool
	file    fontCacheFile
	changed bool
}

func fontCachePath() string { return filepath.Join(stateDir(), "font-cache.json") }

// fontCacheStamp changes when something a font answer depends on changes.
func fontCacheStamp() string {
	home, _ := os.UserHomeDir()
	cache, _ := os.UserCacheDir()
	config, _ := os.UserConfigDir()
	var b strings.Builder
	for _, p := range []string{
		filepath.Join(config, "dconf", "user"), // gsettings
		filepath.Join(config, "kdeglobals"),
		filepath.Join(config, "fontconfig"),
		filepath.Join(cache, "fontconfig"), // rebuilt when fonts are installed
		"/var/cache/fontconfig",
		"/etc/fonts", "/etc/fonts/conf.d",
		filepath.Join(home, ".fonts"),
		filepath.Join(home, ".local", "share", "fonts"),
		"/usr/share/fonts", "/usr/local/share/fonts",
	} {
		if st, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%s=%d;", p, st.ModTime().UnixNano())
		}
	}
	fmt.Fprintf(&b, "LAM_GUI_FONT=%s", os.Getenv("LAM_GUI_FONT"))
	return b.String()
}

func fontCacheLoadLocked() {
	if fontCache.loaded {
		return
	}
	fontCache.loaded = true
	stamp := fontCacheStamp()
	var f fontCacheFile
	if data, err := os.ReadFile(fontCachePath()); err == nil && json.Unmarshal(data, &f) == nil && f.Stamp == stamp {
		fontCache.file = f
	} else {
		fontCache.file = fontCacheFile{Stamp: stamp}
	}
	if fontCache.file.Answers == nil {
		fontCache.file.Answers = map[string]fontCacheEntry{}
	}
}

// cachedFontTool is fontTool answered from the cache when it can be.
func cachedFontTool(name string, args ...string) ([]byte, error) {
	key := name + "\x00" + strings.Join(args, "\x00")
	fontCache.Lock()
	fontCacheLoadLocked()
	e, ok := fontCache.file.Answers[key]
	fontCache.Unlock()
	if ok {
		if e.Failed {
			return nil, fmt.Errorf("%s failed", name)
		}
		return []byte(e.Out), nil
	}
	out, err := runFontTool(name, args...)
	fontCache.Lock()
	fontCache.file.Answers[key] = fontCacheEntry{Out: string(out), Failed: err != nil}
	fontCache.changed = true
	fontCache.Unlock()
	return out, err
}

// saveFontCache writes new answers, if there are any.
func saveFontCache() {
	fontCache.Lock()
	defer fontCache.Unlock()
	if !fontCache.changed {
		return
	}
	data, err := json.Marshal(fontCache.file)
	if err != nil || os.MkdirAll(stateDir(), 0o755) != nil {
		return
	}
	if writeFileAtomic(fontCachePath(), data, 0o600) == nil {
		fontCache.changed = false
	}
}

// refreshFontCache asks every question again, after a while, so a change the
// stamp missed is seen at the next start.
func refreshFontCache(after time.Duration) {
	time.Sleep(after)
	fontCache.Lock()
	keys := make([]string, 0, len(fontCache.file.Answers))
	for k := range fontCache.file.Answers {
		keys = append(keys, k)
	}
	fontCache.Unlock()
	fresh := map[string]fontCacheEntry{}
	for _, k := range keys {
		parts := strings.Split(k, "\x00")
		out, err := runFontTool(parts[0], parts[1:]...)
		fresh[k] = fontCacheEntry{Out: string(out), Failed: err != nil}
	}
	fontCache.Lock()
	for k, e := range fresh {
		if fontCache.file.Answers[k] != e {
			fontCache.file.Answers[k] = e
			fontCache.changed = true
		}
	}
	fontCache.Unlock()
	saveFontCache()
}
