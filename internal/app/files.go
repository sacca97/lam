package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The window's preview and its file drawer read files on the machine a
// session runs on: this one's directly, a host's through its server. Nothing
// here writes (files_write.go does). The client can already type into a shell there, so what the
// account may read is not narrowed further.

const (
	fileChunk      = 512 << 10 // bytes read per request: a slow link sends one well within fileTimeout
	fileTimeout    = 60 * time.Second
	maxDirEntries  = 2000 // entries sent of one folder
	maxFileBases   = 8    // folders a relative path is looked for in
	maxRepoParents = 32
	maxFindDirs    = 5000
	findTime       = 2 * time.Second
)

// statPathRequest asks what Path is. A relative one is looked for in each of
// Bases, then in their parents up to the top of the repository, as programs
// name files from there.
type statPathRequest struct {
	Path  string   `json:"path"`
	Bases []string `json:"bases,omitempty"`
}

// fileInfo is a file or a folder found.
type fileInfo struct {
	Path     string `json:"path"` // absolute
	Dir      bool   `json:"dir,omitempty"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"` // unix nanoseconds
}

type listDirRequest struct {
	Path string `json:"path"`
	All  bool   `json:"all,omitempty"` // names starting with a dot too
}

type dirEntry struct {
	Name     string `json:"name"`
	Dir      bool   `json:"dir,omitempty"` // or a link to one
	Link     bool   `json:"link,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Modified int64  `json:"modified,omitempty"`
}

// dirListing is a folder's entries, folders first, then by name.
type dirListing struct {
	Path    string     `json:"path"`
	Entries []dirEntry `json:"entries"`
	More    int        `json:"more,omitempty"` // entries past maxDirEntries, left out
}

type readFileRequest struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
}

// errNotRegular keeps a pipe or a device from being opened: that can hang.
var errNotRegular = errors.New("not a regular file")

func statInfo(path string) (fileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileInfo{}, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return fileInfo{}, fmt.Errorf("%s: %w", path, errNotRegular)
	}
	return fileInfo{Path: path, Dir: info.IsDir(), Size: info.Size(), Modified: info.ModTime().UnixNano()}, nil
}

func statPath(r statPathRequest) (fileInfo, error) {
	path, err := expandHomePath(r.Path)
	if err != nil {
		return fileInfo{}, err
	}
	if path == "" {
		return fileInfo{}, errors.New("no path")
	}
	if filepath.IsAbs(path) {
		return statInfo(filepath.Clean(path))
	}
	for _, base := range r.Bases[:min(len(r.Bases), maxFileBases)] {
		if !filepath.IsAbs(base) {
			continue
		}
		for _, dir := range repoParents(filepath.Clean(base)) {
			info, err := statInfo(filepath.Join(dir, path))
			if err == nil || errors.Is(err, errNotRegular) {
				return info, err
			}
		}
	}
	for _, base := range r.Bases[:min(len(r.Bases), 2)] {
		if filepath.IsAbs(base) {
			if info, ok := findBelow(filepath.Clean(base), filepath.Clean(path)); ok {
				return info, nil
			}
		}
	}
	return fileInfo{}, fmt.Errorf("%s: %w", r.Path, fs.ErrNotExist)
}

// findBelow looks for a file named without the folders above it, as agents
// name one: the nearest to dir whose path ends with rel. It gives up on a
// big tree.
func findBelow(dir, rel string) (fileInfo, bool) {
	deadline := time.Now().Add(findTime)
	for queue, read := []string{dir}, 0; len(queue) > 0 && read < maxFindDirs && time.Now().Before(deadline); read++ {
		at := queue[0]
		queue = queue[1:]
		if at != dir {
			if info, err := statInfo(filepath.Join(at, rel)); err == nil {
				return info, true
			}
		}
		entries, _ := os.ReadDir(at)
		for _, e := range entries {
			if name := e.Name(); e.IsDir() && !strings.HasPrefix(name, ".") && name != "node_modules" {
				queue = append(queue, filepath.Join(at, name))
			}
		}
	}
	return fileInfo{}, false
}

// repoParents is dir and the folders above it up to the top of its
// repository; only dir when it is in none.
func repoParents(dir string) []string {
	dirs := []string{dir}
	for d := dir; len(dirs) < maxRepoParents; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return dirs
		}
		up := filepath.Dir(d)
		if up == d {
			break
		}
		d = up
		dirs = append(dirs, d)
	}
	return dirs[:1]
}

func listDir(r listDirRequest) (dirListing, error) {
	if !filepath.IsAbs(r.Path) {
		return dirListing{}, errors.New("the path must be absolute")
	}
	path := filepath.Clean(r.Path)
	entries, err := os.ReadDir(path)
	if err != nil {
		return dirListing{}, err
	}
	out := dirListing{Path: path, Entries: []dirEntry{}}
	for _, e := range entries {
		if !r.All && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		link := e.Type()&fs.ModeSymlink != 0
		d := dirEntry{Name: e.Name(), Dir: e.IsDir(), Link: link}
		if link { // whether it leads to a folder decides where it is listed
			if info, err := os.Stat(filepath.Join(path, e.Name())); err == nil {
				d.Dir = info.IsDir()
			}
		}
		out.Entries = append(out.Entries, d)
	}
	slices.SortFunc(out.Entries, func(a, b dirEntry) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	if n := len(out.Entries); n > maxDirEntries {
		out.Entries, out.More = out.Entries[:maxDirEntries], n-maxDirEntries
	}
	for i := range out.Entries {
		if info, err := os.Stat(filepath.Join(path, out.Entries[i].Name)); err == nil {
			out.Entries[i].Size, out.Entries[i].Modified = info.Size(), info.ModTime().UnixNano()
		}
	}
	return out, nil
}

// readFilePiece reads up to fileChunk bytes from an offset, and describes the
// whole file as it is then.
func readFilePiece(r readFileRequest) (fileInfo, []byte, error) {
	if !filepath.IsAbs(r.Path) {
		return fileInfo{}, nil, errors.New("the path must be absolute")
	}
	info, err := statInfo(filepath.Clean(r.Path))
	if err != nil {
		return info, nil, err
	}
	if info.Dir {
		return info, nil, fmt.Errorf("%s is a folder", info.Path)
	}
	f, err := os.Open(info.Path)
	if err != nil {
		return info, nil, err
	}
	defer f.Close()
	if r.Offset < 0 {
		return info, nil, errors.New("offset outside the file")
	}
	// Read to the end, not to the size: files in /proc say they are empty.
	data, err := io.ReadAll(io.NewSectionReader(f, r.Offset, fileChunk))
	return info, data, err
}

// answerAboutFiles serves the requests about files. A piece of a file comes
// after its description and a newline, as it is.
func answerAboutFiles(req request, payload []byte) ([]byte, error) {
	switch req { //nolint:exhaustive // the caller sends only these
	case reqStatPath:
		var r statPathRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		info, err := statPath(r)
		if err != nil {
			return nil, err
		}
		return json.Marshal(info)
	case reqListDir:
		var r listDirRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		list, err := listDir(r)
		if err != nil {
			return nil, err
		}
		return json.Marshal(list)
	case reqWriteFile:
		return answerWriteFile(payload)
	case reqFindTools, reqRunTool:
		return answerAboutTools(req, payload)
	case reqReadFile:
		var r readFileRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		info, data, err := readFilePiece(r)
		if err != nil {
			return nil, err
		}
		head, err := json.Marshal(info)
		if err != nil {
			return nil, err
		}
		return append(append(head, '\n'), data...), nil
	}
	return nil, fmt.Errorf("request %d is not about files", req)
}

// errOldServer is a host whose lam does not know the file requests.
type errOldServer struct{ host string }

func (e errOldServer) Error() string {
	return fmt.Sprintf("the lam on %s is too old for this: run `lam update` there", e.host)
}

// askFiles sends a file request. This machine's files are read here, whatever
// server runs. An older host hangs up on a request it does not know, which a
// lost link does too: only a host that still answers is told to update.
func (c *lamClient) askFiles(req request, r any) ([]byte, error) {
	payload, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return c.askFilesRaw(req, payload)
}

func (c *lamClient) askFilesRaw(req request, payload []byte) ([]byte, error) {
	if c.local() {
		return answerAboutFiles(req, payload)
	}
	resp, err := c.ask(req, payload, fileTimeout)
	if errors.Is(err, io.EOF) {
		if _, herr := c.hello(5 * time.Second); herr == nil {
			return nil, errOldServer{c.host}
		}
	}
	return resp, err
}

// StatPath finds a file or a folder there; a relative path in bases.
func (c *lamClient) StatPath(path string, bases ...string) (info fileInfo, err error) {
	resp, err := c.askFiles(reqStatPath, statPathRequest{Path: path, Bases: bases})
	if err == nil {
		err = json.Unmarshal(resp, &info)
	}
	return info, err
}

// ListDir lists a folder there.
func (c *lamClient) ListDir(path string, all bool) (list dirListing, err error) {
	resp, err := c.askFiles(reqListDir, listDirRequest{Path: path, All: all})
	if err == nil {
		err = json.Unmarshal(resp, &list)
	}
	return list, err
}

func (c *lamClient) readFilePiece(path string, offset int64) (info fileInfo, data []byte, err error) {
	resp, err := c.askFiles(reqReadFile, readFileRequest{Path: path, Offset: offset})
	if err != nil {
		return info, nil, err
	}
	head, data, ok := bytes.Cut(resp, []byte{'\n'})
	if !ok {
		return info, nil, errors.New("the lam server sent half an answer")
	}
	return info, data, json.Unmarshal(head, &info)
}

var errFileChanged = errors.New("the file changed while it was read")

// CopyFile writes a file there to w, up to limit bytes when that is not 0,
// and returns what it is. A file that changes meanwhile is an error, unless
// only its start was wanted.
func (c *lamClient) CopyFile(w io.Writer, path string, limit int64) (fileInfo, error) {
	var first fileInfo
	for at := int64(0); ; {
		info, data, err := c.readFilePiece(path, at)
		if err != nil {
			return info, err
		}
		if at == 0 {
			first = info
		}
		if limit == 0 && (info.Size != first.Size || info.Modified != first.Modified) {
			return info, errFileChanged
		}
		if limit > 0 && at+int64(len(data)) > limit {
			data = data[:limit-at]
		}
		if _, err := w.Write(data); err != nil {
			return info, err
		}
		at += int64(len(data))
		if len(data) < fileChunk || at == limit {
			if limit == 0 && at < first.Size {
				return first, errFileChanged
			}
			return first, nil
		}
	}
}

// downloadFile copies a file there into dir on this machine, under a name
// not taken yet, and returns its path.
func (c *lamClient) downloadFile(path, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".lam-download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // no longer there once it has its name
	_, err = c.CopyFile(tmp, path, 0)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" { // .bashrc
		stem, ext = base, ""
	}
	for n := 0; n < 1000; n++ {
		name := base
		if n > 0 {
			name = fmt.Sprintf("%s (%d)%s", stem, n, ext)
		}
		dst := filepath.Join(dir, name)
		// A link fails when the name is taken: nothing is ever overwritten.
		err = os.Link(tmp.Name(), dst)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			err = renameNew(tmp.Name(), dst) // no links there, as on exFAT
		}
		if err == nil {
			return dst, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", err
}

// renameNew renames a file to a name not taken yet: it takes the name with an
// empty file first, and replaces only that.
func renameNew(from, to string) error {
	f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_ = f.Close()
	if err := os.Rename(from, to); err != nil {
		_ = os.Remove(to)
		return err
	}
	return nil
}

// downloadsDir is the folder downloads go to.
func downloadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return os.TempDir()
	}
	return filepath.Join(home, "Downloads")
}

var pathLine = regexp.MustCompile(`^(.+?)(?::(\d{1,9})(?::\d+)?|#L(\d{1,9})(?:-L?\d+)?)$`)

// splitPathLine takes the line off a path as programs print it: gui.go:42,
// gui.go:42:7 or gui.go#L42. line is 0 when there is none.
func splitPathLine(tok string) (path string, line int) {
	if m := pathLine.FindStringSubmatch(tok); m != nil {
		for _, s := range m[2:] {
			if s != "" {
				_, _ = fmt.Sscan(s, &line)
				break
			}
		}
		return m[1], line
	}
	return tok, 0
}
