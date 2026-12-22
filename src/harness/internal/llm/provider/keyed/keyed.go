// Package keyed is the shared body of the keyed provider routes (DH-D-LLM-4):
// one route over one wire protocol, reached through the shared model transport
// and authenticated by an API key the secret store resolves by reference on
// every attempt (SP-11). The key is revealed only into the request header the
// wire names; every failure text a settlement or a log could carry passes
// through the store's mask, and nothing here writes the key to a record, a log
// or a child environment.
//
// A wire package (provider/openaichat, ...) supplies a Wire: its encoder, its
// decoder, its error classifier and the header that carries the key.
package keyed

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Wire is what a keyed route's protocol supplies.
type Wire struct {
	// Name labels failure texts ("openai-chat").
	Name string
	// Protocol is the wire the route declares.
	Protocol llm.Wire
	// Endpoint is the request URL for base and model.
	Endpoint func(base, model string) string
	// Auth sets the key's header on h; the key reaches no other header, the
	// URL or the body.
	Auth func(h http.Header, key string)
	// Header holds the protocol's other request headers; it never holds a key.
	Header http.Header
	// Encode renders the request body and its diagnostics.
	Encode func(req session.Request, model string, cfg vocab.CallConfig) ([]byte, []string, error)
	// Decode reads the response stream; classify turns an error body into a
	// failure.
	Decode func(body io.Reader, classify transport.Classifier) iter.Seq2[vocab.Chunk, error]
	// Classify classifies an error body; it must not need the key.
	Classify transport.Classifier
}

