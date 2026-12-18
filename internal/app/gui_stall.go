//go:build gui

package app

import (
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"
)

// stallLimit is how long the window's loop may be away from the system's
// events (a frame, a UI task) before lam writes down where it is stuck. Past a
// few seconds a compositor reports the window as not responding.
const stallLimit = 3 * time.Second

// stallWatch notes when the window's loop left its wait for the next event:
// zero while it waits.
type stallWatch struct {
	busySince atomic.Int64 // unix nanoseconds
}

func (s *stallWatch) busy() { s.busySince.Store(time.Now().UnixNano()) }
func (s *stallWatch) idle() { s.busySince.Store(0) }

// watch writes every goroutine's stack to a file, once per stall, when the
// loop has been busy for stallLimit, until done is closed.
func (s *stallWatch) watch(done <-chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var reported int64
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		since := s.busySince.Load()
		if since == 0 || since == reported || time.Since(time.Unix(0, since)) < stallLimit {
			continue
		}
		reported = since
		path := writeStallReport()
		logEvent("window: the UI loop has been stuck for %v; stacks in %s", time.Since(time.Unix(0, since)).Round(time.Second), path)
	}
}

func writeStallReport() string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	_ = os.MkdirAll(stateDir(), 0o755)
	path := filepath.Join(stateDir(), "stall-"+time.Now().Format("20060102-150405")+".txt")
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		return err.Error()
	}
	return path
}
