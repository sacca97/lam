package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// What lam needs to know about the processes in a session, read from /proc.
// proc_darwin.go answers the same questions on macOS.

func processArgv(pid int) []string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
}

// groupChildren are the children of pid; on Linux they share its group
// unless they made their own, which a shell without job control does not.
func groupChildren(_, pid int) []int { return procChildren(pid) }

// processWorkingDirectory is the directory pid is in now, or "".
func processWorkingDirectory(pid int) string {
	if pid <= 0 {
		return ""
	}
	path, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return ""
	}
	return existingDir(path)
}

// processTree is pid and its living descendants; ok is false when pid is gone.
func processTree(pid int) (tree []int, ok bool) {
	ok = walkLiveProcessTree(pid, func(p int, _ []string) { tree = append(tree, p) })
	return tree, ok
}

func walkLiveProcessTree(pid int, visit func(int, []string)) bool {
	var walk func(int, int) bool
	walk = func(p, depth int) bool {
		fields, alive := procStat(p)
		if !alive {
			return false
		}
		visit(p, fields)
		if depth == 8 {
			return true
		}
		for _, child := range procChildren(p) {
			walk(child, depth+1)
		}
		return true
	}
	return walk(pid, 0)
}

func processChildrenLive(pid int, _ bool) (children, ok bool) {
	if _, alive := procStat(pid); !alive {
		return false, false
	}
	for _, child := range procChildren(pid) {
		if _, alive := procStat(child); alive {
			return true, true
		}
	}
	return false, true
}

func processTreeStats(pid int) (cpu time.Duration, children, ok bool) {
	ok = walkLiveProcessTree(pid, func(p int, fields []string) {
		children = children || p != pid
		cpu += processCPUFields(fields)
	})
	return cpu, children, ok
}

// Include CPU time of already-reaped children so short commands count too.
func processCPUFields(f []string) time.Duration {
	if len(f) < 15 {
		return 0
	}
	var ticks int64
	for _, i := range []int{11, 12, 13, 14} { // utime, stime, cutime, cstime
		v, err := strconv.ParseInt(f[i], 10, 64)
		if err != nil {
			return 0
		}
		ticks += v
	}
	return time.Duration(ticks) * time.Second / 100 // USER_HZ is 100
}

// procStat is the fields of /proc/<pid>/stat after the command name (the
// first is the state); alive is false for a zombie or a process gone. The
// name is in parentheses and may hold spaces, so fields start after the last.
func procStat(pid int) (fields []string, alive bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil, false
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return nil, false
	}
	fields = strings.Fields(string(data[end+1:]))
	if len(fields) == 0 || fields[0] == "Z" || fields[0] == "X" {
		return nil, false
	}
	return fields, true
}

// procChildren lists the children of pid. A child is listed under the thread
// that forked it, so every thread's list is read.
func procChildren(pid int) []int {
	dir := "/proc/" + strconv.Itoa(pid) + "/task"
	tasks, _ := os.ReadDir(dir)
	var out []int
	for _, task := range tasks {
		data, _ := os.ReadFile(filepath.Join(dir, task.Name(), "children"))
		for field := range strings.FieldsSeq(string(data)) {
			if n, err := strconv.Atoi(field); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

// processOpenFiles are the paths of the files pid has open.
func processOpenFiles(pid int) []string {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil && filepath.IsAbs(target) {
			out = append(out, target)
		}
	}
	return out
}
