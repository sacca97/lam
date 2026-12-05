package app

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

// A pane: the window's view of one session, attached through its socket
// (this machine) or a channel of the remote connection (a host), with the
// terminal emulator that keeps its screen.

// paneRestartHold is how long a pane that ended is kept before attaching again.
const paneRestartHold = 3 * time.Second

type embedded struct {
	endedAt        time.Time // when its stream ended, seen by the interface
	name           string
	identity       string
	shell          bool
	cmd            *exec.Cmd          // local sessions: the process attached to the session
	ptmx           *os.File           // local sessions: its terminal
	stream         io.ReadWriteCloser // remote sessions: the channel on the remote connection
	out            chan []byte        // remote sessions: frames for the writer goroutine
	send           func([]byte)       // how the interface's own reports (mouse) reach the session
	em             *termEmu
	terminalMu     sync.RWMutex
	scrollback     int
	mouseModes     mouseModeTracker
	bracketedPaste atomic.Bool
	cwdMu          sync.RWMutex
	cwd            string
	done           atomic.Bool
	linkGen        int // which remote connection this pane attached over
	started        time.Time
	quit           chan struct{} // local sessions: ends the input writer
	quitOnce       sync.Once
	restartHeld    bool // the session list was already refreshed for this ended pane
}

// currentLinkStatus is the state of the remote connection; a local backend is
// always up.
func currentLinkStatus() linkStatus {
	if m, ok := backend().(linkMonitor); ok {
		return m.LinkStatus()
	}
	return linkStatus{Up: true}
}

type sessionListResult struct {
	sessions []sessionInfo
	err      error
}

func startEmbedded(name string, cols, rows int, dirty *dirtyFlag) (*embedded, error) {
	// Remote sessions are attached over the connection the interface already has.
	b, short, err := routeBackend(name)
	if err != nil {
		return nil, err
	}
	if attacher, ok := b.(streamAttacher); ok {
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
	attacher, ok := b.(processAttacher)
	if !ok {
		return nil, fmt.Errorf("the %s backend cannot attach sessions", b.Name())
	}
	cmd := attacher.AttachCmd(short)
	cmd.Env = append(envWithout("TMUX", "TERM"), "TERM=xterm-256color")
	return startEmbeddedCommand(name, cmd, false, "", cols, rows, dirty)
}

// newEmbedded builds a pane and its emulator. What the terminal sends back
// (mouse reports) is queued and written by its own goroutine through e.send:
// the emulator calls this while parsing, and a program that is not reading its
// input must not be able to stall it. The caller sets e.send and then starts
// feeding the emulator; stop ends the sending goroutine.
func newEmbedded(name string, shell bool, cwd string, cols, rows int, dirty *dirtyFlag) (e *embedded, stop func(), err error) {
	e = &embedded{name: name, shell: shell, cwd: cwd, started: time.Now()}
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

// startEmbeddedCommand attaches a pane to a local session by running a command
// on a terminal.
func startEmbeddedCommand(name string, cmd *exec.Cmd, shell bool, cwd string, cols, rows int, dirty *dirtyFlag) (*embedded, error) {
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
	if err != nil {
		return nil, err
	}
	e, stop, err := newEmbedded(name, shell, cwd, cols, rows, dirty)
	if err != nil {
		ptmx.Close()
		_ = cmd.Process.Kill()
		go cmd.Wait()
		return nil, err
	}
	e.cmd, e.ptmx = cmd, ptmx
	e.send = func(data []byte) { ptmx.Write(data) }
	e.out = make(chan []byte, 4096)
	e.quit = make(chan struct{})
	go func() {
		for {
			select {
			case data := <-e.out:
				if writePTY(ptmx, data) != nil {
					return
				}
			case <-e.quit:
				return
			}
		}
	}()
	go func() {
		defer stop()
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				e.terminalMu.Lock()
				e.em.Write(buf[:n])
				e.terminalMu.Unlock()
				dirty.Store(true)
			}
			if err != nil {
				e.done.Store(true)
				dirty.Store(true)
				return
			}
		}
	}()
	return e, nil
}

// startStreamPane attaches a pane to a remote session. The stream carries the
// session host's frames: a snapshot of the screen, then its output.
func startStreamPane(name string, stream io.ReadWriteCloser, cols, rows int, dirty *dirtyFlag) (*embedded, error) {
	e, stop, err := newEmbedded(name, false, "", cols, rows, dirty)
	if err != nil {
		stream.Close()
		return nil, err
	}
	e.stream = stream
	readerDone := make(chan struct{})
	e.send = func(data []byte) { _ = e.writeInput(data) }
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
	if e.stream != nil {
		return e.queueFrame(frameInput, data)
	}
	if e.out == nil {
		return writePTY(e.ptmx, data)
	}
	// A program that is not reading, or a big paste, must not stall the interface.
	for len(data) > 0 {
		n := min(len(data), 4096)
		select {
		case e.out <- append([]byte(nil), data[:n]...):
		default:
			return errors.New("the terminal is not accepting input")
		}
		data = data[n:]
	}
	return nil
}

// queueFrame hands a frame to the writer goroutine without ever waiting on the
// link. A full queue means the link is stalled: the frame is refused.
func (e *embedded) queueFrame(typ byte, payload []byte) error {
	frame := make([]byte, 5+len(payload))
	frame[0] = typ
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(payload)))
	copy(frame[5:], payload)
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
	if e.stream != nil {
		_ = e.queueFrame(frameResize, resizePayload(cols, rows))
		return
	}
	pty.Setsize(e.ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

func (e *embedded) sendMouse(mouse uv.MouseEvent) {
	e.terminalMu.Lock()
	defer e.terminalMu.Unlock()
	e.em.SendMouse(mouse)
}

func (e *embedded) close() {
	if e.stream != nil {
		e.stream.Close()
		e.terminalMu.Lock()
		e.em.Close()
		e.terminalMu.Unlock()
		return
	}
	if e.quit != nil {
		e.quitOnce.Do(func() { close(e.quit) })
	}
	e.ptmx.Close()
	e.terminalMu.Lock()
	e.em.Close()
	e.terminalMu.Unlock()
	if e.cmd.Process != nil {
		if e.shell && e.cmd.Process.Pid > 0 {
			_ = syscall.Kill(-e.cmd.Process.Pid, syscall.SIGKILL)
		} else {
			_ = e.cmd.Process.Kill()
		}
		go e.cmd.Wait()
	}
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
