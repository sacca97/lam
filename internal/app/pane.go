package app

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// A pane: the window's view of one session, attached through its socket
// (this machine) or a channel of the remote connection (a host), with the
// terminal emulator that keeps its screen.

// paneRestartHold is how long a pane that ended is kept before attaching again.
const paneRestartHold = 3 * time.Second

type embedded struct {
	name           string
	identity       string
	stream         io.ReadWriteCloser // the session's channel: its socket or the remote connection
	out            chan []byte        // frames for the writer goroutine
	send           func([]byte)       // how the interface's own reports (mouse) reach the session
	em             *termEmu
	terminalMu     sync.RWMutex
	mouseModes     mouseModeTracker
	bracketedPaste atomic.Bool
	cwdMu          sync.RWMutex
	cwd            string
	done           atomic.Bool
	linkGen        int // which remote connection this pane attached over
	started        time.Time
}

// currentLinkStatus is the state of the remote connection; a local backend is
// always up.
func currentLinkStatus() linkStatus {
	if m, ok := backend().(linkMonitor); ok {
		return m.LinkStatus()
	}
	return linkStatus{Up: true}
}

func startEmbedded(name string, cols, rows int, dirty *dirtyFlag) (*embedded, error) {
	// A session is attached over its socket, or a remote one over the connection.
	b, short, err := routeBackend(name)
	if err != nil {
		return nil, err
	}
	attacher, ok := b.(streamAttacher)
	if !ok {
		return nil, fmt.Errorf("the %s backend cannot attach sessions", b.Name())
	}
	gen := currentLinkStatus().Gen // before attaching: the link may be replaced meanwhile
	stream, err := attacher.OpenAttachStream(short, cols, rows)
	if err != nil {
		return nil, err
	}
	p, err := startStreamPane(name, stream, cols, rows, dirty)
	if p != nil {
		p.linkGen = gen
	}
	return p, err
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
		ClipboardWrite: func(text string) {
			if hook := programCopyHook.Load(); hook != nil {
				(*hook)(text)
			}
			go copyToSystemClipboard(text)
		},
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
func startStreamPane(name string, stream io.ReadWriteCloser, cols, rows int, dirty *dirtyFlag) (*embedded, error) {
	var e *embedded
	e, stop, err := newEmbedded(name, cols, rows, dirty, func(data []byte) { _ = e.writeInput(data) })
	if err != nil {
		stream.Close()
		return nil, err
	}
	e.stream = stream
	readerDone := make(chan struct{})
	// Writes to a stalled link block, so the interface only queues frames; this
	// goroutine ends when the stream is closed, which fails its write.
	e.out = make(chan []byte, 1024)
	go func() {
		for {
			select {
			case frame := <-e.out:
				if writeAll(stream, frame) != nil {
					return
				}
			case <-readerDone:
				return
			}
		}
	}()
	go func() {
		defer stop()
		defer close(readerDone)
		reader := bufio.NewReaderSize(stream, 64<<10)
		for {
			typ, payload, err := readFrame(reader)
			if err != nil {
				e.done.Store(true)
				dirty.Store(true)
				return
			}
			if typ == frameSnapshot || typ == frameOutput {
				e.terminalMu.Lock()
				e.em.Write(payload)
				e.terminalMu.Unlock()
				dirty.Store(true)
			}
		}
	}()
	return e, nil
}

// writeInput sends bytes to the session as if typed.
func (e *embedded) writeInput(data []byte) error {
	return e.queueFrame(frameInput, data)
}

// queueFrame hands a frame to the writer goroutine without ever waiting on the
// link. A full queue means the link is stalled: the frame is refused.
func (e *embedded) queueFrame(typ frameType, payload []byte) error {
	hdr := encodeFrameHeader(typ, len(payload))
	frame := make([]byte, len(hdr)+len(payload))
	copy(frame, hdr[:])
	copy(frame[len(hdr):], payload)
	select {
	case e.out <- frame:
		return nil
	default:
		return errors.New("connection is not accepting input")
	}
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
	e.stream.Close()
	e.terminalMu.Lock()
	e.em.Close()
	e.terminalMu.Unlock()
}

func restoreDialogBody(entries []manifestEntry) []string {
	body := []string{fmt.Sprintf("%d previous session(s) ended without being stopped:", len(entries))}
	const shown = 6
	for i, e := range entries {
		if i == shown {
			body = append(body, fmt.Sprintf("  … and %d more", len(entries)-shown))
			break
		}
		body = append(body, "  "+e.Name)
	}
	return append(body, "Reopen them and resume their agents?")
}

func quitAllBody(sessions []sessionInfo, remote bool) []string {
	where := ""
	if remote {
		where = " on the remote host"
	}
	body := []string{fmt.Sprintf("Stop %d session(s)%s and quit?", len(sessions), where)}
	for i, s := range sessions {
		if i == 4 && len(sessions) > 5 {
			body = append(body, fmt.Sprintf("… and %d more", len(sessions)-4))
			break
		}
		body = append(body, "  "+s.Name)
	}
	return append(body, "Their running programs will be terminated.")
}
