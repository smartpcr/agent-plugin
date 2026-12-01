//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"iter"
	"net/http"
	"os"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/gemini"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openaichat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openairesp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// kpcOuterT is the test running the suite; scenario-scoped TBs wrap it.
var kpcOuterT *testing.T

var kpcBG = context.Background()

// kpcFakeKey is the API key the keyed wires resolve; it is not a real key.
const kpcFakeKey = "sk-dsh-e2e-0000000000000000"

const kpcModel = "test-model"

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: the testkit helpers (permit, model.NewProvider,
// temphome) take a testing.TB and register cleanups; this TB runs them when
// the scenario ends (not when the whole suite does) and turns a Fatal into the
// failing step's error instead of a Goexit on the outer test's goroutine.
// ---------------------------------------------------------------------------

type kpcFatal struct{}

type kpcTB struct {
	testing.TB // the outer *testing.T, for Name, Log, Setenv, Context...

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *kpcTB) Helper() {}

func (t *kpcTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *kpcTB) TempDir() string {
	dir, err := os.MkdirTemp("", "kpc-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *kpcTB) Error(args ...any) { t.record(fmt.Sprint(args...)) }
func (t *kpcTB) Errorf(f string, args ...any) {
	t.record(fmt.Sprintf(f, args...))
}
func (t *kpcTB) Fail() { t.record("failed") }
func (t *kpcTB) FailNow() {
	t.record("failed")
	panic(kpcFatal{})
}
func (t *kpcTB) Fatal(args ...any) {
	t.record(fmt.Sprint(args...))
	panic(kpcFatal{})
}
func (t *kpcTB) Fatalf(f string, args ...any) {
	t.record(fmt.Sprintf(f, args...))
	panic(kpcFatal{})
}
func (t *kpcTB) Skip(args ...any) {
	t.Fatal(append([]any{"skip is not allowed in a required scenario: "}, args...)...)
}
func (t *kpcTB) Skipf(f string, args ...any) {
	t.Fatalf("skip is not allowed in a required scenario: "+f, args...)
}
func (t *kpcTB) SkipNow()      { t.Fatal("skip is not allowed in a required scenario") }
func (t *kpcTB) Skipped() bool { return false }
func (t *kpcTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

func (t *kpcTB) record(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, msg)
}

// err is every failure recorded so far, nil for none.
func (t *kpcTB) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

// close runs the cleanups last-registered first.
func (t *kpcTB) close() {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		cs[i]()
	}
}

// guard runs f so a testkit Fatal, a panic or a recorded Errorf is the step's
// error.
func (s *kpcState) guard(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(kpcFatal); !ok {
				err = fmt.Errorf("panic: %v", r)
				return
			}
			err = s.t.err()
		}
		if err == nil {
			err = s.t.err()
		}
	}()
	return f()
}

func kpcMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// kpcModuleRoot is src/harness, three levels above this package.
func kpcModuleRoot() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..")) }

