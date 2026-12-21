package app

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// programCopyHook, when set, receives what a program copies with OSC 52
// instead of the clipboard commands. The window uses it to write the
// clipboard through its own toolkit, which is what a mouse-selection copy
// does and is known to work on every system.
var programCopyHook atomic.Pointer[func(text string)]

// programCopy hands what a program copied to the window, or else to the
// clipboard commands.
func programCopy(text string) {
	if hook := programCopyHook.Load(); hook != nil {
		(*hook)(text)
		return
	}
	systemClipboard.write(text)
}

// clipboardWriter runs the clipboard commands one copy at a time, and of the
// copies made meanwhile only the last: a program that copies in a burst
// starts no burst of commands, and an older copy never lands last.
type clipboardWriter struct {
	mu      sync.Mutex
	next    *string
	running bool
	copy    func(string) bool
}

var systemClipboard = clipboardWriter{copy: copyToSystemClipboard}

func (c *clipboardWriter) write(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next = &text
	if !c.running {
		c.running = true
		go c.run()
	}
}

// wait returns once every copy asked for is made.
func (c *clipboardWriter) wait() {
	for {
		c.mu.Lock()
		running := c.running
		c.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (c *clipboardWriter) run() {
	for {
		c.mu.Lock()
		text := c.next
		c.next = nil
		if text == nil {
			c.running = false
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		c.copy(*text)
	}
}

type clipboardCommand struct {
	name string
	args []string
}

var systemClipboardCommands = []clipboardCommand{
	{name: "wl-copy"},
	{name: "xclip", args: []string{"-selection", "clipboard"}},
	{name: "xsel", args: []string{"--clipboard", "--input"}},
	{name: "pbcopy"},
	{name: "clip.exe"},
}

// copyToSystemClipboard targets the machine running the LAM UI, including
// when the selected terminal session is remote.
func copyToSystemClipboard(text string) bool {
	for _, candidate := range systemClipboardCommands {
		path, err := exec.LookPath(candidate.name)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		command := exec.CommandContext(ctx, path, candidate.args...)
		command.Stdin = strings.NewReader(text)
		command.Stdout = io.Discard
		command.Stderr = io.Discard
		// wl-copy and xclip leave a child serving the selection that keeps the
		// output pipes open; without this Run would wait for it indefinitely.
		command.WaitDelay = 200 * time.Millisecond
		err = command.Run()
		cancel()
		if err == nil {
			return true
		}
	}
	return false
}

// waylandClipboard is whether the clipboard is read with wl-paste and
// written with wl-copy. On Wayland the toolkit stops pasting for good after
// one paste found no text (an image, an empty clipboard); and its copies
// are dropped unless they follow a key or a click in the window, and last
// only while the window answers.
func waylandClipboard() bool {
	if runtime.GOOS != "linux" || os.Getenv("WAYLAND_DISPLAY") == "" {
		return false
	}
	_, errPaste := exec.LookPath("wl-paste")
	_, errCopy := exec.LookPath("wl-copy")
	return errPaste == nil && errCopy == nil
}

// readWaylandClipboard is the clipboard's text; nothing when it holds none.
var readWaylandClipboard = func() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "wl-paste", "--no-newline", "--type", "text")
	command.Stderr = io.Discard
	return command.Output()
}
