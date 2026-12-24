package app

import (
	"sync/atomic"
	"testing"
	"time"
)

// A request to redraw that was dropped is made again, until a frame begins;
// then no more are.
func TestRedrawIsAskedForUntilAFrame(t *testing.T) {
	d := newDirtyFlag()
	defer close(d.wake)
	var asked atomic.Int64
	go d.redraw(func() {
		if asked.Add(1)%3 == 0 { // the others are dropped
			d.Store(false)
		}
	})
	for i := range int64(5) {
		d.Store(true)
		waitFor(t, "a frame", 5*time.Second, func() bool { return !d.Load() })
		if got := asked.Load(); got != 3*(i+1) {
			t.Fatalf("asked %d times for %d frames", got, i+1)
		}
	}
	time.Sleep(5 * redrawRetry)
	if got := asked.Load(); got != 15 {
		t.Errorf("asked %d times with nothing to draw", got)
	}
}

// While output keeps coming each frame is asked for at once, however long it
// goes on.
func TestRedrawKeepsUpWithOutput(t *testing.T) {
	d := newDirtyFlag()
	defer close(d.wake)
	frames := make(chan struct{}, 1)
	go d.redraw(func() {
		select {
		case frames <- struct{}{}:
		default:
		}
	})
	d.Store(true)
	start := time.Now()
	for range 200 {
		<-frames
		d.Store(false)
		d.Store(true) // output arrived while it was drawn
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("200 frames took %v", took)
	}
}
