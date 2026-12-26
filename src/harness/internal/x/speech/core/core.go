// Package core is the registry behind speech.Service (DH-D-XCUA-4, C206): the
// providers by exact id, the selected default, and Transcribe, which checks the
// byte limit, validates the canonical recording and its duration, resolves
// exactly one provider and the language, and calls that provider. A provider
// that fails is never replaced by another one: a recording meant for a local
// recogniser never reaches a cloud one. Nothing is kept.
package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// Defaults of Config.
const (
	DefaultMaxAudioBytes      = 4 << 20
	DefaultMaxDurationSeconds = 120
)

// Config is x.speech's configuration.
type Config struct {
	// DefaultProvider is the provider selected at start; unset selects none.
	DefaultProvider string `json:"defaultProvider,omitempty" dsh:"live"`
	// Language is used when a request names none (auto by default).
	Language string `json:"language,omitempty" dsh:"live"`
	// MaxAudioBytes bounds a request body (4 MiB by default).
	MaxAudioBytes int64 `json:"maxAudioBytes,omitempty"`
	// MaxDurationSeconds bounds a recording's length (120 by default).
	MaxDurationSeconds int `json:"maxDurationSeconds,omitempty"`
}

// WithDefaults fills the unset fields and checks the rest.
func (c Config) WithDefaults() (Config, error) {
	if c.Language == "" {
		c.Language = speech.AutoLanguage
	}
	if c.MaxAudioBytes == 0 {
		c.MaxAudioBytes = DefaultMaxAudioBytes
	}
	if c.MaxDurationSeconds == 0 {
		c.MaxDurationSeconds = DefaultMaxDurationSeconds
	}
	if c.MaxAudioBytes < 44 || c.MaxDurationSeconds < 1 {
		return c, fmt.Errorf("x.speech: maxAudioBytes (%d) and maxDurationSeconds (%d) must be positive", c.MaxAudioBytes, c.MaxDurationSeconds)
	}
	return c, nil
}

// Registry implements speech.Service.
type Registry struct {
	cfg    Config
	notify func(speech.Catalog)
	now    func() time.Time

	mu        sync.Mutex
	providers map[string]speech.Provider
	selected  string
	language  string
	changed   bool // the catalogue changed since it was last told
	telling   bool // a call of announce is telling
}

var _ speech.Service = (*Registry)(nil)

// New returns a registry with cfg (after WithDefaults) selecting
// cfg.DefaultProvider. notify, when set, is called with the catalogue after a
// change, outside the registry's lock and never twice at once; changes made
// while it runs are told together.
func New(cfg Config, notify func(speech.Catalog)) (*Registry, error) {
	cfg, err := cfg.WithDefaults()
	if err != nil {
		return nil, err
	}
	return &Registry{cfg: cfg, notify: notify, now: time.Now, providers: map[string]speech.Provider{}, selected: cfg.DefaultProvider, language: cfg.Language}, nil
}

// Register implements speech.Service.
func (r *Registry) Register(p speech.Provider) (func(), error) {
	id := p.Info().ID
	if strings.TrimSpace(id) == "" {
		return nil, herr.New(speech.ReasonUnknownProvider, "a speech provider has no id")
	}
	r.mu.Lock()
	if _, dup := r.providers[id]; dup {
		r.mu.Unlock()
		return nil, herr.Newf(speech.ReasonUnknownProvider, "a speech provider %q is already registered", id)
	}
	r.providers[id] = p
	r.mu.Unlock()
	r.announce()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			if r.providers[id] == p {
				delete(r.providers, id)
			}
			r.mu.Unlock()
			r.announce()
		})
	}, nil
}

// Catalog implements speech.Service.
func (r *Registry) Catalog() speech.Catalog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.catalogLocked()
}

func (r *Registry) catalogLocked() speech.Catalog {
	c := speech.Catalog{Selected: r.selected, Providers: []speech.Entry{}}
	for id, p := range r.providers {
		c.Providers = append(c.Providers, speech.Entry{Info: p.Info(), Status: p.Status(), Selected: id == r.selected})
	}
	slices.SortFunc(c.Providers, func(a, b speech.Entry) int { return strings.Compare(a.Info.ID, b.Info.ID) })
	return c
}

// Select implements speech.Service, keeping the default language.
func (r *Registry) Select(id string) error {
	r.mu.Lock()
	if id != "" {
		if err := accepts(r.providers[id], id, r.language); err != nil {
			r.mu.Unlock()
			return err
		}
	}
	r.selected = id
	r.mu.Unlock()
	r.announce()
	return nil
}

// accepts reports whether p, registered as id (nil: not registered), recognises
// lang, auto when it is empty: a provider that does not list auto is usable only
// with one of the languages it lists.
func accepts(p speech.Provider, id, lang string) error {
	if p == nil {
		return herr.Newf(speech.ReasonUnknownProvider, "no speech provider %q is registered", id)
	}
	if lang == "" {
		lang = speech.AutoLanguage
	}
	if !p.Info().Supports(lang) {
		return herr.Newf(speech.ReasonUnsupportedLanguage, "speech provider %q does not list language %q", id, lang)
	}
	return nil
}

// MaxAudioBytes is the largest recording a request may carry.
func (r *Registry) MaxAudioBytes() int64 { return r.cfg.MaxAudioBytes }

