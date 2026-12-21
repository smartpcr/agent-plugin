// Package featureguide is the feature guide (DH-D-XMISC-5, C233,
// x-recommendations-misc.md §6.1): a skill provider with one skill,
// optional-features, that the model alone may load. Its body is an embedded
// policy text and a catalogue built at load time from the plugins listing
// (plugins.List, the listing plugins.Manager.List answers): one row per
// optional bundle with its id, title and description in the configured
// language, and its state. The component registers no tool, so the model can
// point to a feature and never switch one on: the owner does, on the plugins
// page or with `dsh plugin enable <group>`.
package featureguide

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the component and the skill provider's registration; SkillName the
// one skill it lists.
const (
	Name      = "x.feature-guide"
	SkillName = "optional-features"
)

// The states of an optional bundle in the catalogue: partly is a group that is
// on with an entry under it switched off.
const (
	StateOn     = "on"
	StateOff    = "off"
	StatePartly = "partly"
)

//go:embed skills/optional-features.md
var policy string

// optionalPrefix is the id prefix of an optional bundle's group
// (profile.OptionalPrefix, DH-ADR-BOOT-13).
const optionalPrefix = "x."

// texts are the catalogue keys of each optional bundle's title and description,
// by the group id its x.*.yml bundle inserts.
var texts = map[string][2]msg.Key{
	"x.reasoning-translation": {msg.FeatureGuideReasoningTranslation, msg.FeatureGuideReasoningTranslationDesc},
	"x.feature-guide":         {msg.FeatureGuideFeatureGuide, msg.FeatureGuideFeatureGuideDesc},
	"x.browser":               {msg.FeatureGuideBrowserMCP, msg.FeatureGuideBrowserMCPDesc},
	"x.computermcp":           {msg.FeatureGuideComputerMCP, msg.FeatureGuideComputerMCPDesc},
}

// Config is the component's configuration.
type Config struct {
	// Language is the language of the catalogue's titles and descriptions,
	// one of ui.Langs; empty is English.
	Language string `json:"language,omitempty"`
}

// Validate refuses a language the message catalogue lacks.
func (c Config) Validate() error {
	if c.Language != "" && !slices.Contains(ui.Langs, c.Language) {
		return fmt.Errorf("feature-guide: language %q is not one of %v", c.Language, ui.Langs)
	}
	return nil
}

// Row is one optional bundle of the catalogue.
type Row struct {
	ID          string
	Title       string
	Description string
	State       string
}

// Rows are the optional bundles of list, in its order: each top-level group
// with the "x." prefix, titled and described in lang (English when lang lacks
// the text).
func Rows(list []plugins.Info, lang string) []Row {
	var out []Row
	for _, g := range list {
		if !g.Group || !strings.HasPrefix(g.ID, optionalPrefix) || strings.Contains(g.ID, loader.Separator) {
			continue
		}
		r := Row{ID: g.ID, Title: g.ID, State: StateOff}
		if k, ok := texts[g.ID]; ok {
			r.Title, r.Description = text(lang, k[0]), text(lang, k[1])
		}
		if !g.Disabled {
			r.State = StateOn
			for _, e := range list {
				if e.Disabled && strings.HasPrefix(e.ID, g.ID+loader.Separator) {
					r.State = StatePartly
					break
				}
			}
		}
		out = append(out, r)
	}
	return out
}

func text(lang string, k msg.Key) string {
	if s := msg.Table(lang)[k]; s != "" {
		return s
	}
	return msg.Table("en")[k]
}

// Body is the skill text: the policy and the catalogue of rows.
func Body(rows []Row) string {
	var b strings.Builder
	b.WriteString(policy)
	b.WriteString("\nOptional features in this installation:\n\n")
	if len(rows) == 0 {
		b.WriteString("- none: this installation has no optional feature.\n")
	}
	for _, r := range rows {
		fmt.Fprintf(&b, "- %s (%s): %s", r.ID, r.State, r.Title)
		if r.Description != "" {
			fmt.Fprintf(&b, ". %s", r.Description)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Provider lists optional-features and builds its body from Plugins at each load.
type Provider struct {
	// Plugins is the plugins listing; it fails when no profile configuration
	// is running.
	Plugins func(ctx context.Context) ([]plugins.Info, error)
	Lang    string
}

// Options are the options Provider registers under: embedded, so every other
// class shadows it.
func Options() skill.ProviderOptions {
	return skill.ProviderOptions{Name: Name, Class: skill.ClassEmbedded}
}

var candidate = skill.Candidate{
	Name:           SkillName,
	Description:    "The optional features of this installation, whether each is on, and where the owner switches one on.",
	WhenToUse:      "The user wishes for something an optional feature could do, or asks what can be switched on.",
	ModelInvocable: true,
}

// List lists optional-features, for the model only.
func (Provider) List(context.Context, skill.Lookup) (skill.Observation, error) {
	return skill.Observation{Candidates: []skill.Candidate{candidate}}, nil
}

// Load is the policy and the catalogue as the plugins listing has it now.
func (p Provider) Load(ctx context.Context, _ skill.Lookup, c skill.Candidate) (skill.Body, error) {
	if c.Name != SkillName {
		return skill.Body{}, herr.Newf(skill.CodeNotFound, "skill %q: the feature guide has no such skill", c.Name)
	}
	list, err := p.Plugins(ctx)
	if err != nil {
		return skill.Body{}, herr.Wrap(skill.CodeReadFailed, err, "skill "+SkillName+": the plugins listing")
	}
	data := Body(Rows(list, p.Lang))
	sum := sha256.Sum256([]byte(data))
	return skill.Body{Text: data, Digest: hex.EncodeToString(sum[:]), Bytes: len(data)}, nil
}

// Component is x.feature-guide: it registers the provider with the skill
// registry for its lifetime, and registers no tool. At each load it lists
// through the running host's profile configuration (plugins.LiveKey), which a
// reloading profile provides; a profile without reload (headless) lists the
// loader's composed tree (Tree).
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	reg, err := skill.Key.Get(ctx)
	if err != nil {
		return err
	}
	p := Provider{Lang: cfg.Language, Plugins: func(context.Context) ([]plugins.Info, error) {
		if live, ok := plugins.LiveKey.Lookup(ctx); ok {
			return plugins.List(live.Config, nil, live.Required), nil
		}
		if l, ok := loader.Key.Lookup(ctx); ok {
			return Tree(l.Snapshot()), nil
		}
		return nil, fmt.Errorf("no profile configuration is running")
	}}
	_, err = reg.RegisterProvider(ctx, p, Options())
	return err
}, cordis.WithInject(skill.Key.Name()))

// Tree is the listing of a composed tree no reload follows: each entry by its
// tree id, with its name, group and disabled state.
func Tree(entries []loader.EntryOptions) []plugins.Info {
	var out []plugins.Info
	var walk func(prefix string, es []loader.EntryOptions)
	walk = func(prefix string, es []loader.EntryOptions) {
		for _, e := range es {
			id := prefix + e.ID
			out = append(out, plugins.Info{ID: id, Name: e.Name, Group: e.Group, Disabled: e.Disabled})
			walk(id+loader.Separator, e.Children)
		}
	}
	walk("", entries)
	return out
}
