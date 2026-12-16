//go:build dsh_bedrock

// Package bedrock is the Bedrock route (DH-D-LLM-7, C184): Anthropic models on
// Amazon Bedrock, reached through the shared model transport with the Messages
// driver inside Bedrock's framing. The request is SigV4-signed with credentials the
// AWS standard chain already holds on the machine (environment, shared files, web
// identity, container or instance metadata); the harness starts no sign-in
// (DH-ADR-41). A chain that yields no credential fails the attempt with
// llm/missing-credential before the model request is sent.
//
// The package is built only under the dsh_bedrock tag (D-M5-3, INV-M5-6) and is
// the one importer of the AWS SDK modules (archtest CloudModules rule 4). Only
// aws/config, aws/signer/v4 and aws/protocol/eventstream are used
// (docs/harness/libs/aws-sdk-go-v2.md): no service client, no SDK retryer. The
// chain's own credential endpoints (STS, container, instance metadata) are reached
// through Config.Chain, an egress client per credential origin the sharing gate
// lists under model-request (P-60 (b)); the model request goes only through the
// egress-permitted transport.
package bedrock

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/anthropic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// DefaultRouteID is the route id when the configuration names none.
const DefaultRouteID vocab.RouteID = "bedrock"

// Service is the SigV4 signing name of the Bedrock runtime.
const Service = "bedrock"

// AnthropicVersion is the anthropic_version a Bedrock Messages body carries in
// place of the anthropic-version header.
const AnthropicVersion = "bedrock-2023-05-31"

// endpointID is the SDK service id the AWS_ENDPOINT_URL_<ID> override and the
// shared config's services section are keyed by.
const endpointID = "Bedrock Runtime"

// DefaultMaxTokens is the route's max_tokens when neither the caller nor
// Config.Defaults sets one: the Messages body requires a positive value.
const DefaultMaxTokens = 8192

// Config configures the Bedrock route.
type Config struct {
	// ID is the route id; empty is DefaultRouteID.
	ID vocab.RouteID
	// Region is the signing region; empty is the chain's (AWS_REGION, the profile).
	Region string
	// Endpoint is the runtime's base URL; empty is the chain's service endpoint
	// override (AWS_ENDPOINT_URL_BEDROCK_RUNTIME) or the regional endpoint.
	Endpoint string
	// Profile selects a shared-config profile; empty is the chain's default.
	Profile string
	// Credentials replaces the standard chain; nil loads it.
	Credentials aws.CredentialsProvider
	// Chain sends the chain's own requests (STS, the container endpoint) through
	// egress under the gate's permits for the route's credential origins (P-60);
	// nil refuses every such request.
	Chain *transport.Credentials
	// Transport sends the requests; required.
	Transport *transport.Transport
	// Models is the route's model list (Bedrock model ids); required.
	Models []llm.Model
	// Defaults are the route's control defaults.
	Defaults vocab.Controls
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int
	// Retry is the route's retry policy; zero is llm.DefaultRetry.
	Retry llm.RetryPolicy
	// Diagnose receives the encoder's diagnostics; nil drops them.
	Diagnose func(string)
	// Now is the signing clock; nil is time.Now.
	Now func() time.Time
}

