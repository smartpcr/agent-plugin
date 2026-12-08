//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/sdkserver"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The e2e suite of Stage 5.3 (DH-D-SDK-7, DH-D-PYSDK-5). The Go scenarios drive
// the real sdkserver over in-memory pipes (Conn.Serve, the transport production
// uses) on a memstore session store, the scripted fake model and the approval
// service over an interaction registry: the in-process proof the plan names. The
// Python scenario runs DH-T-PYSDK-14 with the lane's CPython (a missing
// interpreter fails the preflight, never skips), and the generator scenario runs
// the real genref command into a temp dir and compares with the committed files.

var cdtOuterT *testing.T

const (
	// cdtRoute is the route the fake model answers on.
	cdtRoute vocab.RouteID = "r/e2e-client-tools"
	// cdtWithin bounds every wait on the server or the model.
	cdtWithin = 15 * time.Second
	// cdtPythonWithin bounds the Python suite.
	cdtPythonWithin = 5 * time.Minute
)

// cdtLookup is the tool the scenarios' client declares: lookup(id).
var cdtLookup = protocol.ToolDeclaration{
	Name: "lookup", Description: "Looks a record up by its id.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
}

// ---- one scenario's testing.TB: cleanups run when the scenario ends ----

// cdtTB is the suite's *testing.T with the scenario's own cleanups and errors:
// the kits it is handed (the fake model) register their checks here, and the
// After hook runs them and fails the scenario on any error they report.
type cdtTB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *cdtTB) Helper() {}

func (t *cdtTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *cdtTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *cdtTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *cdtTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(fmt.Sprintf("cdt: fatal: "+format, args...))
}

func (t *cdtTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

// finish runs the cleanups, last first, and returns every error reported.
func (t *cdtTB) finish() error {
	t.mu.Lock()
	fs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(fs) - 1; i >= 0; i-- {
		fs[i]()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

// ---- the host rig ----

// cdtPrompt assembles a fixed system prompt and the view's tools.
type cdtPrompt struct{}

func (cdtPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "e2e", Order: prompt.OrderHarness, Owner: "e2e-client-tools", Text: "You are the e2e agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (cdtPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// cdtSent is the messages of every model request, in order.
type cdtSent struct {
	mu   sync.Mutex
	msgs [][]vocab.Message
}

func (l *cdtSent) at(i int) ([]vocab.Message, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i >= len(l.msgs) {
		return nil, fmt.Errorf("the model was sent %d request(s), want request %d", len(l.msgs), i+1)
	}
	return l.msgs[i], nil
}

type cdtAdapter struct {
	inner llm.Adapter
	log   *cdtSent
}

func (a cdtAdapter) Prepare(ctx context.Context, r vocab.RouteID, model string, cfg vocab.CallConfig) (llm.Call, error) {
	c, err := a.inner.Prepare(ctx, r, model, cfg)
	if err != nil {
		return nil, err
	}
	return cdtCall{inner: c, log: a.log}, nil
}

type cdtCall struct {
	inner llm.Call
	log   *cdtSent
}

func (c cdtCall) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	msgs, err := req.Messages()
	if err != nil {
		return func(yield func(vocab.Chunk, error) bool) {
			var zero vocab.Chunk
			yield(zero, err)
		}
	}
	c.log.mu.Lock()
	c.log.msgs = append(c.log.msgs, msgs)
	c.log.mu.Unlock()
	return c.inner.Attempt(ctx, req)
}

// cdtHost is the SDK host of one scenario: the driven agent registry over a
// memstore, the fake model, the tool service, the approval service over an
// interaction registry and the sdkserver with client tools on.
type cdtHost struct {
	root  *cordis.Context
	tools tools.Service
	reg   agent.Registry
	st    store.Store
	tr    *fakemodel.Transport
	sent  *cdtSent
	srv   *sdkserver.Server
}

func newCdtHost(tb *cdtTB, turns ...fakemodel.Turn) (*cdtHost, error) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		h, err := root.Use(c, cordis.None{})
		if err != nil {
			return nil, fmt.Errorf("use %v: %w", c, err)
		}
		if err := h.Wait(); err != nil {
			return nil, fmt.Errorf("start %v: %w", c, err)
		}
	}
	var tsvc tools.Service
	var scopes scope.Table
	h, err := root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if scopes, err = scope.TableKey.Get(c); err != nil {
			return err
		}
		tsvc, err = tools.Key.Get(c)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := h.Wait(); err != nil {
		return nil, err
	}

	st := memstore.New()
	svc := session.NewService(root, st, session.Config{})
	reg := agent.NewRegistry(root)
	rt := llm.New()
	tr := fakemodel.NewTransport(tb, turns...)
	sent := &cdtSent{}
	modelReg, err := rt.Register("testkit", llm.Route{
		ID: cdtRoute, Models: []llm.Model{{Name: fakemodel.ModelName}}, Adapter: cdtAdapter{inner: fakemodel.NewAdapter(tr), log: sent},
	})
	if err != nil {
		return nil, err
	}
	tb.Cleanup(modelReg.Close)
	var drvCtx *cordis.Context
	h, err = root.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })
	if err != nil {
		return nil, err
	}
	if err := h.Wait(); err != nil {
		return nil, err
	}
	f, err := driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: scopes, Models: rt, Tools: tsvc, Prompt: cdtPrompt{},
		Defaults: agent.DefaultModelsFunc(func(scope.Key) (agent.ModelSelection, bool, error) {
			return agent.ModelSelection{Route: cdtRoute, Model: fakemodel.ModelName}, true, nil
		}),
	})
	if err != nil {
		return nil, err
	}
	if _, err := reg.SetFactory(root, f); err != nil {
		return nil, err
	}

	hreg := human.New()
	tb.Cleanup(hreg.Close)
	if _, err := approval.Key.Provide(root, approval.New(approval.Config{Registry: hreg, Sessions: svc})); err != nil {
		return nil, fmt.Errorf("provide the approval service: %w", err)
	}
	host := &cdtHost{root: root, tools: tsvc, reg: reg, st: st, tr: tr, sent: sent}
	srv, err := sdkserver.New(sdkserver.Options{
		Owner: root, Agents: reg, Sessions: svc, Routes: rt,
		Info:         protocol.Implementation{Name: "dsh", Version: "e2e"},
		Limits:       protocol.Limits{MaxFrameBytes: 1 << 20},
		Interactions: hreg,
		// No scenario expects a failed approval/question reply (the disconnect
		// scenario's approval is settled before tool/call is sent), so every
		// report fails the scenario; cdtTB.Errorf never blocks the server.
		OnAnswerError: func(id human.ID, err error) {
			tb.Errorf("the server reported a failed answer to interaction %q: %v", id, err)
		},
		ClientTools:   true,
		Tools:         func() tools.Service { return tsvc },
	})
	if err != nil {
		return nil, err
	}
	host.srv = srv
	return host, nil
}

