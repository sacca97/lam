package app

import (
	"errors"
	"io"
	"syscall"
	"time"
)

func popUTF8(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	i := len(data) - 1
	for i > 0 && data[i]&0xc0 == 0x80 {
		i--
	}
	return data[:i]
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if n > 0 {
			data = data[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// writePTY writes to a pty master and rides out a full line-discipline buffer.
// A terminal in canonical mode (a plain `cat`, a shell before it starts reading)
// accepts only a few KB at a time; the kernel then reports a short write with
// nothing written instead of blocking, and a large paste would be cut off. The
// write is retried while the reader catches up, for up to ptyWriteStall.
func writePTY(w io.Writer, data []byte) error {
	type writeDeadliner interface {
		SetWriteDeadline(time.Time) error
	}
	dw, hasDeadline := w.(writeDeadliner)
	if hasDeadline {
		defer func() { _ = dw.SetWriteDeadline(time.Time{}) }()
	}
	deadline := time.Now().Add(ptyWriteStall)
	for len(data) > 0 {
		if hasDeadline {
			_ = dw.SetWriteDeadline(deadline)
		}
		n, err := w.Write(data)
		if n > 0 {
			data = data[n:]
			deadline = time.Now().Add(ptyWriteStall)
		}
		if err != nil && !errors.Is(err, io.ErrShortWrite) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		if len(data) > 0 {
			if time.Now().After(deadline) {
				return io.ErrShortWrite
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	return nil
}

// ptyWriteStall is how long a write may make no progress before it gives up.
const ptyWriteStall = 30 * time.Second
