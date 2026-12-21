//go:build gui

package app

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	gh "go.mitchellh.com/libghostty"
)

// farTerm runs a program on a terminal a round trip away, and keeps what the
// person sees: the cursor's row, with what is shown early.
type farTerm struct {
	t      *testing.T
	f      *os.File
	term   *gh.Terminal
	in     chan []byte
	out    chan farChunk
	held   *farChunk // read, and still on its way
	delay  time.Duration
	p      predictor
	shown  []string // each row shown with something early on it
	real   []string // each state of the cursor's row, from the program alone
	early  int
	keys   int
	atOnce int // keys on the screen with the frame after they were typed
}

type farChunk struct {
	b  []byte
	at time.Time
}

func newFarTerm(t *testing.T, rtt time.Duration, dir string, args ...string) *farTerm {
	t.Helper()
	if _, err := exec.LookPath(args[0]); err != nil {
		t.Skip(args[0] + " is not here")
	}
	tm, err := gh.NewTerminal(gh.WithSize(100, 30))
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(args[0], args[1:]...)
	c.Dir, c.Env = dir, append(os.Environ(), "TERM=xterm-256color", "HISTFILE=/dev/null", "PS1=$ ")
	f, err := pty.StartWithSize(c, &pty.Winsize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	ft := &farTerm{t: t, f: f, term: tm, delay: rtt / 2, in: make(chan []byte, 1000), out: make(chan farChunk, 10000)}
	go func() {
		type late struct {
			b  []byte
			at time.Time
		}
		q := make(chan late, 1000)
		go func() {
			for l := range q {
				time.Sleep(time.Until(l.at))
				_, _ = f.Write(l.b)
			}
		}()
		for b := range ft.in {
			q <- late{b, time.Now().Add(ft.delay)}
		}
		close(q)
	}()
	go func() {
		for {
			b := make([]byte, 4096)
			n, err := f.Read(b)
			if err != nil {
				close(ft.out)
				return
			}
			ft.out <- farChunk{b[:n], time.Now().Add(ft.delay)}
		}
	}()
	t.Cleanup(func() { close(ft.in); _ = c.Process.Kill(); f.Close(); _ = c.Wait(); tm.Close() })
	return ft
}

func (ft *farTerm) row() (predictRow, string) {
	x, _ := ft.term.CursorX()
	y, _ := ft.term.CursorY()
	fm, _ := gh.NewFormatter(ft.term, gh.WithFormatterFormat(gh.FormatterFormatPlain), gh.WithFormatterTrim(false))
	defer fm.Close()
	s, _ := fm.FormatString()
	line := ""
	if ls := strings.Split(s, "\n"); int(y) < len(ls) {
		line = strings.TrimRight(ls[y], " \r")
	}
	runes := []rune(line)
	return predictRow{cols: 100, cursor: int(x), cell: func(x int) string {
		if x < 0 || x >= len(runes) {
			return ""
		}
		return string(runes[x])
	}}, line
}

// frame draws one frame, as the view does.
func (ft *farTerm) frame() *prediction {
	row, line := ft.row()
	key := fmt.Sprintf("%s|%d", line, row.cursor)
	if len(ft.real) == 0 || ft.real[len(ft.real)-1] != key {
		ft.real = append(ft.real, key)
	}
	if on, _ := ft.term.Mode(gh.ModeSyncOutput); on {
		return nil
	}
	ft.p.see(time.Now(), row)
	p := ft.p.show(row)
	if p == nil {
		return nil
	}
	r := []rune(line)
	for i, c := range p.runes {
		for len(r) <= p.from+i {
			r = append(r, ' ')
		}
		if c == 0 {
			c = ' '
		}
		r[p.from+i] = c
	}
	key = fmt.Sprintf("%s|%d", strings.TrimRight(string(r), " "), p.cursor)
	ft.early++
	if len(ft.shown) == 0 || ft.shown[len(ft.shown)-1] != key {
		ft.shown = append(ft.shown, key)
	}
	return p
}

func (ft *farTerm) run(d time.Duration) {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		for {
			if ft.held == nil {
				select {
				case c, ok := <-ft.out:
					if !ok {
						return
					}
					ft.held = &c
				default:
				}
			}
			if ft.held == nil || time.Now().Before(ft.held.at) {
				break
			}
			ft.term.VTWrite(ft.held.b)
			ft.held = nil
			ft.frame() // between any two pieces of output
		}
		ft.frame()
		time.Sleep(4 * time.Millisecond)
	}
}

// typeKeys types s, one key every gap; "\x7f" is a backspace and other control
// characters are keys that are no text.
func (ft *farTerm) typeKeys(s string, gap time.Duration) {
	for _, r := range s {
		ft.in <- []byte(string(r))
		row, _ := ft.row()
		switch {
		case r == 0x7f:
			ft.p.typed(0, time.Now(), row)
		case r < 0x20:
			ft.p.other()
		default:
			ft.p.typed(r, time.Now(), row)
			ft.keys++
			if ft.frame() != nil && len(ft.p.ops) > 0 {
				ft.atOnce++
			}
		}
		ft.run(gap)
	}
}

// check fails if anything was shown early that the program never showed.
func (ft *farTerm) check(wantEarly bool) {
	ft.t.Helper()
	for _, s := range ft.shown {
		if !slices.Contains(ft.real, s) {
			ft.t.Errorf("shown, and never true: %q", s)
		}
	}
	if wantEarly && ft.atOnce == 0 || !wantEarly && ft.early > 0 {
		ft.t.Errorf("%d of %d keys were shown at once, %d frames had something early", ft.atOnce, ft.keys, ft.early)
	}
	ft.t.Logf("%d of %d keys shown at once", ft.atOnce, ft.keys)
	if ft.t.Failed() {
		ft.t.Logf("real: %q", ft.real)
	}
}
