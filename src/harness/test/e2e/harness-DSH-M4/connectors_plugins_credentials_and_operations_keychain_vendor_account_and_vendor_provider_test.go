//go:build e2e

package e2e

// Stage 6.5 "Keychain Vendor Account and Vendor Provider" (harness:DSH-M4;
// DH-D-HUMAN-8, DH-ADR-HUMAN-9, DH-D-LLM-5, DH-D-CONNECT-8, INV-6).
//
//   - "Stored secret unreadable without the keychain key" (service:tempfs) writes
//     a secret through file.Store with its key in keychain.Item over the fake
//     keychain (keychain.Memory) on a temp home, reads every file raw and
//     deletes the item.
//   - "Vendor driver at parity against a fake vendor" (service:loopback-http)
//     runs deepseek.Lister, the deepseek route on llm.Runtime and the
//     deepseekapi search provider against one httptest vendor, and compares
//     the listing and the image/back-off exchanges with the committed goldens.
//   - "Plain secret never in a child environment" (service:dsh-process) runs
//     the real testhook dsh on a temp home whose keychain is the
//     directory-backed fake DSH_TESTHOOK_KEYCHAIN names.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// kvaModuleRel is the harness module's directory relative to this package.
var kvaModuleRel = filepath.Join("..", "..", "..")

var (
	kvaOuterT *testing.T
	kvaHook   string // the testhook dsh, built once per suite
)

const kvaWithin = 2 * time.Minute

// The values the scenarios store; none is, or ever was, a real credential.
const (
	kvaPlain     = "sk-kva-e2e-keychain-plaintext-5d1e"
	kvaVendorKey = "sk-kva-e2e-vendor-key-0c42"
	kvaChildKey  = "dshtest-kva-e2e-child-key-91b7"
)

var kvaBG = context.Background()

func kvaMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type kvaState struct {
	cleanups []func()

	// stored secret
	ring    *keychain.Memory
	root    string
	secrets string
	ref     secret.Ref
	again   *file.Store
	rawHits []string
	rawN    int

	// vendor parity
	vendor  *kvaVendor
	keys    *secret.Store
	listing string
	imgErr  error
	refused int
	imgDoc  string
	search  web.SearchResult
	srchErr error
	slept   []time.Duration

	// dsh process
	ringDir string
	env     []string
	layout  home.Layout
	dump    string
	child   *kvaChildVendor
	out     string
	code    int
}

func (s *kvaState) cleanup(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *kvaState) close() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

func (s *kvaState) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dsh-kva-")
	if err != nil {
		return "", err
	}
	s.cleanup(func() { _ = os.RemoveAll(d) })
	return d, nil
}

// ---------------------------------------------------------------------------
// Scenario: Stored secret unreadable without the keychain key
// ---------------------------------------------------------------------------

func (s *kvaState) fakeKeychainAndHome() error {
	root, err := s.tempDir()
	if err != nil {
		return err
	}
	layout := home.New(filepath.Join(root, "dsh_home"))
	if err := home.Ensure(layout); err != nil {
		return err
	}
	s.ring, s.root, s.secrets = keychain.NewMemory(), layout.Root(), layout.Secrets()
	return nil
}

func (s *kvaState) keychainStore() *file.Store {
	return file.New(s.secrets, file.Options{Keys: keychain.Key(s.ring, s.secrets)})
}

func (s *kvaState) secretWritten(ref string) error {
	r, err := secret.Parse(ref)
	if err != nil {
		return err
	}
	s.ref = r
	_, err = secret.NewStore(s.keychainStore()).Set(kvaBG, r, secret.NewValue(kvaPlain), secret.AnyRevision)
	return err
}

func (s *kvaState) keychainHoldsDataKeyOnly() error {
	if n := s.ring.Len(); n != 1 {
		return fmt.Errorf("the fake keychain holds %d items, want the store's data key only", n)
	}
	enc, err := s.ring.Get(keychain.Service, keychain.Account(s.secrets))
	if err != nil {
		return fmt.Errorf("the store's item %s: %w", keychain.Account(s.secrets), err)
	}
	if strings.Contains(enc, kvaPlain) {
		return errors.New("the keychain item holds the plaintext, not a data key")
	}
	if _, err := os.Lstat(filepath.Join(s.secrets, file.KeyFileName)); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("a keychain store left %s beside the store: %v", file.KeyFileName, err)
	}
	if _, err := os.Stat(filepath.Join(s.secrets, file.StoreFileName)); err != nil {
		return fmt.Errorf("the store file was not written under the home: %w", err)
	}
	return nil
}

