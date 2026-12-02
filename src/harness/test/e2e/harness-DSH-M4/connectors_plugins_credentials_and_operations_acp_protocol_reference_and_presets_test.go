//go:build e2e

package e2e

// Stage 6.8 "ACP Protocol Reference and Presets" (DH-S-39 surface, TC-24,
// DH-D-SDK-9/10, impl.md 37.8).
//
// Every scenario drives the impl's real code:
//   - the ACP round trip serves the real acpserver.Server and drives it with the
//     real acpwire.Client (the upstream ACP Go SDK) over two io.Pipe pairs, on a
//     real agent registry, driver and session service over a memstore and the
//     testkit's fake model; both directions of the wire are teed and every frame
//     is checked as JSON-RPC 2.0 against the ACP method shapes;
//   - the protocol reference runs the real genref command (go run) into a scratch
//     root and renders in-process with protoschema, comparing both with the
//     committed REFERENCE.md and protocol.ts (golden);
//   - the profile gate runs the real boot.Run for the built-in acp profile with
//     real launch facts (launch.Build) and an injected enabling table and run
//     ledger; only the steps after admission are stubbed, so the refusal and the
//     acceptance-candidate status come from boot's own admission.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/protoschema"
)

// aprOuterT is the test running the suite; scenario-scoped TBs wrap it.
var aprOuterT *testing.T

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: the fake model registers cleanups and reports
// unscripted requests through Errorf; this TB runs the cleanups when the
// scenario ends and turns every failure into the scenario's error.
// ---------------------------------------------------------------------------

type aprFatal struct{ msg string }

type aprTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
	tmp      []string
}

func (t *aprTB) Helper()          {}
func (t *aprTB) Cleanup(f func()) { t.mu.Lock(); t.cleanups = append(t.cleanups, f); t.mu.Unlock() }
func (t *aprTB) Error(a ...any)   { t.record(fmt.Sprint(a...)) }
func (t *aprTB) Errorf(f string, a ...any) {
	t.record(fmt.Sprintf(f, a...))
}
func (t *aprTB) Fatal(a ...any) { t.record(fmt.Sprint(a...)); panic(aprFatal{fmt.Sprint(a...)}) }
func (t *aprTB) Fatalf(f string, a ...any) {
	msg := fmt.Sprintf(f, a...)
	t.record(msg)
	panic(aprFatal{msg})
}
func (t *aprTB) Log(...any)          {}
func (t *aprTB) Logf(string, ...any) {}
func (t *aprTB) Failed() bool        { t.mu.Lock(); defer t.mu.Unlock(); return len(t.errs) > 0 }

func (t *aprTB) TempDir() string {
	dir, err := os.MkdirTemp("", "dsh-e2e-apr-")
	if err != nil {
		t.Fatalf("TempDir: %v", err)
	}
	t.mu.Lock()
	t.tmp = append(t.tmp, dir)
	t.mu.Unlock()
	return dir
}

func (t *aprTB) record(msg string) {
	t.mu.Lock()
	t.errs = append(t.errs, msg)
	t.mu.Unlock()
}

