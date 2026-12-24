package app

// Native session backend. Every session lives in the lam server (server.go),
// which runs its command on a pty. LAM asks the server on its unix socket,
// with the length-prefixed frames below, so sessions keep running after the
// UI exits and can be reattached later (`lam attach`).

import (
	"bytes"
	"encoding/binary"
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
	"syscall"
	"time"
	"unicode"

	"golang.org/x/term"
)

// A frame is: 1 byte type, 4 byte big-endian payload length, payload.

// frameType is a frame on an attached session's stream.
type frameType byte

const (
	frameInput         frameType = 1 // client -> server: raw bytes written to the pty
	frameOutput        frameType = 2 // server -> client: raw pty output
	frameResize        frameType = 3 // client -> server: uint16 cols, uint16 rows (big endian)
	frameSnapshot      frameType = 4 // server -> client: redraw of the screen, first frame on attach
	framePasteStart    frameType = 5 // client -> server: uint32 total bytes of the encoded paste
	framePasteChunk    frameType = 6 // client -> server: part of an announced paste
	frameInputRejected frameType = 7 // server -> client: some input was refused
	frameZipped        frameType = 8 // server -> client, when asked for (attachRequest.Zip): another frame, compressed (zip.go)
	frameAck           frameType = 9 // client -> server, when announced (attachRequest.Acks): uint64 bytes of the stream received (flow.go)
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

	// About the server's machine, for a client on another one.
	reqResolveDir        request = 40 // dirRequest -> the folder
	reqCompleteDir       request = 41 // dirRequest -> []string
	reqLaunchers         request = 42 // -> []string, the agents installed
	reqRestorable        request = 43 // -> []manifestEntry
	reqRestore           request = 44 // []string, the names -> restoreResult
	reqDiscardRestorable request = 45 // []string, the names
	reqFollowHistory     request = 46 // historyRequest -> version line and plain text when changed
	reqLayouts           request = 47 // -> layoutsState, the machine's splits
	reqSetLayouts        request = 48 // []savedPane, all the machine's splits

	// Files on the server's machine, see files.go. An older server hangs up.
	reqStatPath request = 49 // statPathRequest -> fileInfo
	reqListDir  request = 50 // listDirRequest -> dirListing
	reqReadFile request = 51 // readFileRequest -> fileInfo, a newline, the bytes

	// The editor's, see files_write.go and tools.go. An older server hangs up.
	reqWriteFile request = 52 // writeFileRequest, a newline, the text -> writeFileAnswer
	reqFindTools request = 53 // findToolsRequest -> foundTools
	reqRunTool   request = 54 // toolRequest, a newline, its input -> toolResult
	reqStartTool request = 55 // toolRequest; after answerOK the connection is the program's
)

// changesSessions reports whether the request changes a session or starts
// one: a handoff waits for those being answered and refuses new ones as busy.
func (r request) changesSessions() bool {
	switch r {
	case reqCreate, reqAttach, reqKill, reqRename, reqSend, reqClearUnread, reqRestore:
		return true
	case reqHello, reqHandoff, reqWatch, reqList, reqHistory, reqFollowHistory, reqStatus,
		reqResolveDir, reqCompleteDir, reqLaunchers, reqRestorable, reqDiscardRestorable, reqLayouts, reqSetLayouts,
		reqStatPath, reqListDir, reqReadFile, reqWriteFile, reqFindTools, reqRunTool, reqStartTool:
	}
	return false
}

type historyRequest struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// answer is the server's reply to a request.
type answer byte

const (
	answerOK        answer = 21 // done; the payload is what was asked for
	answerState     answer = 25 // handoffState, followed by its descriptors
	answerAck       answer = 26 // the new server has the sessions: empty, or why not
	answerEvent     answer = 28 // something clients show changed: a pushedState, or empty to list the sessions again
	answerNoSession answer = 38 // no session of the name in the payload
	answerFailed    answer = 39 // the payload says why
	answerBusy      answer = 40 // not now (a handoff is under way): ask again
)

type createRequest struct {
	Name    string   `json:"name"`
	CWD     string   `json:"cwd"`
	Command string   `json:"command"`
	Env     []string `json:"env"`
	Named   bool     `json:"named,omitempty"`
	Restore bool     `json:"restore,omitempty"` // start under the screen saved for the name
}

