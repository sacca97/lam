//go:build !linux

package app

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// Elsewhere (macOS) the pty stays in blocking mode, as lam always had it:
// kqueue's handling of ptys is not trusted with every session's output, and
// a blocking read cannot be stopped between two reads. So the server keeps
// its sessions; a newer lam uses it until it exits, a minute after its last
// session ends, and the next session starts the newer one.
const handoffSupported = false

func servedHandoffVersion() int { return 0 }

func pollablePTY(f *os.File) (*os.File, error) { return f, nil }

// watchExit calls done once process pid has exited. Only a takeover adopts
// a process it did not start, and there is none here; this is the fallback.
func watchExit(pid int, done func()) {
	go func() {
		for processAlive(pid) {
			time.Sleep(250 * time.Millisecond)
		}
		done()
	}()
}

func processAlive(pid int) bool { return unix.Kill(pid, 0) != unix.ESRCH }
