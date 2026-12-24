//go:build gui

package app

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// A client of the Language Server Protocol, for any server: each is asked
// what it can do, and only that is offered. A server is a program on the
// file's machine; it is kept while the window is open, as many take long to
// read a project. All of lspServer but its queue belongs to the window's
// goroutine.

const (
	lspMessageMax = 64 << 20
	lspServersMax = 4 // more are stopped, the one used longest ago first
	lspRestarts   = 3
	encUTF8       = "utf-8"
	encUTF16      = "utf-16"
)

type lspServer struct {
	g        *guiApp
	key      string
	name     string
	host     string
	root     string
	conn     io.ReadWriteCloser
	ready    bool
	dead     bool
	started  time.Time
	used     time.Time
	caps     map[string]json.RawMessage
	syncKind int // 1: the whole text with each change, 2: what changed
	withText bool
	enc      string
	next     int
	waiting  map[int]func(json.RawMessage, error)
	progress string

	doc     *previewPane // the file it has open
	uri     string
	version int
	stale   bool // it was not told of the last changes

	mu   sync.Mutex
	out  [][]byte
	more chan struct{}
	gone chan struct{}
}

type lspMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *lspError       `json:"error,omitempty"`
}

type lspError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type (
	lspPosition struct {
		Line      int `json:"line"`
		Character int `json:"character"`
	}
	lspRange struct {
		Start lspPosition `json:"start"`
		End   lspPosition `json:"end"`
	}
	lspTextEdit struct {
		Range   lspRange  `json:"range"`
		Insert  *lspRange `json:"insert,omitempty"` // in a completion that offers two
		NewText string    `json:"newText"`
	}
	lspLocation struct {
		URI         string    `json:"uri"`
		Range       lspRange  `json:"range"`
		TargetURI   string    `json:"targetUri"`
		TargetRange *lspRange `json:"targetSelectionRange"`
	}
)

func fileURI(p string) string { return (&url.URL{Scheme: "file", Path: p}).String() }

func uriPath(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || !path.IsAbs(u.Path) {
		return "", false
	}
	return path.Clean(u.Path), true
}

// lspPos and docAt turn a place in the text into the protocol's and back.
func lspPos(lines []string, at docPos, enc string) lspPosition {
	n := at.off
	if enc != encUTF8 {
		n = 0
		for _, r := range lines[at.item][:at.off] {
			n++
			if r > 0xFFFF {
				n++
			}
		}
	}
	return lspPosition{at.item, n}
}

