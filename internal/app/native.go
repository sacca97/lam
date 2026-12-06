package app

// Native session backend. Every session lives in the lam server (server.go),
// which runs its command on a pty. LAM asks the server on its unix socket,
// with the length-prefixed frames below, so sessions keep running after the
// UI exits and can be reattached later (`lam attach`).

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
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

// A frame is: 1 byte type, 4 byte big-endian payload length, payload.

// frameType is a frame on an attached session's stream. These also cross the
// remote connection to windows and phones.
type frameType byte

const (
	frameInput    frameType = 1 // client -> server: raw bytes written to the pty
	frameOutput   frameType = 2 // server -> client: raw pty output
	frameResize   frameType = 3 // client -> server: uint16 cols, uint16 rows (big endian)
	frameSnapshot frameType = 4 // server -> client: redraw of the screen, first frame on attach
)

// request is the first frame on a connection to the server socket: one
// request per connection. The server answers each with an answer frame.
type request byte

const (
	reqHello       request = 20 // -> serverHello
	reqHandoff     request = 24 // a new server asks for the sessions: answerState, then descriptors
	reqWatch       request = 27 // keep the connection: answerEvent after each change
	reqCreate      request = 29 // createRequest
	reqList        request = 30 // -> []sessionInfo
	reqAttach      request = 31 // attachRequest; after answerOK the connection is the session's stream
	reqKill        request = 32 // session name
	reqRename      request = 33 // renameRequest
	reqHistory     request = 34 // session name -> scrollback and screen as plain text
	reqSend        request = 35 // sendRequest
	reqStatus      request = 36 // session name -> sessionStatus
	reqClearUnread request = 37 // session name
)

// answer is the server's reply to a request.
type answer byte

const (
	answerOK        answer = 21 // done; the payload is what was asked for
	answerState     answer = 25 // handoffState, followed by its descriptors
	answerAck       answer = 26 // the new server has the sessions: empty, or why not
	answerEvent     answer = 28 // something clients show changed: list the sessions again
	answerNoSession answer = 38 // no session of the name in the payload
	answerFailed    answer = 39 // the payload says why
)

type createRequest struct {
	Name    string   `json:"name"`
	CWD     string   `json:"cwd"`
	Command string   `json:"command"`
	Env     []string `json:"env"`
}

