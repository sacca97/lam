package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The editor's language servers and formatters are programs installed on the
// machine a file is on. This machine's run here; a host's are run by its
// server, which passes what they read and write along.

const (
	toolTime    = 30 * time.Second // the longest a formatter may take
	toolOutput  = 8 << 20
	toolGoodbye = 2 * time.Second // for a language server to end by itself
)

type toolRequest struct {
	Argv []string `json:"argv"`
	Dir  string   `json:"dir"`
}

type toolResult struct {
	Out  string `json:"out"`
	Err  string `json:"err,omitempty"`
	Code int    `json:"code"`
}

// findToolsRequest asks which programs are installed, and which folder above
// File is the project it belongs to: the nearest with one of Markers in it.
type findToolsRequest struct {
	File    string   `json:"file"`
	Names   []string `json:"names"`
	Markers []string `json:"markers"`
}

type foundTools struct {
	Names []string `json:"names"`
	Root  string   `json:"root"`
}

func findTools(r findToolsRequest) (foundTools, error) {
	f := foundTools{Names: []string{}}
	if !filepath.IsAbs(r.File) {
		return f, errors.New("the path must be absolute")
	}
	for _, n := range r.Names[:min(len(r.Names), 64)] {
		if _, err := exec.LookPath(n); err == nil {
			f.Names = append(f.Names, n)
		}
	}
	f.Root = filepath.Dir(filepath.Clean(r.File))
	home, _ := os.UserHomeDir()
	for i, d := 0, f.Root; i < maxRepoParents; i++ {
		// A home folder or one all may write to (/tmp) is no project, whatever
		// lies in it.
		if st, err := os.Stat(d); err != nil || d == home || st.Mode()&os.ModeSticky != 0 {
			break
		}
		for _, m := range append(r.Markers[:min(len(r.Markers), 16):min(len(r.Markers), 16)], ".git") {
			if _, err := os.Lstat(filepath.Join(d, m)); err == nil {
				f.Root = d
				return f, nil
			}
		}
		up := filepath.Dir(d)
		if up == d {
			break
		}
		d = up
	}
	return f, nil
}

func toolCommand(r toolRequest) (*exec.Cmd, error) {
	if len(r.Argv) == 0 || r.Argv[0] == "" {
		return nil, errors.New("no program to run")
	}
	cmd := exec.Command(r.Argv[0], r.Argv[1:]...)
	cmd.Dir = r.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // what it starts ends with it
	cmd.WaitDelay = time.Second
	return cmd, nil
}

// runTool runs a program to its end, with input to read.
func runTool(r toolRequest, input []byte) (toolResult, error) {
	cmd, err := toolCommand(r)
	if err != nil {
		return toolResult{}, err
	}
	out, errs := &cappedBuffer{max: toolOutput}, &cappedBuffer{max: 16 << 10}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), out, errs
	if err := cmd.Start(); err != nil {
		return toolResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolTime)
	stop := context.AfterFunc(ctx, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	err = cmd.Wait()
	late := !stop()
	cancel()
	switch {
	case late:
		return toolResult{}, errors.New(r.Argv[0] + " took too long")
	case out.full:
		return toolResult{}, errors.New(r.Argv[0] + " wrote too much")
	case err != nil && cmd.ProcessState == nil:
		return toolResult{}, err
	}
	return toolResult{Out: out.String(), Err: errs.String(), Code: cmd.ProcessState.ExitCode()}, nil
}

// cappedBuffer keeps the first max bytes written to it.
type cappedBuffer struct {
	bytes.Buffer
	max  int
	full bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room < len(p) {
		b.full = true
		b.Buffer.Write(p[:max(0, room)])
	} else {
		b.Buffer.Write(p)
	}
	return len(p), nil
}

// toolProcess is a program that runs along: what is read from it is what it
// writes, and the other way round.
type toolProcess struct {
	in   io.WriteCloser
	out  io.ReadCloser
	cmd  *exec.Cmd
	once sync.Once
	gone chan struct{}
}

