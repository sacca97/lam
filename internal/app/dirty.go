package app

import (
	"sync/atomic"
	"time"
)

// dirtyFlag says the screen needs redrawing and wakes the draw loop. Waking it
// is what keeps echo latency low: a character that comes back from the
// session is drawn as it arrives, not at the next tick of a timer.
type dirtyFlag struct {
	v    atomic.Bool
	wake chan struct{}
}

func newDirtyFlag() *dirtyFlag { return &dirtyFlag{wake: make(chan struct{}, 1)} }

// Store sets or clears the flag. The draw loop is woken only when the flag
// goes from clean to dirty: while output keeps arriving the flag stays set
// until a frame is drawn, and waking the loop for every chunk would cost far
// more than the drawing it saves.
func (d *dirtyFlag) Store(dirty bool) {
	if !dirty {
		d.v.Store(false)
		return
	}
	if !d.v.Swap(true) {
		select {
		case d.wake <- struct{}{}:
		default: // already awake
		}
	}
}

func (d *dirtyFlag) Load() bool { return d.v.Load() }

// How soon a redraw is asked for again when none has begun, and at most how
// seldom: a window that is hidden draws nothing for as long as it is.
const redrawRetry, redrawRetryMax = 4 * time.Millisecond, 500 * time.Millisecond

// redraw calls ask each time the screen needs redrawing, and again until a
// frame has begun, which clears the flag. Asking once is not enough: Gio drops
// what it is asked while it hands an event or a frame over, and with the flag
// set nothing would ask again. The window then stood still while its session
// went on, until a key or the mouse woke it.
func (d *dirtyFlag) redraw(ask func()) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	wait := redrawRetry
	for {
		select {
		case _, ok := <-d.wake: // dirty again: the last frame has begun
			if !ok {
				return
			}
			wait = redrawRetry
		case <-timer.C:
			if !d.Load() {
				continue // drawn; the next wake starts over
			}
			wait = min(2*wait, redrawRetryMax)
		}
		ask()
		timer.Reset(wait)
	}
}
