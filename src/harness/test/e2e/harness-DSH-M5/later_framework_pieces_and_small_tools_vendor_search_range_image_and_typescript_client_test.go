//go:build e2e

package e2e

// Stage 2.4 (DH-S-49 slice) of harness:DSH-M5: web.vendor.search logs its
// auxiliary request before it is sent and labels and warns on unsourced
// answers (DH-D-CONNECT-11, C170), office_render renders a worksheet range as
// one image after checking it before soffice starts (DH-D-MEDIA-7, C171), the
// TypeScript client is generated from the protocol schema and checked in
// (DH-D-SDK-11, C172), and the integrated head and the lane records of Stage
// 2.7, its Lane Proof stage, hold P-57, P-71 (5) and P-72. Every service is
// started by the test: the vendor search is
// the testkit/vendorsearch httptest fake on loopback, soffice is the fake
// program built into a temp directory, tsgen is the real command built from
// the module, and the git scenarios run the real git and go on this clone.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseeksearch"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/vendorsearch"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/protoschema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/tsgen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

const (
	vsrFeature = "later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client.feature"
	// vsrKey is a dummy vendor API key; only the fake accepts it.
	vsrKey = "sk-vsr-e2e-dummy-4711"
	// vsrS is the subject of Stage 3.12's squash S on main (P-72 (1)).
	vsrS    = "[impl] Operator Test Gate Commit on Main"
	vsrRuns = "docs/stories/harness-DSH-M1/evidence/runs"
	// vsrMerger is Forge's merger identity (P-57).
	vsrMerger  = "forge-merger@local"
	vsrLimits  = "tools/harness-trace/limits.go"
	vsrNotes   = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	vsrSession = "s-vsr-e2e"
	// vsrRequest is deepseeksearch.RequestType's name.
	vsrRequest = "search/request"
	// vsrLaneProofTag marks the two scenarios that read Stage 2.7 (P-72). The
	// default run excludes them, so they cannot fail the package's shared run
	// before Stage 2.7 merges. vsrLaneProofEnv=1 runs them; Stage 2.4 stays
	// open until they pass.
	vsrLaneProofTag = "@p72-lane-proof"
	vsrLaneProofEnv = "DSH_M5_VSR_LANE_PROOF"
)

// vsrMarks are the planned marks the integrated head must not hold (Stage 2.4,
// P-38 (1)): main removed the last three, 49.12 removes the first.
var vsrMarks = []string{"web.web-search-deepseek.", "lsp.", "browser-use.", "computer-use."}

// vsrSuite is what TestE2E builds before godog runs: the helpers call
// t.Fatalf, so they cannot run inside a step.
var vsrSuite struct {
	t       *testing.T
	soffice string
	tsgen   string
	repo    string
}

// vsrTB is the suite's testing.TB with its own cleanups, so a scenario's
// loopback fake closes when the scenario ends, not when the suite does.
type vsrTB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
}

func (t *vsrTB) Helper() {}
func (t *vsrTB) Cleanup(f func()) {
	t.mu.Lock()
	t.cleanups = append(t.cleanups, f)
	t.mu.Unlock()
}
func (t *vsrTB) close() {
	t.mu.Lock()
	fs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(fs) - 1; i >= 0; i-- {
		fs[i]()
	}
}

// vsrLog is the session handle as a step's log: each append, once the session
// accepted it, is stamped from the clock the fake stamps its requests from.
type vsrLog struct {
	h     session.Handle
	tick  func() int64
	mu    sync.Mutex
	stamp map[event.Seq]int64
}

func (l *vsrLog) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	r, err := l.h.Append(ctx, d)
	if err != nil {
		return r, err
	}
	l.mu.Lock()
	l.stamp[r.Seq] = l.tick()
	l.mu.Unlock()
	return r, nil
}

func (l *vsrLog) Flush(ctx context.Context) (event.Offset, error) { return l.h.Flush(ctx) }

func (l *vsrLog) stampOf(seq event.Seq) (int64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, ok := l.stamp[seq]
	return v, ok
}

// vsrView is a step view resolved for one model route.
type vsrView struct{ route vocab.RouteID }

func (v vsrView) Target() htools.Target {
	return htools.Target{Model: agent.ModelSelection{Route: v.route}}
}
func (vsrView) Tools() []*htools.Declaration              { return nil }
func (vsrView) Lookup(string) (*htools.Declaration, bool) { return nil, false }
func (vsrView) Release()                                  {}

// vsrNoLog is office_render's step log: the range path logs nothing.
type vsrNoLog struct{}

func (vsrNoLog) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{}, nil
}
func (vsrNoLog) Flush(context.Context) (event.Offset, error) { return 0, nil }

// vsrDirs is the workspace as the file operations' working directory.
type vsrDirs struct{ root string }

func (d vsrDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d vsrDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d vsrDirs) Path() (string, error) { return d.root, nil }
func (d vsrDirs) Root() (string, error) { return d.root, nil }

type vsrState struct {
	tb   *vsrTB
	tmp  string
	ctx  context.Context
	stop context.CancelFunc

	// vendor search
	clock   atomic.Int64
	fake    *vendorsearch.Server
	store   *secret.Store
	search  *webtools.Set
	statMu  sync.Mutex
	status  []string
	root    *cordis.Context
	handle  session.Handle
	log     *vsrLog
	queries []string
	results []string

	// range render
	record    string
	ws        string
	office    *core.Service
	render    *officetools.Set
	bookSum   [32]byte
	renderErr error
	content   htools.Content
	rendered  string

	// TypeScript client
	schema    []byte
	genRoot   string
	generated map[string][]byte

	// git: Stage 2.4's PR, Stage 2.7's proof PR, its E and Stage 3.12's S
	pr          int
	squash      string
	head        string
	main        string
	proof       int
	proofSquash string
	proofHead   string
	fec         string
	sCommit     string
	wt          string
	trace       vsrRun
	events      vsrRun
	block       string
	after       []string
	runs        map[string][]*vsrLaneRun
	body        string
	diff        []string
	mods        []string
}

type vsrRun struct {
	out  string
	exit int
	took time.Duration
}

func (s *vsrState) init() error {
	s.tb = &vsrTB{TB: vsrSuite.t}
	dir, err := os.MkdirTemp("", "vsr-e2e-")
	if err != nil {
		return err
	}
	s.tmp = dir
	s.ctx, s.stop = context.WithTimeout(context.Background(), 8*time.Minute)
	return nil
}

func (s *vsrState) dispose() {
	if s.handle != nil {
		_ = s.handle.Close(context.Background())
	}
	if s.root != nil {
		s.root.Dispose()
	}
	if s.office != nil {
		_ = s.office.Close()
	}
	if s.tb != nil {
		s.tb.close()
	}
	if s.wt != "" {
		vsrRemoveWorktree(s.wt)
	}
	if s.stop != nil {
		s.stop()
	}
	if s.tmp != "" {
		_ = os.RemoveAll(s.tmp)
	}
}

func (s *vsrState) mkdir(name string) (string, error) {
	d := filepath.Join(s.tmp, name)
	return d, os.MkdirAll(d, 0o755)
}

// Vendor search.

func (s *vsrState) fakeOn(mode vendorsearch.Mode) error {
	s.fake = vendorsearch.New(s.tb, vendorsearch.Options{Mode: mode, Key: vsrKey, Tick: func() int64 { return s.clock.Add(1) }})
	if !strings.HasPrefix(s.fake.URL(), "http://127.0.0.1:") && !strings.HasPrefix(s.fake.URL(), "http://[::1]:") {
		return fmt.Errorf("the fake vendor search is at %s, not on loopback", s.fake.URL())
	}
	return nil
}

func (s *vsrState) fakeSourced() error   { return s.fakeOn(vendorsearch.Sourced) }
func (s *vsrState) fakeUnsourced() error { return s.fakeOn(vendorsearch.Unsourced) }

func (s *vsrState) keyStored() error {
	// The store creates the directory itself, private to its owner.
	dir := filepath.Join(s.tmp, "secrets")
	s.store = secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	_, err := s.store.Set(s.ctx, deepseekapi.DefaultCredential, secret.NewValue(vsrKey), secret.AnyRevision)
	return err
}

func (s *vsrState) providerRegistered() error {
	auth := account.NewAuthorizer(account.Config{APIKey: deepseekapi.DefaultCredential, InferenceOrigin: s.fake.URL()}, s.store, nil)
	clients := func(_ context.Context, _ string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
		return &http.Client{CheckRedirect: redirect}, func() {}, nil
	}
	p, err := deepseeksearch.New(deepseeksearch.Config{}, deepseeksearch.Options{
		Auth: auth, Clients: clients, InferenceOrigin: s.fake.URL(), Mask: s.store.MaskString,
		Status: func(w string) { s.statMu.Lock(); s.status = append(s.status, w); s.statMu.Unlock() },
	})
	if err != nil {
		return err
	}
	reg := web.New(web.Config{SearchProvider: deepseeksearch.ID})
	if _, err := reg.RegisterSearch(p); err != nil {
		return err
	}
	s.search = webtools.New(reg, nil)
	return nil
}

func (s *vsrState) sessionOpen() error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.root = root
	h, err := session.NewService(root, memstore.New(), session.Config{}).Create(s.ctx, nil, session.CreateOptions{Header: session.Header{ID: vsrSession}})
	if err != nil {
		return err
	}
	s.handle = h
	s.log = &vsrLog{h: h, tick: func() int64 { return s.clock.Add(1) }, stamp: map[event.Seq]int64{}}
	return nil
}

func (s *vsrState) call(q string) error {
	run := htools.Run{CallID: fmt.Sprintf("c%d", len(s.results)+1), Agent: agent.Ref{Session: vsrSession, Incarnation: 1}}.WithDisclosure(vsrView{}, s.log)
	out, err := s.search.Search(s.ctx, webtools.SearchIn{Queries: q}, run)
	if err != nil {
		return fmt.Errorf("web_search %q: %w", q, err)
	}
	s.queries = append(s.queries, q)
	s.results = append(s.results, out)
	return nil
}

func (s *vsrState) searchOnce(q string) error { return s.call(q) }

func (s *vsrState) searchThrice(n int, q1, q2, q3 string) error {
	qs := []string{q1, q2, q3}
	if n != len(qs) {
		return fmt.Errorf("the step names %d queries for %d calls", len(qs), n)
	}
	for _, q := range qs {
		if err := s.call(q); err != nil {
			return err
		}
	}
	return nil
}