// approvalMounted reports whether the host's approval service resolves.
func (h *cdtHost) approvalMounted() error {
	hd, err := h.root.Inject([]string{approval.Key.Name()}, func(c *cordis.Context) error {
		_, err := approval.Key.Get(c)
		return err
	})
	if err != nil {
		return err
	}
	err = hd.Wait()
	return err
}

// waitAsked blocks until the model has been asked n times.
func (h *cdtHost) waitAsked(n int) error {
	ctx, cancel := context.WithTimeout(context.Background(), cdtWithin)
	defer cancel()
	if err := h.tr.WaitRequests(ctx, n); err != nil {
		return fmt.Errorf("the model was asked %d time(s), want %d: %w", len(h.tr.Requests()), n, err)
	}
	return nil
}

// log is every record session id stored, in seq order, read without ownership.
func (h *cdtHost) log(id string) ([]event.Record, error) {
	ctx := context.Background()
	r, err := h.st.OpenRead(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("open session %s: %w", id, err)
	}
	defer r.Close(ctx)
	return r.Read(ctx, 0, 0, store.ReadOptions{})
}

// ---- the client end of one connection ----

// cdtPeer is the client end of Conn.Serve over two pipes. Every frame it reads is
// kept in seen, in order.
type cdtPeer struct {
	w        *io.PipeWriter
	frames   chan jsonrpc.Frame
	served   chan struct{}
	serveErr error
	next     int64
	seen     []jsonrpc.Frame
}

func cdtServe(tb *cdtTB, c *sdkserver.Conn) *cdtPeer {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &cdtPeer{w: inW, frames: make(chan jsonrpc.Frame, 256), served: make(chan struct{})}
	go func() {
		p.serveErr = c.Serve(context.Background(), inR, outW, jsonrpc.Options{})
		_ = outW.Close()
		close(p.served)
	}()
	go func() {
		defer close(p.frames)
		rd := jsonrpc.NewReader(outR, 1<<20)
		for {
			f, err := rd.Read()
			if err != nil {
				return
			}
			p.frames <- f
		}
	}()
	tb.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
		select {
		case <-p.served:
		case <-time.After(cdtWithin):
			tb.Errorf("Serve did not return within %s of the scenario's end", cdtWithin)
		}
		_ = inR.Close()
		_ = c.Close(context.Background())
	})
	return p
}

func (p *cdtPeer) id() jsonrpc.ID { p.next++; return jsonrpc.Int64ID(p.next) }

