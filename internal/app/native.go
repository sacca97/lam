package app

// Native session backend. Every session is owned by a small host process
// (host.go) that runs the command on a pty and listens on a unix socket. LAM
// talks to the host with the length-prefixed frame protocol below, so sessions
// keep running after the UI exits and can be reattached later (`lam attach`).

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/term"
)

// Frame types. A frame is: 1 byte type, 4 byte big-endian payload length, payload.
const (
	frameInput        byte = 1  // client -> host: raw bytes written to the pty
	frameOutput       byte = 2  // host -> client: raw pty output, streamed to attached clients
	frameResize       byte = 3  // client -> host: uint16 cols, uint16 rows (big endian)
	frameSnapshot     byte = 4  // host -> client: redraw of the current screen, first frame on attach
	frameKill         byte = 5  // client -> host: terminate the session
	frameHistory      byte = 6  // client -> host: request scrollback as plain text
	frameHistoryResp  byte = 7  // host -> client: plain-text scrollback followed by the screen
	framePing         byte = 8  // liveness check, answered with a ping frame
	frameActivity     byte = 9  // client -> host: request recent output time
	frameActivityResp byte = 10 // host -> client: JSON sessionActivity
	frameRename       byte = 11 // client -> host: replace the session name
	frameRenameResp   byte = 12 // host -> client: empty on success, error text on failure
	// client -> host: attach as with frameResize, but the first frame holds
	// the scrollback too, for a client whose emulator starts empty. Hosts
	// from before it close the connection, and the client attaches again
	// the old way.
	frameAttachHistory byte = 13
)

// maxFramePayload bounds what a peer may make us allocate.
const maxFramePayload = 16 << 20

// detachKeys are the bytes that detach `lam attach` (Ctrl+Space, Ctrl+\).
const detachKeys = "\x00\x1c"

func encodeFrameHeader(typ byte, length int) [5]byte {
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:5], uint32(length))
	return hdr
}

