//go:build dsh_vertex

// Package vertex is the Vertex AI route (DH-D-LLM-8, C185): Gemini models with the
// Gemini driver, or Anthropic models with the Messages driver, on Google Cloud's
// Vertex AI in the configured project and location, reached through the shared
// model transport. Every request carries a bearer token from the Google
// application-default credentials file already on the machine (the
// GOOGLE_APPLICATION_CREDENTIALS file, else gcloud's well-known file); the harness
// starts no sign-in (DH-ADR-41). The metadata server source is not supported: no
// file fails the attempt with llm/missing-credential before any request is sent.
//
// The package is built only under the dsh_vertex tag (D-M5-3, INV-M5-6) and is the
// one importer of golang.org/x/oauth2 (archtest CloudModules rule 4;
// docs/harness/libs/golang-oauth2-google.md). The file's token endpoint (its
// token_uri) is reached through Config.Chain, the egress client the sharing gate
// permits for that origin under model-request (P-60 (b)); the model request goes
// only through the egress-permitted transport.
package vertex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/anthropic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/gemini"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// DefaultRouteID is the route id when the configuration names none.
const DefaultRouteID vocab.RouteID = "vertex"

// Scope is the OAuth scope the application-default credentials are asked for.
const Scope = "https://www.googleapis.com/auth/cloud-platform"

// AnthropicVersion is the anthropic_version a Vertex Messages body carries in
// place of the anthropic-version header.
const AnthropicVersion = "vertex-2023-10-16"

// DefaultMaxTokens is a Messages route's max_tokens when neither the caller nor
// Config.Defaults sets one: the Messages body requires a positive value. A
// Gemini route sets none; Gemini omits the field.
const DefaultMaxTokens = 8192

// Config configures the Vertex route.
type Config struct {
	// ID is the route id; empty is DefaultRouteID.
	ID vocab.RouteID
	// Project is the Google Cloud project id; required.
	Project string
	// Location is the Vertex location ("us-central1", "global"); required.
	Location string
	// Wire is the driver: llm.WireGemini (empty) for Google's models,
	// llm.WireAnthropic for Anthropic's.
	Wire llm.Wire
	// Endpoint is the API root up to the version ("https://host/v1"); empty is
	// Location's endpoint (RegionalEndpoint).
	Endpoint string
	// Tokens replaces the application-default credentials; nil reads the file on
	// the first attempt.
	Tokens oauth2.TokenSource
	// Chain sends the file's token requests through egress under the gate's
	// permit for the token_uri origin (P-60); nil refuses every such request.
	Chain *transport.Credentials
	// Transport sends the requests; required.
	Transport *transport.Transport
	// Models is the route's model list (Vertex model ids); required.
	Models []llm.Model
	// Defaults are the route's control defaults.
	Defaults vocab.Controls
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int
	// Retry is the route's retry policy; zero is llm.DefaultRetry.
	Retry llm.RetryPolicy
	// Diagnose receives the encoder's diagnostics; nil drops them.
	Diagnose func(string)
}

// Route is the Vertex route over cfg. It reads no credential: the
// application-default credentials are found on the first attempt and a token is
// taken from them on every one (the source refreshes it before expiry).
func Route(cfg Config) (llm.Route, error) {
	if cfg.Wire == "" {
		cfg.Wire = llm.WireGemini
	}
	switch {
	case cfg.Transport == nil:
		return llm.Route{}, errors.New("vertex: no transport")
	case len(cfg.Models) == 0:
		return llm.Route{}, errors.New("vertex: no models")
	case strings.TrimSpace(cfg.Project) == "":
		return llm.Route{}, errors.New("vertex: no project")
	case strings.TrimSpace(cfg.Location) == "":
		return llm.Route{}, errors.New("vertex: no location")
	case cfg.Wire != llm.WireGemini && cfg.Wire != llm.WireAnthropic:
		return llm.Route{}, errors.New("vertex: wire " + string(cfg.Wire) + " is neither " + string(llm.WireGemini) + " nor " + string(llm.WireAnthropic))
	}
	if cfg.ID == "" {
		cfg.ID = DefaultRouteID
	}
	if cfg.Retry == (llm.RetryPolicy{}) {
		cfg.Retry = llm.DefaultRetry()
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = RegionalEndpoint(cfg.Location)
	}
	if cfg.Wire == llm.WireAnthropic && cfg.Defaults.MaxOutputTokens == 0 {
		cfg.Defaults.MaxOutputTokens = DefaultMaxTokens
	}
	cfg.Endpoint = strings.TrimSuffix(cfg.Endpoint, "/")
	return llm.Route{
		ID:            cfg.ID,
		Wire:          cfg.Wire,
		Models:        append([]llm.Model(nil), cfg.Models...),
		Defaults:      cfg.Defaults,
		MaxConcurrent: cfg.MaxConcurrent,
		Retry:         cfg.Retry,
		Adapter:       &adapter{cfg: cfg},
	}, nil
}