// attachRequest asks for a session's stream. With History the first frame
// holds the scrollback too, for a client whose emulator starts empty.
type attachRequest struct {
	Name    string `json:"name"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	History bool   `json:"history,omitempty"`
}

type renameRequest struct {
	Name    string `json:"name"`
	NewName string `json:"newName"`
}

type sendRequest struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// sessionStatus is what reqStatus reports about a session's process.
type sessionStatus struct {
	Busy    bool   `json:"busy"`    // the shell has live work
	Clients int    `json:"clients"` // attached clients
	CWD     string `json:"cwd"`     // its working directory now
}

var errNoSession = errors.New("no such session")

func noSession(name string) error { return fmt.Errorf("%w %q", errNoSession, name) }

// serverRefusal is a request the server answered with answerFailed.
type serverRefusal string

func (e serverRefusal) Error() string { return string(e) }

// maxFramePayload bounds what a peer may make us allocate.
const maxFramePayload = 16 << 20

// detachKeys are the bytes that detach `lam attach` (Ctrl+Space, Ctrl+\).
const detachKeys = "\x00\x1c"

func encodeFrameHeader[T ~byte](typ T, length int) [5]byte {
	var hdr [5]byte
	hdr[0] = byte(typ)
	binary.BigEndian.PutUint32(hdr[1:5], uint32(length))
	return hdr
}

func writeFrame[T ~byte](w io.Writer, typ T, payload []byte) error {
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

// readFrame reads a frame of a session's stream.
func readFrame(r io.Reader) (frameType, []byte, error) {
	typ, payload, err := readRawFrame(r)
	return frameType(typ), payload, err
}

func readRawFrame(r io.Reader) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > maxFramePayload {
		return 0, nil, fmt.Errorf("frame too large: %d bytes", n)
	}
	payload = make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// readAnswer reads the server's answer to a request.
func readAnswer(r io.Reader) ([]byte, error) {
	typ, payload, err := readRawFrame(r)
	if err != nil {
		return nil, err
	}
	switch answer(typ) {
	case answerOK:
		return payload, nil
	case answerNoSession:
		return nil, errNoSession
	case answerFailed:
		return nil, serverRefusal(payload)
	case answerState, answerAck, answerEvent:
	}
	return nil, fmt.Errorf("unexpected frame %d from the lam server", typ)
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
	LastOutputAt time.Time
	State        string    // "active" or "quiet", judged by the server
	Program      string    // the program in the foreground
	Agent        string    // the agent whose state is read from its screen
	Title        string    // the program's terminal title
	Notice       string    // its last desktop notification
	NoticeAt     time.Time // when it sent it
}

const activeOutputWindow = 20 * time.Second

// socketDir returns the per-user runtime directory for the server socket.
func socketDir() string {
	if d := os.Getenv("LAM_SOCKET_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "lam")
	}
	return fmt.Sprintf("/tmp/lam-%d", os.Getuid())
}

// claudeStatusPath is where Claude's hooks report how a session's Claude is doing.
func claudeStatusPath(name string) string { return fmt.Sprintf("/tmp/claude-status-%s", name) }

// sessionMeta is what a session was started as, and its name.
type sessionMeta struct {
	Name    string    `json:"name"`
	PID     int       `json:"pid"` // session process (sh -c ...), also its process group
	CWD     string    `json:"cwd"`
	Command string    `json:"command"`
	Created time.Time `json:"created"`
	Named   bool      `json:"named,omitempty"` // renamed by someone: shown by this name
}

// validSessionName rejects names that cannot be part of a file name.
func validSessionName(name string) error {
	if name == "" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "/\x00\n\t") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return fmt.Errorf("invalid session name %q", name)
	}
	return nil
}

// selfBinary is the lam executable used to start the server.
// LAM_BIN overrides it for development and packaging.
func selfBinary() (string, error) {
	if p := os.Getenv("LAM_BIN"); p != "" {
		return p, nil
	}
	return os.Executable()
}

// nativeBackend runs sessions under the lam server (server.go).
type nativeBackend struct{}

func (nativeBackend) Name() string { return "native" }

// Create asks the lam server (server.go) for the session, starting the
// server if none runs. The server is detached (setsid), so it outlives lam.
func (nativeBackend) Create(name, cwd, command string) error {
	if err := validSessionName(name); err != nil {
		return err
	}
	if cwd != "" {
		if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
			return fmt.Errorf("directory %q does not exist", cwd)
		}
	}
	if cwd == "" {
		cwd, _ = startDirectory() // the server's own folder is not this lam's
	}
	return serverCreate(name, cwd, command)
}

// OpenAttachStream connects the interface straight to the session in the
// server, as a remote attach does over its connection: no `lam attach`
// process and no extra pty in between. The first frame is the scrollback and
// the screen, so a pane shows the session's history however long it was away.
func (nativeBackend) OpenAttachStream(name string, cols, rows int) (io.ReadWriteCloser, error) {
	return openAttach(name, cols, rows, true)
}

// openAttach attaches to a session: the connection then carries its stream.
func openAttach(name string, cols, rows int, history bool) (net.Conn, error) {
	conn, err := net.DialTimeout("unix", serverSocket(), 2*time.Second)
	if err != nil {
		return nil, noSession(name)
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

// askAbout sends a request about the named session. With no server running
// there is no such session.
func askAbout(req request, name string, payload []byte) ([]byte, error) {
	resp, err := askServer(req, payload, time.Second)
	if noServer(err) || errors.Is(err, errNoSession) {
		return nil, noSession(name)
	}
	return resp, err
}

// List returns the live sessions, as the server knows them.
func (nativeBackend) List() ([]sessionInfo, error) {
	resp, err := askServer(reqList, nil, time.Second)
	if noServer(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sessions []sessionInfo
	err = json.Unmarshal(resp, &sessions)
	return sessions, err
}

func sessionStatusOf(name string) (sessionStatus, error) {
	var st sessionStatus
	resp, err := askAbout(reqStatus, name, []byte(name))
	if err == nil {
		err = json.Unmarshal(resp, &st)
	}
	return st, err
}

// SessionWorkingDirectory reports the live working directory of a session
// process, falling back to the directory it started in when /proc is not
// available on the host.
func (nativeBackend) SessionWorkingDirectory(name string) (string, error) {
	st, err := sessionStatusOf(name)
	return st.CWD, err
}

// SessionStatus reports whether the shell process has live work and how many
// clients are attached. The latter prevents one LAM window from removing an
// idle shell that another terminal is using.
func (nativeBackend) SessionStatus(name string) (bool, int, error) {
	st, err := sessionStatusOf(name)
	return st.Busy, st.Clients, err
}

func (nativeBackend) Kill(name string) error {
	logEvent("stop requested for %s by %s", name, callerNames(1, 5))
	manifestForget(name) // stopping on purpose: do not offer to restore it
	_, err := askAbout(reqKill, name, []byte(name))
	return err
}

func (nativeBackend) Rename(name, newName string) error {
	if err := validSessionName(name); err != nil {
		return err
	}
	if err := validSessionName(newName); err != nil {
		return err
	}
	req, _ := json.Marshal(renameRequest{Name: name, NewName: newName})
	_, err := askAbout(reqRename, name, req)
	return err
}

func (nativeBackend) History(name string) (string, error) {
	resp, err := askAbout(reqHistory, name, []byte(name))
	return string(resp), err
}

// Send types text into the session followed by Enter.
func (nativeBackend) Send(name, text string) error {
	req, _ := json.Marshal(sendRequest{Name: name, Text: text + "\r"})
	_, err := askAbout(reqSend, name, req)
	return err
}

// ClearUnread takes the session's unread mark away.
func (nativeBackend) ClearUnread(name string) error {
	_, err := askAbout(reqClearUnread, name, []byte(name))
	return err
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
	cols, rows, err := term.GetSize(int(os.Stdin.Fd()))
	if err != nil {
		cols, rows = 80, 24
	}
	conn, err := openAttach(name, cols, rows, false)
	if err != nil {
		return err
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
	send := func(typ frameType, p []byte) error {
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
	sendSize()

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