func (p *cdtPeer) send(f jsonrpc.Frame) error {
	line, err := jsonrpc.Encode(f)
	if err != nil {
		return fmt.Errorf("encode %T: %w", f, err)
	}
	sent := make(chan error, 1)
	go func() { _, err := p.w.Write(append(line, '\n')); sent <- err }()
	select {
	case err := <-sent:
		return err
	case <-time.After(cdtWithin):
		return fmt.Errorf("the server read nothing within %s", cdtWithin)
	}
}

func (p *cdtPeer) request(method string, params any) (jsonrpc.ID, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return jsonrpc.ID{}, err
	}
	id := p.id()
	return id, p.send(&jsonrpc.Request{ID: id, Method: method, Params: raw})
}

func (p *cdtPeer) reply(id jsonrpc.ID, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return p.send(&jsonrpc.Response{ID: id, Result: raw})
}

func (p *cdtPeer) expect() (jsonrpc.Frame, error) {
	select {
	case f, ok := <-p.frames:
		if !ok {
			return nil, errors.New("the server's output ended")
		}
		p.seen = append(p.seen, f)
		return f, nil
	case <-time.After(cdtWithin):
		return nil, fmt.Errorf("no frame from the server within %s", cdtWithin)
	}
}

// roundTrip sends one request and returns its response, skipping notifications;
// a host request in between is an error unless tolerate is set, when it is kept
// in seen only.
func (p *cdtPeer) roundTrip(method string, params any, tolerate bool) (*jsonrpc.Response, error) {
	id, err := p.request(method, params)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	for {
		f, err := p.expect()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		switch f := f.(type) {
		case *jsonrpc.Notification:
		case *jsonrpc.Request:
			if !tolerate {
				return nil, fmt.Errorf("%s: got the host request %s before the response", method, f.Method)
			}
		case *jsonrpc.Response:
			if f.ID != id {
				return nil, fmt.Errorf("%s: got the response to %s", method, f.ID)
			}
			return f, nil
		}
	}
}

func (p *cdtPeer) call(method string, params, result any) error {
	r, err := p.roundTrip(method, params, false)
	if err != nil {
		return err
	}
	if r.Error != nil {
		return fmt.Errorf("%s: %v", method, r.Error)
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(r.Result, result); err != nil {
		return fmt.Errorf("%s: decode %s: %w", method, r.Result, err)
	}
	return nil
}

// hostRequest is the next host request, skipping notifications; it must be for
// method.
func (p *cdtPeer) hostRequest(method string) (*jsonrpc.Request, error) {
	for {
		f, err := p.expect()
		if err != nil {
			return nil, fmt.Errorf("waiting for %s: %w", method, err)
		}
		switch f := f.(type) {
		case *jsonrpc.Notification:
		case *jsonrpc.Request:
			if f.Method != method {
				return nil, fmt.Errorf("got a host request for %s, want %s", f.Method, method)
			}
			return f, nil
		default:
			return nil, fmt.Errorf("waiting for %s: unexpected frame %T", method, f)
		}
	}
}

// hostRequests is the methods of every host request seen so far.
func (p *cdtPeer) hostRequests() []string {
	var out []string
	for _, f := range p.seen {
		if r, ok := f.(*jsonrpc.Request); ok {
			out = append(out, r.Method)
		}
	}
	return out
}

// ---- scenario state ----

type cdtState struct {
	tb   *cdtTB
	host *cdtHost
	cl   *cdtPeer
	conn *sdkserver.Conn
	init protocol.InitializeResult
	sid  string

	wantPolicy bool
	first      *jsonrpc.Request // the first host request after the prompt
	call       *jsonrpc.Request // the tool/call request

	// The Python scenario.
	python string
	pyDir  string
	pyOut  string
	pyErr  error

	// The generator scenario.
	schema []byte
	genDir string
}

func cdtRepoRoot() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..", "..", "..")) }

func cdtModuleRoot() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..")) }

func cdtLookupTurn(id string) fakemodel.Turn {
	return fakemodel.Calls(fakemodel.Tool("call_1", "lookup", `{"id":"`+id+`"}`))
}

// ---- host steps ----

func (s *cdtState) hostScriptedToCall(name, id string) error {
	if name != "lookup" {
		return fmt.Errorf("the scenarios script only lookup, not %q", name)
	}
	h, err := newCdtHost(s.tb, cdtLookupTurn(id), fakemodel.Reply("done with "+id))
	if err != nil {
		return fmt.Errorf("start the SDK host: %w", err)
	}
	s.host = h
	return nil
}

// connect is an initialized connection declaring decls.
func (s *cdtState) connect(decls ...protocol.ToolDeclaration) (*cdtPeer, *sdkserver.Conn, protocol.InitializeResult, error) {
	var init protocol.InitializeResult
	if s.host == nil {
		return nil, nil, init, errors.New("no SDK host: add the host step first")
	}
	c, err := s.host.srv.Connect()
	if err != nil {
		return nil, nil, init, err
	}
	p := cdtServe(s.tb, c)
	err = p.call("initialize", protocol.InitializeParams{
		ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "e2e", Version: "0"},
		Capabilities: protocol.ClientCapabilities{Approvals: true, Questions: true, Tools: decls},
	}, &init)
	return p, c, init, err
}

