//go:build e2e

package e2e

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Stage 9.4 (DH-S-47 47.9..47.15 and the D-7 rows). Proofs, per the plan:
//   - per-area counts and D-7 membership: golden. The real `harness-trace limits`
//     command, built from tools/harness-trace of this checkout, runs over a
//     scratch copy of the committed ledger and register (so it never rewrites
//     the committed pages); its listing must equal testdata/limits/set.golden
//     and its pages the committed docs/harness/limits pages;
//   - vendor business code: service:loopback-http, an httptest fake vendor
//     answering HTTP 200 with business code 40001 to the deepseek route;
//   - missing program: in-process, the real office engine over a PATH seam.

const (
	klrStage   = "DH-S-47"
	klrD7Stage = "DH-S-35"
	klrD7Group = "D-7"
	klrModel   = "deepseek-chat"
	klrKey     = "sk-klr-e2e-not-a-key-7a31"
)

// klrD7Units are the two vendor contract gaps of tech-spec D-7 (M4-C-24).
var klrD7Units = []string{
	"UP-DEBT-limit.packages.llm.llm-deepseek-account.4",
	"UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245",
}

// klrAreaPages are the Stage 9.4 area groups in order, with their page slugs.
var klrAreaPages = []struct{ Num, Slug string }{
	{"47.9", "subagent-team"},
	{"47.10", "jobs-schedule-goal-plan"},
	{"47.11", "context-compaction-skill"},
	{"47.12", "mcp-lsp-web-connector"},
	{"47.13", "document-browser-computer"},
	{"47.14", "interaction-credentials"},
	{"47.15", "host-telemetry"},
}

var klrBG = context.Background()

// klrRepoRoot is the repository root, five levels above this package.
func klrRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func klrReadRepo(rel string) (string, error) {
	root, err := klrRepoRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("the committed %s: %w", rel, err)
	}
	if len(b) == 0 {
		return "", fmt.Errorf("the committed %s is empty", rel)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

// klrGoEnv is the parent environment with the workspace off and GOFLAGS empty:
// tools/harness-trace is not part of the root go.work.
func klrGoEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			env = append(env, e)
		}
	}
	return append(env, "GOWORK=off", "GOFLAGS=")
}

// The harness-trace command is built once per suite from this checkout.
var (
	klrTraceOnce sync.Once
	klrTraceDir  string
	klrTraceBin  string
	klrTraceErr  error
)

func klrBuildTrace() (string, error) {
	klrTraceOnce.Do(func() {
		root, err := klrRepoRoot()
		if err != nil {
			klrTraceErr = err
			return
		}
		if klrTraceDir, err = os.MkdirTemp("", "dsh-klr-trace-*"); err != nil {
			klrTraceErr = err
			return
		}
		bin := filepath.Join(klrTraceDir, "harness-trace")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", bin, ".")
		cmd.Dir = filepath.Join(root, "tools", "harness-trace")
		cmd.Env = klrGoEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			klrTraceErr = fmt.Errorf("GOWORK=off go build tools/harness-trace: %v\n%s", err, out)
			return
		}
		klrTraceBin = bin
	})
	return klrTraceBin, klrTraceErr
}

// klrLedgerRow is the part of a ledger row the scenarios read.
type klrLedgerRow struct {
	Unit   string `json:"unit"`
	Stage  string `json:"stage"`
	Class  string `json:"class"`
	Spec   string `json:"spec"`
	Reason string `json:"reason"`
}

// klrMember is one line of the set listing: group, id, class, platform, stage.
type klrMember struct{ Group, ID, Class, Platform, Stage string }

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type klrState struct {
	dirs     []string
	cleanups []func()

	// publication set
	scratch string // a scratch repository root holding copies of the inputs
	ledger  map[string]klrLedgerRow
	listing string
	stderr  string
	members []klrMember

	// vendor business code
	srv      *httptest.Server
	mu       sync.Mutex
	posts    int
	bodyKind string
	finishes []vocab.Finish
	settled  []llm.Attempt

	// missing program
	ws      string
	set     *officetools.Set
	toolErr map[string]error
}

func (s *klrState) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dsh-klr-*")
	if err != nil {
		return "", err
	}
	s.dirs = append(s.dirs, d)
	return d, nil
}

func (s *klrState) close() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	for _, d := range s.dirs {
		os.RemoveAll(d)
	}
}

// ---------------------------------------------------------------------------
// Publication set (golden)
// ---------------------------------------------------------------------------

