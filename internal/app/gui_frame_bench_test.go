//go:build gui

package app

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// BenchmarkTermFrameLatency times layout separately from feeding output or
// moving the viewport. The samples are CPU-side frame times.
func BenchmarkTermFrameLatency(b *testing.B) {
	b.Run("Output", func(b *testing.B) {
		bt := newBenchTerm(b, 200, 60)
		bt.fill(0)
		bt.frame()
		measureTermFrames(b, bt, func(i int) {
			bt.e.em.Write([]byte(fmt.Sprintf("\x1b[%dmscrolling line %09d with styled text\x1b[0m\r\n", 31+i%6, i)))
		})
	})
	b.Run("Scrollback", func(b *testing.B) {
		bt := newBenchTerm(b, 200, 60)
		for i := 0; i < 200; i++ {
			bt.fill(i)
		}
		bt.frame()
		view := bt.g.focusedPane().view
		measureTermFrames(b, bt, func(i int) {
			view.scrollLines(1 - 2*(i&1))
		})
	})
}

func measureTermFrames(b *testing.B, bt *benchTerm, prepare func(int)) {
	var samples [1024]time.Duration
	var count int
	b.ReportAllocs()
	for b.Loop() {
		prepare(count)
		start := time.Now()
		bt.frame()
		samples[count%len(samples)] = time.Since(start)
		count++
	}
	durations := samples[:min(count, len(samples))]
	slices.Sort(durations)
	b.ReportMetric(float64(durations[(len(durations)-1)/2].Nanoseconds()), "p50-ns/frame")
	b.ReportMetric(float64(durations[(95*len(durations)+99)/100-1].Nanoseconds()), "p95-ns/frame")
	b.ReportMetric(float64(len(durations)), "samples")
}