// attachRequest asks for a session's stream. With History the first frame
// holds the scrollback too, for a client whose emulator starts empty.
type attachRequest struct {
	Name    string `json:"name"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	History bool   `json:"history,omitempty"`
	// What the client can do beyond that; an older server ignores it.
	Zip  bool `json:"zip,omitempty"`  // it reads frameZipped
	Acks bool `json:"acks,omitempty"` // it sends frameAck
}

// watchRequest is reqWatch's payload, empty from a client that lists the
// sessions itself after each event.
type watchRequest struct {
	Push bool `json:"push"`
}

// pushedState is all a window shows of a machine's sessions. It goes with
// each event, compressed, to a client that asked: one on another machine
// would wait several round trips to ask for it.
type pushedState struct {
	Sessions   []sessionInfo   `json:"sessions"`
	Layouts    layoutsState    `json:"layouts"`
	Restorable []manifestEntry `json:"restorable"`
}

type renameRequest struct {
	Name    string `json:"name"`
	NewName string `json:"newName"`
}

type sendRequest struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// dirRequest asks about a folder typed in, relative to Base.
type dirRequest struct {
	Input string `json:"input"`
	Base  string `json:"base"`
}

type restoreResult struct {
	Restored int      `json:"restored"`
	Failures []string `json:"failures,omitempty"`
}

// sessionStatus is what reqStatus reports about a session's process.
type sessionStatus struct {
	Busy    bool   `json:"busy"`    // the shell has live work
	Clients int    `json:"clients"` // attached clients
	CWD     string `json:"cwd"`     // its working directory now
}

var (
	errNoSession  = errors.New("no such session")
	errServerBusy = errors.New("lam server is busy, try again")
)

func noSession(name string) error { return fmt.Errorf("%w %q", errNoSession, name) }

// serverRefusal is a request the server answered with answerFailed.
type serverRefusal string

func (e serverRefusal) Error() string { return string(e) }

// maxFramePayload bounds what a peer may make us allocate.
// maxHandoffPayload bounds trusted internal handoff state frames.
const (
	maxFramePayload   = 32 << 20
	maxHandoffPayload = 256 << 20
)

const maxReusableFramePayload = 256 << 10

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
	// One writev on a socket rather than a write for the header and one for
	// the payload; on any other writer, the two writes as before.
	bufs := net.Buffers{hdr[:], payload}
	_, err := bufs.WriteTo(w)
	return err
}

// readFrame reads a frame of a session's stream.
func readFrame(r io.Reader) (frameType, []byte, error) {
	typ, payload, err := readRawFrame(r)
	return frameType(typ), payload, err
}

func readRawFrame(r io.Reader) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	return readRawFrameInto(r, &hdr, nil)
}

func readRawFrameLimit(r io.Reader, limit uint32) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	return readRawFrameIntoLimit(r, &hdr, nil, limit)
}

func readRawFrameInto(r io.Reader, hdr *[5]byte, buf []byte) (typ byte, payload []byte, err error) {
	return readRawFrameIntoLimit(r, hdr, buf, maxFramePayload)
}

func readRawFrameIntoLimit(r io.Reader, hdr *[5]byte, buf []byte, limit uint32) (typ byte, payload []byte, err error) {
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > limit {
		return 0, nil, fmt.Errorf("frame too large: %d bytes", n)
	}
	if buf == nil || int(n) > cap(buf) {
		buf = make([]byte, n)
	}
	payload = buf[:n]
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// frameBuffer lends its payload until the next read. Large snapshots are
// returned without retaining their backing storage in the buffer.
type frameBuffer struct {
	header [5]byte
	data   []byte
	zipped []byte // a compressed frame, before it is uncompressed into data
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
	case answerBusy:
		return nil, errServerBusy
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
	// Pane is the ID its agents' herdr integrations report it by
	// (HERDR_PANE_ID): made up when it starts, it outlives a rename and a
	// handoff. "" for a session started before lam gave one.
	Pane string `json:"pane,omitempty"`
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

// attachCmd resolves `lam attach [SESSION]` and connects to it.
// With no argument it attaches to the only session, or to the last-selected
// live session when there are several. With "." it attaches to the session
// started in the current directory.
func attachCmd(args []string) error {
	switch {
	case len(args) > 1:
		return fmt.Errorf("usage: lam attach [SESSION]")
	case len(args) == 0:
		return attachDefault()
	case args[0] == ".":
		return attachHere()
	}
	target := args[0]
	// A name as the window shows it (api, api-claude-2) names the session too.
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

// attachDefault attaches to the only session, or to the last-selected one.
func attachDefault() error {
	sessions, err := listSessionsWithError()
	if err != nil {
		return err
	}
	switch len(sessions) {
	case 0:
		return fmt.Errorf("no sessions to attach to (start one with 'lam start')")
	case 1:
		return runAttachAndRemember(sessions[0].Name)
	}
	if last := lastSelectedSession(); last != "" && slices.ContainsFunc(sessions, func(s sessionInfo) bool { return s.Name == last }) {
		return runAttachAndRemember(last)
	}
	return fmt.Errorf("several sessions; say which one: lam attach %s", sessionNames(sessions))
}

// attachHere attaches to the session started in the current directory.
func attachHere() error {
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
		if sameSessionDir(liveDir(s), cwd) || sameSessionDir(s.CWD, cwd) {
			here = append(here, s)
		}
	}
	switch len(here) {
	case 0:
		return fmt.Errorf("no session started in %s", cwd)
	case 1:
		return runAttachAndRemember(here[0].Name)
	default:
		return fmt.Errorf("several sessions started in %s; say which one: lam attach %s", cwd, sessionNames(here))
	}
}

// liveDir is the directory a session's program is in now, or else the one it started in.
func liveDir(s sessionInfo) string {
	if pid, err := strconv.Atoi(s.PanePID); err == nil && pid > 0 {
		if dir := processWorkingDirectory(pid); dir != "" {
			return dir
		}
	}
	return s.CWD
}

// sessionNames lists the sessions' names as lam attach's choices.
func sessionNames(sessions []sessionInfo) string {
	names := make([]string, 0, len(sessions))
	for _, s := range sessions {
		names = append(names, s.Name)
	}
	return strings.Join(names, "|")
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
	conn, err := localClient.Attach(name, cols, rows, false)
	if err != nil {
		return err
	}
	return runAttachConnection(name, newAttachment(localClient, name, conn, cols, rows))
}

// copyOutput writes a session's output to out until the session ends.
func copyOutput(stream *attachment, out, warnings io.Writer, ended chan<- error) {
	var buf frameBuffer
	for {
		typ, payload, err := stream.readFrameInto(&buf)
		if err != nil {
			ended <- nil // a closed session is a normal end to attach
			return
		}
		if typ == frameInputRejected {
			_, _ = fmt.Fprintf(warnings, "\r\nlam: %v\r\n", errInputRejected)
			continue
		}
		if typ != frameSnapshot && typ != frameOutput {
			continue
		}
		if err := writeAll(out, payload); err != nil {
			ended <- fmt.Errorf("write session output: %w", err)
			return
		}
	}
}

// copyInput sends what is typed to the session until a detach key, which
// closes detached.
func copyInput(in io.Reader, send func(frameType, []byte) error, detached chan<- struct{}) {
	buf := make([]byte, 4096)
	for {
		n, err := in.Read(buf)
		typed := buf[:n]
		if i := bytes.IndexAny(typed, detachKeys); i >= 0 {
			if i > 0 {
				_ = send(frameInput, typed[:i])
			}
			close(detached)
			return
		}
		if n > 0 && send(frameInput, typed) != nil {
			return
		}
		if err != nil {
			return
		}
	}
}

// runAttachConnection runs `lam attach` on a session's stream, which attaches
// again by itself when a newer lam takes the server over.
func runAttachConnection(name string, stream *attachment) error {
	defer stream.close()

	// The goroutines below outlive this call's caller-visible state, so they use
	// the files as they were when it began.
	stdin, stdout := os.Stdin, os.Stdout
	fd := int(stdin.Fd())
	if term.IsTerminal(fd) {
		old, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer func() { _ = term.Restore(fd, old) }()
	}

	send := stream.writeFrame
	sendSize := func() {
		cols, rows, err := term.GetSize(fd)
		if err != nil || cols <= 0 || rows <= 0 {
			cols, rows = 80, 24
		}
		_ = send(frameResize, resizePayload(cols, rows))
	}
	sendSize()

	ended := make(chan error, 1)
	go copyOutput(stream, stdout, os.Stderr, ended)
	detached := make(chan struct{})
	go copyInput(stdin, send, detached)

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
