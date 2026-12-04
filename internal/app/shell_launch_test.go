package app

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestIsFallbackShellCommand(t *testing.T) {
	if !isFallbackShellCommand(fallbackShellCommand) {
		t.Fatal("fallback shell command was not recognized")
	}
	if isFallbackShellCommand(`exec "${SHELL:-/bin/sh}" -l`) {
		t.Fatal("unrelated shell command was marked as a managed fallback")
	}
}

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
