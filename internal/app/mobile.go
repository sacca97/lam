package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"time"
)

// This file is the exported surface the mobile client (package lammobile) is
// built on: a connection to a remote lam, its session list, and attached
// sessions that deliver raw terminal output and take raw input.

// MobileSession is one session of the remote host.
type MobileSession struct {
	Name     string
	Label    string // what the window calls it (folder-agent): see labelSessions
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
	dial := func(timeout time.Duration) (net.Conn, error) {
		ctx := context.Background()
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		return conn.client.DialContext(ctx, "unix", socket)
	}
	return &MobileLink{c: &lamClient{host: host, dial: dial}, ssh: conn}, nil
}

// Sessions lists the host's sessions.
func (l *MobileLink) Sessions() ([]MobileSession, error) {
	list, err := l.c.List()
	if err != nil {
		return nil, err
	}
	labelSessions(list)
	slices.SortStableFunc(list, sessionsByName)
	out := make([]MobileSession, 0, len(list))
	for _, s := range list {
		out = append(out, MobileSession{Name: s.Name, Label: displayName(s), CWD: s.CWD, Command: s.Command, Activity: s.Activity.String(), Unread: s.Unread, Clients: s.Clients})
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
	if launcher != launcherTerminal {
		if !slices.Contains(supportedLaunchers, launcher) {
			return "", fmt.Errorf("unknown agent %q", launcher)
		}
		command = launcherCmd(launcher)
	}
	existing, err := l.c.List()
	if err != nil {
		return "", err
	}
	for range 64 {
		name := launcherSessionName(launcher, existing)
		err := l.c.Create(name, cwd, command)
		if err == nil {
			return name, nil
		}
		if !strings.Contains(err.Error(), "already exists") {
			return "", err
		}
		existing = append(existing, sessionInfo{Name: name})
	}
	return "", fmt.Errorf("no free session name")
}

// Done is closed when the connection is lost.
func (l *MobileLink) Done() <-chan struct{} { return l.ssh.done }

// Close ends the connection.
func (l *MobileLink) Close() { l.ssh.Close() }

// MobileAttach is a session attached over a link.
type MobileAttach struct {
	stream *attachment
}

// Attach attaches to a session at the given terminal size. The first output is
// a redraw of the current screen.
func (l *MobileLink) Attach(name string, cols, rows int) (*MobileAttach, error) {
	stream, err := l.c.attachStream(name, cols, rows)
	if err != nil {
		return nil, err
	}
	return &MobileAttach{stream: stream}, nil
}

// ErrMobileInputRejected is a warning from the host. The attachment stays open.
var ErrMobileInputRejected = errInputRejected

// ReadOutput blocks until the session has terminal output, a warning, or
// the connection ends.
func (a *MobileAttach) ReadOutput() ([]byte, error) {
	for {
		typ, payload, err := a.stream.readFrame()
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, errNoSession) {
				err = errors.New("session closed")
			}
			return nil, err
		}
		if typ == frameSnapshot || typ == frameOutput {
			return payload, nil
		}
		if typ == frameInputRejected {
			return nil, ErrMobileInputRejected
		}
	}
}

// WriteInput sends bytes to the session as if typed.
func (a *MobileAttach) WriteInput(data []byte) error {
	return a.stream.writeInput(data)
}

// Resize tells the session the terminal size.
func (a *MobileAttach) Resize(cols, rows int) error {
	if cols < 1 || rows < 1 || cols > 0xffff || rows > 0xffff {
		return fmt.Errorf("invalid size %dx%d", cols, rows)
	}
	return a.stream.writeFrame(frameResize, resizePayload(cols, rows))
}

// Close detaches.
func (a *MobileAttach) Close() { a.stream.close() }
