// Package skilltool is DH-D-CONTEXT-9 (C107): the skill catalogue in the
// model's context and the `skill` tool that loads one skill's body
// (docs/harness/areas/context-compaction-skill.md §5.4).
//
// The catalogue contributor publishes the whole list of model-invocable skills
// as one user/message sourced skill-catalog before the first request, and
// again whenever the list a model would read changes: the digest of names,
// descriptions and completeness differs from the last published one still on
// the surface. A compaction that shadows the published list leaves none on
// the surface, so the list is published again. The tool's result is the body
// in a <skill_content> block naming the skill's source; as a tool result it
// enters the next request once and stays in history.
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

// New is the catalogue and tool over reg, looked up from dir; a zero bound of\n// cfg is its default.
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

// Published is the data of a catalogue message's source.
type Published struct {
	Form       string `json:"form"`
	Entries    int    `json:"entries"`
	Skipped    int    `json:"skipped,omitempty"`
	Incomplete bool   `json:"incomplete,omitempty"`
	Digest     string `json:"digest"`
}

// Name is the contributor's source kind.
func (s *Skills) Name() string { return request.KindSkillCatalog }

// Required is false: a catalogue that cannot be read is skipped, the step
// goes on.
func (s *Skills) Required() bool { return false }

// Contribute publishes the catalogue when it differs from the last one on the
// surface. With no skill and none published, it adds nothing.
func (s *Skills) Contribute(ctx context.Context, in request.Input) (request.Output, error) {
	dir, err := s.dir(in.Agent)
	if err != nil {
		return request.Output{}, err
	}
	cat, err := s.reg.Snapshot(ctx, skill.View{Dir: dir})
	if err != nil {
		return request.Output{}, err
	}
	text, pub := s.list(cat)
	last, had, err := lastPublished(in)
	if err != nil {
		return request.Output{}, err
	}
	if (had && last == pub.Digest) || (!had && pub.Entries == 0) {
		return request.Output{}, nil
	}
	m, err := request.Message(request.KindSkillCatalog, Producer, text, pub)
	if err != nil {
		return request.Output{}, err
	}
	return request.Output{Messages: []vocab.Message{m}}, nil
}

// list is the catalogue text and its source data.
func (s *Skills) list(cat skill.Catalogue) (string, Published) {
	var b strings.Builder
	h := sha256.New()
	n := 0
	for _, e := range cat.Entries {
		if !e.ModelInvocable {
			continue
		}
		if n == 0 {
			b.WriteString("Skills you can load with the skill tool, by name, when one fits the task:\n")
		}
		n++
		desc := clip(strings.Join(strings.Fields(e.Description), " "), s.cfg.DescriptionMaxLength)
		fmt.Fprintf(&b, "- %s (%s): %s\n", e.Name, e.Class, desc)
		fmt.Fprintf(h, "%s\x00%s\x00", e.Name, desc)
	}
	if n == 0 {
		b.WriteString("No skills are available to load now.\n")
	}
	if cat.Incomplete {
		b.WriteString("Some skill sources could not be read; this list may be missing skills.\n")
	}
	fmt.Fprintf(h, "incomplete=%v", cat.Incomplete)
	return strings.TrimRight(b.String(), "\n"), Published{
		Form: "full", Entries: n, Skipped: len(cat.Skipped), Incomplete: cat.Incomplete,
		Digest: hex.EncodeToString(h.Sum(nil)),
	}
}

// lastPublished is the digest of the newest catalogue message on the surface.
func lastPublished(in request.Input) (string, bool, error) {
	ms, err := in.Visible.Messages()
	if err != nil {
		return "", false, err
	}
	for i := len(ms) - 1; i >= 0; i-- {
		src, ok := ms[i].Source()
		if !ok || src.Kind != request.KindSkillCatalog {
			continue
		}
		var p Published
		if json.Unmarshal(src.Data, &p) != nil {
			return "", false, nil // unreadable: publish afresh
		}
		return p.Digest, true, nil
	}
	return "", false, nil
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
