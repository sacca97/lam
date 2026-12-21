package app

// What agents report over their terminal with OSC 7577, the Program Resume
// Protocol (https://www.superlogical.com/rex/docs/build/program-resume): the
// command that brings them back. Codex, pi and omp send it with no hooks
// installed. Each pane has a secret token in its environment
// (OSC7577_TOKEN), and a report is signed with it, so printed text and
// programs on other machines cannot make one.
//
// The command itself is never run or kept. lam takes only the conversation
// it names, for the agent in front, and makes the command itself
// (agents.go resumeSessionCommand), as for what the hooks report.

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	gh "go.mitchellh.com/libghostty"
)

const (
	resumeTokenVar     = "OSC7577_TOKEN" //nolint:gosec // the variable's name, not a token
	resumeWindow       = time.Minute     // how far a report's time may be from now
	maxResumeReport    = 16 << 10
	maxResumeReports   = 16 // waiting for the next look
	resumeReportPrefix = "7577;"
)

// resumeReport is a report whose signature and time are right.
type resumeReport struct {
	pid  int
	time int64
	argv []string // nil when the program is not to be resumed, or its command cannot be read
}

// resumeKeys are what a report says, read strictly: a key given twice or a
// malformed one spoils it.
func resumeKeys(body string) (map[string]string, error) {
	keys := map[string]string{}
	for pair := range strings.SplitSeq(body, ":") {
		k, v, ok := strings.Cut(pair, "=")
		if _, twice := keys[k]; !ok || k == "" || twice {
			return nil, errors.New("malformed report")
		}
		keys[k] = v
	}
	return keys, nil
}

// parseResumeReport reads the body of a report signed with token. It is
// false for one to ignore: unsigned, out of time or of no process. One that
// is signed but asks for what lam cannot read has no argv.
func parseResumeReport(body []byte, token string, now time.Time) (resumeReport, bool) {
	var r resumeReport
	i := bytes.LastIndex(body, []byte(":mac="))
	if i < 0 || token == "" {
		return r, false
	}
	sum := sha256.Sum256(append(append(slices.Clone(body[:i]), ':'), token...))
	if subtle.ConstantTimeCompare(body[i+len(":mac="):], []byte(hex.EncodeToString(sum[:]))) != 1 {
		return r, false
	}
	keys, err := resumeKeys(string(body[:i]))
	if err != nil {
		return r, false
	}
	at, err := strconv.ParseInt(keys["time"], 10, 64)
	if err != nil || at < now.Add(-resumeWindow).Unix() || at > now.Add(resumeWindow).Unix() {
		return r, false
	}
	pid, err := strconv.ParseInt(keys["pid"], 10, 32)
	if err != nil || pid <= 0 {
		return r, false
	}
	r.pid, r.time = int(pid), at
	_, clear := keys["clear"]
	if _, needs := keys["need"]; !needs && !clear { // a key a report needs is one lam does not know
		r.argv, _ = resumeArgv(keys["argv"])
	}
	return r, true
}

// resumeArgv decodes a command: base64 words joined by commas.
func resumeArgv(value string) ([]string, error) {
	var argv []string
	for word := range strings.SplitSeq(value, ",") {
		enc := base64.StdEncoding
		if !strings.Contains(word, "=") {
			enc = base64.RawStdEncoding // the padding may be left out
		}
		b, err := enc.DecodeString(word)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(b) || bytes.IndexFunc(b, unicode.IsControl) >= 0 {
			return nil, errors.New("not plain text")
		}
		argv = append(argv, string(b))
	}
	return argv, nil
}

// conversation is the conversation of agent the command resumes: the word
// after the one that picks it (agentSpec.reports).
func (r resumeReport) conversation(agent agentKind) (agentSession, bool) {
	picks := agent.spec().reports
	if picks == "" {
		return agentSession{}, false
	}
	i := slices.Index(r.argv, picks)
	if i < 1 || i+1 >= len(r.argv) || !validAgentSession(agent, r.argv[i+1]) {
		return agentSession{}, false
	}
	return agentSession{Agent: agent, ID: r.argv[i+1]}, true
}

// unknownSequence takes the resume reports from the sequences libghostty
// does not know. It runs inside VTWrite, under h.mu, so a report is only
// checked here: the next look at the pane uses it.
func (h *hostSession) unknownSequence(_ *gh.Terminal, s gh.TerminalUnknownSequence) {
	if s.Tag != gh.TerminalUnknownSequenceOSC || s.OSC.Truncated {
		return
	}
	body, ok := bytes.CutPrefix(s.OSC.Content, []byte(resumeReportPrefix))
	if !ok {
		return
	}
	r, ok := parseResumeReport(body, h.resumeToken, time.Now())
	if !ok {
		return
	}
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	h.resumeReports = append(h.resumeReports, r)
	if len(h.resumeReports) > maxResumeReports {
		h.resumeReports = slices.Delete(h.resumeReports, 0, 1)
	}
}

// noteResumeReports keeps in the restore list the conversation the agent in
// front reported. Reports wait until the agent is seen in front.
func (h *hostSession) noteResumeReports(agent agentKind) {
	if agent == noAgent {
		return
	}
	h.statusMu.Lock()
	reports := h.resumeReports
	h.resumeReports = nil
	last := h.resumed
	h.statusMu.Unlock()
	if len(reports) == 0 {
		return
	}
	meta := h.metaSnapshot()
	tree, known := processTree(meta.PID)
	for _, r := range reports {
		if known && !slices.Contains(tree, r.pid) || r.pid == last.pid && r.time < last.time {
			continue // not of this pane, gone, or late
		}
		if len(r.argv) > 0 {
			if k := agentByName(filepath.Base(r.argv[0])); k != noAgent && k != agent {
				continue // an agent the one in front runs
			}
		}
		if c, ok := r.conversation(agent); ok {
			manifestSetAgentSession(meta.Name, c)
			last = r
		} else if r.pid == last.pid {
			// It is not in the conversation it reported any more.
			manifestClearAgentSession(meta.Name)
			last = r
		}
	}
	h.statusMu.Lock()
	h.resumed = last
	h.statusMu.Unlock()
}
