package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

func newTestSigner(t *testing.T) (ssh.Signer, ed25519.PrivateKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer, priv
}

type testSSHServer struct {
	addr    string
	hostKey ssh.Signer
	closed  atomic.Bool
	socket  atomic.Value // the lam server socket `lam remote` reports, a string
}

// startTestSSHServer runs an SSH server that accepts only authorized. It
// answers every command as `lam remote` does, with the socket of the lam
// server set in socket (this machine's by default), and forwards that socket
// as sshd does (direct-streamlocal).
func startTestSSHServer(t *testing.T, hostKey ssh.Signer, authorized ...ssh.PublicKey) *testSSHServer {
	t.Helper()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			for _, a := range authorized {
				if string(a.Marshal()) == string(key.Marshal()) {
					return &ssh.Permissions{}, nil
				}
			}
			return nil, os.ErrPermission
		},
	}
	return startTestSSHServerConfig(t, hostKey, cfg)
}

func startTestSSHServerConfig(t *testing.T, hostKey ssh.Signer, cfg *ssh.ServerConfig) *testSSHServer {
	t.Helper()
	cfg.AddHostKey(hostKey)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &testSSHServer{addr: ln.Addr().String(), hostKey: hostKey}
	srv.socket.Store(serverSocket())
	t.Cleanup(func() { srv.closed.Store(true); ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serve(conn, cfg)
		}
	}()
	return srv
}

func (s *testSSHServer) serve(conn net.Conn, cfg *ssh.ServerConfig) {
	defer conn.Close()
	sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	go func() {
		for r := range reqs {
			if r.WantReply {
				_ = r.Reply(r.Type == "keepalive@openssh.com", nil)
			}
		}
	}()
	for newCh := range chans {
		switch newCh.ChannelType() {
		case "session":
			go s.session(newCh)
		case "direct-streamlocal@openssh.com":
			go streamLocal(newCh)
		default:
			_ = newCh.Reject(ssh.UnknownChannelType, "no")
		}
	}
	_ = sconn.Close()
}

// session runs a command: whatever it is, it prints what `lam remote` would.
func (s *testSSHServer) session(newCh ssh.NewChannel) {
	ch, reqs, err := newCh.Accept()
	if err != nil {
		return
	}
	for r := range reqs {
		if r.Type != "exec" {
			_ = r.Reply(false, nil)
			continue
		}
		_ = r.Reply(true, nil)
		fmt.Fprintf(ch, "lam %d %s\n", remoteProtocolVersion, s.socket.Load())
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		ch.Close()
	}
}

