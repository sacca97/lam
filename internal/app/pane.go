package app

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// A pane: the window's view of one session, attached through its server's
// socket (this machine's, or a host's forwarded here), with the terminal
// emulator that keeps its screen.

// paneRestartHold is how long a pane that ended is kept before attaching again.
const paneRestartHold = 3 * time.Second

// emWriteChunk is how much output is parsed under the terminal's lock at once.
const emWriteChunk = 16 << 10

type embedded struct {
	name           string
	remote         bool // on another machine: an answer takes a round trip
	identity       string
	stream         *attachment    // the session's stream from its server
	out            chan hostFrame // writes for the writer goroutine, with each paste as one item
	pendingBytes   atomic.Int64   // queued and in-flight payloads
	send           func([]byte)   // how the interface's own reports (mouse) reach the session
	em             *termEmu
	terminalMu     sync.RWMutex
	mouseModes     mouseModeTracker
	bracketedPaste atomic.Bool
	cwdMu          sync.RWMutex
	cwd            string
	done           atomic.Bool
	inputRejected  atomic.Bool
	started        time.Time

	pasteInterrupted atomic.Bool
	outputs          atomic.Uint64 // output frames parsed, so the window can tell its wheel was answered
	lastOutput       atomic.Int64  // when the last one was, in unix nanoseconds
}

func startEmbedded(c *lamClient, name string, cols, rows int, dirty *dirtyFlag) (*embedded, error) {
	stream, err := c.attachStream(name, cols, rows)
	if err != nil {
		return nil, err
	}
	e, err := startStreamPane(name, stream, cols, rows, dirty)
	if err == nil {
		e.remote = !c.local()
	}
	return e, err
}

// newEmbedded builds a pane and its emulator. What the terminal sends back
// (mouse reports) is queued and written by its own goroutine through send:
// the emulator calls this while parsing, and a program that is not reading its
// input must not be able to stall it. stop ends the sending goroutine.
func newEmbedded(name string, cols, rows int, dirty *dirtyFlag, send func([]byte)) (e *embedded, stop func(), err error) {
	e = &embedded{name: name, send: send, started: time.Now()}
	replies := make(chan []byte, 256)
	quit := make(chan struct{})
	go func() {
		for {
			select {
			case data := <-replies:
				e.send(data)
			case <-quit:
				return
			}
		}
	}()
	em, err := newTermEmu(cols, rows, termCallbacks{
		WritePty: func(data []byte) {
			select {
			case replies <- append([]byte(nil), data...):
			default: // queue full: drop the report rather than block
			}
		},
		Pwd: func(uri string) {
			if cwd := terminalWorkingDirectory(uri); cwd != "" {
				e.setWorkingDirectory(cwd)
			}
		},
		// The emulator swallows clipboard writes; hand them to the machine
		// running the UI, which is where the user is.
		ClipboardWrite: programCopy,
		ModeChanged: func(mode ansi.Mode, enabled bool) {
			if mode == ansi.ModeBracketedPaste {
				e.bracketedPaste.Store(enabled)
			}
			if e.mouseModes.Update(mode, enabled) {
				dirty.Store(true)
			}
		},
	})
	if err != nil {
		close(quit)
		return nil, nil, err
	}
	e.em = em
	return e, func() { close(quit) }, nil
}

// startStreamPane attaches a pane to a session. The stream carries the
// session host's frames: a snapshot of the screen, then its output.
func startStreamPane(name string, stream *attachment, cols, rows int, dirty *dirtyFlag) (*embedded, error) {
	var e *embedded
	e, stop, err := newEmbedded(name, cols, rows, dirty, func(data []byte) { _ = e.writeInput(data) })
	if err != nil {
		stream.close()
		return nil, err
	}
	e.stream = stream
	readerDone := make(chan struct{})
	// Writes to a stalled link block, so the interface only queues frames; this
	// goroutine ends when the stream is closed, which fails its write.
	e.out = make(chan hostFrame, 1024)
	go e.writeStream(readerDone, dirty)
	go func() {
		defer stop()
		defer close(readerDone)
		e.readStream(dirty)
	}()
	return e, nil
}

