//go:build dsh_bedrock

package bedrock_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/bedrock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/anthropic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/cloudcred"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const model = "anthropic.claude-test-v1:0"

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
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "bedrock"})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
	}))
	return must(h.NextRequest())
}

// emptyChain clears every source of the AWS standard chain: no environment keys,
// no shared files, no web identity, no container endpoint, instance metadata off.
func emptyChain(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE",
		"AWS_DEFAULT_PROFILE", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
		"AWS_EC2_METADATA_SERVICE_ENDPOINT", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_BEDROCK_RUNTIME", "AWS_ENDPOINT_URL_STS"} {
		t.Setenv(k, "")
	}
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "us-east-1")
}

// fakeChain points the chain at cloudcred: its STS assumes a role with a web
// identity token and its Bedrock runtime verifies the signature. The chain's
// requests go through egress under the gate's permits for the origins listed.
func fakeChain(t *testing.T, srv *cloudcred.Server, listed ...string) *cloudcred.Chain {
	emptyChain(t)
	tok := filepath.Join(t.TempDir(), "web-identity")
	if err := os.WriteFile(tok, []byte("cloudcred-web-identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", tok)
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::123456789012:role/cloudcred")
	t.Setenv("AWS_ENDPOINT_URL_STS", srv.URL()+"/sts")
	t.Setenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", srv.URL())
	t.Setenv("AWS_REGION", srv.Region())
	return srv.Chain(t, "llm.bedrock", listed, srv.URL())
}

// trap counts the requests that reach it and answers none.
type trap struct{ n atomic.Int32 }

func (r *trap) RoundTrip(*http.Request) (*http.Response, error) {
	r.n.Add(1)
	return nil, errors.New("trap: no request may be sent")
}

func route(t *testing.T, rt http.RoundTripper, chain *transport.Credentials) llm.Route {
	t.Helper()
	r, err := bedrock.Route(bedrock.Config{Chain: chain, Transport: transport.Over(rt, transport.Options{}), Models: []llm.Model{{Name: model}}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// run is one attempt's text, finish and error.
func run(t *testing.T, r llm.Route, req session.Request) (string, vocab.Finish, error) {
	t.Helper()
	call, err := r.Adapter.Prepare(context.Background(), r.ID, model, vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 64}})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var fin vocab.Finish
	for ch, err := range call.Attempt(context.Background(), req) {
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

// A Bedrock turn signed with credentials from the chain (cloudcred's container
// endpoint) is accepted by the SigV4-verifying fake and streams the scripted reply
// through the Messages decoder (DH-T-LLM-17, DH-LIB-AWSSDK-R2, -R4).
func TestSignedTurnWithChainCredentials(t *testing.T) {
	srv := cloudcred.New(t, cloudcred.Options{Region: "eu-west-1", Reply: "signed ok"})
	chain := fakeChain(t, srv, srv.URL())
	text, fin, err := run(t, route(t, chain.Model(t, "llm.bedrock", srv.URL()), chain.Creds), request(t))
	if err != nil {
		t.Fatalf("attempt: %v", err)
	}
	if text != "signed ok" || fin.Failure != nil || fin.Reason != vocab.FinishStop {
		t.Fatalf("reply %q, finish %+v; want the scripted reply and a stop", text, fin)
	}
	if n := srv.Requests(cloudcred.Bedrock); n != 1 {
		t.Errorf("Bedrock requests = %d, want 1", n)
	}
	if n := srv.Requests(cloudcred.STS); n != 1 {
		t.Errorf("STS requests = %d, want 1", n)
	}
	// Every request cloudcred received (STS, then Bedrock) passed egress's Observe.
	received := 0
	for _, e := range []cloudcred.Endpoint{cloudcred.Container, cloudcred.STS, cloudcred.IMDS, cloudcred.Google, cloudcred.Entra, cloudcred.Bedrock} {
		received += srv.Requests(e)
	}
	if got := chain.Observed(); len(got) != received || len(got) != 2 || got[0] != srv.URL() || got[1] != srv.URL() {
		t.Errorf("egress observed %q, cloudcred received %d; want the STS and Bedrock requests to %s, each observed", got, received, srv.URL())
	}
	if h := chain.Handed("llm.bedrock"); len(h) != 1 || h[0].Kind != "model-request" || h[0].Destination != srv.URL() {
		t.Errorf("Handed = %+v, want one model-request client to %s", h, srv.URL())
	}
}

// turn is one attempt of r through the runtime with the caller's controls left
// empty: the route's defaults fill them in, as for a headless turn.
func turn(t *testing.T, r llm.Route, req session.Request) (string, vocab.Finish) {
	t.Helper()
	rt := llm.New()
	if _, err := rt.Register("bedrock-test", r); err != nil {
		t.Fatal(err)
	}
	p, err := rt.Prepare(context.Background(), r.ID, model, vocab.Controls{})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var fin vocab.Finish
	for ch := range p.Stream(context.Background(), req, nil) {
		switch c := ch.(type) {
		case vocab.TextDelta:
			text.WriteString(c.Text)
		case vocab.Finish:
			fin = c
		}
	}
	return text.String(), fin
}

// A turn through the runtime with empty controls gets the route's positive
// max_tokens and reaches the fake: the Messages body refuses a zero one.
func TestRuntimeTurnWithEmptyControls(t *testing.T) {
	r := route(t, http.DefaultTransport, nil)
	if r.Defaults.MaxOutputTokens != bedrock.DefaultMaxTokens {
		t.Fatalf("Defaults.MaxOutputTokens = %d, want %d", r.Defaults.MaxOutputTokens, bedrock.DefaultMaxTokens)
	}
	srv := cloudcred.New(t, cloudcred.Options{Region: "eu-west-1", Reply: "defaults ok"})
	chain := fakeChain(t, srv, srv.URL())
	text, fin := turn(t, route(t, chain.Model(t, "llm.bedrock", srv.URL()), chain.Creds), request(t))
	if text != "defaults ok" || fin.Failure != nil || fin.Reason != vocab.FinishStop {
		t.Fatalf("reply %q, finish %+v; want the scripted reply and a stop", text, fin)
	}
}

// A Bedrock turn whose STS origin the gate does not list fails
// sharing/origin-not-allowed and sends nothing: no STS, no model request
// (P-60 (b)). Through the runtime the refusal stays a permanent failure naming
// the gate's reason, so the retry policy abandons it instead of retrying it as
// an llm/transport outage.
func TestUnlistedSTSOriginRefusedBeforeIO(t *testing.T) {
	srv := cloudcred.New(t, cloudcred.Options{Region: "eu-west-1"})
	chain := fakeChain(t, srv)
	tr := &trap{}
	_, _, err := run(t, route(t, tr, chain.Creds), request(t))
	if herr.Kind(err) != sharing.ReasonOriginNotAllowed {
		t.Fatalf("attempt error = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}
	r := route(t, tr, chain.Creds)
	_, fin := turn(t, r, request(t))
	f := fin.Failure
	if f == nil || f.Code != vocab.CodeInvalidRequest || f.Class != vocab.Permanent || !strings.Contains(f.Message, string(sharing.ReasonOriginNotAllowed)) {
		t.Fatalf("runtime finish failure = %+v, want a permanent %s naming %s", f, vocab.CodeInvalidRequest, sharing.ReasonOriginNotAllowed)
	}
	if _, why := r.Retry.Next(f, 1, 0, 0.5); why != llm.AbandonNotRetryable {
		t.Fatalf("retry decision %q, want %q", why, llm.AbandonNotRetryable)
	}
	if n, b := srv.Requests(cloudcred.STS), srv.Requests(cloudcred.Bedrock); n != 0 || b != 0 || len(chain.Observed()) != 0 || tr.n.Load() != 0 {
		t.Fatalf("STS %d, Bedrock %d, observed %q, trap %d; want none", n, b, chain.Observed(), tr.n.Load())
	}
}

// An empty chain fails the attempt with llm/missing-credential and sends no model
// request (DH-LIB-AWSSDK-R1).
func TestMissingCredentialFailsBeforeIO(t *testing.T) {
	emptyChain(t)
	tr := &trap{}
	_, _, err := run(t, route(t, tr, nil), request(t))
	var f *vocab.Failure
	if !errors.As(err, &f) || f.Code != vocab.CodeMissingCredential {
		t.Fatalf("attempt error = %v, want %s", err, vocab.CodeMissingCredential)
	}
	if n := tr.n.Load(); n != 0 {
		t.Fatalf("the trap saw %d requests, want 0", n)
	}
}

// The body carries anthropic_version and no model or stream field; the same
// request gives the same bytes.
func TestBodyIsBedrockMessages(t *testing.T) {
	req := request(t)
	cfg := vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 64}}
	a := must(bedrock.Body(req, model, cfg, nil))
	b := must(bedrock.Body(req, model, cfg, nil))
	if string(a) != string(b) {
		t.Fatalf("Body is not deterministic:\n%s\n%s", a, b)
	}
	s := string(a)
	if !strings.Contains(s, `"anthropic_version":"`+bedrock.AnthropicVersion+`"`) || strings.Contains(s, `"model"`) || strings.Contains(s, `"stream"`) {
		t.Fatalf("Body = %s, want anthropic_version and no model or stream", s)
	}
}

// Error responses classify by x-amzn-ErrorType; in-stream exceptions end the
// attempt with the mapped failure.
func TestErrorsClassify(t *testing.T) {
	for kind, want := range map[string]vocab.Code{
		"ThrottlingException":         vocab.CodeRateLimit,
		"InvalidSignatureException":   vocab.CodeInvalidCredential,
		"AccessDeniedException":       vocab.CodeAuth,
		"ValidationException":         vocab.CodeInvalidRequest,
		"ServiceUnavailableException": vocab.CodeServer,
	} {
		h := http.Header{}
		h.Set("x-amzn-ErrorType", kind+":http://internal.amazon.com/coral/")
		if f := bedrock.ErrorFailure(400, h, []byte(`{"message":"m"}`)); f.Code != want {
			t.Errorf("ErrorFailure(%s) = %s, want %s", kind, f.Code, want)
		}
	}
	frame := cloudcred.Frame([][2]string{{":message-type", "exception"}, {":exception-type", "throttlingException"}}, []byte(`{"message":"slow down"}`))
	var got *vocab.Failure
	for ch, err := range anthropic.Decode(bedrock.Frames(bytes.NewReader(frame)), nil) {
		if fin, ok := ch.(vocab.Finish); ok && fin.Failure != nil {
			got = fin.Failure
		}
		if err != nil {
			errors.As(err, &got)
		}
	}
	if got == nil || got.Code != vocab.CodeRateLimit {
		t.Fatalf("in-stream throttlingException = %+v, want %s", got, vocab.CodeRateLimit)
	}
}

// A Bedrock error that echoes the chain's session token and access key, in its
// message and its request id, reaches the caller with both masked.
func TestFailuresMaskCredentials(t *testing.T) {
	srv := cloudcred.New(t, cloudcred.Options{})
	chain := fakeChain(t, srv, srv.URL())
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("X-Amz-Security-Token")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Amzn-ErrorType", "UnrecognizedClientException:http://internal.amazon.com/coral/")
		w.Header().Set("X-Amzn-Requestid", "req-"+tok)
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `{"message":"token %s with %s is refused"}`, tok, r.Header.Get("Authorization"))
	}))
	t.Cleanup(echo.Close)
	t.Setenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", echo.URL)
	_, _, err := run(t, route(t, http.DefaultTransport, chain.Creds), request(t))
	var f *vocab.Failure
	if !errors.As(err, &f) {
		t.Fatalf("err = %v; want a failure", err)
	}
	creds := srv.Credentials()
	for _, v := range []string{creds.SessionToken, creds.AccessKeyID, creds.SecretAccessKey} {
		if strings.Contains(f.Error()+f.RequestID, v) {
			t.Fatalf("failure %q (request %q) carries a credential value", f.Message, f.RequestID)
		}
	}
	if !strings.Contains(f.Message, secret.Redacted) {
		t.Fatalf("failure %q; want the echoed credentials masked", f.Message)
	}
}
