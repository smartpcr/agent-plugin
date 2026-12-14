// Package deepseek is the deepseek-official route (architecture.md sec. 3.2):
// DeepSeek's Anthropic-compatible Messages endpoint on api.deepseek.com, reached
// through the shared model transport, authenticated by an API key the secret
// store resolves per attempt, with DeepSeek's errors mapped onto the closed
// failure table (Classify).
//
// Status: keyless, fake-tested; not proven against a real API (OWNER-2). Under
// decision M1-D-PIPE-5 A the route is kept and tested only against fakes (the
// test kit's fake transport and loopback servers serving hand-written stream
// fixtures, with a fake key);
// M1 holds no DeepSeek key, so no request of this package has reached
// api.deepseek.com. The M1 real-model routes are the signed-in client routes
// (llm/provider/claudecode and llm/provider/copilot, DH-D-LLM-12).
package deepseek

import (
	"context"
	"errors"
	"io"
	"iter"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/anthropic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// RouteID is the route this package registers.
const RouteID vocab.RouteID = "deepseek-official"

// BaseURL is DeepSeek's Anthropic-compatible API root; the endpoint is
// BaseURL + "/v1/messages".
const BaseURL = "https://api.deepseek.com/anthropic"

// DefaultMaxTokens is the route default for max_tokens, which the dialect requires.
const DefaultMaxTokens = 8192

// KeyRef is the default reference of the API key (env DEEPSEEK_API_KEY).
var KeyRef = secret.MustParse("secret://deepseek/api-key")

// Models is the route's catalogue. Neither model lists an effort: the vendor's
// model listing carries none (README tech-debt item 1), so an effort is refused
// by the runtime before any request.
var Models = []llm.Model{{Name: "deepseek-chat"}, {Name: "deepseek-reasoner"}}

// Config configures the route.
type Config struct {
	// BaseURL overrides BaseURL (a gateway or a loopback test server).
	BaseURL string
	// Key is the API key's reference; zero is KeyRef.
	Key secret.Ref
	// Secrets resolves Key on every attempt; required.
	Secrets *secret.Store
	// Transport sends the requests; required. Production transports come from
	// transport.New under a model-request permit for the BaseURL host.
	Transport *transport.Transport
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int
	// Retry is the route's retry policy; zero is llm.DefaultRetry.
	Retry llm.RetryPolicy
	// Diagnose receives the encoder's diagnostics; nil drops them.
	Diagnose func(string)
	// Lister is the vendor listing: the route serves Models plus its available
	// models, and each Prepare is an access that refreshes a due listing. Nil
	// serves Models alone.
	Lister *Lister
	// Images reads a stored image's bytes. A model whose listing declares image
	// input gets its images inline; any other model's image is refused before
	// I/O. Nil refuses every image.
	Images func(context.Context, vocab.Image) ([]byte, error)
	// MaxImageBytes bounds a request's encoded images; zero is
	// anthropic.DefaultMaxImageBytes.
	MaxImageBytes int
	// MaxImages bounds a request's image count; zero is
	// anthropic.DefaultMaxImages.
	MaxImages int
	// Contributions are the request contributions merged into each request
	// after serialisation (transport.ContributionsKey); nil adds none.
	Contributions *transport.Contributions
}

// CredentialKind is the kind of the one credential the route sends, its API
// key. The vendor-account kind was withdrawn by DH-ADR-41.
const CredentialKind = "api-key"

// credential names the API key the route sends, its reference and the route's
// origin, for the request header record and a consumer bound to the route
// (web.vendor.api).
func (c Config) credential(context.Context) (vocab.Credential, bool) {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return vocab.Credential{}, false
	}
	return vocab.Credential{Kind: CredentialKind, Ref: c.Key.String(), Origin: u.Scheme + "://" + u.Host}, true
}