// streamLocal connects a channel to the unix socket it asks for.
func streamLocal(newCh ssh.NewChannel) {
	var req struct {
		Path      string
		Reserved  string
		Reserved2 uint32
	}
	if err := ssh.Unmarshal(newCh.ExtraData(), &req); err != nil {
		_ = newCh.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	conn, err := net.Dial("unix", req.Path)
	if err != nil {
		_ = newCh.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, reqs, err := newCh.Accept()
	if err != nil {
		conn.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	go func() { _, _ = io.Copy(ch, conn); _ = ch.CloseWrite() }()
	_, _ = io.Copy(conn, ch)
	_ = conn.(*net.UnixConn).CloseWrite()
}

// sshTestEnv is a temp HOME with a client key, ssh_config and known_hosts.
type sshTestEnv struct {
	home    string
	signer  ssh.Signer
	known   string
	keyPath string
}

func newSSHTestEnv(t *testing.T) *sshTestEnv {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	keyPath := filepath.Join(home, ".ssh", "id_ed25519")
	line, err := GenerateSSHKey(keyPath, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	_ = pub
	data, _ := os.ReadFile(keyPath)
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		t.Fatal(err)
	}
	return &sshTestEnv{home: home, signer: signer, known: filepath.Join(home, ".ssh", "known_hosts"), keyPath: keyPath}
}

func acceptAll(string, ssh.PublicKey) (bool, error) { return true, nil }

// The phone's way to a host: the built-in client runs `lam remote` and
// opens the server's socket over the connection.
func TestBuiltinSSHRemoteOperations(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())

	// User, port and key come from the defaults and the spec.
	host := "tester@" + srv.addr
	var asked atomic.Int32
	opts := SSHOptions{DisableAgent: true, ConfirmHost: func(_ string, k ssh.PublicKey) (bool, error) {
		asked.Add(1)
		if ssh.FingerprintSHA256(k) != ssh.FingerprintSHA256(hostKey.PublicKey()) {
			t.Errorf("wrong key offered")
		}
		return true, nil
	}}
	if err := ensureServer(); err != nil { // as `lam remote` would
		t.Fatal(err)
	}
	link, err := MobileConnectSSH(host, opts)
	if err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 1 {
		t.Fatalf("host asked %d times", asked.Load())
	}
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := link.CompleteDir(filepath.Join(home, "pro"), ""); err != nil || len(got) != 1 || got[0] != filepath.Join(home, "projects")+"/" {
		t.Fatalf("CompleteDir = %q, %v", got, err)
	}
	if _, err := link.Launchers(); err != nil {
		t.Fatal(err)
	}
	if _, err := link.CreateSession("nonsense", ""); err == nil {
		t.Fatal("an unknown agent was accepted")
	}
	if _, err := link.CreateSession("terminal", filepath.Join(home, "missing")); err == nil {
		t.Fatal("a directory that does not exist was accepted")
	}
	name, err := link.CreateSession("terminal", filepath.Join(home, "projects"))
	if err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, name)
	list, err := link.Sessions()
	if err != nil || len(list) != 1 || list[0].Name != name || list[0].CWD != filepath.Join(home, "projects") {
		t.Fatalf("sessions = %+v, %v", list, err)
	}
	a, err := link.Attach(name, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Resize(100, 30); err != nil {
		t.Fatal(err)
	}
	if err := a.WriteInput([]byte("echo over-the-phone\r")); err != nil {
		t.Fatal(err)
	}
	var seen []byte
	for !bytes.Contains(seen, []byte("over-the-phone")) {
		out, err := a.ReadOutput()
		if err != nil {
			t.Fatalf("read: %v (so far %q)", err, seen)
		}
		seen = append(seen, out...)
	}
	link.Close()
	select {
	case <-link.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("closed link not done")
	}

	// The accepted key is in known_hosts: a second connection asks nothing.
	data, err := os.ReadFile(env.known)
	if err != nil || !strings.Contains(string(data), "ssh-ed25519") {
		t.Fatalf("known_hosts = %q, %v", data, err)
	}
	link, err = MobileConnectSSH(host, SSHOptions{DisableAgent: true})
	if err != nil {
		t.Fatalf("second connect: %v", err)
	}
	link.Close()
}

func TestBuiltinSSHUnknownHostRejected(t *testing.T) {
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())
	for name, confirm := range map[string]func(string, ssh.PublicKey) (bool, error){
		"nil callback": nil,
		"declined":     func(string, ssh.PublicKey) (bool, error) { return false, nil },
	} {
		_, err := dialSSH("u@"+srv.addr, SSHOptions{DisableAgent: true, ConfirmHost: confirm})
		if err == nil {
			t.Fatalf("%s: connected to an unknown host", name)
		}
	}
	if data, _ := os.ReadFile(env.known); len(data) != 0 {
		t.Fatalf("known_hosts written without consent: %q", data)
	}
}

func TestBuiltinSSHChangedHostKeyFails(t *testing.T) {
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())
	stream, err := dialSSH("u@"+srv.addr, SSHOptions{DisableAgent: true, ConfirmHost: acceptAll})
	if err != nil {
		t.Fatal(err)
	}
	stream.Close()

	// A different server key on the same address.
	other, _ := newTestSigner(t)
	srv2 := startTestSSHServer(t, other, env.signer.PublicKey())
	// known_hosts remembers the old key for the new server's address.
	changed := knownhosts.Line([]string{knownhosts.Normalize(srv2.addr)}, hostKey.PublicKey()) + "\n"
	if err := os.WriteFile(env.known, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	_, err = dialSSH("u@"+srv2.addr, SSHOptions{DisableAgent: true, ConfirmHost: func(string, ssh.PublicKey) (bool, error) {
		called = true
		return true, nil
	}})
	if err == nil || !strings.Contains(err.Error(), "HAS CHANGED") {
		t.Fatalf("err = %v, want host key change failure", err)
	}
	if called {
		t.Fatal("a changed key was offered to the callback")
	}
}

func TestBuiltinSSHAuthWithAgent(t *testing.T) {
	env := newSSHTestEnv(t)
	// Remove the key file so only the agent can authenticate.
	os.Remove(env.keyPath)
	agentSigner, agentPriv := newTestSigner(t)
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: agentPriv}); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(shortTempDir(t), "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = agent.ServeAgent(keyring, c); c.Close() }()
		}
	}()
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, agentSigner.PublicKey())
	stream, err := dialSSH("u@"+srv.addr, SSHOptions{AgentSocket: sock, ConfirmHost: acceptAll})
	if err != nil {
		t.Fatalf("agent auth: %v", err)
	}
	stream.Close()

	// Without the agent there is nothing to authenticate with.
	if _, err := dialSSH("u@"+srv.addr, SSHOptions{DisableAgent: true, ConfirmHost: acceptAll}); err == nil {
		t.Fatal("connected with no credentials")
	}
}

