// Package translate is the reasoning translation seam (X6, x-recommendations-misc.md
// §6.1; DH-D-XMISC-1): one settled reasoning paragraph, read from its committed
// assistant/message event, is translated by one chosen provider. Every request is
// in the log before it is sent: translation/request is appended and flushed, only
// then does the provider's Send run, and exactly one translation/outcome settles
// it. The fold translations maps a result's identity (a digest of the text, both
// language tags, the provider id and its recipe) to the seq of its ok outcome, so
// a saved result is read, never sent again. Nothing is retried and no other
// provider is tried. The component is default-off: only the optional group
// x.reasoning-translation mounts it.
package translate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"golang.org/x/text/language"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons a translation operation fails with.
const (
	CodeInvalid           herr.Reason = "translate/invalid"
	CodeNotTranslatable   herr.Reason = "translate/not-translatable"
	CodeUnknownProvider   herr.Reason = "translate/unknown-provider"
	CodeUnavailable       herr.Reason = "translate/unavailable"
	CodeFailed            herr.Reason = "translate/failed"
	CodeDuplicateProvider herr.Reason = "translate/duplicate-provider"
)

// Purpose is the auxiliary purpose a model translation is attributed to.
const Purpose = "translation"

// Class is what kind of party a provider sends text to.
type Class string

// The classes.
const (
	// ClassModel sends to a model route the user configured.
	ClassModel Class = "model"
	// ClassWeb sends to a web endpoint the project does not control.
	ClassWeb Class = "web"
)

// Fragment is one settled reasoning paragraph: the assistant/message event at
// Seq, its block Block (an index into the message's blocks, a reasoning block)
// and the paragraph Para of that block's text (Paragraphs). The host reads its
// text; no caller supplies it.
type Fragment struct {
	Seq   event.Seq `json:"seq"`
	Block int       `json:"block"`
	Para  int       `json:"para"`
}

// Spec is which provider translates, from which language into which. Source may
// be undetermined (language.Und): the provider detects it.
type Spec struct {
	Provider string
	Source   language.Tag
	Target   language.Tag
}

// ParseSpec parses the two tags of a Spec; a tag that does not parse is
// translate/invalid, refused before any request. An empty source is
// undetermined; the target is required.
func ParseSpec(provider, source, target string) (Spec, error) {
	sp := Spec{Provider: provider, Source: language.Und}
	var err error
	if source != "" {
		if sp.Source, err = language.Parse(source); err != nil {
			return Spec{}, herr.Wrap(CodeInvalid, err, "translate: source language")
		}
	}
	if sp.Target, err = language.Parse(target); err != nil || sp.Target == language.Und {
		return Spec{}, herr.Newf(CodeInvalid, "translate: target language %q is not a language tag", target)
	}
	return sp, nil
}

// Status is one provider as Providers lists it.
type Status struct {
	ID        string `json:"id"`
	Class     Class  `json:"class"`
	Available bool   `json:"available"`
	// Reason is why the provider is not available; empty when it is.
	Reason string `json:"reason,omitempty"`
}

// Input is what a provider prepares a request from.
type Input struct {
	Text   string
	Source language.Tag
	Target language.Tag
	// Route is the session's logged main route, empty when none is logged.
	Route vocab.RouteID
}

// Request is the exact request, as data: the payload of translation/request.
// The service fills Provider, Recipe, the tags, Fragment, Piece and Text; a
// provider fills the rest in Prepare.
type Request struct {
	Provider string   `json:"provider"`
	Recipe   string   `json:"recipe"`
	Source   string   `json:"source,omitempty"`
	Target   string   `json:"target"`
	Fragment Fragment `json:"fragment"`
	// Piece is the part of a paragraph longer than Config.MaxTextRunes, from 0.
	Piece int    `json:"piece,omitempty"`
	Text  string `json:"text"`
	// Route, Model, System, MaxOutputTokens and Effort are a model request's.
	Route           vocab.RouteID `json:"route,omitempty"`
	Model           string        `json:"model,omitempty"`
	System          string        `json:"system,omitempty"`
	MaxOutputTokens int           `json:"max_output_tokens,omitempty"`
	Effort          string        `json:"effort,omitempty"`
	// Endpoint is a web request's address.
	Endpoint string `json:"endpoint,omitempty"`

	// Seq is the committed translation/request; set by the service before Send.
	Seq event.Seq `json:"-"`
	// Committed is the model request rebuilt from the committed event (a
	// request with a Route only); set by the service before Send.
	Committed session.Request `json:"-"`
}

