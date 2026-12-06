package app

import (
	"bytes"
	"io"
	"net"
	"slices"
	"testing"
	"time"
)

func TestAttachWithHistoryReplaysSnapshotBeforeLiveOutput(t *testing.T) {
	var response bytes.Buffer
	if err := writeFrame(&response, frameSnapshot, []byte("scrollback")); err != nil {
		t.Fatal(err)
	}
	if err := writeFrame(&response, frameOutput, []byte("live output")); err != nil {
		t.Fatal(err)
	}

	conn, err := attachWithHistory("test", 120, 40, historyAttachDial(response.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	// Split the header across reads, then cross from the header into the
	// payload in a single Read as the mux's forwarding loop can do.
	var first [10]byte
	for _, part := range [][]byte{first[:2], first[2:]} {
		n, err := conn.Read(part)
		if err != nil || n != len(part) {
			t.Fatalf("read returned %d bytes, want %d: %v", n, len(part), err)
		}
	}
	rest, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if got := append(first[:], rest...); !bytes.Equal(got, response.Bytes()) {
		t.Fatalf("replayed stream = %q, want %q", got, response.Bytes())
	}
}

func BenchmarkAttachWithHistory(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"256KiB", 256 << 10}, {"1MiB", 1 << 20}} {
		b.Run(size.name, func(b *testing.B) {
			var response bytes.Buffer
			if err := writeFrame(&response, frameSnapshot, bytes.Repeat([]byte{'x'}, size.bytes)); err != nil {
				b.Fatal(err)
			}
			dial := historyAttachDial(response.Bytes())
			replay := make([]byte, response.Len())
			var samples [1024]time.Duration
			count := 0
			b.ReportAllocs()
			b.SetBytes(int64(size.bytes))
			for b.Loop() {
				start := time.Now()
				conn, err := attachWithHistory("bench", 120, 40, dial)
				if err != nil {
					b.Fatal(err)
				}
				_, err = io.ReadFull(conn, replay)
				_ = conn.Close()
				if err != nil {
					b.Fatal(err)
				}
				samples[count%len(samples)] = time.Since(start)
				count++
			}
			durations := samples[:min(count, len(samples))]
			slices.Sort(durations)
			b.ReportMetric(float64(durations[(95*len(durations)+99)/100-1].Nanoseconds()), "p95-ns/attach")
		})
	}
}

func historyAttachDial(response []byte) func(string, time.Duration) (net.Conn, error) {
	return func(string, time.Duration) (net.Conn, error) {
		client, host := net.Pipe()
		go func() {
			defer host.Close()
			if typ, _, err := readFrame(host); err == nil && typ == frameAttachHistory {
				_ = writeAll(host, response)
			}
		}()
		return client, nil
	}
}