func kpcReadLF(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type kpcLookup struct {
	entry llm.Entry
	err   error
}

type kpcWire struct {
	wire     llm.Wire
	route    func(keyed.Config) (llm.Route, error)
	id       vocab.RouteID
	key      secret.Ref
	toolCall func() model.Response
	path     string
	auth     string
	authVal  string
	model    string
}

type kpcWireRun struct {
	w        kpcWire
	p        *model.Provider
	chunks   []vocab.Chunk
	finishes []vocab.Finish
	records  []llm.Attempt
}

type kpcState struct {
	t *kpcTB

	// Route validated by exact id
	cat     *llm.Catalogue
	lookups map[vocab.RouteID]kpcLookup

	// Every keyed wire streams a tool call
	wires []*kpcWireRun

	// Hostile image refused, valid image stored once
	store     *attachments.Store
	bomb      []byte
	photo     []byte
	bombErr   error
	bombAlloc uint64
	bombTook  time.Duration
	first     attachments.ImageRef
	again     attachments.ImageRef

	// Saved default model survives restart
	dbPath string
	db     *sqlite.Store
	saved  *settings.DefaultModel
	root   *cordis.Context
	sel    agent.ModelSelection
	src    agent.SelectionSource
}

// ---------------------------------------------------------------------------
// Scenario: Route validated by exact id
// ---------------------------------------------------------------------------

func kpcEntry(id vocab.RouteID, m string) llm.Entry {
	return llm.Entry{
		ID: id, Route: "vendor", Model: m, Wire: llm.WireOpenAIChat,
		DisplayName: "Vendor " + m, ContextWindow: 128000,
	}
}

func (s *kpcState) aCatalogueHoldingTwo(a, b string) error {
	c, err := llm.NewCatalogue(vocab.RouteID(a), kpcEntry(vocab.RouteID(a), "model-a"), kpcEntry(vocab.RouteID(b), "model-a-mini"))
	if err != nil {
		return err
	}
	s.cat = c
	return nil
}

func (s *kpcState) theCatalogueLooksUp(a, b, c string) error {
	s.lookups = map[vocab.RouteID]kpcLookup{}
	for _, id := range []string{a, b, c} {
		e, err := s.cat.Lookup(vocab.RouteID(id))
		s.lookups[vocab.RouteID(id)] = kpcLookup{e, err}
	}
	return nil
}

func (s *kpcState) onlyResolves(id, m string) error {
	for got, l := range s.lookups {
		if string(got) == id {
			if l.err != nil || l.entry.ID != got || l.entry.Model != m {
				return fmt.Errorf("Lookup(%q) = %+v, %v; want model %s", got, l.entry, l.err, m)
			}
		} else if l.err == nil {
			return fmt.Errorf("Lookup(%q) resolved to %+v; only %q may resolve", got, l.entry, id)
		}
	}
	return nil
}

func (s *kpcState) returnsUnknownRoute(id string) error {
	l, ok := s.lookups[vocab.RouteID(id)]
	if !ok {
		return fmt.Errorf("%q was not looked up", id)
	}
	var u *llm.UnknownRouteError
	if !errors.As(l.err, &u) || u.ID != vocab.RouteID(id) {
		return fmt.Errorf("Lookup(%q) = %v; want *llm.UnknownRouteError for that id", id, l.err)
	}
	if !errors.Is(l.err, llm.ErrUnknownRoute) || !herr.Has(l.err, llm.ReasonUnknownRoute) {
		return fmt.Errorf("Lookup(%q) = %v; want reason %s", id, l.err, llm.ReasonUnknownRoute)
	}
	if l.entry.ID != "" {
		return fmt.Errorf("Lookup(%q) returned an entry %+v alongside its error", id, l.entry)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Every keyed wire streams a tool call
// ---------------------------------------------------------------------------

func kpcDeepSeekRoute(c keyed.Config) (llm.Route, error) {
	return deepseek.Route(deepseek.Config{BaseURL: c.BaseURL, Secrets: c.Secrets, Transport: c.Transport, Retry: c.Retry})
}

func kpcWires() []kpcWire {
	return []kpcWire{{
		wire: llm.WireOpenAIChat, route: openaichat.Route, id: openaichat.RouteID, key: openaichat.KeyRef,
		toolCall: model.ChatToolCallTurn, path: "/v1/chat/completions",
		auth: "Authorization", authVal: "Bearer " + kpcFakeKey, model: kpcModel,
	}, {
		wire: llm.WireGemini, route: gemini.Route, id: gemini.RouteID, key: gemini.KeyRef,
		toolCall: model.GeminiToolCallTurn, path: "/v1/models/" + kpcModel + ":streamGenerateContent",
		auth: "X-Goog-Api-Key", authVal: kpcFakeKey, model: kpcModel,
	}, {
		wire: llm.WireOpenAIResponses, route: openairesp.Route, id: openairesp.RouteID, key: openairesp.KeyRef,
		toolCall: model.RespToolCallTurn, path: "/v1/responses",
		auth: "Authorization", authVal: "Bearer " + kpcFakeKey, model: kpcModel,
	}, {
		// The Anthropic Messages wire's keyed route is DeepSeek's, over its own model list.
		wire: llm.WireAnthropic, route: kpcDeepSeekRoute, id: deepseek.RouteID, key: deepseek.KeyRef,
		toolCall: model.MsgToolCallTurn, path: "/v1/v1/messages",
		auth: "X-Api-Key", authVal: kpcFakeKey, model: "deepseek-chat",
	}}
}

func (s *kpcState) oneFakePerWire() error {
	return s.guard(func() error {
		for _, w := range kpcWires() {
			s.wires = append(s.wires, &kpcWireRun{w: w, p: model.NewProvider(s.t, w.toolCall())})
		}
		if len(s.wires) != len(llm.Wires()) {
			return fmt.Errorf("%d keyed wires under test, the runtime knows %d", len(s.wires), len(llm.Wires()))
		}
		return nil
	})
}

// session is a fresh memstore session on route with a system and a user
// message, ready for NextRequest.
func (s *kpcState) session(route vocab.RouteID) session.Handle {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	s.t.Cleanup(root.Dispose)
	svc := session.NewService(root, memstore.New(), session.Config{})
	h := kpcMust(svc.Create(kpcBG, nil, session.CreateOptions{Scope: scope.Key{}}))
	s.t.Cleanup(func() { _ = h.Close(kpcBG) })
	sys := kpcMust(vocab.RestoreMessage("s1", vocab.RoleSystem, nil, vocab.TextBlock("Be brief.")))
	user := kpcMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello")))
	kpcMust(h.AppendGroup(kpcBG, []event.Draft{
		kpcMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		kpcMust(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		kpcMust(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: route})),
		kpcMust(event.SystemMessage.Draft(event.Append(), event.MessagePayload{Message: sys})),
		kpcMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
	}))
	return h
}

type kpcSink struct {
	h       session.Handle
	records []llm.Attempt
}

func (k *kpcSink) Settle(a llm.Attempt) error {
	k.records = append(k.records, a)
	d, err := a.Draft()
	if err != nil {
		return err
	}
	_, err = k.h.Append(kpcBG, d)
	return err
}

func kpcDrain(seq iter.Seq[vocab.Chunk]) (all []vocab.Chunk, fins []vocab.Finish) {
	for c := range seq {
		all = append(all, c)
		if f, ok := c.(vocab.Finish); ok {
			fins = append(fins, f)
		}
	}
	return all, fins
}

func (s *kpcState) eachDriverRunsTheTurn() error {
	return s.guard(func() error {
		for _, r := range s.wires {
			w := r.w
			keys := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
				return kpcFakeKey, name == w.key.EnvName()
			}))
			svc := egress.New(egress.Config{})
			s.t.Cleanup(svc.CloseIdleConnections)
			tr, err := transport.New(svc, permit.New(s.t, transport.Kind, r.p.URL), transport.Options{Label: string(w.wire), HeaderWait: 10 * time.Second})
			if err != nil {
				return err
			}
			s.t.Cleanup(tr.Close)
			route, err := w.route(keyed.Config{
				BaseURL: r.p.URL + "/v1", Secrets: keys, Transport: tr,
				Models: []llm.Model{{Name: kpcModel}},
				Retry:  llm.RetryPolicy{Mode: llm.RetryBounded, MaxRetries: 2, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond, Jitter: llm.NoJitter},
			})
			if err != nil {
				return fmt.Errorf("%s: route: %w", w.wire, err)
			}
			if route.Wire != w.wire {
				return fmt.Errorf("%s: route wire = %q", w.wire, route.Wire)
			}
			rt := llm.New()
			if _, err := rt.Register(string(w.wire), route); err != nil {
				return err
			}
			h := s.session(w.id)
			prep, err := rt.Prepare(kpcBG, w.id, w.model, vocab.Controls{})
			if err != nil {
				return fmt.Errorf("%s: prepare: %w", w.wire, err)
			}
			req, err := h.NextRequest()
			if err != nil {
				return err
			}
			sink := &kpcSink{h: h}
			r.chunks, r.finishes = kpcDrain(prep.Stream(kpcBG, req, sink))
			r.records = sink.records
		}
		return nil
	})
}

