package app

import (
	"encoding/binary"
	"sync"
	"time"
)

// All the panes of a host share one ssh connection, which takes in far more
// than a slow link carries: what a noisy pane prints would wait inside it,
// with every other pane's output behind. The server cannot see that queue, so
// a client says how much it has received (frameAck), and the server keeps
// what is on its way small enough not to delay the rest: it starts with
// flowStart bytes, lets more go while they arrive promptly, and halves them
// when they come late. What does not fit waits in the session's own queue,
// where a client too far behind is sent the current screen instead of the
// backlog (hostLagBytes).
const (
	flowStart  = 16 << 10 // small, so that the first answers tell the link's own delay
	flowMin    = 16 << 10
	flowMax    = 4 << 20
	flowPrompt = 40 * time.Millisecond  // over the quickest seen: nothing much queued
	flowLate   = 100 * time.Millisecond // over it: a queue the other panes feel
	ackEvery   = 4 << 10
	// The link itself has become slower (another network, a VPN) once this
	// many answers over this long were all slow with no queue of ours to
	// blame: quickest is then measured again.
	flowSlowFor  = 2 * time.Second
	flowSlowAcks = 8
	// ackedLagBytes is hostLagBytes for a client that acknowledges: only
	// its own pane waits for the backlog, so more of it is kept, and with it
	// the scrollback.
	ackedLagBytes = 512 << 10
)

// flow is how much of a client's stream is on its way.
type flow struct {
	mu        sync.Mutex
	window    int64
	sent      int64
	acked     int64
	marks     []flowMark // the frames on their way
	quickest  time.Duration
	cutAt     int64         // sent when the window was last halved: one halving per queue
	wake      chan struct{} // an acknowledgement came
	nowForAck func() time.Time

	// The slow answers in a row that our own queue does not explain.
	slow      int
	slowSince time.Time
	slowBest  time.Duration
}

type flowMark struct {
	end int64 // of the frame in the stream
	at  time.Time
	// alone is whether nothing else of this client was on its way.
	alone bool
}

func newFlow() *flow {
	return &flow{window: flowStart, wake: make(chan struct{}, 1), nowForAck: time.Now}
}

// full is whether the next frame should wait for an acknowledgement.
func (f *flow) full() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent-f.acked >= f.window
}

// wrote notes a frame about to be written.
func (f *flow) wrote(n int, at time.Time) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	alone := f.sent == f.acked
	f.sent += int64(n)
	f.marks = append(f.marks, flowMark{f.sent, at, alone})
}

// ack notes that the client has received the stream up to n.
func (f *flow) ack(n int64) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if n <= f.acked || n > f.sent {
		return // of an earlier connection, or nonsense
	}
	limiting := f.sent-f.acked >= f.window/2
	got := n - f.acked
	f.acked = n
	var last flowMark
	i := 0
	for ; i < len(f.marks) && f.marks[i].end <= n; i++ {
		last = f.marks[i]
	}
	f.marks = append(f.marks[:0], f.marks[i:]...)
	if !last.at.IsZero() {
		now := f.nowForAck()
		took := now.Sub(last.at)
		if f.quickest == 0 || took < f.quickest {
			f.quickest = took
		}
		f.remeasure(now, took, last.alone)
		switch late := took - f.quickest; {
		case late > flowLate && n > f.cutAt:
			f.window, f.cutAt = max(f.window/2, flowMin), f.sent
		case late < flowPrompt && limiting:
			f.window = min(f.window+got, flowMax)
		}
	}
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// remeasure lets quickest go up when the link's own delay has. A frame that
// went alone, or with the window at its smallest, has no queue of this client
// before it, or a short one: if all of those are slow for a while, that is
// how the link is now.
func (f *flow) remeasure(now time.Time, took time.Duration, alone bool) {
	late := took - f.quickest
	if late < flowPrompt {
		f.slow = 0
		return
	}
	if !alone && (f.window > flowMin || late <= flowLate) {
		return
	}
	if f.slow == 0 {
		f.slowSince, f.slowBest = now, took
	}
	f.slow++
	f.slowBest = min(f.slowBest, took)
	if f.slow >= flowSlowAcks && now.Sub(f.slowSince) >= flowSlowFor {
		f.quickest, f.slow = f.slowBest, 0
	}
}

// woken is a channel that says to look again; nil, for ever quiet, without
// flow control.
func (f *flow) woken() <-chan struct{} {
	if f == nil {
		return nil
	}
	return f.wake
}

func ackPayload(n int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(n)) }

func parseAck(p []byte) int64 {
	if len(p) != 8 {
		return 0
	}
	return int64(binary.BigEndian.Uint64(p))
}