// RegionalEndpoint is the API root of location: the global endpoint for "global",
// else the location's own host.
func RegionalEndpoint(location string) string {
	if location == "global" {
		return "https://aiplatform.googleapis.com/v1"
	}
	return "https://" + location + "-aiplatform.googleapis.com/v1"
}

// URL is the streaming endpoint of model in project and location under endpoint:
// the Gemini driver's streamGenerateContent as server-sent events, or the
// Messages driver's streamRawPredict.
func URL(endpoint, project, location string, wire llm.Wire, model string) string {
	base := strings.TrimSuffix(endpoint, "/") + "/projects/" + url.PathEscape(project) + "/locations/" + url.PathEscape(location) + "/publishers/"
	if wire == llm.WireAnthropic {
		return base + "anthropic/models/" + url.PathEscape(model) + ":streamRawPredict"
	}
	return base + "google/models/" + url.PathEscape(model) + ":streamGenerateContent?alt=sse"
}

type adapter struct {
	cfg Config

	mu     sync.Mutex
	tokens oauth2.TokenSource
	client *http.Client
	flight *refresh // the one Token call in progress, nil when none
}

// refresh is one Token call: every attempt that wants a token while it runs waits
// for this call instead of starting another.
type refresh struct {
	done chan struct{}
	tok  *oauth2.Token
	err  error
}

func (a *adapter) Prepare(_ context.Context, route vocab.RouteID, model string, cfg vocab.CallConfig) (llm.Call, error) {
	if route != a.cfg.ID {
		return nil, transport.Fail(vocab.CodeNoRoute, "vertex: asked for route %q", route)
	}
	return &call{a: a, model: model, call: cfg}, nil
}

// DefaultTokenURI is the token endpoint of a file that names none.
const DefaultTokenURI = "https://oauth2.googleapis.com/token"

// ADCFile is the application-default credentials file: GOOGLE_APPLICATION_CREDENTIALS,
// else gcloud's well-known file under CLOUDSDK_CONFIG, %APPDATA%\gcloud on
// Windows or ~/.config/gcloud.
func ADCFile() string {
	if p := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"); p != "" {
		return p
	}
	const name = "application_default_credentials.json"
	if d := os.Getenv("CLOUDSDK_CONFIG"); d != "" {
		return filepath.Join(d, name)
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("APPDATA"), "gcloud", name)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "gcloud", name)
}