// requests are the search/request events the session holds.
func (s *vsrState) requests() ([]event.Event, error) {
	evs, err := s.handle.Read(s.ctx, 0, 0)
	if err != nil {
		return nil, err
	}
	var out []event.Event
	for _, e := range evs {
		if e.Type() == vsrRequest {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *vsrState) logHolds(typ, q, kind string) error {
	evs, err := s.requests()
	if err != nil {
		return err
	}
	if typ != vsrRequest {
		return fmt.Errorf("the step names %q; the provider logs %q", typ, vsrRequest)
	}
	if len(evs) != 1 {
		return fmt.Errorf("the session holds %d %s events, want 1", len(evs), typ)
	}
	raw := evs[0].Raw()
	for _, want := range []string{`"query":` + strconv.Quote(q), `"credential":` + strconv.Quote(kind), `"provider":` + strconv.Quote(deepseeksearch.ID)} {
		if !strings.Contains(raw, want) {
			return fmt.Errorf("%s %s lacks %s", typ, raw, want)
		}
	}
	return nil
}

func (s *vsrState) fakeRecorded(q string) error {
	reqs := s.fake.Requests()
	if len(reqs) != 1 {
		return fmt.Errorf("the fake recorded %d requests, want 1", len(reqs))
	}
	if r := reqs[0]; r.Path != vendorsearch.Path || !strings.Contains(r.Query, q) {
		return fmt.Errorf("the fake recorded %s for %q, want %s for %q", r.Path, r.Query, vendorsearch.Path, q)
	}
	return nil
}

func (s *vsrState) loggedBeforeSent(typ string) error {
	evs, err := s.requests()
	if err != nil {
		return err
	}
	reqs := s.fake.Requests()
	if len(evs) != 1 || len(reqs) != 1 {
		return fmt.Errorf("logged %d, sent %d; want 1 and 1", len(evs), len(reqs))
	}
	at, ok := s.log.stampOf(evs[0].Seq())
	if !ok {
		return fmt.Errorf("%s (seq %d) did not go through the step's log", typ, evs[0].Seq())
	}
	if at >= reqs[0].Tick {
		return fmt.Errorf("%s appended at %d, the request recorded at %d: not logged before send", typ, at, reqs[0].Tick)
	}
	fmt.Printf("    | %s appended at sequence %d, the fake recorded the request at %d\n", typ, at, reqs[0].Tick)
	return nil
}

func (s *vsrState) noKey(typ string) error {
	evs, err := s.requests()
	if err != nil {
		return err
	}
	for _, e := range evs {
		if strings.Contains(e.Raw(), vsrKey) || strings.Contains(e.ColdRaw(), vsrKey) {
			return fmt.Errorf("%s carries the API key: %s", typ, e.Raw())
		}
	}
	if r := s.fake.Requests(); len(r) == 0 || r[0].Authorization != "Bearer "+vsrKey && r[0].APIKey != vsrKey {
		return errors.New("the fake did not receive the stored key: the request was not the authorized one")
	}
	return nil
}

func (s *vsrState) listsSources() error {
	if len(s.results) != 1 {
		return fmt.Errorf("%d results, want 1", len(s.results))
	}
	out := s.results[0]
	if !strings.HasPrefix(out, webtools.UntrustedLine+"\n") {
		return fmt.Errorf("the result does not open with the untrusted line:\n%s", out)
	}
	for i, src := range vendorsearch.DefaultSources {
		if line := fmt.Sprintf("%d. [%s](%s)", i+1, src.Title, src.URL); !strings.Contains(out, line) {
			return fmt.Errorf("the result lacks %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "unsourced") || strings.Contains(out, "Warning:") {
		return fmt.Errorf("a sourced answer is labelled or warned:\n%s", out)
	}
	return nil
}

func (s *vsrState) eachUnsourced(n int, label string) error {
	if len(s.results) != n {
		return fmt.Errorf("%d results, want %d", len(s.results), n)
	}
	for i, out := range s.results {
		answer := fmt.Sprintf("The answer. (about %s)", s.queries[i])
		want := fmt.Sprintf("%s (%s; do not cite it):\n%s\n", webtools.UnsourcedLabel, label, answer)
		if !strings.Contains(out, want) {
			return fmt.Errorf("result %d lacks %q:\n%s", i+1, want, out)
		}
		if strings.Contains(out, "](http") {
			return fmt.Errorf("result %d lists a source for an unsourced answer:\n%s", i+1, out)
		}
	}
	return nil
}

func (s *vsrState) noWarningEarly() error {
	for i := range 2 {
		if strings.Contains(s.results[i], "Warning:") {
			return fmt.Errorf("result %d carries a warning:\n%s", i+1, s.results[i])
		}
	}
	return nil
}

func (s *vsrState) thirdWarned() error {
	if want := "Warning: " + deepseeksearch.UnsourcedWarning + "\n"; !strings.Contains(s.results[2], want) {
		return fmt.Errorf("result 3 lacks %q:\n%s", want, s.results[2])
	}
	return nil
}

func (s *vsrState) statusOnce() error {
	s.statMu.Lock()
	defer s.statMu.Unlock()
	if len(s.status) != 1 || s.status[0] != deepseeksearch.UnsourcedWarning {
		return fmt.Errorf("the status got %q, want the warning once", s.status)
	}
	return nil
}

func (s *vsrState) logHoldsN(n int, typ string) error {
	evs, err := s.requests()
	if err != nil {
		return err
	}
	if len(evs) != n || typ != vsrRequest {
		return fmt.Errorf("the session holds %d %s events, want %d", len(evs), vsrRequest, n)
	}
	for i, e := range evs {
		if !strings.Contains(e.Raw(), `"query":`+strconv.Quote(s.queries[i])) {
			return fmt.Errorf("%s %d is %s, want the query %q", typ, i+1, e.Raw(), s.queries[i])
		}
	}
	return nil
}

// Range render.

func (s *vsrState) sofficeRecording() error {
	s.record = filepath.Join(s.tmp, "soffice-record")
	return nil
}

func (s *vsrState) sofficeRecords() ([]string, error) {
	b, err := os.ReadFile(s.record)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n"), nil
}

func (s *vsrState) starts() (int, error) {
	recs, err := s.sofficeRecords()
	n := 0
	for _, l := range recs {
		if strings.HasPrefix(l, "start ") {
			n++
		}
	}
	return n, err
}

func (s *vsrState) workbookIn(name, a, b string) error {
	ws, err := s.mkdir("ws")
	if err != nil {
		return err
	}
	s.ws = ws
	return os.WriteFile(filepath.Join(ws, name), fakesoffice.Workbook("", fakesoffice.Sheet{Name: a}, fakesoffice.Sheet{Name: b}), 0o600)
}

func (s *vsrState) officeRendering() error {
	dirs := map[string]string{}
	for _, d := range []string{"home", "office-home", "office-dir"} {
		p, err := s.mkdir(d)
		if err != nil {
			return err
		}
		dirs[d] = p
	}
	l := home.New(dirs["home"])
	if err := home.Ensure(l); err != nil {
		return err
	}
	blobs, err := blob.New(l)
	if err != nil {
		return err
	}
	att, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		return err
	}
	cat, err := llm.NewCatalogue("v/eyes",
		llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat, DisplayName: "Eyes", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 2048}})
	if err != nil {
		return err
	}
	fo := fakesoffice.Options{Record: s.record}
	e, err := soffice.New(soffice.Options{Config: soffice.Config{Path: vsrSuite.soffice}, Env: subprocess.Env(fo.Env()), Home: dirs["office-home"], Locations: []string{},
		LookPath: func(string, subprocess.Env) (string, error) { return "", errors.New("not on PATH") },
		Plan:     soffice.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{soffice.HelperKind}}, nil, soffice.ConfinementOff)})
	if err != nil {
		return err
	}
	r, err := raster.New(raster.Options{Exporter: e})
	if err != nil {
		return err
	}
	svc, err := core.New(core.Options{Engine: e, Dir: dirs["office-dir"], Rasterizer: r})
	if err != nil {
		return err
	}
	s.office = svc
	wd := vsrDirs{s.ws}
	o := ops.New(cordis.New(), local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
	s.render = officetools.New(officetools.Options{
		Ops:       o,
		Service:   func() (office.Service, bool) { return svc, true },
		Store:     func() (*attachments.Store, bool) { return att, true },
		Catalogue: func() *llm.Catalogue { return cat },
	})
	return nil
}

func (s *vsrState) bookSha() ([32]byte, error) {
	b, err := os.ReadFile(filepath.Join(s.ws, "book.xlsx"))
	return sha256.Sum256(b), err
}

func (s *vsrState) noteSha() (err error) {
	s.bookSum, err = s.bookSha()
	return err
}

func (s *vsrState) renderRange(rng, input string) error {
	run := htools.Run{CallID: "r1", Agent: agent.Ref{Session: vsrSession}}.WithDisclosure(vsrView{route: "v/eyes"}, vsrNoLog{})
	s.content, s.renderErr = s.render.Render(s.ctx, officetools.RenderIn{Input: input, Range: rng}, run)
	s.rendered = rng
	return nil
}

func (s *vsrState) renderSaved(rng, input, dir string) error {
	run := htools.Run{CallID: "r2", Agent: agent.Ref{Session: vsrSession}}.WithDisclosure(vsrView{route: "v/eyes"}, vsrNoLog{})
	s.content, s.renderErr = s.render.Render(s.ctx, officetools.RenderIn{Input: input, Range: rng, SaveDir: dir}, run)
	s.rendered = rng
	return nil
}

func (s *vsrState) failsWith(kind string) error {
	if s.renderErr == nil {
		return fmt.Errorf("rendering %s succeeded, want %s", s.rendered, kind)
	}
	if got := string(herr.Kind(s.renderErr)); got != kind || kind != string(office.ReasonRange) {
		return fmt.Errorf("rendering %s failed with %q (%v), want %q", s.rendered, got, s.renderErr, kind)
	}
	return nil
}

func (s *vsrState) startsN(n int) error {
	got, err := s.starts()
	if err != nil {
		return err
	}
	if got != n {
		recs, _ := s.sofficeRecords()
		return fmt.Errorf("the fake soffice recorded %d starts, want %d: %q", got, n, recs)
	}
	return nil
}

func (s *vsrState) startsAtLeast(n int) error {
	got, err := s.starts()
	if err != nil {
		return err
	}
	if got < n {
		return fmt.Errorf("the fake soffice recorded %d starts, want at least %d", got, n)
	}
	return nil
}