func klrCopy(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

func (s *klrState) committedLedger(rel string) error {
	root, err := klrRepoRoot()
	if err != nil {
		return err
	}
	src := filepath.Join(root, filepath.FromSlash(rel))
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("the committed ledger: %w", err)
	}
	defer f.Close()
	s.ledger = map[string]klrLedgerRow{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\uFEFF"))
		if line == "" {
			continue
		}
		var r klrLedgerRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return fmt.Errorf("%s:%d: %v", rel, n, err)
		}
		if r.Unit != "" {
			s.ledger[r.Unit] = r
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if len(s.ledger) == 0 {
		return fmt.Errorf("%s holds no rows", rel)
	}
	// The builder's inputs, copied to a scratch root so the pages it writes
	// never touch the committed docs.
	if s.scratch, err = s.tempDir(); err != nil {
		return err
	}
	for _, in := range []string{rel, "docs/harness/debt/carried-core.md"} {
		if err := klrCopy(filepath.Join(root, filepath.FromSlash(in)), filepath.Join(s.scratch, filepath.FromSlash(in))); err != nil {
			return fmt.Errorf("copying %s: %w", in, err)
		}
	}
	return nil
}

func (s *klrState) buildSet() error {
	bin, err := klrBuildTrace()
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, "limits", "-repo", s.scratch)
	cmd.Dir = s.scratch
	cmd.Env = klrGoEnv()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("harness-trace limits: %v\n%s", err, errb.String())
	}
	s.listing = strings.ReplaceAll(out.String(), "\r\n", "\n")
	s.stderr = errb.String()
	s.members = nil
	for i, line := range strings.Split(strings.TrimSuffix(s.listing, "\n"), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			return fmt.Errorf("listing line %d %q has %d fields, want 5", i+1, line, len(f))
		}
		s.members = append(s.members, klrMember{f[0], f[1], f[2], f[3], f[4]})
	}
	return nil
}

func (s *klrState) countsAre(want string) error {
	parts := strings.Split(want, ",")
	if len(parts) != len(klrAreaPages) {
		return fmt.Errorf("%d counts given for %d areas", len(parts), len(klrAreaPages))
	}
	got := map[string]int{}
	for _, m := range s.members {
		got[m.Group]++
	}
	var bad []string
	for i, g := range klrAreaPages {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil {
			return err
		}
		if got[g.Num] != n {
			bad = append(bad, fmt.Sprintf("%s: %d rows, want %d", g.Num, got[g.Num], n))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

func (s *klrState) areaMembersAreLedgerRows(stage string) error {
	inArea := map[string]bool{}
	for _, g := range klrAreaPages {
		inArea[g.Num] = true
	}
	n := 0
	for _, m := range s.members {
		if !inArea[m.Group] {
			continue
		}
		n++
		r, ok := s.ledger[m.ID]
		if !ok {
			return fmt.Errorf("%s %s is not in the ledger", m.Group, m.ID)
		}
		if r.Stage != stage || m.Stage != stage {
			return fmt.Errorf("%s %s: ledger stage %q, listed stage %q, want %q", m.Group, m.ID, r.Stage, m.Stage, stage)
		}
		if r.Class != m.Class {
			return fmt.Errorf("%s %s: listed class %q, ledger class %q", m.Group, m.ID, m.Class, r.Class)
		}
	}
	if n == 0 {
		return errors.New("no member of 47.9..47.15 in the set")
	}
	return nil
}

func (s *klrState) generatedPage(slug string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.scratch, "docs", "harness", "limits", slug+".md"))
	if err != nil {
		return "", fmt.Errorf("the builder wrote no %s page: %w", slug, err)
	}
	return string(b), nil
}

func (s *klrState) areaPagesMatch(dir string) error {
	count := map[string]int{}
	for _, m := range s.members {
		count[m.Group]++
	}
	for _, g := range klrAreaPages {
		got, err := s.generatedPage(g.Slug)
		if err != nil {
			return err
		}
		if want := fmt.Sprintf("These %d rows are the known limits of `dsh` in this area", count[g.Num]); !strings.Contains(got, want) {
			return fmt.Errorf("%s page does not say %q", g.Num, want)
		}
		if rows := strings.Count(got, `<a id="`); rows != count[g.Num] {
			return fmt.Errorf("%s page has %d anchors, want %d", g.Num, rows, count[g.Num])
		}
		want, err := klrReadRepo(dir + "/" + g.Slug + ".md")
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("the generated %s page differs from the committed %s/%s.md", g.Num, dir, g.Slug)
		}
	}
	return nil
}