func (s *kpcState) everyStreamFinishesWithToolCalls() error {
	for _, r := range s.wires {
		if len(r.finishes) != 1 || r.finishes[0].Reason != vocab.FinishToolCalls {
			return fmt.Errorf("%s: finishes %+v; want exactly one with reason %s", r.w.wire, r.finishes, vocab.FinishToolCalls)
		}
		if len(r.records) != 1 || !r.records[0].Succeeded() {
			return fmt.Errorf("%s: %d settled attempts; want one successful", r.w.wire, len(r.records))
		}
	}
	return nil
}

func kpcFrames(chunks []vocab.Chunk) (string, error) {
	var b strings.Builder
	for _, c := range chunks {
		j, err := json.Marshal(c)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%T %s\n", c, j)
	}
	return b.String(), nil
}

func (s *kpcState) everyFramesEqualGolden(pattern string) error {
	root, err := kpcModuleRoot()
	if err != nil {
		return err
	}
	for _, r := range s.wires {
		rel := strings.ReplaceAll(pattern, "<wire>", string(r.w.wire))
		want, err := kpcReadLF(filepath.Join(root, "internal", "llm", filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("%s: the committed golden: %w", r.w.wire, err)
		}
		got, err := kpcFrames(r.chunks)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%s: normalized frames differ from %s\n--- want\n%s--- got\n%s", r.w.wire, rel, want, got)
		}
	}
	return nil
}