func (s *kvaState) restartReadsBack(protection string) error {
	s.again = s.keychainStore()
	v, err := s.again.Get(kvaBG, s.ref)
	if err != nil {
		return fmt.Errorf("Get after a restart: %w", err)
	}
	if v.Reveal() != kvaPlain {
		return errors.New("Get after a restart returned another value")
	}
	st, err := s.again.Stat(kvaBG, s.ref)
	if err != nil || !st.Present || st.Protection != protection {
		return fmt.Errorf("Stat = %+v, %v; want present with protection %s", st, err, protection)
	}
	return nil
}

func (s *kvaState) readHomeRaw() error {
	s.rawHits, s.rawN = nil, 0
	return filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s.rawN++
		if bytes.Contains(raw, []byte(kvaPlain)) {
			s.rawHits = append(s.rawHits, p)
		}
		return nil
	})
}

func (s *kvaState) noRawPlaintext() error {
	if s.rawN == 0 {
		return errors.New("no file was read under the home")
	}
	if len(s.rawHits) > 0 {
		return fmt.Errorf("files hold the plaintext: %q", s.rawHits)
	}
	return nil
}

func (s *kvaState) deleteKeychainItem() error {
	if err := keychain.Key(s.ring, s.secrets).Delete(kvaBG); err != nil {
		return err
	}
	if s.ring.Len() != 0 {
		return fmt.Errorf("the keychain still holds %d items", s.ring.Len())
	}
	return nil
}

func (s *kvaState) readFails(reason string) error {
	_, err := s.again.Get(kvaBG, s.ref)
	if !herr.Has(err, secret.ReasonKeyMissing) || !strings.HasSuffix(string(secret.ReasonKeyMissing), reason) {
		return fmt.Errorf("Get without the keychain item = %v, want %s", err, secret.ReasonKeyMissing)
	}
	if err != nil && strings.Contains(err.Error(), kvaPlain) {
		return errors.New("the failure names the plaintext")
	}
	return nil
}

func (s *kvaState) statAbsent(reason string) error {
	st, err := s.again.Stat(kvaBG, s.ref)
	if err != nil || st.Present || st.Reason != reason {
		return fmt.Errorf("Stat = %+v, %v; want absent with reason %s", st, err, reason)
	}
	return nil
}

func (s *kvaState) fallsThroughToEnv() error {
	env := secret.EnvSource(func(name string) (string, bool) { return "from-env", name == s.ref.EnvName() })
	v, origin, err := secret.NewStore(s.again, env).Resolve(kvaBG, s.ref)
	if err != nil || origin != "env" || v.Reveal() != "from-env" {
		return fmt.Errorf("Resolve = from %q, %v; want the env fallback", origin, err)
	}
	return nil
}

