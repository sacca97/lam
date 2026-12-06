package lammobile

import (
	"os"
	"strings"
	"testing"
)

func TestPublicKey(t *testing.T) {
	dirMu.Lock()
	prevDir := dataDir
	dataDir = ""
	dirMu.Unlock()
	t.Cleanup(func() {
		dirMu.Lock()
		dataDir = prevDir
		dirMu.Unlock()
	})
	t.Setenv("HOME", os.Getenv("HOME"))
	t.Setenv("TMPDIR", os.Getenv("TMPDIR"))
	if _, err := PublicKey(); err == nil {
		t.Fatal("PublicKey succeeded before SetDataDir")
	}
	if err := SetDataDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	a, err := PublicKey()
	if err != nil || !strings.HasPrefix(a, "ssh-ed25519 ") {
		t.Fatalf("key %q: %v", a, err)
	}
	b, _ := PublicKey()
	if a != b {
		t.Fatal("key changed between calls")
	}
}
