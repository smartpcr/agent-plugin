//go:build dsh_azure

package azureentra_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	r := route(t, azureentra.Config{Endpoint: az.srv.URL, Dir: t.TempDir(), AuthClient: cc.EntraClient()}, http.DefaultTransport)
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
			Identity: azureentra.Identity{Kind: kind}, AuthClient: cc.EntraClient()}, tr)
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
	var wg sync.WaitGroup
	for range 4 {
		r := route(t, azureentra.Config{Endpoint: az.srv.URL, Dir: dir, AuthClient: cc.EntraClient()}, http.DefaultTransport)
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

// Scenario (M5-TC-14, service:dsh-process): two tagged processes on one home
// refresh at once; the authority sees one token request and both use its token.
func TestEntraRefreshOnceAcrossProcesses(t *testing.T) {
	if os.Getenv("DSH_AZURE_CHILD") != "" {
		child(t)
		return
	}
	cc := cloudcred.New(t, cloudcred.Options{})
	az := newFakeAzure(t)
	home := t.TempDir()
	ca := filepath.Join(home, "entra-ca.pem")
	if err := os.WriteFile(ca, cc.EntraCertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(home, "go")
	env := append(os.Environ(), "DSH_AZURE_CHILD=1", "DSH_AZURE_HOME="+filepath.Join(home, "secrets"), "DSH_AZURE_CA="+ca,
		"DSH_AZURE_GATE="+gate, "DSH_AZURE_ENDPOINT="+az.srv.URL, "AZURE_AUTHORITY_HOST="+cc.EntraURL()+"/",
		"AZURE_TENANT_ID="+tenant, "AZURE_CLIENT_ID=cloudcred-client", "AZURE_CLIENT_SECRET=cloudcred-secret")
	var cmds []*exec.Cmd
	for range 2 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestEntraRefreshOnceAcrossProcesses$", "-test.v")
		cmd.Env = env
		out := &strings.Builder{}
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if t.Failed() {
				t.Log(out.String())
			}
		})
		cmds = append(cmds, cmd)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Errorf("child: %v", err)
		}
	}
	_, tokens := az.seen()
	issued := cc.EntraTokens()
	if cc.Requests(cloudcred.Entra) != 1 || len(tokens) != 2 || tokens[0] != issued[0] || tokens[1] != issued[0] {
		t.Fatalf("Entra requests %d, issued %v; model saw %v; want one token used twice", cc.Requests(cloudcred.Entra), issued, tokens)
	}
}

// child runs one turn once the parent opens the gate, so both refresh at once.
func child(t *testing.T) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(must(os.ReadFile(os.Getenv("DSH_AZURE_CA")))) {
		t.Fatal("no CA")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(os.Getenv("DSH_AZURE_GATE")); err == nil || time.Now().After(deadline) {
			break
		}
	}
	r := route(t, azureentra.Config{Endpoint: os.Getenv("DSH_AZURE_ENDPOINT"), Dir: os.Getenv("DSH_AZURE_HOME"), AuthClient: client}, http.DefaultTransport)
	if text, err := run(t, r, request(t)); err != nil || text != "ok" {
		t.Fatalf("turn = %q, %v", text, err)
	}
}
