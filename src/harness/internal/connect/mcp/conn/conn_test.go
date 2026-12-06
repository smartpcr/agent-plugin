package conn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pipeServe serves srv on in-process pipes and returns the client's Spec and the
// server's output writer, which a test closes to cut the connection.
func pipeServe(t *testing.T, srv *Server) (Spec, *io.PipeWriter) {
	t.Helper()
	spec, cut, _ := pipeServeWatched(t, srv)
	return spec, cut
}

// pipeServeWatched is pipeServe that also returns a channel closed once the
// server has seen its input end and has closed its output.
func pipeServeWatched(t *testing.T, srv *Server) (Spec, *io.PipeWriter, <-chan struct{}) {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ctx, c2sR, s2cW)
		_ = s2cW.Close()
	}()
	t.Cleanup(func() {
		cancel()
		_ = c2sW.Close()
		_ = s2cW.Close()
		<-served
	})
	return Spec{Stdio: &Stdio{In: s2cR, Out: c2sW}}, s2cW, served
}

func dial(t *testing.T, spec Spec) *Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Dial(ctx, spec)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		s.Close(cctx)
	})
	return s
}

func text(s string) Result { return Result{Blocks: []Block{{Type: "text", Text: s}}} }

func stubServer(release <-chan struct{}) *Server {
	srv := NewServer("stub", "1.0.0", "Use echo to repeat text.")
	srv.AddTool(Tool{Name: "echo", Description: "Repeats text.", InputSchema: json.RawMessage(
		`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)},
		func(_ context.Context, args json.RawMessage) (Result, error) {
			var in struct{ Text string }
			if err := json.Unmarshal(args, &in); err != nil {
				return Result{}, err
			}
			return text(in.Text), nil
		})
	srv.AddTool(Tool{Name: "fail", Description: "Always fails."}, func(context.Context, json.RawMessage) (Result, error) {
		r := text("it broke")
		r.IsError = true
		return r, nil
	})
	srv.AddTool(Tool{Name: "boom", Description: "Errors at the protocol level."}, func(context.Context, json.RawMessage) (Result, error) {
		return Result{}, errors.New("boom")
	})
	srv.AddTool(Tool{Name: "hang", Description: "Waits for release."}, func(ctx context.Context, _ json.RawMessage) (Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return text("late"), nil
	})
	srv.AddTool(Tool{Name: "async", Description: "Task only.", TaskRequired: true}, func(context.Context, json.RawMessage) (Result, error) {
		return text("never"), nil
	})
	srv.AddPrompt(Prompt{Name: "greet", Description: "Greets.", Arguments: []PromptArgument{{Name: "who", Required: true}}},
		func(_ context.Context, args map[string]string) ([]PromptMessage, error) {
			return []PromptMessage{{Role: "user", Block: Block{Type: "text", Text: "hello " + args["who"]}}}, nil
		})
	srv.AddResource(Resource{URI: "stub://readme", Name: "readme", MIMEType: "text/plain"},
		func(_ context.Context, uri string) ([]Block, error) {
			return []Block{{Type: "text", Text: "read me", URI: uri, MIMEType: "text/plain"}}, nil
		})
	return srv
}

func TestDialStdioListsAndCalls(t *testing.T) {
	spec, _ := pipeServe(t, stubServer(nil))
	s := dial(t, spec)
	ctx := context.Background()

	info := s.Server()
	if info.Name != "stub" || info.Instructions != "Use echo to repeat text." || !info.Tools || !info.Prompts || !info.Resources {
		t.Fatalf("server info = %+v", info)
	}
	tools, err := s.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := map[string]Tool{}
	for _, tl := range tools {
		byName[tl.Name] = tl
	}
	if len(byName) != 5 || !byName["async"].TaskRequired || byName["echo"].TaskRequired {
		t.Fatalf("tools = %+v", tools)
	}
	if !strings.Contains(string(byName["echo"].InputSchema), `"required":["text"]`) {
		t.Fatalf("echo schema = %s", byName["echo"].InputSchema)
	}

	res, err := s.CallTool(ctx, "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil || res.IsError || len(res.Blocks) != 1 || res.Blocks[0].Text != "hi" {
		t.Fatalf("CallTool echo = %+v, %v", res, err)
	}

	prompts, err := s.ListPrompts(ctx)
	if err != nil || len(prompts) != 1 || prompts[0].Name != "greet" || !prompts[0].Arguments[0].Required {
		t.Fatalf("ListPrompts = %+v, %v", prompts, err)
	}
	msgs, err := s.GetPrompt(ctx, "greet", map[string]string{"who": "ann"})
	if err != nil || len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Block.Text != "hello ann" {
		t.Fatalf("GetPrompt = %+v, %v", msgs, err)
	}

	page, err := s.ListResources(ctx, "")
	if err != nil || len(page.Resources) != 1 || page.Resources[0].URI != "stub://readme" {
		t.Fatalf("ListResources = %+v, %v", page, err)
	}
	blocks, err := s.ReadResource(ctx, "stub://readme")
	if err != nil || len(blocks) != 1 || blocks[0].Text != "read me" {
		t.Fatalf("ReadResource = %+v, %v", blocks, err)
	}
}

func TestErrorKinds(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	spec, cut := pipeServe(t, stubServer(release))
	s := dial(t, spec)
	ctx := context.Background()

	res, err := s.CallTool(ctx, "fail", nil)
	if KindOf(err) != ToolError || !res.IsError || res.Blocks[0].Text != "it broke" {
		t.Fatalf("isError: %+v, %v", res, err)
	}
	if _, err := s.CallTool(ctx, "boom", nil); KindOf(err) != RequestFailed {
		t.Fatalf("handler error: %v", err)
	}
	if _, err := s.CallTool(ctx, "missing", nil); KindOf(err) != RequestFailed {
		t.Fatalf("unknown tool: %v", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, err := s.CallTool(cctx, "hang", nil); !errors.Is(err, context.Canceled) || KindOf(err) != "" {
		t.Fatalf("caller cancel: %v", err)
	}

	errc := make(chan error, 1)
	go func() { _, err := s.CallTool(ctx, "hang", nil); errc <- err }()
	time.Sleep(100 * time.Millisecond)
	_ = cut.Close()
	if err := <-errc; KindOf(err) != ConnectionClosed || ConnectionClosed.OutcomeKnown() {
		t.Fatalf("drop mid-call: %v", err)
	}
	<-s.Done()
	if _, err := s.CallTool(ctx, "echo", json.RawMessage(`{"text":"x"}`)); KindOf(err) != ServerUnavailable {
		t.Fatalf("after done: %v", err)
	}
}

// rawServer answers JSON-RPC lines with reply; it lets a test send what no
// conforming server would.
func rawServer(t *testing.T, reply func(method string, params json.RawMessage) string) Spec {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	go func() {
		defer s2cW.Close()
		sc := bufio.NewScanner(c2sR)
		for sc.Scan() {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &msg) != nil || len(msg.ID) == 0 {
				continue
			}
			line := `{"jsonrpc":"2.0","id":` + string(msg.ID) + `,` + reply(msg.Method, msg.Params) + "}\n"
			if _, err := s2cW.Write([]byte(line)); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { _ = c2sW.Close() })
	return Spec{Stdio: &Stdio{In: s2cR, Out: c2sW}, Revision: "2025-06-18"}
}

func TestInvalidResultAndPageCap(t *testing.T) {
	pages := 0
	spec := rawServer(t, func(method string, _ json.RawMessage) string {
		switch method {
		case "initialize":
			return `"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"raw","version":"0"}}`
		case "tools/list":
			pages++
			return `"result":{"tools":[{"name":"t","inputSchema":{"type":"object"}}],"nextCursor":"more"}`
		case "tools/call":
			return `"result":{"bogus":1}`
		}
		return `"error":{"code":-32601,"message":"no"}`
	})
	spec.MaxPages = 3
	s := dial(t, spec)
	if _, err := s.CallTool(context.Background(), "t", nil); KindOf(err) != InvalidResult {
		t.Fatalf("bogus result: %v", err)
	}
	tools, err := s.ListTools(context.Background())
	if KindOf(err) != InvalidResult || tools != nil || pages != 3 {
		t.Fatalf("page cap: tools=%v err=%v pages=%d", tools, err, pages)
	}
}

func TestDialHTTP(t *testing.T) {
	hs := httptest.NewServer(stubServer(nil).HTTPHandler())
	defer hs.Close()
	s := dial(t, Spec{HTTP: &HTTP{URL: hs.URL, Client: hs.Client()}})
	res, err := s.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"over http"}`))
	if err != nil || res.Blocks[0].Text != "over http" {
		t.Fatalf("CallTool over HTTP = %+v, %v", res, err)
	}
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if r := s.Close(cctx); !r.Confirmed {
		t.Fatalf("Close = %+v", r)
	}
}

func TestDialHTTPUnauthorized(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer hs.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := Dial(ctx, Spec{HTTP: &HTTP{URL: hs.URL, Client: hs.Client()}}); KindOf(err) != AuthorizationRequired {
		t.Fatalf("401: %v", err)
	}
}

func TestCloseConfirmsStdio(t *testing.T) {
	spec, _ := pipeServe(t, stubServer(nil))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Dial(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if r := s.Close(ctx); !r.Confirmed {
		t.Fatalf("Close = %+v", r)
	}
}

// holdLine hands the server's output to the client line by line and holds back
// the first line containing mark until release is closed, so a test can close a
// session while the library's reader is between two lines.
type holdLine struct {
	br      *bufio.Reader
	mark    string
	held    chan struct{}
	release chan struct{}
	pending []byte
}

func (h *holdLine) Read(p []byte) (int, error) {
	if len(h.pending) == 0 {
		line, err := h.br.ReadBytes('\n')
		if len(line) == 0 {
			return 0, err
		}
		if h.mark != "" && bytes.Contains(line, []byte(h.mark)) {
			h.mark = ""
			close(h.held)
			<-h.release
		}
		h.pending = line
	}
	n := copy(p, h.pending)
	h.pending = h.pending[n:]
	return n, nil
}

// TestCloseConfirmsStdioBetweenLines closes the session while the library's
// reader is delivering a line. The reader then stops without reading on, and
// Close must still see the child's stdout end and confirm.
func TestCloseConfirmsStdioBetweenLines(t *testing.T) {
	spec, _, served := pipeServeWatched(t, stubServer(nil))
	h := &holdLine{br: bufio.NewReader(spec.Stdio.In), mark: "held-line",
		held: make(chan struct{}), release: make(chan struct{})}
	spec.Stdio.In = h
	release := sync.OnceFunc(func() { close(h.release) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Dial(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}

	var callErr error
	called := make(chan struct{})
	go func() {
		defer close(called)
		_, callErr = s.CallTool(ctx, "echo", json.RawMessage(`{"text":"held-line"}`))
	}()
	t.Cleanup(func() { <-called })
	var r CloseResult
	closed := make(chan struct{})
	t.Cleanup(func() { <-closed })
	t.Cleanup(release)
	<-h.held // the reader is inside a Read that returns a whole line

	go func() {
		defer close(closed)
		r = s.Close(ctx)
	}()
	<-served // Close has closed stdin, so the library has marked itself closed
	release()

	<-closed
	if !r.Confirmed {
		t.Fatalf("Close = %+v", r)
	}
	// The held answer and the close reach the library together: the call either
	// takes the answer or fails as cut by the close.
	<-called
	if callErr != nil && KindOf(callErr) != ConnectionClosed {
		t.Fatalf("call cut by Close: %v", callErr)
	}
}

// stallCloser is a stdin writer whose Close never returns until released.
type stallCloser struct {
	io.Writer
	release chan struct{}
}

func (s stallCloser) Close() error { <-s.release; return nil }

func TestCloseBoundedByContext(t *testing.T) {
	spec, _ := pipeServe(t, stubServer(nil))
	release := make(chan struct{})
	defer close(release)
	spec.Stdio.Out = stallCloser{Writer: spec.Stdio.Out, release: release}
	s, err := Dial(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	r := s.Close(ctx)
	if r.Confirmed || !errors.Is(r.CleanupErr, context.DeadlineExceeded) {
		t.Fatalf("Close = %+v, want unconfirmed deadline", r)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Close took %v past a 200ms deadline", d)
	}
}

func TestResourcesNotAdvertisedSendsNothing(t *testing.T) {
	var resourceCalls atomic.Int32
	spec := rawServer(t, func(method string, _ json.RawMessage) string {
		switch {
		case method == "initialize":
			return `"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"raw","version":"0"}}`
		case strings.HasPrefix(method, "resources/"):
			resourceCalls.Add(1)
			return `"result":{"resources":[],"resourceTemplates":[]}`
		}
		return `"error":{"code":-32601,"message":"no"}`
	})
	s := dial(t, spec)
	if p, err := s.ListResources(context.Background(), ""); err != nil || len(p.Resources) != 0 {
		t.Fatalf("ListResources = %+v, %v", p, err)
	}
	if p, err := s.ListResourceTemplates(context.Background(), ""); err != nil || len(p.Templates) != 0 {
		t.Fatalf("ListResourceTemplates = %+v, %v", p, err)
	}
	if n := resourceCalls.Load(); n != 0 {
		t.Fatalf("server got %d resource requests, want 0", n)
	}
}

// countingTransport counts the requests that go through the supplied client.
type countingTransport struct {
	n    atomic.Int32
	next http.RoundTripper
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.next.RoundTrip(r)
}

func TestDialHTTPRequiresAndUsesClient(t *testing.T) {
	hs := httptest.NewServer(stubServer(nil).HTTPHandler())
	defer hs.Close()
	if _, err := Dial(context.Background(), Spec{HTTP: &HTTP{URL: hs.URL}}); err == nil {
		t.Fatal("Dial without a client succeeded")
	}
	ct := &countingTransport{next: hs.Client().Transport}
	s := dial(t, Spec{HTTP: &HTTP{URL: hs.URL, Client: &http.Client{Transport: ct}}})
	before := ct.n.Load()
	if _, err := s.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if before == 0 || ct.n.Load() <= before {
		t.Fatalf("supplied transport saw %d then %d requests", before, ct.n.Load())
	}
}