// page is the page export of the range print: its width and height.
func (s *vsrState) page() (int, int, error) {
	recs, err := s.sofficeRecords()
	if err != nil {
		return 0, 0, err
	}
	re := regexp.MustCompile(`^page \d+ 1 (\d+)x(\d+) range$`)
	for _, l := range recs {
		if m := re.FindStringSubmatch(l); m != nil {
			w, _ := strconv.Atoi(m[1])
			h, _ := strconv.Atoi(m[2])
			return w, h, nil
		}
	}
	return 0, 0, fmt.Errorf("no range page export among the records %q", recs)
}

func (s *vsrState) oneImage(rng string) error {
	if s.renderErr != nil {
		return fmt.Errorf("rendering %s: %w", rng, s.renderErr)
	}
	w, h, err := s.page()
	if err != nil {
		return err
	}
	area := fakesoffice.RangeArea(w, h)
	c := s.content
	images := 0
	for _, p := range c.Parts {
		if p.Image != nil {
			images++
		}
	}
	label := fmt.Sprintf("Range %s (%dx%d)", rng, area.Dx(), area.Dy())
	if len(c.Parts) != 3 || images != 1 || c.Parts[2].Image == nil || c.Parts[0].Text == nil || c.Parts[1].Text == nil ||
		!strings.HasPrefix(c.Parts[0].Text.Text, "Rendered range "+rng+" of ") || !strings.HasPrefix(c.Parts[1].Text.Text, label) {
		return fmt.Errorf("the result is %d parts with %d images, want 3 parts, one image, labelled %q", len(c.Parts), images, label)
	}
	recs, err := s.sofficeRecords()
	if err != nil {
		return err
	}
	sheet, cells, _ := strings.Cut(rng, "!")
	a, b, _ := strings.Cut(cells, ":")
	abs := func(cell string) string {
		i := strings.IndexFunc(cell, func(r rune) bool { return r >= '0' && r <= '9' })
		return "$" + cell[:i] + "$" + cell[i:]
	}
	printed := " " + sheet + "!" + abs(a) + ":" + abs(b) + " tab="
	if !slices.ContainsFunc(recs, func(l string) bool {
		return strings.HasPrefix(l, "range ") && strings.Contains(l, printed) && strings.HasSuffix(l, " fit=1 pages=1")
	}) {
		return fmt.Errorf("records %q: the range %s was not printed alone on one page", recs, rng)
	}
	return nil
}

func (s *vsrState) savedFixed() error {
	_, cells, _ := strings.Cut(s.rendered, "!")
	name := "book-range-" + strings.ReplaceAll(cells, ":", "-") + ".png"
	saved, err := os.ReadFile(filepath.Join(s.ws, "out", name))
	if err != nil {
		return fmt.Errorf("the image was not saved: %w", err)
	}
	got, err := png.Decode(bytes.NewReader(saved))
	if err != nil {
		return err
	}
	w, h, err := s.page()
	if err != nil {
		return err
	}
	want, err := png.Decode(bytes.NewReader(fakesoffice.RangeImage(w, h)))
	if err != nil {
		return err
	}
	area := fakesoffice.RangeArea(w, h)
	if got.Bounds().Size() != area.Size() {
		return fmt.Errorf("the saved image is %v, want the range alone, %v", got.Bounds().Size(), area.Size())
	}
	gb := got.Bounds()
	for y := range area.Dy() {
		for x := range area.Dx() {
			g := color.GrayModel.Convert(got.At(gb.Min.X+x, gb.Min.Y+y)).(color.Gray)
			e := color.GrayModel.Convert(want.At(area.Min.X+x, area.Min.Y+y)).(color.Gray)
			if g != e {
				return fmt.Errorf("the saved image differs from the fake's range at %v: %v, want %v", image.Pt(x, y), g, e)
			}
		}
	}
	return nil
}

func (s *vsrState) shaUnchanged() error {
	now, err := s.bookSha()
	if err != nil {
		return err
	}
	if now != s.bookSum {
		return fmt.Errorf("the workbook's sha256 is %x, was %x: office_render changed it", now, s.bookSum)
	}
	return nil
}

// TypeScript client.

func (s *vsrState) schemaAtHead() (err error) {
	s.schema, err = vsrGitBytes(vsrSuite.repo, "show", "HEAD:"+protoschema.SchemaFile)
	if err == nil && len(s.schema) == 0 {
		err = errors.New("the schema at HEAD is empty")
	}
	return err
}

func (s *vsrState) tsgenBuilt() error {
	if fi, err := os.Stat(vsrSuite.tsgen); err != nil || fi.IsDir() {
		return fmt.Errorf("the tsgen command %s was not built: %v", vsrSuite.tsgen, err)
	}
	return nil
}

func (s *vsrState) tsgenRuns() error {
	root, err := s.mkdir("tsroot")
	if err != nil {
		return err
	}
	p := filepath.Join(root, filepath.FromSlash(protoschema.SchemaFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, s.schema, 0o644); err != nil {
		return err
	}
	out, err := exec.CommandContext(s.ctx, vsrSuite.tsgen, root).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tsgen %s: %v\n%s", root, err, out)
	}
	s.genRoot = root
	dir := filepath.Join(root, filepath.FromSlash(tsgen.Dir))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	s.generated = map[string][]byte{}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		s.generated[e.Name()] = b
	}
	return nil
}

func (s *vsrState) writesFiles(a, b string) error {
	names := slices.Sorted(vsrKeys(s.generated))
	if want := []string{a, b}; !slices.Equal(names, want) {
		return fmt.Errorf("tsgen wrote %q, want %q", names, want)
	}
	for n, b := range s.generated {
		if len(b) == 0 {
			return fmt.Errorf("tsgen wrote an empty %s", n)
		}
	}
	return nil
}

func vsrKeys(m map[string][]byte) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func (s *vsrState) equalsWorktree() error {
	for n, want := range s.generated {
		got, err := os.ReadFile(filepath.Join(vsrSuite.repo, filepath.FromSlash(tsgen.Dir), n))
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s/%s differs from what tsgen renders from the schema at HEAD (%d bytes, want %d); run %s", tsgen.Dir, n, len(got), len(want), tsgen.Regenerate)
		}
	}
	return nil
}

func (s *vsrState) equalsHead() error {
	for n, want := range s.generated {
		got, err := vsrGitBytes(vsrSuite.repo, "show", "HEAD:"+tsgen.Dir+"/"+n)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s/%s at HEAD differs from what tsgen renders (%d bytes, want %d)", tsgen.Dir, n, len(got), len(want))
		}
	}
	return nil
}

func (s *vsrState) onlyGenerated(hand string) error {
	out, err := vsrGit(vsrSuite.repo, "ls-tree", "--name-only", "HEAD", tsgen.Dir+"/")
	if err != nil {
		return err
	}
	var got []string
	for _, l := range strings.Fields(out) {
		got = append(got, path.Base(l))
	}
	want := append(slices.Sorted(vsrKeys(s.generated)), tsgen.HandWritten...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || !slices.Contains(tsgen.HandWritten, hand) {
		return fmt.Errorf("%s holds %q at HEAD, want %q (the generated files and %s)", tsgen.Dir, got, want, hand)
	}
	return nil
}

// Git: the integrated head and its lane records.

func (s *vsrState) gitPreflight() error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	v, err := vsrGit(vsrSuite.repo, "--version")
	if err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	shallow, err := vsrGit(vsrSuite.repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("this clone is shallow; the check needs the full history (git fetch --unshallow)")
	}
	fmt.Printf("    | %s\n", strings.TrimSpace(v))
	return nil
}

func (s *vsrState) mainFetched(cmd string) error {
	args := strings.Fields(cmd)
	if len(args) != 4 || args[0] != "git" || args[1] != "fetch" {
		return fmt.Errorf("the step names %q, not a git fetch", cmd)
	}
	if _, err := vsrGit(vsrSuite.repo, append([]string{"fetch", "--no-tags", "--quiet"}, args[2:]...)...); err != nil {
		return err
	}
	var err error
	if s.main, err = vsrRev("FETCH_HEAD"); err != nil {
		return err
	}
	fmt.Printf("    | origin/main %s\n", s.main[:12])
	return nil
}

// squashTree resolves Stage 2.4's squash commit on origin/main, fetches its
// PR head and checks that the squash's tree is the head's (P-72 facts).
func (s *vsrState) squashTree(short string, pr int, head string) error {
	sq, err := vsrRev(short + "^{commit}")
	if err != nil || sq == "" {
		return fmt.Errorf("%s resolves to no commit in this clone: %v", short, err)
	}
	if !vsrAncestor(sq, s.main) {
		return fmt.Errorf("%s is not on origin/main %s", sq[:12], s.main[:12])
	}
	subj, err := vsrGit(vsrSuite.repo, "log", "-1", "--format=%s", sq)
	if err != nil {
		return err
	}
	if want := fmt.Sprintf(" (#%d)", pr); !strings.HasPrefix(subj, "[impl] ") || !strings.HasSuffix(strings.TrimSpace(subj), want) {
		return fmt.Errorf("%s is %q, not the squash of PR #%d", sq[:12], strings.TrimSpace(subj), pr)
	}
	if _, err := vsrGit(vsrSuite.repo, "fetch", "--no-tags", "--quiet", "origin", fmt.Sprintf("refs/pull/%d/head", pr)); err != nil {
		return err
	}
	h, err := vsrRev("FETCH_HEAD")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(h, head) {
		return fmt.Errorf("PR #%d's head is %s, the step names %s", pr, h[:12], head)
	}
	sqTree, err := vsrRev(sq + "^{tree}")
	if err != nil {
		return err
	}
	hTree, err := vsrRev(h + "^{tree}")
	if err != nil {
		return err
	}
	if sqTree != hTree {
		return fmt.Errorf("the squash %s has the tree %s, its PR head %s the tree %s", sq[:12], sqTree[:12], h[:12], hTree[:12])
	}
	s.pr, s.squash, s.head = pr, sq, h
	fmt.Printf("    | PR #%d: squash %s and head %s share the tree %s\n", pr, sq[:12], h[:12], sqTree[:12])
	return nil
}