// Route is the Bedrock route over cfg. It reads no credential: the chain is
// loaded on the first attempt and its credentials are retrieved on every one
// (the chain caches them until they near expiry).
func Route(cfg Config) (llm.Route, error) {
	switch {
	case cfg.Transport == nil:
		return llm.Route{}, errors.New("bedrock: no transport")
	case len(cfg.Models) == 0:
		return llm.Route{}, errors.New("bedrock: no models")
	}
	if cfg.ID == "" {
		cfg.ID = DefaultRouteID
	}
	if cfg.Retry == (llm.RetryPolicy{}) {
		cfg.Retry = llm.DefaultRetry()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Defaults.MaxOutputTokens == 0 {
		cfg.Defaults.MaxOutputTokens = DefaultMaxTokens
	}
	cfg.Endpoint = strings.TrimSuffix(cfg.Endpoint, "/")
	return llm.Route{
		ID:            cfg.ID,
		Wire:          llm.WireAnthropic,
		Models:        append([]llm.Model(nil), cfg.Models...),
		Defaults:      cfg.Defaults,
		MaxConcurrent: cfg.MaxConcurrent,
		Retry:         cfg.Retry,
		Adapter:       &adapter{cfg: cfg, signer: v4.NewSigner()},
	}, nil
}

type adapter struct {
	cfg    Config
	signer *v4.Signer

	mu    sync.Mutex
	chain *chain
}

// chain is the loaded AWS configuration the attempts sign with.
type chain struct {
	creds    aws.CredentialsProvider
	region   string
	endpoint string
}

func (a *adapter) Prepare(_ context.Context, route vocab.RouteID, model string, cfg vocab.CallConfig) (llm.Call, error) {
	if route != a.cfg.ID {
		return nil, transport.Fail(vocab.CodeNoRoute, "bedrock: asked for route %q", route)
	}
	return &call{a: a, model: model, call: cfg}, nil
}

// load reads the AWS configuration (shared files and the environment, no
// network) and keeps it once it loaded. A missing region is a missing
// credential: the chain's own configuration names it.
func (a *adapter) load(ctx context.Context) (*chain, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.chain != nil {
		return a.chain, nil
	}
	opts := []func(*config.LoadOptions) error{config.WithHTTPClient(a.cfg.Chain)}
	if a.cfg.Region != "" {
		opts = append(opts, config.WithRegion(a.cfg.Region))
	}
	if a.cfg.Profile != "" {
		opts = append(opts, config.WithSharedConfigProfile(a.cfg.Profile))
	}
	if a.cfg.Credentials != nil {
		opts = append(opts, config.WithCredentialsProvider(a.cfg.Credentials))
	}
	ac, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, transport.Fail(vocab.CodeMissingCredential, "bedrock: the AWS configuration does not load: %s", clip(err.Error()))
	}
	if ac.Region == "" {
		return nil, transport.Fail(vocab.CodeMissingCredential, "bedrock: no AWS region is configured (AWS_REGION or the profile's region)")
	}
	if ac.Credentials == nil {
		return nil, transport.Fail(vocab.CodeMissingCredential, "bedrock: the AWS credential chain has no provider")
	}
	endpoint := a.cfg.Endpoint
	if endpoint == "" {
		endpoint = serviceEndpoint(ctx, ac)
	}
	a.chain = &chain{creds: ac.Credentials, region: ac.Region, endpoint: strings.TrimSuffix(endpoint, "/")}
	return a.chain, nil
}

// serviceEndpoint is the Bedrock runtime's base URL under ac: the first config
// source naming a service endpoint (AWS_ENDPOINT_URL_BEDROCK_RUNTIME, then the
// profile's services section), the global AWS_ENDPOINT_URL, else the regional one.
func serviceEndpoint(ctx context.Context, ac aws.Config) string {
	type source interface {
		GetServiceBaseEndpoint(context.Context, string) (string, bool, error)
	}
	for _, s := range ac.ConfigSources {
		if p, ok := s.(source); ok {
			if v, found, err := p.GetServiceBaseEndpoint(ctx, endpointID); err == nil && found && v != "" {
				return v
			}
		}
	}
	if ac.BaseEndpoint != nil && *ac.BaseEndpoint != "" {
		return *ac.BaseEndpoint
	}
	return "https://bedrock-runtime." + ac.Region + ".amazonaws.com"
}

type call struct {
	a     *adapter
	model string
	call  vocab.CallConfig
}

// Attempt encodes req, retrieves the chain's credentials, signs, posts and
// decodes the event stream. No model request is sent unless a credential was
// retrieved; the credential's keys are masked out of every failure text the
// attempt returns.
func (c *call) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	var red keyed.Redactor
	return keyed.Masked("bedrock", c.attempt(ctx, req, &red), red.Mask)
}

