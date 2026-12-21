package app

// Another machine's sessions. Its lam server is reached as this machine's
// is, on a unix socket: ssh forwards the host's server socket to one here,
// over lam's shared connection to the host (ssh_managed.go). Every request
// and every attached pane is a new connection to that socket.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// protocolVersion is what a client and a server must agree on: the server
// protocol in native.go, the line `lam remote` prints and serverHello's
// Protocol.
const protocolVersion = 5

// remoteCmd is `lam remote`, which a connecting lam runs on the host with
// ssh: it makes sure the server runs and says where its socket is.
func remoteCmd(w io.Writer) error {
	// ssh runs this without a login shell, so the provider CLIs the profile
	// puts on PATH would not be found by a server started from here.
	useLoginShellPATH()
	if err := ensureServer(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "lam %d %s\n", protocolVersion, serverSocket())
	return err
}

// parseRemoteLine reads what `lam remote` printed: the protocol and the
// server socket. A lam from before the socket was forwarded prints nothing.
func parseRemoteLine(out string) (string, error) {
	fields := strings.SplitN(strings.TrimSpace(out), " ", 3)
	if len(fields) != 3 || fields[0] != "lam" {
		return "", &protocolMismatchError{remote: 0}
	}
	if v, _ := strconv.Atoi(fields[1]); v != protocolVersion {
		return "", &protocolMismatchError{remote: v}
	}
	return fields[2], nil
}

// protocolMismatchError means the two ends cannot talk at all.
type protocolMismatchError struct{ remote int }

func (e *protocolMismatchError) Error() string {
	if e.remote < protocolVersion {
		return fmt.Sprintf("the remote lam (protocol %d) is older than this one (%d): update lam on the remote host with `lam update`", e.remote, protocolVersion)
	}
	return fmt.Sprintf("the remote lam (protocol %d) is newer than this one (%d): run `lam update` here", e.remote, protocolVersion)
}

// validateSSHHost rejects what ssh would read as an option or several words.
func validateSSHHost(host string) error {
	if strings.TrimSpace(host) == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, " \t\r\n") {
		return fmt.Errorf("invalid SSH host %q", host)
	}
	return nil
}

// noLamMessage begins what a host without lam answers.
const noLamMessage = "LAM is not installed on this SSH host."

func remoteToolCommand(args ...string) string {
	quotedArgs := make([]string, len(args))
	for i, arg := range args {
		quotedArgs[i] = shellQuote(arg)
	}
	command := strings.Join(quotedArgs, " ")
	return "if [ -x \"$HOME/.local/bin/lam\" ]; then " +
		"exec \"$HOME/.local/bin/lam\" " + command +
		"; elif command -v lam >/dev/null 2>&1; then " +
		"exec lam " + command +
		"; else printf '%s\\n' '" + noLamMessage + " Install it from your computer with `lam ssh setup HOST`, or add its binary to PATH there.' >&2; exit 127; fi"
}

// sshArgs is the ssh command line for running a command on host, on lam's
// shared connection. It never waits for a password or a host-key question:
// what ssh would have to ask is asked in a login pane (sshLoginCommand).
func sshArgs(managed []string, host, command string) []string {
	args := slices.Concat(managed, []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10"})
	port, dest := sshDestination(host)
	args = append(args, port...)
	return append(args, "--", dest, command)
}

// sshForwardArgs has the shared connection to host forward the socket remote
// there to local here. A forward it has already is not an error.
func sshForwardArgs(managed []string, cmd, host, local, remote string) []string {
	args := slices.Concat(managed, []string{"-O", cmd, "-L", local + ":" + remote})
	port, dest := sshDestination(host)
	args = append(args, port...)
	return append(args, "--", dest)
}

// runSSH runs ssh and returns what it printed; a failure says why, as ssh
// put it.
func runSSH(host string, args []string) (string, error) { return runSSHInput(host, args, nil) }

// runSSHInput is runSSH with in, if not nil, as the command's input.
func runSSHInput(host string, args []string, in io.Reader) (string, error) {
	ssh, err := sshBinary()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(ssh, args...)
	tail := &stderrTail{}
	cmd.Stderr = tail
	cmd.Stdin = in
	out, err := cmd.Output()
	if err != nil {
		status := -1
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			status = exit.ExitCode()
		}
		return "", newSSHError(host, status, err.Error()+tail.suffix())
	}
	return string(out), nil
}