func (s *cdtState) clientDeclares(sig string) error {
	if sig != "lookup(id)" {
		return fmt.Errorf("the scenarios declare only lookup(id), not %q", sig)
	}
	p, c, init, err := s.connect(cdtLookup)
	if err != nil {
		return err
	}
	if !init.Capabilities.ClientTools {
		return fmt.Errorf("initialize answered %+v, want clientTools accepted", init.Capabilities)
	}
	s.cl, s.conn, s.init = p, c, init
	return nil
}

func (s *cdtState) policyAsksApproval() error {
	if err := s.host.approvalMounted(); err != nil {
		return fmt.Errorf("the host has no approval service for the %s policy to ask: %w", sdkserver.ClientToolsPolicy, err)
	}
	s.wantPolicy = true
	return nil
}

// promptsAndModelCalls creates a session, prompts it and reads until both the
// prompt's response and the first host request have come.
func (s *cdtState) promptsAndModelCalls(name string) error {
	if s.cl == nil {
		return errors.New("no client: add the declaring client step first")
	}
	var created protocol.SessionCreateResult
	if err := s.cl.call("session/create", protocol.SessionCreateParams{
		Model: &protocol.ModelRoute{Provider: string(cdtRoute), Model: fakemodel.ModelName},
	}, &created); err != nil {
		return err
	}
	if created.SessionID == "" {
		return fmt.Errorf("session/create = %+v", created)
	}
	s.sid = created.SessionID

	var offered *tools.Entry
	for _, e := range s.host.tools.Catalogue() {
		if e.Name == name {
			offered = &e
		}
	}
	if offered == nil || !strings.HasPrefix(offered.Origin, sdkserver.ClientToolsOrigin) {
		return fmt.Errorf("the tool catalogue holds %s as %+v, want it offered from the client (origin %s...)", name, offered, sdkserver.ClientToolsOrigin)
	}

	pid, err := s.cl.request("session/prompt", protocol.SessionPromptParams{SessionID: s.sid, Content: cdtText("find the record")})
	if err != nil {
		return err
	}
	for answered := false; !answered || s.first == nil; {
		f, err := s.cl.expect()
		if err != nil {
			return fmt.Errorf("after session/prompt: %w", err)
		}
		switch f := f.(type) {
		case *jsonrpc.Notification:
		case *jsonrpc.Response:
			if f.ID != pid || f.Error != nil {
				return fmt.Errorf("session/prompt: got %+v", f)
			}
			answered = true
		case *jsonrpc.Request:
			if s.first == nil {
				s.first = f
			}
		}
	}
	return s.host.waitAsked(1)
}

func (s *cdtState) firstHostRequestIs(method, tool, callID string) error {
	if s.first == nil {
		return errors.New("no host request was read after the prompt")
	}
	if s.first.Method != method {
		return fmt.Errorf("the first host request is %s, want %s", s.first.Method, method)
	}
	var p protocol.ApprovalRequest
	if err := json.Unmarshal(s.first.Params, &p); err != nil {
		return fmt.Errorf("decode %s: %w", s.first.Params, err)
	}
	if p.ToolName != tool || p.CallID != callID || p.SessionID != s.sid {
		return fmt.Errorf("%s = %+v, want tool %s call %s of session %s", method, p, tool, callID, s.sid)
	}
	if s.wantPolicy && !strings.Contains(p.Reason, "client program") {
		return fmt.Errorf("%s reason = %q, want the client-tools policy's reason (runs in the client program)", method, p.Reason)
	}
	return nil
}

// drain round-trips session/history, so every frame the server wrote before
// its answer has been read into seen.
func (s *cdtState) drain() error {
	r, err := s.cl.roundTrip("session/history", protocol.SessionHistoryParams{SessionID: s.sid, Limit: 1}, true)
	if err != nil {
		return err
	}
	if r.Error != nil {
		return fmt.Errorf("session/history: %v", r.Error)
	}
	return nil
}