// headIntegrates checks that Stage 2.4's PR head is Forge's clean two-parent
// merge of origin/main (P-57) holding the stated resolution (P-38 (1)).
func (s *vsrState) headIntegrates() error {
	if err := s.cleanForgeMerge(s.head); err != nil {
		return err
	}
	if err := s.resolution(s.head, s.head); err != nil {
		return fmt.Errorf("PR #%d's head %s: %w", s.pr, s.head[:12], err)
	}
	fmt.Printf("    | %s by %s, parents %v\n", s.head[:12], vsrAuthor(s.head), vsrShort(vsrParents(s.head)))
	return nil
}

// vsrStageS is Stage 3.12's squash commit S on origin/main, "" while it has
// not merged (P-72 (1)).
func (s *vsrState) vsrStageS() (string, error) {
	out, err := vsrGit(vsrSuite.repo, "log", s.main, "--format=%H", "--fixed-strings", "--grep", vsrS)
	if err != nil {
		return "", err
	}
	f := strings.Fields(out)
	if len(f) != 1 {
		if len(f) > 1 {
			return "", fmt.Errorf("origin/main holds %d commits matching %q, want one", len(f), vsrS)
		}
		return "", nil
	}
	return f[0], nil
}

// proofFetched finds Stage 2.7's squash on origin/main by its subject and
// fetches its PR head (P-72 (4)).
func (s *vsrState) proofFetched(title string) error {
	re := regexp.MustCompile(`^\[impl\] ` + regexp.QuoteMeta(title) + ` \(#(\d+)\)$`)
	out, err := vsrGit(vsrSuite.repo, "log", "--first-parent", "--format=%H %s", s.main)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(out, "\n") {
		sha, subj, _ := strings.Cut(strings.TrimSpace(l), " ")
		if m := re.FindStringSubmatch(subj); m != nil {
			s.proof, _ = strconv.Atoi(m[1])
			s.proofSquash = sha
			break
		}
	}
	if s.proof == 0 {
		return s.proofMissing(title)
	}
	if _, err := vsrGit(vsrSuite.repo, "fetch", "--no-tags", "--quiet", "origin", fmt.Sprintf("refs/pull/%d/head", s.proof)); err != nil {
		return err
	}
	if s.proofHead, err = vsrRev("FETCH_HEAD"); err != nil {
		return err
	}
	fmt.Printf("    | Stage 2.7: PR #%d, squash %s, head %s\n", s.proof, s.proofSquash[:12], s.proofHead[:12])
	return nil
}

func (s *vsrState) proofMissing(title string) error {
	open := "gh found no PR with that title"
	c := exec.Command("gh", "pr", "list", "--state", "all", "--search", title+" in:title", "--json", "number,state", "--jq", `.[] | "#\(.number) \(.state)"`)
	c.Dir = vsrSuite.repo
	if b, err := c.Output(); err != nil {
		open = "gh pr list failed: " + err.Error()
	} else if l := strings.Fields(strings.TrimSpace(string(b))); len(l) > 0 {
		open = "gh lists " + strings.Join(l, " ")
	}
	waits := "Stage 3.12 has not merged either: no commit of origin/main has the subject " + strconv.Quote(vsrS)
	if sc, err := s.vsrStageS(); err != nil {
		return err
	} else if sc != "" {
		waits = "Stage 3.12 merged as " + sc[:12]
	}
	return fmt.Errorf("Stage 2.7 %q (P-72) has not merged: no first-parent commit of origin/main %s is \"[impl] %s (#<n>)\" (%s). Stage 2.7 depends on Stage 3.12 (%s). Stage 2.4's e2e reads Stage 2.7's final evidence commit and lane records (P-72 (4)), so the stage stays open until Stage 2.7 merges", title, s.main[:12], title, open, waits)
}

// vsrGate names a P-1 gate record: lane, E's sha7 and the UTC stamp.
var vsrGate = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`)

// evidence is E: the commit the newest gate record Stage 2.7's squash adds
// names. E is on the proof PR's first-parent chain and holds Stage 2.4's
// squash (P-72 (3)).
func (s *vsrState) evidence(short string) error {
	sq, err := vsrRev(short + "^{commit}")
	if err != nil || sq != s.squash {
		return fmt.Errorf("%s is not Stage 2.4's squash %s: %v", short, s.squash, err)
	}
	out, err := vsrGit(vsrSuite.repo, "diff", "--name-only", "--diff-filter=A", s.proofSquash+"^1", s.proofSquash, "--", vsrRuns+"/")
	if err != nil {
		return err
	}
	var newest, stamp string
	for _, p := range strings.Fields(out) {
		m := vsrGate.FindStringSubmatch(path.Base(p))
		if path.Dir(p) != vsrRuns || m == nil {
			continue
		}
		if m[3] > stamp {
			newest, stamp = p, m[3]
		}
	}
	if newest == "" {
		return fmt.Errorf("Stage 2.7's squash %s adds no gate record under %s", s.proofSquash[:12], vsrRuns)
	}
	b, err := vsrGitBytes(vsrSuite.repo, "show", s.proofSquash+":"+newest)
	if err != nil {
		return err
	}
	r := vsrParseRec(path.Base(newest), b)
	if len(r.commit) != 40 || !strings.HasPrefix(r.commit, vsrGate.FindStringSubmatch(r.name)[2]) {
		return fmt.Errorf("%s names the commit %q, not the commit of its file name", r.name, r.commit)
	}
	fp, err := vsrGit(vsrSuite.repo, "rev-list", "--first-parent", s.proofHead)
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(fp), r.commit) {
		return fmt.Errorf("%s names %s, which is not on PR #%d's first-parent chain", r.name, r.commit[:12], s.proof)
	}
	if !vsrAncestor(sq, r.commit) {
		return fmt.Errorf("E %s does not hold %s: git merge-base --is-ancestor exits non-zero", r.commit[:12], sq[:12])
	}
	s.fec = r.commit
	fmt.Printf("    | E %s, named by %s\n", s.fec[:12], r.name)
	return nil
}

func (s *vsrState) fecWorktree() error {
	wt := filepath.Join(os.TempDir(), "vsr-fec-"+s.fec[:12])
	vsrRemoveWorktree(wt)
	if _, err := vsrGit(vsrSuite.repo, "-c", "core.longpaths=true", "worktree", "add", "--detach", wt, s.fec); err != nil {
		return err
	}
	s.wt = wt
	return nil
}

func vsrRemoveWorktree(wt string) {
	_, _ = vsrGit(vsrSuite.repo, "worktree", "remove", "--force", wt)
	_ = os.RemoveAll(wt)
	_, _ = vsrGit(vsrSuite.repo, "worktree", "prune")
}

// resolution checks the stated resolution (Stage 2.4, P-38 (1)) at rev against
// the integration merge m: limitPlanned holds none of the marks, and
// persisted.notes holds main's subagent/started 1->1 lines (m's parent 2) and
// the branch's search/request line (m's parent 1).
func (s *vsrState) resolution(rev, m string) error {
	if err := vsrPlanned(rev); err != nil {
		return err
	}
	return s.notesAt(rev, m)
}

func vsrPlanned(rev string) error {
	b, err := vsrGitBytes(vsrSuite.repo, "show", rev+":"+vsrLimits)
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	start := strings.Index(text, "\nvar limitPlanned = []plannedFeature{\n")
	if start < 0 {
		return fmt.Errorf("%s at %s has no limitPlanned", vsrLimits, rev[:12])
	}
	block, _, ok := strings.Cut(text[start+1:], "\n}\n")
	if !ok {
		return fmt.Errorf("%s at %s: limitPlanned does not end", vsrLimits, rev[:12])
	}
	for _, mark := range vsrMarks {
		if strings.Contains(block, `"UP-DEBT-limit.packages.`+mark) {
			return fmt.Errorf("limitPlanned at %s holds the mark %q", rev[:12], mark)
		}
	}
	return nil
}

func vsrNoteLines(rev string) ([]string, error) {
	b, err := vsrGitBytes(vsrSuite.repo, "show", rev+":"+vsrNotes)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), nil
}

func (s *vsrState) notesAt(rev, m string) error {
	ps := vsrParents(m)
	landed, err := vsrNoteLines(s.squash)
	if err != nil {
		return err
	}
	if len(ps) != 2 {
		return fmt.Errorf("%s is not a two-parent merge", m[:12])
	}
	have, err := vsrNoteLines(rev)
	if err != nil {
		return err
	}
	mainSide, err := vsrNoteLines(ps[1])
	if err != nil {
		return err
	}
	branch, err := vsrNoteLines(ps[0])
	if err != nil {
		return err
	}
	pick := func(ls []string, prefix string) []string {
		var out []string
		for _, l := range ls {
			if strings.HasPrefix(l, prefix) {
				out = append(out, l)
			}
		}
		return out
	}
	started := pick(mainSide, "subagent/started 1->1 ")
	if len(started) != 2 {
		return fmt.Errorf("main's side %s holds %d subagent/started 1->1 lines, want 2", ps[1][:12], len(started))
	}
	request := pick(branch, "search/request 0->1 ")
	if len(request) != 1 {
		return fmt.Errorf("the branch side %s holds %d search/request lines, want 1", ps[0][:12], len(request))
	}
	// The branch's line is the one the stage landed with.
	if !slices.Equal(pick(landed, "search/request 0->1 "), request) {
		return fmt.Errorf("the branch side %s holds %q, the stage landed %q", ps[0][:12], request, pick(landed, "search/request 0->1 "))
	}
	for _, want := range append(started, request...) {
		if n := len(pick(have, want)); n != 1 {
			return fmt.Errorf("persisted.notes at %s holds %q %d times, want once", rev[:12], want, n)
		}
	}
	return nil
}

func (s *vsrState) goRun(cmd string) error {
	f := strings.Fields(cmd)
	env := []string{}
	for len(f) > 0 && strings.Contains(f[0], "=") {
		env = append(env, f[0])
		f = f[1:]
	}
	if len(f) < 4 || f[0] != "go" || f[1] != "-C" {
		return fmt.Errorf("the step names %q, not a go -C command", cmd)
	}
	args := append([]string{"-C", filepath.Join(s.wt, filepath.FromSlash(f[2]))}, f[3:]...)
	c := exec.CommandContext(s.ctx, "go", args...)
	c.Env = append(os.Environ(), env...)
	start := time.Now()
	out, err := c.CombinedOutput()
	r := vsrRun{out: string(out), took: time.Since(start)}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return fmt.Errorf("%s: %w", cmd, err)
		}
		r.exit = ee.ExitCode()
	}
	fmt.Printf("    | %s: exit %d in %.1fs\n", cmd, r.exit, r.took.Seconds())
	if strings.Contains(cmd, "harness-trace") {
		s.trace = r
	} else {
		s.events = r
	}
	return nil
}

