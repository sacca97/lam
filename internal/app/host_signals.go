package app

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	gh "go.mitchellh.com/libghostty"
)

// What a session's program says about itself through its terminal: the title
// it sets (OSC 0/2), the bell, and desktop notifications (OSC 9/777). They
// work for any agent, with no hooks: an agent that rings the bell or sends a
// notification when it finishes a turn makes its session Done.

// hostNotice is the last desktop notification a session's program sent.
type hostNotice struct {
	Text string
	At   time.Time
}

// bellEvery limits how often bells mark a session: a burst is one event.
const bellEvery = 2 * time.Second

// signalOptions are the terminal callbacks that feed the session's title and
// attention. They run inside VTWrite, under h.mu.
func (h *hostSession) signalOptions() []gh.TerminalOption {
	return []gh.TerminalOption{
		gh.WithTitleChanged(func(t *gh.Terminal) {
			if title, err := t.Title(); err == nil {
				raw := title
				h.rawTitle.Store(&raw)
				title = programTitle(title)
				h.title.Store(&title)
			}
		}),
		gh.WithProgressReport(func(_ *gh.Terminal, r gh.TerminalProgressReport) {
			// As the OSC 9 payload herdr's rules read: "4;state[;percent]".
			var state int
			switch r.State {
			case gh.TerminalProgressStateRemove:
				state = 0
			case gh.TerminalProgressStateSet:
				state = 1
			case gh.TerminalProgressStateError:
				state = 2
			case gh.TerminalProgressStateIndeterminate:
				state = 3
			case gh.TerminalProgressStatePause:
				state = 4
			}
			p := fmt.Sprintf("4;%d", state)
			if r.Progress >= 0 {
				p += fmt.Sprintf(";%d", r.Progress)
			}
			h.progress.Store(&p)
		}),
		gh.WithBell(func(*gh.Terminal) {
			// A shell rings for a failed completion; only an agent rings to
			// say it is done or waiting.
			if h.agentNow() == "" {
				return
			}
			now := time.Now().UnixNano()
			if last := h.lastBell.Load(); now-last < int64(bellEvery) || !h.lastBell.CompareAndSwap(last, now) {
				return
			}
			h.needsAttention("")
		}),
		gh.WithDesktopNotification(func(_ *gh.Terminal, n gh.TerminalDesktopNotification) {
			text := cleanSignalText(n.Body)
			if title := cleanSignalText(n.Title); title != "" && text != "" {
				text = title + ": " + text
			} else if text == "" {
				text = title
			}
			h.needsAttention(text)
		}),
	}
}

// needsAttention marks the session Done, keeping text as its notice.
func (h *hostSession) needsAttention(text string) {
	if text != "" {
		h.notice.Store(&hostNotice{Text: text, At: time.Now()})
	}
	go writeUnreadMarker(h.metaSnapshot().Name) // a file write must not hold the emulator
}

func (h *hostSession) metaSnapshot() sessionMeta {
	h.renameMu.Lock()
	defer h.renameMu.Unlock()
	return h.meta
}

// signals adds the title and the last notice to an activity snapshot.
func (h *hostSession) signals(s *sessionActivitySnapshot) {
	if t := h.title.Load(); t != nil {
		s.Title = *t
	}
	if n := h.notice.Load(); n != nil {
		s.Notice, s.NoticeAt = n.Text, n.At
	}
}

// programTitle is a terminal title as a session's subtitle: without the
// spinner or status glyph agents put in front, and empty when it only names
// the program (Claude Code's idle title is "Claude Code").
func programTitle(title string) string {
	title = strings.TrimLeftFunc(cleanSignalText(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	switch strings.ToLower(title) {
	case "claude", "claude code", "codex", "opencode", "pi", "aider", "gemini":
		return ""
	}
	return title
}

// cleanSignalText keeps a program's text printable and short: it is drawn in
// the sidebar and in notifications.
func cleanSignalText(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " ")
	if r := []rune(s); len(r) > 160 {
		s = string(r[:159]) + "…"
	}
	return s
}

// agentNow is the agent in the session's foreground, as last read.
func (h *hostSession) agentNow() string {
	program := ""
	if p := h.program.Load(); p != nil {
		program = *p
	}
	return paneAgent(program, h.metaSnapshot().Command)
}
