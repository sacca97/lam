package app

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// On Linux a server can hand its sessions to a newer one: the pty is served
// by Go's poller (epoll), so a deadline stops its reader between two reads.
const handoffSupported = true

func servedHandoffVersion() int { return handoffVersion }

// pollablePTY replaces the pty creack/pty returns, which its size call has
// put in blocking mode, with a non-blocking one Go's poller serves: a read
// on it waits without holding a thread, and a deadline stops it, which a
// handoff needs.
func pollablePTY(f *os.File) (*os.File, error) {
	fd, err := dupFD(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	f.Close()
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "/dev/ptmx"), nil
}

// watchExit calls done once process pid has exited. The server that started
// a session reaps it; one that took the session over is not its parent, so it
// watches through a pidfd.
func watchExit(pid int, done func()) {
	if fd, err := unix.PidfdOpen(pid, unix.PIDFD_NONBLOCK); err == nil {
		f := os.NewFile(uintptr(fd), "pidfd")
		if raw, err := f.SyscallConn(); err == nil {
			go func() {
				defer f.Close()
				exited := func(fd uintptr) bool {
					n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
					if n < 0 {
						return err != unix.EINTR
					}
					return n > 0
				}
				if raw.Read(exited) == nil {
					done()
					return
				}
				// Not pollable here: look now and then.
				for {
					stop := false
					_ = raw.Control(func(fd uintptr) { stop = exited(fd) })
					if stop {
						done()
						return
					}
					time.Sleep(250 * time.Millisecond)
				}
			}()
			return
		}
		f.Close()
	}
	go func() {
		for processAlive(pid) {
			time.Sleep(250 * time.Millisecond)
		}
		done()
	}()
}

// processAlive is false for a process that is gone or a zombie.
func processAlive(pid int) bool {
	if unix.Kill(pid, 0) == unix.ESRCH {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return !os.IsNotExist(err)
	}
	for i := len(data) - 1; i > 0; i-- { // the state follows the last ')'
		if data[i] == ')' && i+2 < len(data) {
			return data[i+2] != 'Z' && data[i+2] != 'X'
		}
	}
	return true
}