// stderrTail keeps the end of what ssh printed, to explain why it failed.
type stderrTail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 512 {
		t.buf = t.buf[len(t.buf)-512:]
	}
	return len(p), nil
}

func (t *stderrTail) suffix() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := strings.TrimSpace(string(t.buf)); s != "" {
		return " (" + strings.ReplaceAll(s, "\n", "; ") + ")"
	}
	return ""
}

// sshFailure is what kind of failure an ssh connection had.
type sshFailure uint8

const (
	sshTransient   sshFailure = iota // the network or the host: trying again may work
	sshNeedsAnswer                   // ssh would have had to ask something: a password, a new host key
	sshRefused                       // the host is not the one it was: trying again cannot help
	sshStaleServer                   // the lam server there is from another version: it must be restarted
	sshNoLam                         // the host has no lam: it must be installed (ssh_setup.go)
)

// sshError is a failed ssh command, judged once from its exit status and
// what ssh printed. `lam remote` exits with staleServerExit when the server
// on the host must be restarted.
type sshError struct {
	host string
	kind sshFailure
	msg  string
}

func newSSHError(host string, status int, msg string) *sshError {
	kind := sshTransient
	switch lower := strings.ToLower(msg); {
	case status == staleServerExit:
		kind = sshStaleServer
	case strings.Contains(msg, noLamMessage):
		kind = sshNoLam
	case strings.Contains(lower, "host identification has changed"):
		kind = sshRefused
	case containsAny(lower, "permission denied", "host key verification failed", "no more authentication methods",
		"passphrase", "too many authentication failures", "signing failed"):
		kind = sshNeedsAnswer
	}
	return &sshError{host: host, kind: kind, msg: msg}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func (e *sshError) Error() string {
	switch e.kind {
	case sshNeedsAnswer:
		return fmt.Sprintf("ssh needs you to log in to %s: %s", e.host, e.msg)
	case sshStaleServer:
		return fmt.Sprintf("the lam server on %s is from another lam version and cannot hand its sessions over; "+
			"restart it there with `lam server --restart`, which brings its sessions back", e.host)
	case sshNoLam:
		return fmt.Sprintf("lam is not installed on %s: install it with `lam ssh setup %s`", e.host, e.host)
	case sshTransient, sshRefused:
	}
	return e.msg
}

// sshNeedsLogin is whether err is ssh failing only because it would have had
// to ask something.
func sshNeedsLogin(err error) bool {
	var se *sshError
	return errors.As(err, &se) && se.kind == sshNeedsAnswer
}

// hostLacksLam is whether err is a host with no lam to connect to.
func hostLacksLam(err error) bool {
	var se *sshError
	return errors.As(err, &se) && se.kind == sshNoLam
}

// permanentLinkFailure is a failure that waiting will not cure.
func permanentLinkFailure(err error) bool {
	var se *sshError
	var mismatch *protocolMismatchError
	return errors.As(err, &mismatch) || errors.As(err, &se) && se.kind != sshTransient
}

// restartRemoteServer runs `lam server --restart` on host, on lam's shared
// connection, and returns what it said.
func restartRemoteServer(host string) (string, error) {
	managed, err := managedSSHArgs()
	if err != nil {
		return "", err
	}
	out, err := runSSH(host, sshArgs(managed, host, remoteToolCommand("server", "--restart")))
	return strings.TrimSpace(out), err
}

// linkState is how the connection to a host is doing: linkUp, linkRetrying
// or linkStopped.
type linkState interface{ isLinkState() }

type linkUp struct{}

// linkRetrying is a connection lost and being made again: the next attempt
// is at At.
type linkRetrying struct {
	Attempt int
	At      time.Time
	Err     string
}

// linkStopped is a connection that failed in a way waiting cannot cure:
// nothing is tried until someone asks (Reconnect).
type linkStopped struct{ Err error }

func (*linkUp) isLinkState()       {}
func (*linkRetrying) isLinkState() {}
func (*linkStopped) isLinkState()  {}

// linkNote describes a host's link for its row in the sidebar, "" while it
// is up.
func linkNote(st linkState) string {
	switch st := st.(type) {
	case *linkRetrying:
		wait := time.Until(st.At).Round(time.Second)
		if wait > 0 {
			return fmt.Sprintf("Reconnecting in %s (attempt %d) · %s", wait, st.Attempt, st.Err)
		}
		return fmt.Sprintf("Reconnecting (attempt %d) · %s", st.Attempt, st.Err)
	case *linkStopped:
		return "Disconnected · click to reconnect · " + st.Err.Error()
	case *linkUp:
	}
	return ""
}

// remoteLink keeps a host's server reachable at a socket on this machine.
type remoteLink struct {
	*lamClient
	local   string // the forwarded socket here
	home    string // the host's home folder
	changed func() // the host's sessions changed, or may have

	mu    sync.Mutex
	state linkState
	// What the host has, as its server last sent it or answered; nil while
	// it does not send it (an older one, or no link) and is to be asked.
	pushed   *pushedState
	pushedAt time.Time
	wake     chan struct{} // ends the wait before the next attempt
	stop     chan struct{}
	once     sync.Once
}

// forwardedSocket is where a host's server socket is forwarded to: short, as
// socket paths must be.
func forwardedSocket(host string) string {
	return filepath.Join(socketDir(), "ssh", fmt.Sprintf("fwd-%x", sha256.Sum256([]byte(host)))[:20]+".sock")
}

// connectRemote connects to host with your ssh, asking nothing. When ssh
// would have to ask (a password, a passphrase, a host it does not know yet)
// the error says so (sshNeedsLogin), and the window opens a pane where you
// log in with ssh itself; the connection after that goes through the login.
// changed is called whenever the host's sessions change.
func connectRemote(host string, changed func()) (*remoteLink, error) {
	if err := validateSSHHost(host); err != nil {
		return nil, err
	}
	l := newRemoteLink(host, forwardedSocket(host), changed)
	if err := l.forwardAfresh(); err != nil {
		return nil, err
	}
	go l.supervise()
	return l, nil
}

func newRemoteLink(host, local string, changed func()) *remoteLink {
	l := &remoteLink{local: local, changed: changed, state: &linkUp{}, wake: make(chan struct{}, 1), stop: make(chan struct{})}
	l.lamClient = &lamClient{host: host, dial: func(timeout time.Duration) (net.Conn, error) {
		return net.DialTimeout("unix", l.local, timeout)
	}}
	return l
}

// forward makes the host's server answer at l.local again: a forward made
// before that still works is kept (the host's server was only taken over by
// a newer one, say).
func (l *remoteLink) forward() error {
	if l.helloed() == nil {
		return nil
	}
	return l.forwardAfresh()
}

// forwardAfresh has lam on the host make sure its server runs and say where
// its socket is, checking the two ends speak one protocol, and the shared
// connection forward that socket here.
func (l *remoteLink) forwardAfresh() error {
	managed, err := managedSSHArgs()
	if err != nil {
		return err
	}
	out, err := runSSH(l.host, sshArgs(managed, l.host, remoteToolCommand("remote")))
	if err != nil {
		return err
	}
	remote, err := parseRemoteLine(out)
	if err != nil {
		return err
	}
	if conn, err := net.Dial("unix", l.local); err == nil {
		conn.Close()
	} else {
		os.Remove(l.local) // left by a connection that ended: ssh cannot listen on it
	}
	if _, err := runSSH(l.host, sshForwardArgs(managed, "forward", l.host, l.local, remote)); err != nil {
		return err
	}
	if err := l.helloed(); err != nil {
		// Start afresh next time rather than keep a forward that leads nowhere.
		_, _ = runSSH(l.host, sshForwardArgs(managed, "cancel", l.host, l.local, remote))
		return fmt.Errorf("the lam server on %s does not answer: %w", l.host, err)
	}
	return nil
}

// helloed asks the host's server who it is, and keeps its home folder.
func (l *remoteLink) helloed() error {
	hello, err := l.hello(5 * time.Second)
	if err != nil {
		return err
	}
	if hello.Protocol != protocolVersion {
		return &protocolMismatchError{remote: hello.Protocol}
	}
	l.mu.Lock()
	l.home = hello.Home
	l.mu.Unlock()
	return nil
}

// remoteRetryDelays is the wait after each failed attempt; the last repeats.
var remoteRetryDelays = []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second}

