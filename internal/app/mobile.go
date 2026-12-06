package app

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

// This file is the exported surface the mobile client (package lammobile) is
// built on: a connection to a remote lam, its session list, and attached
// sessions that deliver raw terminal output and take raw input.

// MobileSession is one session of the remote host.
type MobileSession struct {
	Name     string
	CWD      string
	Command  string
	Activity string // "active" while the session is producing output
	Unread   bool
	Clients  int
}

// MobileLink is a connection to a remote lam's server.
type MobileLink struct {
	c   *lamClient
	ssh *sshConn
}

// MobileConnectSSH dials host with the built-in SSH client, runs `lam
// remote` there to find its server, and talks to the server over the
// connection.
func MobileConnectSSH(host string, opts SSHOptions) (*MobileLink, error) {
	conn, err := dialSSH(host, opts)
	if err != nil {
		return nil, err
	}
	out, err := conn.run(remoteToolCommand("remote"))
	socket := ""
	if err == nil {
		socket, err = parseRemoteLine(out)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	dial := func(time.Duration) (net.Conn, error) { return conn.client.Dial("unix", socket) }
	return &MobileLink{c: &lamClient{host: host, dial: dial}, ssh: conn}, nil
}

// Sessions lists the host's sessions.
func (l *MobileLink) Sessions() ([]MobileSession, error) {
	list, err := l.c.List()
	if err != nil {
		return nil, err
	}
	out := make([]MobileSession, 0, len(list))
	for _, s := range list {
		out = append(out, MobileSession{Name: s.Name, CWD: s.CWD, Command: s.Command, Activity: s.Activity, Unread: s.Unread, Clients: s.Clients})
	}
	return out, nil
}

// Launchers lists the agents installed on the host, in the usual order. A plain
// terminal is always possible and is not listed.
func (l *MobileLink) Launchers() ([]string, error) {
	got, err := l.c.Launchers()
	if err != nil {
		return nil, err
	}
	return orderedSupportedLaunchers(got), nil
}

// Home is the host's home directory, where a new session starts by default.
func (l *MobileLink) Home() (string, error) { return l.c.Home() }

// CompleteDir lists the host's directories that continue input, as the
// desktop's Tab completion does.
func (l *MobileLink) CompleteDir(input, base string) ([]string, error) {
	return l.c.CompleteDir(input, base)
}

// CreateSession starts a session on the host in dir (empty means home) and
// returns its name, made like the desktop's: tool and folder, such as
// claude-api. launcher "terminal" starts a shell.
func (l *MobileLink) CreateSession(launcher, dir string) (string, error) {
	home, err := l.c.Home()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(dir) == "" {
		dir = home
	}
	cwd, err := l.c.ResolveDir(strings.TrimSpace(dir), home)
	if err != nil {
		return "", err
	}
	command := fallbackShellCommand
	if launcher != "terminal" {
		if !slices.Contains(supportedLaunchers, launcher) {
			return "", fmt.Errorf("unknown agent %q", launcher)
		}
		command = launcherCmd(launcher, "")
	}
	existing, err := l.c.List()
	if err != nil {
		return "", err
	}
	name := launcherSessionName(launcher, existing)
	if err := l.c.Create(name, cwd, command); err != nil {
		return "", err
	}
	return name, nil
}

// Done is closed when the connection is lost.
func (l *MobileLink) Done() <-chan struct{} { return l.ssh.done }

// Close ends the connection.
func (l *MobileLink) Close() { l.ssh.Close() }

// MobileAttach is a session attached over a link.
type MobileAttach struct {
	stream io.ReadWriteCloser
	reader *bufio.Reader
	wmu    sync.Mutex
}

// Attach attaches to a session at the given terminal size. The first output is
// a redraw of the current screen.
func (l *MobileLink) Attach(name string, cols, rows int) (*MobileAttach, error) {
	stream, err := l.c.Attach(name, cols, rows, true)
	if err != nil {
		return nil, err
	}
	return &MobileAttach{stream: stream, reader: bufio.NewReaderSize(stream, 64<<10)}, nil
}

// ReadOutput blocks until the session has terminal output and returns it. It
// returns an error when the session or the connection ends.
func (a *MobileAttach) ReadOutput() ([]byte, error) {
	for {
		typ, payload, err := readFrame(a.reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("session closed")
			}
			return nil, err
		}
		if typ == frameSnapshot || typ == frameOutput {
			return payload, nil
		}
	}
}

func (a *MobileAttach) send(typ frameType, payload []byte) error {
	a.wmu.Lock()
	defer a.wmu.Unlock()
	return writeFrame(a.stream, typ, payload)
}

// WriteInput sends bytes to the session as if typed.
func (a *MobileAttach) WriteInput(data []byte) error {
	for len(data) > 0 {
		n := min(len(data), 4096)
		if err := a.send(frameInput, data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

// Resize tells the session the terminal size.
func (a *MobileAttach) Resize(cols, rows int) error {
	if cols < 1 || rows < 1 || cols > 0xffff || rows > 0xffff {
		return fmt.Errorf("invalid size %dx%d", cols, rows)
	}
	return a.send(frameResize, resizePayload(cols, rows))
}

// Close detaches.
func (a *MobileAttach) Close() { _ = a.stream.Close() }
