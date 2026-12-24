package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// The window's editor saves files on the machine they are on. Agents change
// the same files, so a save names what it was made from, and one made from
// anything but what the file holds now is refused: the editor then asks.

// maxEditSize is the longest text that is edited; a longer one is only shown.
const maxEditSize = 2 << 20

// writeFileRequest comes before the new text and a newline.
type writeFileRequest struct {
	Path  string `json:"path"`
	Base  string `json:"base,omitempty"`  // textHash of what was edited; "" for a file that is not there
	Force bool   `json:"force,omitempty"` // whatever the file holds
}

type writeFileAnswer struct {
	Info     fileInfo `json:"info"`
	Conflict bool     `json:"conflict,omitempty"` // nothing was written: the file is not what was edited
}

func textHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// writeFile puts data in a file, unless the file changed since it was read.
func writeFile(r writeFileRequest, data []byte) (writeFileAnswer, error) {
	var a writeFileAnswer
	if !filepath.IsAbs(r.Path) {
		return a, errors.New("the path must be absolute")
	}
	if len(data) > maxFramePayload/2 {
		return a, errors.New("the text is too long to save")
	}
	path := filepath.Clean(r.Path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // a link stays one
	}
	st, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if r.Base != "" && !r.Force {
			a.Conflict = true
			return a, nil
		}
		if err := writeFileAtomic(path, data, 0o644); err != nil {
			return a, err
		}
	case err != nil:
		return a, err
	case !st.Mode().IsRegular():
		return a, fmt.Errorf("%s: %w", r.Path, errNotRegular)
	default:
		now, err := os.ReadFile(path)
		if err != nil {
			return a, err
		}
		if bytes.Equal(now, data) {
			break // saved already: the answer to it was lost
		}
		if textHash(now) != r.Base && !r.Force {
			a.Conflict = true
			break
		}
		if err := replaceFile(path, data, st); err != nil {
			return a, err
		}
	}
	a.Info, err = statInfo(path)
	a.Info.Path = filepath.Clean(r.Path)
	return a, err
}

// replaceFile gives a file new content, keeping what else it is: a file with
// other names or another owner, or in a folder that cannot be written, is
// written in place, and any other replaced whole.
func replaceFile(path string, data []byte, st os.FileInfo) error {
	// A file made read only is meant to stay as it is, though its folder would
	// let another take its place.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	sys, ok := st.Sys().(*syscall.Stat_t)
	if ok && sys.Nlink == 1 && int(sys.Uid) == os.Geteuid() && int(sys.Gid) == os.Getegid() {
		if writeFileAtomic(path, data, st.Mode().Perm()) == nil {
			return nil
		}
	}
	if _, err := f.WriteAt(data, 0); err != nil {
		return err
	}
	if err := f.Truncate(int64(len(data))); err != nil {
		return err
	}
	return f.Sync()
}

func answerWriteFile(payload []byte) ([]byte, error) {
	var r writeFileRequest
	data, err := cutRequest(payload, &r)
	if err != nil {
		return nil, err
	}
	a, err := writeFile(r, data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(a)
}

// cutRequest reads a request that comes before a newline and some data.
func cutRequest(payload []byte, r any) (data []byte, err error) {
	head, data, ok := bytes.Cut(payload, []byte{'\n'})
	if !ok {
		return nil, errors.New("half a request")
	}
	return data, json.Unmarshal(head, r)
}

func joinRequest(r any, data []byte) ([]byte, error) {
	head, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return append(append(head, '\n'), data...), nil
}

// WriteFile saves a file there.
func (c *lamClient) WriteFile(r writeFileRequest, data []byte) (a writeFileAnswer, err error) {
	payload, err := joinRequest(r, data)
	if err != nil {
		return a, err
	}
	resp, err := c.askFilesRaw(reqWriteFile, payload)
	if err == nil {
		err = json.Unmarshal(resp, &a)
	}
	return a, err
}