func (e *embedded) writeStream(readerDone <-chan struct{}, dirty *dirtyFlag) {
	for {
		select {
		case f := <-e.out:
			var err error
			switch f.typ {
			case frameInput:
				err = e.stream.writeInput(f.payload)
			case framePasteStart:
				err = e.stream.writePaste(f.payload)
			case frameResize, frameOutput, frameSnapshot, framePasteChunk, frameInputRejected, frameZipped, frameAck:
				err = e.stream.writeFrame(f.typ, f.payload)
			}
			e.pendingBytes.Add(-int64(len(f.payload)))
			if errors.Is(err, errPasteInterrupted) {
				e.pasteInterrupted.Store(true)
				dirty.Store(true)
				continue
			}
			if err != nil {
				return
			}
		case <-readerDone:
			return
		}
	}
}

func (e *embedded) readStream(dirty *dirtyFlag) {
	var buf frameBuffer
	for {
		typ, payload, err := e.stream.readFrameInto(&buf)
		if err != nil {
			e.done.Store(true)
			dirty.Store(true)
			return
		}
		switch typ {
		case frameInputRejected:
			e.inputRejected.Store(true)
			dirty.Store(true)
		case frameSnapshot, frameOutput:
			// A frame can be megabytes; parsed in pieces, the window, which
			// reads the screen on every frame, never waits on more than one.
			for len(payload) > 0 {
				n := min(len(payload), emWriteChunk)
				e.terminalMu.Lock()
				e.em.Write(payload[:n])
				e.terminalMu.Unlock()
				payload = payload[n:]
			}
			e.lastOutput.Store(time.Now().UnixNano())
			e.outputs.Add(1)
			dirty.Store(true)
		case frameInput, frameResize, framePasteStart, framePasteChunk: // client frames
		}
	}
}

// writeInput sends bytes to the session as if typed.
func (e *embedded) writeInput(data []byte) error {
	return e.queueFrame(frameInput, append([]byte(nil), data...))
}

// queueFrame hands ownership of payload to the writer without waiting on the
// link. An input batch takes one slot even when it needs many wire frames.
func (e *embedded) queueFrame(typ frameType, payload []byte) error {
	if e.done.Load() {
		return errors.New("connection is not accepting input")
	}
	size := int64(len(payload))
	if e.pendingBytes.Add(size) <= maxPendingInput {
		select {
		case e.out <- hostFrame{typ: typ, payload: payload}:
			return nil
		default:
		}
	}
	e.pendingBytes.Add(-size)
	return errors.New("pane input queue is full")
}

func (e *embedded) setWorkingDirectory(cwd string) {
	e.cwdMu.Lock()
	e.cwd = cwd
	e.cwdMu.Unlock()
}

func (e *embedded) resize(cols, rows int) {
	e.terminalMu.Lock()
	defer e.terminalMu.Unlock()
	e.em.Resize(cols, rows)
	_ = e.queueFrame(frameResize, resizePayload(cols, rows))
}

func (e *embedded) sendMouse(mouse uv.MouseEvent) {
	e.terminalMu.Lock()
	defer e.terminalMu.Unlock()
	e.em.SendMouse(mouse)
}

func (e *embedded) close() {
	e.stream.close()
	e.terminalMu.Lock()
	e.em.Close()
	e.terminalMu.Unlock()
}

func quitAllBody(sessions []sessionInfo, remote bool) []string {
	where := ""
	if remote {
		where = " here and on the remote host"
	}
	body := []string{fmt.Sprintf("Stop %d session(s)%s and close lam?", len(sessions), where)}
	for i, s := range sessions {
		if i == 4 && len(sessions) > 5 {
			body = append(body, fmt.Sprintf("… and %d more", len(sessions)-4))
			break
		}
		body = append(body, "  "+s.Name)
	}
	return append(body, "Their running programs will be terminated.")
}