func (s *cdtState) noToolCallBeforeApproval() error {
	if err := s.drain(); err != nil {
		return err
	}
	if got := s.cl.hostRequests(); !slices.Equal(got, []string{sdkserver.ApprovalRequestMethod}) {
		return fmt.Errorf("while the approval was open the client received the host requests %v, want only %s", got, sdkserver.ApprovalRequestMethod)
	}
	return nil
}

func (s *cdtState) answerApproval(outcome string) error {
	if s.first == nil || s.first.Method != sdkserver.ApprovalRequestMethod {
		return errors.New("no approval/request to answer")
	}
	return s.cl.reply(s.first.ID, protocol.ApprovalResult{Outcome: outcome})
}

func (s *cdtState) receivesToolCall(name, callID, args string) error {
	call, err := s.cl.hostRequest(sdkserver.ToolCallMethod)
	if err != nil {
		return err
	}
	var p protocol.ToolCallParams
	if err := json.Unmarshal(call.Params, &p); err != nil {
		return fmt.Errorf("decode %s: %w", call.Params, err)
	}
	if p.Name != name || p.CallID != callID || p.SessionID != s.sid || p.RootSessionID != s.sid || string(p.Arguments) != args {
		return fmt.Errorf("tool/call = %+v (arguments %s), want %s %s of session %s with %s", p, p.Arguments, name, callID, s.sid, args)
	}
	s.call = call
	return nil
}

func (s *cdtState) answersCall(text string) error {
	if s.call == nil {
		return errors.New("no tool/call to answer")
	}
	return s.cl.reply(s.call.ID, protocol.ToolCallResult{Content: cdtText(text)})
}

func (s *cdtState) nextRequestCarriesResult(text, callID string) error {
	if err := s.host.waitAsked(2); err != nil {
		return err
	}
	msgs, err := s.host.sent.at(1)
	if err != nil {
		return err
	}
	use, res := cdtExchange(msgs, "lookup")
	if use == nil || use.ID != callID || res == nil {
		return fmt.Errorf("the model's next request has %s -> %+v, want call %s answered", cdtUse(use), res, callID)
	}
	if res.IsError || !strings.Contains(cdtPartsText(res.Parts), text) {
		return fmt.Errorf("the result of %s the model read = error %t %q, want the client's %q", callID, res.IsError, cdtPartsText(res.Parts), text)
	}
	return nil
}

func (s *cdtState) nextRequestCarriesError(callID, code string) error {
	if err := s.host.waitAsked(2); err != nil {
		return err
	}
	msgs, err := s.host.sent.at(1)
	if err != nil {
		return err
	}
	use, res := cdtExchange(msgs, "lookup")
	if use == nil || use.ID != callID || res == nil || !res.IsError {
		return fmt.Errorf("the model's next request has %s -> %+v, want an error result of %s", cdtUse(use), res, callID)
	}
	if text := cdtPartsText(res.Parts); !strings.Contains(text, code) {
		return fmt.Errorf("the result of %s the model read = %q, want it to name %s", callID, text, code)
	}
	return nil
}

func (s *cdtState) neverReceivedToolCall() error {
	if err := s.drain(); err != nil {
		return err
	}
	if got := s.cl.hostRequests(); slices.Contains(got, sdkserver.ToolCallMethod) {
		return fmt.Errorf("the client received the host requests %v, want no %s after the rejection", got, sdkserver.ToolCallMethod)
	}
	return nil
}

// ---- disconnect and resume ----

func (s *cdtState) transportCloses() error {
	if s.cl == nil {
		return errors.New("no client")
	}
	return s.cl.w.Close()
}

func (s *cdtState) serveReturnsCleanly() error {
	select {
	case <-s.cl.served:
	case <-time.After(cdtWithin):
		return fmt.Errorf("Serve did not return within %s after the client went away", cdtWithin)
	}
	if s.cl.serveErr != nil {
		return fmt.Errorf("Serve = %v, want a clean end", s.cl.serveErr)
	}
	return nil
}

// toolResult is the payload of the tool/result of callID in the session's log.
func (s *cdtState) toolResult(callID string) (string, error) {
	recs, err := s.host.log(s.sid)
	if err != nil {
		return "", err
	}
	for _, r := range recs {
		if r.Type != "tool/result" {
			continue
		}
		var d struct {
			CallID string `json:"call_id"`
		}
		if json.Unmarshal([]byte(r.Payload), &d) == nil && d.CallID == callID {
			return r.Payload, nil
		}
	}
	return "", fmt.Errorf("session %s recorded no tool/result of %s", s.sid, callID)
}

func (s *cdtState) logRecordsResult(callID, code string) error {
	res, err := s.toolResult(callID)
	if err != nil {
		return err
	}
	if !strings.Contains(res, code) {
		return fmt.Errorf("tool/result of %s = %s, want %s", callID, res, code)
	}
	return nil
}

