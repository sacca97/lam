package app

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHostRefusesWholePasteWhenInputQueueIsFull(t *testing.T) {
	server, peer := net.Pipe()
	defer peer.Close()
	if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	cl := newHostClient(server)
	cl.send(hostFrame{typ: frameSnapshot})
	h := &hostSession{inWake: true, pasteReserved: maxPendingInput - 1}
	done := make(chan struct{})
	go func() {
		h.serve(cl)
		close(done)
	}()
	send := func(typ frameType, payload []byte) {
		t.Helper()
		if err := writeFrame(peer, typ, payload); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want frameType) {
		t.Helper()
		got, _, err := readFrame(peer)
		if got != want || err != nil {
			t.Fatalf("got frame %v, error %v, want %v", got, err, want)
		}
	}

	expect(frameSnapshot)
	const paste = "\x1b[200~text\x1b[201~"
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(paste)))
	send(framePasteStart, size[:])
	send(framePasteChunk, []byte(paste[:6]))
	send(framePasteChunk, []byte(paste[6:]))
	expect(frameInputRejected)
	send(frameInput, []byte("x"))
	h.inMu.Lock()
	h.pasteReserved -= maxPendingInput - 1
	h.inMu.Unlock()
	send(framePasteStart, size[:])
	send(framePasteChunk, []byte(paste[:6]))
	send(framePasteChunk, []byte(paste[6:]))
	peer.Close()
	<-done
	if got := string(h.inBuf); got != "x"+paste || h.pasteReserved != 0 {
		t.Fatalf("PTY queue got %q with %d bytes reserved, want only the next input and accepted paste", got, h.pasteReserved)
	}
}

