package skilltool

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reference is the structured skill reference a user message carries in its
// source data (the composer's chip, an SDK field): the skills the user
// invokes with it, by name.
type Reference struct {
	Skills []string `json:"skills"`
}

// Loaded is the data of a skill-invocation message: the skill it loaded (or,
// with Changed, whose body changed since it was loaded), the invoker whose
// policy loaded it, and the digest of the body the model now knows of.
type Loaded struct {
	Name     string        `json:"name"`
	Class    skill.Class   `json:"class"`
	Provider string        `json:"provider"`
	Path     string        `json:"path,omitempty"`
	Digest   string        `json:"digest"`
	By       skill.Invoker `json:"by"`
	Changed  bool          `json:"changed,omitempty"`
}

// Invocations is the skill-invocation contributor (DH-ADR-CONTEXT-8). A user
// invokes a skill with a structured Reference on the message, or in plain text
// with a `/name` that is the first token of the message and no command of that
// name is registered (IsCommand); the body, rendered as the tool renders it,
// enters directly after that message, so it enters history once. It also
// keeps skills.loaded -- the loaded skills on the surface, from the skill
// tool's results and the invocation messages -- and announces once, without
// the body, a loaded skill whose body has changed since.
type Invocations struct {
	s         *Skills
	isCommand IsCommand
}

// IsCommand reports whether a command name is registered where agent a sees
// it -- its own scope and the scopes enclosing it. An error (a's scope cannot
// be resolved) skips the contributor for the step rather than guessing.
type IsCommand func(a agent.Ref, name string) (bool, error)

// Invocations is the invocation contributor over s's registry and renderer;
// isCommand (nil: none) reports a registered command, which wins over a skill
// of the same name.
func (s *Skills) Invocations(isCommand IsCommand) *Invocations {
	if isCommand == nil {
		isCommand = func(agent.Ref, string) (bool, error) { return false, nil }
	}
	return &Invocations{s: s, isCommand: isCommand}
}

// Name is the contributor's source kind.
func (v *Invocations) Name() string { return request.KindSkillInvocation }

// Required is false: an invocation that cannot be served is skipped, the step
// goes on.
func (v *Invocations) Required() bool { return false }

// Contribute injects the skills the claimed user messages invoke after each,
// and announces the loaded skills whose body changed.
func (v *Invocations) Contribute(ctx context.Context, in request.Input) (request.Output, error) {
	dir, err := v.s.dir(in.Agent)
	if err != nil {
		return request.Output{}, err
	}
	view := skill.View{Dir: dir}
	var out request.Output
	fresh := map[string]bool{} // loaded this step: its current body is already there
	for _, m := range in.Claimed {
		if m.Role() != vocab.RoleUser {
			continue
		}
		names, structured, err := v.invoked(in.Agent, m)
		if err != nil {
			return request.Output{}, fmt.Errorf("skill: the commands of %s: %w", in.Agent, err)
		}
		for _, name := range names {
			d, err := v.load(ctx, view, name)
			text, data := "", Loaded{}
			switch {
			case err == nil:
				text, data = v.s.render(d), loadedOf(d, skill.ByUser)
				fresh[d.Name] = true
			case !structured && (herr.Has(err, skill.CodeNotFound) || herr.Has(err, skill.CodeInvalidName)):
				continue // prose such as "/usr/bin is empty" names no skill
			default:
				text, data = fmt.Sprintf("The skill %q the user invoked could not be loaded: %v", name, err), Loaded{Name: name, By: skill.ByUser}
			}
			msg, err := request.Message(request.KindSkillInvocation, Producer, text, data)
			if err != nil {
				return request.Output{}, err
			}
			if out.After == nil {
				out.After = map[string][]vocab.Message{}
			}
			out.After[m.ID()] = append(out.After[m.ID()], msg)
		}
	}
	ms, err := in.Visible.Messages()
	if err != nil {
		return request.Output{}, err
	}
	for _, l := range LoadedOn(ms) {
		if fresh[l.Name] {
			continue
		}
		d, err := v.s.reg.Load(ctx, view, l.Name, l.By)
		if err != nil || d.Body.Digest == l.Digest {
			continue // gone or no longer allowed: nothing to announce
		}
		text := fmt.Sprintf("The skill %q (%s) loaded earlier in this conversation has changed since; the text above is the old version. "+
			"Load it again for the current instructions.", d.Name, d.Class)
		data := loadedOf(d, l.By)
		data.Changed = true
		msg, err := request.Message(request.KindSkillInvocation, Producer, text, data)
		if err != nil {
			return request.Output{}, err
		}
		out.Messages = append(out.Messages, msg)
	}
	return out, nil
}