// finish runs the cleanups last-first and returns every failure recorded.
func (t *aprTB) finish() error {
	t.mu.Lock()
	cleanups := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		if err := aprTry(cleanups[i]); err != nil {
			t.record("cleanup: " + err.Error())
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, d := range t.tmp {
		_ = os.RemoveAll(d)
	}
	t.tmp = nil
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

// aprTry runs f, turning a panic (aprFatal or any other) into an error.
func aprTry(f func()) (err error) {
	defer func() {
		if v := recover(); v != nil {
			if fe, ok := v.(aprFatal); ok {
				err = errors.New(fe.msg)
				return
			}
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	f()
	return nil
}

func aprMust[T any](v T, err error) T {
	if err != nil {
		panic(aprFatal{err.Error()})
	}
	return v
}

// aprModuleRoot is src/harness; aprRepoRoot the repository root.
func aprModuleRoot() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..")) }
func aprRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

// ---------------------------------------------------------------------------
// A goroutine-safe buffer that also records every frame written through it.
// ---------------------------------------------------------------------------

type aprWire struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *aprWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *aprWire) frames() ([]map[string]json.RawMessage, error) {
	w.mu.Lock()
	data := slices.Clone(w.buf.Bytes())
	w.mu.Unlock()
	var out []map[string]json.RawMessage
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var f map[string]json.RawMessage
		if err := json.Unmarshal(line, &f); err != nil {
			return nil, fmt.Errorf("frame %d is not a JSON object: %v: %s", n, err, line)
		}
		out = append(out, f)
	}
	return out, sc.Err()
}

// ---------------------------------------------------------------------------
// The ACP server's world: a driven agent registry over a memstore and the fake
// model, with one agent preset "plain" (the default).
// ---------------------------------------------------------------------------

const aprRoute vocab.RouteID = "r/apr"

type aprPrompt struct{}

func (aprPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "e2e", Order: prompt.OrderHarness, Owner: "acp-e2e", Text: "You are the e2e agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (aprPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

type aprModel struct{}

func (aprModel) Current(scope.Key) (agent.ModelSelection, bool, error) {
	return agent.ModelSelection{Route: aprRoute}, true, nil
}

// aprServer builds the acpserver over a fresh agent world whose model replies
// with turns in order.
func aprServer(tb *aprTB, status string, turns ...fakemodel.Turn) *acpserver.Server {
	st := memstore.New()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		aprMust(0, aprMust(root.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	var table scope.Table
	aprMust(0, aprMust(root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if tsvc, err = tools.Key.Get(c); err == nil {
			table, err = scope.TableKey.Get(c)
		}
		return err
	})).Wait())
	svc := session.NewService(root, st, session.Config{})
	reg := agent.NewRegistry(root)
	rt := llm.New()
	fakemodel.Register(tb, rt, aprRoute, fakemodel.NewTransport(tb, turns...))
	var drvCtx *cordis.Context
	aprMust(0, aprMust(root.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	f := aprMust(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: table, Models: rt, Tools: tsvc, Prompt: aprPrompt{},
		Defaults: aprModel{},
	}))
	aprMust(reg.SetFactory(root, f))
	aprMust(session.Key.Provide(root, svc))
	cat := aprMust(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
	presets := aprMust(agentpreset.New(root, agentpreset.Options{Catalogue: cat, Scopes: table, Version: "e2e"}))
	aprMust(0, presets.Load(agentpreset.Config{Default: "plain"}, []agentpreset.Declaration{{ID: "plain"}}))
	aprMust(agentpreset.Key.Provide(root, presets))
	return aprMust(acpserver.New(acpserver.Options{Owner: root, Agents: reg, Status: status, Query: query.New(st)}))
}

// ---------------------------------------------------------------------------
// Boot: real boot.Run, real launch facts, stubbed steps after admission.
// ---------------------------------------------------------------------------

type aprSteps struct {
	req launch.Request

	mu    sync.Mutex
	calls []string
	state *boot.State
}

func (f *aprSteps) record(s *boot.State, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	f.state = s
}

func (f *aprSteps) Calls() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.calls) }

func (f *aprSteps) Facts(_ context.Context, s *boot.State) error {
	f.record(s, "facts")
	d, env, err := launch.Build(f.req)
	s.Data, s.Env = d, env
	return err
}
func (f *aprSteps) Home(_ context.Context, s *boot.State) error    { f.record(s, "home"); return nil }
func (f *aprSteps) Guards(_ context.Context, s *boot.State) error  { f.record(s, "guards"); return nil }
func (f *aprSteps) Layers(_ context.Context, s *boot.State) error  { f.record(s, "layers"); return nil }
func (f *aprSteps) Compose(_ context.Context, s *boot.State) error { f.record(s, "compose"); return nil }
func (f *aprSteps) Tree(_ context.Context, s *boot.State) error    { f.record(s, "tree"); return nil }
func (f *aprSteps) Settle(_ context.Context, s *boot.State) error  { f.record(s, "settle"); return nil }
func (f *aprSteps) Audit(_ context.Context, s *boot.State) error   { f.record(s, "audit"); return nil }

type aprBootResult struct {
	booted  bool
	status  int
	stderr  string
	calls   []string
	data    string
	admit   profile.Admission
	homeDir string
}

// ---------------------------------------------------------------------------
// Scenario state.
// ---------------------------------------------------------------------------

type aprState struct {
	tb *aprTB

	// ACP round trip
	client   *acpwire.Client
	ctx      context.Context
	cancel   context.CancelFunc
	toServer *aprWire
	toClient *aprWire
	updMu    sync.Mutex
	updates  []string
	reply    string
	init     acpwire.Initialized
	session  string
	stop     acpwire.StopReason
	closeErr [2]error

	// protocol reference
	schema    []byte
	generated map[string]string
	rendered  map[string]string

	// boot
	profileName string
	root        string
	table       profile.EnablingTable
	before      profile.EnablingTable
	ledger      profile.RunLedger
	result      *aprBootResult
}

// aprPath maps a scenario path to the scenario's scratch root: "/h/r39" is
// <root>/h/r39 and "~" the user's real home, <root>/home/user/.dsh.
func (s *aprState) aprPath(p string) string {
	if p == "~" {
		return filepath.Join(s.root, "home", "user", ".dsh")
	}
	return filepath.Join(s.root, filepath.FromSlash(strings.TrimPrefix(p, "/")))
}

func (s *aprState) ensureRoot() {
	if s.root == "" {
		s.root = s.tb.TempDir()
	}
}

// --- ACP round trip ---------------------------------------------------------

func (s *aprState) acpServing(reply string) error {
	return aprTry(func() {
		s.reply = reply
		srv := aprServer(s.tb, profile.StatusEnabled, fakemodel.Reply(reply))
		cr, sw := io.Pipe()
		sr, cw := io.Pipe()
		s.toServer, s.toClient = &aprWire{}, &aprWire{}
		srvCtx, srvCancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- srv.Serve(srvCtx, acpwire.Info{Name: "dsh", Version: "e2e"}, sr, sw) }()
		s.tb.Cleanup(func() {
			_ = cw.Close()
			_ = sw.Close()
			srvCancel()
			select {
			case err := <-done:
				if err != nil && !errors.Is(err, context.Canceled) {
					s.tb.Errorf("Serve: %v", err)
				}
			case <-time.After(30 * time.Second):
				s.tb.Errorf("Serve did not return after the pipes closed")
			}
		})
		s.client = acpwire.Dial(io.TeeReader(cr, s.toClient), io.MultiWriter(cw, s.toServer), func(_ string, u acpwire.Update) {
			if u.Kind == acpwire.UpdateText {
				s.updMu.Lock()
				s.updates = append(s.updates, u.Text)
				s.updMu.Unlock()
			}
		})
		s.ctx, s.cancel = context.WithTimeout(context.Background(), 60*time.Second)
		s.tb.Cleanup(s.cancel)
	})
}

func (s *aprState) clientInitializes() (err error) {
	s.init, err = s.client.Initialize(s.ctx)
	return err
}

func (s *aprState) clientOpensSession() (err error) {
	cwd := s.tb.TempDir()
	s.session, err = s.client.NewSession(s.ctx, cwd)
	if err == nil && s.session == "" {
		return errors.New("session/new returned an empty session id")
	}
	return err
}

func (s *aprState) clientPrompts(text string) (err error) {
	s.stop, err = s.client.Prompt(s.ctx, s.session, text)
	return err
}

func (s *aprState) clientCloses() error {
	s.closeErr[0] = s.client.CloseSession(s.ctx, s.session)
	return s.closeErr[0]
}

func (s *aprState) clientClosesAgain() error {
	s.closeErr[1] = s.client.CloseSession(s.ctx, s.session)
	if s.closeErr[1] != nil {
		return fmt.Errorf("second close is not a no-op: %w", s.closeErr[1])
	}
	return nil
}

func (s *aprState) initAdvertises() error {
	i := s.init
	if i.ProtocolVersion != acpwire.ProtocolVersion {
		return fmt.Errorf("initialize protocolVersion = %d; want %d", i.ProtocolVersion, acpwire.ProtocolVersion)
	}
	if i.Name != "dsh" {
		return fmt.Errorf("initialize agentInfo.name = %q; want dsh", i.Name)
	}
	if i.LoadSession || !i.Close || !i.List || !i.Resume || !i.Status {
		return fmt.Errorf("capabilities = %+v; want close, list, resume and status, no loadSession", i)
	}
	return nil
}

func (s *aprState) promptStreamed(text, stop string) error {
	s.updMu.Lock()
	got := slices.Clone(s.updates)
	s.updMu.Unlock()
	if len(got) != 1 || got[0] != text {
		return fmt.Errorf("session/update text chunks = %q; want [%q]", got, text)
	}
	if string(s.stop) != stop {
		return fmt.Errorf("stopReason = %q; want %q", s.stop, stop)
	}
	return nil
}

// aprStopReasons are the ACP schema's StopReason values.
var aprStopReasons = []string{"end_turn", "max_tokens", "max_turn_requests", "refusal", "cancelled"}

// wireFollowsSchema checks every frame on both directions as JSON-RPC 2.0 and
// every response the server wrote against the ACP shape of its request's method.
func (s *aprState) wireFollowsSchema() error {
	sent, err := s.toServer.frames()
	if err != nil {
		return fmt.Errorf("client->server: %w", err)
	}
	recv, err := s.toClient.frames()
	if err != nil {
		return fmt.Errorf("server->client: %w", err)
	}
	methods := map[string]string{}
	requested := map[string]bool{}
	for i, f := range sent {
		if string(f["jsonrpc"]) != `"2.0"` {
			return fmt.Errorf("client frame %d: jsonrpc = %s; want \"2.0\"", i, f["jsonrpc"])
		}
		var m string
		if err := json.Unmarshal(f["method"], &m); err != nil || m == "" {
			return fmt.Errorf("client frame %d has no method", i)
		}
		if id, ok := f["id"]; ok {
			methods[string(id)] = m
			requested[m] = true
		}
	}
	for _, want := range []string{"initialize", "session/new", "session/prompt", "session/close"} {
		if !requested[want] {
			return fmt.Errorf("the client never sent %s", want)
		}
	}
	responses := map[string][]map[string]json.RawMessage{}
	updates := 0
	for i, f := range recv {
		if string(f["jsonrpc"]) != `"2.0"` {
			return fmt.Errorf("server frame %d: jsonrpc = %s; want \"2.0\"", i, f["jsonrpc"])
		}
		if raw, ok := f["method"]; ok {
			var m string
			_ = json.Unmarshal(raw, &m)
			if m != "session/update" {
				return fmt.Errorf("server frame %d is an unexpected request/notification %q", i, m)
			}
			var p struct {
				SessionID string `json:"sessionId"`
				Update    struct {
					SessionUpdate string `json:"sessionUpdate"`
				} `json:"update"`
			}
			if err := json.Unmarshal(f["params"], &p); err != nil || p.SessionID != s.session || p.Update.SessionUpdate == "" {
				return fmt.Errorf("server frame %d: session/update params %s do not follow the ACP schema", i, f["params"])
			}
			updates++
			continue
		}
		id, ok := f["id"]
		if !ok {
			return fmt.Errorf("server frame %d is neither a notification nor a response", i)
		}
		_, hasResult := f["result"]
		_, hasError := f["error"]
		if hasResult == hasError {
			return fmt.Errorf("server frame %d: a response carries exactly one of result and error: %v", i, aprKeys(f))
		}
		m, ok := methods[string(id)]
		if !ok {
			return fmt.Errorf("server frame %d answers id %s the client never sent", i, id)
		}
		if hasError {
			return fmt.Errorf("server answered %s with an error: %s", m, f["error"])
		}
		if err := aprCheckResult(m, f["result"], s.session); err != nil {
			return fmt.Errorf("server frame %d (%s): %w", i, m, err)
		}
		responses[m] = append(responses[m], f)
	}
	if updates == 0 {
		return errors.New("the server streamed no session/update")
	}
	if n := len(responses["session/close"]); n != 2 {
		return fmt.Errorf("session/close answered %d times; want 2", n)
	}
	answered := 0
	for _, rs := range responses {
		answered += len(rs)
	}
	if answered != len(methods) {
		return fmt.Errorf("the server answered %d of the client's %d requests (%v)", answered, len(methods), aprKeys(responses))
	}
	return nil
}

func aprKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func aprCheckResult(method string, raw json.RawMessage, session string) error {
	switch method {
	case "initialize":
		var r struct {
			ProtocolVersion   *int            `json:"protocolVersion"`
			AgentCapabilities json.RawMessage `json:"agentCapabilities"`
		}
		if err := json.Unmarshal(raw, &r); err != nil || r.ProtocolVersion == nil || len(r.AgentCapabilities) == 0 || r.AgentCapabilities[0] != '{' {
			return fmt.Errorf("InitializeResponse needs protocolVersion and an agentCapabilities object: %s", raw)
		}
	case "session/new":
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &r); err != nil || r.SessionID != session {
			return fmt.Errorf("NewSessionResponse.sessionId = %q; want %q: %s", r.SessionID, session, raw)
		}
	case "session/prompt":
		var r struct {
			StopReason string `json:"stopReason"`
		}
		if err := json.Unmarshal(raw, &r); err != nil || !slices.Contains(aprStopReasons, r.StopReason) {
			return fmt.Errorf("PromptResponse.stopReason %q is not an ACP StopReason: %s", r.StopReason, raw)
		}
	case "session/close":
		t := bytes.TrimSpace(raw)
		if !bytes.Equal(t, []byte("null")) && (len(t) == 0 || t[0] != '{') {
			return fmt.Errorf("CloseSessionResponse is not an object: %s", raw)
		}
	}
	return nil
}

