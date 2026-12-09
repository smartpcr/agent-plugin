package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// fakeServer is a scripted server behind the Conn seam: it logs every message
// with its generation (one per started process) and can die on chosen calls.
type fakeServer struct {
	mu      sync.Mutex
	log     []string
	dials   int
	calls   int
	crashOn map[int]bool
	noSync  bool // the server takes no didOpen/didClose
	publish bool // didOpen and didChange draw a diagnostics report
	// clearOn, when set, makes a didClose draw an empty report carrying these
	// extra fields; it reaches the client only with the next didOpen, as a
	// clearing report still in flight when the document is reopened does.
	clearOn   *string
	cleared   bool
	late      chan struct{} // when set, the real report waits for it to close
	hold      chan struct{}
	answer    string
	on        Notifications
	conns     []*fakeConn
	dialError error
}

type fakeConn struct {
	s      *fakeServer
	gen    int
	done   chan struct{}
	once   sync.Once
	closed chan struct{}
}

func (s *fakeServer) dial(_ context.Context, on Notifications) (Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dialError != nil {
		return nil, s.dialError
	}
	s.dials++
	s.on = on
	c := &fakeConn{s: s, gen: s.dials, done: make(chan struct{}), closed: make(chan struct{})}
	s.conns = append(s.conns, c)
	return c, nil
}

func (s *fakeServer) entries() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.log...)
}

func (c *fakeConn) exited() error {
	return herr.New(ReasonServerExited, "the fake server exited")
}

func (c *fakeConn) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	s := c.s
	s.mu.Lock()
	s.calls++
	n := s.calls
	s.log = append(s.log, fmt.Sprintf("%d %s", c.gen, method))
	hold, answer := s.hold, s.answer
	s.mu.Unlock()
	if s.crashOn[n] {
		c.once.Do(func() { close(c.done) })
	}
	select {
	case <-c.done:
		return nil, c.exited()
	default:
	}
	if hold != nil && n == 1 {
		<-hold
	}
	if answer == "" {
		answer = "null"
	}
	return json.RawMessage(answer), nil
}

func (c *fakeConn) Notify(_ context.Context, method string, params any) error {
	select {
	case <-c.done:
		return c.exited()
	default:
	}
	b, _ := json.Marshal(params)
	var p struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Version int    `json:"version"`
		} `json:"textDocument"`
	}
	_ = json.Unmarshal(b, &p)
	s := c.s
	s.mu.Lock()
	s.log = append(s.log, fmt.Sprintf("%d %s v%d", c.gen, method, p.TextDocument.Version))
	publish, on, late := s.publish, s.on, s.late
	clearing := ""
	switch {
	case method == "textDocument/didClose":
		s.cleared = s.clearOn != nil
	case s.cleared:
		s.cleared = false
		clearing = `{"uri":"` + p.TextDocument.URI + `"` + *s.clearOn + `,"diagnostics":[]}`
	}
	s.mu.Unlock()
	if clearing != "" {
		on("textDocument/publishDiagnostics", json.RawMessage(clearing))
	}
	if publish && method != "textDocument/didClose" {
		report := json.RawMessage(fmt.Sprintf(`{"uri":%q,"version":%d,"diagnostics":[{"range":{"start":{"line":0,"character":1},"end":{"line":0,"character":2}},"severity":1,"code":7,"message":"broken"}]}`,
			p.TextDocument.URI, p.TextDocument.Version))
		if late == nil {
			on("textDocument/publishDiagnostics", report)
		} else {
			go func() {
				<-late
				on("textDocument/publishDiagnostics", report)
			}()
		}
	}
	return nil
}