func (s *vsrState) bothPass() error {
	for _, c := range []struct {
		name string
		r    vsrRun
		pkg  string
	}{
		{"GOWORK=off go -C tools/harness-trace test ./...", s.trace, "github.com/smartpcr/agent-plugin/tools/harness-trace"},
		{"GOWORK=off go -C src/harness test -count=1 ./internal/session/store/allevents", s.events, "github.com/smartpcr/agent-plugin/src/harness/internal/session/store/allevents"},
	} {
		if c.r.exit != 0 {
			return fmt.Errorf("%s exited %d:\n%s", c.name, c.r.exit, vsrTail(c.r.out, 40))
		}
		if !regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(c.pkg) + `\s`).MatchString(c.r.out) {
			return fmt.Errorf("%s did not report ok for %s:\n%s", c.name, c.pkg, vsrTail(c.r.out, 40))
		}
		if regexp.MustCompile(`(?m)^(FAIL|--- FAIL|--- SKIP)`).MatchString(c.r.out) {
			return fmt.Errorf("%s reported a failure or skip:\n%s", c.name, vsrTail(c.r.out, 40))
		}
	}
	return nil
}

func (s *vsrState) plannedClear(a, b, c, d string) error {
	if !slices.Equal([]string{a, b, c, d}, vsrMarks) {
		return fmt.Errorf("the step names %q, the stage %q", []string{a, b, c, d}, vsrMarks)
	}
	return vsrPlanned(s.fec)
}

func (s *vsrState) notesHold(started, request string) error {
	if started != "subagent/started" || request != "search/request" {
		return fmt.Errorf("the step names %q and %q", started, request)
	}
	return s.notesAt(s.fec, s.head)
}

// vsrTitle is a heading or an emphasized block title line. A "* " list item is
// not a title, even when it ends in emphasis.
var vsrTitle = regexp.MustCompile(`^(#+\s|\*[^*\s].*\*\s*$|\*\*.*\*\*\s*$)`)

// blockRead reads the named block of Stage 2.7's PR description: from the
// heading or block title naming it to the next heading or block title. Prose
// that merely mentions the name does not start the block.
func (s *vsrState) blockRead(name string) error {
	c := exec.Command("gh", "pr", "view", strconv.Itoa(s.proof), "--json", "body", "--jq", ".body")
	c.Dir = vsrSuite.repo
	var stderr bytes.Buffer
	c.Stderr = &stderr
	b, err := c.Output()
	if err != nil {
		return fmt.Errorf("gh pr view %d: %v: %s", s.proof, err, strings.TrimSpace(stderr.String()))
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, func(l string) bool {
		return strings.Contains(l, name) && vsrTitle.MatchString(strings.TrimSpace(l))
	})
	if start < 0 {
		return fmt.Errorf("PR #%d's description has no %q block under a heading or block title", s.proof, name)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if vsrTitle.MatchString(strings.TrimSpace(lines[i])) {
			end = i
			break
		}
	}
	s.body = strings.Join(lines, "\n")
	s.block = strings.Join(lines[start:end], "\n")
	fmt.Printf("    | PR #%d: the %q block has %d lines\n", s.proof, name, end-start)
	return nil
}

// vsrRec is one lane record's parsed header and trailer.
type vsrRec struct {
	name, commit, tree string
	command, started   string
	exit               int
	hasExit, ended     bool
	trailer, sum       string
	lines              []string
}

func vsrParseRec(name string, data []byte) *vsrRec {
	r := &vsrRec{name: name, exit: -1}
	body := bytes.TrimSuffix(data, []byte("\n"))
	i := bytes.LastIndexByte(body, '\n')
	if h, ok := strings.CutPrefix(string(body[i+1:]), "sha256: "); ok {
		sum := sha256.Sum256(data[:i+1])
		r.trailer, r.sum = h, fmt.Sprintf("%x", sum)
		body = body[:i+1]
	}
	r.lines = strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	first := func(dst *string, l, prefix string) {
		if v, ok := strings.CutPrefix(l, prefix); ok && *dst == "" {
			*dst = strings.TrimSpace(v)
		}
	}
	for _, l := range r.lines {
		first(&r.commit, l, "commit: ")
		first(&r.tree, l, "tree: ")
		first(&r.command, l, "command: ")
		first(&r.started, l, "started: ")
		if l == "--- end of output ---" {
			r.ended = true
		}
		if v, ok := strings.CutPrefix(l, "exit: "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				r.exit, r.hasExit = n, true
			}
		}
	}
	return r
}

// sealed is a sha256 trailer that hashes every byte before it.
func (r *vsrRec) sealed() bool { return r.trailer != "" && r.trailer == r.sum }

// output is the gate record's "--- output ---" section.
func (r *vsrRec) output() []string {
	i := slices.Index(r.lines, "--- output ---")
	j := slices.Index(r.lines, "--- end of output ---")
	if i < 0 || j < i {
		return nil
	}
	return r.lines[i+1 : j]
}

// vsrRehearse names wsl.sh's rehearsal record (P-33 terms).
var vsrRehearse = regexp.MustCompile(`^wsl-([0-9a-f]{7})-(\d{8}T\d{4}Z)-rehearse\.txt$`)

// vsrLaneRun is one lane script invocation on E (P-33 terms): win.ps1's gate
// record, or wsl.sh's gate record and the rehearsal record of the same stamp.
type vsrLaneRun struct {
	lane, stamp    string
	gate, rehearse *vsrRec
}

func (r *vsrLaneRun) label() string {
	if r.gate != nil {
		return r.gate.name
	}
	return r.rehearse.name
}

func (r *vsrLaneRun) started() string {
	if r.gate != nil && r.gate.started != "" {
		return r.gate.started
	}
	return r.stamp
}

// interrupted is why the run is not complete under P-33, "" when it is: every
// file of the run exists and is sealed, and each holds its exit line.
func (r *vsrLaneRun) interrupted() string {
	switch {
	case r.gate == nil:
		return "no gate record"
	case !r.gate.ended || !r.gate.hasExit:
		return r.gate.name + " has no end of output or exit line"
	case !r.gate.sealed():
		return r.gate.name + " has no sha256 trailer over its bytes"
	case r.lane != "wsl":
		return ""
	case r.rehearse == nil:
		return "the rehearsal record of " + r.gate.name + " is missing"
	case !r.rehearse.hasExit || !r.rehearse.sealed():
		return r.rehearse.name + " has no exit line or no sha256 trailer over its bytes"
	}
	return ""
}

// identity is what no acceptance waives: every file names E's full hash and
// the gate record's tree is clean.
func (r *vsrLaneRun) identity(e string) error {
	for _, f := range []*vsrRec{r.gate, r.rehearse} {
		if f != nil && f.commit != e {
			return fmt.Errorf("%s names the commit %q, not E %s", f.name, f.commit, e)
		}
	}
	if r.gate.tree != "clean" && !strings.HasPrefix(r.gate.tree, "clean (") {
		return fmt.Errorf("%s has the tree line %q, not clean", r.gate.name, r.gate.tree)
	}
	return nil
}

// passed is a gate exit 0 with every gate passed and, for wsl.sh, a
// rehearsal exit 0.
func (r *vsrLaneRun) passed() error {
	if r.gate.exit != 0 {
		return fmt.Errorf("%s exited %d", r.gate.name, r.gate.exit)
	}
	ok := false
	for _, l := range r.gate.output() {
		if strings.HasPrefix(l, "harness-gate: FAILED") || strings.HasPrefix(l, "harness-gate: FAIL ") {
			return fmt.Errorf("%s: %q", r.gate.name, l)
		}
		ok = ok || strings.HasPrefix(l, "harness-gate: PASSED all ")
	}
	if !ok {
		return fmt.Errorf("%s has no \"harness-gate: PASSED all\" line", r.gate.name)
	}
	if r.rehearse != nil && r.rehearse.exit != 0 {
		return fmt.Errorf("%s exited %d", r.rehearse.name, r.rehearse.exit)
	}
	return nil
}

var (
	vsrPkgFail   = regexp.MustCompile(`^FAIL\t(\S+)\t\S+$`)
	vsrBuildFail = regexp.MustCompile(`^FAIL\t\S+ \[(build|setup) failed\]`)
	vsrTestFail  = regexp.MustCompile(`^\s*--- FAIL: (\S+)`)
)

// vsrFailure is one package result of the test gate and the top-level tests
// that failed in it (P-33 (2) (ii), (iii)).
type vsrFailure struct {
	dir   string
	tests []string
}

func (r *vsrLaneRun) testFailures() ([]vsrFailure, error) {
	var out []vsrFailure
	var pending []string
	panics := 0
	for _, l := range r.gate.output() {
		switch {
		case vsrBuildFail.MatchString(l):
			return nil, fmt.Errorf("%s: %q is a build or setup failure", r.gate.name, l)
		case strings.HasPrefix(l, "panic: test timed out"):
			return nil, fmt.Errorf("%s: %q is a package timeout (P-44)", r.gate.name, l)
		case strings.HasPrefix(l, "panic:"):
			panics++
		}
		if m := vsrTestFail.FindStringSubmatch(l); m != nil {
			if t, _, _ := strings.Cut(m[1], "/"); !slices.Contains(pending, t) {
				pending = append(pending, t)
			}
		}
		if m := vsrPkgFail.FindStringSubmatch(l); m != nil {
			dir, ok := strings.CutPrefix(m[1], "github.com/smartpcr/agent-plugin/")
			if !ok {
				return nil, fmt.Errorf("%s: %q is no package of this repository", r.gate.name, l)
			}
			out = append(out, vsrFailure{dir: dir, tests: pending})
			pending, panics = nil, 0
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no FAIL<TAB><package><TAB><time> package result", r.gate.name)
	}
	if len(pending) > 0 || panics > 0 {
		return nil, fmt.Errorf("%s: the failures %q and %d panics belong to no package result", r.gate.name, pending, panics)
	}
	return out, nil
}

// diffPaths is git diff --name-only $(git merge-base origin/main E) E.
func (s *vsrState) diffPaths() ([]string, error) {
	if s.diff != nil {
		return s.diff, nil
	}
	mb, err := vsrGit(vsrSuite.repo, "merge-base", s.main, s.fec)
	if err != nil {
		return nil, err
	}
	out, err := vsrGit(vsrSuite.repo, "diff", "--name-only", strings.TrimSpace(mb), s.fec)
	if err != nil {
		return nil, err
	}
	s.diff = append([]string{}, strings.Fields(out)...)
	return s.diff, nil
}

// p33Eligible is P-33 (2) (i) to (iii): only the test gate failed, wsl.sh's
// rehearsal exited 0, and every failed package directly holds no path of E's
// diff (its .go files and its testdata/).
func (s *vsrState) p33Eligible(r *vsrLaneRun) ([]vsrFailure, error) {
	out := r.gate.output()
	if len(out) == 0 || out[len(out)-1] != "harness-gate: FAILED at gate test" {
		return nil, fmt.Errorf("%s does not end \"harness-gate: FAILED at gate test\"", r.gate.name)
	}
	if r.rehearse != nil && r.rehearse.exit != 0 {
		return nil, fmt.Errorf("%s exited %d", r.rehearse.name, r.rehearse.exit)
	}
	fs, err := r.testFailures()
	if err != nil {
		return nil, err
	}
	diff, err := s.diffPaths()
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		for _, p := range diff {
			if path.Dir(p) == f.dir || strings.HasPrefix(p, f.dir+"/testdata/") {
				return nil, fmt.Errorf("%s: the failed package %s holds %s of E's diff", r.gate.name, f.dir, p)
			}
		}
	}
	return fs, nil
}

