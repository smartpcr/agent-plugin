package builtin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

const listingKey = "sk-listing-route-dummy"

// listingVendor serves GET /models: one new model and a refused embedded one.
type listingVendor struct {
	srv  *httptest.Server
	down atomic.Bool
	// requests counts every request the vendor received, of any path.
	requests atomic.Int64
	mu       sync.Mutex
	gets     int
}

func newListingVendor(t *testing.T) *listingVendor {
	v := &listingVendor{}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.requests.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method != http.MethodGet || r.URL.Path != "/models" || r.Header.Get("x-api-key") != listingKey {
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		v.mu.Lock()
		v.gets++
		v.mu.Unlock()
		if v.down.Load() {
			http.Error(w, `{"error":{"message":"down","type":"x"}}`, http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"data":[
 {"id":"deepseek-v4","api_capabilities":{"anthropic_messages":{}},"input_modalities":["text","image"],"context_window":131072},
 {"id":"deepseek-reasoner","api_capabilities":{"anthropic_messages":{}},"client_requirements":{"deepseek-harness":{"min_version":"9.0.0"}}}]}`)
	}))
	t.Cleanup(v.srv.Close)
	return v
}

func (v *listingVendor) listings() int { v.mu.Lock(); defer v.mu.Unlock(); return v.gets }

// bootDeepSeek mounts llm.deepseek with cfg over the recording egress, a
// configured sharing gate enabling model-request for the vendor (provided as
// host.sharing provides it once configured), a store holding the key and, when
// db is not nil, storage.db.
func bootDeepSeek(t *testing.T, v *listingVendor, db kv.DB, cfg DeepSeekConfig) (*cordis.Context, *llm.Runtime, error) {
	t.Helper()
	root := testkit.Tree(t)
	rt := llm.New()
	keys := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		return listingKey, name == deepseek.KeyRef.EnvName()
	}))
	gate := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: {Enabled: true, Endpoint: v.srv.URL}}}
	for _, provide := range []func() error{
		func() error { _, err := llm.RuntimeKey.Provide(root, rt); return err },
		func() error { _, err := secret.Key.Provide(root, keys); return err },
		func() error { _, err := egress.Key.Provide(root, egresstest.New(t, v.srv.URL).Service()); return err },
		func() error { _, err := sharing.ConfiguredKey.Provide(root, sharing.New(gate, nil)); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	if db != nil {
		if _, err := kv.DBKey.Provide(root, db); err != nil {
			t.Fatal(err)
		}
	}
	cfg.BaseURL = v.srv.URL + "/anthropic"
	f, err := root.Use(deepSeek, cfg)
	if err == nil {
		err = f.Wait()
	}
	return root, rt, err
}

// The route reads images from the attachment store mounted when they are sent,
// so a store that loads after the route still serves them.
func TestDeepSeekImagesFromALaterStore(t *testing.T) {
	root := testkit.Tree(t)
	images := mountedImages(root)
	if _, err := images(context.Background(), vocab.Image{Ref: "file:none"}); err == nil || !strings.Contains(err.Error(), "no attachment store") {
		t.Fatalf("with no store mounted: %v", err)
	}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := store.SaveFile(context.Background(), "page.png", strings.NewReader("\x89PNG page"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attachments.Key.Provide(root, store); err != nil {
		t.Fatal(err)
	}
	b, err := images(context.Background(), vocab.Image{Ref: ref.Ref.String()})
	if err != nil || string(b) != "\x89PNG page" {
		t.Fatalf("after the store mounted: %q, %v", b, err)
	}
}

// A custom origin is never asked for a listing unless the route is configured
// to follow it, and an unknown setting is refused.
func TestDeepSeekListingOffOnACustomOrigin(t *testing.T) {
	v := newListingVendor(t)
	_, rt, err := bootDeepSeek(t, v, nil, DeepSeekConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Prepare(context.Background(), deepseek.RouteID, "deepseek-chat", vocab.Controls{}); err != nil {
		t.Fatal(err)
	}
	if v.listings() != 0 || !slices.Equal(modelNames(rt.Models(deepseek.RouteID)), modelNames(deepseek.Models)) {
		t.Fatalf("listings %d, models %v", v.listings(), modelNames(rt.Models(deepseek.RouteID)))
	}
	if _, _, err := bootDeepSeek(t, v, nil, DeepSeekConfig{Listing: "always"}); err == nil {
		t.Fatal("an unknown listing setting was accepted")
	}
}

// A followed listing reaches a ModelsChanged consumer with its facts and
// refusals, is kept in storage.db, and serves an offline restart.
func TestDeepSeekListingNotifiesAndSurvivesRestart(t *testing.T) {
	v := newListingVendor(t)
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })

	root, rt, err := bootDeepSeek(t, v, db, DeepSeekConfig{Listing: "follow"})
	if err != nil {
		t.Fatal(err)
	}
	changed := make(chan llm.ModelsUpdate, 4)
	if _, err := llm.ModelsChanged.On(root, func(_ *cordis.Context, u llm.ModelsUpdate) error { changed <- u; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Prepare(context.Background(), deepseek.RouteID, "deepseek-chat", vocab.Controls{}); err != nil {
		t.Fatal(err)
	}
	select {
	case u := <-changed:
		if u.Route != deepseek.RouteID {
			t.Fatalf("update for %q", u.Route)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no ModelsChanged after the listing was read")
	}
	assertListed(t, rt)
	root.Dispose()

	v.down.Store(true)
	_, rt, err = bootDeepSeek(t, v, db, DeepSeekConfig{Listing: "follow"})
	if err != nil {
		t.Fatal(err)
	}
	assertListed(t, rt)
}

func assertListed(t *testing.T, rt *llm.Runtime) {
	t.Helper()
	ms := rt.Models(deepseek.RouteID)
	i := slices.IndexFunc(ms, func(m llm.Model) bool { return m.Name == "deepseek-v4" })
	if i < 0 || ms[i].ContextWindow != 131072 {
		t.Fatalf("the listed model or its facts are missing: %+v", ms)
	}
	if _, err := rt.Prepare(context.Background(), deepseek.RouteID, "deepseek-v4", vocab.Controls{}); err != nil {
		t.Fatalf("listed model: %v", err)
	}
	_, err := rt.Prepare(context.Background(), deepseek.RouteID, "deepseek-reasoner", vocab.Controls{})
	var f *vocab.Failure
	if !errors.As(err, &f) || f.Code != vocab.CodeClientUpgradeRequired {
		t.Fatalf("refused embedded model: %v", err)
	}
}

func modelNames(ms []llm.Model) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Name
	}
	return out
}

// The mounted route names its API key for the request header. A route
// configured with the "account" credential kind, withdrawn by DH-ADR-41, does
// not mount: the error names the kind and the vendor records no request, even
// with the listing followed. An unknown kind does not mount either.
func TestDeepSeekCredentialKinds(t *testing.T) {
	v := newListingVendor(t)
	ctx := context.Background()
	_, rt, err := bootDeepSeek(t, v, nil, DeepSeekConfig{Credential: "api-key"})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := rt.Credential(ctx, deepseek.RouteID); !ok || c != (vocab.Credential{Kind: "api-key", Ref: deepseek.KeyRef.String(), Origin: v.srv.URL}) {
		t.Fatalf("api-key route names %+v, %v", c, ok)
	}
	before := v.requests.Load()
	_, rt, err = bootDeepSeek(t, v, nil, DeepSeekConfig{Credential: "account", Listing: "follow"})
	if err == nil || !strings.Contains(err.Error(), `"account"`) || !strings.Contains(err.Error(), "withdrawn") {
		t.Fatalf("an account route mounted or was refused without naming the kind: %v", err)
	}
	if _, ok := rt.Credential(ctx, deepseek.RouteID); ok {
		t.Fatal("the refused account route was registered")
	}
	if n := v.requests.Load() - before; n != 0 {
		t.Fatalf("the vendor recorded %d requests for a refused account route", n)
	}
	if _, _, err := bootDeepSeek(t, v, nil, DeepSeekConfig{Credential: "password"}); err == nil {
		t.Fatal("an unknown credential kind mounted")
	}
}