func writeFrame(w io.Writer, typ byte, payload []byte) error {
	hdr := encodeFrameHeader(typ, len(payload))
	if len(payload) <= 1024 {
		var buf [5 + 1024]byte
		copy(buf[:5], hdr[:])
		copy(buf[5:], payload)
		return writeAll(w, buf[:5+len(payload)])
	}
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	return writeAll(w, payload)
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > maxFramePayload {
		return 0, nil, fmt.Errorf("frame too large: %d bytes", n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

func resizePayload(cols, rows int) []byte {
	p := make([]byte, 4)
	binary.BigEndian.PutUint16(p[0:2], uint16(cols))
	binary.BigEndian.PutUint16(p[2:4], uint16(rows))
	return p
}

// parseResize decodes a Resize payload; zero sizes are rejected.
func parseResize(p []byte) (cols, rows int, ok bool) {
	if len(p) != 4 {
		return 0, 0, false
	}
	cols = int(binary.BigEndian.Uint16(p[0:2]))
	rows = int(binary.BigEndian.Uint16(p[2:4]))
	return cols, rows, cols > 0 && rows > 0
}

type sessionActivitySnapshot struct {
	LastOutputAt    time.Time `json:"lastOutputAt,omitempty"`
	AttachedClients int       `json:"attachedClients,omitempty"`
	State           string    `json:"state,omitempty"`    // "active" or "quiet", judged by the host
	Program         string    `json:"program,omitempty"`  // the program in the foreground
	Agent           string    `json:"agent,omitempty"`    // the agent whose state is read from its screen
	Title           string    `json:"title,omitempty"`    // the program's terminal title
	Notice          string    `json:"notice,omitempty"`   // its last desktop notification
	NoticeAt        time.Time `json:"noticeAt,omitempty"` // when it sent it
}

const activeOutputWindow = 20 * time.Second

// socketDir returns the per-user runtime directory for session sockets.
func socketDir() string {
	if d := os.Getenv("LAM_SOCKET_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "lam")
	}
	return fmt.Sprintf("/tmp/lam-%d", os.Getuid())
}

func sessionSocket(name string) string    { return filepath.Join(socketDir(), name+".sock") }
func sessionMetaFile(name string) string  { return filepath.Join(socketDir(), name+".json") }
func claudeStatusPath(name string) string { return fmt.Sprintf("/tmp/claude-status-%s", name) }
func claudeUnreadPath(name string) string { return fmt.Sprintf("/tmp/claude-unread-%s", name) }

// sessionMeta is written by the host once it is listening.
type sessionMeta struct {
	Name    string    `json:"name"`
	PID     int       `json:"pid"`     // session process (sh -c ...), also its process group
	HostPID int       `json:"hostPid"` // the host daemon
	CWD     string    `json:"cwd"`
	Command string    `json:"command"`
	Created time.Time `json:"created"`
	Named   bool      `json:"named,omitempty"` // renamed by someone: shown by this name
}

// validSessionName rejects names that cannot be used as a socket file name.
func validSessionName(name string) error {
	if name == "" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "/\x00\n\t") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return fmt.Errorf("invalid session name %q", name)
	}
	return nil
}

// selfBinary is the lam executable used to start hosts and attach clients.
// LAM_BIN overrides it for development and packaging.
func selfBinary() (string, error) {
	if p := os.Getenv("LAM_BIN"); p != "" {
		return p, nil
	}
	return os.Executable()
}

// connectSession dials a session's host socket.
func connectSession(name string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", sessionSocket(name), timeout)
}

// sockDead reports whether a dial error means nobody is listening on the socket.
func sockDead(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}

// sessionGone is sockDead for a session of this machine, but a refused
// connection only counts when its host process is gone too: a busy host that
// is slow to accept must not lose its socket and metadata.
func sessionGone(name string, err error) bool {
	if !sockDead(err) {
		return false
	}
	if errors.Is(err, syscall.ENOENT) {
		return true
	}
	meta, merr := readSessionMeta(name)
	if merr != nil || meta.HostPID <= 0 {
		return true
	}
	return syscall.Kill(meta.HostPID, 0) == syscall.ESRCH
}

func removeStaleSessionFiles(name string) {
	_ = withSocketDirLock(func() error {
		conn, err := connectSession(name, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil
		}
		if sessionGone(name, err) {
			removeSessionFiles(name)
		}
		return nil
	})
}

func removeSessionFiles(name string) {
	os.Remove(sessionMetaFile(name)) // first: a new session of this name may start once the socket is gone
	os.Remove(sessionSocket(name))
	// What the agent and the daemon left in /tmp for this session: a stale unread
	// marker would also mark a later session of the same name.
	os.Remove(claudeStatusPath(name))
	os.Remove(claudeUnreadPath(name))
}

// nativeBackend runs sessions under per-session host processes.
type nativeBackend struct{}

func (nativeBackend) Name() string { return "native" }

// Create asks the lam server (server.go) for the session, starting the
// server if none runs. The server is detached (setsid), so it outlives lam.
func (nativeBackend) Create(name, cwd, command string) error {
	if err := validSessionName(name); err != nil {
		return err
	}
	if conn, err := connectSession(name, 300*time.Millisecond); err == nil {
		conn.Close()
		return fmt.Errorf("session %q already exists", name)
	}
	if cwd != "" {
		if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
			return fmt.Errorf("directory %q does not exist", cwd)
		}
	}
	if cwd == "" {
		cwd, _ = startDirectory() // the server's own folder is not this lam's
	}
	err := serverCreate(name, cwd, command)
	if !errors.Is(err, errNoServer) {
		return err
	}
	logEvent("no lam server, hosting %s on its own: %v", name, err)
	return createHostProcess(name, cwd, command)
}

// createHostProcess starts a host process of its own for the session, as lam
// did before the server, and waits until it accepts connections.
func createHostProcess(name, cwd, command string) error {
	self, err := serverBinary()
	if err != nil {
		return err
	}
	proc, err := spawnDetached(self, []string{self, "host", name, cwd, command})
	if err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() { proc.Wait(); close(exited) }() // reap the host when it exits; it does not depend on us
	deadline := time.Now().Add(5 * time.Second)
	wait := 2 * time.Millisecond
	for time.Now().Before(deadline) {
		if conn, err := connectSession(name, 200*time.Millisecond); err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-exited:
			return fmt.Errorf("session %q did not start: the host exited", name)
		case <-time.After(wait):
		}
		wait = min(wait*2, 50*time.Millisecond) // a host is up within milliseconds; a slow one is not polled hard
	}
	_ = proc.Kill() // reported as failed, so it must not come up later
	return fmt.Errorf("session %q did not start", name)
}

// OpenAttachStream connects the interface straight to the session's host, as
// a remote attach does over its connection: no `lam attach` process and no
// extra pty in between, so every pane costs one socket instead of a process.
func (nativeBackend) OpenAttachStream(name string, cols, rows int) (io.ReadWriteCloser, error) {
	return attachWithHistory(name, cols, rows, connectSession)
}

