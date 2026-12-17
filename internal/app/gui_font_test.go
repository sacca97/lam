//go:build gui

package app

import (
	"slices"
	"sync"
	"testing"
	"time"
)

// A screen of unfamiliar characters runs a few lookups at a time, newest
// first, and keeps a bounded number waiting.
func TestFallbackFontsBoundsLookups(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var order []rune
	active, most := 0, 0
	fb := newFallbackFonts(nil)
	fb.lookup = func(r rune) *fontFile {
		mu.Lock()
		active++
		most = max(most, active)
		order = append(order, r)
		mu.Unlock()
		<-release
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	}
	const asked = 1000
	busy := func() bool { mu.Lock(); defer mu.Unlock(); return active == fontLookupWorkers }
	for r := range rune(asked) {
		fb.file(0x4e00 + r)
		for r == fontLookupWorkers-1 && !busy() { // every worker busy before the rest arrive
			time.Sleep(time.Millisecond)
		}
	}
	fb.mu.Lock()
	waiting, pending := len(fb.waiting), len(fb.pending)
	fb.mu.Unlock()
	if waiting > fontLookupsWaiting || pending > fontLookupsWaiting+fontLookupWorkers {
		t.Fatalf("%d waiting, %d pending: not bounded", waiting, pending)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		fb.mu.Lock()
		done := fb.workers == 0
		fb.mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if most > fontLookupWorkers {
		t.Fatalf("%d lookups ran at once, want at most %d", most, fontLookupWorkers)
	}
	if len(order) > fontLookupsWaiting+fontLookupWorkers {
		t.Fatalf("%d lookups for a bounded queue", len(order))
	}
	// Once the workers are free, the newest request goes long before the
	// oldest one still waiting.
	newest, oldest := slices.Index(order, 0x4e00+asked-1), slices.Index(order, 0x4e00+asked-fontLookupsWaiting)
	if newest < 0 || oldest < 0 || newest > oldest {
		t.Fatalf("newest looked up at %d, oldest waiting at %d", newest, oldest)
	}
}
