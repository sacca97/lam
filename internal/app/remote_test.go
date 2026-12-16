package app

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRemoteToolCommandPrefersDefaultInstall(t *testing.T) {
	home := t.TempDir()
	installDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lam := filepath.Join(installDir, "lam")
	if err := os.WriteFile(lam, []byte("#!/bin/sh\nprintf '<%s>\\n' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pathDir := t.TempDir()
	staleLam := filepath.Join(pathDir, "lam")
	if err := os.WriteFile(staleLam, []byte("#!/bin/sh\nprintf '<stale PATH copy>\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("/bin/sh", "-c", remoteToolCommand("remote-ticket", "name with 'quote"))
	cmd.Env = []string{"HOME=" + home, "PATH=" + pathDir}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("remote command failed: %v\n%s", err, output)
	}
	want := "<remote-ticket>\n<name with 'quote>\n"
	if string(output) != want {
		t.Fatalf("remote command output = %q, want %q", output, want)
	}
}

func TestRemoteToolCommandExplainsMissingInstall(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", remoteToolCommand("remote"))
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + t.TempDir()}
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !strings.Contains(string(output), "LAM is not installed on this SSH host") ||
		!strings.Contains(string(output), "make install") ||
		!strings.Contains(string(output), "PATH") ||
		!errors.As(err, &exitErr) || exitErr.ExitCode() != 127 {
		t.Fatalf("remote command returned (%v), output %q; want an install hint and exit status 127", err, output)
	}
}

// otherServer starts a lam server in a socket folder of its own, as another
// machine's would be, and returns its socket. This machine's server is not
// touched.
func otherServer(t *testing.T) string {
	t.Helper()
	dir := shortTempDir(t)
	mine := os.Getenv("LAM_SOCKET_DIR")
	os.Setenv("LAM_SOCKET_DIR", dir)
	err := ensureServer()
	sock := serverSocket()
	os.Setenv("LAM_SOCKET_DIR", mine)
	if err != nil {
		t.Fatal(err)
	}
	hello, err := newRemoteLink("other", sock, func() {}).hello(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(hello.PID, syscall.SIGTERM) })
	return sock
}

// `lam remote` makes sure the server runs and says where it listens.
func TestRemoteCmdPrintsTheServerSocket(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("SHELL", "") // no login shell to ask for its PATH
	var out bytes.Buffer
	if err := remoteCmd(&out); err != nil {
		t.Fatal(err)
	}
	sock, err := parseRemoteLine(out.String())
	if err != nil || sock != serverSocket() {
		t.Fatalf("printed %q: %q, %v", out.String(), sock, err)
	}
	if _, err := localClient.hello(time.Second); err != nil {
		t.Fatalf("no server answers: %v", err)
	}
	if err := localClient.Create("keep", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	killAndWait(t, localClient, "keep")
}

func TestParseRemoteLine(t *testing.T) {
	if sock, err := parseRemoteLine("lam 5 /run/user/1000/lam/.server.sock\n"); err != nil || sock != "/run/user/1000/lam/.server.sock" {
		t.Fatalf("= %q, %v", sock, err)
	}
	if sock, err := parseRemoteLine("lam 5 /tmp/with space/.server.sock"); err != nil || sock != "/tmp/with space/.server.sock" {
		t.Fatalf("a path with a space: %q, %v", sock, err)
	}
	for out, want := range map[string]string{
		"":                   "older than this one",
		"lam 3 /x":           "older than this one",
		"lam 99 /x":          "newer than this one",
		"something else\n":   "older than this one",
		"lam four /x/y.sock": "older than this one",
	} {
		var mismatch *protocolMismatchError
		if _, err := parseRemoteLine(out); !errors.As(err, &mismatch) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", out, err, want)
		}
	}
}

// The ssh command lines lam builds: the host never read as an option, and
// the forward on lam's own shared connection.
func TestSSHCommandLines(t *testing.T) {
	for _, bad := range []string{"", " ", "-oProxyCommand=x", "a b", "a\nb"} {
		if validateSSHHost(bad) == nil {
			t.Errorf("validateSSHHost(%q) accepted", bad)
		}
	}
	if err := validateSSHHost("user@host"); err != nil {
		t.Error(err)
	}
	managed := []string{"-F", "cfg", "-S", "ctl"}
	got := strings.Join(sshArgs(managed, "me@box:2222", "lam remote"), " ")
	if want := "-F cfg -S ctl -T -o BatchMode=yes -o ConnectTimeout=10 -p 2222 -- me@box lam remote"; got != want {
		t.Errorf("sshArgs = %q, want %q", got, want)
	}
	got = strings.Join(sshForwardArgs(managed, "forward", "box", "/here.sock", "/there.sock"), " ")
	if want := "-F cfg -S ctl -O forward -L /here.sock:/there.sock -- box"; got != want {
		t.Errorf("sshForwardArgs = %q, want %q", got, want)
	}
	if strings.Join(managed, " ") != "-F cfg -S ctl" {
		t.Errorf("the shared options were changed: %v", managed)
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	args, err := managedSSHArgs()
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"ControlMaster=auto", "ServerAliveInterval=5", "StreamLocalBindUnlink=yes", filepath.Join(socketDir(), "ssh", "%C")} {
		if !strings.Contains(joined, want) {
			t.Errorf("managed options %q lack %q", joined, want)
		}
	}
	if sock := forwardedSocket("box"); len(sock) > 100 || filepath.Dir(sock) != filepath.Join(socketDir(), "ssh") || sock == forwardedSocket("other") {
		t.Errorf("forwarded socket %q", sock)
	}
}

// What ssh printed is judged once: asking, refusing, or worth another try.
func TestSSHFailureKinds(t *testing.T) {
	for msg, want := range map[string]sshFailure{
		"me@box: Permission denied (publickey,password).":                          sshNeedsAnswer,
		"Host key verification failed.":                                            sshNeedsAnswer,
		"Received disconnect from ::1 port 22:2: Too many authentication failures": sshNeedsAnswer,
		"@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@":                 sshRefused,
		"ssh: connect to host box port 22: Connection refused":                     sshTransient,
		"LAM is not installed on this SSH host.":                                   sshTransient,
		"ssh: Could not resolve hostname box: Name or service not":                 sshTransient,
	} {
		err := newSSHError("box", 255, msg)
		if err.kind != want {
			t.Errorf("%q: kind %d, want %d", msg, err.kind, want)
		}
		if sshNeedsLogin(err) != (want == sshNeedsAnswer) || permanentLinkFailure(err) != (want != sshTransient) {
			t.Errorf("%q: needs login %v, permanent %v", msg, sshNeedsLogin(err), permanentLinkFailure(err))
		}
	}
	if !permanentLinkFailure(&protocolMismatchError{remote: 3}) || permanentLinkFailure(errors.New("EOF")) {
		t.Error("a protocol mismatch is permanent, anything else is not")
	}
}

// A host's sessions, through a socket of its server: everything the window
// does with this machine's sessions works the same.
func TestRemoteLinkSpeaksToTheHostsServer(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	sock := otherServer(t)
	var changes atomic.Int32
	l := newRemoteLink("box", sock, func() { changes.Add(1) })
	defer l.Close()
	if err := l.forward(); err != nil { // the server answers: nothing to forward
		t.Fatal(err)
	}
	go l.supervise()
	home, err := l.HomeDirectory()
	if want, _ := os.UserHomeDir(); err != nil || home != want {
		t.Fatalf("home = %q, %v", home, err)
	}
	dir := t.TempDir()
	if err := l.Create("work", dir, "cat"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, l.lamClient, "work")
	s := findSession(t, l.lamClient, "work")
	if s.Host != "box" || s.CWD != dir || s.ref() != (sessionRef{Host: "box", Name: "work"}) {
		t.Fatalf("listed %+v", s)
	}
	waitUntil(t, "a change told", func() bool { return changes.Load() > 0 })
	if local, _ := localClient.List(); len(local) != 0 {
		t.Fatalf("the host's session is listed here: %+v", local)
	}

	conn, err := l.Attach("work", 80, 24, true)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := writeFrame(conn, frameInput, []byte("hello there\r")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the echo in the history", func() bool {
		h, _ := l.History("work")
		return strings.Contains(h, "hello there")
	})
	if st, err := l.Status("work"); err != nil || st.Clients != 1 || st.CWD != dir {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if err := l.Rename("work", "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := l.Rename("renamed", "work"); err != nil {
		t.Fatal(err)
	}
	if err := l.Kill("ghost"); !errors.Is(err, errNoSession) {
		t.Fatalf("kill of no session: %v", err)
	}

	// The folder requests the Android app makes, on the host.
	if err := os.Mkdir(filepath.Join(dir, "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := l.ResolveDir("project", dir); err != nil || got != filepath.Join(dir, "project") {
		t.Fatalf("resolve = %q, %v", got, err)
	}
	if got, err := l.CompleteDir("pro", dir); err != nil || len(got) != 1 || got[0] != "project/" {
		t.Fatalf("complete = %q, %v", got, err)
	}
	if _, err := l.Launchers(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Restorable(); err != nil {
		t.Fatal(err)
	}
	// A session asked for with no folder starts at home there.
	if err := l.Create("athome", "", "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, l.lamClient, "athome")
	if s := findSession(t, l.lamClient, "athome"); s.CWD != home {
		t.Fatalf("no folder: started in %q, want %q", s.CWD, home)
	}
	if err := l.Create("nowhere", filepath.Join(dir, "missing"), "sleep 60"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a folder that is not there: %v", err)
	}
}

// fakeSSH puts a script where lam looks for ssh. It plays a host whose lam
// server listens at sock: `lam remote` says so, and a forward is a no-op, as
// the test link's socket is the server's own. While the file down exists it
// fails as ssh does when the host cannot be reached.
func fakeSSH(t *testing.T, sock, down string) (calls func() int) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho >> " + shellQuote(log) + "\n" +
		"if [ -e " + shellQuote(down) + " ]; then echo 'ssh: connect to host box port 22: Connection refused' >&2; exit 255; fi\n" +
		"case \"$*\" in *' -O '*) exit 0;; esac\n" +
		"echo 'lam 4 " + sock + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sshBinaryOnce, sshBinaryPath = sync.Once{}, ""
	sshBinaryOnce.Do(func() { sshBinaryPath = filepath.Join(dir, "ssh") })
	t.Cleanup(func() { sshBinaryOnce, sshBinaryPath = sync.Once{}, "" })
	return func() int {
		data, _ := os.ReadFile(log)
		return bytes.Count(data, []byte("\n"))
	}
}

// A lost server is found again: the link says it is reconnecting, tries
// with ssh, waits longer each time, and is up once the host answers.
func TestRemoteLinkReconnects(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	saved := remoteRetryDelays
	remoteRetryDelays = []time.Duration{0, 50 * time.Millisecond}
	t.Cleanup(func() { remoteRetryDelays = saved })
	sock := otherServer(t)
	down := filepath.Join(t.TempDir(), "down")
	calls := fakeSSH(t, sock, down)
	var changes atomic.Int32
	l := newRemoteLink("box", sock, func() { changes.Add(1) })
	defer l.Close()
	if err := l.forward(); err != nil {
		t.Fatal(err)
	}
	go l.supervise()
	waitUntil(t, "the watch", func() bool { return changes.Load() > 0 })
	hello, err := l.hello(time.Second)
	if err != nil {
		t.Fatal(err)
	}

	// The host goes away.
	if err := os.WriteFile(down, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = syscall.Kill(hello.PID, syscall.SIGTERM)
	waitUntil(t, "retrying", func() bool {
		st, ok := l.State().(*linkRetrying)
		return ok && st.Attempt >= 2 && strings.Contains(st.Err, "Connection refused")
	})
	if calls() == 0 {
		t.Fatal("ssh was not asked")
	}

	// It comes back: `lam remote` starts the server again.
	os.Remove(down)
	mine := os.Getenv("LAM_SOCKET_DIR")
	os.Setenv("LAM_SOCKET_DIR", filepath.Dir(sock))
	err = ensureServer()
	os.Setenv("LAM_SOCKET_DIR", mine)
	if err != nil {
		t.Fatal(err)
	}
	l.Reconnect()
	waitUntil(t, "up again", func() bool { _, up := l.State().(*linkUp); return up })
	if again, err := l.hello(time.Second); err != nil || again.PID == hello.PID {
		t.Fatalf("hello = %+v, %v", again, err)
	} else {
		t.Cleanup(func() { _ = syscall.Kill(again.PID, syscall.SIGTERM) })
	}
}

// A failure waiting cannot cure stops the retries until someone asks.
func TestRemoteLinkStopsOnAPermanentFailure(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	dir := t.TempDir()
	script := "#!/bin/sh\necho x >> " + shellQuote(filepath.Join(dir, "calls")) + "\necho 'me@box: Permission denied (publickey).' >&2\nexit 255\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sshBinaryOnce, sshBinaryPath = sync.Once{}, ""
	sshBinaryOnce.Do(func() { sshBinaryPath = filepath.Join(dir, "ssh") })
	t.Cleanup(func() { sshBinaryOnce, sshBinaryPath = sync.Once{}, "" })

	l := newRemoteLink("box", filepath.Join(dir, "none.sock"), func() {})
	defer l.Close()
	if err := l.forward(); !sshNeedsLogin(err) {
		t.Fatalf("connect: %v, want a login to be needed", err)
	}
	go l.supervise()
	waitUntil(t, "stopped", func() bool { _, ok := l.State().(*linkStopped); return ok })
	count := func() int {
		data, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return bytes.Count(data, []byte("\n"))
	}
	n := count()
	time.Sleep(300 * time.Millisecond)
	if count() != n {
		t.Fatal("retried after a permanent failure")
	}
	l.Reconnect()
	waitUntil(t, "tried again when asked", func() bool { return count() > n })
	if linkNote(l.State()) == "" || linkNote(&linkUp{}) != "" {
		t.Errorf("notes: %q", linkNote(l.State()))
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
