package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

const testKey = "sk-listing-secret"

// vendorListing is the fake vendor's /models body: one row of each kind the
// decoder and the gate tell apart.
const vendorListing = `{"data":[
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

type vendor struct {
	srv    *httptest.Server
	reads  atomic.Int32
	fail   atomic.Bool
	mu     sync.Mutex
	header http.Header
	method string
	path   string
}

func newVendor(t *testing.T, body string) *vendor {
	v := &vendor{}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.reads.Add(1)
		v.mu.Lock()
		v.header, v.method, v.path = r.Header.Clone(), r.Method, r.URL.Path
		v.mu.Unlock()
		if v.fail.Load() {
			http.Error(w, `{"error":{"message":"down","type":"x"}}`, http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(v.srv.Close)
	return v
}

func (v *vendor) config() Config {
	keys := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		return testKey, name == KeyRef.EnvName()
	}))
	return Config{BaseURL: v.srv.URL + "/anthropic", Secrets: keys, Transport: transport.Over(v.srv.Client().Transport, transport.Options{})}
}

// The listing frame: rows decode one by one, every entry is gated, the request
// carries the route's credential to the route's origin and nothing else.
func TestListingFrame(t *testing.T) {
	v := newVendor(t, vendorListing)
	l, err := NewLister(v.config(), ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := l.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	if v.method != http.MethodGet || v.path != "/models" || v.header.Get("x-api-key") != testKey || v.header.Get("content-type") != "" || v.header.Get("accept") != "application/json" {
		t.Errorf("request %s %s %v", v.method, v.path, v.header)
	}
	v.mu.Unlock()
	var frame strings.Builder
	for _, m := range got.Models {
		b, _ := json.Marshal(m)
		frame.WriteString(string(b) + "\n")
	}
	b, _ := json.Marshal(struct {
		Skipped int      `json:"skipped"`
		Route   []string `json:"route"`
	}{got.Skipped, names(ListedModels(got))})
	frame.WriteString(string(b) + "\n")
	if strings.Contains(frame.String(), testKey) {
		t.Fatal("the frame carries the key")
	}
	golden.Assert(t, "llm/deepseek-listing", frame.String())
}

// The gate: an unset compatibility version (a shipped build) meets no minimum
// version; a build that meets it may drive the model.
func TestListingGate(t *testing.T) {
	for _, tc := range []struct {
		compat string
		ok     bool
	}{{"", false}, {"1.1.9", false}, {"1.2.0-rc.1", false}, {"1.2.0", true}, {"1.10.0", true}, {"1.2.0+build.7", true}} {
		got, err := ParseListing([]byte(vendorListing), tc.compat)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(got.Models, func(m Listed) bool { return m.ID == "deepseek-v5" })
		if (got.Models[i].Unavailable == "") != tc.ok {
			t.Errorf("compat %q: unavailable %q", tc.compat, got.Models[i].Unavailable)
		}
		if got.Models[i].Unavailable != "" && got.Models[i].Code != vocab.CodeClientUpgradeRequired {
			t.Errorf("compat %q: code %q", tc.compat, got.Models[i].Code)
		}
		if odd := got.Models[slices.IndexFunc(got.Models, func(m Listed) bool { return m.ID == "deepseek-odd" })]; odd.Unavailable == "" || odd.Code != vocab.CodeModelUnsupported {
			t.Errorf("compat %q: a malformed min_version passed: %+v", tc.compat, odd)
		}
	}
	// Pre-releases and build metadata order as semantic versions.
	for _, tc := range []struct {
		compat, min string
		ok          bool
	}{{"1.2.3-rc.2", "1.2.3-rc.1", true}, {"1.2.3-rc.1", "1.2.3-rc.2", false}, {"1.2.3+build.1", "1.2.3", true}, {"1.2.3", "1.2.3-rc.9", true}, {"3.0.0", "2.x", false}, {"3.0.0", "v2.0.0", false}} {
		got, err := ParseListing([]byte(`{"data":[{"id":"m","api_capabilities":{"anthropic_messages":{}},"client_requirements":{"deepseek-harness":{"min_version":"`+tc.min+`"}}}]}`), tc.compat)
		if err != nil {
			t.Fatal(err)
		}
		if (got.Models[0].Unavailable == "") != tc.ok {
			t.Errorf("%s against %s: %q", tc.compat, tc.min, got.Models[0].Unavailable)
		}
	}
	if _, err := ParseListing([]byte(vendorListing), "x.2"); err == nil {
		t.Error("a malformed compat version was accepted")
	}
	if _, err := NewLister(Config{Secrets: secret.NewStore(), Transport: &transport.Transport{}}, ListOptions{Compat: "1.2"}); err == nil {
		t.Error("a lister took a malformed compat version")
	}
	for _, body := range []string{`{}`, `[]`, `{"data":[{"name":"x"}]}`, `not json`} {
		if _, err := ParseListing([]byte(body), ""); err == nil {
			t.Errorf("%s: accepted", body)
		}
	}
}

func TestBadgeText(t *testing.T) {
	for in, want := range map[string]bool{"New": true, "新": true, "": false, "   ": false, "twelve chars": true, "thirteen char": false, "a\nb": false, "a\u202eb": false, "\u200b": false} {
		if badgeText(in) != want {
			t.Errorf("%q: %v", in, !want)
		}
	}
}

// Access refreshes a due listing in the background, at most one at a time and
// never after Close; a failed read serves the last good listing as stale and
// waits out the TTL before the next try, so a down vendor is not hammered.
func TestListerRefreshOnAccess(t *testing.T) {
	v := newVendor(t, vendorListing)
	var now atomic.Int64
	clock := func() time.Time { return time.Unix(now.Load(), 0) }
	changes := make(chan Listing, 4)
	cfg := v.config()
	l, err := NewLister(cfg, ListOptions{TTL: time.Minute, Now: clock, OnChange: func(got Listing) { changes <- got }})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Lister = l
	route, err := Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(route.Models), names(Models)) {
		t.Fatalf("before a listing: %v", names(route.Models))
	}
	if _, err := route.Adapter.Prepare(context.Background(), RouteID, "deepseek-chat", vocab.CallConfig{}); err != nil {
		t.Fatal(err)
	}
	got := <-changes
	l.Close()
	if v.reads.Load() != 1 {
		t.Fatalf("reads %d", v.reads.Load())
	}
	route, err = Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := names(ListedModels(got)); !slices.Equal(names(route.Models), want) || !slices.Contains(want, "deepseek-v4") {
		t.Fatalf("after a listing: %v", names(route.Models))
	}

	l.Touch(context.Background())
	if _, err := l.Refresh(context.Background()); err != nil || v.reads.Load() != 1 {
		t.Fatalf("within the TTL: %v, reads %d", err, v.reads.Load())
	}
	now.Add(61)
	v.fail.Store(true)
	stale, err := l.Refresh(context.Background())
	if err == nil || !stale.Stale || len(stale.Models) != len(got.Models) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("failed refresh: %v stale=%v", err, stale.Stale)
	}
	l.Touch(context.Background())
	if v.reads.Load() != 2 {
		t.Fatalf("a closed lister read: %d", v.reads.Load())
	}

	down, _ := NewLister(v.config(), ListOptions{TTL: time.Minute, Now: clock})
	if _, err := down.Refresh(context.Background()); err == nil {
		t.Fatal("a down vendor listed")
	}
	down.Touch(context.Background())
	down.Close()
	if v.reads.Load() != 3 {
		t.Fatalf("a failed read was retried within the TTL: %d", v.reads.Load())
	}
	select {
	case c := <-changes:
		t.Fatalf("an unchanged listing was announced: %v", c)
	default:
	}
}

func names(ms []llm.Model) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Name
	}
	return out
}

// A model the listing refuses, an embedded one included, is still listed with
// its reason and fails at Prepare with the listing's code: nothing is sent.
func TestRefusedModelFailsBeforeIO(t *testing.T) {
	v := newVendor(t, vendorListing)
	cfg := v.config()
	l, err := NewLister(cfg, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg.Lister = l
	route, err := Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rt := llm.New()
	if _, err := rt.Register("deepseek", route); err != nil {
		t.Fatal(err)
	}
	ms := rt.Models(RouteID)
	i := slices.IndexFunc(ms, func(m llm.Model) bool { return m.Name == "deepseek-reasoner" })
	if i < 0 || ms[i].Unavailable == "" {
		t.Fatalf("the refused embedded model is not shown as unavailable: %+v", ms)
	}
	if v4 := ms[slices.IndexFunc(ms, func(m llm.Model) bool { return m.Name == "deepseek-v4" })]; v4.ContextWindow != 131072 || !slices.Equal(v4.Inputs, []string{"text", "image"}) {
		t.Errorf("listed facts were lost: %+v", v4)
	}
	before := v.reads.Load()
	for model, code := range map[string]vocab.Code{"deepseek-reasoner": vocab.CodeClientUpgradeRequired, "deepseek-embed": vocab.CodeModelUnsupported} {
		_, err := rt.Prepare(context.Background(), RouteID, model, vocab.Controls{})
		var f *vocab.Failure
		if !errors.As(err, &f) || f.Code != code {
			t.Errorf("%s: %v, want %s", model, err, code)
		}
	}
	if v.reads.Load() != before {
		t.Fatalf("a refused model reached the vendor: %d requests", v.reads.Load()-before)
	}
}

type memListings struct {
	mu   sync.Mutex
	m    map[string]Listing
	fail error
}

func (s *memListings) Load(_ context.Context, scope string) (Listing, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.m[scope]
	return l, ok, nil
}

func (s *memListings) Save(_ context.Context, scope string, l Listing) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.m[scope] = l
	return nil
}

// The last good listing is stored under a keyed fingerprint of the endpoint
// and the credential, never the key, and served stale on an offline start; a
// store failure is reported, not dropped.
func TestStoredListingServedOffline(t *testing.T) {
	v := newVendor(t, vendorListing)
	store := &memListings{m: map[string]Listing{}}
	first, _ := NewLister(v.config(), ListOptions{Store: store})
	if _, err := first.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	first.Close()
	for scope, l := range store.m {
		b, _ := json.Marshal(l)
		if len(scope) != 64 || strings.Contains(scope+string(b), testKey) {
			t.Fatalf("stored under %q: %s", scope, b)
		}
	}

	v.fail.Store(true)
	cfg := v.config()
	offline, _ := NewLister(cfg, ListOptions{Store: store})
	defer offline.Close()
	cfg.Lister = offline
	route, err := Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names(route.Models), "deepseek-v4") {
		t.Fatalf("offline start lost the listing: %v", names(route.Models))
	}
	if cur, _ := offline.Current(context.Background()); !cur.Stale {
		t.Error("the stored listing is not marked stale")
	}

	other := v.config()
	other.BaseURL = "https://gateway.example/anthropic"
	elsewhere, _ := NewLister(other, ListOptions{Store: store})
	if _, ok := elsewhere.Current(context.Background()); ok {
		t.Error("another endpoint was served this endpoint's listing")
	}

	v.fail.Store(false)
	var warned []error
	store.fail = errors.New("disk full")
	l, _ := NewLister(v.config(), ListOptions{Store: &memListings{m: map[string]Listing{}, fail: store.fail}, Warn: func(err error) { warned = append(warned, err) }})
	if _, err := l.Refresh(context.Background()); err != nil || len(warned) != 1 || !strings.Contains(warned[0].Error(), "disk full") {
		t.Fatalf("a failed save: %v, warned %v", err, warned)
	}
}

// A stored listing is re-gated against the build that loads it: a model the
// storing build could drive is refused by a build below its minimum version,
// and the inverse; refusals for other reasons stand.
func TestStoredListingRegatedOnLoad(t *testing.T) {
	v := newVendor(t, vendorListing)
	avail := func(compat string, store *memListings) map[string]vocab.Code {
		l, err := NewLister(v.config(), ListOptions{Store: store, Compat: compat})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		cur, ok := l.Current(context.Background())
		if !ok {
			t.Fatal("nothing stored")
		}
		out := map[string]vocab.Code{}
		for _, m := range cur.Models {
			out[m.ID] = m.Code
		}
		return out
	}
	for _, c := range []struct{ stored, loaded string }{{"9.0.0", ""}, {"", "9.0.0"}} {
		store := &memListings{m: map[string]Listing{}}
		w, _ := NewLister(v.config(), ListOptions{Store: store, Compat: c.stored})
		if _, err := w.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		w.Close()
		v.fail.Store(true)
		got := avail(c.loaded, store)
		v.fail.Store(false)
		gated := vocab.Code("")
		if c.loaded == "" {
			gated = vocab.CodeClientUpgradeRequired
		}
		if got["deepseek-reasoner"] != gated || got["deepseek-v5"] != gated || got["deepseek-odd"] != vocab.CodeModelUnsupported || got["deepseek-embed"] != vocab.CodeModelUnsupported || got["deepseek-v4"] != "" {
			t.Fatalf("stored with %q, loaded with %q: %v", c.stored, c.loaded, got)
		}
	}
}

// rotating is a route config whose key is whatever key holds.
func rotating(base string, rt http.RoundTripper, key *atomic.Value) Config {
	keys := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		return key.Load().(string), name == KeyRef.EnvName()
	}))
	return Config{BaseURL: base + "/anthropic", Secrets: keys, Transport: transport.Over(rt, transport.Options{})}
}

// A warm listing is not served once the key changes: the state is dropped,
// OnChange is told, and the next read uses and is stored under the new key.
func TestListingRebindsOnKeyRotation(t *testing.T) {
	v := newVendor(t, vendorListing)
	var key atomic.Value
	key.Store("sk-key-a")
	store := &memListings{m: map[string]Listing{}}
	changes := make(chan Listing, 4)
	l, _ := NewLister(rotating(v.srv.URL, v.srv.Client().Transport, &key), ListOptions{TTL: time.Hour, Store: store, OnChange: func(got Listing) { changes <- got }})
	defer l.Close()
	if _, err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-changes
	key.Store("sk-key-b")
	if _, ok := l.Current(context.Background()); ok {
		t.Fatal("key A's warm listing was served for key B")
	}
	reads := v.reads.Load()
	l.Touch(context.Background())
	if got := <-changes; len(got.Models) != 0 {
		t.Fatalf("rebinding announced %v", got.Models)
	}
	if got := <-changes; len(got.Models) == 0 {
		t.Fatal("key B's read did not announce its listing")
	}
	v.mu.Lock()
	sent := v.header.Get("x-api-key")
	v.mu.Unlock()
	if v.reads.Load() != reads+1 || sent != "sk-key-b" || len(store.m) != 2 {
		t.Fatalf("reads %d, sent %q, stored scopes %d", v.reads.Load()-reads, sent, len(store.m))
	}
}

// A read in flight across a rotation is stored under the key it was sent with
// and is not served for the new key.
func TestHeldListingKeepsItsKey(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") == "sk-key-a" {
			close(entered)
			<-release
		}
		_, _ = w.Write([]byte(vendorListing))
	}))
	t.Cleanup(srv.Close)
	var key atomic.Value
	key.Store("sk-key-a")
	store := &memListings{m: map[string]Listing{}}
	cfg := rotating(srv.URL, srv.Client().Transport, &key)
	l, _ := NewLister(cfg, ListOptions{Store: store})
	defer l.Close()
	done := make(chan error)
	go func() { _, err := l.Refresh(context.Background()); done <- err }()
	<-entered
	key.Store("sk-key-b")
	l.Current(context.Background())
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Current(context.Background()); ok {
		t.Fatal("key A's listing was served for key B")
	}
	key.Store("sk-key-a")
	if cur, ok := l.Current(context.Background()); !ok || !cur.Stale || len(store.m) != 1 {
		t.Fatalf("key A's listing was not stored under key A: %v %v, scopes %d", ok, cur.Stale, len(store.m))
	}
}

// The runtime admits a model from its registered snapshot, but the adapter
// re-checks the listing bound to the key now in use: after a rotation to a key
// whose stored listing refuses the model, Prepare fails and nothing is sent.
func TestRotationRefusesAtTheRuntime(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			posts.Add(1)
		}
		caps := `"anthropic_messages":{}`
		if r.Header.Get("x-api-key") == "sk-key-b" {
			caps = `"openai_embeddings":{}`
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-chat","api_capabilities":{` + caps + `}}]}`))
	}))
	defer srv.Close()
	var key atomic.Value
	store := &memListings{m: map[string]Listing{}}
	key.Store("sk-key-b")
	b, _ := NewLister(rotating(srv.URL, srv.Client().Transport, &key), ListOptions{Store: store})
	if _, err := b.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.Close()

	key.Store("sk-key-a")
	cfg := rotating(srv.URL, srv.Client().Transport, &key)
	l, _ := NewLister(cfg, ListOptions{TTL: time.Hour, Store: store})
	defer l.Close()
	if _, err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg.Lister = l
	route, err := Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rt := llm.New()
	if _, err := rt.Register("deepseek", route); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Prepare(context.Background(), RouteID, "deepseek-chat", vocab.Controls{}); err != nil {
		t.Fatalf("key A: %v", err)
	}
	key.Store("sk-key-b")
	_, err = rt.Prepare(context.Background(), RouteID, "deepseek-chat", vocab.Controls{})
	var f *vocab.Failure
	if !errors.As(err, &f) || f.Code != vocab.CodeModelUnsupported {
		t.Fatalf("key B: %v, want %s", err, vocab.CodeModelUnsupported)
	}
	if posts.Load() != 0 {
		t.Fatalf("%d requests reached the vendor", posts.Load())
	}
}

