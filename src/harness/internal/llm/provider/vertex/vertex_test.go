//go:build dsh_vertex

package vertex_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/vertex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/cloudcred"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

const (
	project  = "cloudcred-project"
	location = "us-central1"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// request is a one-user-message request on a fresh session of a kit tree.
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
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "vertex"})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
	}))
	return must(h.NextRequest())
}

// emptyADC clears every source of the application-default credentials: no
// credential file, no gcloud well-known file, no metadata host.
func emptyADC(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GCE_METADATA_HOST", "")
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
	t.Setenv("CLOUDSDK_CONFIG", filepath.Join(dir, "gcloud"))
}

// trap counts the requests that reach it and answers none.
type trap struct{ n atomic.Int32 }

func (r *trap) RoundTrip(*http.Request) (*http.Response, error) {
	r.n.Add(1)
	return nil, errors.New("trap: no request may be sent")
}

// noTokens is an empty chain's token source.
type noTokens struct{}

func (noTokens) Token() (*oauth2.Token, error) {
	return nil, errors.New("no application-default credentials")
}

func route(t *testing.T, cfg vertex.Config, rt http.RoundTripper) llm.Route {
	t.Helper()
	cfg.Project, cfg.Location = project, location
	cfg.Transport = transport.Over(rt, transport.Options{})
	cfg.Models = []llm.Model{{Name: "m"}}
	r, err := vertex.Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// run is one attempt's text, finish and error.
func run(t *testing.T, r llm.Route, req session.Request) (string, vocab.Finish, error) {
	t.Helper()
	return runCtx(t, context.Background(), r, req)
}

func runCtx(t *testing.T, ctx context.Context, r llm.Route, req session.Request) (string, vocab.Finish, error) {
	t.Helper()
	call, err := r.Adapter.Prepare(ctx, r.ID, "m", vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 64}})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var fin vocab.Finish
	for ch, err := range call.Attempt(ctx, req) {
		if err != nil {
			return text.String(), fin, err
		}
		switch c := ch.(type) {
		case vocab.TextDelta:
			text.WriteString(c.Text)
		case vocab.Finish:
			fin = c
		}
	}
	return text.String(), fin, nil
}

// fakeVertex is a Vertex endpoint that records each request's path and bearer
// token and streams a one-text reply in the wire's framing.
type fakeVertex struct {
	srv *httptest.Server

	mu     sync.Mutex
	paths  []string
	tokens []string
	bodies []string
}

