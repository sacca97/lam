package app

/*
#include <libproc.h>
#include <sys/proc_info.h>
#include <mach/mach_time.h>
#include <string.h>

// lamCWD writes the working directory of pid to out; -1 when it is unknown.
static int lamCWD(int pid, char *out, int n) {
	struct proc_vnodepathinfo vpi;
	if (proc_pidinfo(pid, PROC_PIDVNODEPATHINFO, 0, &vpi, sizeof vpi) != sizeof vpi) return -1;
	strlcpy(out, vpi.pvi_cdir.vip_path, n);
	return 0;
}

// lamCPU is the CPU time of pid in nanoseconds; -1 when it is unknown.
static long long lamCPU(int pid) {
	struct proc_taskinfo ti;
	if (proc_pidinfo(pid, PROC_PIDTASKINFO, 0, &ti, sizeof ti) != sizeof ti) return -1;
	mach_timebase_info_data_t tb;
	mach_timebase_info(&tb);
	return (long long)((ti.pti_total_user + ti.pti_total_system) * tb.numer / tb.denom);
}
*/
import "C"

import (
	"bytes"
	"encoding/binary"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// What lam needs to know about the processes in a session, from libproc and
// sysctl: macOS has no /proc. proc_linux.go answers the same questions.

// processArgv reads kern.procargs2: argc, the executable path, padding, then
// argv as NUL-terminated strings.
func processArgv(pid int) []string {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(buf) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(buf))
	rest := buf[4:]
	i := bytes.IndexByte(rest, 0) // the executable path
	if i < 0 {
		return nil
	}
	rest = rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	var argv []string
	for len(argv) < argc && len(rest) > 0 {
		j := bytes.IndexByte(rest, 0)
		if j < 0 {
			break
		}
		argv = append(argv, string(rest[:j]))
		rest = rest[j+1:]
	}
	return argv
}

// groupChildren are the processes of the group whose parent is pid.
func groupChildren(group, pid int) []int {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", group)
	if err != nil {
		return nil
	}
	var out []int
	for _, p := range procs {
		if int(p.Eproc.Ppid) == pid {
			out = append(out, int(p.Proc.P_pid))
		}
	}
	return out
}

// processWorkingDirectory is the directory pid is in now, or "".
func processWorkingDirectory(pid int) string {
	if pid <= 0 {
		return ""
	}
	var buf [C.MAXPATHLEN]C.char
	if C.lamCWD(C.int(pid), &buf[0], C.int(len(buf))) != 0 {
		return ""
	}
	return existingDir(C.GoString((*C.char)(unsafe.Pointer(&buf[0]))))
}

type processSnapshot struct {
	children map[int][]int
	alive    map[int]bool
}

var processSnapshots struct {
	sync.Mutex
	current *processSnapshot
	until   time.Time
}

func readProcessSnapshot() *processSnapshot {
	const zombie = 5 // SZOMB
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil
	}
	s := &processSnapshot{children: make(map[int][]int), alive: make(map[int]bool, len(procs))}
	for _, p := range procs {
		if p.Proc.P_stat == zombie {
			continue
		}
		pid, parent := int(p.Proc.P_pid), int(p.Eproc.Ppid)
		s.children[parent] = append(s.children[parent], pid)
		s.alive[pid] = true
	}
	return s
}

// Periodic watches share a short-lived, immutable process listing. Explicit
// liveness requests can still ask the kernel directly.
func currentProcessSnapshot(fresh bool) *processSnapshot {
	if fresh {
		return readProcessSnapshot()
	}
	processSnapshots.Lock()
	defer processSnapshots.Unlock()
	if !time.Now().Before(processSnapshots.until) {
		processSnapshots.current = readProcessSnapshot()
		processSnapshots.until = time.Now().Add(250 * time.Millisecond)
	}
	return processSnapshots.current
}

func processChildrenLive(pid int, fresh bool) (children, ok bool) {
	s := currentProcessSnapshot(fresh)
	return s != nil && len(s.children[pid]) != 0, s != nil && s.alive[pid]
}

func processTree(pid int) (tree []int, ok bool) {
	ok = walkLiveProcessTree(pid, func(p int) { tree = append(tree, p) })
	return tree, ok
}

func walkLiveProcessTree(pid int, visit func(int)) bool {
	s := currentProcessSnapshot(false)
	if s == nil || !s.alive[pid] {
		return false
	}
	var walk func(int, int)
	walk = func(p, depth int) {
		visit(p)
		if depth == 8 {
			return
		}
		for _, child := range s.children[p] {
			walk(child, depth+1)
		}
	}
	walk(pid, 0)
	return true
}

// macOS does not count already-reaped children in the process's CPU time.
func processTreeStats(pid int) (cpu time.Duration, children, ok bool) {
	ok = walkLiveProcessTree(pid, func(p int) {
		children = children || p != pid
		if ns := C.lamCPU(C.int(p)); ns >= 0 {
			cpu += time.Duration(ns)
		}
	})
	return cpu, children, ok
}
