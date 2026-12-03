// Package skill is the skill registry of DH-D-CONTEXT-8 (component C106,
// context-compaction-skill.md §6.1, DH-ADR-CONTEXT-7): one provider path into
// the registry, precedence across source classes, the shadowed list, each
// provider's last-good catalogue and status, and the invocation policy of a
// load. A skill is text: loading one reads one file and starts nothing.
package skill

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Class is a source class (context-compaction-skill.md §6.2, "Skill trust").
type Class string

// The source classes, in precedence order: a project skill shadows every
// other class of the same name, an embedded one shadows none.
const (
	ClassProject  Class = "project"
	ClassCustom   Class = "custom"
	ClassUser     Class = "user"
	ClassPlugin   Class = "plugin"
	ClassEmbedded Class = "embedded"
)

var classOrder = map[Class]int{ClassProject: 0, ClassCustom: 1, ClassUser: 2, ClassPlugin: 3, ClassEmbedded: 4}

// Valid reports whether c is one of the five classes.
func (c Class) Valid() bool { _, ok := classOrder[c]; return ok }

// Invoker says who asks for a skill body: the model through the skill tool,
// or the user through a structured reference.
type Invoker string

// The invokers of Registry.Load.
const (
	ByModel Invoker = "model"
	ByUser  Invoker = "user"
)

// The error codes of a load (context-compaction-skill.md §6.2, the skill tool).
const (
	CodeInvalidName       herr.Reason = "skill/invalid-name"
	CodeNotFound          herr.Reason = "skill/not-found"
	CodeNotModelInvocable herr.Reason = "skill/not-model-invocable"
	CodeNotUserInvocable  herr.Reason = "skill/not-user-invocable"
	CodeTooLarge          herr.Reason = "skill/too-large"
	CodeReadFailed        herr.Reason = "skill/read-failed"
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ValidName reports whether name is a skill name: lower-case letters, digits,
// '.', '_' and '-', starting with a letter or digit, at most 64 bytes.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// Lookup is what a provider lists for: Dir is the absolute working directory
// of the session asking; a provider without per-directory skills ignores it.
type Lookup struct {
	Dir string `json:"dir,omitempty"`
}

// View is what the registry answers for; it is the providers' Lookup.
type View = Lookup

// Candidate is one skill a provider found.
type Candidate struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	WhenToUse   string `json:"whenToUse,omitempty"`
	// ModelInvocable and UserInvocable are the invocation policy; a provider
	// sets both true unless the skill opts out.
	ModelInvocable bool `json:"modelInvocable"`
	UserInvocable  bool `json:"userInvocable"`
	// Path is the file the body is read from; Dir is the bundle directory
	// when the skill is one, else "".
	Path string `json:"path,omitempty"`
	Dir  string `json:"dir,omitempty"`
	// Diagnostics name what of the definition was ignored (an
	// authority-claiming key, for example).
	Diagnostics []string `json:"diagnostics,omitempty"`
}

// Skipped is a definition a provider or the registry refused, and why.
// Transient says it could not be read (rather than was refused for what it
// says); the registry keeps its last-good value.
type Skipped struct {
	Name      string `json:"name,omitempty"`
	Path      string `json:"path,omitempty"`
	Reason    string `json:"reason"`
	Provider  string `json:"provider,omitempty"`
	Transient bool   `json:"transient,omitempty"`
}

// Observation is one listing of a provider. Incomplete says some of its places
// could not be read, so a skill may be missing from Candidates; the registry
// then keeps the provider's last-good candidates of the missing names.
type Observation struct {
	Candidates []Candidate
	Skipped    []Skipped
	Incomplete bool
}

// Body is a loaded skill: its text without front matter, the digest and size
// of the file it came from, and the files of its bundle (one level, sorted).
type Body struct {
	Text               string   `json:"text"`
	Digest             string   `json:"digest"`
	Bytes              int      `json:"bytes"`
	Resources          []string `json:"resources,omitempty"`
	ResourcesTruncated bool     `json:"resourcesTruncated,omitempty"`
}

// Provider lists and loads the skills of one place.
type Provider interface {
	List(ctx context.Context, l Lookup) (Observation, error)
	Load(ctx context.Context, l Lookup, c Candidate) (Body, error)
}

// ProviderOptions describe one registration. Name is unique in the registry;
// Class is the class of every skill the provider lists; a lower Rank wins
// within a class, then the earlier registration. MaxAge is how long a listing
// is reused (zero: until Invalidate); Deadline bounds one call (zero: the
// registry's ProviderTimeout).
type ProviderOptions struct {
	Name     string
	Class    Class
	Rank     int
	MaxAge   time.Duration
	Deadline time.Duration
}

// Entry is a candidate as the registry merged it.
type Entry struct {
	Candidate
	Class    Class  `json:"class"`
	Provider string `json:"provider"`
	// ShadowedBy names the class of the winner, on a shadowed entry.
	ShadowedBy Class `json:"shadowedBy,omitempty"`
}