func docAt(lines []string, at lspPosition, enc string) docPos {
	switch {
	case at.Line < 0:
		return docPos{}
	case at.Line >= len(lines):
		last := len(lines) - 1
		return docPos{last, len(lines[last])}
	}
	l := lines[at.Line]
	if enc == encUTF8 {
		off := max(0, min(at.Character, len(l)))
		for off > 0 && off < len(l) && !utf8.RuneStart(l[off]) {
			off--
		}
		return docPos{at.Line, off}
	}
	n := 0
	for i, r := range l {
		if n >= at.Character {
			return docPos{at.Line, i}
		}
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return docPos{at.Line, len(l)}
}

// withEdits is the text with edits made, which are all of places in it as it
// is now.
func withEdits(lines []string, edits []lspTextEdit, enc string) (string, error) {
	starts, at := make([]int, len(lines)), 0
	for i, l := range lines {
		starts[i] = at
		at += len(l) + 1
	}
	text := strings.Join(lines, "\n")
	type cut struct {
		from, to int
		text     string
	}
	cuts := make([]cut, 0, len(edits))
	for _, e := range edits {
		a, b := docAt(lines, e.Range.Start, enc), docAt(lines, e.Range.End, enc)
		cuts = append(cuts, cut{starts[a.item] + a.off, starts[b.item] + b.off, strings.ReplaceAll(e.NewText, "\r\n", "\n")})
	}
	slices.SortStableFunc(cuts, func(a, b cut) int { return a.from - b.from })
	var b strings.Builder
	at = 0
	for _, c := range cuts {
		if c.from < at || c.to < c.from {
			return "", errors.New("the changes overlap")
		}
		b.WriteString(text[at:c.from])
		b.WriteString(c.text)
		at = c.to
	}
	b.WriteString(text[at:])
	return b.String(), nil
}

// truthy is whether a capability is there: true, or options for it.
func truthy(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "false" && s != "null"
}

func (s *lspServer) can(what string) bool { return s != nil && s.ready && truthy(s.caps[what]) }

// startServer attaches the preview to its file's server, started when there
// is none yet.
func (p *previewPane) startServer(g *guiApp) {
	t := p.code.tools
	if p.code.srv != nil || !p.doc.editable || t == nil || t.server == nil || g.settings.NoLanguageServers {
		return
	}
	if yes, _ := p.trusted(g); !yes {
		return
	}
	k := p.host + "\x00" + t.root + "\x00" + strings.Join(t.server, "\x00")
	s := g.servers[k]
	if s == nil || s.dead {
		g.stopOldServers(lspServersMax - 1)
		s = &lspServer{
			g: g, key: k, name: path.Base(t.server[0]), host: p.host, root: t.root, started: time.Now(), enc: encUTF16,
			waiting: map[int]func(json.RawMessage, error){}, more: make(chan struct{}, 1), gone: make(chan struct{}),
		}
		if g.servers == nil {
			g.servers = map[string]*lspServer{}
		}
		g.servers[k] = s
		s.start(t.server)
	}
	p.code.srv, p.code.stopped = s, ""
	s.used = time.Now()
	if s.ready {
		s.open(p)
	} else {
		s.doc = p
	}
}

func (g *guiApp) stopOldServers(keep int) {
	for len(g.servers) > keep {
		var old *lspServer
		for _, s := range g.servers {
			if s.doc == nil && (old == nil || s.used.Before(old.used)) {
				old = s
			}
		}
		if old == nil {
			return
		}
		old.stop()
	}
}

func (g *guiApp) stopServers() {
	for _, s := range g.servers {
		conn := s.conn
		s.stop()
		if t, ok := conn.(*toolProcess); ok {
			t.kill() // nobody is left to wait for it
		}
	}
}

func (s *lspServer) start(argv []string) {
	go func() {
		c, err := s.g.clientFor(s.host)
		var conn io.ReadWriteCloser
		if err == nil {
			conn, err = c.StartTool(toolRequest{Argv: argv, Dir: s.root})
		}
		s.g.onUI(func() {
			switch {
			case err != nil:
				s.ended(err)
				return
			case s.dead:
				conn.Close()
				return
			}
			s.conn = conn
			go s.write(conn)
			go s.read(conn)
			s.initialize()
		})
	}()
}

func (s *lspServer) initialize() {
	var pid any
	if s.host == "" {
		pid = os.Getpid() // it ends when this does
	}
	uri := fileURI(s.root)
	yes := map[string]any{}
	s.request("initialize", map[string]any{
		"processId": pid, "clientInfo": map[string]any{"name": "lam", "version": version},
		"rootUri": uri, "rootPath": s.root,
		"workspaceFolders": []any{map[string]any{"uri": uri, "name": path.Base(s.root)}},
		"capabilities": map[string]any{
			"general": map[string]any{"positionEncodings": []string{encUTF8, encUTF16}},
			"window":  map[string]any{"workDoneProgress": true},
			"workspace": map[string]any{
				"configuration": true, "workspaceFolders": true, "applyEdit": false,
				"workspaceEdit": map[string]any{"documentChanges": true},
			},
			"textDocument": map[string]any{
				"synchronization":    map[string]any{"didSave": true},
				"publishDiagnostics": map[string]any{"versionSupport": true},
				"completion": map[string]any{
					"contextSupport": true,
					"completionItem": map[string]any{
						"snippetSupport": false, "documentationFormat": []string{"markdown", "plaintext"},
						"resolveSupport": map[string]any{"properties": []string{"additionalTextEdits", "documentation", "detail"}},
					},
				},
				"hover":      map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
				"definition": map[string]any{"linkSupport": true},
				"rename":     yes, "formatting": yes,
			},
		},
	}, func(raw json.RawMessage, err error) {
		var r struct {
			Capabilities map[string]json.RawMessage `json:"capabilities"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err != nil {
			s.ended(err)
			return
		}
		s.caps, s.ready = r.Capabilities, true
		var enc string
		if json.Unmarshal(s.caps["positionEncoding"], &enc) == nil && enc == encUTF8 {
			s.enc = encUTF8
		}
		var sync struct {
			Change int             `json:"change"`
			Save   json.RawMessage `json:"save"`
		}
		if raw := s.caps["textDocumentSync"]; json.Unmarshal(raw, &s.syncKind) != nil && json.Unmarshal(raw, &sync) == nil {
			s.syncKind = sync.Change
			var save struct {
				IncludeText bool `json:"includeText"`
			}
			s.withText = json.Unmarshal(sync.Save, &save) == nil && save.IncludeText
		}
		s.notify("initialized", yes)
		if s.doc != nil {
			s.open(s.doc)
		}
	})
}

// Messages.

func (s *lspServer) send(m map[string]any) {
	if s.dead || s.conn == nil {
		return
	}
	m["jsonrpc"] = "2.0"
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.out = append(s.out, append(fmt.Appendf(nil, "Content-Length: %d\r\n\r\n", len(data)), data...))
	s.mu.Unlock()
	select {
	case s.more <- struct{}{}:
	default:
	}
}

func (s *lspServer) notify(method string, params any) {
	s.send(map[string]any{"method": method, "params": params})
}

// request asks the server; answer runs on the window's goroutine.
func (s *lspServer) request(method string, params any, answer func(json.RawMessage, error)) {
	s.flush()
	s.next++
	s.waiting[s.next] = answer
	s.used = time.Now()
	s.send(map[string]any{"id": s.next, "method": method, "params": params})
}

func (s *lspServer) write(conn io.Writer) {
	for {
		s.mu.Lock()
		out := s.out
		s.out = nil
		s.mu.Unlock()
		for _, m := range out {
			if _, err := conn.Write(m); err != nil {
				return // the reader finds out too
			}
		}
		if len(out) > 0 {
			continue
		}
		select {
		case <-s.more:
		case <-s.gone:
			return
		}
	}
}

func (s *lspServer) read(conn io.Reader) {
	r := bufio.NewReaderSize(conn, 64<<10)
	for {
		m, err := readLSP(r)
		if err != nil {
			s.g.onUI(func() { s.ended(err) })
			return
		}
		if m != nil {
			s.g.onUI(func() { s.receive(m) })
		}
	}
}

// readLSP reads a message; nil for one that is no JSON.
func readLSP(r *bufio.Reader) (*lspMessage, error) {
	n := -1
	for head := 0; ; {
		line, err := r.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
		if head += len(line); head > 1<<20 {
			return nil, errors.New("this is no language server")
		}
		text := strings.TrimSpace(string(line))
		if text == "" && n >= 0 {
			break
		}
		if k, v, ok := strings.Cut(text, ":"); ok && strings.EqualFold(k, "Content-Length") {
			if n, err = strconv.Atoi(strings.TrimSpace(v)); err != nil || n < 0 || n > lspMessageMax {
				return nil, errors.New("this is no language server")
			}
		}
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}
	var m lspMessage
	if json.Unmarshal(data, &m) != nil {
		return nil, nil //nolint:nilnil // a broken message is passed over
	}
	return &m, nil
}

func (s *lspServer) receive(m *lspMessage) {
	if s.dead {
		return
	}
	if m.Method == "" { // an answer
		var id int
		if json.Unmarshal(m.ID, &id) != nil {
			return
		}
		answer := s.waiting[id]
		delete(s.waiting, id)
		if answer == nil {
			return
		}
		if m.Error != nil {
			answer(nil, errors.New(firstLine(m.Error.Message)))
			return
		}
		answer(m.Result, nil)
		return
	}
	if len(m.ID) > 0 && string(m.ID) != "null" {
		s.serve(m)
		return
	}
	switch m.Method {
	case "textDocument/publishDiagnostics":
		s.diagnostics(m.Params)
	case "$/progress":
		s.progressed(m.Params)
	}
}

// serve answers what a server asks of an editor.
func (s *lspServer) serve(m *lspMessage) {
	reply := func(result any) { s.send(map[string]any{"id": m.ID, "result": result}) }
	switch m.Method {
	case "workspace/configuration": // nothing is set: the server's own choices
		var r struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(m.Params, &r)
		reply(make([]any, len(r.Items)))
	case "workspace/workspaceFolders":
		reply([]any{map[string]any{"uri": fileURI(s.root), "name": path.Base(s.root)}})
	case "workspace/applyEdit":
		reply(map[string]any{"applied": false})
	case "window/workDoneProgress/create", "client/registerCapability", "client/unregisterCapability", "window/showMessageRequest":
		reply(nil)
	default:
		s.send(map[string]any{"id": m.ID, "error": lspError{Code: -32601, Message: "not supported"}})
	}
}

func (s *lspServer) progressed(raw json.RawMessage) {
	var r struct {
		Value struct {
			Kind       string `json:"kind"`
			Title      string `json:"title"`
			Percentage *int   `json:"percentage"`
		} `json:"value"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	v := r.Value
	switch {
	case v.Kind == "end":
		s.progress = ""
	case v.Kind == "begin":
		s.progress = v.Title
	case v.Percentage != nil:
		title, _, _ := strings.Cut(s.progress, " · ")
		s.progress = fmt.Sprintf("%s · %d%%", title, *v.Percentage)
	}
}

// ended is the server gone, or never there. It is started again a few times
// while its file is still open.
func (s *lspServer) ended(err error) {
	if s.dead {
		return
	}
	p := s.doc
	s.stop()
	if p == nil {
		return
	}
	g := s.g
	p.code.srv, p.code.problems, p.code.comp, p.code.tip = nil, nil, nil, nil
	p.code.stopped = s.name
	if g.serverFails == nil {
		g.serverFails = map[string]int{}
	}
	if time.Since(s.started) > 5*time.Minute {
		g.serverFails[s.key] = 0
	}
	n := g.serverFails[s.key] + 1
	g.serverFails[s.key] = n
	if n > lspRestarts {
		if !errors.Is(err, io.EOF) {
			p.ed.note = s.name + ": " + firstLine(err.Error())
		}
		return
	}
	time.AfterFunc(time.Duration(n*n)*time.Second, func() {
		g.onUI(func() {
			if g.preview == p && p.doc != nil {
				p.startServer(g)
			}
		})
	})
}

func (s *lspServer) stop() {
	if s.dead {
		return
	}
	if s.ready {
		s.send(map[string]any{"id": s.next + 1, "method": "shutdown"})
		s.notify("exit", nil)
	}
	s.dead = true
	if s.g.servers[s.key] == s {
		delete(s.g.servers, s.key)
	}
	if s.doc != nil && s.doc.code.srv == s {
		s.doc.code.srv = nil
	}
	s.doc = nil
	conn := s.conn
	waiting := s.waiting
	s.waiting = map[int]func(json.RawMessage, error){}
	for _, answer := range waiting {
		answer(nil, errors.New(s.name+" stopped"))
	}
	if conn == nil {
		return
	}
	go func() {
		time.Sleep(200 * time.Millisecond) // for the last words to be written
		close(s.gone)
		conn.Close()
	}()
}

// The open file.

func (s *lspServer) open(p *previewPane) {
	if s.doc != nil && s.doc != p {
		s.doc.code.srv = nil
		s.closeDoc()
	}
	s.doc, s.uri, s.stale = p, fileURI(p.path), false
	s.version++
	s.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
		"uri": s.uri, "languageId": p.code.tools.id, "version": s.version, "text": p.doc.text(),
	}})
}

func (s *lspServer) closeDoc() {
	if s.ready && s.uri != "" {
		s.notify("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": s.uri}})
	}
	s.doc, s.uri = nil, ""
}

