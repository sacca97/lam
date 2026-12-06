package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCompareRelease(t *testing.T) {
	cases := []struct {
		a, b  string
		order int
		ok    bool
	}{
		{"v1.2.3", "v1.2.4", -1, true},
		{"v1.10.0", "v1.9.9", 1, true},
		{"1.0.0", "v1.0.0", 0, true},
		{"dev", "v1.0.0", 0, false},
		{"v1.0.0-3-gabc-dirty", "v1.0.0", 0, false},
	}
	for _, c := range cases {
		if order, ok := compareRelease(c.a, c.b); order != c.order || ok != c.ok {
			t.Errorf("compareRelease(%q, %q) = %d, %v", c.a, c.b, order, ok)
		}
	}
}

func TestInstallReleaseVerifiesAndReplaces(t *testing.T) {
	binary := append([]byte{0x7f, 'E', 'L', 'F'}, "new-binary"...)
	sum := sha256.Sum256(binary)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bin":
			_, _ = w.Write(binary)
		case "/page":
			fmt.Fprint(w, "<html>not found</html>")
		}
	}))
	defer srv.Close()
	asset := func(path, digest string) release {
		return release{Tag: "v2.0.0", Assets: []releaseAsset{{Name: installAssetName(), URL: srv.URL + path, Digest: digest}}}
	}
	target := filepath.Join(t.TempDir(), "lam")
	writeTestFile(t, target, "old-binary")
	old := updateTarget
	updateTarget = func() (string, error) { return target, nil }
	defer func() { updateTarget = old }()

	for name, rel := range map[string]release{
		"bad digest":     asset("/bin", "sha256:0000"),
		"not executable": asset("/page", ""),
	} {
		if err := installRelease(rel); err == nil {
			t.Fatalf("%s was accepted", name)
		}
		if got, _ := os.ReadFile(target); string(got) != "old-binary" {
			t.Fatalf("executable changed despite %s: %q", name, got)
		}
	}
	if err := installRelease(asset("/bin", "sha256:"+hex.EncodeToString(sum[:]))); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(target); string(got) != string(binary) {
		t.Fatalf("executable = %q, want the new build", got)
	}
}

func TestInstallReleaseNeedsABuildForThisPlatform(t *testing.T) {
	if err := installRelease(release{Tag: "v2.0.0"}); err == nil {
		t.Fatal("a release with no assets was accepted")
	}
}

func makeTarGz(t *testing.T, entries []tar.Header, bodies map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		h.Size = int64(len(bodies[h.Name]))
		if h.Typeflag != tar.TypeReg { // only a file has a body
			h.Size = 0
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(bodies[h.Name])); err != nil {
				t.Fatal(err)
			}
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func appTarball(t *testing.T, body string) []byte {
	return makeTarGz(t, []tar.Header{
		{Name: "lam.app/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "lam.app/Contents/MacOS/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "lam.app/Contents/MacOS/lam", Typeflag: tar.TypeReg, Mode: 0o755},
	}, map[string]string{"lam.app/Contents/MacOS/lam": body})
}

func TestReplaceAppBundleSwapsTheApp(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "lam.app")
	writeTestFile(t, filepath.Join(bundle, "Contents", "MacOS", "lam"), "old")
	if err := replaceAppBundle(bundle, appTarball(t, "\xcf\xfa\xed\xfenew")); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(bundle, "Contents", "MacOS", "lam"))
	if string(got) != "\xcf\xfa\xed\xfenew" {
		t.Fatalf("executable = %q, want the new one", got)
	}
	if st, _ := os.Stat(filepath.Join(bundle, "Contents", "MacOS", "lam")); st.Mode()&0o111 == 0 {
		t.Fatal("the new executable lost its execute bit")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".lam-update-*")); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
}

func TestReplaceAppBundleKeepsTheOldAppOnABadDownload(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "lam.app")
	writeTestFile(t, filepath.Join(bundle, "Contents", "MacOS", "lam"), "old")
	empty := makeTarGz(t, []tar.Header{{Name: "lam.app/", Typeflag: tar.TypeDir, Mode: 0o755}}, nil)
	if err := replaceAppBundle(bundle, empty); err == nil {
		t.Fatal("an app without an executable was installed")
	}
	if err := replaceAppBundle(bundle, []byte("not a tarball")); err == nil {
		t.Fatal("garbage was installed")
	}
	got, _ := os.ReadFile(filepath.Join(bundle, "Contents", "MacOS", "lam"))
	if string(got) != "old" {
		t.Fatalf("the old app changed: %q", got)
	}
}

func TestExtractTarGzRefusesUnsafeEntries(t *testing.T) {
	for _, h := range []tar.Header{
		{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "/etc/evil", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "lam.app/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
	} {
		dest := t.TempDir()
		err := extractTarGz(makeTarGz(t, []tar.Header{h}, map[string]string{h.Name: "x"}), dest)
		if err == nil {
			t.Fatalf("%q was extracted", h.Name)
		}
		if _, statErr := os.Lstat(filepath.Join(filepath.Dir(dest), "evil")); statErr == nil {
			t.Fatal("a file escaped the destination")
		}
	}
}

func TestExtractTarGzIgnoresPaxGlobalHeaders(t *testing.T) {
	data := makeTarGz(t, []tar.Header{
		{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "abc"}},
		{Name: "lam.app/Contents/MacOS/lam", Typeflag: tar.TypeReg, Mode: 0o755},
	}, map[string]string{"lam.app/Contents/MacOS/lam": "x"})
	dest := t.TempDir()
	if err := extractTarGz(data, dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "lam.app", "Contents", "MacOS", "lam")); err != nil {
		t.Fatal(err)
	}
}

// writeTestFile writes an executable file and the directories above it.
func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}
