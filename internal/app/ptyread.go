package app

import (
	"errors"
	"os"
	"runtime"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Reading a session's pty so that it can be stopped between two reads, for a
// handoff (handoff.go): what is not read yet stays in the pty for the next
// server. On Linux Go's poller does it, with a deadline. On macOS the poller
// is kqueue, whose handling of ptys is not trusted with every session's
// output: there the pty stays in blocking mode, and select waits for it and
// for a pipe whose closing says to stop.

// selectPTY is whether ptys are read with select. LAM_PTY_SELECT=1 has it on
// Linux too, where the tests can run it.
var selectPTY = runtime.GOOS != "linux" || os.Getenv("LAM_PTY_SELECT") == "1"

var (
	errPTYStopped   = errors.New("the pty is no longer read")
	errTooManyFiles = errors.New("too many files are open")
)

type ptyReader struct {
	f       *os.File
	selects bool // selectPTY

	mu       sync.Mutex
	wakeR    *os.File // readable once wakeW is closed; nil with the poller
	wakeW    *os.File
	blocking bool // select cannot take its descriptor: it reads, but cannot be stopped
	stopping bool
	stopped  bool // a read was refused for it: the reader is on its way out
}

func newPTYReader(f *os.File) *ptyReader {
	r := &ptyReader{f: f, selects: selectPTY}
	if r.selects {
		r.wakeR, r.wakeW, _ = os.Pipe() // without one it reads, but cannot be stopped
	}
	return r
}

// Read waits for output, or for stop.
func (r *ptyReader) Read(buf []byte) (int, error) {
	for r.selects {
		r.mu.Lock()
		wake := r.wakeR
		blocking := r.blocking
		if r.stopping {
			r.stopped = true
			r.mu.Unlock()
			return 0, errPTYStopped
		}
		r.mu.Unlock()
		if wake == nil || blocking {
			break
		}
		ready, err := waitReadable(r.f, wake)
		if errors.Is(err, errTooManyFiles) {
			r.mu.Lock()
			r.blocking = !r.stopping // stopped meanwhile, it stops
			r.mu.Unlock()
			continue
		}
		if err != nil {
			return 0, err
		}
		if ready {
			break
		}
	}
	return r.f.Read(buf)
}

// waitReadable waits until f has something to read, or its end, or until
// wake does: false, whatever f has. Neither is closed meanwhile.
func waitReadable(f, wake *os.File) (ready bool, err error) {
	fc, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	wc, err := wake.SyscallConn()
	if err != nil {
		return false, err
	}
	var serr error
	err = fc.Control(func(ffd uintptr) {
		werr := wc.Control(func(wfd uintptr) {
			if ffd >= unix.FD_SETSIZE || wfd >= unix.FD_SETSIZE {
				serr = errTooManyFiles
				return
			}
			for {
				var set unix.FdSet
				set.Set(int(ffd))
				set.Set(int(wfd))
				_, serr = unix.Select(int(max(ffd, wfd))+1, &set, nil, nil, nil)
				if errors.Is(serr, unix.EINTR) || errors.Is(serr, unix.EAGAIN) {
					continue
				}
				ready = serr == nil && !set.IsSet(int(wfd))
				return
			}
		})
		if serr == nil {
			serr = werr
		}
	})
	if err == nil {
		err = serr
	}
	return ready, err
}

// stop has Read return, now and from now on.
func (r *ptyReader) stop() error {
	if !r.selects {
		return r.f.SetReadDeadline(time.Now())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wakeW == nil || r.blocking {
		return errors.New("its reader cannot be stopped")
	}
	r.stopping = true
	return r.wakeW.Close()
}

// again undoes stop. It reports whether the reader saw it, and has to be
// started again.
func (r *ptyReader) again() (restart bool) {
	if !r.selects {
		_ = r.f.SetReadDeadline(time.Time{})
		return false // its done channel tells
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		// The one it waits on is only let go of: it may be in use still.
		r.wakeR, r.wakeW, _ = os.Pipe()
	}
	restart = r.stopped
	r.stopping, r.stopped = false, false
	return restart
}

// Close closes the pty, and has the reader notice.
func (r *ptyReader) Close() {
	if r.selects {
		_ = r.stop()
	}
	r.f.Close()
}