func (s *aprState) bothClosesAnswered() error {
	for i, err := range s.closeErr {
		if err != nil {
			return fmt.Errorf("close %d: %v", i+1, err)
		}
	}
	return nil
}

func (s *aprState) closedSessionIsSaved() error {
	st, err := s.client.SessionStatus(s.ctx, s.session)
	if err != nil {
		return fmt.Errorf("session/status after close: %v", err)
	}
	if st.Open {
		return fmt.Errorf("session/status after close = %+v; want saved (not open)", st)
	}
	if _, err := s.client.Prompt(s.ctx, s.session, "again"); acpwire.Code(err) != acpwire.CodeResourceNotFound {
		return fmt.Errorf("prompt after close = %v; want resource-not-found (%d)", err, acpwire.CodeResourceNotFound)
	}
	return nil
}

// --- protocol reference golden ----------------------------------------------

func (s *aprState) committedSchema(rel string) error {
	if rel != protoschema.SchemaFile {
		return fmt.Errorf("schema path %q is not protoschema.SchemaFile %q", rel, protoschema.SchemaFile)
	}
	repo, err := aprRepoRoot()
	if err != nil {
		return err
	}
	s.schema, err = os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	return err
}

func aprGoTool() string {
	exe := "go"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if p := filepath.Join(runtime.GOROOT(), "bin", exe); runtime.GOROOT() != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "go"
}