func (s *cdtState) logExactlyAfterResult(list string) error {
	recs, err := s.host.log(s.sid)
	if err != nil {
		return err
	}
	var after []string
	seen := false
	for _, r := range recs {
		if seen {
			after = append(after, r.Type)
		}
		seen = seen || r.Type == "tool/result"
	}
	want := strings.Split(strings.ReplaceAll(list, " ", ""), ",")
	if !seen || !slices.Equal(after, want) {
		return fmt.Errorf("after the tool/result the log has %v, want exactly %v", after, want)
	}
	return nil
}

func (s *cdtState) turnEndedAborted(cause string) error {
	recs, err := s.host.log(s.sid)
	if err != nil {
		return err
	}
	var end *event.Reason
	for _, r := range recs {
		if r.Type == event.TurnEndType.Name() {
			te, err := event.TurnEndType.Decode(r)
			if err != nil {
				return fmt.Errorf("decode turn/end: %w", err)
			}
			end = &te.Reason
		}
	}
	if end == nil {
		return fmt.Errorf("session %s recorded no turn/end", s.sid)
	}
	if end.Kind != event.ReasonAborted || end.Cause != cause || cause != string(agent.CauseDisposed) {
		return fmt.Errorf("the turn ended %+v, want aborted with cause %s (agent.CauseDisposed = %s)", *end, cause, agent.CauseDisposed)
	}
	return nil
}

func (s *cdtState) modelAsked(n int) error {
	if err := s.host.waitAsked(n); err != nil {
		return err
	}
	if got := len(s.host.tr.Requests()); got != n {
		return fmt.Errorf("the model was asked %d time(s), want %d", got, n)
	}
	return nil
}

func (s *cdtState) resumeAndPrompt(method, text string) error {
	p, c, _, err := s.connect()
	if err != nil {
		return err
	}
	s.cl, s.conn = p, c
	var resumed protocol.SessionResumeResult
	if err := p.call(method, protocol.SessionResumeParams{SessionID: s.sid}, &resumed); err != nil {
		return err
	}
	return p.call("session/prompt", protocol.SessionPromptParams{SessionID: s.sid, Content: cdtText(text)}, nil)
}

func (s *cdtState) firstRequestCarriesNoCall(name string) error {
	msgs, err := s.host.sent.at(0)
	if err != nil {
		return err
	}
	if use, res := cdtExchange(msgs, name); use != nil || res != nil {
		return fmt.Errorf("the first model request already carries %s -> %+v", cdtUse(use), res)
	}
	return nil
}

func (s *cdtState) secondRequestCarriesUnknown(callID, name, args, code string) error {
	msgs, err := s.host.sent.at(1)
	if err != nil {
		return err
	}
	use, res := cdtExchange(msgs, name)
	if use == nil || use.ID != callID || string(use.Args) != args {
		return fmt.Errorf("the resumed request's %s use = %s, want %s with %s", name, cdtUse(use), callID, args)
	}
	if res == nil || !res.IsError || !strings.Contains(cdtPartsText(res.Parts), code) {
		return fmt.Errorf("the resumed request's result of %s = %+v, want an error carrying %s", callID, res, code)
	}
	return nil
}

// ---- Python ----

func (s *cdtState) pythonWithPip(peer string) error {
	root, err := cdtRepoRoot()
	if err != nil {
		return err
	}
	s.pyDir = filepath.Join(root, "src", "sdk", "python")
	if _, err := os.Stat(filepath.Join(s.pyDir, filepath.FromSlash(peer))); err != nil {
		return fmt.Errorf("the fake peer %s is missing: %w", peer, err)
	}
	s.python = os.Getenv("DSH_PYTHON")
	if s.python == "" {
		s.python = "python"
		if _, err := exec.LookPath(s.python); err != nil {
			s.python = "python3"
		}
	}
	if out, err := exec.Command(s.python, "-m", "pip", "--version").CombinedOutput(); err != nil {
		return fmt.Errorf("fail (preflight: python-runtime): %s -m pip --version: %v\n%s (install CPython 3.10+ with pip or set DSH_PYTHON)", s.python, err, out)
	}
	return nil
}

func (s *cdtState) unittestRuns(id, module string) error {
	if id != "DH-T-PYSDK-14" || module != "tests.test_tools" {
		return fmt.Errorf("%s is the unittest module tests.test_tools, not %s", "DH-T-PYSDK-14", module)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cdtPythonWithin)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.python, "-W", "error::ResourceWarning", "-m", "unittest", "-v", module)
	cmd.Dir = s.pyDir
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	s.pyOut, s.pyErr = strings.ReplaceAll(string(out), "\r\n", "\n"), err
	return nil
}