func (s *klrState) listingEqualsGolden(rel string) error {
	want, err := klrReadRepo(rel)
	if err != nil {
		return err
	}
	if s.listing != want {
		return fmt.Errorf("the set listing differs from %s:\n--- got\n%s--- want\n%s", rel, s.listing, want)
	}
	return nil
}

func (s *klrState) memberOnce(id, group string) error {
	var hits []klrMember
	for _, m := range s.members {
		if m.ID == id {
			hits = append(hits, m)
		}
	}
	if len(hits) != 1 {
		return fmt.Errorf("%s is listed %d times in the set, want once", id, len(hits))
	}
	if hits[0].Group != group {
		return fmt.Errorf("%s is in group %s, want %s", id, hits[0].Group, group)
	}
	return nil
}

func (s *klrState) ledgerKeepsD7(stage, class string) error {
	for _, id := range klrD7Units {
		r, ok := s.ledger[id]
		if !ok {
			return fmt.Errorf("the ledger has no row %s", id)
		}
		if r.Stage != stage || r.Class != class {
			return fmt.Errorf("the ledger records %s at stage %q, class %q; want %q, %q", id, r.Stage, r.Class, stage, class)
		}
	}
	return nil
}

func (s *klrState) setListsD7Stage(stage string) error {
	for _, m := range s.members {
		for _, id := range klrD7Units {
			if m.ID == id && (m.Stage != stage || m.Class != "unresolved") {
				return fmt.Errorf("the set lists %s at stage %q, class %q; want %q, unresolved", id, m.Stage, m.Class, stage)
			}
		}
		if m.Group == klrD7Group && m.ID != klrD7Units[0] && m.ID != klrD7Units[1] {
			return fmt.Errorf("the D-7 group holds %s, which is not a D-7 id", m.ID)
		}
	}
	return nil
}

func (s *klrState) setSize(members, unique int) error {
	ids := map[string]bool{}
	for _, m := range s.members {
		ids[m.ID] = true
	}
	if len(s.members) != members || len(ids) != unique {
		return fmt.Errorf("the set has %d members and %d unique ids, want %d and %d", len(s.members), len(ids), members, unique)
	}
	if want := fmt.Sprintf("publication set: %d ids", members); !strings.Contains(s.stderr, want) {
		return fmt.Errorf("the builder reported %q, want %q", strings.TrimSpace(s.stderr), want)
	}
	return nil
}

func (s *klrState) d7PageDescribes(id, words string) error {
	page, err := s.generatedPage("vendor-contract-gaps")
	if err != nil {
		return err
	}
	anchor := `<a id="` + id + `"></a>`
	var row string
	for _, l := range strings.Split(page, "\n") {
		if strings.Contains(l, anchor) {
			if row != "" {
				return fmt.Errorf("the D-7 page has two rows for %s", id)
			}
			row = l
		}
	}
	if row == "" {
		return fmt.Errorf("the D-7 page has no anchored row for %s", id)
	}
	if !strings.Contains(row, words) {
		return fmt.Errorf("the D-7 row of %s does not say %q:\n%s", id, words, row)
	}
	if r := s.ledger[id]; r.Reason == "" || !strings.Contains(row, r.Reason) {
		return fmt.Errorf("the D-7 row of %s does not carry its ledger reason %q", id, r.Reason)
	}
	return nil
}

