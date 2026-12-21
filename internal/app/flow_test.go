package app

import (
	"bytes"
	"net"
	"testing"
	"time"
)

// flowLink runs a flow over a pretend link and says how long the last frames
// waited beyond the link's own delay.
func flowLink(bytesPerSecond float64, rtt time.Duration, frames int) (f *flow, waited time.Duration) {
	now := time.Unix(1, 0)
	f = newFlow()
	f.nowForAck = func() time.Time { return now }
	type inAir struct {
		end int64
		at  time.Time
	}
	var air []inAir
	free := now // when the link has carried all it has
	const size = 2000
	for n := 0; n < frames; {
		if !f.full() {
			f.wrote(size, now)
			n++
			if free.Before(now) {
				free = now
			}
			free = free.Add(time.Duration(size / bytesPerSecond * 1e9))
			waited = free.Sub(now)
			air = append(air, inAir{f.sent, free.Add(rtt)})
			continue
		}
		now = air[0].at
		f.ack(air[0].end)
		air = air[1:]
	}
	return f, waited
}

func TestFlowKeepsASlowLinkResponsive(t *testing.T) {
	if _, waited := flowLink(250e3, 50*time.Millisecond, 5000); waited > 250*time.Millisecond {
		t.Errorf("at 2 Mbit the queue is %v long", waited)
	}
	f, _ := flowLink(12.5e6, 50*time.Millisecond, 5000)
	if f.window < 500e3 {
		t.Errorf("at 100 Mbit only %d bytes are let go", f.window)
	}
}

func TestFlowIgnoresOddAcks(t *testing.T) {
	f := newFlow()
	f.wrote(100, time.Now())
	for _, n := range []int64{-5, 0, 101, parseAck([]byte("short"))} {
		f.ack(n)
	}
	if f.acked != 0 {
		t.Errorf("acked %d", f.acked)
	}
	if f.ack(parseAck(ackPayload(100))); f.acked != 100 || len(f.marks) != 0 {
		t.Errorf("acked %d with %d marks left", f.acked, len(f.marks))
	}
	var none *flow
	none.wrote(1, time.Now())
	none.ack(1)
	if none.full() || none.woken() != nil {
		t.Error("a client with no flow control is held back")
	}
}

// The writer stops when too much is on its way, goes on when the client says
// it came, and ends when the client goes.
func TestWriterWaitsForAcks(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	cl := newHostClient(server)
	cl.flow = newFlow()
	ended := make(chan struct{})
	go func() { cl.writeLoop(); close(ended) }()
	for range 3 {
		cl.send(hostFrame{typ: frameOutput, payload: bytes.Repeat([]byte("x"), flowStart)})
	}
	read := func() bool {
		_ = client.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		_, _, err := readRawFrame(client)
		return err == nil
	}
	if !read() || read() {
		t.Fatal("not one frame and then a wait")
	}
	cl.flow.ack(5 + flowStart)
	if !read() {
		t.Fatal("nothing after the acknowledgement")
	}
	cl.close()
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Fatal("the writer outlived its client")
	}
}

// flowPanes runs floods that share a pretend link for some time. rtt is the
// link's own delay at a time; it returns the longest queue in the last half.
func flowPanes(panes int, bytesPerSecond float64, rtt func(time.Duration) time.Duration, long time.Duration) (fs []*flow, worst time.Duration) {
	start := time.Unix(1, 0)
	now, free := start, start
	type inAir struct {
		pane int
		end  int64
		at   time.Time
	}
	var air []inAir
	for range panes {
		f := newFlow()
		f.nowForAck = func() time.Time { return now }
		fs = append(fs, f)
	}
	const size = 2000
	for now.Sub(start) < long {
		for sent := true; sent; {
			sent = false
			for i, f := range fs {
				if f.full() {
					continue
				}
				sent = true
				f.wrote(size, now)
				if free.Before(now) {
					free = now
				}
				free = free.Add(time.Duration(size / bytesPerSecond * 1e9))
				if now.Sub(start) > long/2 {
					worst = max(worst, free.Sub(now))
				}
				air = append(air, inAir{i, f.sent, free.Add(rtt(now.Sub(start)))})
			}
		}
		now = air[0].at
		fs[air[0].pane].ack(air[0].end)
		air = air[1:]
	}
	return fs, worst
}

// A link that becomes slower, on another network say, is not taken for a
// queue for ever.
func TestFlowLearnsASlowerLink(t *testing.T) {
	fs, _ := flowPanes(1, 12.5e6, func(at time.Duration) time.Duration {
		if at < 5*time.Second {
			return 30 * time.Millisecond
		}
		return 230 * time.Millisecond
	}, 20*time.Second)
	if fs[0].window < 500e3 {
		t.Errorf("only %d bytes are let go, quickest %v", fs[0].window, fs[0].quickest)
	}

	// Slower by less than counts as late: the frames that go alone tell.
	now := time.Unix(1, 0)
	f := newFlow()
	f.nowForAck = func() time.Time { return now }
	for i := range 30 {
		f.wrote(100, now)
		now = now.Add(map[bool]time.Duration{true: 30, false: 100}[i < 10] * time.Millisecond)
		f.ack(f.sent)
		now = now.Add(100 * time.Millisecond)
	}
	if f.quickest != 100*time.Millisecond {
		t.Errorf("quickest is still %v", f.quickest)
	}
}

// The queue of the panes themselves is not taken for a slower link: it does
// not grow with time.
func TestFlowDoesNotLearnItsOwnQueue(t *testing.T) {
	still := func(time.Duration) time.Duration { return 50 * time.Millisecond }
	for _, c := range []struct {
		panes int
		rate  float64
		most  time.Duration
	}{{1, 250e3, 250 * time.Millisecond}, {1, 100e3, 500 * time.Millisecond}, {3, 250e3, 600 * time.Millisecond}} {
		_, short := flowPanes(c.panes, c.rate, still, 20*time.Second)
		_, long := flowPanes(c.panes, c.rate, still, 10*time.Minute)
		t.Logf("%d panes at %.0f B/s: %v, then %v", c.panes, c.rate, short, long)
		if long > c.most || long > short*3/2 {
			t.Errorf("%d panes at %.0f B/s: the queue is %v long, later %v", c.panes, c.rate, short, long)
		}
	}
}
