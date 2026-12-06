package app

// A lam client asks one lam server for everything on its socket, a
// connection per request (native.go). This machine's server listens at
// serverSocket(); a remote host's is reached at a socket ssh forwards to
// this machine (remote.go), or over the phone's own ssh connection
// (mobile.go). Local and remote sessions are reached the same way.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

type sessionInfo struct {
	Name     string
	Identity string
	PanePID  string
	Command  string
	CWD      string
	Unread   bool
	Activity string    `json:"activity,omitempty"`
	Agent    string    `json:"agent,omitempty"` // the agent whose state is read from its screen
	Shell    bool      `json:"shell,omitempty"`
	Created  time.Time `json:"created,omitempty"`
	Clients  int       `json:"clients,omitempty"`
	Title    string    `json:"title,omitempty"`    // what the program says it is doing (its terminal title)
	Notice   string    `json:"notice,omitempty"`   // the last desktop notification it sent
	NoticeAt time.Time `json:"noticeAt,omitempty"` // when
	Host     string    `json:"-"`                  // the remote machine it runs on; empty for this one
	HostPID  int       `json:"hostPid,omitempty"`  // the process hosting it, on its machine
	Named    bool      `json:"named,omitempty"`    // someone gave it its name: it keeps it
	Label    string    `json:"-"`                  // what it is called on screen (see labelSessions)
}

// sessionRef names a session: the machine it runs on ("" for this one) and
// its name there.
type sessionRef struct {
	Host string `json:"host,omitempty"`
	Name string `json:"name,omitempty"`
}

func (s sessionInfo) ref() sessionRef { return sessionRef{Host: s.Host, Name: s.Name} }

func refLess(a, b sessionRef) bool { return a.Host < b.Host || a.Host == b.Host && a.Name < b.Name }

// lamClient talks to one lam server.
type lamClient struct {
	host string // the machine it runs on; "" for this one
	dial func(timeout time.Duration) (net.Conn, error)
}

// localClient is this machine's server.
var localClient = &lamClient{dial: func(timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", serverSocket(), timeout)
}}

func (c *lamClient) local() bool { return c.host == "" }

func (c *lamClient) askOnce(req request, payload []byte, timeout time.Duration) ([]byte, error) {
	conn, err := c.dial(timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(max(timeout, 10*time.Second)))
	if err := writeFrame(conn, req, payload); err != nil {
		return nil, err
	}
	return readAnswer(conn)
}

// ask sends one request and returns the answer. This machine's server
// hanging up without one is older than this lam and does not know the
// request: it is taken over, and asked again.
func (c *lamClient) ask(req request, payload []byte, timeout time.Duration) ([]byte, error) {
	resp, err := c.askOnce(req, payload, timeout)
	if c.local() && errors.Is(err, io.EOF) && req != reqHello {
		upgradeServerIfOlder()
		resp, err = c.askOnce(req, payload, timeout)
	}
	return resp, err
}

// askAbout sends a request about the named session. With no server running
// here there is no such session.
func (c *lamClient) askAbout(req request, name string, payload []byte, timeout time.Duration) ([]byte, error) {
	resp, err := c.ask(req, payload, timeout)
	if c.local() && noServer(err) || errors.Is(err, errNoSession) {
		return nil, noSession(name)
	}
	return resp, err
}

func (c *lamClient) hello(timeout time.Duration) (serverHello, error) {
	var hello serverHello
	resp, err := c.ask(reqHello, nil, timeout)
	if err == nil {
		err = json.Unmarshal(resp, &hello)
	}
	return hello, err
}