// source is the route's token source: Config.Tokens, else the source of the
// application-default credentials file, read once and kept while the chain's
// client for its token origin is the same. The kept source's requests carry
// no attempt's context (each attempt bounds its wait in token), so a later
// attempt still refreshes after the first one ended.
func (a *adapter) source() (oauth2.TokenSource, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Tokens != nil {
		return a.cfg.Tokens, nil
	}
	missing := func(format string, args ...any) error {
		return transport.Fail(vocab.CodeMissingCredential, "vertex: "+format, args...)
	}
	path := ADCFile()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, missing("no application-default credentials file (%s): %s; the metadata server source is not supported", path, clip(err.Error()))
	}
	var f struct {
		Type     string `json:"type"`
		TokenURI string `json:"token_uri"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, missing("the application-default credentials file does not parse: %s", clip(err.Error()))
	}
	if f.Type != "service_account" && f.Type != "authorized_user" {
		return nil, missing("application-default credentials of type %q are not supported (service_account, authorized_user)", f.Type)
	}
	if f.TokenURI == "" {
		f.TokenURI = DefaultTokenURI
	}
	u, err := url.Parse(f.TokenURI)
	if err != nil {
		return nil, missing("the token_uri does not parse: %s", clip(err.Error()))
	}
	if err := a.cfg.Chain.Ready(); err != nil {
		return nil, err
	}
	client, err := a.cfg.Chain.Client(u.Scheme + "://" + u.Host)
	if err != nil {
		return nil, err
	}
	if a.tokens != nil && client == a.client {
		return a.tokens, nil
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, client)
	creds, err := google.CredentialsFromJSONWithParams(ctx, data, google.CredentialsParams{Scopes: []string{Scope}})
	if err != nil {
		return nil, missing("the application-default credentials file: %s", clip(err.Error()))
	}
	a.tokens, a.client = creds.TokenSource, client
	return a.tokens, nil
}

// token is ts's current token, waited for no longer than ctx. At most one Token
// call runs at a time: an attempt joins the call in progress, and a call an
// attempt gave up on finishes in the background (each credential request is
// bounded by the chain's Timeout) and the kept source keeps its token.
func (a *adapter) token(ctx context.Context, ts oauth2.TokenSource) (*oauth2.Token, error) {
	a.mu.Lock()
	f := a.flight
	if f == nil {
		f = &refresh{done: make(chan struct{})}
		a.flight = f
		go func() {
			f.tok, f.err = ts.Token()
			a.mu.Lock()
			a.flight = nil
			a.mu.Unlock()
			close(f.done)
		}()
	}
	a.mu.Unlock()
	select {
	case <-f.done:
		return f.tok, f.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

type call struct {
	a     *adapter
	model string
	call  vocab.CallConfig
}

// Attempt encodes req, takes a current token, posts and decodes the stream. No
// model request is sent unless a token was taken; the token is masked out of
// every failure text the attempt returns.
func (c *call) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	var red keyed.Redactor
	return keyed.Masked("vertex", c.attempt(ctx, req, &red), red.Mask)
}

func (c *call) attempt(ctx context.Context, req session.Request, red *keyed.Redactor) iter.Seq2[vocab.Chunk, error] {
	a := c.a
	return func(yield func(vocab.Chunk, error) bool) {
		body, err := Body(req, c.model, a.cfg.Wire, c.call, a.cfg.Diagnose)
		if err != nil {
			yield(nil, err)
			return
		}
		ts, err := a.source()
		if err != nil {
			yield(nil, err)
			return
		}
		tok, err := a.token(ctx, ts)
		if tok != nil {
			red.Add(tok.AccessToken, tok.RefreshToken)
		}
		if err != nil || tok.AccessToken == "" {
			if ctx.Err() != nil {
				yield(nil, context.Cause(ctx))
				return
			}
			msg := "the source returned no access token"
			if err != nil {
				msg = err.Error()
			}
			yield(nil, transport.Fail(vocab.CodeMissingCredential, "vertex: no token from the application-default credentials: %s", clip(msg)))
			return
		}
		h := http.Header{"Content-Type": {"application/json"}, "Accept": {"text/event-stream"}}
		h.Set("Authorization", "Bearer "+tok.AccessToken)
		classify := ErrorFailure(a.cfg.Wire)
		resp, err := a.cfg.Transport.Post(ctx, transport.Request{
			URL: URL(a.cfg.Endpoint, a.cfg.Project, a.cfg.Location, a.cfg.Wire, c.model), Header: h, Body: body, Classify: classify,
		})
		if err != nil {
			yield(nil, err)
			return
		}
		defer resp.Body.Close()
		var chunks iter.Seq2[vocab.Chunk, error]
		if a.cfg.Wire == llm.WireAnthropic {
			chunks = anthropic.Decode(resp.Body, anthropic.ErrorClassifier(classify))
		} else {
			chunks = gemini.Decode(resp.Body, gemini.ErrorClassifier(classify))
		}
		for chunk, err := range chunks {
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

// Body is the Vertex body of req for model under wire. Gemini's is the Gemini
// driver's rendering unchanged. Messages' is the Messages driver's rendering with
// anthropic_version in the body and without the model, which the URL carries;
// its keys are written in sorted order, so the same request gives the same bytes.
func Body(req session.Request, model string, wire llm.Wire, cfg vocab.CallConfig, diagnose func(string)) ([]byte, error) {
	var body []byte
	var diags []string
	if wire == llm.WireAnthropic {
		enc, err := anthropic.Encode(req, model, cfg)
		if err != nil {
			return nil, err
		}
		body, diags = enc.Body, enc.Diagnostics
	} else {
		enc, err := gemini.Encode(req, model, cfg)
		if err != nil {
			return nil, err
		}
		body, diags = enc.Body, enc.Diagnostics
	}
	if diagnose != nil {
		for _, d := range diags {
			diagnose(d)
		}
	}
	if wire != llm.WireAnthropic {
		return body, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, transport.Fail(vocab.CodeInvalidRequest, "vertex: the Messages body does not re-encode: %v", err)
	}
	delete(fields, "model")
	fields["anthropic_version"] = json.RawMessage(`"` + AnthropicVersion + `"`)
	var buf bytes.Buffer
	je := json.NewEncoder(&buf)
	je.SetEscapeHTML(false)
	if err := je.Encode(fields); err != nil {
		return nil, transport.Fail(vocab.CodeInvalidRequest, "vertex: the request does not encode: %v", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ErrorFailure is the error classifier of wire's responses, labelled: Google's
// error table for Gemini, the Messages table for Anthropic's models.
func ErrorFailure(wire llm.Wire) transport.Classifier {
	classify := gemini.ErrorFailure
	if wire == llm.WireAnthropic {
		classify = anthropic.ErrorFailure
	}
	return func(status int, h http.Header, body []byte) *vocab.Failure {
		f := classify(status, h, body)
		f.Message = "vertex: " + f.Message
		return f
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