func (s *cdtState) unittestPasses() error {
	if s.pyErr != nil || !regexp.MustCompile(`(?m)^OK\b`).MatchString(s.pyOut) {
		return fmt.Errorf("python -m unittest tests.test_tools: %v\n%s", s.pyErr, s.pyOut)
	}
	return nil
}

func (s *cdtState) unittestPassed(name string) error {
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` \([^)]*\)[^\n]*\.\.\. ok$`)
	if !re.MatchString(s.pyOut) {
		return fmt.Errorf("the unittest %s did not pass:\n%s", name, s.pyOut)
	}
	return nil
}

func (s *cdtState) noneSkipped() error {
	if regexp.MustCompile(`(?m)\.\.\. skipped|skipped=\d+`).MatchString(s.pyOut) {
		return fmt.Errorf("a unittest was skipped:\n%s", s.pyOut)
	}
	return nil
}

// ---- the generated Python module ----

func (s *cdtState) committedSchema(rel string) error {
	root, err := cdtRepoRoot()
	if err != nil {
		return err
	}
	s.schema, err = os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed schema: %w", err)
	}
	if len(s.schema) == 0 {
		return fmt.Errorf("the committed schema %s is empty", rel)
	}
	return nil
}

func cdtGo() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	exe := "go"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	return filepath.Join(runtime.GOROOT(), "bin", exe)
}

func (s *cdtState) generatorRuns() error {
	dir, err := os.MkdirTemp("", "dsh-e2e-pygen-")
	if err != nil {
		return err
	}
	s.tb.Cleanup(func() { _ = os.RemoveAll(dir) })
	in := filepath.Join(dir, "src", "sdk", "protocol", "schema.json")
	if err := os.MkdirAll(filepath.Dir(in), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(in, s.schema, 0o644); err != nil {
		return err
	}
	mod, err := cdtModuleRoot()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cdtGo(), "run", "./internal/wire/protoschema/cmd/genref", dir)
	cmd.Dir = mod
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go run genref %s: %v\n%s", dir, err, out)
	}
	s.genDir = dir
	return nil
}

func (s *cdtState) generatedEqualsCommitted(rel string) error {
	root, err := cdtRepoRoot()
	if err != nil {
		return err
	}
	got, err := os.ReadFile(filepath.Join(s.genDir, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the generator did not write %s: %w", rel, err)
	}
	want, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed %s: %w", rel, err)
	}
	if !bytes.Equal(got, want) {
		gl, wl := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
		for i := 0; i < max(len(gl), len(wl)); i++ {
			var g, w string
			if i < len(gl) {
				g = gl[i]
			}
			if i < len(wl) {
				w = wl[i]
			}
			if g != w {
				return fmt.Errorf("the generated %s differs from its committed copy at line %d:\n generated: %q\n committed: %q", rel, i+1, g, w)
			}
		}
		return fmt.Errorf("the generated %s differs from its committed copy (%d vs %d bytes)", rel, len(got), len(want))
	}
	return nil
}

func (s *cdtState) generatedModule() (string, error) {
	b, err := os.ReadFile(filepath.Join(s.genDir, "src", "sdk", "python", "dsh_sdk", "wire.py"))
	return string(b), err
}

func (s *cdtState) moduleDeclares(line string) error {
	src, err := s.generatedModule()
	if err != nil {
		return err
	}
	if !strings.Contains(src, "\n"+line+"\n") {
		return fmt.Errorf("the generated module has no line %q", line)
	}
	return nil
}

func (s *cdtState) moduleMapsHostRequest(method, params, result, capability string) error {
	src, err := s.generatedModule()
	if err != nil {
		return err
	}
	want := fmt.Sprintf("    %q: HostMethod(\"request\", %s, %s, %q),", method, params, result, capability)
	if !strings.Contains(src, want) {
		return fmt.Errorf("the generated module's HOST_METHODS has no row %q", want)
	}
	return nil
}

// ---- helpers ----

func cdtText(s string) []protocol.ContentBlock {
	return []protocol.ContentBlock{{Type: "text", Text: s}}
}

// cdtExchange is the use of tool name in msgs and the result answering it, in a
// later message; nil where there is none.
func cdtExchange(msgs []vocab.Message, name string) (*vocab.ToolUse, *vocab.ToolResult) {
	var use *vocab.ToolUse
	for _, m := range msgs {
		for _, b := range m.Blocks() {
			switch {
			case b.Kind == vocab.KindToolUse && b.ToolUse.Name == name:
				use = b.ToolUse
			case b.Kind == vocab.KindToolResult && use != nil && b.ToolResult.CallID == use.ID:
				return use, b.ToolResult
			}
		}
	}
	return use, nil
}