func (c *call) attempt(ctx context.Context, req session.Request, red *keyed.Redactor) iter.Seq2[vocab.Chunk, error] {
	a := c.a
	return func(yield func(vocab.Chunk, error) bool) {
		body, err := Body(req, c.model, c.call, a.cfg.Diagnose)
		if err != nil {
			yield(nil, err)
			return
		}
		// A credential origin the gate does not list fails here, before any request.
		if err := a.cfg.Chain.Ready(); err != nil {
			yield(nil, err)
			return
		}
		ch, err := a.load(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		creds, err := ch.creds.Retrieve(ctx)
		red.Add(creds.SecretAccessKey, creds.SessionToken, creds.AccessKeyID)
		if err != nil || !creds.HasKeys() {
			if ctx.Err() != nil {
				yield(nil, context.Cause(ctx))
				return
			}
			msg := "the chain returned no access key"
			if err != nil {
				msg = err.Error()
			}
			yield(nil, transport.Fail(vocab.CodeMissingCredential, "bedrock: no AWS credential from the standard chain: %s", clip(msg)))
			return
		}
		target := ch.endpoint + "/model/" + url.PathEscape(c.model) + "/invoke-with-response-stream"
		h, err := a.sign(ctx, creds, ch.region, target, body)
		if err != nil {
			yield(nil, err)
			return
		}
		resp, err := a.cfg.Transport.Post(ctx, transport.Request{URL: target, Header: h, Body: body, Classify: ErrorFailure})
		if err != nil {
			yield(nil, err)
			return
		}
		defer resp.Body.Close()
		for chunk, err := range anthropic.Decode(Frames(resp.Body), nil) {
			var f *vocab.Failure
			if err != nil && errors.As(err, &f) && f.RequestID == "" {
				f.RequestID = resp.RequestID
			}
			if fin, ok := chunk.(vocab.Finish); ok && fin.Failure != nil && fin.Failure.RequestID == "" {
				fin.Failure.RequestID = resp.RequestID
			}
			if !yield(chunk, err) || err != nil {
				return
			}
		}
	}
}

// sign is the request headers of a POST of body to target, SigV4-signed for
// service bedrock in region over host, x-amz-date, the session token, the content
// type and the length. Only the headers travel: the transport sends the same URL
// and body, so the signature holds.
func (a *adapter) sign(ctx context.Context, creds aws.Credentials, region, target string, body []byte) (http.Header, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, transport.Fail(vocab.CodeInvalidRequest, "bedrock: the request cannot be built: %v", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/vnd.amazon.eventstream")
	sum := sha256.Sum256(body)
	if err := a.signer.SignHTTP(ctx, creds, hreq, hex.EncodeToString(sum[:]), Service, region, a.cfg.Now().UTC()); err != nil {
		return nil, transport.Fail(vocab.CodeInvalidCredential, "bedrock: the request cannot be signed: %s", clip(err.Error()))
	}
	return hreq.Header, nil
}

// Body is the Bedrock Messages body of req for model: the Messages driver's
// rendering with anthropic_version in the body and without the model and stream
// fields, which the URL carries. Keys are written in sorted order, so the same
// request gives the same bytes.
func Body(req anthropic.Surface, model string, cfg vocab.CallConfig, diagnose func(string)) ([]byte, error) {
	enc, err := anthropic.Encode(req, model, cfg)
	if err != nil {
		return nil, err
	}
	if diagnose != nil {
		for _, d := range enc.Diagnostics {
			diagnose(d)
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(enc.Body, &fields); err != nil {
		return nil, transport.Fail(vocab.CodeInvalidRequest, "bedrock: the Messages body does not re-encode: %v", err)
	}
	delete(fields, "model")
	delete(fields, "stream")
	fields["anthropic_version"] = json.RawMessage(`"` + AnthropicVersion + `"`)
	var buf bytes.Buffer
	je := json.NewEncoder(&buf)
	je.SetEscapeHTML(false)
	if err := je.Encode(fields); err != nil {
		return nil, transport.Fail(vocab.CodeInvalidRequest, "bedrock: the request does not encode: %v", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ErrorCodes maps Bedrock's x-amzn-ErrorType names onto the closed failure table.
var ErrorCodes = map[string]vocab.Code{
	"AccessDeniedException":         vocab.CodeAuth,
	"UnrecognizedClientException":   vocab.CodeInvalidCredential,
	"InvalidSignatureException":     vocab.CodeInvalidCredential,
	"ExpiredTokenException":         vocab.CodeInvalidCredential,
	"ThrottlingException":           vocab.CodeRateLimit,
	"ServiceQuotaExceededException": vocab.CodeQuota,
	"ValidationException":           vocab.CodeInvalidRequest,
	"ResourceNotFoundException":     vocab.CodeUnknownModel,
	"ModelNotReadyException":        vocab.CodeServer,
	"ModelTimeoutException":         vocab.CodeTimeout,
	"ModelErrorException":           vocab.CodeServer,
	"ModelStreamErrorException":     vocab.CodeServer,
	"InternalServerException":       vocab.CodeServer,
	"ServiceUnavailableException":   vocab.CodeServer,
}

// ErrorFailure classifies a Bedrock error response by its x-amzn-ErrorType and
// falls back to the status.
func ErrorFailure(status int, h http.Header, body []byte) *vocab.Failure {
	kind, _, _ := strings.Cut(h.Get("X-Amzn-Errortype"), ":")
	var e struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &e)
	if code, ok := ErrorCodes[kind]; ok {
		return transport.Fail(code, "bedrock: %s: %s", kind, clip(e.Message))
	}
	return transport.StatusFailure(status, h, body)
}

// streamErrors are the Messages error types an in-stream Bedrock exception is
// re-issued as, so the Messages decoder classifies it.
var streamErrors = map[string]string{
	"throttlingException":           "rate_limit_error",
	"validationException":           "invalid_request_error",
	"modelTimeoutException":         "timeout_error",
	"serviceUnavailableException":   "overloaded_error",
	"internalServerException":       "api_error",
	"modelStreamErrorException":     "api_error",
	"serviceQuotaExceededException": "billing_error",
}

// Frames re-frames Bedrock's vnd.amazon.eventstream body as the Messages event
// stream: each chunk event's base64 bytes become one server-sent event, and an
// exception becomes a Messages error event. The reader decodes one frame whenever
// its buffer is empty; it starts no goroutine.
func Frames(body io.Reader) io.Reader {
	return &frames{body: body, dec: eventstream.NewDecoder(), buf: make([]byte, 0, 4096)}
}

type frames struct {
	body    io.Reader
	dec     *eventstream.Decoder
	buf     []byte
	pending bytes.Buffer
	err     error
}

func (r *frames) Read(p []byte) (int, error) {
	for r.pending.Len() == 0 {
		if r.err != nil {
			return 0, r.err
		}
		r.next()
	}
	return r.pending.Read(p)
}

func (r *frames) next() {
	msg, err := r.dec.Decode(r.body, r.buf[:0])
	if err != nil {
		var f *vocab.Failure
		switch {
		case errors.As(err, &f):
			r.err = f
		case errors.Is(err, io.ErrUnexpectedEOF):
			r.err = transport.Fail(vocab.CodeStreamClosed, "bedrock: the event stream ended inside a frame")
		case errors.Is(err, io.EOF):
			r.err = io.EOF
		default:
			r.err = transport.Fail(vocab.CodeMalformedResponse, "bedrock: a malformed event-stream frame: %s", clip(err.Error()))
		}
		return
	}
	header := func(name string) string {
		if v := msg.Headers.Get(name); v != nil {
			return v.String()
		}
		return ""
	}
	switch header(":message-type") {
	case "event":
		if header(":event-type") != "chunk" {
			return
		}
		var c struct {
			Bytes []byte `json:"bytes"`
		}
		if err := json.Unmarshal(msg.Payload, &c); err != nil || len(c.Bytes) == 0 {
			r.err = transport.Fail(vocab.CodeMalformedResponse, "bedrock: a chunk event carries no bytes")
			return
		}
		var ev struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(c.Bytes, &ev); err != nil || ev.Type == "" {
			r.err = transport.Fail(vocab.CodeMalformedResponse, "bedrock: a chunk is not a Messages event")
			return
		}
		r.event(ev.Type, c.Bytes)
	case "exception", "error":
		kind := header(":exception-type")
		if kind == "" {
			kind = header(":error-code")
		}
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(msg.Payload, &e)
		if e.Message == "" {
			e.Message = header(":error-message")
		}
		typ, ok := streamErrors[kind]
		if !ok {
			typ = "api_error"
		}
		data, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": kind + ": " + clip(e.Message)}})
		r.event("error", data)
	}
}

func (r *frames) event(typ string, data []byte) {
	if err := transport.Encode(&r.pending, transport.Event{Type: typ, Data: string(data)}); err != nil {
		r.err = transport.Fail(vocab.CodeMalformedResponse, "bedrock: an event does not re-frame: %v", err)
	}
}

func clip(s string) string {
	const max = 512
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "") + "…"
	}
	return s
}