func (c *fakeConn) OpenClose() bool       { return !c.s.noSync }
func (c *fakeConn) Done() <-chan struct{} { return c.done }
func (c *fakeConn) Close(context.Context) error {
	c.once.Do(func() { close(c.done) })
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

var testFile = filepath.Join(string(filepath.Separator)+"work", "a.go")

func newTestClient(s *fakeServer, o ClientOptions) *Client {
	o.Dial = s.dial
	o.Languages = map[string]string{".go": "go"}
	return NewClient(o)
}

func definition(text string) Query {
	return Query{Operation: OpDefinition, Path: testFile, Text: text, Position: Position{Line: 0, Character: 3}}
}

// A server answering with a negative coordinate gets a malformed-response
// error, never a Location the tool would index with.
func TestClientRefusesANegativeCoordinate(t *testing.T) {
	s := &fakeServer{answer: `{"uri":"` + FileURI(testFile) + `","range":{"start":{"line":-1,"character":0},"end":{"line":0,"character":1}}}`}
	c := newTestClient(s, ClientOptions{})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if res, err := c.Query(t.Context(), definition("x")); !herr.Has(err, ReasonMalformedResponse) {
		t.Fatalf("negative line: %+v %v", res, err)
	}
}

func TestClientRetriesOnceAfterCrashAndReplaysOpenDocuments(t *testing.T) {
	s := &fakeServer{crashOn: map[int]bool{2: true},
		answer: `{"uri":"` + FileURI(testFile) + `","range":{"start":{"line":4,"character":5},"end":{"line":4,"character":9}}}`}
	c := newTestClient(s, ClientOptions{})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	for i := range 2 {
		res, err := c.Query(t.Context(), definition("package a"))
		if err != nil {
			t.Fatalf("query %d: %v", i+1, err)
		}
		if len(res.Locations) != 1 || res.Locations[0].Path != testFile || res.Locations[0].Range.Start.Line != 4 {
			t.Fatalf("query %d: %+v", i+1, res)
		}
	}
	want := []string{
		"1 textDocument/didOpen v1", "1 textDocument/definition", "1 textDocument/didClose v0",
		"1 textDocument/didOpen v2", "1 textDocument/definition",
		"2 textDocument/didOpen v2", "2 textDocument/definition", "2 textDocument/didClose v0",
	}
	if got := s.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("log:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if s.dials != 2 {
		t.Fatalf("dials = %d, want one restart", s.dials)
	}
}

func TestClientSecondCrashIsServerExited(t *testing.T) {
	s := &fakeServer{crashOn: map[int]bool{1: true, 2: true}}
	c := newTestClient(s, ClientOptions{})
	_, err := c.Query(t.Context(), definition("package a"))
	if !herr.Has(err, ReasonServerExited) {
		t.Fatalf("err = %v, want %s", err, ReasonServerExited)
	}
	if s.dials != 2 {
		t.Fatalf("dials = %d, want exactly one retry", s.dials)
	}
	if c.Running() {
		t.Fatal("a dead server is still counted as running")
	}
}

func TestClientSharesOneOpenDocumentAndResendsAChange(t *testing.T) {
	hold := make(chan struct{})
	s := &fakeServer{hold: hold}
	c := newTestClient(s, ClientOptions{})
	first := make(chan error, 1)
	go func() {
		_, err := c.Query(context.Background(), definition("v1"))
		first <- err
	}()
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	waitFor(t, func() bool { return len(s.entries()) == 2 })
	if _, err := c.Query(t.Context(), definition("v1")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Query(t.Context(), definition("v2")); err != nil {
		t.Fatal(err)
	}
	close(hold)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	want := []string{
		"1 textDocument/didOpen v1", "1 textDocument/definition", "1 textDocument/definition",
		"1 textDocument/didChange v2", "1 textDocument/definition", "1 textDocument/didClose v0",
	}
	if got := s.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("log:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestClientSendsNoDocumentToAServerWithoutOpenClose(t *testing.T) {
	s := &fakeServer{noSync: true, crashOn: map[int]bool{1: true}}
	c := newTestClient(s, ClientOptions{})
	if _, err := c.Query(t.Context(), definition("x")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.entries(), ","); got != "1 textDocument/definition,2 textDocument/definition" {
		t.Fatalf("log = %s", got)
	}
}

func TestClientStopsTheServerWhenIdle(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := &fakeServer{}
	c := newTestClient(s, ClientOptions{IdleTimeout: time.Minute, Clock: clk})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if _, err := c.Query(t.Context(), definition("x")); err != nil {
		t.Fatal(err)
	}
	if !clk.BlockUntil(1, 10*time.Second) {
		t.Fatal("no idle timer armed")
	}
	clk.Advance(2 * time.Minute)
	select {
	case <-s.conns[0].closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the idle server was not stopped")
	}
	waitFor(t, func() bool { return !c.Running() })
	if _, err := c.Query(t.Context(), definition("x")); err != nil || s.dials != 2 {
		t.Fatalf("restart after idle: err=%v dials=%d", err, s.dials)
	}
}

func TestClientDiagnosticsWaitForTheNextReportElseStale(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := &fakeServer{publish: true}
	c := newTestClient(s, ClientOptions{Clock: clk})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	q := Query{Operation: OpDiagnostics, Path: testFile, Text: "x", Wait: time.Second}
	res, err := c.Query(t.Context(), q)
	if err != nil || res.Stale || len(res.Diagnostics) != 1 {
		t.Fatalf("fresh: %+v %v", res, err)
	}
	if d := res.Diagnostics[0]; d.Severity != "error" || d.Code != "7" || d.Message != "broken" {
		t.Fatalf("diagnostic = %+v", d)
	}
	s.mu.Lock()
	s.publish = false
	s.mu.Unlock()
	q.Text = "y"
	done := make(chan Result, 1)
	go func() {
		r, _ := c.Query(context.Background(), q)
		done <- r
	}()
	if !clk.BlockUntil(1, 10*time.Second) {
		t.Fatal("diagnostics did not wait")
	}
	clk.Advance(time.Second)
	if r := <-done; !r.Stale || len(r.Diagnostics) != 1 {
		t.Fatalf("after a change with no report: %+v", r)
	}
}

// A report from a replaced server is never fresh: the document was replayed to
// the new server with a changed text, which has not reported on it yet.
func TestClientDiagnosticsOfAReplacedServerAreStale(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	hold := make(chan struct{})
	s := &fakeServer{publish: true, hold: hold}
	c := newTestClient(s, ClientOptions{Clock: clk})
	first := make(chan error, 1)
	go func() {
		_, err := c.Query(context.Background(), definition("x"))
		first <- err
	}()
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	waitFor(t, func() bool { return len(s.entries()) == 2 })
	s.mu.Lock()
	s.publish = false
	s.mu.Unlock()
	_ = s.conns[0].Close(t.Context())
	done := make(chan Result, 1)
	go func() {
		r, _ := c.Query(context.Background(), Query{Operation: OpDiagnostics, Path: testFile, Text: "y", Wait: time.Second})
		done <- r
	}()
	if !clk.BlockUntil(1, 10*time.Second) {
		t.Fatal("diagnostics of the replacement server were not awaited")
	}
	clk.Advance(time.Second)
	if r := <-done; !r.Stale || len(r.Diagnostics) != 1 {
		t.Fatalf("diagnostics after replacement: %+v", r)
	}
	close(hold)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if got := s.entries(); got[2] != "2 textDocument/didOpen v2" {
		t.Fatalf("replay: %v", got)
	}
}

// A server answers didClose with an empty report, which may still be in flight
// when the next query reopens the document (versionless as pyright sends it, or
// carrying the closed copy's version). It is never the fresh answer for the
// reopened copy: the query waits for the report on the version it sent.
func TestClientDiagnosticsIgnoreTheClearingReportOfAClosedDocument(t *testing.T) {
	for name, fields := range map[string]string{"versionless": "", "closed version": `,"version":1`} {
		t.Run(name, func(t *testing.T) {
			clk := clock.NewManual(time.Unix(0, 0))
			s := &fakeServer{publish: true, clearOn: &fields}
			c := newTestClient(s, ClientOptions{Clock: clk})
			t.Cleanup(func() { _ = c.Close(context.Background()) })
			q := Query{Operation: OpDiagnostics, Path: testFile, Text: "x", Wait: time.Second}
			if res, err := c.Query(t.Context(), q); err != nil || res.Stale || len(res.Diagnostics) != 1 {
				t.Fatalf("first: %+v %v", res, err)
			}
			late := make(chan struct{})
			s.mu.Lock()
			s.late = late
			s.mu.Unlock()
			done := make(chan Result, 1)
			go func() {
				r, _ := c.Query(context.Background(), q)
				done <- r
			}()
			select {
			case r := <-done:
				t.Fatalf("answered before the reopened copy's report: %+v", r)
			case <-waitArmed(clk):
			}
			close(late)
			if r := <-done; r.Stale || len(r.Diagnostics) != 1 {
				t.Fatalf("after the reopened copy's report: %+v", r)
			}
			if got := s.entries(); got[2] != "1 textDocument/didOpen v2" {
				t.Fatalf("reopen: %v", got)
			}
		})
	}
}

// waitArmed is closed once a timer is armed on clk.
func waitArmed(clk *clock.Manual) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		if clk.BlockUntil(1, 10*time.Second) {
			close(ch)
		}
	}()
	return ch
}

func TestClientReportsIndexing(t *testing.T) {
	s := &fakeServer{}
	c := newTestClient(s, ClientOptions{})
	if _, err := c.Query(t.Context(), definition("x")); err != nil {
		t.Fatal(err)
	}
	s.on("$/progress", json.RawMessage(`{"token":"idx","value":{"kind":"begin"}}`))
	if res, _ := c.Query(t.Context(), definition("x")); !res.Indexing {
		t.Fatal("indexing not reported")
	}
	s.on("$/progress", json.RawMessage(`{"token":"idx","value":{"kind":"end"}}`))
	if res, _ := c.Query(t.Context(), definition("x")); res.Indexing {
		t.Fatal("indexing still reported after its end")
	}
}

func TestClientClosedAndDialFailure(t *testing.T) {
	s := &fakeServer{dialError: herr.New(ReasonSpawnFailed, "no such server")}
	c := newTestClient(s, ClientOptions{})
	if _, err := c.Query(t.Context(), definition("x")); !herr.Has(err, ReasonSpawnFailed) {
		t.Fatalf("err = %v", err)
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Query(t.Context(), definition("x")); !herr.Has(err, ReasonUnavailable) {
		t.Fatalf("after close: %v", err)
	}
}

// waitFor polls cond on a short ticker until it holds or ten seconds pass.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(10 * time.Second)
	for !cond() {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("condition not reached")
		}
	}
}