func (s *kvaState) rewriteRefused(reason string) error {
	_, err := s.again.Set(kvaBG, s.ref, secret.NewValue("other"), secret.AnyRevision)
	if !herr.Has(err, secret.ReasonKeyLost) || !strings.HasSuffix(string(secret.ReasonKeyLost), reason) {
		return fmt.Errorf("Set without the keychain item = %v, want %s", err, secret.ReasonKeyLost)
	}
	if s.ring.Len() != 0 {
		return errors.New("a refused write put a new key in the keychain")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Vendor driver at parity against a fake vendor
// ---------------------------------------------------------------------------

// kvaGateListing is the /models body the listing frame golden was recorded
// over: one row of each kind the decoder and the gate tell apart.
const kvaGateListing = `{"data":[
 {"id":"deepseek-v4","name":"DeepSeek V4","api_capabilities":{"anthropic_messages":{}},"input_modalities":["text","image","audio"],"output_modalities":["text"],"context_window":131072,"max_output_tokens":8192,
  "client_metadata":{"deepseek-harness":{"badge":{"text":{"en":"New","zh-hans":"新"},"tone":"success"}}}},
 {"id":"deepseek-v5","api_capabilities":{"anthropic_messages":{}},"output_modalities":["text"],
  "client_requirements":{"deepseek-harness":{"min_version":"1.2.0"}}},
 {"id":"deepseek-reasoner","api_capabilities":{"anthropic_messages":{}},"client_requirements":{"deepseek-harness":{"min_version":"9.0.0"}}},
 {"id":"deepseek-odd","api_capabilities":{"anthropic_messages":{}},"client_requirements":{"deepseek-harness":{"min_version":"2.x"}}},
 {"id":"deepseek-embed","api_capabilities":{"openai_embeddings":{}},"output_modalities":["embedding"]},
 {"id":"deepseek-wide","api_capabilities":{"anthropic_messages":{}},"context_window":-1},
 {"id":"deepseek-loud","api_capabilities":{"anthropic_messages":{}},"client_metadata":{"deepseek-harness":{"badge":{"text":"far too long a badge","tone":"shout"}}}},
 {"id":"deepseek-chat","api_capabilities":{"anthropic_messages":{}},"client_metadata":{"other-client":{"badge":{"text":"x"}}}},
 {"name":"no id"},
 "not an object",
 {"id":"deepseek-v4","name":"repeat"}
]}`

// kvaImageListing is the /models body of the image exchange: an image model
// and a text-only one.
const kvaImageListing = `{"data":[
 {"id":"deepseek-v4","api_capabilities":{"anthropic_messages":{}},"input_modalities":["text","image"],"context_window":131072},
 {"id":"deepseek-chat","api_capabilities":{"anthropic_messages":{}},"input_modalities":["text"]}]}`

const (
	kvaImageRef = "image:0000000000000000000000000000000000000000000000000000000000000001"
	kvaImage    = "\x89PNG\r\n\x1a\nfake"
)

// kvaFrame is one exchange with the fake vendor, as the golden records it.
type kvaFrame struct {
	Method     string          `json:"method"`
	Path       string          `json:"path"`
	Keyed      bool            `json:"keyed"`
	Status     int             `json:"status"`
	RetryAfter string          `json:"retryAfter,omitempty"`
	Body       json.RawMessage `json:"body,omitempty"`
}

type kvaFixture struct {
	status int
	header http.Header
	body   []byte
}

// kvaVendor is one loopback fake of the vendor: the model listing, the
// Anthropic Messages endpoint (rate-limited once with Retry-After 2, then the
// recorded success stream) and the Search API (rate-limited once, then results).
type kvaVendor struct {
	srv     *httptest.Server
	ok      kvaFixture
	key     string
	mu      sync.Mutex
	listing string
	frames  []kvaFrame
	posts   int
	listHdr http.Header
	search  []string // Authorization of each search request
	sbodies []map[string]any
}

func newKVAVendor(key string) (*kvaVendor, error) {
	raw, err := os.ReadFile(filepath.Join(kvaModuleRel, "internal", "llm", "testdata", "sse", "success.http"))
	if err != nil {
		return nil, fmt.Errorf("the recorded success stream: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	v := &kvaVendor{key: key, ok: kvaFixture{status: resp.StatusCode, header: resp.Header, body: body}}
	v.srv = httptest.NewServer(http.HandlerFunc(v.serve))
	return v, nil
}

func (v *kvaVendor) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	v.mu.Lock()
	defer v.mu.Unlock()
	if r.URL.Path == "/v1/tools/search" {
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		v.sbodies = append(v.sbodies, m)
		v.search = append(v.search, r.Header.Get("Authorization"))
		if len(v.search) == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"results":[{"title":"A","url":"https://a.example/","snippet":"sa","date":null},`+
			`{"title":"B","url":"https://b.example/","snippet":"","summary":"sum-b","date":"2026-01-01"}]}`)
		return
	}
	f := kvaFrame{Method: r.Method, Path: r.URL.Path, Keyed: r.Header.Get("x-api-key") == v.key}
	if len(body) > 0 {
		f.Body = body
	}
	defer func() { v.frames = append(v.frames, f) }()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/models":
		v.listHdr = r.Header.Clone()
		f.Status = http.StatusOK
		_, _ = io.WriteString(w, v.listing)
	case r.Method == http.MethodPost && r.URL.Path == "/anthropic/v1/messages" && v.posts == 0:
		v.posts++
		f.Status, f.RetryAfter = http.StatusTooManyRequests, "2"
		w.Header().Set("retry-after", f.RetryAfter)
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(f.Status)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/anthropic/v1/messages":
		v.posts++
		f.Status = v.ok.status
		for k, vs := range v.ok.header {
			w.Header()[k] = vs
		}
		w.WriteHeader(v.ok.status)
		_, _ = w.Write(v.ok.body)
	default:
		f.Status = http.StatusNotFound
		w.WriteHeader(f.Status)
	}
}

// reset serves listing from now on and forgets the exchanges so far.
func (v *kvaVendor) reset(listing string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.listing, v.frames, v.posts, v.listHdr = listing, nil, 0, nil
}

func (v *kvaVendor) seen() []kvaFrame {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]kvaFrame(nil), v.frames...)
}

func (s *kvaState) fakeVendor() error {
	v, err := newKVAVendor(kvaVendorKey)
	if err != nil {
		return err
	}
	s.vendor = v
	s.cleanup(v.srv.Close)
	return nil
}

func (s *kvaState) vendorKeyInKeychainStore() error {
	if err := s.fakeKeychainAndHome(); err != nil {
		return err
	}
	s.keys = secret.NewStore(s.keychainStore())
	if _, err := s.keys.Set(kvaBG, deepseek.KeyRef, secret.NewValue(kvaVendorKey), secret.AnyRevision); err != nil {
		return err
	}
	if s.ring.Len() != 1 {
		return fmt.Errorf("the fake keychain holds %d items after the key was stored", s.ring.Len())
	}
	return nil
}

func (s *kvaState) routeConfig() deepseek.Config {
	return deepseek.Config{
		BaseURL: s.vendor.srv.URL + "/anthropic", Secrets: s.keys,
		Transport: transport.Over(s.vendor.srv.Client().Transport, transport.Options{}),
	}
}

func (s *kvaState) readListing() error {
	s.vendor.reset(kvaGateListing)
	l, err := deepseek.NewLister(s.routeConfig(), deepseek.ListOptions{})
	if err != nil {
		return err
	}
	defer l.Close()
	got, err := l.Refresh(kvaBG)
	if err != nil {
		return err
	}
	var frame strings.Builder
	for _, m := range got.Models {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		frame.WriteString(string(b) + "\n")
	}
	var route []string
	for _, m := range deepseek.ListedModels(got) {
		route = append(route, m.Name)
	}
	b, err := json.Marshal(struct {
		Skipped int      `json:"skipped"`
		Route   []string `json:"route"`
	}{got.Skipped, route})
	if err != nil {
		return err
	}
	frame.WriteString(string(b) + "\n")
	s.listing = frame.String()
	return nil
}

func (s *kvaState) listingRequestKeyed(line string) error {
	frames := s.vendor.seen()
	if len(frames) != 1 || frames[0].Method+" "+frames[0].Path != line || !frames[0].Keyed {
		return fmt.Errorf("listing exchanges %+v, want one keyed %s", frames, line)
	}
	s.vendor.mu.Lock()
	h := s.vendor.listHdr
	s.vendor.mu.Unlock()
	if h.Get("accept") != "application/json" || h.Get("content-type") != "" {
		return fmt.Errorf("listing headers %v", h)
	}
	return nil
}

// kvaGolden reads a committed golden of the harness module.
func kvaGolden(rel string) (string, error) {
	b, err := os.ReadFile(filepath.Join(kvaModuleRel, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("the committed golden %s: %w", rel, err)
	}
	if len(b) == 0 {
		return "", fmt.Errorf("the committed golden %s is empty", rel)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func kvaEqual(what, rel, got string) error {
	want, err := kvaGolden(rel)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s differs from %s:\n--- got\n%s\n--- want\n%s", what, rel, got, want)
	}
	return nil
}

func (s *kvaState) listingEqualsGolden(rel string) error {
	return kvaEqual("the listing frame", rel, s.listing)
}

func (s *kvaState) listingCarriesNoKey() error {
	if strings.Contains(s.listing, kvaVendorKey) {
		return errors.New("the listing frame carries the key")
	}
	return nil
}

// kvaSummaryAsk is an auxiliary request type whose builder asks for a
// summary of the history, as the recorded image exchange did.
type kvaAskPayload struct {
	Hint string `json:"hint"`
}

var kvaSummaryAsk = func() *event.Type[kvaAskPayload] {
	typ := event.MustDefine(event.Default(), event.Spec[kvaAskPayload]{Name: "ext/e2e-kva-summary", Version: 1})
	if err := surface.DeclareBuilder(event.Default(), typ.Name(), func(_ event.Event, at surface.View, b *surface.AuxBuilder) error {
		b.Purpose("summary")
		b.History(at.History())
		m, err := vocab.RestoreMessage("summary-ask", vocab.RoleUser, nil, vocab.TextBlock("summarise"))
		if err != nil {
			return err
		}
		b.Message(m)
		return nil
	}); err != nil {
		panic(err)
	}
	return typ
}()

// kvaSink logs each settlement as the caller does.
type kvaSink struct {
	h       session.Handle
	records []llm.Attempt
}

func (k *kvaSink) Settle(a llm.Attempt) error {
	k.records = append(k.records, a)
	d, err := a.Draft()
	if err != nil {
		return err
	}
	_, err = k.h.Append(kvaBG, d)
	return err
}

// kvaVirtual is a runtime option set on a virtual clock that notes every wait.
type kvaVirtual struct {
	clk   *clock.Manual
	mu    sync.Mutex
	waits []time.Duration
}

func (v *kvaVirtual) options() []llm.Option {
	return []llm.Option{
		llm.WithClock(func() int64 { return v.clk.Now().UnixMilli() }),
		llm.WithTimer(func(d time.Duration) <-chan time.Time {
			v.mu.Lock()
			v.waits = append(v.waits, d)
			v.mu.Unlock()
			return v.clk.After(d)
		}),
		llm.WithJitter(func() float64 { return 0.5 }),
	}
}

func (v *kvaVirtual) noted() []time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]time.Duration(nil), v.waits...)
}

func (s *kvaState) imageRequest() (req session.Request, sink *kvaSink, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("building the image request: %v", r)
		}
	}()
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.cleanup(root.Dispose)
	svc := session.NewService(root, memstore.New(), session.Config{})
	h := kvaMust(svc.Create(kvaBG, nil, session.CreateOptions{Scope: scope.Key{}}))
	s.cleanup(func() { _ = h.Close(kvaBG) })
	user := kvaMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("what is this?"), vocab.ImageBlock("image/png", kvaImageRef)))
	kvaMust(h.AppendGroup(kvaBG, []event.Draft{
		kvaMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		kvaMust(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		kvaMust(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: deepseek.RouteID})),
		kvaMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
	}))
	ask := kvaMust(h.Append(kvaBG, kvaMust(kvaSummaryAsk.Draft(kvaAskPayload{Hint: "x"}))))
	return kvaMust(h.RequestFrom(ask.Seq)), &kvaSink{h: h}, nil
}

func (s *kvaState) imageExchange() error {
	s.vendor.reset(kvaImageListing)
	cfg := s.routeConfig()
	cfg.Images = func(_ context.Context, img vocab.Image) ([]byte, error) {
		if img.Ref != kvaImageRef {
			return nil, errors.New("unknown image")
		}
		return []byte(kvaImage), nil
	}
	lister, err := deepseek.NewLister(cfg, deepseek.ListOptions{})
	if err != nil {
		return err
	}
	s.cleanup(lister.Close)
	if _, err := lister.Refresh(kvaBG); err != nil {
		return err
	}
	cfg.Lister = lister
	vc := &kvaVirtual{clk: clock.NewManual(time.Unix(1_700_000_000, 0))}
	rt := llm.New(vc.options()...)
	route, err := deepseek.Route(cfg)
	if err != nil {
		return err
	}
	if _, err := rt.Register("deepseek", route); err != nil {
		return err
	}
	req, sink, err := s.imageRequest()
	if err != nil {
		return err
	}

	_, s.imgErr = rt.CompleteModel(kvaBG, "deepseek-chat", req, sink)
	s.refused = len(s.vendor.seen())

	type result struct {
		m   vocab.Message
		err error
	}
	done := make(chan result, 1)
	go func() {
		m, err := rt.CompleteModel(kvaBG, "deepseek-v4", req, sink)
		done <- result{m, err}
	}()
	if !vc.clk.BlockUntil(1, 5*time.Second) {
		return errors.New("no back-off after the 429")
	}
	vc.clk.Advance(2 * time.Second)
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		return errors.New("the image request never returned")
	}
	if r.err != nil {
		return fmt.Errorf("the image request after the back-off: %w", r.err)
	}
	var settled []string
	for _, a := range sink.records {
		d, err := a.Draft()
		if err != nil {
			return err
		}
		settled = append(settled, d.Type())
	}
	var code string
	var f *vocab.Failure
	if errors.As(s.imgErr, &f) {
		code = string(f.Code)
	}
	doc, err := json.MarshalIndent(struct {
		Refused  string          `json:"refused"`
		Frames   []kvaFrame      `json:"frames"`
		Waits    []time.Duration `json:"waits"`
		Settled  []string        `json:"settled"`
		Finished string          `json:"finished"`
	}{code, s.vendor.seen(), vc.noted(), settled, string(r.m.Role())}, "", "  ")
	if err != nil {
		return err
	}
	s.imgDoc = string(doc) + "\n"
	return nil
}

func (s *kvaState) textOnlyRefused(code string) error {
	var f *vocab.Failure
	if !errors.As(s.imgErr, &f) || string(f.Code) != code {
		return fmt.Errorf("a text-only model's image: %v, want %s", s.imgErr, code)
	}
	if s.refused != 1 {
		return fmt.Errorf("%d exchanges by the refusal, want the listing read only", s.refused)
	}
	return nil
}

func (s *kvaState) imageEqualsGolden(rel string) error {
	frames := s.vendor.seen()
	if len(frames) != 3 {
		return fmt.Errorf("%d exchanges, want listing, 429 and retry", len(frames))
	}
	if !strings.Contains(string(frames[2].Body), `"type":"image","source":{"type":"base64","media_type":"image/png"`) {
		return fmt.Errorf("the retry did not send the image inline: %s", frames[2].Body)
	}
	if strings.Contains(s.imgDoc, kvaVendorKey) {
		return errors.New("the recorded exchanges carry the key")
	}
	return kvaEqual("the image exchange", rel, s.imgDoc)
}

func (s *kvaState) searchRateLimited() error {
	var mu sync.Mutex
	now := time.Unix(1_800_000_000, 0)
	auth := account.NewAuthorizer(account.Config{
		APIKey: deepseek.KeyRef, Grant: secret.MustParse("secret://deepseek/account"), InferenceOrigin: s.vendor.srv.URL,
	}, s.keys, nil)
	o := deepseekapi.Options{
		Auth: auth, InferenceOrigin: s.vendor.srv.URL, Mask: s.keys.MaskString,
		Now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			mu.Lock()
			defer mu.Unlock()
			s.slept = append(s.slept, d)
			now = now.Add(d)
			return nil
		},
		Clients: func(_ context.Context, _ string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			c := *s.vendor.srv.Client()
			c.CheckRedirect = redirect
			return &c, func() {}, nil
		},
	}
	search, _, err := deepseekapi.New(deepseekapi.Config{}, o)
	if err != nil {
		return err
	}
	s.search, s.srchErr = search.Search(kvaBG, web.SearchRequest{Query: "weather", MaxResults: 3})
	return nil
}

func (s *kvaState) searchBackedOff(secs int) error {
	if s.srchErr != nil {
		return fmt.Errorf("the search: %v", s.srchErr)
	}
	s.vendor.mu.Lock()
	hits := len(s.vendor.search)
	s.vendor.mu.Unlock()
	want := time.Duration(secs) * time.Second
	if hits != 2 || len(s.slept) != 1 || s.slept[0] != want {
		return fmt.Errorf("search requests %d, waits %v; want 2 requests and one wait of %v", hits, s.slept, want)
	}
	return nil
}

func (s *kvaState) searchResults() error {
	want := []web.Source{{Title: "A", URL: "https://a.example/", Snippet: "sa"}, {Title: "B", URL: "https://b.example/", Snippet: "sum-b"}}
	if s.search.Provider != deepseekapi.SearchID || len(s.search.Sources) != 2 || s.search.Sources[0] != want[0] || s.search.Sources[1] != want[1] {
		return fmt.Errorf("search result %+v", s.search)
	}
	s.vendor.mu.Lock()
	defer s.vendor.mu.Unlock()
	for i, a := range s.vendor.search {
		if a != "Bearer "+kvaVendorKey {
			return fmt.Errorf("search request %d carried authorization %q", i+1, a)
		}
		if s.vendor.sbodies[i]["query"] != "weather" {
			return fmt.Errorf("search request %d body %v", i+1, s.vendor.sbodies[i])
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Plain secret never in a child environment
// ---------------------------------------------------------------------------

const kvaTextReply = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"pong\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

// kvaToolUseReply is one Anthropic Messages stream calling tool name with input.
func kvaToolUseReply(name string, input any) (string, error) {
	args, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	partial, err := json.Marshal(string(args))
	if err != nil {
		return "", err
	}
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_env\",\"name\":" + strconv.Quote(name) + ",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":" + string(partial) + "}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", nil
}

// kvaChildVendor answers the first request with one shell call and the next
// with a text reply, noting the key each request carried.
type kvaChildVendor struct {
	srv    *httptest.Server
	mu     sync.Mutex
	calls  []string
	bodies [][]byte
}

func kvaQuote(s string, pwsh bool) string {
	if pwsh {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func kvaJSON(s string) string { b, _ := json.Marshal(s); return string(b) }

func kvaWrite(p, text string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(text), 0o600)
}

func (s *kvaState) realDshOnTempHome() error {
	if kvaHook == "" {
		return errors.New("the testhook dsh was not built")
	}
	root, err := s.tempDir()
	if err != nil {
		return err
	}
	s.root = root
	s.ringDir = filepath.Join(root, "ring")
	s.dump = filepath.Join(root, "child-env.txt")
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		s.env = append(s.env, name+"="+filepath.Join(root, strings.ToLower(name)))
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN", "DSH_DEEPSEEK_API_KEY", "DEEPSEEK_API_KEY"} {
		s.env = append(s.env, name+"=")
	}
	s.env = append(s.env, keychain.TestHookEnv+"="+s.ringDir)
	s.layout = home.New(filepath.Join(root, "dsh_home"))
	if err := home.Ensure(s.layout); err != nil {
		return err
	}
	// Admin commands take no --layer: the admin profile's own layer in the home
	// moves its store's key into the keychain, as an operator would.
	return kvaWrite(profile.LayerPath(s.layout.Root(), profile.Admin), "- id: secrets\n  merge:\n    backend: keychain\n")
}

func (s *kvaState) secretSet(_ string) error {
	ctx, cancel := context.WithTimeout(kvaBG, kvaWithin)
	defer cancel()
	set := exec.CommandContext(ctx, kvaHook, "secret", "set", "dshtest/deepseek-key")
	set.Env, set.Stdin = append(os.Environ(), s.env...), strings.NewReader(kvaChildKey)
	var out bytes.Buffer
	set.Stdout, set.Stderr = &out, &out
	if err := set.Run(); err != nil {
		return fmt.Errorf("dsh secret set: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), kvaChildKey) {
		return fmt.Errorf("dsh secret set echoed the key:\n%s", out.String())
	}
	return nil
}

func (s *kvaState) storeFileHoldsNoKey() error {
	raw, err := os.ReadFile(filepath.Join(s.layout.Secrets(), file.StoreFileName))
	if err != nil {
		return fmt.Errorf("secret set wrote no store under the temp home: %w", err)
	}
	if bytes.Contains(raw, []byte(kvaChildKey)) {
		return errors.New("the store file holds the plaintext key")
	}
	if _, err := os.Stat(filepath.Join(s.layout.Secrets(), file.KeyFileName)); err == nil {
		return errors.New("backend keychain left a store.key beside the store")
	}
	return nil
}

func (s *kvaState) dirRingHoldsDataKeyOnly() error {
	items, err := filepath.Glob(filepath.Join(s.ringDir, "*"))
	if err != nil {
		return err
	}
	if len(items) != 1 {
		return fmt.Errorf("the fake keychain holds %d items, want the store's data key only", len(items))
	}
	raw, err := os.ReadFile(items[0])
	if err != nil {
		return err
	}
	if bytes.Contains(raw, []byte(kvaChildKey)) {
		return errors.New("the keychain item holds the provider key instead of a data key")
	}
	return nil
}

func (s *kvaState) headlessShellRun() error {
	shell, command := "bash", "env > "+kvaQuote(s.dump, false)
	if runtime.GOOS == "windows" {
		shell = "pwsh"
		command = "Get-ChildItem env: | ForEach-Object { $_.Name + '=' + $_.Value } | Set-Content -LiteralPath " + kvaQuote(s.dump, true)
	}
	first, err := kvaToolUseReply(shell, map[string]any{"command": command})
	if err != nil {
		return err
	}
	v := &kvaChildVendor{}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		v.mu.Lock()
		n := len(v.calls)
		v.calls = append(v.calls, r.Method+" "+r.URL.Path+" key="+r.Header.Get("x-api-key"))
		v.bodies = append(v.bodies, body)
		v.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 0 {
			_, _ = io.WriteString(w, first)
			return
		}
		_, _ = io.WriteString(w, kvaTextReply)
	}))
	s.cleanup(v.srv.Close)
	s.child = v

	canary, err := s.tempDir()
	if err != nil {
		return err
	}
	layer := filepath.Join(s.root, "deepseek.yml")
	if err := kvaWrite(layer, fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]s
        key: secret://dshtest/deepseek-key
    - id: human.secrets
      name: human.secrets
      config:
        backend: keychain
    - id: sandbox.local
      name: sandbox.local
      config:
        canaryDir: %[2]s
    - id: shells
      name: shellexec.testkit-shells
    - id: shellexec.tools
      name: shellexec.tools
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]s
- id: cli.headless
  name: cli.headless
  merge:
    route: deepseek-official
    model: deepseek-chat
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: {}
      fs.tools: null
`, kvaJSON(v.srv.URL), kvaJSON(canary))); err != nil {
		return err
	}
	workdir := filepath.Join(s.root, "work")
	if err := kvaWrite(filepath.Join(workdir, "README.md"), "x\n"); err != nil {
		return err
	}
	h, err := launcher.Run(kvaOuterT, kvaWithin, launcher.Program{
		Argv: []string{kvaHook, "--layer", layer, "headless", "--json", "dump the environment"},
		Dir:  workdir, Env: s.env, MaxOutput: 4 << 20,
	})
	if h != nil {
		s.out = h.Stdout.String() + h.Stderr.String()
	}
	if err != nil {
		return fmt.Errorf("%v\n%s", err, s.out)
	}
	s.code = h.Process.ExitCode()
	return nil
}

func (s *kvaState) runExits(code int) error {
	if s.code != code {
		return fmt.Errorf("exit %d, want %d:\n%s", s.code, code, s.out)
	}
	return nil
}

func (s *kvaState) vendorGotKeyTwice() error {
	s.child.mu.Lock()
	defer s.child.mu.Unlock()
	want := "POST /v1/messages key=" + kvaChildKey
	if len(s.child.calls) != 2 || s.child.calls[0] != want || s.child.calls[1] != want {
		return fmt.Errorf("vendor calls = %q, want two %q (the key resolved through the keychain-wrapped store)", s.child.calls, want)
	}
	if !bytes.Contains(s.child.bodies[1], []byte("toolu_env")) {
		return fmt.Errorf("the second request carries no result of the shell call:\n%s", s.child.bodies[1])
	}
	return nil
}

func (s *kvaState) readDump() ([]byte, error) {
	got, err := os.ReadFile(s.dump)
	if err != nil {
		return nil, fmt.Errorf("the shell child wrote no environment dump: %v\n%s", err, s.out)
	}
	return got, nil
}

func (s *kvaState) dumpIsEnvListing() error {
	got, err := s.readDump()
	if err != nil {
		return err
	}
	if !bytes.Contains(bytes.ToUpper(got), []byte("PATH=")) {
		return fmt.Errorf("the dump is not an environment listing:\n%s", got)
	}
	return nil
}

func (s *kvaState) dumpHoldsNoKey() error {
	got, err := s.readDump()
	if err != nil {
		return err
	}
	if bytes.Contains(got, []byte(kvaChildKey)) {
		return errors.New("the shell child's environment holds the provider key")
	}
	return nil
}

func (s *kvaState) outputHoldsNoKey() error {
	if strings.Contains(s.out, kvaChildKey) {
		return errors.New("the run's output shows the key")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_keychain_vendor_account_and_vendor_provider(ctx *godog.ScenarioContext) {
	s := &kvaState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if kvaOuterT == nil || kvaHook == "" {
			return c, errors.New("the suite must run from TestE2E_connectors_plugins_credentials_and_operations_keychain_vendor_account_and_vendor_provider")
		}
		*s = kvaState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^a fake keychain and a temp dsh home$`, s.fakeKeychainAndHome)
	ctx.Step(`^the secret "([^"]+)" is written through the keychain wrapper on that home$`, s.secretWritten)
	ctx.Step(`^the fake keychain holds exactly the store's data key and the home holds no key file$`, s.keychainHoldsDataKeyOnly)
	ctx.Step(`^a restarted store over the same home and keychain reads the secret back with protection "([^"]+)"$`, s.restartReadsBack)
	ctx.Step(`^every file under the temp home is read raw$`, s.readHomeRaw)
	ctx.Step(`^no raw byte sequence contains the plaintext$`, s.noRawPlaintext)
	ctx.Step(`^the keychain item of the store is deleted$`, s.deleteKeychainItem)
	ctx.Step(`^reading the secret fails "([^"]+)"$`, s.readFails)
	ctx.Step(`^the store reports the secret absent with reason "([^"]+)"$`, s.statAbsent)
	ctx.Step(`^resolution falls through to the environment source$`, s.fallsThroughToEnv)
	ctx.Step(`^writing the secret again is refused as "([^"]+)"$`, s.rewriteRefused)

	ctx.Step(`^an httptest fake vendor with listing, image input and rate-limit responses$`, s.fakeVendor)
	ctx.Step(`^the vendor's API key is held in a keychain-wrapped store$`, s.vendorKeyInKeychainStore)
	ctx.Step(`^the vendor provider reads the model listing$`, s.readListing)
	ctx.Step(`^the listing request is a keyed "([^"]+)"$`, s.listingRequestKeyed)
	ctx.Step(`^the listing frame equals the recorded frame "([^"]+)"$`, s.listingEqualsGolden)
	ctx.Step(`^the listing frame carries no key$`, s.listingCarriesNoKey)
	ctx.Step(`^the vendor provider sends an image to a text-only model and then to an image model the vendor rate-limits once$`, s.imageExchange)
	ctx.Step(`^the text-only model is refused "([^"]+)" before any request$`, s.textOnlyRefused)
	ctx.Step(`^the image request and back-off equal the recorded frames "([^"]+)"$`, s.imageEqualsGolden)
	ctx.Step(`^the vendor search service runs a search the vendor rate-limits once$`, s.searchRateLimited)
	ctx.Step(`^the search waits the vendor's Retry-After of (\d+) seconds and retries exactly once$`, s.searchBackedOff)
	ctx.Step(`^the search returns the vendor's results with the key as a bearer credential$`, s.searchResults)

	ctx.Step(`^a real testhook dsh on a temp home whose keychain is the directory-backed fake$`, s.realDshOnTempHome)
	ctx.Step(`^the provider key is stored with "(dsh secret set)" in the keychain-wrapped store$`, s.secretSet)
	ctx.Step(`^the store file under the home holds no plaintext key and no key file sits beside it$`, s.storeFileHoldsNoKey)
	ctx.Step(`^the fake keychain holds exactly the store's data key$`, s.dirRingHoldsDataKeyOnly)
	ctx.Step(`^a headless dsh run resolves the key for a loopback vendor that asks for one shell call dumping the child's environment$`, s.headlessShellRun)
	ctx.Step(`^the run exits (\d+)$`, s.runExits)
	ctx.Step(`^the vendor received the key on both requests$`, s.vendorGotKeyTwice)
	ctx.Step(`^the child's environment dump is an environment listing$`, s.dumpIsEnvListing)
	ctx.Step(`^the child's environment dump contains no key value$`, s.dumpHoldsNoKey)
	ctx.Step(`^the run's output does not show the key$`, s.outputHoldsNoKey)
}

// TestE2E_connectors_plugins_credentials_and_operations_keychain_vendor_account_and_vendor_provider
// runs the stage 6.5 scenarios: the keychain-wrapped store, the vendor driver
// against a fake vendor and INV-6 through the real dsh.
func TestE2E_connectors_plugins_credentials_and_operations_keychain_vendor_account_and_vendor_provider(t *testing.T) {
	kvaOuterT = t
	kvaHook = launcher.Build(t, kvaModuleRel, "./cmd/dsh", "testhook")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_keychain_vendor_account_and_vendor_provider,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_keychain_vendor_account_and_vendor_provider.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("keychain vendor account and vendor provider scenarios failed")
	}
}