// modDir is the module directory holding a repository directory, from the
// go.mod files of E's tree outside testdata/.
func (s *vsrState) modDir(dir string) (string, error) {
	if s.mods == nil {
		ls, err := vsrGit(vsrSuite.repo, "ls-tree", "-r", "--name-only", s.fec)
		if err != nil {
			return "", err
		}
		s.mods = []string{}
		for _, p := range strings.Fields(ls) {
			if path.Base(p) == "go.mod" && !strings.Contains("/"+p, "/testdata/") {
				s.mods = append(s.mods, path.Dir(p))
			}
		}
	}
	best := ""
	for _, m := range s.mods {
		if (dir == m || strings.HasPrefix(dir, m+"/")) && len(m) > len(best) {
			best = m
		}
	}
	if best == "" {
		return "", fmt.Errorf("no module of E %s holds %s", s.fec[:12], dir)
	}
	return best, nil
}

var (
	vsrP45Head  = regexp.MustCompile(`^(#+) .*Accepted failures \(P-45`)
	vsrAloneCmd = regexp.MustCompile(`^(?:== |\$ )?GOWORK=off go -C (\S+) test -tags= -race -count=3 (-v )?-run '\^([A-Za-z0-9_]+)\$' (\.(?:/\S*)?)$`)
	vsrExitLine = regexp.MustCompile(`^== exit (\d+)`)
)

// p45Block is the PR description's "Accepted failures (P-45)" block (P-45
// (4)): its heading up to the next heading of the same or a higher level
// outside a fenced block.
func (s *vsrState) p45Block() []string {
	lines := strings.Split(strings.ReplaceAll(s.body, "\r\n", "\n"), "\n")
	for i, l := range lines {
		m := vsrP45Head.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		fence := false
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(strings.TrimSpace(lines[j]), "```") {
				fence = !fence
				continue
			}
			t := strings.TrimLeft(lines[j], "#")
			if h := len(lines[j]) - len(t); !fence && h > 0 && h <= len(m[1]) && strings.HasPrefix(t, " ") {
				return lines[i:j]
			}
		}
		return lines[i:]
	}
	return nil
}

// vsrAloneRun is one P-45 (2) (d) command shown in the block and the output
// shown after it, on the lane host of the last "where" line before it.
type vsrAloneRun struct {
	lane, mod, rel, test string
	verbose              bool
	out                  []string
}

// aloneRuns reads the block's runs alone. A "where" line names a worktree at
// E's full hash and the lane host ("Windows" or "WSL"); a command's output
// ends at the next command, "where" line or fence.
func (s *vsrState) aloneRuns(block []string) []*vsrAloneRun {
	var out []*vsrAloneRun
	var cur *vsrAloneRun
	lane := ""
	for _, raw := range block {
		l := strings.TrimSpace(raw)
		if strings.Contains(l, "worktree") && strings.Contains(l, s.fec) && strings.Contains(l, "lane host") {
			switch {
			case strings.Contains(l, "WSL"):
				lane = "wsl"
			case strings.Contains(l, "Windows"):
				lane = "win"
			default:
				lane = ""
			}
			cur = nil
			continue
		}
		if m := vsrAloneCmd.FindStringSubmatch(l); m != nil {
			rel := strings.TrimPrefix(strings.TrimPrefix(m[4], "."), "/")
			cur = &vsrAloneRun{lane: lane, mod: m[1], verbose: m[2] != "", test: m[3], rel: rel}
			out = append(out, cur)
			continue
		}
		if strings.HasPrefix(l, "```") {
			cur = nil
			continue
		}
		if cur != nil {
			cur.out = append(cur.out, l)
		}
	}
	return out
}

// passed3 is the output of three passing runs: the package's ok line, no
// failure, panic or non-zero exit and, with -v, three PASS lines of the test.
func (a *vsrAloneRun) passed3() error {
	pkg := "github.com/smartpcr/agent-plugin/" + path.Join(a.mod, a.rel)
	ok, passes := false, 0
	for _, l := range a.out {
		f := strings.Fields(l)
		switch {
		case len(f) >= 2 && f[0] == "ok" && f[1] == pkg:
			ok = true
		case strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "--- FAIL") || strings.HasPrefix(l, "panic:"):
			return fmt.Errorf("its output holds %q", l)
		case strings.HasPrefix(l, "--- PASS: "+a.test+" "):
			passes++
		}
		if m := vsrExitLine.FindStringSubmatch(l); m != nil && m[1] != "0" {
			return fmt.Errorf("its output holds %q", l)
		}
	}
	if !ok {
		return fmt.Errorf("its output holds no \"ok  %s\" line", pkg)
	}
	if a.verbose && passes != 3 {
		return fmt.Errorf("its -v output lists %d \"--- PASS: %s\" lines, not 3", passes, a.test)
	}
	return nil
}

// p45Accepted is P-45 (2) (a) to (e) for a failed complete run of E, with the
// block naming it under P-45, and the PR description's "Accepted failures
// (P-45)" block (P-45 (4)) naming the record and each failed package result,
// and showing, for each failed test, the command of (d) passing three of three
// in a worktree of E on the run's lane host.
func (s *vsrState) p45Accepted(r *vsrLaneRun) error {
	out := r.gate.output()
	if !strings.Contains(r.gate.command, " --keep-going ") {
		return fmt.Errorf("%s ran without --keep-going (P-45 (5))", r.gate.name)
	}
	if len(out) < 2 || out[len(out)-2] != "harness-gate: --keep-going: ran 14 of 14 gates, failed 1: test" {
		return fmt.Errorf("%s does not show the test gate as the only failed gate of 14 (P-45 (2) (a))", r.gate.name)
	}
	fs, err := s.p33Eligible(r)
	if err != nil {
		return err
	}
	if !s.blockLine(r.gate.name, "P-45") {
		return fmt.Errorf("the block names no P-45 acceptance of %s", r.gate.name)
	}
	p45 := s.p45Block()
	if !slices.ContainsFunc(p45, func(l string) bool { return strings.Contains(l, r.gate.name) }) {
		return fmt.Errorf("the PR description has no \"Accepted failures (P-45)\" block naming %s (P-45 (4))", r.gate.name)
	}
	alone := s.aloneRuns(p45)
	for _, f := range fs {
		pkg := "github.com/smartpcr/agent-plugin/" + f.dir
		if !slices.ContainsFunc(p45, func(l string) bool {
			return strings.Contains(l, "FAIL") && slices.Contains(strings.Fields(strings.ReplaceAll(l, "`", " ")), pkg)
		}) {
			return fmt.Errorf("the \"Accepted failures (P-45)\" block shows no package result line FAIL %s of %s (P-45 (4))", pkg, r.gate.name)
		}
		mod, err := s.modDir(f.dir)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(f.dir, mod), "/")
		for _, t := range f.tests {
			proved := 0
			for _, a := range alone {
				if a.mod != mod || a.rel != rel || a.test != t || a.lane != r.lane {
					continue
				}
				if err := a.passed3(); err != nil {
					return fmt.Errorf("the run alone of %s in %s on the %s lane host does not pass three of three: %v (P-45 (2) (d))", t, f.dir, r.lane, err)
				}
				proved++
			}
			if proved == 0 {
				return fmt.Errorf("the \"Accepted failures (P-45)\" block shows no passing GOWORK=off go -C %s test -tags= -race -count=3 -run '^%s$' ./%s in a worktree of E %s on the %s lane host (P-45 (2) (d))", mod, t, rel, s.fec[:12], r.lane)
			}
			n := 0
			for _, lane := range []string{"win", "wsl"} {
				for _, o := range s.runs[lane] {
					if o.interrupted() != "" {
						continue
					}
					ofs, _ := o.testFailures()
					if slices.ContainsFunc(ofs, func(x vsrFailure) bool { return slices.Contains(x.tests, t) }) {
						n++
					}
				}
			}
			if n >= 3 {
				return fmt.Errorf("%s failed in %d complete runs of E (P-45 (2) (e))", t, n)
			}
		}
	}
	return nil
}

// blockLine is a line of the block naming both texts.
func (s *vsrState) blockLine(a, b string) bool {
	return slices.ContainsFunc(strings.Split(s.block, "\n"), func(l string) bool {
		return strings.Contains(l, a) && strings.Contains(l, b)
	})
}

