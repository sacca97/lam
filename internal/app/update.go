package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// releasesURL is where `lam update` looks for builds. scripts/release.sh builds
// each platform and the release carries them as bare executables named
// lam-<os>-<arch>; GitHub records a SHA-256 digest for every asset.
var releasesURL = "https://api.github.com/repos/sacca97/lam/releases"

const maxReleaseDownload = 200 << 20

type releaseAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"` // "sha256:<hex>", computed by GitHub
}

type release struct {
	Tag    string         `json:"tag_name"`
	Assets []releaseAsset `json:"assets"`
}

// releaseAssetName is the executable of this platform in a release.
func releaseAssetName() string {
	return fmt.Sprintf("lam-%s-%s", runtime.GOOS, runtime.GOARCH)
}

// installAssetName is the release file that replaces this build: the one with
// the window when this build has it, so an update never takes the window away.
func installAssetName() string {
	if guiBuilt {
		return desktopAssetName()
	}
	return releaseAssetName()
}

// desktopAssetName is the build with the window: an executable on Linux, the
// whole app as a tarball on macOS.
func desktopAssetName() string {
	if runtime.GOOS == "darwin" {
		return fmt.Sprintf("lam-app-darwin-%s.tar.gz", runtime.GOARCH)
	}
	return releaseAssetName() + "-desktop"
}

func httpGet(url string, limit int64) ([]byte, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	req, err := http.NewRequest(http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "lam-update")
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", url, limit)
	}
	return data, nil
}

// fetchRelease reads the latest release, or the named one.
func fetchRelease(tag string) (release, error) {
	url := releasesURL + "/latest"
	if tag != "" {
		url = releasesURL + "/tags/" + neturl.PathEscape(tag)
	}
	data, err := httpGet(url, 4<<20)
	if err != nil {
		return release{}, fmt.Errorf("look up the release: %w", err)
	}
	var r release
	if err := json.Unmarshal(data, &r); err != nil || r.Tag == "" {
		return release{}, errors.New("unexpected reply from the release server")
	}
	return r, nil
}

// looksExecutable guards against installing an error page or a truncated
// download: it must start like an ELF or Mach-O file.
func looksExecutable(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	switch {
	case b[0] == 0x7f && b[1] == 'E' && b[2] == 'L' && b[3] == 'F':
		return true
	case b[0] == 0xcf && b[1] == 0xfa && b[2] == 0xed && b[3] == 0xfe: // 64-bit Mach-O
		return true
	}
	return false
}

// replaceExecutable swaps the file at path for binary. The new file is written
// beside the old one and renamed over it, so a running lam is not disturbed.
func replaceExecutable(path string, binary []byte) error {
	if err := writeFileAtomic(path, binary, 0o755); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

// updateTarget is the executable `lam update` replaces; a variable for tests.
var updateTarget = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// downloadAsset downloads the file called name of a release, checked against
// the digest GitHub recorded for it.
func downloadAsset(r release, name string) ([]byte, error) {
	i := slices.IndexFunc(r.Assets, func(a releaseAsset) bool { return a.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("release %s has no build called %s", r.Tag, name)
	}
	data, err := httpGet(r.Assets[i].URL, maxReleaseDownload)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	want, ok := strings.CutPrefix(r.Assets[i].Digest, "sha256:")
	if !ok {
		return nil, fmt.Errorf("release %s publishes no SHA-256 for %s: not installing it", r.Tag, name)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != strings.ToLower(want) {
		return nil, fmt.Errorf("checksum mismatch for %s: not installing it", name)
	}
	return data, nil
}

// installRelease downloads and installs the executable of a release for this
// platform.
func installRelease(r release) error {
	name := installAssetName()
	binary, err := downloadAsset(r, name)
	if err != nil {
		return err
	}
	target, err := updateTarget()
	if err != nil {
		return fmt.Errorf("find the lam executable: %w", err)
	}
	if strings.HasSuffix(name, ".tar.gz") {
		bundle := appBundleOf(target)
		if bundle == "" {
			return fmt.Errorf("lam is not running from lam.app (%s): reinstall with make install", target)
		}
		return replaceAppBundle(bundle, binary)
	}
	if !looksExecutable(binary) {
		return fmt.Errorf("%s is not an executable: not installing it", name)
	}
	return replaceExecutable(target, binary)
}

// appBundleOf is the lam.app that holds the executable at path, or "".
func appBundleOf(path string) string {
	if i := strings.Index(path, ".app/Contents/MacOS/"); i >= 0 {
		return path[:i+len(".app")]
	}
	return ""
}

// replaceAppBundle swaps the app at bundle for the one in the tarball. The new
// app is unpacked beside the old one and moved into place, so a failure leaves
// the old app where it was.
func replaceAppBundle(bundle string, tarball []byte) error {
	parent := filepath.Dir(bundle)
	staging, err := os.MkdirTemp(parent, ".lam-update-*")
	if err != nil {
		return fmt.Errorf("write next to %s: %w", bundle, err)
	}
	keepStaging := false
	defer func() {
		if !keepStaging {
			os.RemoveAll(staging)
		}
	}()
	if err := extractTarGz(tarball, staging); err != nil {
		return err
	}
	// The app in the download is called lam.app, whatever the installed one is called.
	fresh := filepath.Join(staging, "lam.app")
	exe := filepath.Join(fresh, "Contents", "MacOS", "lam")
	if st, err := os.Stat(exe); err != nil || st.IsDir() {
		return errors.New("the app in the download has no Contents/MacOS/lam: not installing it")
	}
	head := make([]byte, 4)
	if f, err := os.Open(exe); err == nil {
		_, _ = io.ReadFull(f, head)
		f.Close()
	}
	if !looksExecutable(head) {
		return errors.New("the app in the download does not hold an executable: not installing it")
	}
	old := filepath.Join(staging, "old.app")
	if err := os.Rename(bundle, old); err != nil {
		return err
	}
	if err := os.Rename(fresh, bundle); err != nil {
		if back := os.Rename(old, bundle); back != nil {
			// The only copy of the old app is in the staging folder: keep it.
			keepStaging = true
			return fmt.Errorf("%w; the previous app could not be put back and is in %s", err, old)
		}
		return err
	}
	return nil
}

// extractTarGz unpacks directories and regular files only, and nothing that
// would land outside dest.
func extractTarGz(data []byte, dest string) error {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("read the download: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the download: %w", err)
		}
		name := filepath.Clean(h.Name)
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("the download holds an unsafe path %q", h.Name)
		}
		path := filepath.Join(dest, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeTarFile(tr, h, path); err != nil {
				return err
			}
		case tar.TypeXGlobalHeader:
			// Metadata about the archive, not a file.
		default:
			// Links and devices have no place in the app.
			return fmt.Errorf("the download holds %q, which is not a plain file", h.Name)
		}
	}
}

