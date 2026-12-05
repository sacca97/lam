//go:build !darwin

package app

import (
	"os"
	"os/exec"
	"syscall"
)

// spawnDetached starts path with args (args[0] included) in a session of its
// own, with /dev/null for its standard streams.
func spawnDetached(path string, args []string) (*os.Process, error) {
	cmd := exec.Command(path, args[1:]...)
	cmd.Args = args
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd.Process, nil
}

// serverBinary is the executable that runs the server and session hosts.
func serverBinary() (string, error) { return selfBinary() }
