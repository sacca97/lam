package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestHostAssetName(t *testing.T) {
	for uname, want := range map[string]string{
		"Linux x86_64\n": "lam-linux-amd64", "Linux aarch64\n": "lam-linux-arm64", "Darwin arm64\n": "lam-darwin-arm64",
		"FreeBSD amd64\n": "", "Linux armv7l": "", "": "",
	} {
		if got, err := hostAssetName(uname); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v; want %q", uname, got, err, want)
		}
	}
}

// The program sent to a host is put in place only when it is whole and runs.
func TestReceiveLamCommand(t *testing.T) {
	home := t.TempDir()
	lam := filepath.Join(home, ".local", "bin", "lam")
	install := func(program string, size int) error {
		cmd := exec.Command("sh", "-c", receiveLamCommand(size))
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader(program)
		return cmd.Run()
	}
	good := "#!/bin/sh\necho lam v1\n"
	if err := install(good, len(good)); err != nil {
		t.Fatal(err)
	}
	broken := "#!/bin/sh\nexit 1\n"
	if install(good[:12], len(good)) == nil || install(broken, len(broken)) == nil {
		t.Error("a cut or broken program was installed")
	}
	if data, err := os.ReadFile(lam); err != nil || string(data) != good {
		t.Errorf("installed %q, %v", data, err)
	}
	if files, _ := os.ReadDir(filepath.Dir(lam)); len(files) != 1 {
		t.Errorf("left %v behind", files)
	}
}

// A host without lam is told from other failures, and gets the release's
// build for its system, after which its lam answers.
func TestInstallLamOnAHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the release here holds a Linux build only")
	}
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	home, dir := t.TempDir(), t.TempDir()
	// Plays ssh: it runs the command, its last argument, in the host's home.
	script := "#!/bin/sh\nfor c; do :; done\nHOME=" + shellQuote(home) + " PATH=/usr/bin:/bin exec sh -c \"$c\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sshBinaryOnce, sshBinaryPath = sync.Once{}, ""
	sshBinaryOnce.Do(func() { sshBinaryPath = filepath.Join(dir, "ssh") })
	t.Cleanup(func() { sshBinaryOnce, sshBinaryPath = sync.Once{}, "" })

	binary, err := os.ReadFile(os.Getenv("LAM_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bin" {
			_, _ = w.Write(binary)
			return
		}
		_ = json.NewEncoder(w).Encode(release{Tag: "v9.9.9", Assets: []releaseAsset{
			{Name: "lam-linux-" + runtime.GOARCH, URL: srv.URL + "/bin", Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(binary))}}})
	}))
	defer srv.Close()
	old := releasesURL
	releasesURL = srv.URL
	defer func() { releasesURL = old }()

	managed, err := managedSSHArgs()
	if err != nil {
		t.Fatal(err)
	}
	ask := func() (string, error) { return runSSH("box", sshArgs(managed, "box", remoteToolCommand("--version"))) }
	if _, err := ask(); !hostLacksLam(err) || !permanentLinkFailure(err) {
		t.Fatalf("a host without lam: %v", err)
	}
	if tag, err := installLamOn("box"); err != nil || tag != "v9.9.9" {
		t.Fatalf("install: %q, %v", tag, err)
	}
	if out, err := ask(); err != nil || !strings.HasPrefix(out, "lam ") {
		t.Fatalf("the installed lam says %q, %v", out, err)
	}
}
