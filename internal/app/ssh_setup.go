package app

// Installing lam on an SSH host (`lam ssh setup HOST`, and the window's offer
// when a host has none). The release's executable for the host is downloaded
// and checked here, and sent over lam's shared connection, so the host needs
// neither curl nor a way to the internet, and nothing runs as root.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// hostAssetName is the release file for a host whose `uname -sm` said uname:
// the build without the window.
func hostAssetName(uname string) (string, error) {
	names := map[string]string{
		"Linux x86_64": "lam-linux-amd64", "Linux amd64": "lam-linux-amd64",
		"Linux aarch64": "lam-linux-arm64", "Linux arm64": "lam-linux-arm64",
		"Darwin arm64": "lam-darwin-arm64",
	}
	if name := names[strings.TrimSpace(uname)]; name != "" {
		return name, nil
	}
	return "", fmt.Errorf("there is no lam build for that machine (%s)", strings.TrimSpace(uname))
}

// releaseForHosts is the release to install on hosts: this lam's own, so the
// two speak one protocol, or the latest for a development build.
func releaseForHosts() (release, error) {
	if _, ok := compareRelease(version, version); ok {
		return fetchRelease(version)
	}
	return fetchRelease("")
}

// receiveLamCommand is run on the host with the executable, size bytes, as
// its input. It is put in place only once it is whole and runs there.
func receiveLamCommand(size int) string {
	return "sh -c " + shellQuote(fmt.Sprintf(`set -e
dir="$HOME/.local/bin"
mkdir -p "$dir"
tmp="$dir/.lam-setup.$$"
trap 'rm -f "$tmp"' EXIT
cat >"$tmp"
[ "$(wc -c <"$tmp")" -eq %d ] || { echo "the copy was cut short" >&2; exit 1; }
chmod 755 "$tmp"
"$tmp" --version >/dev/null
mv -f "$tmp" "$dir/lam"`, size))
}

// installLamOn installs lam on host and returns the release installed; a
// variable for tests.
var installLamOn = func(host string) (string, error) {
	managed, err := managedSSHArgs()
	if err != nil {
		return "", err
	}
	uname, err := runSSH(host, sshArgs(managed, host, "uname -sm"))
	if err != nil {
		return "", err
	}
	name, err := hostAssetName(uname)
	if err != nil {
		return "", err
	}
	r, err := releaseForHosts()
	if err != nil {
		return "", err
	}
	binary, err := downloadAsset(r, name)
	if err != nil {
		return "", err
	}
	if !looksExecutable(binary) {
		return "", fmt.Errorf("%s is not an executable: not installing it", name)
	}
	_, err = runSSHInput(host, sshArgs(managed, host, receiveLamCommand(len(binary))), bytes.NewReader(binary))
	return r.Tag, err
}

// sshSetupCmd is `lam ssh setup HOST`: it logs in, installs lam if the host
// has none, and checks that this lam can talk to it.
func sshSetupCmd(host string) error {
	if err := validateSSHHost(host); err != nil {
		return err
	}
	err := checkHostLam(host)
	if sshNeedsLogin(err) {
		login := exec.Command("sh", "-c", sshLoginCommand(host)) // ssh asks here, in the terminal
		login.Stdin, login.Stdout, login.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := login.Run(); err != nil {
			return fmt.Errorf("log in to %s: %w", host, err)
		}
		err = checkHostLam(host)
	}
	if hostLacksLam(err) {
		fmt.Printf("Installing lam on %s ...\n", host)
		tag, ierr := installLamOn(host)
		if ierr != nil {
			return ierr
		}
		fmt.Printf("Installed lam %s in ~/.local/bin there.\n", tag)
		err = checkHostLam(host)
	}
	if err != nil {
		return err
	}
	fmt.Printf("%s is ready: open it with `lam ssh %s`.\n", host, host)
	return nil
}

// checkHostLam starts the lam server on host if none runs, and checks that
// it speaks this lam's protocol.
func checkHostLam(host string) error {
	managed, err := managedSSHArgs()
	if err != nil {
		return err
	}
	out, err := runSSH(host, sshArgs(managed, host, remoteToolCommand("remote")))
	if err != nil {
		return err
	}
	socket, err := parseRemoteLine(out)
	if err == nil && socket == "" {
		err = errors.New("the lam there did not say where its server is")
	}
	return err
}