func (s *kpcState) everyFakeSawKeyOnlyInAuth() error {
	for _, r := range s.wires {
		seen := r.p.Seen()
		if len(seen) != 1 {
			return fmt.Errorf("%s: the fake saw %d requests; want 1", r.w.wire, len(seen))
		}
		if seen[0].Path != r.w.path {
			return fmt.Errorf("%s: request path %q; want %q", r.w.wire, seen[0].Path, r.w.path)
		}
		if got := seen[0].Header.Get(r.w.auth); got != r.w.authVal {
			return fmt.Errorf("%s: %s header does not carry the key as expected", r.w.wire, r.w.auth)
		}
		if at := r.p.KeyAt(kpcFakeKey); !slices.Equal(at, []string{r.w.auth}) {
			return fmt.Errorf("%s: the key reached %v; want only %s", r.w.wire, at, r.w.auth)
		}
	}
	return nil
}

func (s *kpcState) noSettledAttemptHoldsKey() error {
	for _, r := range s.wires {
		for _, a := range r.records {
			d, err := a.Draft()
			if err != nil {
				return err
			}
			if strings.Contains(d.Raw(), kpcFakeKey) {
				return fmt.Errorf("%s: the key reached the settled record", r.w.wire)
			}
		}
		for _, c := range r.chunks {
			j, _ := json.Marshal(c)
			if bytes.Contains(j, []byte(kpcFakeKey)) {
				return fmt.Errorf("%s: the key reached the normalized stream", r.w.wire)
			}
		}
	}
	return nil
}

// everyFakeClosed runs the scenario's cleanups now and checks each fake's
// httptest server no longer accepts connections.
func (s *kpcState) everyFakeClosed() error {
	s.t.close()
	for _, r := range s.wires {
		c := &http.Client{Timeout: 2 * time.Second}
		resp, err := c.Get(r.p.URL + "/")
		if err == nil {
			resp.Body.Close()
			return fmt.Errorf("%s: the fake at %s still answers after the scenario's cleanup", r.w.wire, r.p.URL)
		}
	}
	return s.t.err()
}