func (s *klrState) d7PageEqualsCommitted(rel string) error {
	got, err := s.generatedPage("vendor-contract-gaps")
	if err != nil {
		return err
	}
	want, err := klrReadRepo(rel)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the generated D-7 page differs from %s", rel)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Vendor business code (service:loopback-http)
// ---------------------------------------------------------------------------

func klrBusinessBody(envelope, code string) (string, error) {
	switch envelope {
	case "business":
		return `{"code":0,"msg":"","data":{"biz_code":` + code + `,"biz_msg":"refused","biz_data":null}}`, nil
	case "error":
		return `{"error":{"message":"refused","type":"","code":` + code + `}}`, nil
	}
	return "", fmt.Errorf("unknown envelope %q", envelope)
}

func (s *klrState) fakeVendor(code, envelope string) error {
	if _, known := deepseek.BusinessCodes[code]; known {
		return fmt.Errorf("precondition: %s is a listed business code", code)
	}
	body, err := klrBusinessBody(envelope, code)
	if err != nil {
		return err
	}
	s.bodyKind = envelope
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/anthropic/v1/messages" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.mu.Lock()
		s.posts++
		s.mu.Unlock()
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	s.cleanups = append(s.cleanups, s.srv.Close)
	return nil
}

type klrSink struct {
	h       session.Handle
	records []llm.Attempt
}

func (k *klrSink) Settle(a llm.Attempt) error {
	k.records = append(k.records, a)
	d, err := a.Draft()
	if err != nil {
		return err
	}
	_, err = k.h.Append(klrBG, d)
	return err
}

func (s *klrState) turnSession() (session.Handle, error) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.cleanups = append(s.cleanups, root.Dispose)
	svc := session.NewService(root, memstore.New(), session.Config{})
	h, err := svc.Create(klrBG, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		return nil, err
	}
	s.cleanups = append(s.cleanups, func() { _ = h.Close(klrBG) })
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello"))
	if err != nil {
		return nil, err
	}
	var drafts []event.Draft
	for _, mk := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}) },
		func() (event.Draft, error) {
			return event.RequestHeader.Draft(event.RequestHeaderPayload{Route: deepseek.RouteID})
		},
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
		},
	} {
		d, err := mk()
		if err != nil {
			return nil, err
		}
		drafts = append(drafts, d)
	}
	if _, err := h.AppendGroup(klrBG, drafts); err != nil {
		return nil, err
	}
	return h, nil
}

func (s *klrState) turnCallsProvider(ctx context.Context) error {
	keys := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		if name == deepseek.KeyRef.EnvName() {
			return klrKey, true
		}
		return "", false
	}))
	route, err := deepseek.Route(deepseek.Config{
		BaseURL: s.srv.URL + "/anthropic", Secrets: keys,
		Transport: transport.Over(s.srv.Client().Transport, transport.Options{}),
	})
	if err != nil {
		return err
	}
	rt := llm.New()
	if _, err := rt.Register("deepseek", route); err != nil {
		return err
	}
	h, err := s.turnSession()
	if err != nil {
		return err
	}
	p, err := rt.Prepare(ctx, deepseek.RouteID, klrModel, vocab.Controls{})
	if err != nil {
		return err
	}
	req, err := h.NextRequest()
	if err != nil {
		return err
	}
	sink := &klrSink{h: h}
	for c := range p.Stream(ctx, req, sink) {
		if f, ok := c.(vocab.Finish); ok {
			s.finishes = append(s.finishes, f)
		}
	}
	s.settled = sink.records
	return nil
}

func (s *klrState) vendorGotOne() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.posts != 1 {
		return fmt.Errorf("the vendor received %d requests, want 1 (an HTTP 200 refusal is not retried)", s.posts)
	}
	return nil
}

func (s *klrState) failure() (*vocab.Failure, error) {
	if len(s.finishes) != 1 {
		return nil, fmt.Errorf("the turn ended %d times, want once", len(s.finishes))
	}
	f := s.finishes[0].Failure
	if f == nil {
		return nil, fmt.Errorf("the turn finished %q without a failure", s.finishes[0].Reason)
	}
	return f, nil
}

func (s *klrState) genericError(code string, status int, shows string) error {
	f, err := s.failure()
	if err != nil {
		return err
	}
	if string(f.Code) != code || f.Status != status {
		return fmt.Errorf("failure %+v, want %s on status %d", f, code, status)
	}
	if code != string(vocab.CodeServer) {
		return fmt.Errorf("the scenario names %s, which is not the generic provider error %s", code, vocab.CodeServer)
	}
	if want := `unknown vendor error "` + shows + `"`; !strings.Contains(f.Message, want) {
		return fmt.Errorf("message %q does not show %s", f.Message, want)
	}
	if strings.Contains(f.Message, klrKey) {
		return errors.New("the failure message carries the API key")
	}
	return nil
}

func (s *klrState) settledSame() error {
	f, err := s.failure()
	if err != nil {
		return err
	}
	if len(s.settled) != 1 {
		return fmt.Errorf("%d settlements, want exactly 1", len(s.settled))
	}
	g := s.settled[0].Finish.Failure
	if g == nil || g.Code != f.Code || g.Message != f.Message || g.Status != f.Status {
		return fmt.Errorf("settled failure %+v, want the turn's %+v", g, f)
	}
	return nil
}