// supervise watches the host's server, telling of each change, and connects
// again when the watch is lost: the sessions there never stopped.
func (l *remoteLink) supervise() {
	for {
		heard := false
		lost := l.watch(l.stop, func(_ int, st *pushedState) {
			l.setPushed(st)
			if !heard {
				heard = true
				l.setState(&linkUp{})
			}
			l.changed()
		})
		l.setPushed(nil)
		if l.stopped() {
			return
		}
		l.changed() // read the list again
		first := 1
		if !heard {
			first = 2 // the server answered but would not be watched: not at once again
		}
		if !l.reconnect(first, lost) {
			return
		}
	}
}

func (l *remoteLink) setPushed(st *pushedState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pushed, l.pushedAt = st, time.Now()
}

// lastPushed is what the host has, without asking it; nil when it must be
// asked. It is shared: not to be changed.
func (l *remoteLink) lastPushed() *pushedState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pushed
}

// asked keeps what the host answered since start in place of an older push.
func (l *remoteLink) asked(start time.Time, st *pushedState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pushed != nil && l.pushedAt.Before(start) {
		l.pushed, l.pushedAt = st, start
	}
}

// reconnect forwards the socket again, waiting longer after each failed
// attempt. It reports false when the link is closed meanwhile.
func (l *remoteLink) reconnect(first int, lost error) bool {
	for attempt := first; ; attempt++ {
		delay := remoteRetryDelays[min(attempt-1, len(remoteRetryDelays)-1)]
		l.setState(&linkRetrying{Attempt: attempt, At: time.Now().Add(delay), Err: lost.Error()})
		if !l.pause(time.After(delay)) {
			return false
		}
		lost = l.forward()
		if lost == nil {
			return true
		}
		if permanentLinkFailure(lost) {
			// Retrying cannot help and may lock the account: wait for the
			// person instead.
			l.setState(&linkStopped{Err: lost})
			l.changed() // the window offers what it can, a server restart say
			if !l.pause(nil) {
				return false
			}
			attempt = first - 1
		}
	}
}

// pause waits for after (forever when nil) or Reconnect, and reports false
// when the link is closed.
func (l *remoteLink) pause(after <-chan time.Time) bool {
	select {
	case <-after:
	case <-l.wake:
	case <-l.stop:
		return false
	}
	return true
}

func (l *remoteLink) setState(s linkState) {
	l.mu.Lock()
	l.state = s
	l.mu.Unlock()
}

// State is how the connection is doing.
func (l *remoteLink) State() linkState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state
}

// Reconnect skips the wait before the next attempt.
func (l *remoteLink) Reconnect() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *remoteLink) stopped() bool {
	select {
	case <-l.stop:
		return true
	default:
		return false
	}
}

// Close stops watching the host. The forward stays with the shared
// connection, which ends on its own when unused; the sessions keep running.
func (l *remoteLink) Close() { l.once.Do(func() { close(l.stop) }) }

// The host's folders, for the folder picker: the server's own folder is "/",
// so a new session there starts at home.
func (l *remoteLink) HomeDirectory() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.home == "" {
		return "", fmt.Errorf("the home folder of %s is not known", l.host)
	}
	return l.home, nil
}