// Usage is what one Send consumed, when the provider reports it.
type Usage struct {
	Tokens   *vocab.Usage
	ServedBy string
}

// Provider translates one piece of text. It is registered by id in Providers.
type Provider interface {
	ID() string
	Class() Class
	// Recipe names how the provider builds a request; a change in it is a new
	// identity, so an old result is not shown for a new recipe.
	Recipe() string
	// Prepare returns what will be sent, as data, before anything is sent.
	Prepare(in Input) (Request, error)
	// Send sends rq once and returns the translation.
	Send(ctx context.Context, rq Request) (text string, u Usage, err error)
}

// Checker is a Provider that can be unavailable: a web provider whose sender is
// off or whose permit the sharing gate does not grant.
type Checker interface {
	Available(ctx context.Context) (ok bool, reason string)
}

// Timed is a Provider with its own timeout in place of Config.Timeout.
type Timed interface {
	Timeout() time.Duration
}

// Config is translate.Config (x-recommendations-misc.md §6.2).
type Config struct {
	// MaxTextRunes is the most text one request carries (at least 2); a
	// longer paragraph is split at sentence or rune boundaries.
	MaxTextRunes int `json:"maxTextRunes,omitempty"`
	// Timeout bounds one Send of a provider that sets none.
	Timeout time.Duration `json:"timeout,omitempty"`
}

func (c Config) withDefaults() Config {
	if c.MaxTextRunes <= 0 {
		c.MaxTextRunes = 4000
	}
	c.MaxTextRunes = max(c.MaxTextRunes, 2)
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Second
	}
	return c
}

// Key provides the *Service.
var Key = cordis.NewServiceKey[*Service]("translate")

// Identity is a result's identity: the digest of the text, both tags, the
// provider id and its recipe.
func Identity(text, source, target, provider, recipe string) string {
	data, _ := json.Marshal([]string{text, source, target, provider, recipe})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (rq Request) identity() string {
	return Identity(rq.Text, rq.Source, rq.Target, rq.Provider, rq.Recipe)
}

// tag is t as a request carries it: "" for undetermined.
func tag(t language.Tag) string {
	if t == language.Und {
		return ""
	}
	return t.String()
}

// Providers is the registry of providers by id.
type Providers struct {
	mu sync.Mutex
	m  map[string]Provider
}

// NewProviders is an empty registry.
func NewProviders() *Providers { return &Providers{m: map[string]Provider{}} }

// Register adds p under its id and returns its release; an id registered twice
// is translate/duplicate-provider.
func (r *Providers) Register(p Provider) (release func(), err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := p.ID()
	if id == "" {
		return nil, herr.New(CodeInvalid, "translate: a provider needs an id")
	}
	if _, ok := r.m[id]; ok {
		return nil, herr.Newf(CodeDuplicateProvider, "translate: provider %q is registered twice", id)
	}
	r.m[id] = p
	return sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.m, id)
	}), nil
}

// Get is the provider id; an id not registered is translate/unknown-provider.
func (r *Providers) Get(id string) (Provider, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.m[id]; ok {
		return p, nil
	}
	return nil, herr.Newf(CodeUnknownProvider, "translate: no provider %q", id)
}

// List is the registered providers: model-class providers, which send nothing
// off the machine's chosen route, before web-class ones, each by id. The order
// does not depend on which component registered first.
func (r *Providers) List() []Provider {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Provider, 0, len(r.m))
	for _, p := range r.m {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Provider) int {
		if c := cmp.Compare(classRank(a.Class()), classRank(b.Class())); c != 0 {
			return c
		}
		return cmp.Compare(a.ID(), b.ID())
	})
	return out
}

// classRank places model-class providers first and any other class after web.
func classRank(c Class) int {
	switch c {
	case ClassModel:
		return 0
	case ClassWeb:
		return 1
	}
	return 2
}