func (s *klrState) noCodeSpecificText() error {
	f, err := s.failure()
	if err != nil {
		return err
	}
	for k := range deepseek.BusinessCodes {
		if strings.Contains(f.Message, k) {
			return fmt.Errorf("message %q carries the code-specific text %q", f.Message, k)
		}
	}
	// A listed code would read "deepseek: <code>: <message>"; an unknown one never does.
	if strings.HasPrefix(f.Message, "deepseek: 40001") {
		return fmt.Errorf("message %q classifies 40001 as a known code", f.Message)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Missing program (in-process, PATH injected)
// ---------------------------------------------------------------------------

type klrDirs struct{ root string }

func (d klrDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d klrDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d klrDirs) Path() (string, error) { return d.root, nil }
func (d klrDirs) Root() (string, error) { return d.root, nil }

type klrView struct{ route vocab.RouteID }

func (v klrView) Target() htools.Target {
	return htools.Target{Model: agent.ModelSelection{Route: v.route}}
}
func (klrView) Tools() []*htools.Declaration              { return nil }
func (klrView) Lookup(string) (*htools.Declaration, bool) { return nil, false }
func (klrView) Release()                                  {}
func (klrView) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{}, nil
}
func (klrView) Flush(context.Context) (event.Offset, error) { return 0, nil }

func klrRun(route vocab.RouteID) htools.Run {
	r := htools.Run{CallID: "c1", Agent: agent.Ref{Session: "s1"}}
	return r.WithDisclosure(klrView{route}, klrView{route})
}

func klrWriteZip(path, member string) error {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, err := zw.Create(member)
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte("<x/>")); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o600)
}

func (s *klrState) pathWithout(program string) error {
	if program != soffice.Program {
		return fmt.Errorf("the engine looks up %q, not %q", soffice.Program, program)
	}
	empty, err := s.tempDir()
	if err != nil {
		return err
	}
	env := subprocess.Env{"PATH=" + empty}
	if p, err := subprocess.Lookup(program, env); err == nil {
		return fmt.Errorf("precondition: %s found on the seamed PATH at %s", program, p)
	}
	engineHome, err := s.tempDir()
	if err != nil {
		return err
	}
	cacheDir, err := s.tempDir()
	if err != nil {
		return err
	}
	// No configured path and no install locations: only the PATH seam is searched.
	e, err := soffice.New(soffice.Options{
		Env: env, Home: engineHome, Locations: []string{},
		Plan: soffice.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{soffice.HelperKind}}, nil, soffice.ConfinementOff),
	})
	if err != nil {
		return fmt.Errorf("soffice.New: %w", err)
	}
	rz, err := raster.New(raster.Options{Exporter: e})
	if err != nil {
		return err
	}
	svc, err := core.New(core.Options{Engine: e, Dir: cacheDir, Rasterizer: rz})
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, func() { svc.Close() })
	if s.ws, err = s.tempDir(); err != nil {
		return err
	}
	hd, err := s.tempDir()
	if err != nil {
		return err
	}
	l := home.New(hd)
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
	c := cordis.New()
	s.cleanups = append(s.cleanups, c.Dispose)
	wd := klrDirs{s.ws}
	o := ops.New(c, local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
	s.set = officetools.New(officetools.Options{
		Ops:       o,
		Service:   func() (office.Service, bool) { return svc, true },
		Store:     func() (*attachments.Store, bool) { return att, true },
		Catalogue: func() *llm.Catalogue { return cat },
	})
	return nil
}

func (s *klrState) documentToolsRun(ctx context.Context) error {
	if err := klrWriteZip(filepath.Join(s.ws, "a.docx"), "word/document.xml"); err != nil {
		return err
	}
	if err := klrWriteZip(filepath.Join(s.ws, "a.xlsx"), "xl/workbook.xml"); err != nil {
		return err
	}
	run := klrRun("v/eyes")
	s.toolErr = map[string]error{}
	_, s.toolErr[officetools.RenderName] = s.set.Render(ctx, officetools.RenderIn{Input: "a.docx"}, run)
	_, s.toolErr[officetools.ConvertName] = s.set.Convert(ctx, officetools.ConvertIn{Input: "a.docx", Format: "pdf", Output: "a.pdf"}, run)
	_, s.toolErr[officetools.RecalculateName] = s.set.Recalculate(ctx, officetools.RecalculateIn{Input: "a.xlsx", Format: "xlsx", Output: "b.xlsx"}, run)
	return nil
}