// writeTarFile writes the archive's current file, which h describes, to path.
func writeTarFile(tr *tar.Reader, h *tar.Header, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(h.Mode)&0o777)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(tr, maxReleaseDownload+1))
	if err == nil && n > maxReleaseDownload {
		err = fmt.Errorf("%q is larger than %d bytes", h.Name, maxReleaseDownload)
	}
	if err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// updateCmd is `lam update [--check] [vX.Y.Z]`.
func updateCmd(args []string) error {
	check, tag := false, ""
	for _, arg := range args {
		switch {
		case arg == "--check":
			check = true
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown option %q", arg)
		case tag == "":
			tag = arg
		default:
			return errors.New("usage: lam update [--check] [version]")
		}
	}
	r, err := fetchRelease(tag)
	if err != nil {
		return err
	}
	if !wantsRelease(r, check, tag != "") {
		return nil
	}
	fmt.Printf("Updating lam %s -> %s ...\n", version, r.Tag)
	if err := installRelease(r); err != nil {
		return err
	}
	fmt.Printf("Updated to %s.\n", r.Tag)
	if msg := afterUpdate(); msg != "" {
		fmt.Println(msg)
	}
	fmt.Println("Restart open lam windows to use the new version there too.")
	return nil
}

// wantsRelease tells where the running lam stands against r and whether to
// install r: never with check, and only after asking to replace a development
// build or to go back to an older release named by its tag.
func wantsRelease(r release, check, pinned bool) bool {
	order, known := compareRelease(version, r.Tag)
	switch {
	case known && order == 0:
		fmt.Printf("lam %s is up to date.\n", version)
		return false
	case known && order > 0 && !pinned:
		fmt.Printf("lam %s is newer than the latest release (%s).\n", version, r.Tag)
		return false
	case check && !known:
		fmt.Printf("lam %s is a development build; the latest release is %s.\n", version, r.Tag)
		return false
	case check:
		fmt.Printf("lam %s is installed; %s is available. Run `lam update`.\n", version, r.Tag)
		return false
	case !known:
		return askYesNo(fmt.Sprintf("This is a development build (%s). Replace it with %s?", version, r.Tag))
	case order > 0:
		return askYesNo(fmt.Sprintf("lam %s is newer than %s. Install the older release?", version, r.Tag))
	}
	return true
}

// afterUpdate has the lam just installed take the session server over
// (nothing in the sessions restarts), or say how to restart it, and takes
// away the daemon service of an older lam. It returns what to tell the
// person, or "".
func afterUpdate() string {
	var notes []string
	if target, err := updateTarget(); err == nil {
		// This process is the old lam: the new one judges the server.
		out, _ := exec.Command(target, "server", "--upgrade").Output()
		if note := strings.TrimSpace(string(out)); note != "" {
			notes = append(notes, note)
		}
	}
	if removeOldDaemonService() {
		notes = append(notes, "Removed the old lam daemon service; the lam server does its work now.")
	}
	return strings.Join(notes, "\n")
}