// A rename moves the session, its unread mark and Claude's status report to
// the new name at once, and refuses a name another session has.
func TestServerRenameMovesTheSession(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	b := localClient
	oldName := fmt.Sprintf("rename-test-%d", time.Now().UnixNano())
	newName := oldName + "-renamed"
	if err := b.Create(oldName, t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	if err := b.Create("taken", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, "taken")
	oldStatus, newStatus := claudeStatusPath(oldName), claudeStatusPath(newName)
	if err := os.WriteFile(oldStatus, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(oldStatus)
	defer os.Remove(newStatus)

	if err := b.Rename(oldName, newName); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, b, newName)
	sessions, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	if hasSession(sessions, oldName) || !hasSession(sessions, newName) {
		t.Fatalf("after the rename the list is %v", sessions)
	}
	if s := findSession(t, b, newName); !s.Named {
		t.Error("a renamed session does not keep its name")
	}
	if _, err := os.Stat(oldStatus); !os.IsNotExist(err) {
		t.Errorf("old status report still exists: %v", err)
	}
	if _, err := os.Stat(newStatus); err != nil {
		t.Errorf("new status report is missing: %v", err)
	}
	if err := b.Rename(newName, "taken"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("rename to a taken name: %v, want already exists", err)
	}
	if err := b.Rename("nobody", "somebody"); !errors.Is(err, errNoSession) {
		t.Fatalf("rename of a missing session: %v", err)
	}
	if !hasSession(mustList(t, b), newName) {
		t.Fatal("a failed rename changed the session's name")
	}
}

func mustList(t *testing.T, b *lamClient) []sessionInfo {
	t.Helper()
	sessions, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	return sessions
}

func TestHostTerminalAnswersQueriesOnceWithDefaultColors(t *testing.T) {
	var replies []byte
	term, err := newHostTerminal(80, 24, func(data []byte) { replies = append(replies, data...) })
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()

	term.VTWrite([]byte("\x1b[c\x1b]10;?\x07\x1b]11;?\x07"))
	got := string(replies)
	for _, want := range []string{"\x1b[?62;22c", "\x1b]10;rgb:e5e5/e5e5/e5e5", "\x1b]11;rgb:0000/0000/0000"} {
		if !strings.Contains(got, want) {
			t.Errorf("replies %q lack %q", got, want)
		}
	}
	if strings.Count(got, "\x1b[?62;22c") != 1 {
		t.Errorf("device attributes answered %d times: %q", strings.Count(got, "\x1b[?62;22c"), got)
	}

	// Emoji sequences take two cells, as in the terminal showing them.
	term.VTWrite([]byte("\r\n⚠️|"))
	if x, _ := term.CursorX(); x != 3 {
		t.Errorf("cursor after a variation-selector emoji and a marker = column %d, want 3", x)
	}
}

func TestHostTerminalKeepsAThousandRowsOfScrollback(t *testing.T) {
	line := strings.Repeat("\x1b[38;5;108mstreaming output with some colour and enough text to fill the row ", 4) + "\r\n"
	for _, cols := range []int{60, 80, 100, 120, 160, 200, 250, 300, 400} {
		term, err := newHostTerminal(cols, 40, func([]byte) {})
		if err != nil {
			t.Fatal(err)
		}
		for range 5000 {
			term.VTWrite([]byte(line))
		}
		if rows, _ := term.ScrollbackRows(); rows < 1000 {
			t.Errorf("%d columns: only %d rows of scrollback kept, want at least 1000", cols, rows)
		}
		term.Close()
	}
}

func TestEventLogTrimsAndNamesCallers(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for i := range eventLogKeepLines * 3 {
		logEvent("padding line %d %s", i, strings.Repeat("x", 600))
	}
	logEvent("the newest line")
	data, err := os.ReadFile(eventLogPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > eventLogMaxBytes+1024 {
		t.Errorf("event log grew to %d bytes", len(data))
	}
	if !strings.HasSuffix(strings.TrimSpace(string(data)), "the newest line") {
		t.Errorf("newest line missing from the log tail")
	}
	if got := callerNames(0, 3); !strings.Contains(got, "TestEventLogTrimsAndNamesCallers") {
		t.Errorf("callerNames = %q", got)
	}
}

// Scrollback is bounded so a terminal flooded with output prunes old rows
// rather than growing without bound.
func TestScrollbackIsBoundedByBytesNotLines(t *testing.T) {
	chunk := []byte(strings.Repeat("\x1b[38;5;108msome streaming output line that keeps scrolling the screen\r\n", 500))
	host, err := newHostTerminal(200, 48, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	ui, err := newTermEmu(200, 48, termCallbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer ui.Close()
	const writes = 200 // 100,000 lines (~7 MB)
	for range writes {
		host.VTWrite(chunk)
		ui.Write(chunk)
	}
	totalLines := uint(writes * 500)
	if rows, _ := host.ScrollbackRows(); rows == 0 || rows >= totalLines {
		t.Errorf("host scrollback rows = %d, want bounded (< %d)", rows, totalLines)
	}
	if rows, _ := ui.term.ScrollbackRows(); rows == 0 || rows >= totalLines {
		t.Errorf("ui scrollback rows = %d, want bounded (< %d)", rows, totalLines)
	}
}

func TestHostSkipsAheadForAClientThatFellBehind(t *testing.T) {
	term, err := newHostTerminal(80, 24, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	h := &hostSession{term: term, cols: 80, rows: 24, clients: map[*hostClient]struct{}{}}
	newClient := func() *hostClient {
		a, b := net.Pipe()
		t.Cleanup(func() { a.Close(); b.Close() })
		return &hostClient{conn: a, out: make(chan hostFrame, hostOutQueue), done: make(chan struct{})}
	}
	slow, fast := newClient(), newClient()
	h.clients[slow], h.clients[fast] = struct{}{}, struct{}{}

	// The slow client has a backlog nobody is writing out.
	for range 5 {
		slow.send(hostFrame{typ: frameOutput, payload: make([]byte, 20<<10)})
	}
	if slow.pending.Load() <= hostLagBytes {
		t.Fatalf("test setup: backlog is only %d bytes", slow.pending.Load())
	}

	term.VTWrite([]byte("fresh output"))
	h.broadcastLocked([]byte("fresh output"))
	h.floodTimer.Stop()
	h.flushStale() // what the timer does: the snapshot the client is owed

	if len(slow.out) != 1 {
		t.Fatalf("the lagging client has %d frames queued, want just the snapshot", len(slow.out))
	}
	f := <-slow.out
	if f.typ != frameSnapshot || !strings.Contains(string(f.payload), "fresh output") {
		t.Errorf("the lagging client got (%d, %q), want a snapshot that includes the new output", f.typ, f.payload)
	}
	if got := <-fast.out; got.typ != frameOutput || string(got.payload) != "fresh output" {
		t.Errorf("the client that kept up got (%d, %q), want the plain output", got.typ, got.payload)
	}
	// The accounting follows the queue.
	slow.pending.Store(0)
	slow.send(hostFrame{typ: frameOutput, payload: make([]byte, 100)})
	if slow.pending.Load() != 105 {
		t.Errorf("pending = %d after queueing a 100-byte frame, want 105", slow.pending.Load())
	}
	slow.drain()
	if slow.pending.Load() != 0 || len(slow.out) != 0 {
		t.Errorf("drain left %d bytes and %d frames", slow.pending.Load(), len(slow.out))
	}
}

func newFloodTestSession(t *testing.T) (*hostSession, *hostClient) {
	t.Helper()
	term, err := newHostTerminal(80, 24, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(term.Close)
	h := &hostSession{term: term, cols: 80, rows: 24, clients: map[*hostClient]struct{}{}}
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	cl := &hostClient{conn: a, out: make(chan hostFrame, hostOutQueue), done: make(chan struct{})}
	h.clients[cl] = struct{}{}
	return h, cl
}

// Ordinary output, even a busy build log, is forwarded as it is.
func TestHostForwardsOrdinaryOutputUntouched(t *testing.T) {
	h, cl := newFloodTestSession(t)
	chunk := make([]byte, 32<<10)
	for range 8 { // 256 KB, well under the flood threshold
		h.mu.Lock()
		h.term.VTWrite(chunk)
		h.broadcastLocked(chunk)
		h.mu.Unlock()
		<-cl.out
		cl.pending.Store(0)
	}
	h.mu.Lock()
	flooded := cl.stale
	h.mu.Unlock()
	if flooded {
		t.Fatal("a client receiving ordinary output was treated as flooded")
	}
}

// A program printing as fast as it can is not replayed to the client: the
// client gets the latest screen, at a bounded rate, and nothing is left stale.
func TestHostCoalescesAFloodIntoSnapshots(t *testing.T) {
	h, cl := newFloodTestSession(t)
	chunk := []byte(strings.Repeat("flooding the screen with a long log line\r\n", 800)) // ~33 KB
	var forwarded int
	for range 80 { // ~2.6 MB offered at once
		h.mu.Lock()
		h.term.VTWrite(chunk)
		h.broadcastLocked(chunk)
		h.mu.Unlock()
		for len(cl.out) > 0 {
			f := <-cl.out
			cl.pending.Add(-frameSize(f))
			if f.typ == frameOutput {
				forwarded += len(f.payload)
			}
		}
	}
	if forwarded > hostFloodBytes+len(chunk) {
		t.Errorf("%d bytes of a flood were forwarded, want about %d at most", forwarded, hostFloodBytes)
	}
	h.mu.Lock()
	stale := cl.stale
	h.term.VTWrite([]byte("the very last line"))
	h.broadcastLocked([]byte("the very last line")) // withheld too: it must not overtake the snapshot
	h.mu.Unlock()
	if !stale {
		t.Fatal("the client was not marked as needing a snapshot")
	}
	if len(cl.out) != 0 {
		t.Fatalf("output was forwarded while a snapshot was owed (%d frames queued)", len(cl.out))
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(cl.out) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(cl.out) != 1 {
		t.Fatalf("expected exactly one snapshot after the flood, got %d frames", len(cl.out))
	}
	f := <-cl.out
	if f.typ != frameSnapshot || !strings.Contains(string(f.payload), "the very last line") {
		t.Errorf("snapshot after the flood = (%d, %d bytes) without the last line", f.typ, len(f.payload))
	}
	h.mu.Lock()
	stillStale := cl.stale
	h.mu.Unlock()
	if stillStale {
		t.Error("the client is still marked stale after its snapshot")
	}
	// Normal output resumes afterwards.
	time.Sleep(hostFloodInterval + 20*time.Millisecond)
	h.mu.Lock()
	h.broadcastLocked([]byte("ok"))
	h.mu.Unlock()
	if len(cl.out) != 1 || (<-cl.out).typ != frameOutput {
		t.Error("output was not forwarded normally once the flood ended")
	}
}

// The echo of a large paste arrives as many tiny frames. They fill the frame
// queue long before the byte limits, and that must not drop the client.
func TestHostKeepsAClientWhoseFrameQueueFillsWithSmallFrames(t *testing.T) {
	h, cl := newFloodTestSession(t)
	t.Cleanup(func() { // the snapshot timer must not fire after the terminal is closed
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.floodTimer != nil {
			h.floodTimer.Stop()
		}
	})
	line := []byte("line 0000001 xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\r\n")
	for range hostOutQueue * 2 { // nothing reads the queue
		h.mu.Lock()
		h.term.VTWrite(line)
		h.broadcastLocked(line)
		h.mu.Unlock()
	}
	h.mu.Lock()
	_, attached := h.clients[cl]
	stale := cl.stale
	h.mu.Unlock()
	if !attached {
		t.Fatal("the client was dropped when its frame queue filled")
	}
	if !stale {
		t.Fatal("the client was not marked for a fresh snapshot")
	}
}

// Sessions tell Pi to send copies to the terminal, whatever it inherited.
func TestHostEnvAsksPiForOSC52(t *testing.T) {
	t.Setenv("PI_CLIPBOARD_OSC52", "0")
	t.Setenv("TERM", "dumb")
	env := hostEnv(nil, "p1", "tok")
	if !slices.Contains(env, "PI_CLIPBOARD_OSC52=1") || slices.Contains(env, "PI_CLIPBOARD_OSC52=0") {
		t.Fatalf("PI_CLIPBOARD_OSC52 not forced on: %v", env)
	}
	if !slices.Contains(env, "TERM=xterm-256color") {
		t.Fatal("TERM was not set")
	}
}

func TestProgramTitle(t *testing.T) {
	for in, want := range map[string]string{
		"✳ Fix the login bug":   "Fix the login bug",
		"⠂ Run\tthe\x1b tests ": "Run the tests",
		"Claude Code":           "",
		"✳ Claude Code":         "",
		"":                      "",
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
	b := localClient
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
		if s.Title != "" && s.Notice != "" && s.Unread {
			break // the title is read on the watch's next look, the notice at once
		}
	}
	if s.Title != "Fixing the login bug" || s.Notice != "Turn complete" || !s.Unread || s.NoticeAt.IsZero() {
		t.Fatalf("session = title %q notice %q unread %v at %v", s.Title, s.Notice, s.Unread, s.NoticeAt)
	}
}

func BenchmarkHostBroadcast(b *testing.B) {
	chunk := bytes.Repeat([]byte("x"), 4096)
	for _, nClients := range []int{1, 4} {
		b.Run(fmt.Sprintf("%dClients", nClients), func(b *testing.B) {
			h := &hostSession{clients: make(map[*hostClient]struct{}, nClients)}
			clients := make([]*hostClient, nClients)
			for i := range nClients {
				c1, c2 := net.Pipe()
				b.Cleanup(func() { c1.Close(); c2.Close() })
				cl := newHostClient(c1)
				clients[i] = cl
				h.clients[cl] = struct{}{}
			}

			b.SetBytes(int64(len(chunk)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				h.broadcastLocked(chunk)
				for _, cl := range clients {
					cl.rateBytes = 0
					cl.drain()
				}
			}
		})
	}
}

// A session is in the folder of the program in front: after a cd in its
// shell, it is listed and restored there.
func TestSessionFollowsItsShellsFolder(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	start, project := t.TempDir(), t.TempDir()
	name := fmt.Sprintf("lam-cd-%d", os.Getpid())
	if err := localClient.Create(name, start, "/bin/sh"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, localClient, name)
	if err := localClient.Send(name, "cd "+shellQuote(project)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the session in the project folder", 5*time.Second, func() bool {
		s := findSession(t, localClient, name)
		return s.CWD == project
	})
	waitFor(t, "the restore list to follow", 5*time.Second, func() bool {
		for _, e := range readManifest() {
			if e.Name == name {
				return e.CWD == project
			}
		}
		return false
	})
}

// Only input someone gives a session counts as its use, not what a window
// sends while it is looked at.
func TestIsUse(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"a", true},
		{"\r", true},
		{"\x1b[I", false},
		{"\x1b[O\x1b[I", false},
		{"\x1b[B\x1b[B\x1b[B", false},
		{"\x1bOA\x1bOA", false},
		{"\x1b[1;5C", false},
		{"\x1b[<0;10;5M\x1b[<0;10;5m", false},
		{"\x1b[M !!", false},
		{"\x1b[Ils\r", true},
		{"\x1b", true},
		{"\x1b[3~", true},
	} {
		if got := isUse([]byte(c.in)); got != c.want {
			t.Errorf("isUse(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}