// invoked is the names m invokes and whether they came from a structured
// reference: its Reference when it carries one, else a first-token `/name`
// that is no command visible to a.
func (v *Invocations) invoked(a agent.Ref, m vocab.Message) ([]string, bool, error) {
	if src, ok := m.Source(); ok && len(src.Data) > 0 {
		var ref Reference
		if json.Unmarshal(src.Data, &ref) == nil && len(ref.Skills) > 0 {
			seen, names := map[string]bool{}, []string(nil)
			for _, n := range ref.Skills {
				if !seen[n] {
					seen[n], names = true, append(names, n)
				}
			}
			return names, true, nil
		}
	}
	var text string
	for _, b := range m.Blocks() {
		if b.Text != nil {
			text = b.Text.Text
			break
		}
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return nil, false, nil
	}
	name, ok := strings.CutPrefix(fields[0], "/")
	if !ok || name == "" || strings.HasPrefix(name, "/") {
		return nil, false, nil
	}
	if cmd, err := v.isCommand(a, name); err != nil || cmd {
		return nil, false, err
	}
	return []string{name}, false, nil
}

func (v *Invocations) load(ctx context.Context, view skill.View, name string) (skill.Definition, error) {
	d, err := v.s.reg.Load(ctx, view, name, skill.ByUser)
	if err != nil {
		return d, err
	}
	if size := max(d.Body.Bytes, len(d.Body.Text)); size > v.s.cfg.MaxBodyBytes {
		return d, herr.Newf(skill.CodeTooLarge, "skill %q (%s) is %d bytes, over the %d-byte limit", d.Name, d.Path, size, v.s.cfg.MaxBodyBytes)
	}
	return d, nil
}

func loadedOf(d skill.Definition, by skill.Invoker) Loaded {
	return Loaded{Name: d.Name, Class: d.Class, Provider: d.Provider, Path: d.Path, Digest: d.Body.Digest, By: by}
}

// header is the first line of a rendered <skill_content> block.
var header = regexp.MustCompile(`^<skill_content name=("(?:[^"\\]|\\.)*") class=("(?:[^"\\]|\\.)*") provider=("(?:[^"\\]|\\.)*")(?: path=("(?:[^"\\]|\\.)*"))? digest=("(?:[^"\\]|\\.)*")>`)

// LoadedOn is skills.loaded over ms, a surface: per name, the newest of the
// skill tool's successful results (a tool call named ToolName) and the
// skill-invocation messages, in the order the names were first loaded. A load
// a compaction shadowed is not on the surface, so it is not tracked.
func LoadedOn(ms []vocab.Message) []Loaded {
	calls := map[string]bool{}
	byName, order := map[string]Loaded{}, []string(nil)
	keep := func(l Loaded) {
		if l.Name == "" || l.Digest == "" {
			return
		}
		if _, ok := byName[l.Name]; !ok {
			order = append(order, l.Name)
		}
		byName[l.Name] = l
	}
	for _, m := range ms {
		if src, ok := m.Source(); ok && src.Kind == request.KindSkillInvocation {
			var l Loaded
			if json.Unmarshal(src.Data, &l) == nil {
				keep(l)
			}
			continue
		}
		for _, b := range m.Blocks() {
			switch {
			case b.ToolUse != nil && b.ToolUse.Name == ToolName:
				calls[b.ToolUse.ID] = true
			case b.ToolResult != nil && calls[b.ToolResult.CallID] && !b.ToolResult.IsError:
				for _, p := range b.ToolResult.Parts {
					if p.Text != nil {
						keep(parseHeader(p.Text.Text))
						break
					}
				}
			}
		}
	}
	out := make([]Loaded, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out
}

func parseHeader(text string) Loaded {
	g := header.FindStringSubmatch(text)
	if g == nil {
		return Loaded{}
	}
	var f [5]string
	for i, q := range g[1:] {
		if q == "" {
			continue
		}
		s, err := strconv.Unquote(q)
		if err != nil {
			return Loaded{}
		}
		f[i] = s
	}
	return Loaded{Name: f[0], Class: skill.Class(f[1]), Provider: f[2], Path: f[3], Digest: f[4], By: skill.ByModel}
}