func TestBuiltinSSHAuthWithKeyFiles(t *testing.T) {
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())

	// A custom key location, as an Android app would use.
	appKey := filepath.Join(t.TempDir(), "app_key")
	line, err := GenerateSSHKey(appKey, "app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line, "ssh-ed25519 ") || !strings.HasSuffix(line, " app") {
		t.Fatalf("authorized_keys line = %q", line)
	}
	if info, err := os.Stat(appKey); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode: %v %v", info, err)
	}
	if _, err := GenerateSSHKey(appKey, "app"); err == nil {
		t.Fatal("overwrote an existing key")
	}
	authorized, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	srv2 := startTestSSHServer(t, hostKey, authorized)
	known := filepath.Join(t.TempDir(), "kh")
	paths := SSHPaths{KnownHostsPath: known, IdentityFiles: []string{appKey}, DisableConfig: true}
	stream, err := dialSSH("u@"+srv2.addr, SSHOptions{Paths: paths, DisableAgent: true, ConfirmHost: acceptAll})
	if err != nil {
		t.Fatalf("custom key: %v", err)
	}
	stream.Close()
	// The home key is not tried when identities are given, so srv rejects it.
	if _, err := dialSSH("u@"+srv.addr, SSHOptions{Paths: paths, DisableAgent: true, ConfirmHost: acceptAll}); err == nil {
		t.Fatal("authenticated with an unauthorized key")
	}
	// The default key in the temp HOME works.
	stream, err = dialSSH("u@"+srv.addr, SSHOptions{DisableAgent: true, ConfirmHost: acceptAll})
	if err != nil {
		t.Fatalf("default key: %v", err)
	}
	stream.Close()
}

