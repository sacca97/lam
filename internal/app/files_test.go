package app

import (
	"bytes"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// remoteTestClient talks to a server over pipes, as a host's client does.
func remoteTestClient(t *testing.T, old bool) *lamClient {
	t.Helper()
	return &lamClient{host: "box", dial: func(time.Duration) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			_ = b.SetDeadline(time.Now().Add(10 * time.Second))
			typ, payload, err := readRawFrame(b)
			if err != nil {
				return
			}
			req := request(typ)
			if req == reqHello {
				_ = writeFrame(b, answerOK, []byte(`{"pid":1}`))
				return
			}
			if old {
				return // hangs up on what it does not know
			}
			if req == reqStartTool {
				testServer(t, 0).tool(b, payload)
				return
			}
			resp, err := answerAboutFiles(req, payload)
			if err != nil {
				_ = writeFrame(b, answerFailed, []byte(err.Error()))
				return
			}
			_ = writeFrame(b, answerOK, resp)
		}()
		return a, nil
	}}
}

func putFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFilesOfAHost(t *testing.T) {
	repo := t.TempDir()
	putFile(t, filepath.Join(repo, ".git", "HEAD"), "ref")
	putFile(t, filepath.Join(repo, "docs", "plan.md"), "# plan")
	putFile(t, filepath.Join(repo, "src", "deep", "a.go"), "package a")
	big := strings.Repeat("0123456789abcde\n", 3*fileChunk/16) // ends on a piece's edge
	putFile(t, filepath.Join(repo, "big.log"), big)
	if err := os.Symlink(filepath.Join(repo, "docs"), filepath.Join(repo, "Link")); err != nil {
		t.Fatal(err)
	}
	c := remoteTestClient(t, false)

	// From a folder below, a path is found from the top of the repository.
	info, err := c.StatPath("docs/plan.md", "", filepath.Join(repo, "src", "deep"))
	if err != nil || info.Path != filepath.Join(repo, "docs", "plan.md") || info.Dir || info.Size != 6 {
		t.Errorf("found %+v, %v", info, err)
	}
	if _, err := c.StatPath("no/such.go", repo); err == nil {
		t.Error("found a file that is not there")
	}

	list, err := c.ListDir(repo, false)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list.Entries {
		names = append(names, e.Name)
	}
	if got := strings.Join(names, " "); got != "docs Link src big.log" || !list.Entries[1].Dir || !list.Entries[1].Link {
		t.Errorf("listed %q %+v", got, list.Entries)
	}
	if all, _ := c.ListDir(repo, true); len(all.Entries) != 5 {
		t.Errorf("with hidden files %+v", all.Entries)
	}

	var whole, start bytes.Buffer
	if _, err := c.CopyFile(&whole, filepath.Join(repo, "big.log"), 0); err != nil || whole.String() != big {
		t.Errorf("copied %d bytes of %d, %v", whole.Len(), len(big), err)
	}
	if info, err := c.CopyFile(&start, filepath.Join(repo, "big.log"), fileChunk+10); err != nil || start.String() != big[:fileChunk+10] || info.Size != int64(len(big)) {
		t.Errorf("the start is %d bytes, %+v, %v", start.Len(), info, err)
	}

	down := filepath.Join(t.TempDir(), "Downloads")
	for _, want := range []string{"big.log", "big (1).log"} {
		got, err := c.downloadFile(filepath.Join(repo, "big.log"), down)
		if err != nil || got != filepath.Join(down, want) {
			t.Errorf("downloaded to %q, %v, want %s", got, err, want)
		}
	}
	if left, _ := os.ReadDir(down); len(left) != 2 {
		t.Errorf("the downloads hold %v", left)
	}
}

// A pipe would hang whoever opened it.
func TestOnlyRegularFilesAreRead(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skip(err)
	}
	if _, _, err := readFilePiece(readFileRequest{Path: pipe}); !errors.Is(err, errNotRegular) {
		t.Errorf("reading a pipe: %v", err)
	}
	if _, _, err := readFilePiece(readFileRequest{Path: dir}); err == nil {
		t.Error("read a folder")
	}
	if _, err := statPath(statPathRequest{Path: "gone", Bases: []string{dir}}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
}

func TestAnOldHostIsToldToUpdate(t *testing.T) {
	_, err := remoteTestClient(t, true).ListDir("/", false)
	var old errOldServer
	if !errors.As(err, &old) || !strings.Contains(err.Error(), "box") {
		t.Errorf("an old host: %v", err)
	}
}

func TestSplitPathLine(t *testing.T) {
	for tok, want := range map[string]struct {
		path string
		line int
	}{
		"gui.go": {"gui.go", 0}, "gui.go:42": {"gui.go", 42}, "a/b.go:42:7": {"a/b.go", 42},
		"b.go#L9": {"b.go", 9}, "b.go#L9-L12": {"b.go", 9}, "a:b": {"a:b", 0},
	} {
		if p, l := splitPathLine(tok); p != want.path || l != want.line {
			t.Errorf("%q is %q line %d", tok, p, l)
		}
	}
}

func TestFindBelow(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"a/b/files.go", "a/.git/only.go", "node_modules/x/dep.go"} {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if info, ok := findBelow(dir, "b/files.go"); !ok || info.Path != filepath.Join(dir, "a/b/files.go") {
		t.Errorf("found %+v %v", info, ok)
	}
	for _, p := range []string{"only.go", "dep.go", "none.go"} {
		if info, ok := findBelow(dir, p); ok {
			t.Errorf("%s found at %s", p, info.Path)
		}
	}
}

func TestRenameNewOverwritesNothing(t *testing.T) {
	dir := t.TempDir()
	from, taken, free := filepath.Join(dir, "tmp"), filepath.Join(dir, "taken"), filepath.Join(dir, "free")
	putFile(t, from, "new")
	putFile(t, taken, "old")
	if err := renameNew(from, taken); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a taken name gives %v", err)
	}
	if err := renameNew(from, free); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{taken: "old", free: "new"} {
		if got, _ := os.ReadFile(name); string(got) != want {
			t.Errorf("%s holds %q", name, got)
		}
	}
	if err := renameNew(filepath.Join(dir, "gone"), filepath.Join(dir, "x")); err == nil || fileExists(filepath.Join(dir, "x")) {
		t.Errorf("a failed rename gives %v, or leaves an empty file", err)
	}
}