// Route is the deepseek-official route over cfg.
func Route(cfg Config) (llm.Route, error) {
	if cfg.Secrets == nil {
		return llm.Route{}, errors.New("deepseek: no secret store")
	}
	if cfg.Transport == nil {
		return llm.Route{}, errors.New("deepseek: no transport")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = BaseURL
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	if cfg.Key.IsZero() {
		cfg.Key = KeyRef
	}
	cfg.Secrets.Name(cfg.Key)
	if cfg.Retry == (llm.RetryPolicy{}) {
		cfg.Retry = llm.DefaultRetry()
	}
	models := slices.Clone(Models)
	if cfg.Lister != nil {
		if cur, ok := cfg.Lister.Current(context.Background()); ok {
			models = ListedModels(cur)
		}
	}
	return llm.Route{
		ID:            RouteID,
		Wire:          llm.WireAnthropic,
		Models:        models,
		Defaults:      vocab.Controls{MaxOutputTokens: DefaultMaxTokens},
		MaxConcurrent: cfg.MaxConcurrent,
		Retry:         cfg.Retry,
		Adapter:       &adapter{cfg: cfg},
		Credential:    cfg.credential,
	}, nil
}

// Endpoint is the Messages endpoint of base.
func Endpoint(base string) string { return strings.TrimSuffix(base, "/") + "/v1/messages" }

type adapter struct{ cfg Config }

func (a *adapter) Prepare(ctx context.Context, route vocab.RouteID, model string, cfg vocab.CallConfig) (llm.Call, error) {
	if route != RouteID {
		return nil, transport.Fail(vocab.CodeNoRoute, "deepseek: asked for route %q", route)
	}
	if cfg.Controls.Effort != "" {
		return nil, transport.Fail(vocab.CodeUnsupportedReasoningEffort, "deepseek: %s takes no effort", model)
	}
	images := false
	// The runtime's model snapshot may predate a credential rotation; the
	// listing bound to the credential now in use has the last word.
	if e, ok := a.listed(ctx, model); ok {
		if e.Unavailable != "" {
			code := e.Code
			if code == "" {
				code = vocab.CodeModelUnsupported
			}
			return nil, transport.Fail(code, "deepseek: %s is unavailable: %s", model, e.Unavailable)
		}
		images = slices.Contains(e.InputModalities, "image")
	}
	return &call{cfg: a.cfg, model: model, call: cfg, images: images}, nil
}

// listed is model's entry in the listing of the key now in use, touching the
// listing first so a due refresh starts.
func (a *adapter) listed(ctx context.Context, model string) (Listed, bool) {
	if a.cfg.Lister == nil {
		return Listed{}, false
	}
	a.cfg.Lister.Touch(ctx)
	cur, ok := a.cfg.Lister.Current(ctx)
	if !ok {
		return Listed{}, false
	}
	i := slices.IndexFunc(cur.Models, func(e Listed) bool { return e.ID == model })
	if i < 0 {
		return Listed{}, false
	}
	return cur.Models[i], true
}

// Available is the llm.ModelGate: the runtime's refusal from an older snapshot
// yields to the current key's listing, so a rotation or a refresh that lifts a
// refusal admits the model.
func (a *adapter) Available(ctx context.Context, model string) (string, vocab.Code, bool) {
	e, ok := a.listed(ctx, model)
	return e.Unavailable, e.Code, ok
}

// encodeOptions sends images inline when the model takes them; otherwise an
// image fails the attempt before anything is sent.
func (c *call) encodeOptions(ctx context.Context) anthropic.Options {
	o := anthropic.Options{MaxImageBytes: c.cfg.MaxImageBytes, MaxImages: c.cfg.MaxImages}
	if c.cfg.Images == nil {
		return o
	}
	o.Images = func(img vocab.Image) ([]byte, error) {
		if !c.images {
			return nil, transport.Fail(vocab.CodeUnsupportedContent, "deepseek: %s takes no image input", c.model)
		}
		b, err := c.cfg.Images(ctx, img)
		if err != nil {
			return nil, transport.Fail(vocab.CodeInvalidRequest, "deepseek: image %s: %v", img.Ref, err)
		}
		return b, nil
	}
	return o
}

type call struct {
	cfg    Config
	model  string
	call   vocab.CallConfig
	images bool
}

// Credential is the llm.CallCredential: the route's API key reference and
// origin.
func (c *call) Credential() (vocab.Credential, bool) { return c.cfg.credential(context.Background()) }

// Attempt encodes req, merges the request contributions, resolves the key,
// posts and decodes the stream. Every failure text passes through the store's
// mask, so the key never reaches a settlement or a log.
func (c *call) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	return func(yield func(vocab.Chunk, error) bool) {
		mask := c.cfg.Secrets.MaskString
		enc, err := anthropic.EncodeWith(req, c.model, c.call, c.encodeOptions(ctx))
		if err != nil {
			yield(nil, err)
			return
		}
		if c.cfg.Diagnose != nil {
			for _, d := range enc.Diagnostics {
				c.cfg.Diagnose(d)
			}
		}
		h, err := c.headers(ctx)
		if err != nil {
			code := vocab.CodeInvalidCredential
			if herr.Has(err, secret.ReasonNotConfigured) {
				code = vocab.CodeMissingCredential
			}
			yield(nil, transport.Fail(code, "deepseek: %s", mask(err.Error())))
			return
		}
		resp, err := c.post(ctx, req, enc.Body, h, mask)
		if err != nil {
			yield(nil, masked(err, mask))
			return
		}
		defer resp.Body.Close()
		for ch, err := range anthropic.Decode(resp.Body, anthropic.ErrorClassifier(Classify(mask))) {
			if err != nil {
				var f *vocab.Failure
				if errors.As(err, &f) && f.RequestID == "" {
					f.RequestID = resp.RequestID
				}
				err = masked(err, mask)
			}
			if f, ok := ch.(vocab.Finish); ok && f.Failure != nil {
				if f.Failure.RequestID == "" {
					f.Failure.RequestID = resp.RequestID
				}
				scrub(f.Failure, mask)
			}
			if !yield(ch, err) {
				return
			}
			if err != nil {
				return
			}
		}
	}
}

