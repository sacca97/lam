package app

// Agents report their own conversation through herdr's integrations (its
// Claude and Codex hooks, its pi and omp extensions), which run when the
// pane's environment names a herdr socket (hostEnv). The server answers on
// that socket as herdr does: one JSON line in, one out. A report of
// pane.report_agent_session is kept in the restore list, so the session's
// agent is resumed in that conversation (agents.go resumeID); reports of
// the agent's state are answered and ignored.

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const (
	reportLineMax       = 64 << 10
	reportWait          = 2 * time.Second
	agentIDMax          = 128
	agentPathMax        = 4096
	methodReportSession = "pane.report_agent_session"
)

func reportSocket() string { return filepath.Join(socketDir(), ".report.sock") }

// agentSession is an agent's own conversation: its ID, or for pi and omp,
// whose integrations report the conversation's file, its path.
type agentSession struct {
	Agent agentKind `json:"agent"`
	ID    string    `json:"id"`
}

func plainIDRune(r rune) bool {
	return r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._:-", r))
}

// validAgentSession reports whether id can name a conversation of agent:
// plain characters only, and not a flag, since it ends up on a command line.
func validAgentSession(agent agentKind, id string) bool {
	if agent == piAgent || agent == ompAgent {
		if filepath.IsAbs(id) && len(id) <= agentPathMax && strings.IndexFunc(id, unicode.IsControl) < 0 {
			return true
		}
	}
	return id != "" && id[0] != '-' && len(id) <= agentIDMax && strings.IndexFunc(id, func(r rune) bool { return !plainIDRune(r) }) < 0
}

// agentReport is a request on the report socket.
type agentReport struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Pane    string `json:"pane_id"`
		Source  string `json:"source"`
		Agent   string `json:"agent"`
		Seq     uint64 `json:"seq"`
		Session string `json:"agent_session_id"`
		Path    string `json:"agent_session_path"`
	} `json:"params"`
}

// conversation is the conversation a report names, if it is one of an agent
// lam knows, reported by that agent's own integration.
func (r *agentReport) conversation() (agentSession, bool) {
	p := r.Params
	agent := agentByName(p.Agent)
	if r.Method != methodReportSession || agent == noAgent || p.Source != "herdr:"+agent.String() {
		return agentSession{}, false
	}
	id := p.Session
	if (agent == piAgent || agent == ompAgent) && p.Path != "" {
		id = p.Path // as herdr, which resumes pi and omp by their file
	}
	if !validAgentSession(agent, id) {
		return agentSession{}, false
	}
	return agentSession{Agent: agent, ID: id}, true
}

// listenReports listens on the report socket, in place of one a server
// that died left behind.
func listenReports() (*net.UnixListener, error) {
	os.Remove(reportSocket())
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: reportSocket(), Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(reportSocket(), 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// startReports serves the report socket: the one a handoff brought, or a
// new one. A server that cannot listen on it serves on without.
func (s *lamServer) startReports() {
	if s.reports == nil {
		ln, err := listenReports()
		if err != nil {
			logEvent("server %d: report socket: %v", os.Getpid(), err)
			return
		}
		s.reports = ln
	}
	go s.serveReports(s.reports)
}

// serveReports answers on ln until it is closed, or handed over.
func (s *lamServer) serveReports(ln *net.UnixListener) {
	for {
		conn, err := ln.AcceptUnix()
		if errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if err != nil {
			select {
			case <-s.done:
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		go s.answerReport(conn)
	}
}

// answerReport reads one report from conn and answers it.
func (s *lamServer) answerReport(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(reportWait))
	line, err := bufio.NewReaderSize(io.LimitReader(conn, reportLineMax), reportLineMax).ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	var r agentReport
	if json.Unmarshal(line, &r) != nil {
		return
	}
	if c, ok := r.conversation(); ok {
		if h := s.findPane(r.Params.Pane); h != nil {
			h.noteAgentSession(c, r.Params.Seq)
			manifestFlush() // answered once it is written, with no lock held
		}
	}
	reply, err := json.Marshal(struct {
		ID     json.RawMessage `json:"id"`
		Result struct{}        `json:"result"`
	}{ID: r.ID})
	if err == nil {
		_, _ = conn.Write(append(reply, '\n'))
	}
}

// findPane is the session whose pane is called pane, or nil.
func (s *lamServer) findPane(pane string) *hostSession {
	if pane == "" {
		return nil
	}
	// The sessions are listed under the server's lock and read outside it:
	// a session's lock may be held for a while, and the server's must not.
	s.mu.Lock()
	hosts := make([]*hostSession, 0, len(s.sessions))
	for h := range s.sessions {
		hosts = append(hosts, h)
	}
	s.mu.Unlock()
	for _, h := range hosts {
		if h.metaSnapshot().Pane == pane {
			return h
		}
	}
	return nil
}

// noteAgentSession keeps c in the restore list, unless a newer report came
// first.
func (h *hostSession) noteAgentSession(c agentSession, seq uint64) {
	h.metaMu.Lock()
	defer h.metaMu.Unlock()
	if seq <= h.agentSeq {
		return
	}
	h.agentSeq = seq
	manifestSetAgentSession(h.meta.Name, c)
}