// List returns the live sessions, as the server knows them, in the order
// they are shown.
func (c *lamClient) List() ([]sessionInfo, error) {
	resp, err := c.ask(reqList, nil, time.Second)
	if c.local() && noServer(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sessions []sessionInfo
	if err := json.Unmarshal(resp, &sessions); err != nil {
		return nil, err
	}
	if !c.local() {
		sessions = cleanRemoteSessions(sessions)
	}
	for i := range sessions {
		sessions[i].Host = c.host
	}
	sort.Slice(sessions, func(i, j int) bool { return sessionLess(sessions[i], sessions[j]) })
	return sessions, nil
}

// cleanRemoteSessions drops sessions whose name carries control characters and
// strips them from the rest of what a host reports, as it is drawn as text in a
// terminal: an escape sequence in a name or a folder must not reach it.
func cleanRemoteSessions(list []sessionInfo) []sessionInfo {
	isCtl := unicode.IsControl
	out := list[:0]
	for _, s := range list {
		if strings.IndexFunc(s.Name, isCtl) >= 0 {
			continue
		}
		s.CWD = strings.Map(func(r rune) rune {
			if isCtl(r) {
				return -1
			}
			return r
		}, s.CWD)
		s.Title, s.Notice, s.Command = cleanSignalText(s.Title), cleanSignalText(s.Notice), cleanSignalText(s.Command)
		out = append(out, s)
	}
	return out
}

// Create starts a detached session running the shell command in cwd. Here
// the server is started if none runs, and the session gets this lam's
// environment; a host's server starts it with its own, in its home folder
// when cwd is empty.
func (c *lamClient) Create(name, cwd, command string) error {
	if err := validSessionName(name); err != nil {
		return err
	}
	if !c.local() {
		req, _ := json.Marshal(createRequest{Name: name, CWD: cwd, Command: command})
		_, err := c.ask(reqCreate, req, 5*time.Second)
		return err
	}
	if cwd == "" {
		cwd, _ = startDirectory() // the server's own folder is not this lam's
	}
	return serverCreate(name, cwd, command)
}

func (c *lamClient) Kill(name string) error {
	logEvent("stop requested for %s by %s", name, callerNames(1, 5))
	_, err := c.askAbout(reqKill, name, []byte(name), 5*time.Second)
	return err
}

func (c *lamClient) Rename(name, newName string) error {
	if err := validSessionName(name); err != nil {
		return err
	}
	if err := validSessionName(newName); err != nil {
		return err
	}
	req, _ := json.Marshal(renameRequest{Name: name, NewName: newName})
	_, err := c.askAbout(reqRename, name, req, 5*time.Second)
	return err
}

// History returns the session's scrollback and screen as plain text.
func (c *lamClient) History(name string) (string, error) {
	resp, err := c.askAbout(reqHistory, name, []byte(name), 5*time.Second)
	return string(resp), err
}

// Send types text into the session followed by Enter.
func (c *lamClient) Send(name, text string) error {
	req, _ := json.Marshal(sendRequest{Name: name, Text: text + "\r"})
	_, err := c.askAbout(reqSend, name, req, 5*time.Second)
	return err
}

// Status reports whether the session's shell has live work, how many
// clients are attached (so one window does not remove an idle shell another
// terminal uses) and its working directory now.
func (c *lamClient) Status(name string) (sessionStatus, error) {
	var st sessionStatus
	resp, err := c.askAbout(reqStatus, name, []byte(name), time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &st)
	}
	return st, err
}

// ClearUnread takes the session's unread mark away.
func (c *lamClient) ClearUnread(name string) error {
	_, err := c.askAbout(reqClearUnread, name, []byte(name), 5*time.Second)
	return err
}

