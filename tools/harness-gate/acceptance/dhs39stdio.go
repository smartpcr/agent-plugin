package acceptance

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// SplitCommandLines parses the command lines of a DH-S-39 variable: ';' separates
// command lines and blanks separate arguments, both only outside double quotes; a
// double-quoted run is taken literally, backslashes included, so a Windows path
// with spaces is written "C:\Program Files\Server\server.exe" --stdio. An empty
// line is dropped; an unterminated quote is an error.
func SplitCommandLines(s string) ([][]string, error) {
	var lines [][]string
	var argv []string
	var arg strings.Builder
	inQuote, quoted := false, false
	endArg := func() {
		if arg.Len() > 0 || quoted {
			argv = append(argv, arg.String())
		}
		arg.Reset()
		quoted = false
	}
	for _, r := range s {
		switch {
		case r == '"':
			inQuote, quoted = !inQuote, true
		case inQuote:
			arg.WriteRune(r)
		case r == ';':
			endArg()
			if len(argv) > 0 {
				lines = append(lines, argv)
			}
			argv = nil
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			endArg()
		default:
			arg.WriteRune(r)
		}
	}
	if inQuote {
		return nil, errors.New("unterminated double quote")
	}
	endArg()
	if len(argv) > 0 {
		lines = append(lines, argv)
	}
	return lines, nil
}

// StdioProcess is a started process spoken to one JSON-RPC message per line over
// its standard input and output.
type StdioProcess struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan []byte
	exit  chan struct{}
	err   error
	once  sync.Once
	// quit, once closed, turns the reader into a drain: lines nobody will Result
	// are discarded, so a verbose process never blocks on a full pipe. read is
	// closed when the reader has ended. out is the pipe's read end, owned here so
	// cleanup can close it when a process the child started still holds the write
	// end; closing it ends the reader's pending read.
	quit     chan struct{}
	quitOnce sync.Once
	read     chan struct{}
	out      *os.File
}

// StartStdio starts argv with env (nil inherits this process's environment).
// Its output is an os.Pipe read by one goroutine, so the process can be reaped at
// any time without losing what it already wrote. That goroutine never blocks
// once Close or Kill began, and both wait for it to end.
func StartStdio(argv []string, env []string) (*StdioProcess, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty command line")
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdout = env, pw
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	pw.Close()
	if err != nil {
		pr.Close()
		return nil, err
	}
	p := &StdioProcess{cmd: cmd, in: in, lines: make(chan []byte, 16), exit: make(chan struct{}), quit: make(chan struct{}), read: make(chan struct{}), out: pr}
	go func() {
		defer close(p.read)
		defer pr.Close()
		defer close(p.lines)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			select {
			case p.lines <- append([]byte(nil), sc.Bytes()...):
			case <-p.quit:
			}
		}
		// An over-long line stops the scanner; the rest is still drained.
		io.Copy(io.Discard, pr)
	}()
	go func() { p.err = cmd.Wait(); close(p.exit) }()
	return p, nil
}

// Send writes msg as one line.
func (p *StdioProcess) Send(msg string) error {
	_, err := io.WriteString(p.in, msg+"\n")
	return err
}

// Result reads lines until the JSON-RPC response id, skipping notifications,
// requests and other responses, and returns its result; an error response, the
// end of the output or ctx's end fails it.
func (p *StdioProcess) Result(ctx context.Context, id int) (map[string]any, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("no response to request %d: %w", id, ctx.Err())
		case line, ok := <-p.lines:
			if !ok {
				return nil, fmt.Errorf("output closed before the response to request %d", id)
			}
			var m struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Result map[string]any  `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if json.Unmarshal(line, &m) != nil || m.ID == nil || *m.ID != id || m.Method != "" {
				continue
			}
			if len(m.Error) > 0 && string(m.Error) != "null" {
				return nil, fmt.Errorf("request %d answered with error %s", id, m.Error)
			}
			if m.Result == nil {
				return nil, fmt.Errorf("request %d answered with no result", id)
			}
			return m.Result, nil
		}
	}
}

// Close stops reading (later output is drained, not kept), closes the process's
// input and waits up to grace for it to exit and its output to end; one that does
// not exit is killed. Only an exit of status 0, with the output closed, within
// grace is nil.
func (p *StdioProcess) Close(grace time.Duration) error {
	p.stopReading()
	p.in.Close()
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-p.exit:
	case <-t.C:
		p.Kill()
		return fmt.Errorf("did not exit within %s of its input closing; killed", grace)
	}
	select {
	case <-p.read:
	case <-t.C:
		p.release()
		return fmt.Errorf("exited, but its output stayed open %s after its input closed (a process it started holds it); output closed", grace)
	}
	var exit *exec.ExitError
	if errors.As(p.err, &exit) {
		return fmt.Errorf("exited %d", exit.ExitCode())
	}
	return p.err
}

// Kill ends the process if it still runs, reaps it and waits up to
// s39StdioGrace for its output to end, then closes the output and waits for the
// reader: it returns with no goroutine or handle of p left. It is safe to call
// twice and after Close.
func (p *StdioProcess) Kill() {
	p.once.Do(func() {
		p.stopReading()
		select {
		case <-p.exit:
		default:
			p.cmd.Process.Kill()
			<-p.exit
		}
		p.in.Close()
		select {
		case <-p.read:
		case <-time.After(s39StdioGrace):
			p.release()
		}
	})
}

// release closes the output pipe under a reader still waiting on it, because a
// descendant of the process holds its write end, and waits for the reader to end.
func (p *StdioProcess) release() {
	p.out.Close()
	<-p.read
}

func (p *StdioProcess) stopReading() { p.quitOnce.Do(func() { close(p.quit) }) }

// ACPAgentCommand is the harness-gate subcommand that serves ServeACPProbeAgent.
const ACPAgentCommand = "acp-probe-agent"

// ServeACPProbeAgent is the agent side of the acp-client preflight: the E7 ACP
// client, started by the probe, launches it and sends initialize. It answers
// initialize (protocol version 1), session/new and session/prompt (end_turn) so a
// scripted client completes, any other request with method not found, and writes
// one "<method> answered" line to report per request it answered with a result.
func ServeACPProbeAgent(r io.Reader, w io.Writer, report io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 || m.Method == "" {
			continue
		}
		resp := map[string]any{"jsonrpc": "2.0", "id": m.ID}
		switch m.Method {
		case "initialize":
			resp["result"] = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}, "authMethods": []any{}, "agentInfo": map[string]any{"name": "dsh-s39-probe-agent", "version": "1"}}
		case "session/new":
			resp["result"] = map[string]any{"sessionId": "dsh-s39-probe"}
		case "session/prompt":
			resp["result"] = map[string]any{"stopReason": "end_turn"}
		default:
			resp["error"] = map[string]any{"code": -32601, "message": "method not found: " + m.Method}
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
		if _, ok := resp["result"]; ok {
			fmt.Fprintf(report, "%s answered\n", m.Method)
		}
	}
	return sc.Err()
}

// RunACPProbeAgent is the acp-probe-agent subcommand: "--report <file>" names the
// file its answers are appended to.
func RunACPProbeAgent(args []string, in io.Reader, out io.Writer, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "--report" {
		fmt.Fprintf(stderr, "usage: harness-gate %s --report <file>\n", ACPAgentCommand)
		return 2
	}
	f, err := os.OpenFile(args[1], os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", ACPAgentCommand, err)
		return 2
	}
	defer f.Close()
	if err := ServeACPProbeAgent(in, out, f); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", ACPAgentCommand, err)
		return 1
	}
	return 0
}