func TestBuiltinSSHEncryptedKey(t *testing.T) {
	env := newSSHTestEnv(t)
	_, priv := newTestSigner(t)
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "enc", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	enc := filepath.Join(t.TempDir(), "enc")
	if err := os.WriteFile(enc, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	signer, _ := ssh.NewSignerFromKey(priv)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, signer.PublicKey())
	paths := SSHPaths{IdentityFiles: []string{enc}, DisableConfig: true}
	_ = env
	_, err = dialSSH("u@"+srv.addr, SSHOptions{Paths: paths, DisableAgent: true, ConfirmHost: acceptAll})
	if err == nil || !strings.Contains(err.Error(), "passphrase") {
		t.Fatalf("err = %v, want a passphrase explanation", err)
	}
	stream, err := dialSSH("u@"+srv.addr, SSHOptions{
		Paths: paths, DisableAgent: true, ConfirmHost: acceptAll,
		Passphrase: func(string) ([]byte, error) { return []byte("secret"), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	stream.Close()
}

func TestParseSSHHost(t *testing.T) {
	cases := []struct {
		in   string
		want sshTarget
	}{
		{"host", sshTarget{hostname: "host"}},
		{"me@host", sshTarget{user: "me", hostname: "host"}},
		{"host:2222", sshTarget{hostname: "host", port: "2222"}},
		{"me@host:2222", sshTarget{user: "me", hostname: "host", port: "2222"}},
		{"me@[::1]:2200", sshTarget{user: "me", hostname: "::1", port: "2200"}},
		{"::1", sshTarget{hostname: "::1"}},
	}
	for _, c := range cases {
		got, err := parseSSHHost(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseSSHHost(%q) = %+v %v, want %+v", c.in, got, err, c.want)
		}
	}
	if _, err := parseSSHHost("-oFoo=bar"); err == nil {
		t.Error("accepted an option as host")
	}
}

func TestResolveSSHTargetFromConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `Host work
  HostName work.example.com
  User alice
  Port 2022
  IdentityFile ~/.ssh/work_key

Host *
  User fallback
`
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveSSHTarget("work", SSHPaths{})
	if err != nil {
		t.Fatal(err)
	}
	if got.hostname != "work.example.com" || got.user != "alice" || got.port != "2022" {
		t.Fatalf("resolved %+v", got)
	}
	if len(got.identities) == 0 || got.identities[0] != filepath.Join(home, ".ssh", "work_key") {
		t.Fatalf("identities = %v", got.identities)
	}
	if !strings.HasSuffix(got.identities[len(got.identities)-1], "id_rsa") {
		t.Fatalf("default identities missing: %v", got.identities)
	}
	// The spec wins over the file.
	got, _ = resolveSSHTarget("bob@work:99", SSHPaths{})
	if got.user != "bob" || got.port != "99" || got.hostname != "work.example.com" {
		t.Fatalf("resolved %+v", got)
	}
	// A host the file does not mention gets the wildcard user and port 22.
	got, _ = resolveSSHTarget("other", SSHPaths{})
	if got.user != "fallback" || got.port != "22" || got.hostname != "other" {
		t.Fatalf("resolved %+v", got)
	}
	// DisableConfig ignores the file.
	got, _ = resolveSSHTarget("work", SSHPaths{DisableConfig: true, IdentityFiles: []string{}})
	if got.hostname != "work" || len(got.identities) != 0 {
		t.Fatalf("resolved %+v", got)
	}
}

// blackholeConn can be told to swallow everything the peer sends.
type blackholeConn struct {
	net.Conn
	mu   sync.Mutex
	dead bool
}

func (c *blackholeConn) Read(p []byte) (int, error) {
	for {
		n, err := c.Conn.Read(p)
		c.mu.Lock()
		dead := c.dead
		c.mu.Unlock()
		if err != nil || !dead {
			return n, err
		}
	}
}

func TestBuiltinSSHKeepaliveDetectsDeadLink(t *testing.T) {
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())
	var bh *blackholeConn
	opts := SSHOptions{
		DisableAgent: true, ConfirmHost: acceptAll,
		KeepaliveInterval: 50 * time.Millisecond, KeepaliveMisses: 2,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			bh = &blackholeConn{Conn: c}
			return bh, err
		},
	}
	conn, err := dialSSH("u@"+srv.addr, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	bh.mu.Lock()
	bh.dead = true
	bh.mu.Unlock()
	select {
	case <-conn.done:
	case <-time.After(5 * time.Second):
		t.Fatal("dead link not detected")
	}
}

func TestBuiltinSSHConnectTimeout(t *testing.T) {
	env := newSSHTestEnv(t)
	_ = env
	// A listener that accepts and never speaks SSH.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	start := time.Now()
	_, err = dialSSH("u@"+ln.Addr().String(), SSHOptions{DisableAgent: true, ConfirmHost: acceptAll, ConnectTimeout: 100 * time.Millisecond})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

// passwordServerConfig accepts the password hunter2, asked by password or
// keyboard-interactive authentication.
func passwordServerConfig(interactive bool) *ssh.ServerConfig {
	check := func(pass string) (*ssh.Permissions, error) {
		if pass != "hunter2" {
			return nil, os.ErrPermission
		}
		return &ssh.Permissions{}, nil
	}
	if !interactive {
		return &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			return check(string(pass))
		}}
	}
	return &ssh.ServerConfig{KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
		answers, err := challenge("", "", []string{"Password: "}, []bool{false})
		if err != nil {
			return nil, err
		}
		if len(answers) != 1 {
			return nil, os.ErrPermission
		}
		return check(answers[0])
	}}
}