// Language is the language used when a request names none.
func (r *Registry) Language() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.language
}

// Check reports whether Configure(id, lang) would be accepted: id is empty
// (no provider, with no language but auto), or it is registered and lists
// lang (auto when empty), as Transcribe will require of it.
func (r *Registry) Check(id, lang string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkLocked(id, lang)
}

func (r *Registry) checkLocked(id, lang string) error {
	if id == "" {
		if lang == "" || lang == speech.AutoLanguage {
			return nil
		}
		return herr.Newf(speech.ReasonUnsupportedLanguage, "no speech provider is selected to recognise %q", lang)
	}
	return accepts(r.providers[id], id, lang)
}

// Update accepts c in place when only its live fields (DefaultProvider,
// Language) differ from the running config: they are taken as New takes them,
// so a provider not yet registered may be selected. It reports false, leaving
// everything as it was, when another field changed: the caller restarts.
func (r *Registry) Update(c Config) bool {
	c, err := c.WithDefaults()
	if err != nil || c.MaxAudioBytes != r.cfg.MaxAudioBytes || c.MaxDurationSeconds != r.cfg.MaxDurationSeconds {
		return false
	}
	r.mu.Lock()
	r.selected, r.language = c.DefaultProvider, c.Language
	r.mu.Unlock()
	r.announce()
	return true
}

// Configure selects id and makes lang (auto when empty) the default language,
// as the owner's selection route does.
func (r *Registry) Configure(id, lang string) error {
	r.mu.Lock()
	if err := r.checkLocked(id, lang); err != nil {
		r.mu.Unlock()
		return err
	}
	r.selected, r.language = id, cmp.Or(lang, speech.AutoLanguage)
	r.mu.Unlock()
	r.announce()
	return nil
}

// Transcribe implements speech.Service.
func (r *Registry) Transcribe(ctx context.Context, req speech.Request) (speech.Transcript, error) {
	t, _, err := r.transcribe(ctx, req)
	return t, err
}

// transcribe is Transcribe that also returns req with the provider and language
// the call used: the selection may have changed by the time it fails.
func (r *Registry) transcribe(ctx context.Context, req speech.Request) (speech.Transcript, speech.Request, error) {
	if int64(len(req.WAV)) > r.cfg.MaxAudioBytes {
		return speech.Transcript{}, req, herr.Newf(speech.ReasonTooLarge, "the recording is %d bytes, over the limit of %d", len(req.WAV), r.cfg.MaxAudioBytes)
	}
	rec, err := wave.Parse(req.WAV)
	if err != nil {
		return speech.Transcript{}, req, herr.Wrap(speech.ReasonInvalidAudio, err, "the recording is not a canonical recording")
	}
	if limit := time.Duration(r.cfg.MaxDurationSeconds) * time.Second; rec.Duration > limit {
		return speech.Transcript{}, req, herr.Newf(speech.ReasonInvalidAudio, "the recording lasts %s, over the limit of %s", rec.Duration, limit)
	}
	// One read of the selection: its provider goes with its language.
	r.mu.Lock()
	req.Provider, req.Language = cmp.Or(req.Provider, r.selected), cmp.Or(req.Language, r.language)
	id, lang := req.Provider, req.Language
	p, ok := r.providers[id]
	r.mu.Unlock()
	switch {
	case id == "":
		return speech.Transcript{}, req, herr.New(speech.ReasonUnavailable, "no speech provider is selected")
	case !ok:
		return speech.Transcript{}, req, herr.Newf(speech.ReasonUnknownProvider, "no speech provider %q is registered", id)
	}
	if err := accepts(p, id, lang); err != nil {
		return speech.Transcript{}, req, err
	}
	start := r.now()
	t, err := p.Transcribe(ctx, req.WAV, lang)
	if err != nil {
		return speech.Transcript{}, req, asSpeechError(id, err)
	}
	if t.AudioSeconds == 0 {
		t.AudioSeconds = rec.Seconds()
	}
	if t.RecognitionSeconds == 0 {
		t.RecognitionSeconds = r.now().Sub(start).Seconds()
	}
	return t, req, nil
}

// asSpeechError keeps a provider's speech reason and gives any other failure
// speech/failed (speech/timeout for a deadline), so a caller sees only the
// reasons of the contract.
func asSpeechError(id string, err error) error {
	for _, reason := range speech.Reasons {
		if herr.Has(err, reason) {
			return err
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return herr.Wrap(speech.ReasonTimeout, err, fmt.Sprintf("speech provider %q ran past its deadline", id))
	}
	return herr.Wrap(speech.ReasonFailed, err, fmt.Sprintf("speech provider %q failed", id))
}

// announce tells notify the catalogue. One call tells at a time and tells again
// what changed meanwhile, so the last catalogue told is always the current one.
func (r *Registry) announce() {
	if r.notify == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changed = true
	if r.telling {
		return
	}
	r.telling = true
	defer func() { r.telling = false }()
	for r.changed {
		r.changed = false
		r.tell(r.catalogLocked())
	}
}

// tell calls notify outside the lock, which its caller holds.
func (r *Registry) tell(c speech.Catalog) {
	r.mu.Unlock()
	defer r.mu.Lock()
	r.notify(c)
}