// ---------------------------------------------------------------------------
// Scenario: Hostile image refused, valid image stored once
// ---------------------------------------------------------------------------

func (s *kpcState) aFreshAttachmentStore() error {
	return s.guard(func() error {
		l := home.New(s.t.TempDir())
		if err := home.Ensure(l); err != nil {
			return err
		}
		b, err := blob.New(l)
		if err != nil {
			return err
		}
		s.store, err = attachments.New(b, attachments.Config{})
		return err
	})
}

func (s *kpcState) aBombAndAPhoto() error {
	s.bomb = corpus.BombPNG(100_000, 100_000)
	s.photo = corpus.PhotoJPEG(4000, 3000)
	if len(s.bomb) > 1<<20 {
		return fmt.Errorf("the bomb is %d bytes on disk; a decompression bomb must be small", len(s.bomb))
	}
	return nil
}

func (s *kpcState) bothAdmitted() error {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	_, s.bombErr = s.store.SaveImage(kpcBG, "bomb.png", bytes.NewReader(s.bomb), attachments.DefaultImageLimits)
	s.bombTook = time.Since(start)
	runtime.ReadMemStats(&after)
	s.bombAlloc = after.TotalAlloc - before.TotalAlloc

	var err error
	if s.first, err = s.store.SaveImage(kpcBG, "photo.jpg", bytes.NewReader(s.photo), attachments.DefaultImageLimits); err != nil {
		return fmt.Errorf("the photo: %w", err)
	}
	if s.again, err = s.store.SaveImage(kpcBG, "photo.jpg", bytes.NewReader(s.photo), attachments.DefaultImageLimits); err != nil {
		return fmt.Errorf("the photo again: %w", err)
	}
	return nil
}

// kpcImageTooLarge is the stable code of the plan's image-too-large refusal:
// the design defines one code per error and names this one attachment/too-large
// (docs/harness/areas/storage.md §6.2).
const kpcImageTooLarge = blob.ReasonTooLarge

func (s *kpcState) pngRefusedBeforeDecode() error {
	if kpcImageTooLarge != "attachment/too-large" {
		return fmt.Errorf("the image-too-large code is %q; the design names attachment/too-large", kpcImageTooLarge)
	}
	if s.bombErr == nil || !herr.Has(s.bombErr, kpcImageTooLarge) {
		return fmt.Errorf("the bomb: %v; want image-too-large (%s)", s.bombErr, kpcImageTooLarge)
	}
	// A full decode of a 100000x100000 picture would allocate tens of GiB; a
	// header-only refusal allocates on the order of the file.
	if s.bombAlloc > 64<<20 {
		return fmt.Errorf("refusing the bomb allocated %d bytes; it was decoded", s.bombAlloc)
	}
	return nil
}

// refusalIsImageSize proves the refusal is the image one: the bomb is far
// under the byte limit, so only the header's pixel size can have refused it,
// and the message names that size.
func (s *kpcState) refusalIsImageSize(size string) error {
	if int64(len(s.bomb)) >= attachments.DefaultImageLimits.MaxBytes {
		return fmt.Errorf("the bomb is %d bytes, not under the %d byte limit", len(s.bomb), attachments.DefaultImageLimits.MaxBytes)
	}
	msg := s.bombErr.Error()
	if !strings.Contains(msg, size+" pixels") || strings.Contains(msg, "bytes") {
		return fmt.Errorf("the refusal %q does not name the image's %s pixels", msg, size)
	}
	return nil
}

