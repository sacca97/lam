package app

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

// programCopyHook, when set, also receives what a program copies with OSC 52.
// The window uses it to write the clipboard through its own toolkit, which is
// what a mouse-selection copy does and is known to work on every system.
var programCopyHook atomic.Pointer[func(text string)]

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
