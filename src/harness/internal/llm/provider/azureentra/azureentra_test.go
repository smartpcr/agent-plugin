//go:build dsh_azure

package azureentra_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/azureentra"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/cloudcred"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	tenant     = "cloudcred-tenant"
	deployment = "gpt-dep"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func request(t *testing.T) session.Request {
	t.Helper()
	ctx := context.Background()
	svc := session.NewService(testkit.Tree(t), memstore.New(), session.Config{})
	h := must(svc.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(ctx) })
	user := must(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello")))
	must(h.AppendGroup(ctx, []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "azure-entra"})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
	}))
	return must(h.NextRequest())
}

// identityEnv points the client-secret identity at a service principal the fake
// authority accepts, or clears it when on is false.
func identityEnv(t *testing.T, on bool) {
	v := map[string]string{"AZURE_TENANT_ID": tenant, "AZURE_CLIENT_ID": "cloudcred-client", "AZURE_CLIENT_SECRET": "cloudcred-secret"}
	for k, s := range v {
		if !on {
			s = ""
		}
		t.Setenv(k, s)
	}
}

// fakeAzure is an Azure OpenAI resource that records each request's path and
// bearer token and streams a one-text Chat Completions reply.
type fakeAzure struct {
	srv *httptest.Server

	mu     sync.Mutex
	paths  []string
	tokens []string
}