// Attach connects to a session: the connection then carries its stream.
// With history the first frame holds the scrollback too, so a pane shows
// the session's history however long it was away.
func (c *lamClient) Attach(name string, cols, rows int, history bool) (net.Conn, error) {
	conn, err := c.dial(5 * time.Second)
	if err != nil {
		if c.local() {
			return nil, noSession(name)
		}
		return nil, err
	}
	req, _ := json.Marshal(attachRequest{Name: name, Cols: max(1, cols), Rows: max(1, rows), History: history})
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err = writeFrame(conn, reqAttach, req); err == nil {
		_, err = readAnswer(conn)
	}
	if err != nil {
		conn.Close()
		if errors.Is(err, errNoSession) {
			err = noSession(name)
		}
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// watch has the server say when its sessions change: event gets the
// server's process ID after each change, the first time as soon as the
// watch is set up. It returns why the watch ended, or nil once until is
// closed.
func (c *lamClient) watch(until <-chan struct{}, event func(pid int)) error {
	hello, err := c.hello(time.Second)
	if err != nil {
		return err
	}
	conn, err := c.dial(time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := writeFrame(conn, reqWatch, nil); err != nil {
		return err
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() { // a finished watch closes the connection to end the read
		select {
		case <-until:
			conn.Close()
		case <-stop:
		}
	}()
	for {
		typ, _, err := readRawFrame(conn)
		select {
		case <-until:
			return nil
		default:
		}
		if err != nil {
			return fmt.Errorf("lost the lam server: %w", err)
		}
		if answer(typ) != answerEvent {
			return fmt.Errorf("unexpected frame %d from the lam server", typ)
		}
		event(hello.PID)
	}
}

// Home is the home folder of the server's machine.
func (c *lamClient) Home() (string, error) {
	hello, err := c.hello(5 * time.Second)
	return hello.Home, err
}

// ResolveDir is the folder input names on the server's machine, relative to
// base.
func (c *lamClient) ResolveDir(input, base string) (string, error) {
	req, _ := json.Marshal(dirRequest{Input: input, Base: base})
	resp, err := c.ask(reqResolveDir, req, 5*time.Second)
	return string(resp), err
}

// CompleteDir lists the folders that continue input there.
func (c *lamClient) CompleteDir(input, base string) ([]string, error) {
	req, _ := json.Marshal(dirRequest{Input: input, Base: base})
	var dirs []string
	resp, err := c.ask(reqCompleteDir, req, 5*time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &dirs)
	}
	return dirs, err
}

// Launchers lists the agents installed there.
func (c *lamClient) Launchers() ([]string, error) {
	var launchers []string
	resp, err := c.ask(reqLaunchers, nil, 10*time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &launchers)
	}
	return launchers, err
}

// Restorable lists the sessions that ended with a reboot or crash. This
// machine's are read here: after a reboot no server runs yet.
func (c *lamClient) Restorable() ([]manifestEntry, error) {
	if c.local() {
		return restorableSessions(), nil
	}
	var entries []manifestEntry
	resp, err := c.ask(reqRestorable, nil, 5*time.Second)
	if err == nil {
		err = json.Unmarshal(resp, &entries)
	}
	return entries, err
}

// Restore reopens the restorable sessions called names, resuming their
// agents. The commands come from the machine's own list, never from here.
func (c *lamClient) Restore(names []string) (restored int, failures []string, err error) {
	if c.local() {
		restored, failures = restoreNamed(names)
		return restored, failures, nil
	}
	req, _ := json.Marshal(names)
	var res restoreResult
	resp, err := c.ask(reqRestore, req, 2*time.Minute)
	if err == nil {
		err = json.Unmarshal(resp, &res)
	}
	return res.Restored, res.Failures, err
}

// DiscardRestorable stops offering to restore the sessions called names.
func (c *lamClient) DiscardRestorable(names []string) error {
	if c.local() {
		manifestForget(names...)
		return nil
	}
	req, _ := json.Marshal(names)
	_, err := c.ask(reqDiscardRestorable, req, 5*time.Second)
	return err
}

// killIdentity verifies the session selected when a confirmation began
// still exists before stopping it. A row that moved or was replaced during a
// list refresh can never redirect the confirmation to another target.
func (c *lamClient) killIdentity(target sessionInfo) error {
	sessions, err := c.List()
	if err != nil {
		return err
	}
	want := sessionIdentity(target)
	for _, s := range sessions {
		if sessionIdentity(s) == want {
			return c.Kill(s.Name)
		}
	}
	return fmt.Errorf("session %q is no longer active", target.Name)
}

// listSessionsWithError lists this machine's sessions.
func listSessionsWithError() ([]sessionInfo, error) { return localClient.List() }

// newSession starts a session on this machine.
func newSession(name, cwd, command string) error { return localClient.Create(name, cwd, command) }

func lastSelectedSession() string {
	data, err := os.ReadFile(selectedSessionPath())
	if err != nil {
		return ""
	}
	name := strings.TrimSuffix(string(data), "\n")
	return strings.TrimSuffix(name, "\r")
}

func rememberSelectedSession(name string) {
	if name == "" {
		return
	}
	dir := stateDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	_ = writeFileAtomic(selectedSessionPath(), []byte(name+"\n"), 0o600)
}

// selectedWriter writes the selected session aside from the interface, which
// must not wait for the disk on every click: the latest name wins.
var selectedWriter struct {
	sync.Mutex
	next    string
	running bool
}

func rememberSelectedSessionAsync(name string) {
	selectedWriter.Lock()
	selectedWriter.next = name
	if selectedWriter.running {
		selectedWriter.Unlock()
		return
	}
	selectedWriter.running = true
	selectedWriter.Unlock()
	go func() {
		for {
			selectedWriter.Lock()
			n := selectedWriter.next
			selectedWriter.next = ""
			if n == "" {
				selectedWriter.running = false
				selectedWriter.Unlock()
				return
			}
			selectedWriter.Unlock()
			rememberSelectedSession(n)
		}
	}()
}

func selectedSessionPath() string { return filepath.Join(stateDir(), "last-session") }

// envFilter returns env minus the given variable names.
func envFilter(env []string, names ...string) []string {
	var out []string
	for _, kv := range env {
		skip := false
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				skip = true
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

// commandName extracts the program name from a session command line,
// looking through the `sh -c '<command>'` wrapper LAM adds.
func commandName(cmdline string) string {
	cmdline = strings.TrimSpace(cmdline)
	if rest, ok := strings.CutPrefix(cmdline, "sh -c "); ok {
		cmdline = strings.Trim(strings.TrimSpace(rest), `'"`)
	}
	fields := strings.Fields(cmdline)
	if len(fields) == 0 {
		return ""
	}
	return filepath.Base(fields[0])
}
