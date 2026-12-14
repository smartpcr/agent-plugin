//go:build e2e

package e2e

// Stage 2.4 (DH-S-49 slice) of harness:DSH-M5: web.vendor.search logs its
// auxiliary request before it is sent and labels and warns on unsourced
// answers (DH-D-CONNECT-11, C170), office_render renders a worksheet range as
// one image after checking it before soffice starts (DH-D-MEDIA-7, C171), the
// TypeScript client is generated from the protocol schema and checked in
// (DH-D-SDK-11, C172), and the stage's integrated head and lane records hold
// P-38 and P-57. Every service is started by the test: the vendor search is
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
	// vsrImpl is the subject of the stage's squash merge on main.
	vsrImpl = `^\[impl\] Vendor Search Range Image and TypeScript Client \(#(\d+)\)$`
	vsrRuns = "docs/stories/harness-DSH-M1/evidence/runs"
	// vsrMerger is Forge's merger identity (P-57).
	vsrMerger  = "forge-merger@local"
	vsrLimits  = "tools/harness-trace/limits.go"
	vsrNotes   = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	vsrSession = "s-vsr-e2e"
	// vsrRequest is deepseeksearch.RequestType's name.
	vsrRequest = "search/request"
)

// vsrMarks are the planned marks the integrated head must not hold (Stage 2.4,
// P-38 (1)): main removed the last three, 49.12 removes the first.
var vsrMarks = []string{"web.web-search-deepseek.", "lsp.", "browser-use.", "computer-use."}

// vsrRecord names the lane records a lane-records commit adds (P-44 (7)).
var vsrRecord = []*regexp.Regexp{
	regexp.MustCompile(`^(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z(-rehearse)?\.txt$`),
	regexp.MustCompile(`^lanerun-(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z(-inner)?\.txt$`),
	regexp.MustCompile(`^class-(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z-a\d+\.txt$`),
	regexp.MustCompile(`^diag-(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z-`),
}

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

	// git
	pr       int
	squash   string
	base     string
	head     string
	main     string
	fec      string
	fecWhy   string
	merge    string
	wt       string
	trace    vsrRun
	events   vsrRun
	records  string
	recNames []string
	recFEC   string
	after    []string
	mtOut    string
	mtSquash string
	mtExit   int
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

func (s *vsrState) prFetched() error {
	subjects, err := vsrGit(vsrSuite.repo, "log", "--format=%H %s", "HEAD")
	if err != nil {
		return err
	}
	re := regexp.MustCompile(vsrImpl)
	for _, l := range strings.Split(subjects, "\n") {
		sha, subj, _ := strings.Cut(strings.TrimSpace(l), " ")
		if m := re.FindStringSubmatch(subj); m != nil {
			s.pr, _ = strconv.Atoi(m[1])
			s.squash = sha
			break
		}
	}
	if s.pr == 0 {
		return fmt.Errorf("no commit of HEAD's history is %q: the stage's PR is not on this branch", vsrImpl)
	}
	if s.base, err = vsrRev(s.squash + "^1"); err != nil {
		return err
	}
	if _, err := vsrGit(vsrSuite.repo, "fetch", "--no-tags", "--quiet", "origin", fmt.Sprintf("refs/pull/%d/head", s.pr)); err != nil {
		return err
	}
	if s.head, err = vsrRev("FETCH_HEAD"); err != nil {
		return err
	}
	fmt.Printf("    | PR #%d head %s (squashed to %s)\n", s.pr, s.head[:12], s.squash[:12])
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

// chain is the PR's first-parent history from rev, newest first, down to the
// main commit the stage was squashed onto.
func (s *vsrState) chain(rev string) ([]string, error) {
	out, err := vsrGit(vsrSuite.repo, "rev-list", "--first-parent", rev, "^"+s.base)
	return strings.Fields(out), err
}

// recordsCommit is the latest commit of the PR's first-parent history that adds
// a lane record itself (one parent), and the records it adds; "" when none.
func (s *vsrState) recordsCommit() error {
	commits, err := s.chain(s.head)
	if err != nil {
		return err
	}
	for _, c := range commits {
		if len(vsrParents(c)) != 1 {
			continue
		}
		out, err := vsrGit(vsrSuite.repo, "diff-tree", "--no-commit-id", "--name-status", "-r", c)
		if err != nil {
			return err
		}
		var recs []string
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			st, p, _ := strings.Cut(l, "\t")
			if st == "A" && vsrIsRecord(p) {
				recs = append(recs, p)
			}
		}
		if len(recs) > 0 {
			s.records, s.recNames = c, recs
			return nil
		}
	}
	return nil
}

