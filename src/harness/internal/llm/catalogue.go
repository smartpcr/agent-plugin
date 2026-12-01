package llm

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReasonUnknownRoute is the reason of a catalogue lookup for an id the catalogue
// does not hold exactly.
const ReasonUnknownRoute herr.Reason = "llm/unknown-route"

// ErrUnknownRoute matches every *UnknownRouteError under errors.Is.
var ErrUnknownRoute = errors.New(string(ReasonUnknownRoute))

// UnknownRouteError is returned by Catalogue.Lookup for an id that is not one of
// the catalogue's ids byte for byte: no prefix, case folding or trimming is ever
// applied (H-2, H-5).
type UnknownRouteError struct {
	ID vocab.RouteID
}

func (e *UnknownRouteError) Error() string {
	return fmt.Sprintf("%s: %q is not a catalogued route", ReasonUnknownRoute, string(e.ID))
}

// Reason is the error's herr reason, llm/unknown-route.
func (e *UnknownRouteError) Reason() string { return string(ReasonUnknownRoute) }

// Is reports ErrUnknownRoute.
func (e *UnknownRouteError) Is(target error) bool { return target == ErrUnknownRoute }

// ImageBudget is how many images, of what size, one request to a model may
// carry; image admission (storage/attachments) downscales to MaxEdge. The zero
// value accepts no image.
type ImageBudget struct {
	// MaxImages is the number of images one request may carry.
	MaxImages int
	// MaxBytes is the largest encoded image the model accepts.
	MaxBytes int64
	// MaxEdge is the longest side, in pixels, the model is sent.
	MaxEdge int
}

// Accepts reports whether the budget admits any image.
func (b ImageBudget) Accepts() bool { return b.MaxImages > 0 }

func (b ImageBudget) validate() error {
	if b.MaxImages < 0 || b.MaxBytes < 0 || b.MaxEdge < 0 {
		return errors.New("a negative image limit")
	}
	if b.Accepts() && (b.MaxBytes == 0 || b.MaxEdge == 0) {
		return errors.New("an image budget with images needs a byte and an edge limit")
	}
	return nil
}

// Price is a model's list price in micro-US-dollars per million tokens, by the
// four disjoint usage counters of vocab.Usage. A nil *Price is unknown, never
// free.
type Price struct {
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
}

// Entry is one model of the catalogue: the facts the runtime, the image
// admission and the meter read, keyed by the exact id a user selects.
type Entry struct {
	// ID is the exact id a user, a session or an SDK client names, for example
	// "deepseek/deepseek-chat".
	ID vocab.RouteID
	// Route is the registered runtime route that serves the model.
	Route vocab.RouteID
	// Model is the model name sent on Route.
	Model string
	// Wire is Route's protocol.
	Wire Wire
	// DisplayName is the name shown to a person (U-K2-11).
	DisplayName string
	// ContextWindow is the model's input limit in tokens.
	ContextWindow int
	// Images is the model's image budget; zero accepts none.
	Images ImageBudget
	// Price is the list price; nil is unknown.
	Price *Price
}

func (e Entry) clone() Entry {
	if e.Price != nil {
		p := *e.Price
		e.Price = &p
	}
	return e
}

func (e Entry) validate() error {
	if err := e.ID.Validate(); err != nil {
		return err
	}
	if err := e.Route.Validate(); err != nil {
		return fmt.Errorf("llm: catalogue entry %q: %w", e.ID, err)
	}
	if e.Model == "" || strings.TrimSpace(e.Model) != e.Model {
		return fmt.Errorf("llm: catalogue entry %q has a blank or padded model name", e.ID)
	}
	if err := e.Wire.Validate(); err != nil {
		return fmt.Errorf("llm: catalogue entry %q: %w", e.ID, err)
	}
	if strings.TrimSpace(e.DisplayName) == "" {
		return fmt.Errorf("llm: catalogue entry %q has no display name", e.ID)
	}
	if e.ContextWindow <= 0 {
		return fmt.Errorf("llm: catalogue entry %q has no context window", e.ID)
	}
	if err := e.Images.validate(); err != nil {
		return fmt.Errorf("llm: catalogue entry %q: %w", e.ID, err)
	}
	if p := e.Price; p != nil && (p.Input < 0 || p.Output < 0 || p.CacheRead < 0 || p.CacheWrite < 0) {
		return fmt.Errorf("llm: catalogue entry %q has a negative price", e.ID)
	}
	return nil
}

// Catalogue is an immutable table of models with one default (C87). It
// validates a route by exact id; it never restricts what a route may be sent
// (DH-ADR-LLM-6): it only names the models a person or a client may select.
type Catalogue struct {
	entries map[vocab.RouteID]Entry
	order   []vocab.RouteID
	def     vocab.RouteID
}

// CatalogueKey is the model catalogue's service key. A tree that provides it
// gives each new agent the catalogue's (or the user's saved) default model.
var CatalogueKey = cordis.NewServiceKey[*Catalogue]("llm.catalogue")

// NewCatalogue is the catalogue of entries with def as its default. An invalid
// entry, a repeated id or a default that is not one of the ids fails.
func NewCatalogue(def vocab.RouteID, entries ...Entry) (*Catalogue, error) {
	c := &Catalogue{entries: make(map[vocab.RouteID]Entry, len(entries)), def: def}
	for _, e := range entries {
		if err := e.validate(); err != nil {
			return nil, err
		}
		if _, dup := c.entries[e.ID]; dup {
			return nil, fmt.Errorf("llm: catalogue entry %q is listed twice", e.ID)
		}
		c.entries[e.ID] = e.clone()
		c.order = append(c.order, e.ID)
	}
	if _, ok := c.entries[def]; !ok {
		return nil, fmt.Errorf("llm: the catalogue default %q is not one of its entries", def)
	}
	return c, nil
}

// Lookup is the entry whose id equals id byte for byte, or an
// *UnknownRouteError (reason llm/unknown-route).
func (c *Catalogue) Lookup(id vocab.RouteID) (Entry, error) {
	e, ok := c.entries[id]
	if !ok {
		return Entry{}, &UnknownRouteError{ID: id}
	}
	return e.clone(), nil
}

// Default is the catalogue's default entry.
func (c *Catalogue) Default() Entry { return c.entries[c.def].clone() }

// Entries is every entry, in declaration order.
func (c *Catalogue) Entries() []Entry {
	out := make([]Entry, 0, len(c.order))
	for _, id := range c.order {
		out = append(out, c.entries[id].clone())
	}
	return out
}

// IDs is every entry id, sorted.
func (c *Catalogue) IDs() []vocab.RouteID {
	out := slices.Clone(c.order)
	slices.Sort(out)
	return out
}