func (s *klrState) eachReportsUnavailable(reason, program string) error {
	for _, name := range []string{officetools.RenderName, officetools.ConvertName, officetools.RecalculateName} {
		err, ran := s.toolErr[name]
		if !ran {
			return fmt.Errorf("%s did not run", name)
		}
		if err == nil {
			return fmt.Errorf("%s succeeded without %s", name, program)
		}
		if k := herr.Kind(err); string(k) != reason {
			return fmt.Errorf("%s = %v (kind %s), want %s", name, err, k, reason)
		}
		if want := "searched " + program + " on PATH"; !strings.Contains(err.Error(), want) {
			return fmt.Errorf("%s refusal %q does not name the missing program (%q)", name, err, want)
		}
	}
	return nil
}

func (s *klrState) noOutputWritten() error {
	for _, out := range []string{"a.pdf", "b.xlsx"} {
		if _, err := os.Stat(filepath.Join(s.ws, out)); !os.IsNotExist(err) {
			return fmt.Errorf("a refused tool wrote %s (stat: %v)", out, err)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

func InitializeScenario_signed_release_and_known_limits_known_limit_rows_of_delegation_context_and_connectors(ctx *godog.ScenarioContext) {
	s := &klrState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.close()
		return c, err
	})

	ctx.Step(`^the committed ledger "([^"]+)"$`, s.committedLedger)
	ctx.Step(`^the publication-set builder counts the areas 47\.9\.\.47\.15$`, s.buildSet)
	ctx.Step(`^the publication set is built$`, s.buildSet)
	ctx.Step(`^the counts of 47\.9, 47\.10, 47\.11, 47\.12, 47\.13, 47\.14 and 47\.15 are "([^"]+)"$`, s.countsAre)
	ctx.Step(`^every area member is a ledger row with stage "([^"]+)"$`, s.areaMembersAreLedgerRows)
	ctx.Step(`^each generated area page of 47\.9\.\.47\.15 states its count and equals the committed page under "([^"]+)"$`, s.areaPagesMatch)
	ctx.Step(`^the set listing equals the committed golden "([^"]+)"$`, s.listingEqualsGolden)
	ctx.Step(`^"([^"]+)" is a member of group "([^"]+)" exactly once$`, s.memberOnce)
	ctx.Step(`^the committed ledger still records both D-7 ids with stage "([^"]+)" and class "([^"]+)"$`, s.ledgerKeepsD7)
	ctx.Step(`^the set lists both D-7 ids with their ledger stage "([^"]+)"$`, s.setListsD7Stage)
	ctx.Step(`^the set has (\d+) members and (\d+) unique ids$`, s.setSize)
	ctx.Step(`^the D-7 page describes "([^"]+)" with "([^"]+)"$`, s.d7PageDescribes)
	ctx.Step(`^the generated D-7 page equals the committed "([^"]+)"$`, s.d7PageEqualsCommitted)

	ctx.Step(`^a fake vendor endpoint on loopback returning HTTP 200 with business code "([^"]+)" in the (\w+) envelope$`, s.fakeVendor)
	ctx.Step(`^a turn calls the provider$`, s.turnCallsProvider)
	ctx.Step(`^the vendor received exactly one request$`, s.vendorGotOne)
	ctx.Step(`^the turn ends with the generic provider error "([^"]+)" on status (\d+) showing "([^"]+)"$`, s.genericError)
	ctx.Step(`^the caller settled exactly one attempt carrying the same failure$`, s.settledSame)
	ctx.Step(`^the error carries no code-specific text$`, s.noCodeSpecificText)

	ctx.Step(`^a PATH seam without "([^"]+)"$`, s.pathWithout)
	ctx.Step(`^the document tools run$`, s.documentToolsRun)
	ctx.Step(`^office_render, office_convert and office_recalculate each report "([^"]+)" naming "([^"]+)"$`, s.eachReportsUnavailable)
	ctx.Step(`^no refused document tool wrote its output$`, s.noOutputWritten)
}

func TestE2E_signed_release_and_known_limits_known_limit_rows_of_delegation_context_and_connectors(t *testing.T) {
	t.Cleanup(func() {
		if klrTraceDir != "" {
			os.RemoveAll(klrTraceDir)
		}
	})
	suite := godog.TestSuite{
		Name:                "signed_release_and_known_limits_known_limit_rows_of_delegation_context_and_connectors",
		ScenarioInitializer: InitializeScenario_signed_release_and_known_limits_known_limit_rows_of_delegation_context_and_connectors,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"signed_release_and_known_limits_known_limit_rows_of_delegation_context_and_connectors.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("known limit rows of delegation, context and connectors scenarios failed")
	}
}
