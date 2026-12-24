package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitBranch(t *testing.T) {
	root := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("repo/.git/HEAD", "ref: refs/heads/feature/one\n")
	write("repo/a/b/file", "")
	write("tree/.git", "gitdir: ../repo/.git/worktrees/tree\n")
	write("repo/.git/worktrees/tree/HEAD", "ref: refs/heads/two\n")
	write("loose/.git/HEAD", strings.Repeat("0a1b", 10)+"\n")
	write("broken/.git/HEAD", "nonsense")
	write("odd/.git", "nonsense")
	for dir, want := range map[string]string{
		"repo": "feature/one", "repo/a/b": "feature/one", "repo/gone": "feature/one",
		"tree": "two", "loose": "0a1b0a1", "broken": "", "odd": "",
	} {
		if got := gitBranch(filepath.Join(root, dir)); got != want {
			t.Errorf("%s: %q, want %q", dir, got, want)
		}
	}
	if got := gitBranch("repo"); got != "" {
		t.Errorf("relative: %q", got)
	}
}
