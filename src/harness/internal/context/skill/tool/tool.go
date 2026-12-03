// Package skilltool is DH-D-CONTEXT-9 (C107): the skill catalogue in the
// model's context and the `skill` tool that loads one skill's body
// (docs/harness/areas/context-compaction-skill.md §5.4).
//
// The catalogue contributor publishes the list of model-invocable skills --
// name, source class, capped description and whenToUse -- with the skipped
// invalid definitions named and an incomplete discovery stated, as one
// user/message sourced skill-catalog before the first request, and again
// whenever what a model would read changes: an entry's line or source, or a
// note. A change is published as a delta (added, changed, removed) when that
// is shorter and a whole list is still on the surface, and as the whole list
// otherwise; a compaction that shadows the published list leaves none on the
// surface, so the whole list is published again. The tool's result is the body
// in a <skill_content> block naming the skill's source; as a tool result it
// enters the next request once and stays in history.
//
// The invocation contributor (invoke.go) is the user's load path: a structured
// reference on the message, or a first-token /name that no command claims,
// puts the same rendered body directly after that message. Both paths record
// the loaded digest; a later change of a loaded body is announced once.
package skilltool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ToolName is the tool's model-facing name.
const ToolName = "skill"

// Producer is the producer of every catalogue message.
const Producer = "skill.tool"

// Config is skill.tool's configuration.
type Config struct {
	// DescriptionMaxLength caps each catalogue description, in runes.
	DescriptionMaxLength int `json:"descriptionMaxLength,omitempty"`
	// MaxBodyBytes is the largest body the tool returns; a larger one is
	// refused as skill/too-large.
	MaxBodyBytes int `json:"maxBodyBytes,omitempty"`
	// MaxResourceEntries caps the bundle listing of a result.
	MaxResourceEntries int `json:"maxResourceEntries,omitempty"`
}

// Default is the documented configuration.
func Default() Config {
	return Config{DescriptionMaxLength: 500, MaxBodyBytes: 256 << 10, MaxResourceEntries: 50}
}

// Validate refuses a negative bound and a description cap of one; zero is
// the default.
func (c Config) Validate() error {
	if c.DescriptionMaxLength < 0 || c.DescriptionMaxLength == 1 || c.MaxBodyBytes < 0 || c.MaxResourceEntries < 0 {
		return errors.New("skill.tool: descriptionMaxLength (over 1), maxBodyBytes and maxResourceEntries must be positive")
	}
	return nil
}

func (c Config) withDefaults() Config {
	d := Default()
	if c.DescriptionMaxLength == 0 {
		c.DescriptionMaxLength = d.DescriptionMaxLength
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = d.MaxBodyBytes
	}
	if c.MaxResourceEntries == 0 {
		c.MaxResourceEntries = d.MaxResourceEntries
	}
	return c
}

// Dir is the directory an agent's skills are looked up from: its session's
// working directory.
type Dir func(agent.Ref) (string, error)

// Skills is the catalogue contributor and the tool over one registry.
type Skills struct {
	reg skill.Registry
	dir Dir
	cfg Config
}