func cdtUse(u *vocab.ToolUse) string {
	if u == nil {
		return "no call"
	}
	return fmt.Sprintf("call %s %s(%s)", u.ID, u.Name, u.Args)
}

func cdtPartsText(parts []vocab.Part) string {
	var sb strings.Builder
	for _, p := range parts {
		if p.Text != nil {
			sb.WriteString(p.Text.Text)
		}
	}
	return sb.String()
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_client_declared_tools_in_go_and_python(ctx *godog.ScenarioContext) {
	s := &cdtState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = cdtState{tb: &cdtTB{TB: cdtOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if ferr := s.tb.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, nil
	})

	ctx.Step(`^an SDK host with client tools on and the model scripted to call "([^"]*)" with id "([^"]*)"$`, s.hostScriptedToCall)
	ctx.Step(`^an SDK client that declares the tool "([^"]*)"$`, s.clientDeclares)
	ctx.Step(`^the host's client-tools policy asks approval for every call of a client-declared tool$`, s.policyAsksApproval)
	ctx.Step(`^the client prompts a new session and the model calls "([^"]*)"$`, s.promptsAndModelCalls)
	ctx.Step(`^the first host request the client receives is "([^"]*)" for "([^"]*)" call "([^"]*)"$`, s.firstHostRequestIs)
	ctx.Step(`^no "tool/call" request reached the client before the approval was answered$`, s.noToolCallBeforeApproval)
	ctx.Step(`^the client allows the call once$`, func() error { return s.answerApproval("allowed-once") })
	ctx.Step(`^the client rejects the call$`, func() error { return s.answerApproval("rejected") })
	ctx.Step(`^the client receives "tool/call" for "([^"]*)" call "([^"]*)" with arguments (\{.*\})$`, s.receivesToolCall)
	ctx.Step(`^the client answers the call with the text "([^"]*)"$`, s.answersCall)
	ctx.Step(`^the model's next request carries the result "([^"]*)" for call "([^"]*)"$`, s.nextRequestCarriesResult)
	ctx.Step(`^the model's next request carries an error result for call "([^"]*)" naming "([^"]*)"$`, s.nextRequestCarriesError)
	ctx.Step(`^the client never received a "tool/call" request$`, s.neverReceivedToolCall)

	ctx.Step(`^the client transport closes without answering the call$`, s.transportCloses)
	ctx.Step(`^Serve returns cleanly$`, s.serveReturnsCleanly)
	ctx.Step(`^the session log records the tool/result of "([^"]*)" with "([^"]*)"$`, s.logRecordsResult)
	ctx.Step(`^the session log records exactly "([^"]*)" after that tool/result$`, s.logExactlyAfterResult)
	ctx.Step(`^the turn ended aborted with cause "([^"]*)"$`, s.turnEndedAborted)
	ctx.Step(`^the model was asked (\d+) times?$`, s.modelAsked)
	ctx.Step(`^a new connection calls "([^"]*)" on the session and sends the prompt "([^"]*)"$`, s.resumeAndPrompt)
	ctx.Step(`^the first model request carries no "([^"]*)" call$`, s.firstRequestCarriesNoCall)
	ctx.Step(`^the second model request carries call "([^"]*)" of "([^"]*)" with arguments (\{.*\}) and an error result naming "([^"]*)"$`, s.secondRequestCarriesUnknown)

	ctx.Step(`^CPython with pip for the Python SDK and the fake peer "([^"]*)"$`, s.pythonWithPip)
	ctx.Step(`^"([^"]*)" runs as the unittest module "([^"]*)"$`, s.unittestRuns)
	ctx.Step(`^the unittest run passes$`, s.unittestPasses)
	ctx.Step(`^the unittest "([^"]*)" passed$`, s.unittestPassed)
	ctx.Step(`^no unittest of the run was skipped$`, s.noneSkipped)

	ctx.Step(`^the committed protocol schema "([^"]*)"$`, s.committedSchema)
	ctx.Step(`^the Python generator runs into a temp dir$`, s.generatorRuns)
	ctx.Step(`^the generated "([^"]*)" equals the committed copy$`, s.generatedEqualsCommitted)
	ctx.Step(`^the generated module declares "([^"]*)"$`, s.moduleDeclares)
	ctx.Step(`^the generated module maps the host request "([^"]*)" to "([^"]*)" and "([^"]*)" under the capability "([^"]*)"$`, s.moduleMapsHostRequest)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_client_declared_tools_in_go_and_python(t *testing.T) {
	cdtOuterT = t
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_client_declared_tools_in_go_and_python",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_client_declared_tools_in_go_and_python,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"external_children_client_tools_connectors_and_authored_plugins_client_declared_tools_in_go_and_python.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
