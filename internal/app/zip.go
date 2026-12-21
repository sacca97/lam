package app

import (
	"bytes"
	"compress/flate"
	"fmt"
	"io"
	"sync"
)

// What a server sends another machine is compressed: ssh does not do it, and
// a screen with its scrollback is a few hundred KB of text. The fastest level
// makes it a third in a millisecond or two; what is typed and its echo are
// too small to gain and go as they are.

// zipMin is the smallest payload worth compressing.
const zipMin = 1 << 10

var (
	zipWriters = sync.Pool{New: func() any {
		w, _ := flate.NewWriter(nil, flate.BestSpeed) // fails only for a level there is not
		return w
	}}
	zipReaders = sync.Pool{New: func() any { return flate.NewReader(bytes.NewReader(nil)) }}
)

// appendZipped appends data, compressed, to dst.
func appendZipped(dst, data []byte) []byte {
	out := bytes.NewBuffer(dst)
	w := zipWriters.Get().(*flate.Writer)
	defer zipWriters.Put(w)
	w.Reset(out)
	_, _ = w.Write(data) // a bytes.Buffer takes everything
	_ = w.Close()
	return out.Bytes()
}

// unzip is data uncompressed into buf, or into a larger one: at most limit
// bytes, whatever a peer sent.
func unzip(data, buf []byte, limit int) ([]byte, error) {
	r := zipReaders.Get().(io.ReadCloser)
	defer zipReaders.Put(r)
	if err := r.(flate.Resetter).Reset(bytes.NewReader(data), nil); err != nil {
		return nil, err
	}
	out := bytes.NewBuffer(buf[:0])
	n, err := io.Copy(out, io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("compressed data: %w", err)
	}
	if n > int64(limit) {
		return nil, fmt.Errorf("compressed data larger than %d bytes", limit)
	}
	return out.Bytes(), nil
}

// zippedFrame is a frame with its payload compressed, as a frameZipped: its
// type, then the payload. It reports false when that would not be smaller.
func zippedFrame(typ frameType, payload []byte) ([]byte, bool) {
	if len(payload) < zipMin {
		return nil, false
	}
	z := appendZipped(append(make([]byte, 0, len(payload)/2), byte(typ)), payload)
	return z, len(z) < len(payload)
}

// unzipFrame is the frame inside a frameZipped.
func unzipFrame(z, buf []byte) (frameType, []byte, error) {
	if len(z) == 0 || frameType(z[0]) == frameZipped {
		return 0, nil, fmt.Errorf("bad compressed frame")
	}
	payload, err := unzip(z[1:], buf, maxFramePayload)
	return frameType(z[0]), payload, err
}
