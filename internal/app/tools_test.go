package app

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSavingKeepsWhatOthersWrote(t *testing.T) {
	for name, c := range map[string]*lamClient{"here": localClient, "host": remoteTestClient(t, false)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file, link, twin := filepath.Join(dir, "a.sh"), filepath.Join(dir, "link"), filepath.Join(dir, "twin")
			putFile(t, file, "one\n")
			if os.Chmod(file, 0o750) != nil || os.Symlink("a.sh", link) != nil {
				t.Fatal("cannot set up")
			}
			save := func(path, base, text string) writeFileAnswer {
				t.Helper()
				a, err := c.WriteFile(writeFileRequest{Path: path, Base: base}, []byte(text))
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			is := func(path, want string) {
				t.Helper()
				if got, _ := os.ReadFile(path); string(got) != want {
					t.Fatalf("%s holds %q, not %q", path, got, want)
				}
			}
			if a := save(link, textHash([]byte("one\n")), "two\n\x00é"); a.Conflict || a.Info.Path != link || a.Info.Size != 7 {
				t.Errorf("saved as %+v", a)
			}
			is(file, "two\n\x00é")
			st, _ := os.Lstat(link)
			if to, _ := os.Stat(file); st.Mode()&os.ModeSymlink == 0 || to.Mode().Perm() != 0o750 {
				t.Error("the link or the mode is gone")
			}
			if a := save(file, textHash([]byte("one\n")), "mine"); !a.Conflict {
				t.Error("a newer file was overwritten")
			}
			is(file, "two\n\x00é")
			if a := save(file, "x", "two\n\x00é"); a.Conflict {
				t.Error("the same text is no conflict")
			}
			if os.Link(file, twin) != nil {
				t.Skip("no hard links")
			}
			save(file, textHash([]byte("two\n\x00é")), "3")
			is(twin, "3")
			os.Remove(file)
			if a := save(file, textHash([]byte("3")), "4"); !a.Conflict {
				t.Error("a deleted file came back unasked")
			}
			save(file, "", "new")
			is(file, "new")
			if os.Chmod(file, 0o400) != nil {
				t.Fatal("chmod")
			}
			if _, err := c.WriteFile(writeFileRequest{Path: file, Force: true}, []byte("no")); err == nil && os.Geteuid() != 0 {
				t.Error("a read-only file was written")
			}
			left, _ := filepath.Glob(filepath.Join(dir, ".*.tmp"))
			if len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

func TestToolsOfAMachine(t *testing.T) {
	for name, c := range map[string]*lamClient{"here": localClient, "host": remoteTestClient(t, false)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			putFile(t, filepath.Join(dir, "p", "go.mod"), "")
			putFile(t, filepath.Join(dir, "p", "a", "b", "x.go"), "")
			f, err := c.FindTools(findToolsRequest{File: filepath.Join(dir, "p", "a", "b", "x.go"), Names: []string{"sh", "no-such-tool"}, Markers: []string{"go.mod"}})
			if err != nil || strings.Join(f.Names, " ") != "sh" || f.Root != filepath.Join(dir, "p") {
				t.Errorf("found %+v, %v", f, err)
			}
			home := filepath.Join(dir, "home")
			putFile(t, filepath.Join(home, ".git"), "")
			putFile(t, filepath.Join(home, "notes", "a.md"), "")
			t.Setenv("HOME", home)
			if f, err := c.FindTools(findToolsRequest{File: filepath.Join(home, "notes", "a.md")}); err != nil || f.Root != filepath.Join(home, "notes") {
				t.Errorf("a home folder is taken for a project: %+v, %v", f, err)
			}
			res, err := c.RunTool(toolRequest{Argv: []string{"sh", "-c", "tr a-z A-Z; pwd; echo bad >&2; exit 3"}, Dir: dir}, []byte("in\n"))
			if err != nil || !strings.HasPrefix(res.Out, "IN\n") || res.Err != "bad\n" || res.Code != 3 {
				t.Errorf("ran as %+v, %v", res, err)
			}
			if _, err := c.RunTool(toolRequest{Argv: []string{"no-such-tool"}}, nil); err == nil {
				t.Error("a missing tool ran")
			}
			if _, err := c.StartTool(toolRequest{Argv: []string{"no-such-tool"}}); err == nil {
				t.Error("a missing server started")
			}
			p, err := c.StartTool(toolRequest{Argv: []string{"sh", "-c", "echo $$; cat; sleep 60"}, Dir: dir})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(p, "hello\n"); err != nil {
				t.Fatal(err)
			}
			var got strings.Builder
			b := make([]byte, 64)
			for strings.Count(got.String(), "\n") < 2 {
				n, err := p.Read(b)
				if err != nil {
					t.Fatal(err)
				}
				got.Write(b[:n])
			}
			pid, said, _ := strings.Cut(got.String(), "\n")
			if said != "hello\n" {
				t.Errorf("said %q", said)
			}
			p.Close()
			// It sleeps on: it is stopped all the same.
			for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat("/proc/" + pid); err != nil {
					break
				}
				if time.Now().After(end) {
					t.Fatal("the program stayed")
				}
			}
		})
	}
}

func TestAnOldHostEditsNothing(t *testing.T) {
	c := remoteTestClient(t, true)
	if _, err := c.WriteFile(writeFileRequest{Path: "/x"}, nil); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("it says %v", err)
	}
}