// afterAndRuns reads the commits after E on the proof PR's first-parent chain
// and every lane run of E the PR head holds, in runs/ and runs/interrupted/.
func (s *vsrState) afterAndRuns() error {
	fp, err := vsrGit(vsrSuite.repo, "rev-list", "--first-parent", s.proofHead)
	if err != nil {
		return err
	}
	chain := strings.Fields(fp)
	i := slices.Index(chain, s.fec)
	if i < 0 {
		return fmt.Errorf("E %s is not on PR #%d's first-parent chain", s.fec[:12], s.proof)
	}
	s.after = chain[:i]
	ls, err := vsrGit(vsrSuite.repo, "ls-tree", "-r", "--name-only", s.proofHead, "--", vsrRuns+"/")
	if err != nil {
		return err
	}
	byKey := map[string]*vsrLaneRun{}
	for _, p := range strings.Fields(ls) {
		if d := path.Dir(p); d != vsrRuns && d != vsrRuns+"/interrupted" {
			continue
		}
		var lane, sha7, stamp string
		rehearse := false
		if m := vsrGate.FindStringSubmatch(path.Base(p)); m != nil {
			lane, sha7, stamp = m[1], m[2], m[3]
		} else if m := vsrRehearse.FindStringSubmatch(path.Base(p)); m != nil {
			lane, sha7, stamp, rehearse = "wsl", m[1], m[2], true
		} else {
			continue
		}
		if sha7 != s.fec[:7] {
			continue
		}
		b, err := vsrGitBytes(vsrSuite.repo, "show", s.proofHead+":"+p)
		if err != nil {
			return err
		}
		k := lane + "-" + stamp
		r := byKey[k]
		if r == nil {
			r = &vsrLaneRun{lane: lane, stamp: stamp}
			byKey[k] = r
		}
		if rehearse {
			r.rehearse = vsrParseRec(path.Base(p), b)
		} else {
			r.gate = vsrParseRec(path.Base(p), b)
		}
	}
	s.runs = map[string][]*vsrLaneRun{}
	for _, r := range byKey {
		s.runs[r.lane] = append(s.runs[r.lane], r)
	}
	for lane, rs := range s.runs {
		slices.SortFunc(rs, func(a, b *vsrLaneRun) int { return strings.Compare(a.started(), b.started()) })
		s.runs[lane] = rs
	}
	fmt.Printf("    | %d commits after E; runs of E: win %d, wsl %d\n", len(s.after), len(s.runs["win"]), len(s.runs["wsl"]))
	return nil
}

// lanesProven judges each lane's runs of E (P-1, P-33, P-45 (3)). Every
// interrupted run is named as interrupted in the PR description. Every
// complete run names E's full hash with a clean tree, whatever acceptance
// follows. The latest complete run passes, or meets P-45 (2) (a) to (e); each
// earlier failed one is eligible under P-33 (2) or (3) or meets P-45 (2), as
// the block names, with at most two counted under P-33 (2).
func (s *vsrState) lanesProven() error {
	for _, lane := range []string{"win", "wsl"} {
		if err := s.lanesProvenLane(lane); err != nil {
			return err
		}
	}
	return nil
}

func (s *vsrState) lanesProvenLane(lane string) error {
	var complete []*vsrLaneRun
	for _, r := range s.runs[lane] {
		if why := r.interrupted(); why != "" {
			if !slices.ContainsFunc(strings.Split(s.body, "\n"), func(l string) bool {
				return strings.Contains(l, r.label()) && strings.Contains(l, "interrupted")
			}) {
				return fmt.Errorf("the run %s is interrupted (%s), and the PR description does not name it as interrupted (P-33 (1))", r.label(), why)
			}
			fmt.Printf("    | %s: interrupted (%s), named in the PR description\n", r.label(), why)
			continue
		}
		if err := r.identity(s.fec); err != nil {
			return err
		}
		complete = append(complete, r)
	}
	if len(complete) == 0 {
		return fmt.Errorf("PR #%d's head %s holds no complete %s run of E %s", s.proof, s.proofHead[:12], lane, s.fec[:12])
	}
	latest := complete[len(complete)-1]
	if err := latest.passed(); err == nil {
		fmt.Printf("    | %s: latest complete run, commit %s, exit 0, tree %s\n", latest.label(), latest.gate.commit[:12], latest.gate.tree)
	} else if aerr := s.p45Accepted(latest); aerr != nil {
		return fmt.Errorf("the latest complete %s run of E: %v; not accepted under P-45: %v", lane, err, aerr)
	} else {
		fmt.Printf("    | %s: latest complete run, %v; accepted under P-45 (2) (a) to (e)\n", latest.label(), err)
	}
	under2 := 0
	for _, r := range complete[:len(complete)-1] {
		if r.passed() == nil {
			continue
		}
		// The block names P-33 or P-45 for the run; each alternative is
		// judged before the run is refused.
		_, perr := s.p33Eligible(r)
		if perr == nil {
			switch {
			case s.blockLine(r.label(), "P-33 (3)"):
				continue
			case s.blockLine(r.label(), "P-33"):
				under2++
				continue
			default:
				perr = fmt.Errorf("the block names no P-33 case for it")
			}
		}
		if aerr := s.p45Accepted(r); aerr != nil {
			return fmt.Errorf("the earlier failed run %s is neither eligible under P-33 (2) or (3) (%v) nor accepted under P-45 (%v)", r.label(), perr, aerr)
		}
		fmt.Printf("    | %s: earlier failed run, accepted under P-45 (2) (a) to (e)\n", r.label())
	}
	if under2 > 2 {
		return fmt.Errorf("%d earlier %s runs of E are counted under P-33 (2), at most 2", under2, lane)
	}
	return nil
}

func (s *vsrState) blockNames(pr int, squash, head string) error {
	sc, err := s.vsrStageS()
	if err != nil {
		return err
	}
	if sc == "" {
		return fmt.Errorf("Stage 3.12's squash S (%q) is not on origin/main %s", vsrS, s.main[:12])
	}
	s.sCommit = sc
	for _, want := range []struct{ what, text string }{
		{"the PR", fmt.Sprintf("#%d", pr)},
		{"Stage 2.4's squash", squash},
		{"its PR head", head},
		{"S", sc[:7]},
		{"E", s.fec[:7]},
	} {
		if !strings.Contains(s.block, want.text) {
			return fmt.Errorf("the block does not name %s %s:\n%s", want.what, want.text, s.block)
		}
	}
	return nil
}

func (s *vsrState) ancestry(cmds ...string) error {
	name := map[string]string{"S": s.sCommit, "E": s.fec}
	for _, cmd := range cmds {
		f := strings.Fields(cmd)
		if len(f) != 5 {
			return fmt.Errorf("the step names %q", cmd)
		}
		var revs []string
		for _, a := range f[3:] {
			r := name[a]
			if r == "" {
				var err error
				if r, err = vsrRev(a + "^{commit}"); err != nil || r == "" {
					return fmt.Errorf("%s resolves to no commit: %v", a, err)
				}
			}
			revs = append(revs, r)
		}
		_, code, err := vsrGitExit(vsrSuite.repo, "merge-base", "--is-ancestor", revs[0], revs[1])
		if err != nil {
			return err
		}
		fmt.Printf("    | %s: exit %d\n", cmd, code)
		if code != 0 {
			return fmt.Errorf("%s (%s, %s) exited %d", cmd, revs[0][:12], revs[1][:12], code)
		}
	}
	return nil
}

// afterChecked is P-72 (3): every commit after E is a clean Forge merge of
// main (P-57) or a refusal or record commit of E (P-71 (5)).
func (s *vsrState) afterChecked() error {
	for _, c := range s.after {
		if len(vsrParents(c)) == 2 {
			if err := s.cleanForgeMerge(c); err != nil {
				return fmt.Errorf("after E: %w", err)
			}
			continue
		}
		if err := s.recordOf(c); err != nil {
			return fmt.Errorf("after E: %w", err)
		}
	}
	return nil
}

// recordOf is P-71 (5): one parent, and only added files under runs/ or
// runs/interrupted/, or R100 moves from runs/ to runs/interrupted/, each name
// carrying "-<E's sha7>-".
func (s *vsrState) recordOf(c string) error {
	if n := len(vsrParents(c)); n != 1 {
		return fmt.Errorf("%s has %d parents", c[:12], n)
	}
	out, err := vsrGit(vsrSuite.repo, "diff", "--name-status", "-M", c+"~1", c)
	if err != nil {
		return err
	}
	tag := "-" + s.fec[:7] + "-"
	in := func(p string, dirs ...string) bool {
		return slices.Contains(dirs, path.Dir(p)) && strings.Contains(path.Base(p), tag)
	}
	interrupted := vsrRuns + "/interrupted"
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if lines[0] == "" {
		return fmt.Errorf("%s changes nothing", c[:12])
	}
	for _, l := range lines {
		f := strings.Split(l, "\t")
		switch {
		case len(f) == 2 && f[0] == "A" && in(f[1], vsrRuns, interrupted):
		case len(f) == 3 && f[0] == "R100" && in(f[1], vsrRuns) && in(f[2], interrupted):
		default:
			return fmt.Errorf("%s is neither a clean Forge merge of main nor a refusal or record commit of E: %q", c[:12], l)
		}
	}
	return nil
}

// cleanForgeMerge is P-57: two parents, Forge's merger as author, parent 2 on
// origin/main, and git merge-tree of its parents prints its own tree.
func (s *vsrState) cleanForgeMerge(c string) error {
	ps := vsrParents(c)
	if len(ps) != 2 {
		return fmt.Errorf("%s has %d parents, not a merge of main", c[:12], len(ps))
	}
	if a := vsrAuthor(c); a != vsrMerger {
		return fmt.Errorf("%s is authored by %s, not Forge's merger", c[:12], a)
	}
	if !vsrAncestor(ps[1], s.main) {
		return fmt.Errorf("%s's parent 2 %s is not on origin/main", c[:12], ps[1][:12])
	}
	out, code, err := vsrGitExit(vsrSuite.repo, "merge-tree", "--write-tree", ps[0], ps[1])
	if err != nil {
		return err
	}
	tree, err := vsrRev(c + "^{tree}")
	if err != nil {
		return err
	}
	if first, _, _ := strings.Cut(strings.TrimSpace(out), "\n"); code != 0 || first != tree {
		return fmt.Errorf("%s is not a clean merge: merge-tree exited %d with %q, its tree is %s", c[:12], code, first, tree[:12])
	}
	return nil
}

// git helpers.

func vsrGitExit(dir string, args ...string) (string, int, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return stdout.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), 0, nil
}

func vsrGitBytes(dir string, args ...string) ([]byte, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func vsrGit(dir string, args ...string) (string, error) {
	b, err := vsrGitBytes(dir, args...)
	return string(b), err
}

func vsrRev(rev string) (string, error) {
	out, err := vsrGit(vsrSuite.repo, "rev-parse", "--verify", "--quiet", rev)
	return strings.TrimSpace(out), err
}

func vsrParents(c string) []string {
	out, err := vsrGit(vsrSuite.repo, "rev-list", "--no-walk", "--parents", c)
	if err != nil {
		return nil
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return nil
	}
	return f[1:]
}

func vsrAuthor(c string) string {
	out, _ := vsrGit(vsrSuite.repo, "log", "-1", "--format=%ae", c)
	return strings.TrimSpace(out)
}

func vsrAncestor(a, b string) bool {
	_, code, err := vsrGitExit(vsrSuite.repo, "merge-base", "--is-ancestor", a, b)
	return err == nil && code == 0
}

func vsrShort(cs []string) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c[:12]
	}
	return out
}