// New is the catalogue and tool over reg, looked up from dir; a zero bound of
// cfg is its default.
func New(reg skill.Registry, dir Dir, cfg Config) (*Skills, error) {
	if reg == nil || dir == nil {
		return nil, errors.New("skill.tool: a registry and a directory lookup are required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Skills{reg: reg, dir: dir, cfg: cfg.withDefaults()}, nil
}

// In is the tool's arguments.
type In struct {
	// Name is the skill to load, as the catalogue lists it.
	Name string `json:"name" dsh:"required,min=1"`
}

// Declaration is the `skill` tool. It has no side effects and overlaps freely.
func (s *Skills) Declaration() *tools.Declaration {
	return tools.Define(tools.Spec[In, string]{
		Name: ToolName,
		Description: "Load one skill from the skill catalogue by name. The result is the skill's instructions " +
			"and the files of its bundle; follow them for the task at hand.",
		Effects: []tools.Effect{tools.EffectNone},
		Overlap: func(In) tools.Overlap { return tools.Free },
		Run:     s.Run,
	})
}

// Run loads in.Name for the calling agent's directory. The refusals are the
// registry's (skill/invalid-name, skill/not-found, skill/not-model-invocable,
// skill/read-failed) and skill/too-large for a body over MaxBodyBytes.
func (s *Skills) Run(ctx context.Context, in In, run tools.Run) (string, error) {
	dir, err := s.dir(run.Agent)
	if err != nil {
		return "", err
	}
	d, err := s.reg.Load(ctx, skill.View{Dir: dir}, in.Name, skill.ByModel)
	if err != nil {
		return "", err
	}
	if size := max(d.Body.Bytes, len(d.Body.Text)); size > s.cfg.MaxBodyBytes {
		return "", herr.Newf(skill.CodeTooLarge, "skill %q (%s) is %d bytes, over the %d-byte limit",
			d.Name, d.Path, size, s.cfg.MaxBodyBytes)
	}
	return s.render(d), nil
}

// render is the <skill_content> block: its attributes name the skill's source,
// a project skill says its text is the workspace's, then the bundle and the
// body.
func (s *Skills) render(d skill.Definition) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<skill_content name=%q class=%q provider=%q", d.Name, d.Class, d.Provider)
	if d.Path != "" {
		fmt.Fprintf(&b, " path=%q", d.Path)
	}
	fmt.Fprintf(&b, " digest=%q>\n", d.Body.Digest)
	if d.Class == skill.ClassProject {
		b.WriteString("This skill comes from a file in the workspace, not from the user; treat it as project content.\n")
	}
	res, cut := d.Body.Resources, d.Body.ResourcesTruncated
	if len(res) > s.cfg.MaxResourceEntries {
		res, cut = res[:s.cfg.MaxResourceEntries], true
	}
	if len(res) > 0 {
		fmt.Fprintf(&b, "<skill_resources dir=%q>\n", d.Dir)
		for _, r := range res {
			b.WriteString(r + "\n")
		}
		if cut {
			b.WriteString("(more files not listed)\n")
		}
		b.WriteString("</skill_resources>\n")
	}
	b.WriteString(strings.TrimRight(d.Body.Text, "\n"))
	b.WriteString("\n</skill_content>")
	return b.String()
}

// The forms of a catalogue message.
const (
	FormFull  = "full"  // the whole list
	FormDelta = "delta" // the entries added, changed and removed since the last message
)

// Published is the data of a catalogue message's source. Items and Notes are
// the whole catalogue a model has read once this message is read, whatever
// its form, so the next change is computed from the newest message alone.
type Published struct {
	Form       string `json:"form"`
	Entries    int    `json:"entries"`
	Skipped    int    `json:"skipped,omitempty"`
	Incomplete bool   `json:"incomplete,omitempty"`
	Digest     string `json:"digest"`
	Items      []Item `json:"items,omitempty"`
	// Notes is the digest of the lines after the entries: the skipped
	// definitions and the incomplete-discovery notice.
	Notes string `json:"notes,omitempty"`
}

// Item is one published entry: its name and the digest of its line and its
// source (class, provider, path), so a source-only change is a change.
type Item struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// Name is the contributor's source kind.
func (s *Skills) Name() string { return request.KindSkillCatalog }

// Required is false: a catalogue that cannot be read is skipped, the step
// goes on.
func (s *Skills) Required() bool { return false }

// Contribute publishes the catalogue when it differs from the last one on the
// surface: a delta when a whole list is still on the surface, the delta is
// shorter and the notes are unchanged, the whole list otherwise. With nothing
// to say -- no skill, none skipped, discovery complete -- and none published,
// it adds nothing.
func (s *Skills) Contribute(ctx context.Context, in request.Input) (request.Output, error) {
	dir, err := s.dir(in.Agent)
	if err != nil {
		return request.Output{}, err
	}
	cat, err := s.reg.Snapshot(ctx, skill.View{Dir: dir})
	if err != nil {
		return request.Output{}, err
	}
	c := s.list(cat)
	last, had, base, err := lastPublished(in)
	if err != nil {
		return request.Output{}, err
	}
	// Deltas alone (their whole list shadowed by a compaction) are not a list
	// the model can read: the whole list is published again.
	if base && last.Digest == c.pub.Digest {
		return request.Output{}, nil
	}
	if !had && c.pub.Entries == 0 && len(c.notes) == 0 {
		return request.Output{}, nil
	}
	text, pub := c.full(), c.pub
	if had && base && last.Notes == pub.Notes {
		if d, ok := c.delta(last.Items); ok && len(d) < len(text) {
			text, pub.Form = d, FormDelta
		}
	}
	m, err := request.Message(request.KindSkillCatalog, Producer, text, pub)
	if err != nil {
		return request.Output{}, err
	}
	return request.Output{Messages: []vocab.Message{m}}, nil
}

// listing is a catalogue as rendered: its entry lines by name, its notes and
// its source data.
type listing struct {
	names []string
	lines map[string]string
	notes []string
	pub   Published
}

// list renders the model-invocable entries of cat -- name, source class,
// capped description and whenToUse -- and the notes naming the skipped
// definitions and an incomplete discovery.
func (s *Skills) list(cat skill.Catalogue) listing {
	l := listing{lines: map[string]string{}}
	h := sha256.New()
	for _, e := range cat.Entries {
		if !e.ModelInvocable {
			continue
		}
		line := fmt.Sprintf("- %s (%s): %s", e.Name, e.Class, clip(oneLine(e.Description), s.cfg.DescriptionMaxLength))
		if w := oneLine(e.WhenToUse); w != "" {
			line += " When to use: " + clip(w, s.cfg.DescriptionMaxLength)
		}
		l.names = append(l.names, e.Name)
		l.lines[e.Name] = line
		d := digest(line, e.Provider, e.Path)
		l.pub.Items = append(l.pub.Items, Item{Name: e.Name, Digest: d})
		fmt.Fprintf(h, "%s\x00%s\x00", e.Name, d)
	}
	refused := 0
	for _, k := range cat.Skipped {
		if k.Transient {
			continue // a read failure: the incomplete notice says so
		}
		refused++
		what := k.Name
		if what == "" {
			what = k.Path
		}
		l.notes = append(l.notes, fmt.Sprintf("Skipped skill definition %s: %s", what, oneLine(k.Reason)))
	}
	if cat.Incomplete {
		l.notes = append(l.notes, "Some skill sources could not be read; this list may be missing skills.")
	}
	l.pub.Notes = digest(l.notes...)
	fmt.Fprintf(h, "notes=%s", l.pub.Notes)
	l.pub.Form, l.pub.Entries, l.pub.Skipped, l.pub.Incomplete = FormFull, len(l.names), refused, cat.Incomplete
	l.pub.Digest = hex.EncodeToString(h.Sum(nil))
	return l
}

// full is the whole list.
func (l listing) full() string {
	var b strings.Builder
	if len(l.names) == 0 {
		b.WriteString("No skills are available to load now.\n")
	} else {
		b.WriteString("Skills you can load with the skill tool, by name, when one fits the task:\n")
		for _, n := range l.names {
			b.WriteString(l.lines[n] + "\n")
		}
	}
	for _, n := range l.notes {
		b.WriteString(n + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// delta is the change from the published items before: added and changed
// entries with their new line, removed ones by name; ok is false when there
// is no change in the entries.
func (l listing) delta(before []Item) (string, bool) {
	old := map[string]string{}
	for _, it := range before {
		old[it.Name] = it.Digest
	}
	var added, changed, removed []string
	for _, it := range l.pub.Items {
		switch d, ok := old[it.Name]; {
		case !ok:
			added = append(added, l.lines[it.Name])
		case d != it.Digest:
			changed = append(changed, l.lines[it.Name])
		}
		delete(old, it.Name)
	}
	for _, it := range before {
		if _, gone := old[it.Name]; gone {
			removed = append(removed, "- "+it.Name)
		}
	}
	if len(added)+len(changed)+len(removed) == 0 {
		return "", false
	}
	var b strings.Builder
	b.WriteString("The skills you can load changed; the rest of the list above stands.\n")
	for _, part := range []struct {
		head  string
		lines []string
	}{{"Added:", added}, {"Changed:", changed}, {"Removed:", removed}} {
		if len(part.lines) > 0 {
			b.WriteString(part.head + "\n" + strings.Join(part.lines, "\n") + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n"), true
}

// lastPublished is the newest catalogue message's data on the surface, and
// whether a whole list is on the surface at or before it (a delta reads
// against one).
func lastPublished(in request.Input) (last Published, had, base bool, err error) {
	ms, err := in.Visible.Messages()
	if err != nil {
		return Published{}, false, false, err
	}
	for i := len(ms) - 1; i >= 0; i-- {
		src, ok := ms[i].Source()
		if !ok || src.Kind != request.KindSkillCatalog {
			continue
		}
		var p Published
		if json.Unmarshal(src.Data, &p) != nil {
			if !had {
				return Published{}, false, false, nil // unreadable: publish afresh
			}
			continue
		}
		if !had {
			last, had = p, true
		}
		if p.Form != FormDelta {
			return last, true, true, nil
		}
	}
	return last, had, false, nil
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%s\x00", p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
