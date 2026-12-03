package host

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// ToolPrefix starts the name of every plugin tool: plugin__<id>__<raw>.
const ToolPrefix = "plugin__"

// OriginPrefix starts the catalogue origin of a plugin tool: plugin:<id>.
const OriginPrefix = "plugin:"

// PolicyName is plugin.host's approval listener in its scope's layer.
const PolicyName = "plugin.host/unknown-effects"

// ToolName is the registered name of the plugin id's tool raw.
func ToolName(id plugin.ID, raw string) string { return ToolPrefix + string(id) + "__" + raw }

// bridge is one plugin's contributions (DH-D-EXT-5): each running generation's
// tools registered in owner's layer as one set and its skills as the skill
// provider plugin:<id> (when owner's scope has a skill registry), both
// withdrawn when the process stops, and the host/callTool of a served call run
// through the pipeline under that call.
type bridge struct {
	owner *cordis.Context
	svc   tools.Service
	reg   skill.Registry // nil: no skill registry in scope
	id    plugin.ID
	p     *Plugin
	ready chan struct{} // closed once p is set

	mu     sync.Mutex
	set    *cordis.EffectHandle
	skills *cordis.EffectHandle
	served map[string]tools.Run // the tools/call in flight, by call id
}

func newBridge(owner *cordis.Context, svc tools.Service, reg skill.Registry, id plugin.ID) *bridge {
	return &bridge{owner: owner, svc: svc, reg: reg, id: id, ready: make(chan struct{}), served: map[string]tools.Run{}}
}

func (b *bridge) attach(p *Plugin) {
	b.p = p
	close(b.ready)
}

// change follows the plugin's status: a running generation's tools and skills
// replace the last ones; any other state withdraws them. It returns d as the
// bridge left it, the registered tool names or the refusal in it, for
// plugin.StateChanged.
func (b *bridge) change(d plugin.Descriptor) plugin.Descriptor {
	if d.Status.State != plugin.StateRunning {
		b.withdraw()
		return d
	}
	<-b.ready
	sess := b.p.Session()
	if sess == nil {
		return d
	}
	var ds []*tools.Declaration
	var names []string
	for _, t := range sess.Tools() {
		ds = append(ds, b.declare(t))
		names = append(names, ToolName(b.id, t.Name))
	}
	b.withdraw()
	if err := b.offerSkills(sess); err != nil {
		refuse := func(d *plugin.Descriptor) { d.Skills, d.Status.Message = nil, "skills refused: "+err.Error() }
		b.p.quiet(refuse)
		refuse(&d)
	}
	h, err := b.svc.RegisterSet(b.owner, ds)
	if err != nil {
		// A collision refuses the generation whole (DH-T-EXT-9): it runs with
		// no tools, and the descriptor says why.
		refuse := func(d *plugin.Descriptor) { d.Tools, d.Status.Message = nil, "tools refused: "+err.Error() }
		b.p.quiet(refuse)
		refuse(&d)
		return d
	}
	b.mu.Lock()
	b.set = h
	b.mu.Unlock()
	b.p.quiet(func(d *plugin.Descriptor) { d.Tools = names })
	d.Tools = slices.Clone(names)
	return d
}

// offerSkills registers sess's skills as the provider plugin:<id>: only a
// generation granted skills.provide lists any (the session pulls none
// otherwise), and one listing none registers nothing.
func (b *bridge) offerSkills(sess *proto.Session) error {
	if b.reg == nil || len(sess.Skills()) == 0 {
		return nil
	}
	h, err := b.reg.RegisterProvider(b.owner, skills{id: b.id, sess: sess}, skill.ProviderOptions{Name: SkillProvider(b.id), Class: skill.ClassPlugin})
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.skills = h
	b.mu.Unlock()
	return nil
}

func (b *bridge) withdraw() {
	b.mu.Lock()
	hs := []*cordis.EffectHandle{b.set, b.skills}
	b.set, b.skills = nil, nil
	b.mu.Unlock()
	for _, h := range hs {
		if h != nil {
			h.Dispose()
		}
	}
}

