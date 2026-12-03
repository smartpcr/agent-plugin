package deepseek

import (
	"context"
	"encoding/json"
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
  "client_requirements":{"deepseek-harness":{"min_version":"1.2"}}},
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
	}{{"", false}, {"1.1.9", false}, {"1.2", true}, {"1.10", true}, {"x.2", false}} {
		got, err := ParseListing([]byte(vendorListing), tc.compat)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(got.Models, func(m Listed) bool { return m.ID == "deepseek-v5" })
		if (got.Models[i].Unavailable == "") != tc.ok {
			t.Errorf("compat %q: unavailable %q", tc.compat, got.Models[i].Unavailable)
		}
		if slices.Contains(names(ListedModels(got)), "deepseek-v5") != tc.ok {
			t.Errorf("compat %q: route models %v", tc.compat, names(ListedModels(got)))
		}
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

	l.Touch()
	if _, err := l.Refresh(context.Background()); err != nil || v.reads.Load() != 1 {
		t.Fatalf("within the TTL: %v, reads %d", err, v.reads.Load())
	}
	now.Add(61)
	v.fail.Store(true)
	stale, err := l.Refresh(context.Background())
	if err == nil || !stale.Stale || len(stale.Models) != len(got.Models) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("failed refresh: %v stale=%v", err, stale.Stale)
	}
	l.Touch()
	if v.reads.Load() != 2 {
		t.Fatalf("a closed lister read: %d", v.reads.Load())
	}

	down, _ := NewLister(v.config(), ListOptions{TTL: time.Minute, Now: clock})
	if _, err := down.Refresh(context.Background()); err == nil {
		t.Fatal("a down vendor listed")
	}
	down.Touch()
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