func TestBuiltinSSHPasswordAuth(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		name := "password"
		if interactive {
			name = "keyboard-interactive"
		}
		t.Run(name, func(t *testing.T) {
			newSSHTestEnv(t)
			cfg := passwordServerConfig(interactive)
			hostKey, _ := newTestSigner(t)
			srv := startTestSSHServerConfig(t, hostKey, cfg)
			paths := SSHPaths{IdentityFiles: []string{}, DisableConfig: true}

			asked := 0
			stream, err := dialSSH("u@"+srv.addr, SSHOptions{
				Paths: paths, DisableAgent: true, ConfirmHost: acceptAll,
				Password: func(user, host string) (string, error) {
					asked++
					if user != "u" || host != "127.0.0.1" {
						t.Errorf("asked for %s@%s", user, host)
					}
					return "hunter2", nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			stream.Close()
			if asked != 1 {
				t.Fatalf("password asked %d times, want 1", asked)
			}

			asked = 0
			_, err = dialSSH("u@"+srv.addr, SSHOptions{
				Paths: paths, DisableAgent: true, ConfirmHost: acceptAll,
				Password: func(string, string) (string, error) { asked++; return "wrong", nil },
			})
			if err == nil || !strings.Contains(err.Error(), "unable to authenticate") {
				t.Fatalf("wrong password: err = %v", err)
			}
			if asked != 1 {
				t.Fatalf("wrong password asked %d times, want 1", asked)
			}

			// Without a callback there is no password login at all.
			_, err = dialSSH("u@"+srv.addr, SSHOptions{Paths: paths, DisableAgent: true, ConfirmHost: acceptAll})
			if err == nil {
				t.Fatal("login without credentials succeeded")
			}
		})
	}
}

// Answering a question slowly is not a timeout.
func TestBuiltinSSHSlowAnswerIsNotATimeout(t *testing.T) {
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())
	opts := SSHOptions{
		DisableAgent: true, ConnectTimeout: 80 * time.Millisecond,
		ConfirmHost: func(string, ssh.PublicKey) (bool, error) {
			time.Sleep(200 * time.Millisecond)
			return true, nil
		},
	}
	stream, err := dialSSH("tester@"+srv.addr, opts)
	if err != nil {
		t.Fatalf("a slow answer timed out: %v", err)
	}
	stream.Close()
}

// Your ssh, through lam's shared connection: the first connection leaves a
// master behind, which forwards the host's server socket here; the next
// connection goes through it, and none waits on the master, which outlives
// them in the background.
func TestManagedSSHSharesOneConnection(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	env := newSSHTestEnv(t)
	hostKey, _ := newTestSigner(t)
	srv := startTestSSHServer(t, hostKey, env.signer.PublicKey())
	t.Setenv("HOME", env.home)
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	srv.socket.Store(otherServer(t))
	host, port := splitHostPortForTest(t, srv.addr)
	cfg := fmt.Sprintf("Host lamtest\n  HostName %s\n  Port %s\n  User tester\n  IdentityFile %s\n  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n  PasswordAuthentication no\n",
		host, port, env.keyPath, filepath.Join(env.home, ".ssh", "known_hosts"))
	if err := os.WriteFile(filepath.Join(env.home, ".ssh", "config"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := managedSSHArgs()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // the master would otherwise stay its ten minutes
		_ = exec.Command("ssh", append(args, "-O", "exit", "lamtest")...).Run()
	})
	for i := range 2 {
		start := time.Now()
		link, err := connectRemote("lamtest", func() {})
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		if err := link.Create("fwd", t.TempDir(), "sleep 60"); err != nil {
			t.Fatalf("connection %d does not answer: %v", i+1, err)
		}
		if s := findSession(t, link.lamClient, "fwd"); s.Host != "lamtest" {
			t.Fatalf("listed %+v", s)
		}
		killAndWait(t, link.lamClient, "fwd")
		done := make(chan struct{})
		go func() { link.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("closing connection %d waited on the master", i+1)
		}
		t.Logf("connection %d took %v", i+1, time.Since(start))
	}
	if err := exec.Command("ssh", append(args, "-O", "check", "lamtest")...).Run(); err != nil {
		t.Fatalf("no shared master left: %v", err)
	}
}

func splitHostPortForTest(t *testing.T, addr string) (host, port string) {
	t.Helper()
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[:i], addr[i+1:]
		}
	}
	t.Fatalf("no port in %q", addr)
	return "", ""
}

// The ssh used is the one the login shell finds first, not the first on
// lam's own PATH: a window started from the desktop has a shorter PATH.
func TestSSHBinaryComesFromTheLoginShell(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "mine")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mine, "ssh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shell := filepath.Join(dir, "shell")
	script := "#!/bin/sh\nPATH=" + mine + ":/usr/bin:/bin\neval \"$2\"\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	sshBinaryOnce, sshBinaryPath = sync.Once{}, ""
	t.Cleanup(func() { sshBinaryOnce, sshBinaryPath = sync.Once{}, "" })
	got, err := sshBinary()
	if err != nil || got != filepath.Join(mine, "ssh") {
		t.Fatalf("sshBinary() = %q, %v; want the login shell's", got, err)
	}
	if !strings.Contains(sshLoginCommand("box"), "'"+filepath.Join(mine, "ssh")+"'") {
		t.Errorf("the login pane runs another ssh: %s", sshLoginCommand("box"))
	}
}