func newFakeAzure(t *testing.T) *fakeAzure {
	f := &fakeAzure{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path+"?"+r.URL.RawQuery)
		f.tokens = append(f.tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}`+"\n\n"+
			`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`+"\n\n"+
			"data: [DONE]\n\n")
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAzure) seen() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...), append([]string(nil), f.tokens...)
}

func route(t *testing.T, cfg azureentra.Config, rt http.RoundTripper) llm.Route {
	t.Helper()
	cfg.Transport = transport.Over(rt, transport.Options{})
	cfg.Models = []llm.Model{{Name: deployment}}
	return must(azureentra.Route(cfg))
}

func run(t *testing.T, r llm.Route, req session.Request) (string, error) {
	t.Helper()
	call := must(r.Adapter.Prepare(context.Background(), r.ID, deployment, vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 64}}))
	var text strings.Builder
	for ch, err := range call.Attempt(context.Background(), req) {
		if err != nil {
			return text.String(), err
		}
		if d, ok := ch.(vocab.TextDelta); ok {
			text.WriteString(d.Text)
		}
	}
	return text.String(), nil
}

// Scenario (M5-TC-14): an Entra-authenticated turn streams through the Chat
// Completions driver; the token is requested once and reused.
func TestEntraTurn(t *testing.T) {
	cc := cloudcred.New(t, cloudcred.Options{})
	t.Setenv("AZURE_AUTHORITY_HOST", cc.EntraURL()+"/")
	identityEnv(t, true)
	az := newFakeAzure(t)
	chain := cc.Chain(t, "llm.azure-entra", []string{cc.EntraURL(), az.srv.URL}, cc.EntraURL())
	r := route(t, azureentra.Config{Endpoint: az.srv.URL, Dir: t.TempDir(), Chain: chain.Creds}, chain.Model(t, "llm.azure-entra", az.srv.URL))
	req := request(t)
	for range 2 {
		if text, err := run(t, r, req); err != nil || text != "ok" {
			t.Fatalf("turn = %q, %v; want ok", text, err)
		}
	}
	paths, tokens := az.seen()
	issued := cc.EntraTokens()
	if len(issued) != 1 || cc.Requests(cloudcred.Entra) != 1 {
		t.Fatalf("Entra issued %d tokens on %d requests; want 1", len(issued), cc.Requests(cloudcred.Entra))
	}
	model := 0
	for _, o := range chain.Observed() {
		switch o {
		case az.srv.URL:
			model++
		case cc.EntraURL():
		default:
			t.Errorf("egress observed a request to %s, want only %s and %s", o, cc.EntraURL(), az.srv.URL)
		}
	}
	if model != len(paths) || len(paths) != 2 {
		t.Errorf("egress observed %d model requests, the deployment received %d; want both turns' 2", model, len(paths))
	}
	authority := cc.AuthorityRequests()
	if got := chain.ObservedRequests(cc.EntraURL()); !slices.Equal(got, authority) {
		t.Errorf("egress observed authority requests %q, the authority received %q; want the same", got, authority)
	}
	exchanges := 0
	for _, a := range authority {
		if a == "POST /"+tenant+"/oauth2/v2.0/token" {
			exchanges++
		}
	}
	if exchanges != 1 || exchanges != cc.Requests(cloudcred.Entra) {
		t.Errorf("authority requests %q hold %d token exchanges, the authority counted %d; want exactly 1", authority, exchanges, cc.Requests(cloudcred.Entra))
	}
	if h := chain.Handed("llm.azure-entra"); len(h) != 1 || h[0].Kind != "model-request" || h[0].Destination != cc.EntraURL() {
		t.Errorf("Handed = %+v, want one model-request client to %s", h, cc.EntraURL())
	}
	want := "/openai/deployments/" + deployment + "/chat/completions?api-version=" + azureentra.ChatAPIVersion
	for i := range paths {
		if paths[i] != want || tokens[i] != issued[0] {
			t.Errorf("request %d: %s with token %q; want %s with %q", i, paths[i], tokens[i], want, issued[0])
		}
	}
}

type trap struct{ n atomic.Int32 }

func (r *trap) RoundTrip(*http.Request) (*http.Response, error) {
	r.n.Add(1)
	return nil, errors.New("trap: no request may be sent")
}

// Scenario (M5-TC-14): with no identity the turn fails llm/missing-credential and
// neither the authority nor the model endpoint sees a request.
func TestMissingCredentialBeforeIO(t *testing.T) {
	cc := cloudcred.New(t, cloudcred.Options{})
	t.Setenv("AZURE_AUTHORITY_HOST", cc.EntraURL()+"/")
	identityEnv(t, false)
	tr := &trap{}
	for _, kind := range []string{azureentra.ClientSecret, azureentra.ClientCertificate, azureentra.WorkloadIdentity} {
		t.Setenv("AZURE_CLIENT_CERTIFICATE_PATH", "")
		t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
		r := route(t, azureentra.Config{Endpoint: "https://res.openai.azure.com", Dir: t.TempDir(),
			Identity: azureentra.Identity{Kind: kind}, Chain: cc.Chain(t, "llm.azure-entra", []string{cc.EntraURL()}, cc.EntraURL()).Creds}, tr)
		_, err := run(t, r, request(t))
		var f *vocab.Failure
		if !errors.As(err, &f) || f.Code != vocab.CodeMissingCredential {
			t.Errorf("%s: err = %v; want %s", kind, err, vocab.CodeMissingCredential)
		}
	}
	if tr.n.Load() != 0 || cc.Requests(cloudcred.Entra) != 0 {
		t.Fatalf("model requests %d, Entra requests %d; want none", tr.n.Load(), cc.Requests(cloudcred.Entra))
	}
}

// A credential that could reach the authority outside egress never acquires a
// token (P-60): azure-cli is refused before az runs, a route with no credential
// origin and one whose authority origin the gate does not list are refused
// before any request, and neither the authority nor egress sees one.
func TestCredentialOutsideEgressRefused(t *testing.T) {
	cc := cloudcred.New(t, cloudcred.Options{})
	t.Setenv("AZURE_AUTHORITY_HOST", cc.EntraURL()+"/")
	identityEnv(t, true)
	t.Setenv("PATH", t.TempDir())
	listed := cc.Chain(t, "llm.azure-entra", []string{cc.EntraURL()}, cc.EntraURL())
	unlisted := cc.Chain(t, "llm.azure-entra", nil, cc.EntraURL())
	tr := &trap{}
	for name, c := range map[string]struct {
		cfg  azureentra.Config
		want string
	}{
		"azure-cli":            {azureentra.Config{Identity: azureentra.Identity{Kind: azureentra.AzureCLI}, Chain: listed.Creds}, string(vocab.CodeMissingCredential)},
		"no credential origin": {azureentra.Config{}, string(vocab.CodeMissingCredential)},
		"unlisted authority":   {azureentra.Config{Chain: unlisted.Creds}, string(sharing.ReasonOriginNotAllowed)},
	} {
		c.cfg.Endpoint, c.cfg.Dir = "https://res.openai.azure.com", t.TempDir()
		_, err := run(t, route(t, c.cfg, tr), request(t))
		got := string(herr.Kind(err))
		if f := (*vocab.Failure)(nil); got == "" && errors.As(err, &f) {
			got = string(f.Code)
		}
		if got != c.want {
			t.Errorf("%s: err = %v; want %s", name, err, c.want)
		}
	}
	if tr.n.Load() != 0 || cc.Requests(cloudcred.Entra) != 0 || len(listed.Observed())+len(unlisted.Observed()) != 0 {
		t.Fatalf("model %d, Entra %d, observed %q %q; want none", tr.n.Load(), cc.Requests(cloudcred.Entra), listed.Observed(), unlisted.Observed())
	}
}

// A fresh token, in memory or shared, is not used once the gate stops listing
// the authority: the route refuses as a cold cache does, before any request.
func TestWarmCacheRefusedAfterWithdrawal(t *testing.T) {
	cc := cloudcred.New(t, cloudcred.Options{})
	t.Setenv("AZURE_AUTHORITY_HOST", cc.EntraURL()+"/")
	identityEnv(t, true)
	az := newFakeAzure(t)
	dir := t.TempDir()
	chain := cc.Chain(t, "llm.azure-entra", []string{cc.EntraURL()}, cc.EntraURL())
	cfg := azureentra.Config{Endpoint: az.srv.URL, Dir: dir, Chain: chain.Creds}
	warm := route(t, cfg, http.DefaultTransport)
	req := request(t)
	if text, err := run(t, warm, req); err != nil || text != "ok" {
		t.Fatalf("turn = %q, %v; want ok", text, err)
	}
	// The authority leaves the list: the process's token and the shared one are
	// both still fresh, and both are refused as a cold cache is.
	chain.Gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.ModelRequest: {Enabled: true, Endpoint: "https://model.invalid"}}})
	for name, r := range map[string]llm.Route{"in-memory token": warm, "shared token": route(t, cfg, http.DefaultTransport)} {
		if _, err := run(t, r, req); herr.Kind(err) != sharing.ReasonOriginNotAllowed {
			t.Errorf("%s: err = %v; want %s", name, err, sharing.ReasonOriginNotAllowed)
		}
	}
	if paths, _ := az.seen(); len(paths) != 1 || cc.Requests(cloudcred.Entra) != 1 {
		t.Fatalf("deployment %d, Entra %d requests; want only the first turn's 1 and 1", len(paths), cc.Requests(cloudcred.Entra))
	}
}

// An expired shared token is refreshed once by routes that want it at once.
func TestExpiredTokenRefreshedOnce(t *testing.T) {
	cc := cloudcred.New(t, cloudcred.Options{})
	t.Setenv("AZURE_AUTHORITY_HOST", cc.EntraURL()+"/")
	identityEnv(t, true)
	az := newFakeAzure(t)
	dir := t.TempDir()
	stale, _ := json.Marshal(map[string]any{"token": "expired", "expiresOn": time.Now().Add(-time.Minute)})
	if err := os.WriteFile(azureentra.TokenPath(dir, azureentra.Identity{}), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	req := request(t)
	chain := cc.Chain(t, "llm.azure-entra", []string{cc.EntraURL()}, cc.EntraURL())
	var wg sync.WaitGroup
	for range 4 {
		r := route(t, azureentra.Config{Endpoint: az.srv.URL, Dir: dir, Chain: chain.Creds}, http.DefaultTransport)
		wg.Go(func() {
			if _, err := run(t, r, req); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	_, tokens := az.seen()
	issued := cc.EntraTokens()
	if len(issued) != 1 {
		t.Fatalf("Entra issued %d tokens; want 1", len(issued))
	}
	for i, tok := range tokens {
		if tok != issued[0] {
			t.Errorf("request %d used %q; want %q", i, tok, issued[0])
		}
	}
}

// A managed identity with no configured client id takes AZURE_CLIENT_ID as its
// user-assigned identity: the token is asked for that identity and kept under it.
func TestManagedIdentityResolvesClientIDFromEnv(t *testing.T) {
	identityEnv(t, false)
	t.Setenv("AZURE_CLIENT_ID", "mi-client")
	for _, k := range []string{"IDENTITY_SERVER_THUMBPRINT", "MSI_ENDPOINT", "IMDS_ENDPOINT", "MSI_SECRET"} {
		t.Setenv(k, "")
	}
	var mu sync.Mutex
	var asked []string
	mi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query().Get("client_id"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"mi-token","expires_on":"%d","resource":"https://cognitiveservices.azure.com","token_type":"Bearer"}`, time.Now().Add(time.Hour).Unix())
	}))
	t.Cleanup(mi.Close)
	t.Setenv("IDENTITY_ENDPOINT", mi.URL)
	t.Setenv("IDENTITY_HEADER", "cloudcred-header")
	az := newFakeAzure(t)
	dir := t.TempDir()
	chain := cloudcred.NewChain(t, "llm.azure-entra", "", []string{mi.URL}, mi.URL)
	r := route(t, azureentra.Config{Endpoint: az.srv.URL, Dir: dir, Identity: azureentra.Identity{Kind: azureentra.ManagedIdentity}, Chain: chain.Creds}, http.DefaultTransport)
	if text, err := run(t, r, request(t)); err != nil || text != "ok" {
		t.Fatalf("turn = %q, %v; want ok", text, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0] != "mi-client" {
		t.Fatalf("managed identity asked for client ids %q; want [mi-client]", asked)
	}
	if _, err := os.Stat(azureentra.TokenPath(dir, azureentra.Identity{Kind: azureentra.ManagedIdentity, ClientID: "mi-client"})); err != nil {
		t.Fatalf("token not kept under the resolved identity: %v", err)
	}
}

// A model error that echoes the bearer token and the client secret reaches the
// caller with both masked.
func TestFailuresMaskCredentials(t *testing.T) {
	cc := cloudcred.New(t, cloudcred.Options{})
	t.Setenv("AZURE_AUTHORITY_HOST", cc.EntraURL()+"/")
	identityEnv(t, true)
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req-"+tok)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":"token %s of secret cloudcred-secret is refused"}}`, tok)
	}))
	t.Cleanup(echo.Close)
	r := route(t, azureentra.Config{Endpoint: echo.URL, Dir: t.TempDir(), Chain: cc.Chain(t, "llm.azure-entra", []string{cc.EntraURL()}, cc.EntraURL()).Creds}, http.DefaultTransport)
	_, err := run(t, r, request(t))
	var f *vocab.Failure
	if !errors.As(err, &f) {
		t.Fatalf("err = %v; want a failure", err)
	}
	issued := cc.EntraTokens()
	if len(issued) != 1 || strings.Contains(f.Error()+f.RequestID, issued[0]) || strings.Contains(f.Error(), "cloudcred-secret") || !strings.Contains(f.Message, secret.Redacted) {
		t.Fatalf("failure %q (request %q); want the token and the secret masked", f.Message, f.RequestID)
	}
}