func startTool(r toolRequest) (*toolProcess, error) {
	cmd, err := toolCommand(r)
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Its own pipe: Wait would close cmd's with the last words still in it.
	out, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = w
	err = cmd.Start()
	w.Close()
	if err != nil {
		out.Close()
		return nil, err
	}
	p := &toolProcess{in: in, out: out, cmd: cmd, gone: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.gone)
	}()
	return p, nil
}

func (p *toolProcess) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *toolProcess) Write(b []byte) (int, error) { return p.in.Write(b) }

// Close ends the program: it is told that nothing more comes, and killed if
// it stays.
func (p *toolProcess) Close() error {
	p.once.Do(func() {
		p.in.Close()
		go func() {
			select {
			case <-p.gone:
			case <-time.After(toolGoodbye):
			}
			// Also what it left running, in a group of its own.
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			<-p.gone
			p.out.Close()
		}()
	})
	return nil
}

func answerAboutTools(req request, payload []byte) ([]byte, error) {
	if req == reqFindTools {
		var r findToolsRequest
		if err := json.Unmarshal(payload, &r); err != nil {
			return nil, err
		}
		f, err := findTools(r)
		if err != nil {
			return nil, err
		}
		return json.Marshal(f)
	}
	var r toolRequest
	input, err := cutRequest(payload, &r)
	if err != nil {
		return nil, err
	}
	res, err := runTool(r, input)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

// tool makes conn the input and output of a program, until either ends. The
// server stays for as long.
func (s *lamServer) tool(conn net.Conn, payload []byte) {
	var r toolRequest
	err := json.Unmarshal(payload, &r)
	var p *toolProcess
	if err == nil {
		p, err = startTool(r)
	}
	if err != nil {
		_ = writeFrame(conn, answerFailed, []byte(err.Error()))
		return
	}
	defer p.Close()
	if writeFrame(conn, answerOK, nil) != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	s.mu.Lock()
	s.watching++
	s.checkIdleLocked()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.watching--
		s.checkIdleLocked()
		s.mu.Unlock()
	}()
	ended := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(conn, p); ended <- struct{}{} }()
	go func() { _, _ = io.Copy(p, conn); ended <- struct{}{} }()
	select {
	case <-ended:
	case <-s.done:
	}
}

// FindTools says which programs are there and the project a file is in.
func (c *lamClient) FindTools(r findToolsRequest) (f foundTools, err error) {
	payload, err := json.Marshal(r)
	if err != nil {
		return f, err
	}
	resp, err := c.askFilesRaw(reqFindTools, payload)
	if err == nil {
		err = json.Unmarshal(resp, &f)
	}
	return f, err
}

// RunTool runs a program there to its end.
func (c *lamClient) RunTool(r toolRequest, input []byte) (res toolResult, err error) {
	payload, err := joinRequest(r, input)
	if err != nil {
		return res, err
	}
	resp, err := c.askFilesRaw(reqRunTool, payload)
	if err == nil {
		err = json.Unmarshal(resp, &res)
	}
	return res, err
}

// StartTool starts a program there that runs along.
func (c *lamClient) StartTool(r toolRequest) (io.ReadWriteCloser, error) {
	if c.local() {
		return startTool(r)
	}
	conn, err := c.dial(5 * time.Second)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(r)
	const start = 15 * time.Second
	timer := time.AfterFunc(start, func() { _ = conn.Close() })
	if err == nil {
		err = writeFrame(conn, reqStartTool, payload)
	}
	if err == nil {
		_, err = readAnswer(conn)
	}
	if !timer.Stop() && err == nil {
		err = errors.New("the host did not answer")
	}
	if err != nil {
		conn.Close()
		if errors.Is(err, io.EOF) {
			err = errOldServer{c.host}
		}
		return nil, err
	}
	return conn, nil
}

// firstLine is the first line of what a program said that says anything.
func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// kill ends the program at once.
func (p *toolProcess) kill() { _ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) }