// Config configures one keyed route.
type Config struct {
	// ID is the route id; required.
	ID vocab.RouteID
	// BaseURL is the API root; required.
	BaseURL string
	// Key is the API key's reference; required. Only the reference is held.
	Key secret.Ref
	// Secrets resolves Key on every attempt; required.
	Secrets *secret.Store
	// Transport sends the requests; required.
	Transport *transport.Transport
	// Models is the route's model list; required.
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

// Route is the keyed route of w over cfg.
func Route(w Wire, cfg Config) (llm.Route, error) {
	switch {
	case cfg.Secrets == nil:
		return llm.Route{}, errors.New(w.Name + ": no secret store")
	case cfg.Transport == nil:
		return llm.Route{}, errors.New(w.Name + ": no transport")
	case cfg.Key.IsZero():
		return llm.Route{}, errors.New(w.Name + ": no key reference")
	case cfg.BaseURL == "":
		return llm.Route{}, errors.New(w.Name + ": no base URL")
	case len(cfg.Models) == 0:
		return llm.Route{}, errors.New(w.Name + ": no models")
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	cfg.Secrets.Name(cfg.Key)
	if cfg.Retry == (llm.RetryPolicy{}) {
		cfg.Retry = llm.DefaultRetry()
	}
	models := append([]llm.Model(nil), cfg.Models...)
	return llm.Route{
		ID:            cfg.ID,
		Wire:          w.Protocol,
		Models:        models,
		Defaults:      cfg.Defaults,
		MaxConcurrent: cfg.MaxConcurrent,
		Retry:         cfg.Retry,
		Adapter:       &adapter{w: w, cfg: cfg},
	}, nil
}

type adapter struct {
	w   Wire
	cfg Config
}

func (a *adapter) Prepare(_ context.Context, route vocab.RouteID, model string, cfg vocab.CallConfig) (llm.Call, error) {
	if route != a.cfg.ID {
		return nil, transport.Fail(vocab.CodeNoRoute, "%s: asked for route %q", a.w.Name, route)
	}
	return &call{a: a, model: model, call: cfg}, nil
}

type call struct {
	a     *adapter
	model string
	call  vocab.CallConfig
}

// Attempt encodes req, resolves the key, posts and decodes the stream.
func (c *call) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	w, cfg := c.a.w, c.a.cfg
	return func(yield func(vocab.Chunk, error) bool) {
		mask := cfg.Secrets.MaskString
		body, diags, err := w.Encode(req, c.model, c.call)
		if err != nil {
			yield(nil, err)
			return
		}
		if cfg.Diagnose != nil {
			for _, d := range diags {
				cfg.Diagnose(d)
			}
		}
		key, _, err := cfg.Secrets.Resolve(ctx, cfg.Key)
		if err != nil {
			code := vocab.CodeInvalidCredential
			if herr.Has(err, secret.ReasonNotConfigured) {
				code = vocab.CodeMissingCredential
			}
			yield(nil, transport.Fail(code, "%s: %s", w.Name, mask(err.Error())))
			return
		}
		h := w.Header.Clone()
		if h == nil {
			h = http.Header{}
		}
		w.Auth(h, key.Reveal())
		classify := func(status int, hd http.Header, b []byte) *vocab.Failure {
			f := w.Classify(status, hd, b)
			f.Message = mask(f.Message)
			return f
		}
		resp, err := cfg.Transport.Post(ctx, transport.Request{
			URL: w.Endpoint(cfg.BaseURL, c.model), Header: h, Body: body, Classify: classify,
		})
		if err != nil {
			yield(nil, masked(w.Name, err, mask))
			return
		}
		defer resp.Body.Close()
		for ch, err := range w.Decode(resp.Body, classify) {
			if err != nil {
				var f *vocab.Failure
				if errors.As(err, &f) && f.RequestID == "" {
					f.RequestID = resp.RequestID
				}
				err = masked(w.Name, err, mask)
			}
			if f, ok := ch.(vocab.Finish); ok && f.Failure != nil {
				if f.Failure.RequestID == "" {
					f.Failure.RequestID = resp.RequestID
				}
				scrub(f.Failure, mask)
			}
			if !yield(ch, err) || err != nil {
				return
			}
		}
	}
}

// Redactor masks the credential values one attempt acquired (a bearer token,
// session keys, a client secret) for routes whose credential the secret store
// does not hold. Its zero value masks nothing; it is used by one goroutine.
type Redactor struct{ values []string }

// Add records values to mask; empty ones are ignored.
func (r *Redactor) Add(values ...string) {
	for _, v := range values {
		if v != "" {
			r.values = append(r.values, v)
		}
	}
}

// Mask replaces every recorded value in s with secret.Redacted.
func (r *Redactor) Mask(s string) string {
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, secret.Redacted)
	}
	return s
}

// Masked is seq with every failure text a settlement persists passed through
// mask: each failure error, each Finish failure, and any other error whose text
// mask changes (it becomes an llm/transport failure labelled name). An error
// mask leaves unchanged, a cancellation's cause for one, passes as it is.
func Masked(name string, seq iter.Seq2[vocab.Chunk, error], mask func(string) string) iter.Seq2[vocab.Chunk, error] {
	return func(yield func(vocab.Chunk, error) bool) {
		for ch, err := range seq {
			var f *vocab.Failure
			switch {
			case err == nil:
			case errors.As(err, &f):
				scrub(f, mask)
			case mask(err.Error()) != err.Error():
				err = transport.Fail(vocab.CodeTransport, "%s: %s", name, mask(err.Error()))
			}
			if fin, ok := ch.(vocab.Finish); ok && fin.Failure != nil {
				scrub(fin.Failure, mask)
			}
			if !yield(ch, err) {
				return
			}
		}
	}
}

// scrub masks every textual field of f a settlement persists.
func scrub(f *vocab.Failure, mask func(string) string) {
	f.Message = mask(f.Message)
	f.RequestID = mask(f.RequestID)
}

func masked(name string, err error, mask func(string) string) error {
	var f *vocab.Failure
	if errors.As(err, &f) {
		scrub(f, mask)
		return f
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return transport.Fail(vocab.CodeTransport, "%s: %s", name, mask(err.Error()))
}