// attachWithHistory attaches to a session for an emulator that starts empty:
// the host's first frame is the scrollback and the screen, so a pane shows
// the session's history however long it was away. A host from before that
// closes the connection, and the pane attaches the old way, with the screen.
func attachWithHistory(name string, cols, rows int, dial func(string, time.Duration) (net.Conn, error)) (net.Conn, error) {
	size := resizePayload(max(1, cols), max(1, rows))
	conn, err := dial(name, 2*time.Second)
	if err != nil {
		return nil, err
	}
	if err := writeFrame(conn, frameAttachHistory, size); err == nil {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		typ, payload, err := readFrame(conn)
		_ = conn.SetReadDeadline(time.Time{})
		if err == nil {
			return &prefixedConn{
				Conn:    conn,
				header:  encodeFrameHeader(typ, len(payload)),
				payload: payload,
			}, nil
		}
	}
	conn.Close()
	if conn, err = dial(name, 2*time.Second); err != nil {
		return nil, err
	}
	if err := writeFrame(conn, frameResize, size); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// prefixedConn replays the first frame before reading from the connection.
type prefixedConn struct {
	net.Conn
	header       [5]byte
	headerOffset int
	payload      []byte
}

func (c *prefixedConn) Read(p []byte) (int, error) {
	if c.headerOffset == len(c.header) && len(c.payload) == 0 {
		return c.Conn.Read(p)
	}
	headerBytes := copy(p, c.header[c.headerOffset:])
	c.headerOffset += headerBytes
	payloadBytes := copy(p[headerBytes:], c.payload)
	if payloadBytes == len(c.payload) {
		c.payload = nil
	} else {
		c.payload = c.payload[payloadBytes:]
	}
	return headerBytes + payloadBytes, nil
}

// AttachCmd runs `lam attach <name>`, which needs a terminal on stdio.
func (nativeBackend) AttachCmd(name string) *exec.Cmd {
	self, err := selfBinary()
	if err != nil {
		self = "lam"
	}
	return exec.Command(self, "attach", name)
}

// List returns the live sessions. Metadata whose socket refuses connections
// belongs to a dead host and is removed.
func (nativeBackend) List() ([]sessionInfo, error) {
	entries, err := os.ReadDir(socketDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	// Hosts are asked at the same time: one that is busy or stuck costs its own
	// timeout, not the sum of everyone's.
	var names []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			names = append(names, name)
		}
	}
	probed := make([]*sessionInfo, len(names))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 32) // hundreds of sessions must not open hundreds of sockets at once
	for i, name := range names {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			probed[i] = probeSession(name)
		}()
	}
	wg.Wait()
	var sessions []sessionInfo
	for _, info := range probed {
		if info != nil {
			sessions = append(sessions, *info)
		}
	}
	return sessions, nil
}

// probeSession reads one session's metadata and asks its host how it is doing.
// A nil result means there is no live session of that name.
func probeSession(name string) *sessionInfo {
	data, err := os.ReadFile(sessionMetaFile(name))
	if err != nil {
		return nil
	}
	var meta sessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil
	}
	conn, err := connectSession(name, 300*time.Millisecond)
	if err != nil {
		if sessionGone(name, err) {
			removeStaleSessionFiles(name)
		}
		return nil
	}
	activity := sessionActivitySnapshot{}
	_ = conn.SetDeadline(time.Now().Add(50 * time.Millisecond))
	if err := writeFrame(conn, frameActivity, nil); err == nil {
		if typ, payload, err := readFrame(conn); err == nil && typ == frameActivityResp {
			_ = json.Unmarshal(payload, &activity)
		}
	}
	conn.Close()
	agent := paneAgent(activity.Program, meta.Command)
	command := commandName(meta.Command)
	if activity.Program != "" {
		command = activity.Program
	}
	activityState := activity.State
	if activityState == "" && !activity.LastOutputAt.IsZero() {
		// A host started before it judged activity itself.
		activityState = classifyActivity(activitySignals{
			Now:          time.Now(),
			LastOutputAt: activity.LastOutputAt,
			RecentBytes:  activityOutputBytes,
			AgentStatus:  agentStatus(name, agent, meta.Created),
		})
	}
	shell := agent == "" // a terminal with no agent in front
	title := activity.Title
	if isShellProgram(activity.Program) || activity.Program == "" && isFallbackShellCommand(meta.Command) {
		title = "" // a shell's title is its prompt's user@host:dir
	}
	return &sessionInfo{
		Title:    title,
		Notice:   activity.Notice,
		NoticeAt: activity.NoticeAt,
		Name:     name,
		Identity: fmt.Sprintf("%s\x00%d\x00%d", name, meta.PID, meta.Created.UnixNano()), // not the host's: a new server takes sessions over
		PanePID:  strconv.Itoa(meta.PID),
		Command:  command,
		CWD:      meta.CWD,
		Unread:   hasUnread(name),
		Activity: activityState,
		Agent:    activity.Agent,
		Shell:    shell,
		Created:  meta.Created,
		Clients:  activity.AttachedClients,
		HostPID:  meta.HostPID,
		Named:    meta.Named,
	}
}

