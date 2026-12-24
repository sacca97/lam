package app

import (
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// A descriptor select cannot take is still read, only not stopped.
func TestPTYReaderReadsHighDescriptors(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	fd, err := unix.FcntlInt(r.Fd(), unix.F_DUPFD_CLOEXEC, unix.FD_SETSIZE)
	if err != nil {
		t.Skipf("no descriptor that high: %v", err)
	}
	high := os.NewFile(uintptr(fd), "high")
	defer high.Close()
	wakeR, wakeW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer wakeR.Close()
	defer wakeW.Close()
	p := &ptyReader{f: high, selects: true, wakeR: wakeR, wakeW: wakeW}
	for _, want := range []string{"one", "two"} {
		if _, err := w.WriteString(want); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 16)
		if n, err := p.Read(buf); err != nil || string(buf[:n]) != want {
			t.Fatalf("read %q, %v; want %q", buf[:n], err, want)
		}
	}
	if p.stop() == nil {
		t.Error("a reader that cannot be stopped said it was")
	}
}

// A stopped reader leaves what it has not read, and reads it after again.
func TestPTYReaderStopsAndGoesOn(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	p := &ptyReader{f: r, selects: true}
	if p.wakeR, p.wakeW, err = os.Pipe(); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	buf := make([]byte, 16)
	go func() { _, err := p.Read(buf); got <- err }()
	if err := p.stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-got; !errors.Is(err, errPTYStopped) {
		t.Fatalf("stopped read: %v", err)
	}
	if _, err := w.WriteString("later"); err != nil {
		t.Fatal(err)
	}
	if !p.again() {
		t.Error("the reader was not to be started again")
	}
	if n, err := p.Read(buf); err != nil || string(buf[:n]) != "later" {
		t.Fatalf("read %q, %v", buf[:n], err)
	}
}
