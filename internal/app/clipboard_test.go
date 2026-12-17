package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCopyToSystemClipboardUsesAvailableClientClipboard(t *testing.T) {
	dir := t.TempDir()
	clipboard := filepath.Join(dir, "clipboard")
	command := filepath.Join(dir, "wl-copy")
	if err := os.WriteFile(command, []byte("#!/bin/sh\n/bin/cat > \"$LAM_TEST_CLIPBOARD\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("LAM_TEST_CLIPBOARD", clipboard)

	const text = "selected from the remote session\nsecond line"
	if !copyToSystemClipboard(text) {
		t.Fatal("copyToSystemClipboard() found no usable client clipboard")
	}
	got, err := os.ReadFile(clipboard)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != text {
		t.Fatalf("clipboard text = %q, want %q", got, text)
	}
}

// A burst of copies runs one command at a time and ends with the last.
func TestClipboardWriterKeepsTheLastCopy(t *testing.T) {
	var mu sync.Mutex
	var got []string
	running, overlapped := atomic.Int32{}, atomic.Bool{}
	started, release := make(chan struct{}), make(chan struct{})
	c := clipboardWriter{copy: func(s string) bool {
		if running.Add(1) > 1 {
			overlapped.Store(true)
		}
		defer running.Add(-1)
		if s == "first" {
			close(started)
			<-release // the burst arrives while the first copy runs
		}
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
		return true
	}}
	c.write("first")
	<-started
	for i := range 50 {
		c.write(fmt.Sprint("copy ", i))
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		done := !c.running
		c.mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if overlapped.Load() {
		t.Fatal("two clipboard commands ran at once")
	}
	if len(got) != 2 || got[0] != "first" || got[1] != "copy 49" {
		t.Fatalf("copies run = %q, want the first and the last", got)
	}
}
