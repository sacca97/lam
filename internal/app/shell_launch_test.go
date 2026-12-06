package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestTerminalWorkingDirectory(t *testing.T) {
	if got := terminalWorkingDirectory("file://localhost/home/sacca/project%20one"); got != "/home/sacca/project one" {
		t.Fatalf("terminalWorkingDirectory(file URL) = %q", got)
	}
	if got := terminalWorkingDirectory("/tmp/work/.."); got != "/tmp" {
		t.Fatalf("terminalWorkingDirectory(absolute path) = %q", got)
	}
	if got := terminalWorkingDirectory("relative/path"); got != "" {
		t.Fatalf("terminalWorkingDirectory(relative path) = %q, want empty", got)
	}
}

func TestProcessHasLiveChildren(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process child inspection uses Linux /proc")
	}
	cmd := exec.Command("sh", "-c", "sleep 5 & wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		busy, err := processHasLiveChildren(cmd.Process.Pid)
		if err == nil && busy {
			return
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("running child process was not detected")
}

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

func TestExtractMarkedPath(t *testing.T) {
	out := "motd noise\n" + loginPathMarker + "/a:/b" + loginPathMarker + "\n"
	if got := extractMarkedPath(out); got != "/a:/b" {
		t.Fatalf("extractMarkedPath() = %q", got)
	}
	if got := extractMarkedPath("no marker"); got != "" {
		t.Fatalf("extractMarkedPath(no marker) = %q", got)
	}
}

func TestMergePATHKeepsOrderAndSkipsMissing(t *testing.T) {
	dir := t.TempDir()
	got := mergePATH("/usr/bin::/bin", []string{"/usr/bin", dir, dir, "/does/not/exist", ""})
	if want := "/usr/bin:/bin:" + dir; got != want {
		t.Fatalf("mergePATH() = %q, want %q", got, want)
	}
}

func TestLoginShellPATHIsCached(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// A shell that prints a marked PATH and counts how often it was started.
	dir := t.TempDir()
	counter := filepath.Join(dir, "count")
	shell := filepath.Join(dir, "fakeshell")
	script := "#!/bin/sh\necho x >> " + counter + "\nprintf '%s%s%s' " + loginPathMarker + " /fake/bin:/usr/bin " + loginPathMarker + "\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)

	for range 3 {
		if got := loginShellPATH(); got != "/fake/bin:/usr/bin" {
			t.Fatalf("loginShellPATH() = %q", got)
		}
	}
	if data, _ := os.ReadFile(counter); len(data) != 2 { // "x\n" once
		t.Fatalf("the shell was started %d times, want 1", len(data)/2)
	}

	// An expired entry is refreshed.
	stale := loginPathCache{Shell: shell, Path: "/stale", Fetched: time.Now().Add(-2 * loginPathCacheTTL)}
	data, _ := json.Marshal(stale)
	if err := os.WriteFile(loginPathCacheFile(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loginShellPATH(); got != "/fake/bin:/usr/bin" {
		t.Fatalf("stale cache used: %q", got)
	}
}
