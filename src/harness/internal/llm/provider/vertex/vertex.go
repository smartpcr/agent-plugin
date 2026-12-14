//go:build dsh_vertex

// Package vertex is the Vertex AI route (DH-D-LLM-8, C185): Gemini models with the
// Gemini driver, or Anthropic models with the Messages driver, on Google Cloud's
// Vertex AI in the configured project and location, reached through the shared
// model transport. Every request carries a bearer token from the Google
// application-default credentials already on the machine (the
// GOOGLE_APPLICATION_CREDENTIALS file, gcloud's well-known file, or the metadata
// server); the harness starts no sign-in (DH-ADR-41). No credential fails the
// attempt with llm/missing-credential before the model request is sent.
//
// The package is built only under the dsh_vertex tag (D-M5-3, INV-M5-6) and is the
// one importer of golang.org/x/oauth2 (archtest CloudModules rule 4;
// docs/harness/libs/golang-oauth2-google.md). The token endpoints are reached by
// the library's own client, the metadata server at GCE_METADATA_HOST when set
// (DH-LIB-GOOGLEADC-R4); the model request goes only through the egress-permitted
// transport.
package vertex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"net/url"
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
	// Tokens replaces the application-default credentials; nil finds them on the
	// first attempt.
	Tokens oauth2.TokenSource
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
	cfg.Endpoint = strings.TrimSuffix(cfg.Endpoint, "/")
	return llm.Route{
		ID:            cfg.ID,
		Wire:          cfg.Wire,
		Models:        append([]llm.Model(nil), cfg.Models...),
		Defaults:      cfg.Defaults,
		MaxConcurrent: cfg.MaxConcurrent,
		Retry:         cfg.Retry,
		Adapter:       &adapter{cfg: cfg, tokens: cfg.Tokens},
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
}

func (a *adapter) Prepare(_ context.Context, route vocab.RouteID, model string, cfg vocab.CallConfig) (llm.Call, error) {
	if route != a.cfg.ID {
		return nil, transport.Fail(vocab.CodeNoRoute, "vertex: asked for route %q", route)
	}
	return &call{a: a, model: model, call: cfg}, nil
}

// source is the route's token source: Config.Tokens, else the application-default
// credentials, found once and kept. The kept source refreshes its token on later
// attempts with the context it was found with, so it is found without the
// first attempt's cancellation (its values, an HTTP client for one, are kept).
func (a *adapter) source(ctx context.Context) (oauth2.TokenSource, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tokens != nil {
		return a.tokens, nil
	}
	creds, err := google.FindDefaultCredentialsWithParams(context.WithoutCancel(ctx), google.CredentialsParams{Scopes: []string{Scope}})
	if err != nil {
		return nil, transport.Fail(vocab.CodeMissingCredential, "vertex: no Google application-default credentials: %s", clip(err.Error()))
	}
	a.tokens = creds.TokenSource
	return a.tokens, nil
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
		ts, err := a.source(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		tok, err := ts.Token()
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
