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

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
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
	// Account, when set, picks each request's credential kind (DH-D-HUMAN-9):
	// an api-key route sends Key as before; an account route sends only the
	// signed-in grant, released by Account to its inference origin, and never
	// falls back to the key. While sign-in is disabled (M4-DIS-1) an account
	// route is refused before I/O. Nil is an api-key route.
	Account *account.Authorizer
}

// kind is the credential kind of a request on the route.
func (c Config) kind() (account.Kind, error) {
	if c.Account == nil {
		return account.KindAPIKey, nil
	}
	return c.Account.Kind(string(RouteID), account.KindAPIKey, account.KindAccount)
}

// credential names the credential the route is configured to send, even while
// its kind is refused: a consumer bound to the route (web.vendor.api) must
// fail with it rather than fall back to another credential.
func (c Config) credential(context.Context) (vocab.Credential, bool) {
	k := account.KindAPIKey
	if c.Account != nil {
		k = c.Account.Configured(string(RouteID))
	}
	return c.credentialOf(k)
}

// credentialOf names a credential of kind k on the route.
func (c Config) credentialOf(k account.Kind) (vocab.Credential, bool) {
	ref := c.Key
	if k == account.KindAccount {
		ref = c.Account.Ref(k)
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return vocab.Credential{}, false
	}
	return vocab.Credential{Kind: string(k), Ref: ref.String(), Origin: u.Scheme + "://" + u.Host}, true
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
	kind, err := a.cfg.kind()
	if err != nil {
		return nil, transport.Fail(vocab.CodeInvalidCredential, "deepseek: %v", err)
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
	return &call{cfg: a.cfg, model: model, call: cfg, images: images, kind: kind}, nil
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
	kind   account.Kind
}

// Credential is the llm.CallCredential: the kind fixed at Prepare, its
// reference and the route's origin.
func (c *call) Credential() (vocab.Credential, bool) { return c.cfg.credentialOf(c.kind) }

// Attempt encodes req, resolves the key, posts and decodes the stream. Every
// failure text passes through the store's mask, so the key never reaches a
// settlement or a log.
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
		ctx, stop, err := c.revocable(ctx)
		if err == nil {
			defer stop()
		}
		var h http.Header
		if err == nil {
			h, err = c.headers(ctx)
		}
		if err != nil {
			code := vocab.CodeInvalidCredential
			if herr.Has(err, secret.ReasonNotConfigured) {
				code = vocab.CodeMissingCredential
			}
			yield(nil, transport.Fail(code, "deepseek: %s", mask(err.Error())))
			return
		}
		resp, err := c.cfg.Transport.Post(ctx, transport.Request{
			URL: Endpoint(c.cfg.BaseURL), Header: h, Body: enc.Body, Classify: Classify(mask),
		})
		if err != nil {
			yield(nil, masked(revoked(ctx, err), mask))
			return
		}
		defer resp.Body.Close()
		if inBand(resp.Header) {
			yield(nil, c.inBandFailure(ctx, resp, mask))
			return
		}
		for ch, err := range anthropic.Decode(resp.Body, anthropic.ErrorClassifier(Classify(mask))) {
			if err != nil {
				var f *vocab.Failure
				if errors.As(err, &f) && f.RequestID == "" {
					f.RequestID = resp.RequestID
				}
				err = masked(revoked(ctx, err), mask)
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
		return masked(revoked(ctx, err), mask)
	}
	f := Classify(mask)(resp.Status, resp.Header, body)
	f.Status = resp.Status
	if f.RequestID == "" {
		f.RequestID = resp.RequestID
	}
	scrub(f, mask)
	return f
}

// revocable binds an account attempt to a lease on the account credential:
// when sign-out or a rotation revokes it, the returned context ends with the
// lease's revoked cause and the request with it (DH-D-LLM-5). An api-key
// attempt is not bound. stop releases the lease.
func (c *call) revocable(ctx context.Context) (context.Context, func(), error) {
	if c.kind != account.KindAccount {
		return ctx, func() {}, nil
	}
	lease, err := c.cfg.Secrets.Acquire(ctx, c.cfg.Account.Ref(account.KindAccount))
	if err != nil {
		return ctx, nil, err
	}
	rctx, cancel := context.WithCancelCause(ctx)
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-lease.Revoked():
			cancel(lease.Err())
		case <-done:
		}
	}()
	return rctx, func() {
		close(done)
		<-exited
		lease.Release()
		cancel(nil)
	}, nil
}

// revoked is err, or the aborted failure naming the revocation when the
// attempt's credential was revoked under it.
func revoked(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); herr.Has(cause, secret.ReasonRevoked) {
		return transport.Fail(vocab.CodeAborted, "deepseek: the request ended: %s", cause.Error())
	}
	return err
}

// headers are the attempt's request headers: an api-key route's Headers, or an
// account route's grant as released by the Authorizer, accepting no other kind.
func (c *call) headers(ctx context.Context) (http.Header, error) {
	if c.kind != account.KindAccount {
		key, _, err := c.cfg.Secrets.Resolve(ctx, c.cfg.Key)
		if err != nil {
			return nil, err
		}
		return Headers(key), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Endpoint(c.cfg.BaseURL), nil)
	if err != nil {
		return nil, err
	}
	req.Header = baseHeaders()
	if _, err := c.cfg.Account.Release(ctx, req, string(RouteID), account.KindAccount); err != nil {
		return nil, err
	}
	return req.Header, nil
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