func vsrIsRecord(p string) bool {
	if path.Dir(p) != vsrRuns {
		return false
	}
	return slices.ContainsFunc(vsrRecord, func(re *regexp.Regexp) bool { return re.MatchString(path.Base(p)) })
}

// recordedCommit is the commit the records name ("commit: <sha>").
func (s *vsrState) recordedCommit() (string, error) {
	re := regexp.MustCompile(`(?m)^commit: ([0-9a-f]{40})\r?$`)
	seen := map[string]bool{}
	for _, p := range s.recNames {
		b, err := vsrGitBytes(vsrSuite.repo, "show", s.records+":"+p)
		if err != nil {
			return "", err
		}
		if m := re.FindSubmatch(b); m != nil {
			seen[string(m[1])] = true
		}
	}
	if len(seen) != 1 {
		return "", fmt.Errorf("the records of %s name %d commits, want one: %v", s.records[:12], len(seen), seen)
	}
	for c := range seen {
		return c, nil
	}
	return "", nil
}

// finalEvidence is the commit the latest lane records name or, while the PR
// holds none, its head: the head that holds the merge and its fix (P-38 (4)).
func (s *vsrState) finalEvidence() error {
	if err := s.recordsCommit(); err != nil {
		return err
	}
	if s.records != "" {
		c, err := s.recordedCommit()
		if err != nil {
			return err
		}
		s.fec, s.fecWhy = c, "named by the lane records of "+s.records[:12]
	} else {
		s.fec, s.fecWhy = s.head, "the PR head: it holds no lane-records commit"
	}
	fmt.Printf("    | final evidence commit %s (%s)\n", s.fec[:12], s.fecWhy)
	return nil
}

