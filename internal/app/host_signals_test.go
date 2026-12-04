package app

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestProgramTitle(t *testing.T) {
	for in, want := range map[string]string{
		"✳ Fix the login bug":    "Fix the login bug",
		"⠂ Run\tthe\x1b tests ": "Run the tests",
		"Claude Code":            "",
		"✳ Claude Code":          "",
		"":                       "",
	} {
		if got := programTitle(in); got != want {
			t.Errorf("programTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoticeWatcherReportsOnlyNewNotices(t *testing.T) {
	var w noticeWatcher
	t0 := time.Now()
	if fresh := w.update([]sessionInfo{{Name: "a", Notice: "old", NoticeAt: t0}}); len(fresh) != 0 {
		t.Fatalf("a notice there at first sight was reported: %v", fresh)
	}
	if fresh := w.update([]sessionInfo{{Name: "a", Notice: "old", NoticeAt: t0}}); len(fresh) != 0 {
		t.Fatalf("the same notice was reported again: %v", fresh)
	}
	fresh := w.update([]sessionInfo{{Name: "a", Notice: "done", NoticeAt: t0.Add(time.Second)}})
	if len(fresh) != 1 || fresh[0].Notice != "done" {
		t.Fatalf("the new notice was not reported: %v", fresh)
	}
}

// A program's title and desktop notification reach the session list, and
// the notification marks the session Done.
func TestHostReportsTitleAndNotification(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	name := fmt.Sprintf("lam-signals-%d", os.Getpid())
	t.Cleanup(func() { os.Remove(fmt.Sprintf("/tmp/claude-unread-%s", name)) })
	b := nativeBackend{}
	cmd := `printf '\033]0;✳ Fixing the login bug\007'; sleep 0.3; printf '\033]9;Turn complete\007'; sleep 30`
	if err := b.Create(name, t.TempDir(), cmd); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, name)
	var s sessionInfo
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		list, err := b.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range list {
			if x.Name == name {
				s = x
			}
		}
		if s.Notice != "" && s.Unread {
			break
		}
	}
	if s.Title != "Fixing the login bug" || s.Notice != "Turn complete" || !s.Unread || s.NoticeAt.IsZero() {
		t.Fatalf("session = title %q notice %q unread %v at %v", s.Title, s.Notice, s.Unread, s.NoticeAt)
	}
}