// The states of a provider in a catalogue.
const (
	StateOK     = "ok"
	StateStale  = "stale"  // the call failed; its last-good listing is used
	StateFailed = "failed" // the call failed and there is no last-good listing
)

// ProviderStatus is one provider's state in a catalogue.
type ProviderStatus struct {
	Name     string    `json:"name"`
	Class    Class     `json:"class"`
	State    string    `json:"state"`
	Error    string    `json:"error,omitempty"`
	ListedAt time.Time `json:"listedAt,omitzero"`
}

// Catalogue is one merged answer: the winner of each name sorted by name, the
// entries they shadow, the skipped definitions, the disabled winners, and the
// status of each provider. Incomplete says discovery was not whole.
type Catalogue struct {
	Entries    []Entry          `json:"entries"`
	Shadowed   []Entry          `json:"shadowed,omitempty"`
	Skipped    []Skipped        `json:"skipped,omitempty"`
	Disabled   []Entry          `json:"disabled,omitempty"`
	Providers  []ProviderStatus `json:"providers"`
	Incomplete bool             `json:"incomplete,omitempty"`
}

// Lookup is the entry named name, if the catalogue lists it.
func (c Catalogue) Lookup(name string) (Entry, bool) {
	for _, e := range c.Entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// Definition is a loaded skill: its entry and its body.
type Definition struct {
	Entry
	Body Body `json:"body"`
}

// Registry is the skill service (UP-SVC-skills).
type Registry interface {
	RegisterProvider(owner *cordis.Context, p Provider, o ProviderOptions) (*cordis.EffectHandle, error)
	// Snapshot is the merged catalogue for v.
	Snapshot(ctx context.Context, v View) (Catalogue, error)
	// Load is the body of the skill name for v, checked against the
	// invocation policy of by.
	Load(ctx context.Context, v View, name string, by Invoker) (Definition, error)
}

// Key is the skill registry.
var Key = cordis.NewServiceKey[Registry]("skill.registry")

// Change is the payload of Changed.
type Change struct {
	Provider string
	Revision uint64
}

// Changed (UP-EVT-skills/change) is sent after a provider registers, leaves
// or invalidates its listing.
var Changed = cordis.NewEvent[Change]("skills/change")

// Config is skill.Config (UP-CFG-dsh-skill).
type Config struct {
	// CacheEntries bounds the listings kept, one per provider and directory.
	CacheEntries int `json:"cacheEntries,omitempty"`
	// ProviderTimeout bounds a provider call without its own deadline.
	ProviderTimeout time.Duration `json:"providerTimeout,omitempty"`
	// Disabled names skills Snapshot leaves out whatever their source; they
	// are listed in Catalogue.Disabled.
	Disabled []string `json:"disabled,omitempty"`
}

// Default is the configuration with every default.
func Default() Config { return Config{CacheEntries: 128, ProviderTimeout: 5 * time.Second} }

func (c Config) withDefaults() Config {
	d := Default()
	if c.CacheEntries <= 0 {
		c.CacheEntries = d.CacheEntries
	}
	if c.ProviderTimeout <= 0 {
		c.ProviderTimeout = d.ProviderTimeout
	}
	return c
}

// Validate refuses a disabled name that is not a skill name.
func (c Config) Validate() error {
	for _, n := range c.Disabled {
		if !ValidName(n) {
			return fmt.Errorf("skill: disabled %q is not a skill name", n)
		}
	}
	return nil
}

// Static wraps in-memory definitions as a provider; each Definition's
// Candidate and Body are served as given.
func Static(defs ...Definition) Provider { return static(defs) }

type static []Definition

func (s static) List(context.Context, Lookup) (Observation, error) {
	o := Observation{}
	for _, d := range s {
		o.Candidates = append(o.Candidates, d.Candidate)
	}
	return o, nil
}

func (s static) Load(_ context.Context, _ Lookup, c Candidate) (Body, error) {
	for _, d := range s {
		if d.Name == c.Name {
			return d.Body, nil
		}
	}
	return Body{}, herr.Newf(CodeNotFound, "skill %q is not provided", c.Name)
}

// NoPlugins is a provider that lists nothing. Plugin skills are not served by
// it: each running plugin granted skills.provide registers its own provider,
// plugin:<id> (wire/plugin/host, DH-D-EXT-5, H-12).
type NoPlugins struct{}

// List lists nothing.
func (NoPlugins) List(context.Context, Lookup) (Observation, error) { return Observation{}, nil }

// Load finds nothing.
func (NoPlugins) Load(_ context.Context, _ Lookup, c Candidate) (Body, error) {
	return Body{}, herr.Newf(CodeNotFound, "skill %q: no such skill", c.Name)
}