func (s *vsrState) fecWorktree() error {
	if err := s.finalEvidence(); err != nil {
		return err
	}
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

// integration is the latest two-parent merge of origin/main in rev's
// first-parent history that holds the stated resolution; byForge requires
// Forge's merger as its author (P-38 (3)).
func (s *vsrState) integration(rev string, byForge bool) (string, error) {
	commits, err := s.chain(rev)
	if err != nil {
		return "", err
	}
	var tried []string
	for _, c := range commits {
		ps := vsrParents(c)
		if len(ps) != 2 || !vsrAncestor(ps[1], s.main) {
			continue
		}
		if byForge && vsrAuthor(c) != vsrMerger {
			tried = append(tried, c[:12]+": author "+vsrAuthor(c))
			continue
		}
		if err := s.resolution(c, c); err != nil {
			tried = append(tried, c[:12]+": "+err.Error())
			continue
		}
		return c, nil
	}
	return "", fmt.Errorf("%s descends from no two-parent merge of origin/main holding the stated resolution; merges tried: %q", rev[:12], tried)
}

func (s *vsrState) holdsMerge() error {
	m, err := s.integration(s.fec, false)
	if err != nil {
		return err
	}
	s.merge = m
	fmt.Printf("    | integration merge %s by %s, parents %v\n", m[:12], vsrAuthor(m), vsrShort(vsrParents(m)))
	return nil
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
	// The repository's go.work lists only src/go, src/sdk and src/harness, so
	// tools/harness-trace runs on its own go.mod: GOWORK=off, as CI's
	// harness-trace job runs it (.github/workflows/ci.yml). Every command here
	// runs on its own go.mod; src/harness's runs that way already.
	if !slices.Contains(env, "GOWORK=off") {
		env = append(env, "GOWORK=off")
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
		{"go -C tools/harness-trace test ./...", s.trace, "github.com/smartpcr/agent-plugin/tools/harness-trace"},
		{"go -C src/harness test -count=1 ./internal/session/store/allevents", s.events, "github.com/smartpcr/agent-plugin/src/harness/internal/session/store/allevents"},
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
	return s.notesAt(s.fec, s.merge)
}

func (s *vsrState) afterRecordsChecked() error {
	if err := s.recordsCommit(); err != nil {
		return err
	}
	if s.records == "" {
		fmt.Printf("    | PR #%d (head %s) holds no lane-records commit\n", s.pr, s.head[:12])
		return nil
	}
	out, err := vsrGit(vsrSuite.repo, "rev-list", "--first-parent", s.head, "^"+s.records)
	if err != nil {
		return err
	}
	s.after = strings.Fields(out)
	fmt.Printf("    | lane-records commit %s adds %d records; %d commits after it\n", s.records[:12], len(s.recNames), len(s.after))
	return nil
}

func (s *vsrState) mergeTree(cmd string) error {
	if !strings.HasPrefix(cmd, "git merge-tree --write-tree --name-only origin/main ") {
		return fmt.Errorf("the step names %q", cmd)
	}
	out, code, err := vsrGitExit(vsrSuite.repo, "merge-tree", "--write-tree", "--name-only", s.main, s.head)
	if err != nil {
		return err
	}
	s.mtOut, s.mtExit = out, code
	fmt.Printf("    | merge-tree exit %d\n", code)
	if code == 0 {
		return nil
	}
	files := vsrConflicted(out)
	for _, f := range files {
		fmt.Printf("    | conflicted: %s\n", f)
	}
	// Diagnosis only: P-38 (6) lets Forge squash while the PR head merges
	// cleanly into main; this shows whether it did, and which later main
	// commits conflict with the head. The step after still asserts the
	// fresh origin/main.
	at, atCode, err := vsrGitExit(vsrSuite.repo, "merge-tree", "--write-tree", "--name-only", s.base, s.head)
	if err != nil {
		return err
	}
	tree, err := vsrRev(s.squash + "^{tree}")
	if err != nil {
		return err
	}
	atTree, _, _ := strings.Cut(strings.TrimSpace(at), "\n")
	s.mtSquash = fmt.Sprintf("at the squash (main %s) the merge exited %d, tree %s, the squash's tree %s", s.base[:12], atCode, atTree, tree)
	fmt.Printf("    | %s\n", s.mtSquash)
	if len(files) > 0 {
		later, err := vsrGit(vsrSuite.repo, append([]string{"log", "--format=%h %s", s.squash + ".." + s.main, "--"}, files...)...)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(strings.TrimSpace(later), "\n") {
			fmt.Printf("    | main after the squash: %s\n", l)
		}
	}
	return nil
}

// vsrConflicted is the file list of git merge-tree --name-only: the lines
// after the tree, up to the blank line before the messages.
func vsrConflicted(out string) []string {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	var files []string
	for _, l := range lines[1:] {
		if l == "" {
			break
		}
		files = append(files, l)
	}
	return files
}

// mainRecords counts the lane records on origin/main that name a commit of
// the PR's first-parent history by its sha7.
func (s *vsrState) mainRecords() (int, int, error) {
	commits, err := s.chain(s.head)
	if err != nil {
		return 0, 0, err
	}
	out, err := vsrGit(vsrSuite.repo, "ls-tree", "-r", "--name-only", s.main, "--", vsrRuns+"/")
	if err != nil {
		return 0, 0, err
	}
	n := 0
	for _, p := range strings.Fields(out) {
		if !vsrIsRecord(p) {
			continue
		}
		if slices.ContainsFunc(commits, func(c string) bool { return strings.Contains(path.Base(p), "-"+c[:7]+"-") }) {
			n++
		}
	}
	return n, len(commits), nil
}

func (s *vsrState) noRecords() error {
	n, commits, err := s.mainRecords()
	if err != nil {
		return err
	}
	return fmt.Errorf("PR #%d's head %s holds no lane-records commit, and origin/main %s holds %d lane records naming any of its %d commits: no lane run proves the final evidence commit, so the stage stays open until the stage commits both P-1 lanes' records (P-38 (4) to (6))", s.pr, s.head[:12], s.main[:12], n, commits)
}

func (s *vsrState) recordsOnly() error {
	if s.records == "" {
		return s.noRecords()
	}
	out, err := vsrGit(vsrSuite.repo, "diff-tree", "--no-commit-id", "--name-status", "-r", s.records)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		st, p, _ := strings.Cut(l, "\t")
		if st != "A" || !vsrIsRecord(p) {
			return fmt.Errorf("the records commit %s also changes %q", s.records[:12], l)
		}
	}
	return nil
}

func (s *vsrState) parentReachesFEC() error {
	if s.records == "" {
		return s.noRecords()
	}
	fec, err := s.recordedCommit()
	if err != nil {
		return err
	}
	s.fec = fec
	c := vsrParents(s.records)[0]
	for c != fec {
		if !vsrAncestor(fec, c) {
			return fmt.Errorf("the records commit's parent does not reach %s, the commit its records name", fec[:12])
		}
		if err := s.cleanForgeMerge(c); err != nil {
			return fmt.Errorf("between the records and %s: %w", fec[:12], err)
		}
		c = vsrParents(c)[0]
	}
	return nil
}

func (s *vsrState) fecIntegrated() error {
	if s.records == "" {
		return s.noRecords()
	}
	m, err := s.integration(s.fec, true)
	if err != nil {
		return err
	}
	s.merge = m
	return s.resolution(s.fec, m)
}

func (s *vsrState) afterClean() error {
	if s.records == "" {
		return s.noRecords()
	}
	for _, c := range s.after {
		if err := s.cleanForgeMerge(c); err != nil {
			return fmt.Errorf("after the records: %w", err)
		}
	}
	return nil
}

func (s *vsrState) noConflict() error {
	lines := strings.Split(strings.TrimSpace(s.mtOut), "\n")
	if s.mtExit != 0 || len(lines) != 1 {
		return fmt.Errorf("git merge-tree origin/main %s exited %d and lists %q (%s)", s.head[:12], s.mtExit, vsrConflicted(s.mtOut), s.mtSquash)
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
	ctx.Step(`^the stage PR's head is fetched from origin$`, s.prFetched)
	ctx.Step(`^origin/main is fetched fresh with "([^"]*)"$`, s.mainFetched)
	ctx.Step(`^the stage's final evidence commit is checked out in a temporary worktree$`, s.fecWorktree)
	ctx.Step(`^it holds a two-parent integration merge of origin/main$`, s.holdsMerge)
	ctx.Step(`^"(go -C tools/harness-trace test \./\.\.\.)" runs on it$`, s.goRun)
	ctx.Step(`^"(GOWORK=off go -C src/harness test -count=1 \./internal/session/store/allevents)" runs on it$`, s.goRun)
	ctx.Step(`^both commands pass$`, s.bothPass)
	ctx.Step(`^its limitPlanned holds none of the marks "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.plannedClear)
	ctx.Step(`^its persisted\.notes holds main's two "([^"]*)" lines and the stage's "([^"]*)" line$`, s.notesHold)
	ctx.Step(`^each commit after the latest lane-records commit on the PR head is checked$`, s.afterRecordsChecked)
	ctx.Step(`^"(git merge-tree --write-tree --name-only origin/main <PR head>)" runs$`, s.mergeTree)
	ctx.Step(`^the records commit adds only lane records$`, s.recordsOnly)
	ctx.Step(`^the records commit's parent is the final evidence commit or reaches it through clean Forge merges of main only$`, s.parentReachesFEC)
	ctx.Step(`^the final evidence commit descends from Forge's two-parent integration merge of origin/main holding each stated resolution$`, s.fecIntegrated)
	ctx.Step(`^every commit after the records commit is a clean two-parent merge of main by Forge's merger$`, s.afterClean)
	ctx.Step(`^the merge-tree lists no conflicted file$`, s.noConflict)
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
	suite := godog.TestSuite{
		Name:                "later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client",
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{vsrFeature},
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
