//go:build darwin

package app

/*
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <spawn.h>
#include <stdlib.h>
#include <sys/types.h>

#ifndef POSIX_SPAWN_SETSID
#define POSIX_SPAWN_SETSID 0x0400
#endif

// lamSpawnDetached starts path in a session of its own, with /dev/null for
// its standard streams and no other descriptors, and disclaims it: macOS
// then counts it as responsible for itself, not as lam.app's. Without that a
// server started by the window is listed as lam running in the background,
// for as long as it runs. Terminals start their shells the same way.
static int lamSpawnDetached(const char *path, char *const argv[], char *const envp[], pid_t *pid) {
	posix_spawnattr_t attr;
	posix_spawn_file_actions_t files;
	int err = posix_spawnattr_init(&attr);
	if (err) return err;
	err = posix_spawn_file_actions_init(&files);
	if (err) { posix_spawnattr_destroy(&attr); return err; }
	posix_spawnattr_setflags(&attr, POSIX_SPAWN_SETSID | POSIX_SPAWN_CLOEXEC_DEFAULT);
	// A private call, looked up at run time so a system without it still
	// starts the process, only not disclaimed.
	int (*disclaim)(posix_spawnattr_t *, int) = (int (*)(posix_spawnattr_t *, int))dlsym(RTLD_DEFAULT, "responsibility_spawnattrs_setdisclaim");
	if (disclaim) disclaim(&attr, 1);
	for (int fd = 0; fd < 3; fd++)
		posix_spawn_file_actions_addopen(&files, fd, "/dev/null", fd == 0 ? O_RDONLY : O_WRONLY, 0);
	err = posix_spawn(pid, path, &files, &attr, argv, envp);
	posix_spawn_file_actions_destroy(&files);
	posix_spawnattr_destroy(&attr);
	return err;
}
*/
import "C"

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// spawnDetached starts path with args (args[0] included) in a session of its
// own, disclaimed: see lamSpawnDetached.
func spawnDetached(path string, args []string) (*os.Process, error) {
	cstrings := func(list []string) (**C.char, func()) {
		arr := C.malloc(C.size_t(len(list)+1) * C.size_t(unsafe.Sizeof(uintptr(0))))
		p := unsafe.Slice((**C.char)(arr), len(list)+1)
		for i, s := range list {
			p[i] = C.CString(s)
		}
		p[len(list)] = nil
		return (**C.char)(arr), func() {
			for _, s := range p[:len(list)] {
				C.free(unsafe.Pointer(s))
			}
			C.free(arr)
		}
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	argv, freeArgv := cstrings(args)
	defer freeArgv()
	envp, freeEnv := cstrings(os.Environ())
	defer freeEnv()
	var pid C.pid_t
	if err := C.lamSpawnDetached(cpath, argv, envp, &pid); err != 0 {
		return nil, &os.PathError{Op: "posix_spawn", Path: path, Err: syscall.Errno(err)}
	}
	return os.FindProcess(int(pid))
}

// serverIdentifier is the code signing identifier of the copy of lam that
// runs the server: not lam.app's, so macOS does not count the server as the
// app running in the background.
const serverIdentifier = "io.github.sacca97.lam.server"

// serverBinary is the executable that runs the server and session hosts. In
// lam.app that is a copy outside the bundle, signed (ad hoc) under an
// identifier of its own: a process started from the bundle, or signed as the
// app, is the app as far as macOS is concerned, and lam.app would be listed
// as running in the background for as long as the sessions live. Elsewhere,
// and when the copy cannot be made, it is lam itself.
func serverBinary() (string, error) {
	self, err := selfBinary()
	if err != nil || !strings.Contains(self, ".app/Contents/MacOS/") {
		return self, err
	}
	if copied, err := serverCopy(self); err == nil {
		return copied, nil
	} else {
		logEvent("server copy: %v", err)
	}
	return self, nil
}

// serverCopy keeps ~/Library/Application Support/lam/lam-server the same
// build as self, with self's modification time (how a newer lam is told
// apart). A stamp next to it says which build it was made from.
func serverCopy(self string) (string, error) {
	st, err := os.Stat(self)
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Library", "Application Support", "lam")
	dst := filepath.Join(dir, "lam-server")
	stamp := fmt.Sprintf("%s %d %d\n", self, st.Size(), st.ModTime().UnixNano())
	if old, err := os.ReadFile(dst + ".stamp"); err == nil && string(old) == stamp {
		if _, err := os.Stat(dst); err == nil {
			return dst, nil
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return "", err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", dst, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	// Its own ad hoc signature: an executable must be signed to run on Apple
	// silicon, and the identifier must not be the app's.
	if out, err := exec.Command("/usr/bin/codesign", "--force", "-s", "-", "-i", serverIdentifier, tmp).CombinedOutput(); err != nil {
		return "", fmt.Errorf("codesign: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if err := os.Chtimes(tmp, st.ModTime(), st.ModTime()); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	return dst, os.WriteFile(dst+".stamp", []byte(stamp), 0o600)
}