// The reverse of TestRotationRefusesAtTheRuntime: the registered snapshot
// refuses the model under key A, but the runtime asks the adapter, so a
// rotation to key B, whose stored listing allows it, admits the model, and an
// on-access refresh that lifts A's refusal admits it without a re-registration.
func TestRefusedSnapshotYieldsToTheCurrentListing(t *testing.T) {
	var allowA atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caps := `"anthropic_messages":{}`
		if r.Header.Get("x-api-key") == "sk-key-a" && !allowA.Load() {
			caps = `"openai_embeddings":{}`
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-chat","api_capabilities":{` + caps + `}}]}`))
	}))
	defer srv.Close()
	var key atomic.Value
	store := &memListings{m: map[string]Listing{}}
	key.Store("sk-key-b")
	b, _ := NewLister(rotating(srv.URL, srv.Client().Transport, &key), ListOptions{Store: store})
	if _, err := b.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.Close()

	var now atomic.Int64
	key.Store("sk-key-a")
	cfg := rotating(srv.URL, srv.Client().Transport, &key)
	l, _ := NewLister(cfg, ListOptions{TTL: time.Minute, Store: store, Now: func() time.Time { return time.Unix(now.Load(), 0) }})
	defer l.Close()
	if _, err := l.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg.Lister = l
	route, err := Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rt := llm.New()
	if _, err := rt.Register("deepseek", route); err != nil {
		t.Fatal(err)
	}
	prepare := func() error {
		_, err := rt.Prepare(context.Background(), RouteID, "deepseek-chat", vocab.Controls{})
		return err
	}
	var f *vocab.Failure
	if err := prepare(); !errors.As(err, &f) || f.Code != vocab.CodeModelUnsupported {
		t.Fatalf("key A: %v, want %s", err, vocab.CodeModelUnsupported)
	}
	key.Store("sk-key-b")
	if err := prepare(); err != nil {
		t.Fatalf("key B's listing allows the model: %v", err)
	}

	key.Store("sk-key-a")
	allowA.Store(true)
	now.Add(120)
	err = prepare() // the access starts the due refresh
	l.Close()       // and joins it
	if err == nil {
		if cur, _ := l.Current(context.Background()); cur.Models[0].Unavailable != "" {
			t.Fatal("admitted before the refresh lifted the refusal")
		}
	}
	if err := prepare(); err != nil {
		t.Fatalf("the refreshed listing allows the model: %v", err)
	}
}