func (s *kpcState) jpegStoredOnceDownscaled() error {
	if s.again.Ref != s.first.Ref {
		return fmt.Errorf("a second admission stored %s; want the one object %s", s.again.Ref, s.first.Ref)
	}
	if s.first.DownscaledFrom != image.Pt(4000, 3000) {
		return fmt.Errorf("downscaled from %v; want 4000x3000", s.first.DownscaledFrom)
	}
	if s.first.Width >= 4000 || s.first.Height >= 3000 {
		return fmt.Errorf("stored %dx%d; not downscaled", s.first.Width, s.first.Height)
	}
	object, ok := s.store.HostPath(attachments.FileRef{Ref: s.first.Ref})
	if !ok {
		return fmt.Errorf("%s has no object", s.first.Ref)
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(object)))
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	n := 0
	err := filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && digest.MatchString(d.Name()) {
			n++
		}
		return err
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%d objects stored; want the one admitted form (the bomb stores nothing)", n)
	}
	return nil
}

func (s *kpcState) attachmentsGolden(rel string) string {
	root, _ := kpcModuleRoot()
	return filepath.Join(root, "internal", "storage", "attachments", filepath.FromSlash(rel))
}

func (s *kpcState) storedBytes() ([]byte, error) {
	r, err := s.store.Open(kpcBG, s.first.Ref)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var b bytes.Buffer
	_, err = b.ReadFrom(r)
	return b.Bytes(), err
}

// factsEqualGolden compares the admission's facts, byte count and sha256
// included, with the impl's metadata golden.
func (s *kpcState) factsEqualGolden(rel string) error {
	data, err := kpcReadLF(s.attachmentsGolden(rel))
	if err != nil {
		return err
	}
	stored, err := s.storedBytes()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(stored)
	got := fmt.Sprintf("name: %s\nmedia_type: %s\nsize: %dx%d\ndownscaled_from: %dx%d\nbytes: %d\nsha256: %s\n",
		s.first.Name, s.first.MediaType, s.first.Width, s.first.Height, s.first.DownscaledFrom.X, s.first.DownscaledFrom.Y,
		len(stored), hex.EncodeToString(sum[:]))
	if got != data {
		return fmt.Errorf("the admitted photo differs from %s\n--- want\n%s--- got\n%s", rel, data, got)
	}
	return nil
}

// bytesEqualGoldenBlob requires the stored bytes to equal the impl package's
// committed blob (internal/storage/attachments/<rel>) byte for byte. There is
// no e2e-owned copy: the blob is read from the impl so the two cannot drift.
// The blob is first checked against the impl's metadata golden (the sibling
// file without ".jpg"), so a stale impl blob is reported as such and must be
// regenerated in the impl package rather than papered over here.
func (s *kpcState) bytesEqualGoldenBlob(rel string) error {
	path := s.attachmentsGolden(rel)
	want, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := kpcBlobMatchesMetadata(rel, want, s.attachmentsGolden(strings.TrimSuffix(rel, ".jpg.golden")+".golden")); err != nil {
		return err
	}
	got, err := s.storedBytes()
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		gs, ws := sha256.Sum256(got), sha256.Sum256(want)
		return fmt.Errorf("on %s/%s the stored JPEG (%d bytes, sha256 %x) differs from %s (%d bytes, sha256 %x)",
			runtime.GOOS, runtime.GOARCH, len(got), gs, path, len(want), ws)
	}
	return nil
}

