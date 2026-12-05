package app

import (
	"os"
	"path/filepath"
	"testing"
)

// The login environment is remembered for the shell that gave it, and only
// adds what the process lacks.
func TestLoginEnvIsRememberedPerShell(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	shell := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\nprintf 'LAM_TEST_FROM_PROFILE=yes\\nHOME=/elsewhere\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := cachedLoginEnv(shell); ok {
		t.Fatal("remembered before it was read")
	}
	env, err := readLoginEnv(shell)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := cachedLoginEnv(shell); !ok || got != env {
		t.Fatalf("not remembered: %q %v", got, ok)
	}
	if _, ok := cachedLoginEnv("/bin/other"); ok {
		t.Error("another shell's environment was used")
	}
	if st, _ := os.Stat(loginEnvCacheFile()); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	t.Setenv("LAM_TEST_FROM_PROFILE", "")
	os.Unsetenv("LAM_TEST_FROM_PROFILE")
	home := os.Getenv("HOME")
	applyLoginEnv(env)
	if os.Getenv("LAM_TEST_FROM_PROFILE") != "yes" || os.Getenv("HOME") != home {
		t.Errorf("applied: LAM_TEST_FROM_PROFILE=%q HOME=%q", os.Getenv("LAM_TEST_FROM_PROFILE"), os.Getenv("HOME"))
	}
}