// generatorsRun runs the real genref command into a scratch root holding only
// the committed schema, and renders the same files in-process.
func (s *aprState) generatorsRun() error {
	mod, err := aprModuleRoot()
	if err != nil {
		return err
	}
	scratch := s.tb.TempDir()
	schemaPath := filepath.Join(scratch, filepath.FromSlash(protoschema.SchemaFile))
	if err := os.MkdirAll(filepath.Dir(schemaPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(schemaPath, s.schema, 0o644); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, aprGoTool(), "run", "./internal/wire/protoschema/cmd/genref", scratch)
	cmd.Dir = mod
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("genref: %v\n%s", err, out)
	}
	s.generated = map[string]string{}
	for _, name := range []string{protoschema.ReferenceFile, protoschema.TypeScriptFile} {
		b, err := os.ReadFile(filepath.Join(scratch, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("genref wrote no %s: %v", name, err)
		}
		s.generated[name] = string(b)
	}
	f, err := protoschema.Load(s.schema)
	if err != nil {
		return err
	}
	s.rendered = map[string]string{
		protoschema.ReferenceFile:  string(protoschema.Reference(f)),
		protoschema.TypeScriptFile: string(protoschema.TypeScript(f)),
	}
	return nil
}

func (s *aprState) generatedEqualsGolden(rel string) error {
	repo, err := aprRepoRoot()
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("committed %s: %v (run %s)", rel, err, protoschema.Regenerate)
	}
	got, ok := s.generated[rel]
	if !ok {
		return fmt.Errorf("%s is not a generator output", rel)
	}
	if string(want) != got {
		return fmt.Errorf("genref's %s differs from the committed file (run %s)\n%s", rel, protoschema.Regenerate, golden.Diff(string(want), got))
	}
	if r := s.rendered[rel]; r != got {
		return fmt.Errorf("the in-process render of %s differs from genref's\n%s", rel, golden.Diff(got, r))
	}
	return nil
}