// kpcBlobMatchesMetadata checks that blob has the byte count and sha256 the
// impl's metadata golden at metaPath records.
func kpcBlobMatchesMetadata(rel string, blob []byte, metaPath string) error {
	meta, err := kpcReadLF(metaPath)
	if err != nil {
		return err
	}
	var wantBytes, wantSum string
	for _, line := range strings.Split(meta, "\n") {
		if v, ok := strings.CutPrefix(line, "bytes: "); ok {
			wantBytes = v
		} else if v, ok := strings.CutPrefix(line, "sha256: "); ok {
			wantSum = v
		}
	}
	sum := sha256.Sum256(blob)
	gotBytes, gotSum := fmt.Sprint(len(blob)), hex.EncodeToString(sum[:])
	if gotBytes != wantBytes || gotSum != wantSum {
		return fmt.Errorf("impl blob %s is stale: %s bytes, sha256 %s, but %s records %s bytes, sha256 %s; regenerate it in internal/storage/attachments",
			rel, gotBytes, gotSum, metaPath, wantBytes, wantSum)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Saved default model survives restart
// ---------------------------------------------------------------------------

func (s *kpcState) aTempHomeWithSQLite() error {
	return s.guard(func() error {
		s.dbPath = temphome.New(s.t).DB()
		return s.open()
	})
}

func (s *kpcState) open() error {
	db, err := sqlite.Open(kpcBG, s.dbPath)
	if err != nil {
		return err
	}
	s.db = db
	s.saved, err = settings.OpenDefaultModel(kpcBG, db)
	return err
}

func (s *kpcState) closeDB() error {
	if s.root != nil {
		s.root.Dispose()
		s.root = nil
	}
	if s.db == nil {
		return nil
	}
	err := s.db.Close(kpcBG)
	s.db, s.saved = nil, nil
	return err
}

func (s *kpcState) aCatalogueWithDefault(a, b, def string) error {
	c, err := llm.NewCatalogue(vocab.RouteID(def), kpcEntry(vocab.RouteID(a), "model-a"), kpcEntry(vocab.RouteID(b), "model-b"))
	if err != nil {
		return err
	}
	s.cat = c
	return nil
}

func (s *kpcState) userSavesDefault(id string) error {
	return s.saved.Save(kpcBG, vocab.RouteID(id))
}

func (s *kpcState) userClearsDefault() error { return s.saved.Clear(kpcBG) }

func (s *kpcState) storeClosedAndReopened() error {
	if err := s.closeDB(); err != nil {
		return err
	}
	return s.open()
}

// freshAgent mounts storage.default-model over the reopened database and the
// catalogue on a fresh tree, as the agent driver does, and resolves a fresh
// agent's model through the driver's default-model service.
func (s *kpcState) freshAgent() error {
	return s.guard(func() error {
		root := cordis.New()
		root.Loggers().ClearExporters()
		root.Loggers().AddExporter(&cordis.MemoryExporter{})
		s.root = root
		if _, err := kv.DBKey.Provide(root, s.db); err != nil {
			return err
		}
		comp, err := root.Use(settings.DefaultModelComponent, cordis.None{})
		if err != nil {
			return err
		}
		if err := comp.Wait(); err != nil {
			return err
		}
		if _, err := llm.CatalogueKey.Provide(root, s.cat); err != nil {
			return err
		}
		svc := session.NewService(root, memstore.New(), session.Config{})
		h, err := svc.Create(kpcBG, nil, session.CreateOptions{Scope: scope.Key{}})
		if err != nil {
			return err
		}
		s.t.Cleanup(func() { _ = h.Close(kpcBG) })
		if _, err := h.Append(kpcBG, kpcMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))); err != nil {
			return err
		}
		m, err := agent.OpenModel(kpcBG, h, agent.ModelOptions{Defaults: driver.ServiceDefaults(root), Scope: scope.Key{}})
		if err != nil {
			return err
		}
		s.sel, s.src, err = m.Current(kpcBG)
		return err
	})
}