func newFakeVertex(t *testing.T, reply string) *fakeVertex {
	f := &fakeVertex{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path+"?"+r.URL.RawQuery)
		f.tokens = append(f.tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		f.bodies = append(f.bodies, string(body))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasSuffix(r.URL.Path, ":streamRawPredict") {
			for _, ev := range [][2]string{
				{"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"usage":{"input_tokens":3,"output_tokens":0}}}`},
				{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
				{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + reply + `"}}`},
				{"content_block_stop", `{"type":"content_block_stop","index":0}`},
				{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`},
				{"message_stop", `{"type":"message_stop"}`},
			} {
				_, _ = io.WriteString(w, "event: "+ev[0]+"\ndata: "+ev[1]+"\n\n")
			}
			return
		}
		_, _ = io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"`+reply+`"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2}}`+"\n\n")
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// With no credentials file the attempt fails llm/missing-credential naming the
// metadata server source as unsupported, even with GCE_METADATA_HOST pointed at
// cloudcred: neither the metadata server, egress nor the model endpoint sees a
// request (P-60).
func TestMetadataSourceRefusedBeforeIO(t *testing.T) {
	emptyADC(t)
	srv := cloudcred.New(t, cloudcred.Options{})
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(srv.URL(), "http://"))
	chain := srv.Chain(t, "llm.vertex", []string{srv.URL()}, srv.URL())
	tr := &trap{}
	_, _, err := run(t, route(t, vertex.Config{Chain: chain.Creds}, tr), request(t))
	var f *vocab.Failure
	if !errors.As(err, &f) || f.Code != vocab.CodeMissingCredential || !strings.Contains(f.Message, "metadata server source is not supported") {
		t.Fatalf("attempt error = %v, want %s naming the metadata source", err, vocab.CodeMissingCredential)
	}
	if n := srv.Requests(cloudcred.Google); n != 0 || tr.n.Load() != 0 || len(chain.Observed()) != 0 {
		t.Fatalf("metadata %d, model %d, observed %q; want none", n, tr.n.Load(), chain.Observed())
	}
}

// The Messages driver posts to streamRawPredict with anthropic_version in the body
// and no model field, and decodes the Messages stream.
func TestMessagesDriverTurn(t *testing.T) {
	fake := newFakeVertex(t, "claude ok")
	r := route(t, vertex.Config{Wire: llm.WireAnthropic, Endpoint: fake.srv.URL + "/v1",
		Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "static"})}, http.DefaultTransport)
	text, fin, err := run(t, r, request(t))
	if err != nil {
		t.Fatalf("attempt: %v", err)
	}
	if text != "claude ok" || fin.Failure != nil {
		t.Fatalf("reply %q, finish %+v; want the scripted reply", text, fin)
	}
	want := "/v1/projects/" + project + "/locations/" + location + "/publishers/anthropic/models/m:streamRawPredict?"
	if len(fake.paths) != 1 || fake.paths[0] != want || fake.tokens[0] != "static" {
		t.Fatalf("paths %q, tokens %q; want %q with the static token", fake.paths, fake.tokens, want)
	}
	if b := fake.bodies[0]; !strings.Contains(b, `"anthropic_version":"`+vertex.AnthropicVersion+`"`) || strings.Contains(b, `"model"`) {
		t.Fatalf("body = %s, want anthropic_version and no model", b)
	}
}

// A Messages turn through the runtime with empty controls gets the route's
// positive max_tokens: the Messages body refuses a zero one (the headless CLI
// passes no controls). The Gemini route keeps no default.
func TestRuntimeMessagesTurnWithEmptyControls(t *testing.T) {
	fake := newFakeVertex(t, "defaults ok")
	r := route(t, vertex.Config{Wire: llm.WireAnthropic, Endpoint: fake.srv.URL + "/v1",
		Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "static"})}, http.DefaultTransport)
	if r.Defaults.MaxOutputTokens != vertex.DefaultMaxTokens {
		t.Fatalf("Messages Defaults.MaxOutputTokens = %d, want %d", r.Defaults.MaxOutputTokens, vertex.DefaultMaxTokens)
	}
	if g := route(t, vertex.Config{Tokens: noTokens{}}, &trap{}); g.Defaults.MaxOutputTokens != 0 {
		t.Fatalf("Gemini Defaults.MaxOutputTokens = %d, want 0", g.Defaults.MaxOutputTokens)
	}
	rt := llm.New()
	if _, err := rt.Register("vertex-test", r); err != nil {
		t.Fatal(err)
	}
	p, err := rt.Prepare(context.Background(), r.ID, "m", vocab.Controls{})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var fin vocab.Finish
	for ch := range p.Stream(context.Background(), request(t), nil) {
		switch c := ch.(type) {
		case vocab.TextDelta:
			text.WriteString(c.Text)
		case vocab.Finish:
			fin = c
		}
	}
	if text.String() != "defaults ok" || fin.Failure != nil || fin.Reason != vocab.FinishStop {
		t.Fatalf("reply %q, finish %+v; want the scripted reply and a stop", text.String(), fin)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := fmt.Sprintf(`"max_tokens":%d`, vertex.DefaultMaxTokens); len(fake.bodies) != 1 || !strings.Contains(fake.bodies[0], want) {
		t.Fatalf("bodies %q, want one holding %s", fake.bodies, want)
	}
}

// With no credential, from an empty token source or from no application-default
// credentials at all, the attempt fails llm/missing-credential and the trap saw
// zero requests (DH-LIB-GOOGLEADC-R1).
func TestMissingCredentialFailsBeforeIO(t *testing.T) {
	emptyADC(t)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
	for name, cfg := range map[string]vertex.Config{
		"empty token source": {Tokens: noTokens{}},
		"no ADC file":        {},
	} {
		t.Run(name, func(t *testing.T) {
			tr := &trap{}
			_, _, err := run(t, route(t, cfg, tr), request(t))
			var f *vocab.Failure
			if !errors.As(err, &f) || f.Code != vocab.CodeMissingCredential {
				t.Fatalf("attempt error = %v, want %s", err, vocab.CodeMissingCredential)
			}
			if n := tr.n.Load(); n != 0 {
				t.Fatalf("the trap saw %d requests, want 0", n)
			}
		})
	}
}

// Error responses classify with the wire's table.
func TestErrorsClassify(t *testing.T) {
	gem := vertex.ErrorFailure(llm.WireGemini)(429, http.Header{}, []byte(`{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`))
	msg := vertex.ErrorFailure(llm.WireAnthropic)(401, http.Header{}, []byte(`{"type":"error","error":{"type":"authentication_error","message":"bad"}}`))
	if gem.Code != vocab.CodeRateLimit || msg.Code != vocab.CodeAuth || !strings.HasPrefix(gem.Message, "vertex: ") {
		t.Fatalf("classified %+v and %+v; want %s and %s labelled vertex", gem, msg, vocab.CodeRateLimit, vocab.CodeAuth)
	}
}

// A file-backed source (an authorized_user GOOGLE_APPLICATION_CREDENTIALS file)
// found on an attempt whose context then ends still refreshes its token on the
// next attempt: the kept source does not hold the first attempt's cancellation.
func TestADCFileRefreshOutlivesFirstAttempt(t *testing.T) {
	emptyADC(t)
	var issued atomic.Int32
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := issued.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// expires_in 1 is inside oauth2's expiry margin: every Token() refreshes.
		_, _ = fmt.Fprintf(w, `{"access_token":"file-token-%d","expires_in":1,"token_type":"Bearer"}`, n)
	}))
	t.Cleanup(tokens.Close)
	adc := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(adc, []byte(`{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r","token_uri":"`+tokens.URL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adc)
	fake := newFakeVertex(t, "vertex ok")
	chain := cloudcred.NewChain(t, "llm.vertex", "", []string{tokens.URL}, tokens.URL)
	r := route(t, vertex.Config{Endpoint: fake.srv.URL + "/v1", Chain: chain.Creds}, http.DefaultTransport)
	first, cancel := context.WithCancel(context.Background())
	if _, _, err := runCtx(t, first, r, request(t)); err != nil {
		t.Fatalf("first attempt: %v", err)
	}
	cancel()
	if text, _, err := run(t, r, request(t)); err != nil || text != "vertex ok" {
		t.Fatalf("second attempt = %q, %v; want the reply on a refreshed token", text, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if issued.Load() != 2 || len(fake.tokens) != 2 || fake.tokens[0] != "file-token-1" || fake.tokens[1] != "file-token-2" {
		t.Fatalf("token requests %d, bearer tokens %q; want file-token-1 then file-token-2", issued.Load(), fake.tokens)
	}
	if got := chain.Observed(); len(got) != 2 || got[0] != tokens.URL || got[1] != tokens.URL {
		t.Fatalf("egress observed %q, want both token requests to %s", got, tokens.URL)
	}
	if h := chain.Handed("llm.vertex"); len(h) != 1 || h[0].Kind != "model-request" || h[0].Destination != tokens.URL {
		t.Fatalf("Handed = %+v, want one model-request client to %s", h, tokens.URL)
	}
}

// A service_account file signs a JWT and exchanges it at its token_uri through
// the chain's egress client; the turn carries the issued token.
func TestServiceAccountJWTExchange(t *testing.T) {
	emptyADC(t)
	key := must(rsa.GenerateKey(rand.Reader, 2048))
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: must(x509.MarshalPKCS8PrivateKey(key))})
	var grants atomic.Int32
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ParseForm() != nil || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			http.Error(w, "want a jwt-bearer grant", http.StatusBadRequest)
			return
		}
		parts := strings.Split(r.Form.Get("assertion"), ".")
		if len(parts) != 3 {
			http.Error(w, "want a signed JWT", http.StatusBadRequest)
			return
		}
		sig := must(base64.RawURLEncoding.DecodeString(parts[2]))
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
			http.Error(w, "bad signature", http.StatusBadRequest)
			return
		}
		grants.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"sa-token","expires_in":3600,"token_type":"Bearer"}`)
	}))
	t.Cleanup(tokens.Close)
	file := must(json.Marshal(map[string]string{
		"type": "service_account", "project_id": "p", "private_key_id": "k1", "private_key": string(pemKey),
		"client_email": "sa@p.iam.gserviceaccount.com", "client_id": "1", "token_uri": tokens.URL + "/token",
	}))
	adc := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(adc, file, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adc)
	fake := newFakeVertex(t, "vertex ok")
	chain := cloudcred.NewChain(t, "llm.vertex", "", []string{tokens.URL, fake.srv.URL}, tokens.URL)
	r := route(t, vertex.Config{Endpoint: fake.srv.URL + "/v1", Chain: chain.Creds}, chain.Model(t, "llm.vertex", fake.srv.URL))
	if text, _, err := run(t, r, request(t)); err != nil || text != "vertex ok" {
		t.Fatalf("turn = %q, %v; want the reply", text, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if grants.Load() != 1 || len(fake.tokens) != 1 || fake.tokens[0] != "sa-token" {
		t.Fatalf("grants %d, bearer tokens %q; want one exchange and sa-token", grants.Load(), fake.tokens)
	}
	// Every request either server received, the exchange and the model request,
	// passed egress's Observe hook, and egress observed nothing else.
	want := []string{"POST /token", "POST " + strings.SplitN(fake.paths[0], "?", 2)[0]}
	got := append(chain.ObservedRequests(tokens.URL), chain.ObservedRequests(fake.srv.URL)...)
	if !slices.Equal(got, want) || len(chain.Observed()) != len(want) {
		t.Fatalf("egress observed %q (%q), want exactly %q", got, chain.Observed(), want)
	}
	if h := chain.Handed("llm.vertex"); len(h) != 1 || h[0].Kind != "model-request" || h[0].Destination != tokens.URL {
		t.Fatalf("Handed = %+v, want one model-request client to %s", h, tokens.URL)
	}
}

// An attempt whose context ends while the token endpoint has not answered
// returns at once with the context's cause and sends no model request; the
// refresh it left finishes and the next attempt uses its token.
func TestTokenWaitBoundedByAttempt(t *testing.T) {
	emptyADC(t)
	release := make(chan struct{})
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"slow-token","expires_in":3600,"token_type":"Bearer"}`)
	}))
	t.Cleanup(tokens.Close)
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	adc := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(adc, []byte(`{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r","token_uri":"`+tokens.URL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adc)
	fake := newFakeVertex(t, "vertex ok")
	chain := cloudcred.NewChain(t, "llm.vertex", "", []string{tokens.URL}, tokens.URL)
	r := route(t, vertex.Config{Endpoint: fake.srv.URL + "/v1", Chain: chain.Creds}, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := runCtx(t, ctx, r, request(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("attempt error = %v, want the deadline", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the attempt waited %s for the token", d)
	}
	unblock()
	if text, _, err := run(t, r, request(t)); err != nil || text != "vertex ok" {
		t.Fatalf("second attempt = %q, %v; want the reply", text, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.tokens) != 1 || fake.tokens[0] != "slow-token" {
		t.Fatalf("bearer tokens %q, want one slow-token request", fake.tokens)
	}
}

// stalledTokens is a token endpoint that never answers: each request is held
// until the client gives up or the test ends. It counts the requests and the
// most it held at once.
type stalledTokens struct {
	inflight, most, total atomic.Int32
	ended                 chan struct{}
}

// stalledRoute starts a stalledTokens, points the application-default
// credentials file at it and returns a Vertex route whose credential chain
// bounds each token request by timeout.
func stalledRoute(t *testing.T, timeout time.Duration) (llm.Route, *stalledTokens) {
	t.Helper()
	s := &stalledTokens{ended: make(chan struct{}, 16)}
	stop := make(chan struct{})
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reading the body lets the server notice the client giving up.
		_, _ = io.Copy(io.Discard, r.Body)
		s.total.Add(1)
		n := s.inflight.Add(1)
		defer func() { s.inflight.Add(-1); s.ended <- struct{}{} }()
		for m := s.most.Load(); n > m && !s.most.CompareAndSwap(m, n); m = s.most.Load() {
		}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(tokens.Close)
	t.Cleanup(func() { close(stop) })
	adc := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(adc, []byte(`{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r","token_uri":"`+tokens.URL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adc)
	chain := cloudcred.NewChain(t, "llm.vertex", "", []string{tokens.URL}, tokens.URL)
	ask := func(origin string) (egress.Permit, error) {
		return chain.Gate.PermitTo(context.Background(), sharing.ModelRequest, origin)
	}
	creds := must(transport.NewCredentials(chain.Egress, ask, []string{tokens.URL}, transport.Options{Label: "llm.vertex", Timeout: timeout}))
	return route(t, vertex.Config{Endpoint: "https://vertex.invalid/v1", Chain: creds}, &trap{}), s
}

// Attempts that give up while the token endpoint stalls share one refresh: the
// endpoint sees one request however many attempts end while it is held, and
// the refresh ends at the chain's timeout, after which the next attempt starts
// one. The two halves use their own chains so that neither depends on how fast
// the attempts run: the first chain's timeout is never reached in the test, and
// the second's attempts have a deadline far beyond its timeout and far below
// the chain's default.
func TestStalledRefreshSingleFlight(t *testing.T) {
	emptyADC(t)
	t.Run("attempts join the stalled refresh", func(t *testing.T) {
		r, s := stalledRoute(t, time.Hour)
		for range 10 {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			_, _, err := runCtx(t, ctx, r, request(t))
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("attempt error = %v, want the deadline", err)
			}
		}
		if n := s.total.Load(); n != 1 {
			t.Fatalf("the token endpoint got %d requests during the stall, want the one shared refresh", n)
		}
		if n := s.inflight.Load(); n != 1 {
			t.Fatalf("%d token requests are held after the attempts gave up, want the shared refresh still running", n)
		}
	})
	t.Run("the refresh ends at the chain's timeout", func(t *testing.T) {
		r, s := stalledRoute(t, 500*time.Millisecond)
		// Each attempt's deadline, set before the call, lies far below the
		// chain's 30 s default and far above its 500 ms timeout: the attempt
		// fails with the refresh's own error only if the configured timeout
		// ended the token request.
		attempt := func(want int32) {
			t.Helper()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, _, err := runCtx(t, ctx, r, request(t)); err == nil || ctx.Err() != nil {
				t.Fatalf("attempt = %v (context %v), want the refresh's failure at the chain's timeout", err, ctx.Err())
			}
			select {
			case <-s.ended:
			case <-time.After(10 * time.Second):
				t.Fatal("the stalled token request outlived the chain's timeout")
			}
			if most, total := s.most.Load(), s.total.Load(); most != 1 || total != want {
				t.Fatalf("most in flight %d, total %d; want 1 and %d (one refresh per attempt)", most, total, want)
			}
		}
		attempt(1)
		attempt(2)
	})
}

// A model error that echoes the bearer token, in its message and its request id,
// reaches the caller with the token masked.
func TestFailuresMaskToken(t *testing.T) {
	const tok = "ya29.vertex-secret-token"
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req-"+got)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"error":{"code":401,"message":"token %s is refused","status":"UNAUTHENTICATED"}}`, got)
	}))
	t.Cleanup(echo.Close)
	r := route(t, vertex.Config{Endpoint: echo.URL + "/v1", Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: tok})}, http.DefaultTransport)
	_, _, err := run(t, r, request(t))
	var f *vocab.Failure
	if !errors.As(err, &f) {
		t.Fatalf("err = %v; want a failure", err)
	}
	if strings.Contains(f.Error()+f.RequestID, tok) || !strings.Contains(f.Message, secret.Redacted) {
		t.Fatalf("failure %v (request %q); want the token masked", err, f.RequestID)
	}
}
