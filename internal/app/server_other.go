//go:build !linux

package app

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// The pty stays in blocking mode, see ptyread.go.
func pollablePTY(f *os.File) (*os.File, error) { return f, nil }

// watchExit calls done once process pid has exited. The server that started
// a session reaps it; one that took it over is not its parent, and looks.
func watchExit(pid int, done func()) {
	go func() {
		for processAlive(pid) {
			time.Sleep(250 * time.Millisecond)
		}
		done()
	}()
}

func processAlive(pid int) bool { return unix.Kill(pid, 0) != unix.ESRCH }