// SessionWorkingDirectory reports the live working directory of a session
// process, falling back to the directory it started in when /proc is not
// available on the host.
func (nativeBackend) SessionWorkingDirectory(name string) (string, error) {
	meta, err := readSessionMeta(name)
	if err != nil {
		return "", err
	}
	if cwd := processWorkingDirectory(meta.PID); cwd != "" {
		return cwd, nil
	}
	return meta.CWD, nil
}

// SessionStatus reports whether the shell process has live work and how many
// clients are attached. The latter prevents one LAM window from removing an
// idle shell that another terminal is using.
func (nativeBackend) SessionStatus(name string) (bool, int, error) {
	meta, err := readSessionMeta(name)
	if err != nil {
		return false, 0, err
	}
	busy, err := processHasLiveChildren(meta.PID)
	if err != nil {
		return false, 0, err
	}
	clients, err := sessionAttachedClients(name)
	if err != nil {
		return false, 0, err
	}
	return busy, clients, nil
}

func sessionAttachedClients(name string) (int, error) {
	conn, err := connectSession(name, time.Second)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if err := writeFrame(conn, frameActivity, nil); err != nil {
		return 0, err
	}
	typ, payload, err := readFrame(conn)
	if err != nil {
		return 0, err
	}
	if typ != frameActivityResp {
		return 0, fmt.Errorf("unexpected frame %d from session %q", typ, name)
	}
	var activity sessionActivitySnapshot
	if err := json.Unmarshal(payload, &activity); err != nil {
		return 0, err
	}
	return activity.AttachedClients, nil
}

func readSessionMeta(name string) (sessionMeta, error) {
	if err := validSessionName(name); err != nil {
		return sessionMeta{}, err
	}
	data, err := os.ReadFile(sessionMetaFile(name))
	if err != nil {
		return sessionMeta{}, err
	}
	var meta sessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return sessionMeta{}, err
	}
	return meta, nil
}

func (nativeBackend) Kill(name string) error {
	logEvent("stop requested for %s by %s", name, callerNames(1, 5))
	manifestForget(name) // stopping on purpose: do not offer to restore it
	conn, err := connectSession(name, time.Second)
	if err != nil {
		if sessionGone(name, err) {
			removeSessionFiles(name)
		}
		return fmt.Errorf("no such session %q", name)
	}
	defer conn.Close()
	return writeFrame(conn, frameKill, nil)
}