// lspChange tells the server of a change about to be made.
func (p *previewPane) lspChange(from, to docPos, text string) {
	p.moveProblems(from, to, text)
	s := p.code.srv
	if s == nil || !s.ready || s.doc != p || s.syncKind == 0 {
		return
	}
	if s.syncKind != 2 {
		s.stale = true
		p.code.flushDue = time.Now().Add(300 * time.Millisecond)
		return
	}
	s.version++
	s.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": s.uri, "version": s.version},
		"contentChanges": []any{map[string]any{"range": lspRange{lspPos(p.doc.lines, from, s.enc), lspPos(p.doc.lines, to, s.enc)}, "text": text}},
	})
}

// flush tells a server that takes only whole texts of the last changes.
func (s *lspServer) flush() {
	if !s.stale || s.doc == nil {
		return
	}
	s.stale = false
	s.version++
	s.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": s.uri, "version": s.version},
		"contentChanges": []any{map[string]any{"text": s.doc.doc.text()}},
	})
}

func (p *previewPane) toldSaved(text string) {
	s := p.code.srv
	if s == nil || !s.ready || s.doc != p {
		return
	}
	s.flush()
	m := map[string]any{"textDocument": map[string]any{"uri": s.uri}}
	if s.withText {
		m["text"] = text
	}
	s.notify("textDocument/didSave", m)
}

// about is the start of a request about a place in the open file.
func (s *lspServer) about(p *previewPane, at docPos) map[string]any {
	return map[string]any{"textDocument": map[string]any{"uri": s.uri}, "position": lspPos(p.doc.lines, at, s.enc)}
}
