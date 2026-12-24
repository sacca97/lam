//go:build gui

package app

import (
	"testing"

	"gioui.org/io/key"
)

func TestComposer(t *testing.T) {
	var c composer
	rng := func(a, b int) key.Range { return key.Range{Start: a, End: b} }
	take := func(want string, composed bool) {
		t.Helper()
		if got, was := c.take(); got != want || was != composed {
			t.Fatalf("gave out %q (composed %v), want %q (%v)", got, was, want, composed)
		}
	}
	shown := func(want string, caret int) {
		t.Helper()
		if p := c.preedit(); p.text != want || p.caret != caret {
			t.Fatalf("composing %q with the caret at %d, want %q, %d", p.text, p.caret, want, caret)
		}
	}
	// Plain keys.
	c.replace(rng(0, 0), "a")
	take("a", false)
	c.replace(rng(1, 1), "bc")
	take("bc", false)
	shown("", 0)
	// Wayland: the text comes before the news that it is being composed.
	c.replace(rng(3, 3), "に")
	c.setCompose(rng(3, 4))
	c.caret = 4
	take("", false)
	shown("に", 1)
	// The next key takes it away and puts the longer text.
	c.replace(rng(3, 4), "")
	c.setCompose(rng(-1, -1))
	c.replace(rng(3, 3), "にほ")
	c.setCompose(rng(3, 5))
	c.caret = 4
	take("", true)
	shown("にほ", 1)
	// Settled, with the next composition begun at once.
	c.replace(rng(3, 5), "")
	c.setCompose(rng(-1, -1))
	c.replace(rng(3, 3), "日")
	c.replace(rng(4, 4), "n")
	c.setCompose(rng(4, 5))
	take("日", true)
	shown("n", 1)
	// macOS: the settled text replaces the composed one.
	c.replace(rng(4, 5), "ん")
	c.setCompose(rng(-1, -1))
	take("ん", true)
	shown("", 0)
	// Given up.
	c.replace(rng(5, 5), "x")
	c.setCompose(rng(5, 6))
	take("", false)
	c.replace(rng(5, 6), "")
	c.setCompose(rng(-1, -1))
	c.take()
	shown("", 0)
	c.replace(rng(5, 5), "z")
	take("z", false)
}

func TestLinkTarget(t *testing.T) {
	for uri, want := range map[string]string{
		"https://example.com/a?b": "https://example.com/a?b",
		"file:///tmp/a%20b.go":    "/tmp/a b.go",
		"file://box/tmp/a.go#L12": "/tmp/a.go:12",
		"vscode://file/etc":       "",
		"javascript:alert(1)":     "",
	} {
		if got := linkTarget(uri); got != want {
			t.Errorf("%s: %q, want %q", uri, got, want)
		}
	}
}