func (s *kpcState) agentResolves(id string) error {
	e, err := s.cat.Lookup(vocab.RouteID(id))
	if err != nil {
		return err
	}
	if s.sel.Route != e.Route || s.sel.Model != e.Model || s.src != agent.SourceDefault {
		return fmt.Errorf("the fresh agent resolves %s %s from %s; want %s %s (%s) from %s",
			s.sel.Route, s.sel.Model, s.src, e.Route, e.Model, id, agent.SourceDefault)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

func InitializeScenario_core_session_and_context_parity_keyed_providers_catalogue_and_default_model(ctx *godog.ScenarioContext) {
	s := &kpcState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if kpcOuterT == nil {
			return c, errors.New("the suite must run from TestE2E_core_session_and_context_parity_keyed_providers_catalogue_and_default_model")
		}
		*s = kpcState{t: &kpcTB{TB: kpcOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		cerr := s.closeDB()
		s.t.close()
		if stepErr != nil {
			return c, nil // godog already reports the failing step
		}
		if err := s.t.err(); err != nil {
			return c, err
		}
		return c, cerr
	})

	ctx.Step(`^a catalogue holding "([^"]*)" and "([^"]*)"$`, s.aCatalogueHoldingTwo)
	ctx.Step(`^the catalogue looks up "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.theCatalogueLooksUp)
	ctx.Step(`^only "([^"]*)" resolves, to model "([^"]*)"$`, s.onlyResolves)
	ctx.Step(`^"([^"]*)" returns the typed unknown-route error$`, s.returnsUnknownRoute)

	ctx.Step(`^one httptest fake provider per keyed wire, each scripted with a recorded turn that ends in a tool call$`, s.oneFakePerWire)
	ctx.Step(`^each wire's driver runs the turn with a key from the secret store$`, s.eachDriverRunsTheTurn)
	ctx.Step(`^every wire's stream finishes once with reason tool calls and settles one successful attempt$`, s.everyStreamFinishesWithToolCalls)
	ctx.Step(`^every wire's normalized stream frames equal "([^"]*)"$`, s.everyFramesEqualGolden)
	ctx.Step(`^every fake saw the key only in its wire's auth header$`, s.everyFakeSawKeyOnlyInAuth)
	ctx.Step(`^no settled attempt holds the key$`, s.noSettledAttemptHoldsKey)
	ctx.Step(`^every fake provider is closed when the scenario ends$`, s.everyFakeClosed)

	ctx.Step(`^a fresh attachment store in a temp home$`, s.aFreshAttachmentStore)
	ctx.Step(`^a decompression-bomb PNG and a 4000x3000 JPEG from testkit/corpus$`, s.aBombAndAPhoto)
	ctx.Step(`^both images are admitted into the store$`, s.bothAdmitted)
	ctx.Step(`^the PNG is refused with image-too-large before any full decode$`, s.pngRefusedBeforeDecode)
	ctx.Step(`^the image-too-large refusal names the PNG's header size "([^"]*)", not the byte limit$`, s.refusalIsImageSize)
	ctx.Step(`^the JPEG is stored once, downscaled from 4000x3000$`, s.jpegStoredOnceDownscaled)
	ctx.Step(`^the stored JPEG's facts equal the impl golden "([^"]*)"$`, s.factsEqualGolden)
	ctx.Step(`^the stored JPEG's bytes equal the committed golden blob "([^"]*)"$`, s.bytesEqualGoldenBlob)

	ctx.Step(`^a temp home whose SQLite database is opened in-process$`, s.aTempHomeWithSQLite)
	ctx.Step(`^a catalogue holding "([^"]*)" and "([^"]*)" with default "([^"]*)"$`, s.aCatalogueWithDefault)
	ctx.Step(`^the user saves "([^"]*)" as the default model$`, s.userSavesDefault)
	ctx.Step(`^the user clears the saved default model$`, s.userClearsDefault)
	ctx.Step(`^the store is closed and reopened$`, s.storeClosedAndReopened)
	ctx.Step(`^a fresh agent is created on the reopened store$`, s.freshAgent)
	ctx.Step(`^the agent resolves "([^"]*)" from the default$`, s.agentResolves)
}

func TestE2E_core_session_and_context_parity_keyed_providers_catalogue_and_default_model(t *testing.T) {
	kpcOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_keyed_providers_catalogue_and_default_model,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_keyed_providers_catalogue_and_default_model.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