func vsrTail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// Step trace.

// vsrKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var vsrKW map[string][]string

func vsrKeywords() (map[string][]string, error) {
	f, err := os.Open(vsrFeature)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string][]string{}
	cur := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, sc.Err()
}

type vsrTraced struct {
	id, text string
	done     bool
}

// vsrTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type vsrTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []vsrTraced
	start   time.Time
	failed  bool
}

func (tr *vsrTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = vsrTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(vsrKW[tr.name]) {
			kw = vsrKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, vsrTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := vsrKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client(ctx *godog.ScenarioContext) {
	s := &vsrState{}
	(&vsrTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = vsrState{}
		return c, s.init()
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	// Vendor search.
	ctx.Step(`^the fake vendor search on loopback, stamping each request it receives from the shared sequence$`, s.fakeSourced)
	ctx.Step(`^the fake vendor search on loopback, answering every query without sources$`, s.fakeUnsourced)
	ctx.Step(`^the vendor API key is stored in a temporary secret store$`, s.keyStored)
	ctx.Step(`^web\.vendor\.search over the fake is the web service's search provider$`, s.providerRegistered)
	ctx.Step(`^a fresh in-memory session whose log stamps each append from the shared sequence$`, s.sessionOpen)
	ctx.Step(`^the model calls web_search with the query "([^"]*)"$`, s.searchOnce)
	ctx.Step(`^the model calls web_search (\d+) times, with the queries "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.searchThrice)
	ctx.Step(`^the session log holds one "([^"]*)" event for the query "([^"]*)" with the credential kind "([^"]*)"$`, s.logHolds)
	ctx.Step(`^the fake recorded one HTTP request for the query "([^"]*)"$`, s.fakeRecorded)
	ctx.Step(`^the "([^"]*)" event was appended before the fake recorded the HTTP request$`, s.loggedBeforeSent)
	ctx.Step(`^the "([^"]*)" event carries no API key$`, s.noKey)
	ctx.Step(`^the web_search result lists the fake's sources$`, s.listsSources)
	ctx.Step(`^each of the (\d+) results carries "([^"]*)" with its answer's text and no source$`, s.eachUnsourced)
	ctx.Step(`^results 1 and 2 carry no warning$`, s.noWarningEarly)
	ctx.Step(`^result 3 carries the unsourced-run warning$`, s.thirdWarned)
	ctx.Step(`^the provider raised the warning on its status once$`, s.statusOnce)
	ctx.Step(`^the session log holds (\d+) "([^"]*)" events$`, s.logHoldsN)

	// Range render.
	ctx.Step(`^the fake soffice, recording each start$`, s.sofficeRecording)
	ctx.Step(`^a workbook "([^"]*)" with the sheets "([^"]*)" and "([^"]*)" in the workspace$`, s.workbookIn)
	ctx.Step(`^office_render over office\.service on the fake soffice, for a model with image input$`, s.officeRendering)
	ctx.Step(`^the workbook's sha256 is noted$`, s.noteSha)
	ctx.Step(`^office_render renders the range "([^"]*)" of "([^"]*)"$`, s.renderRange)
	ctx.Step(`^office_render renders the range "([^"]*)" of "([^"]*)", saving the image to "([^"]*)"$`, s.renderSaved)
	ctx.Step(`^it fails with "([^"]*)"$`, s.failsWith)
	ctx.Step(`^the fake soffice recorded (\d+) starts$`, s.startsN)
	ctx.Step(`^the fake soffice recorded at least (\d+) start$`, s.startsAtLeast)
	ctx.Step(`^the result is one image of the range "([^"]*)"$`, s.oneImage)
	ctx.Step(`^the saved image is the fake soffice's fixed range PNG$`, s.savedFixed)
	ctx.Step(`^the workbook's sha256 is unchanged$`, s.shaUnchanged)

	// TypeScript client.
	ctx.Step(`^the protocol schema at HEAD$`, s.schemaAtHead)
	ctx.Step(`^the tsgen command built from internal/wire/tsgen/cmd/tsgen$`, s.tsgenBuilt)
	ctx.Step(`^tsgen runs on a temporary root holding only that schema$`, s.tsgenRuns)
	ctx.Step(`^it writes "([^"]*)" and "([^"]*)" into the root's client directory$`, s.writesFiles)
	ctx.Step(`^every file it writes equals its copy in src/harness/clients/typescript/ byte for byte$`, s.equalsWorktree)
	ctx.Step(`^every file it writes equals its copy committed at HEAD byte for byte$`, s.equalsHead)
	ctx.Step(`^src/harness/clients/typescript/ holds only the generated files and the hand-written "([^"]*)"$`, s.onlyGenerated)

	// Integrated head and lane records.
	ctx.Step(`^git is on PATH and this clone has full history$`, s.gitPreflight)
	ctx.Step(`^origin/main is fetched fresh with "([^"]*)"$`, s.mainFetched)
	ctx.Step(`^Stage 2\.4's squash commit "([0-9a-f]+)" of PR #(\d+) has the tree of its PR head "([0-9a-f]+)"$`, s.squashTree)
	ctx.Step(`^that PR head is Forge's two-parent merge of origin/main holding the stated resolution$`, s.headIntegrates)
	ctx.Step(`^Stage 2\.7's merged PR "([^"]*)" is fetched from origin$`, s.proofFetched)
	ctx.Step(`^its final evidence commit E, named by its lane records, holds "([0-9a-f]+)"$`, s.evidence)
	ctx.Step(`^E is checked out in a temporary worktree$`, s.fecWorktree)
	ctx.Step(`^"(GOWORK=off go -C tools/harness-trace test \./\.\.\.)" runs on E$`, s.goRun)
	ctx.Step(`^"(GOWORK=off go -C src/harness test -count=1 \./internal/session/store/allevents)" runs on E$`, s.goRun)
	ctx.Step(`^both commands pass$`, s.bothPass)
	ctx.Step(`^E's limitPlanned holds none of the marks "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.plannedClear)
	ctx.Step(`^E's persisted\.notes holds main's two "([^"]*)" lines and the stage's "([^"]*)" line$`, s.notesHold)
	ctx.Step(`^its "([^"]*)" block is read with gh pr view$`, s.blockRead)
	ctx.Step(`^the commits after E and each lane's latest complete run of E are read$`, s.afterAndRuns)
	ctx.Step(`^the block names #(\d+), "([0-9a-f]+)", "([0-9a-f]+)", S and E$`, s.blockNames)
	ctx.Step(`^"(git merge-base --is-ancestor \S+ \S+)" and "(git merge-base --is-ancestor \S+ \S+)" exit 0$`, func(a, b string) error { return s.ancestry(a, b) })
	ctx.Step(`^every commit after E on that PR's first-parent chain is a clean Forge merge of main or a refusal or record commit of E$`, s.afterChecked)
	ctx.Step(`^each lane's latest complete run of E names E's full hash on its commit line, with every gate exit 0 and a clean tree, or is accepted under P-33 or P-45 as the block names$`, s.lanesProven)
}

func TestE2E_later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client(t *testing.T) {
	vsrSuite.t = t
	vsrSuite.soffice = fakesoffice.Build(t)
	vsrSuite.tsgen = launcher.Build(t, ".", "github.com/smartpcr/agent-plugin/src/harness/internal/wire/tsgen/cmd/tsgen")
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: git): the repository root: %v", err)
	}
	vsrSuite.repo = filepath.FromSlash(strings.TrimSpace(string(top)))
	if vsrKW, err = vsrKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	tags := vsrTags(os.Getenv(vsrLaneProofEnv))
	if tags != "" {
		fmt.Printf("Held (P-72): the %s scenarios await Stage 2.7 and do not run; set %s=1 to run them. Stage 2.4 stays open until they pass.\n", vsrLaneProofTag, vsrLaneProofEnv)
	}
	suite := godog.TestSuite{
		Name:                "later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client",
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{vsrFeature},
			Tags:     tags,
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the vendor search, range image and TypeScript client scenarios failed")
	}
}

// vsrTags is the godog tag filter for the value of vsrLaneProofEnv: only "1"
// runs the lane-proof scenarios.
func vsrTags(env string) string {
	if env == "1" {
		return ""
	}
	return "~" + vsrLaneProofTag
}

// vsrScenarioTags maps each scenario of the feature to the tags on the lines
// just above it, skipping comments and blank lines.
func vsrScenarioTags() (map[string][]string, error) {
	b, err := os.ReadFile(vsrFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	var pending []string
	for _, l := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(l)
		switch {
		case t == "" || strings.HasPrefix(t, "#"):
		case strings.HasPrefix(t, "@"):
			pending = append(pending, strings.Fields(t)...)
		case strings.HasPrefix(t, "Scenario: "):
			m[strings.TrimSpace(strings.TrimPrefix(t, "Scenario: "))] = pending
			pending = nil
		default:
			pending = nil
		}
	}
	return m, nil
}

// Only the two scenarios that read Stage 2.7 are held back by default: the
// other four always run, and the held two run only with vsrLaneProofEnv=1.
func TestVsrDefaultRunHoldsOnlyTheStage27Scenarios(t *testing.T) {
	held := []string{
		"Integrated head keeps planned marks and notes consistent",
		"Lane records stand on the integrated head",
	}
	tags, err := vsrScenarioTags()
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 6 {
		t.Fatalf("the feature has %d scenarios, want 6", len(tags))
	}
	for name, ts := range tags {
		if got, want := slices.Contains(ts, vsrLaneProofTag), slices.Contains(held, name); got != want {
			t.Errorf("scenario %q carries %s = %v, want %v", name, vsrLaneProofTag, got, want)
		}
	}
	if got := vsrTags(""); got != "~"+vsrLaneProofTag {
		t.Errorf("default tag filter = %q, want ~%s", got, vsrLaneProofTag)
	}
	if got := vsrTags("1"); got != "" {
		t.Errorf("tag filter with %s=1 = %q, want none", vsrLaneProofEnv, got)
	}
}