// declare is the plugin tool t: effects unknown, so the policy asks; exclusive;
// its result bounded by the pipeline.
func (b *bridge) declare(t proto.Tool) *tools.Declaration {
	raw := t.Name
	desc := t.Description
	if strings.TrimSpace(desc) == "" {
		desc = fmt.Sprintf("Tool %s of plugin %s.", raw, b.id)
	}
	return tools.Dynamic(tools.DynamicSpec{
		Name: ToolName(b.id, raw), Description: desc, Origin: OriginPrefix + string(b.id),
		Schema: t.InputSchema, Reach: tools.ReachDirect,
		Run: func(ctx context.Context, args json.RawMessage, run tools.Run) (json.RawMessage, error) {
			sess := b.p.Session()
			if sess == nil {
				return nil, &tools.Error{Code: tools.CodeFailed, Msg: fmt.Sprintf("plugin %s is not running", b.id)}
			}
			b.mu.Lock()
			b.served[run.CallID] = run
			b.mu.Unlock()
			defer func() {
				b.mu.Lock()
				delete(b.served, run.CallID)
				b.mu.Unlock()
			}()
			var res proto.CallResult
			err := sess.Call(ctx, plugin.MethodToolsCall, proto.ToolsCallParams{
				CallID: run.CallID, Name: raw, Arguments: args,
				Session: string(run.Agent.Session), Agent: run.Agent.String(),
			}, &res)
			if err != nil {
				return nil, &tools.Error{Code: tools.CodeFailed, Msg: fmt.Sprintf("plugin %s: %v", b.id, err)}
			}
			if res.IsError {
				return nil, &tools.Error{Code: tools.CodeFailed, Msg: render(res)}
			}
			return json.Marshal(render(res))
		},
	})
}

// render is a plugin result as the model reads it: text as it is, a file by
// its path in the state directory.
func render(r proto.CallResult) string {
	parts := make([]string, 0, len(r.Content))
	for _, c := range r.Content {
		if c.Type == "file" {
			parts = append(parts, "[file "+c.Path+"]")
			continue
		}
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

// callTool is host/callTool (DH-D-EXT-5): the nested call joins the step of the
// one tools/call the plugin is serving, logged under it as its parent, and is
// policed and approved on its own. With no call, or several, in flight it is
// plugin/no-call-context: the host never guesses the parent.
func (b *bridge) callTool(ctx context.Context, raw json.RawMessage) (any, error) {
	var in proto.CallToolParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, plugin.Errorf(plugin.ReasonToolError, "host/callTool params: "+err.Error())
	}
	b.mu.Lock()
	var parent tools.Run
	n := len(b.served)
	for _, r := range b.served {
		parent = r
	}
	b.mu.Unlock()
	if n != 1 {
		return nil, plugin.Errorf(plugin.ReasonNoCallContext, fmt.Sprintf("host/callTool with %d served calls in flight; it needs exactly one", n))
	}
	view, log, ok := parent.Step()
	if !ok {
		return nil, plugin.Errorf(plugin.ReasonNoCallContext, "the served call has no step to join")
	}
	args := string(in.Arguments)
	if args == "" {
		args = "{}"
	}
	res, err := b.svc.ExecuteBatch(ctx, tools.Batch{View: view, Log: log, Origin: tools.OriginPlugin, Parent: parent.CallID,
		Calls: []tools.CallRequest{{ID: parent.CallID + "/" + in.Name, Name: in.Name, Arguments: args}}})
	if err != nil || len(res.Results) != 1 {
		return nil, plugin.Errorf(plugin.ReasonToolError, fmt.Sprintf("host/callTool %s: %d results, %v", in.Name, len(res.Results), err))
	}
	r := res.Results[0]
	return proto.CallResult{Content: []proto.Content{{Type: "text", Text: r.Text}}, IsError: r.IsError}, nil
}

// policy is plugin.host's approval listener: a plugin tool's effects are
// unknown, so every call of one is asked about (extensions.md §6.3, tools.offer).
func policy(_ context.Context, c tools.Call) tools.Decision {
	d := c.Tool()
	if d == nil || !strings.HasPrefix(d.Origin(), OriginPrefix) {
		return tools.Allow()
	}
	return tools.Ask(fmt.Sprintf("plugin %s's tool %s has unknown effects", strings.TrimPrefix(d.Origin(), OriginPrefix), c.Name()), "")
}
