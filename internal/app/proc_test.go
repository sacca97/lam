package app

import (
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func startTestProcess(t *testing.T, script string) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// A session's folder is where its shell is now, not where it started: on
// macOS as on Linux.
func TestProcessWorkingDirectoryFollowsCd(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir()) // macOS: /var is /private/var
	if err != nil {
		t.Fatal(err)
	}
	pid := startTestProcess(t, "cd '"+dir+"' && sleep 5")
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if processWorkingDirectory(pid) == dir {
			return
		}
	}
	t.Fatalf("working directory = %q, want %q", processWorkingDirectory(pid), dir)
}

// A process tree computing shows CPU time, and its children are in the tree.
func TestProcessTreeCPUCountsChildren(t *testing.T) {
	pid := startTestProcess(t, "sh -c 'while :; do :; done' & wait")
	time.Sleep(300 * time.Millisecond)
	tree, ok := processTree(pid)
	if !ok || len(tree) < 2 {
		t.Fatalf("tree of %d = %v, %v; want the shell and its child", pid, tree, ok)
	}
	if cpu, children, ok := processTreeStats(pid); !ok || !children || cpu < 50*time.Millisecond {
		t.Fatalf("CPU of a busy tree = %v, %v", cpu, ok)
	}
	if _, ok := processTree(1 << 30); ok {
		t.Fatal("a process that does not exist has a tree")
	}
}