// post sends body with the request contributions merged in, under their
// consent: a field whose permit is withdrawn before the request is sent is
// dropped, and one withdrawn while it is in flight, before the response
// begins, cuts the request, which is sent again without it; neither is
// settled. A 2xx event stream settles them accepted, even when consent ends
// after the response began: the field has reached the vendor, and the stream
// is kept rather than paid for twice. When the vendor refuses a request that
// carried contributions as invalid or too large, in-band or by status, they
// are settled rejected and the body is sent once more without them, inside
// the same attempt, on the same route and credential. Their consent is
// released on every exit.
func (c *call) post(ctx context.Context, req session.Request, body []byte, h http.Header, mask func(string) string) (*transport.Response, error) {
	to := Endpoint(c.cfg.BaseURL)
	p, err := c.cfg.Contributions.Prepare(ctx, body, transport.Meta{Session: req.Meta().Session, Route: RouteID, Model: c.model, URL: to})
	if err != nil {
		return nil, err
	}
	defer p.Release()
	if !p.Contributed() || p.Withdrawn() {
		return c.send(ctx, to, body, h, mask)
	}
	bctx, sent, done := p.Bind(ctx)
	resp, err := c.send(bctx, to, p.Body, h, mask)
	held := sent()
	if err == nil {
		resp.Body = &doneBody{ReadCloser: resp.Body, done: done}
		p.Settle(true)
		return resp, nil
	}
	done()
	if !held {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return c.send(ctx, to, body, h, mask)
	}
	if !transport.Replaceable(err) {
		return nil, err
	}
	p.Settle(false)
	return c.send(ctx, to, body, h, mask)
}

// send posts b to to. An in-band refusal, a 2xx JSON reply instead of the
// event stream, is read, classified and returned as the failure.
func (c *call) send(ctx context.Context, to string, b []byte, h http.Header, mask func(string) string) (*transport.Response, error) {
	resp, err := c.cfg.Transport.Post(ctx, transport.Request{URL: to, Header: h, Body: b, Classify: Classify(mask)})
	if err != nil {
		return nil, err
	}
	if inBand(resp.Header) {
		defer resp.Body.Close()
		return nil, c.inBandFailure(ctx, resp, mask)
	}
	return resp, nil
}

// doneBody ends the request's bound context when the body is closed.
type doneBody struct {
	io.ReadCloser
	once sync.Once
	done func()
}

func (b *doneBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}

// inBand reports a 2xx reply that is JSON rather than the requested event
// stream: the vendor's in-band refusal, such as a business code on HTTP 200.
func inBand(h http.Header) bool {
	mt, _, err := mime.ParseMediaType(h.Get("content-type"))
	return err == nil && mt == "application/json"
}

// inBandFailure classifies an in-band reply's body. A business code the route
// has not listed is the generic provider error carrying the vendor's code; no
// wording per code exists (D-7, UP-DEBT-marker protocol.ts:245).
func (c *call) inBandFailure(ctx context.Context, resp *transport.Response, mask func(string) string) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, transport.MaxErrorBody))
	if err != nil {
		return masked(err, mask)
	}
	f := Classify(mask)(resp.Status, resp.Header, body)
	f.Status = resp.Status
	if f.RequestID == "" {
		f.RequestID = resp.RequestID
	}
	scrub(f, mask)
	return f
}

// headers are the attempt's request headers: Headers of the API key resolved
// now.
func (c *call) headers(ctx context.Context) (http.Header, error) {
	key, _, err := c.cfg.Secrets.Resolve(ctx, c.cfg.Key)
	if err != nil {
		return nil, err
	}
	return Headers(key), nil
}

// Headers are the request headers for key: x-api-key, the dialect version and
// the content negotiation. The key is the only secret among them.
func Headers(key secret.Value) http.Header {
	h := baseHeaders()
	h.Set("x-api-key", key.Reveal())
	return h
}

// baseHeaders are the dialect version and the content negotiation.
func baseHeaders() http.Header {
	h := http.Header{}
	h.Set("anthropic-version", anthropic.Version)
	h.Set("content-type", "application/json")
	h.Set("accept", "text/event-stream")
	return h
}

// scrub masks every textual field of f a settlement persists. It runs after the
// request id is attributed, so a header echoing the key is masked too.
func scrub(f *vocab.Failure, mask func(string) string) {
	f.Message = mask(f.Message)
	f.RequestID = mask(f.RequestID)
}

func masked(err error, mask func(string) string) error {
	var f *vocab.Failure
	if errors.As(err, &f) {
		scrub(f, mask)
		return f
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return transport.Fail(vocab.CodeTransport, "deepseek: %s", mask(err.Error()))
}