func (s *aprState) referenceNamesEverything() error {
	f, err := protoschema.Load(s.schema)
	if err != nil {
		return err
	}
	if len(f.Methods) == 0 || len(f.Errors) == 0 || len(f.Defs) == 0 {
		return fmt.Errorf("the schema has %d methods, %d errors, %d types", len(f.Methods), len(f.Errors), len(f.Defs))
	}
	ref := s.generated[protoschema.ReferenceFile]
	var missing []string
	for _, m := range f.Methods {
		if !strings.Contains(ref, "| `"+m.Name+"` |") {
			missing = append(missing, "method "+m.Name)
		}
	}
	for _, e := range f.Errors {
		if !strings.Contains(ref, "| `"+e.Reason+"` | "+strconv.Itoa(e.Code)+" |") {
			missing = append(missing, "error "+e.Reason)
		}
	}
	for _, d := range f.Defs {
		if !strings.Contains(ref, "\n### "+d.Name+"\n") {
			missing = append(missing, "type "+d.Name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the reference lacks %v", missing)
	}
	return nil
}

// --- boot gating ------------------------------------------------------------

func (s *aprState) bootLoaderWith(flag string) error {
	name, ok := strings.CutPrefix(flag, "--profile ")
	if !ok || strings.TrimSpace(name) == "" {
		return fmt.Errorf("unsupported boot flag %q", flag)
	}
	s.profileName = strings.TrimSpace(name)
	s.ensureRoot()
	return nil
}

func (s *aprState) tableWithout(scenario string) error {
	s.ensureRoot()
	s.table = profile.EnablingTable{"DH-E-OTHER-1": {runtime.GOOS}}
	s.before = profile.EnablingTable{"DH-E-OTHER-1": {runtime.GOOS}}
	if s.table.Passed(scenario, runtime.GOOS) {
		return fmt.Errorf("the fixture records a %s pass", scenario)
	}
	return nil
}

func (s *aprState) ledgerHolding(run, stage, home string) error {
	s.ensureRoot()
	s.ledger = profile.RunLedger{{Run: run, Stage: stage, Home: s.aprPath(home)}}
	return nil
}

func (s *aprState) boot(run string, home string) error {
	def, err := profile.Lookup(s.profileName)
	if err != nil {
		return err
	}
	homeDir := s.aprPath(home)
	env := []string{"DSH_HOME=" + homeDir}
	if run != "" {
		env = append(env, profile.AcceptanceRunEnv+"="+run)
	}
	steps := &aprSteps{req: launch.Request{Cwd: s.root, Environ: env, Profile: def.Name}}
	app := launch.NewApp()
	var stderr testkit.Buffer
	ledger := s.ledger
	opts := boot.Options{
		Profile: def, Stderr: &stderr, App: app, Steps: steps, Enabling: s.table,
		Ledger: func() (profile.RunLedger, error) { return ledger, nil },
	}
	done := make(chan int, 1)
	go func() { done <- boot.Run(context.Background(), opts) }()
	res := &aprBootResult{homeDir: homeDir}
	select {
	case <-app.Ready():
		res.booted = true
		app.Stop(launch.Completed, output.OK)
		select {
		case res.status = <-done:
		case <-time.After(30 * time.Second):
			return errors.New("boot.Run did not return after the stop")
		}
	case res.status = <-done:
	case <-time.After(30 * time.Second):
		return fmt.Errorf("boot neither refused nor became ready:\n%s", stderr.String())
	}
	res.stderr, res.calls = stderr.String(), steps.Calls()
	steps.mu.Lock()
	if st := steps.state; st != nil {
		res.data, res.admit = st.Data.Status, st.Admission
	}
	steps.mu.Unlock()
	s.result = res
	return nil
}

func (s *aprState) bootRuns() error { return s.boot("", "/h/r39") }

func (s *aprState) bootRunsWith(flag, run, home string) error {
	if err := s.bootLoaderWith(flag); err != nil {
		return err
	}
	return s.boot(run, home)
}

func (s *aprState) refusedNaming(scenario string) error {
	r := s.result
	if r.booted {
		return fmt.Errorf("boot became ready with status %q; want refused", r.data)
	}
	if r.status != output.Unavailable {
		return fmt.Errorf("exit status = %d; want %d (unavailable):\n%s", r.status, output.Unavailable, r.stderr)
	}
	if !strings.Contains(r.stderr, scenario) || !strings.Contains(r.stderr, "disabled") {
		return fmt.Errorf("stderr = %q; want the disabled refusal naming %s", r.stderr, scenario)
	}
	return nil
}

func (s *aprState) stoppedBeforeHome() error {
	r := s.result
	if !slices.Equal(r.calls, []string{"facts"}) {
		return fmt.Errorf("boot steps run = %q; want facts only", r.calls)
	}
	if _, err := os.Stat(r.homeDir); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the home %s was touched (stat: %v)", r.homeDir, err)
	}
	return nil
}

func (s *aprState) tableUnchanged() error {
	if !reflect.DeepEqual(s.table, s.before) {
		return fmt.Errorf("the enabling table changed: %v; was %v", s.table, s.before)
	}
	if rec := profile.Recorded(); rec.Passed("DH-E-BUNDLE-5", runtime.GOOS) {
		return fmt.Errorf("the compiled-in enabling table records a DH-E-BUNDLE-5 pass: %v", rec)
	}
	return nil
}

func (s *aprState) refusedBecause(scenario, why string) error {
	if err := s.refusedNaming(scenario); err != nil {
		return err
	}
	if !strings.Contains(s.result.stderr, why) {
		return fmt.Errorf("stderr = %q; want the reason %q", s.result.stderr, why)
	}
	return s.stoppedBeforeHome()
}

func (s *aprState) bootsAs(status, run string) error {
	r := s.result
	if !r.booted {
		return fmt.Errorf("boot was refused (exit %d); want it to boot:\n%s", r.status, r.stderr)
	}
	if r.data != status || r.admit.Status != status || r.admit.Run != run {
		return fmt.Errorf("launch status = %q, admission %+v; want %s of %s", r.data, r.admit, status, run)
	}
	label := fmt.Sprintf("dsh: profile %s: %s (run %s of DH-S-39, gated on DH-E-BUNDLE-5)", s.profileName, status, run)
	if !strings.Contains(r.stderr, label) {
		return fmt.Errorf("stderr = %q; want the label %q", r.stderr, label)
	}
	if r.status != output.OK {
		return fmt.Errorf("exit status after the stop = %d; want %d", r.status, output.OK)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Registration.
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_acp_protocol_reference_and_presets(ctx *godog.ScenarioContext) {
	s := &aprState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = aprState{tb: &aprTB{TB: aprOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if err := s.tb.finish(); err != nil && stepErr == nil {
			return c, err
		}
		return c, nil
	})

	ctx.Step(`^acpserver serving an in-memory ACP client over io\.Pipe with a model replying "([^"]*)"$`, s.acpServing)
	ctx.Step(`^the client initializes$`, s.clientInitializes)
	ctx.Step(`^the client opens a session$`, s.clientOpensSession)
	ctx.Step(`^the client prompts "([^"]*)"$`, s.clientPrompts)
	ctx.Step(`^the client closes the session$`, s.clientCloses)
	ctx.Step(`^the client closes the session again$`, s.clientClosesAgain)
	ctx.Step(`^the initialize response carries the ACP protocol version and advertises close, list, resume and status but not loadSession$`, s.initAdvertises)
	ctx.Step(`^the prompt streamed "([^"]*)" and stopped with "([^"]*)"$`, s.promptStreamed)
	ctx.Step(`^every frame on the wire is a JSON-RPC 2\.0 message following the ACP schema$`, s.wireFollowsSchema)
	ctx.Step(`^both closes answered with a result and the second close is a no-op$`, s.bothClosesAnswered)
	ctx.Step(`^the closed session reads as saved and a further prompt is refused as resource-not-found$`, s.closedSessionIsSaved)

	ctx.Step(`^the committed protocol schema "([^"]*)"$`, s.committedSchema)
	ctx.Step(`^the protocol generators run$`, s.generatorsRun)
	ctx.Step(`^the generated "([^"]*)" equals its committed golden$`, s.generatedEqualsGolden)
	ctx.Step(`^the reference names every method, error reason and type of the schema$`, s.referenceNamesEverything)

	ctx.Step(`^the boot loader with "([^"]*)"$`, s.bootLoaderWith)
	ctx.Step(`^an enabling table fixture with no "([^"]*)" pass recorded$`, s.tableWithout)
	ctx.Step(`^an injected enabling table without a "([^"]*)" pass$`, s.tableWithout)
	ctx.Step(`^an injected run ledger holding run "([^"]*)" for "([^"]*)" with scratch home "([^"]*)"$`, s.ledgerHolding)
	ctx.Step(`^boot runs$`, s.bootRuns)
	ctx.Step(`^boot runs "([^"]*)" with DSH_ACCEPTANCE_RUN "([^"]*)" and home "([^"]*)"$`, s.bootRunsWith)
	ctx.Step(`^boot refuses with exit status unavailable and a message naming "([^"]*)"$`, s.refusedNaming)
	ctx.Step(`^boot stopped before touching the home$`, s.stoppedBeforeHome)
	ctx.Step(`^the enabling table is unchanged$`, s.tableUnchanged)
	ctx.Step(`^the launch is refused naming "([^"]*)" because "([^"]*)"$`, s.refusedBecause)
	ctx.Step(`^the launch boots with status "([^"]*)" for run "([^"]*)"$`, s.bootsAs)
}

func TestE2E_connectors_plugins_credentials_and_operations_acp_protocol_reference_and_presets(t *testing.T) {
	aprOuterT = t
	suite := godog.TestSuite{
		Name:                "connectors_plugins_credentials_and_operations_acp_protocol_reference_and_presets",
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_acp_protocol_reference_and_presets,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_acp_protocol_reference_and_presets.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