func (nativeBackend) Rename(name, newName string) error {
	if err := validSessionName(name); err != nil {
		return err
	}
	if err := validSessionName(newName); err != nil {
		return err
	}
	conn, err := connectSession(name, time.Second)
	if err != nil {
		return fmt.Errorf("no such session %q", name)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if err := writeFrame(conn, frameRename, []byte(newName)); err != nil {
		return err
	}
	typ, payload, err := readFrame(conn)
	if err != nil {
		return err
	}
	if typ != frameRenameResp {
		return fmt.Errorf("unexpected frame %d while renaming session %q", typ, name)
	}
	if len(payload) > 0 {
		return errors.New(string(payload))
	}
	return nil
}

func (nativeBackend) History(name string) (string, error) {
	conn, err := connectSession(name, time.Second)
	if err != nil {
		return "", fmt.Errorf("no such session %q", name)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := writeFrame(conn, frameHistory, nil); err != nil {
		return "", err
	}
	typ, payload, err := readFrame(conn)
	if err != nil {
		return "", err
	}
	if typ != frameHistoryResp {
		return "", fmt.Errorf("unexpected frame %d from session %q", typ, name)
	}
	return string(payload), nil
}

// Send types text into the session followed by Enter.
func (nativeBackend) Send(name, text string) error {
	conn, err := connectSession(name, time.Second)
	if err != nil {
		return fmt.Errorf("no such session %q", name)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	return writeFrame(conn, frameInput, []byte(text+"\r"))
}

// attachCmd resolves `lam attach [SESSION]` and connects to it.
// With no argument it attaches to the only session, or to the last-selected
// live session when there are several. With "." it attaches to the session
// started in the current directory.
func attachCmd(args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("usage: lam attach [SESSION]")
	}
	if len(args) == 0 {
		sessions, err := listSessionsWithError()
		if err != nil {
			return err
		}
		if len(sessions) == 0 {
			return fmt.Errorf("no sessions to attach to (start one with 'lam start')")
		}
		if len(sessions) == 1 {
			return runAttachAndRemember(sessions[0].Name)
		}
		if last := lastSelectedSession(); last != "" {
			for _, s := range sessions {
				if s.Name == last {
					return runAttachAndRemember(last)
				}
			}
		}
		names := make([]string, 0, len(sessions))
		for _, s := range sessions {
			names = append(names, s.Name)
		}
		return fmt.Errorf("several sessions; say which one: lam attach %s", strings.Join(names, "|"))
	}
	target := args[0]
	if target == "." {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		sessions, err := listSessionsWithError()
		if err != nil {
			return err
		}
		var here []sessionInfo
		for _, s := range sessions {
			live := s.CWD
			if pid, err := strconv.Atoi(s.PanePID); err == nil && pid > 0 {
				if dir := processWorkingDirectory(pid); dir != "" {
					live = dir
				}
			}
			if live == "" {
				live = s.CWD
			}
			if sameSessionDir(live, cwd) || sameSessionDir(s.CWD, cwd) {
				here = append(here, s)
			}
		}
		switch len(here) {
		case 0:
			return fmt.Errorf("no session started in %s", cwd)
		case 1:
			return runAttachAndRemember(here[0].Name)
		default:
			names := make([]string, 0, len(here))
			for _, s := range here {
				names = append(names, s.Name)
			}
			return fmt.Errorf("several sessions started in %s; say which one: lam attach %s", cwd, strings.Join(names, "|"))
		}
	}
	// A name as the window shows it (api, claude-api-2) names the session too.
	if sessions, err := listSessionsWithError(); err == nil && !slices.ContainsFunc(sessions, func(s sessionInfo) bool { return s.Name == target }) {
		labelSessions(sessions)
		for _, s := range sessions {
			if s.Label == target {
				return runAttachAndRemember(s.Name)
			}
		}
	}
	return runAttachAndRemember(target)
}

func runAttachAndRemember(name string) error {
	rememberSelectedSession(name)
	return runAttach(name)
}

// runAttach connects the current terminal to a session until the session ends
// or the user detaches with Ctrl+Space or Ctrl+\. Detaching leaves it running.
func runAttach(name string) error {
	conn, err := connectSession(name, 2*time.Second)
	if err != nil {
		if sessionGone(name, err) {
			removeSessionFiles(name)
		}
		return fmt.Errorf("no such session %q", name)
	}
	return runAttachConnection(name, conn)
}

func runAttachConnection(name string, conn net.Conn) error {
	defer conn.Close()

	// The goroutines below outlive this call's caller-visible state, so they use
	// the files as they were when it began.
	stdin, stdout := os.Stdin, os.Stdout
	fd := int(stdin.Fd())
	if term.IsTerminal(fd) {
		old, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer term.Restore(fd, old)
	}

	// Writes come from the stdin goroutine and the resize loop.
	var wmu sync.Mutex
	send := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return writeFrame(conn, typ, p)
	}
	sendSize := func() {
		cols, rows, err := term.GetSize(fd)
		if err != nil || cols <= 0 || rows <= 0 {
			cols, rows = 80, 24
		}
		send(frameResize, resizePayload(cols, rows))
	}
	sendSize() // the host takes the first frame as the attach request

	ended := make(chan error, 1)
	go func() {
		for {
			typ, payload, err := readFrame(conn)
			if err != nil {
				ended <- nil // a closed session is a normal end to attach
				return
			}
			if typ == frameSnapshot || typ == frameOutput {
				if err := writeAll(stdout, payload); err != nil {
					ended <- fmt.Errorf("write session output: %w", err)
					return
				}
			}
		}
	}()

	detached := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stdin.Read(buf)
			if n > 0 {
				if i := bytes.IndexAny(buf[:n], detachKeys); i >= 0 {
					if i > 0 {
						send(frameInput, buf[:i])
					}
					close(detached)
					return
				}
				if send(frameInput, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	for {
		select {
		case err := <-ended:
			return err
		case <-detached:
			fmt.Fprintf(stdout, "\r\n[detached from %s; the session keeps running]\r\n", name)
			return nil
		case <-winch:
			sendSize()
		}
	}
}
