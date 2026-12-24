package app

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

// gitBranch is the branch checked out in the repository dir is in, a short
// commit when none is, or "" outside of one. It reads git's own files: this
// is asked for every session, every few seconds.
func gitBranch(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for {
		p := filepath.Join(dir, ".git")
		if st, err := os.Stat(p); err == nil {
			if !st.IsDir() { // a worktree or a submodule: a file that says where it is
				to, ok := strings.CutPrefix(readShort(p), "gitdir: ")
				if !ok {
					return ""
				}
				if p = to; !filepath.IsAbs(p) {
					p = filepath.Join(dir, p)
				}
			}
			return headBranch(readShort(filepath.Join(p, "HEAD")))
		}
		up := filepath.Dir(dir)
		if up == dir {
			return ""
		}
		dir = up
	}
}

// headBranch is what a HEAD file says is checked out.
func headBranch(head string) string {
	if ref, ok := strings.CutPrefix(head, "ref: "); ok {
		return cleanLine(strings.TrimPrefix(ref, "refs/heads/"))
	}
	if len(head) >= 40 && strings.Trim(head, "0123456789abcdef") == "" {
		return head[:7]
	}
	return ""
}

// cleanLine drops what could not be drawn on one line.
func cleanLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// readShort is a small file's text without the space around it.
func readShort(p string) string {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "" // a pipe would never end
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 4096))
	return strings.TrimSpace(string(b))
}
