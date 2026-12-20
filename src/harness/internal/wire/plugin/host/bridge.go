package host

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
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
	owner  *cordis.Context
	svc    tools.Service
	reg    skill.Registry // nil: no skill registry in scope
	id     plugin.ID
	p      *Plugin
	ready  chan struct{} // closed once p is set
	feed   *feed
	notify func(plugin.Descriptor) // plugin.StateChanged for a refreshed listing

	gen sync.Mutex // one publish at a time: a status change or a refresh

	life context.Context // ends when the plugin unloads: cancels a refresh's listing
	stop context.CancelFunc

	mu         sync.Mutex
	epoch      uint64          // counts status changes: a refresh listed under an older one is dropped
	pending    map[string]bool // change notifications not yet listed again
	refreshing bool            // the one refresh worker runs
	stale      bool            // a change was announced before its process was running
	set        *cordis.EffectHandle
	skills     *cordis.EffectHandle
	served     map[string]*servedCall // the tools/call in flight, by call id
}

// servedCall is a tools/call in flight and the count of host/callTool it has
// made, which numbers each nested call's id so repeats of one tool stay distinct.
type servedCall struct {
	run    tools.Run
	nested int
}

func newBridge(owner *cordis.Context, svc tools.Service, reg skill.Registry, id plugin.ID, notify func(plugin.Descriptor)) *bridge {
	b := &bridge{owner: owner, svc: svc, reg: reg, id: id, ready: make(chan struct{}), served: map[string]*servedCall{}, notify: notify,
		pending: map[string]bool{}}
	b.life, b.stop = context.WithCancel(context.Background())
	b.feed = newFeed(EventQueue, b.sendEvent, b.undelivered)
	return b
}

// close ends the bridge's background work for good: event delivery and any
// refresh, whose listing is cancelled. The plugin unloads.
func (b *bridge) close() {
	b.stop()
	b.feed.close()
}

// retire closes the bridge and withdraws its tools and skills under b.gen, so
// no status change or refresh publishes them again after it.
func (b *bridge) retire() {
	b.close()
	b.gen.Lock()
	defer b.gen.Unlock()
	b.withdraw()
}

// undelivered reports an event the process could not be sent; the feed has
// told it as a gap.
func (b *bridge) undelivered(method string, err error) {
	select {
	case <-b.ready:
	default:
		return
	}
	b.p.quiet(func(d *plugin.Descriptor) { d.Status.Message = method + " not delivered: " + err.Error() })
	if b.notify != nil {
		b.notify(b.p.Descriptor())
	}
}

func (b *bridge) attach(p *Plugin) {
	b.p = p
	close(b.ready)
}

// sendEvent sends one feed item to the running process.
func (b *bridge) sendEvent(method string, params any) error {
	select {
	case <-b.ready:
	default:
		return errNotRunning
	}
	sess := b.p.Session()
	if sess == nil {
		return errNotRunning
	}
	if err := sess.Notify(method, params); err != nil {
		return err
	}
	// Paced by the plugin's reading: a slow consumer fills the feed's bounded
	// queue, which drops and tells a gap, not the connection's (DH-D-EXT-9).
	return sess.Written(b.life)
}

// change follows the plugin's status: a running generation's tools and skills
// replace the last ones; any other state withdraws them and ends the process's
// subscriptions. It returns d as the bridge left it, the registered tool names
// or the refusal in it, for plugin.StateChanged.
func (b *bridge) change(d plugin.Descriptor) plugin.Descriptor {
	b.gen.Lock()
	defer b.gen.Unlock()
	b.mu.Lock()
	b.epoch++
	stale := b.stale && d.Status.State == plugin.StateRunning
	if stale {
		b.stale = false
	}
	b.mu.Unlock()
	if d.Status.State != plugin.StateRunning || b.life.Err() != nil {
		// A closed bridge (its fiber gone, or unloading) publishes nothing again.
		b.withdraw()
		b.feed.reset()
		return d
	}
	select {
	case <-b.ready:
	case <-b.life.Done():
		return d
	}
	sess := b.p.Session()
	if sess == nil {
		return d
	}
	defer b.feed.running()
	if stale {
		// Announced during the handshake: listed again off this report.
		defer b.notified(plugin.MethodToolsChanged, nil)
		defer b.notified(plugin.MethodSkillsChanged, nil)
	}
	return b.publish(sess, d)
}

// notified takes the plugin's change notifications: tools/changed and
// skills/changed list again and swap one generation of contributions
// (extensions.md §6.2). A burst coalesces: one worker lists each announced
// listing again once per pass, off the connection's reader.
func (b *bridge) notified(method string, _ json.RawMessage) {
	if method != plugin.MethodToolsChanged && method != plugin.MethodSkillsChanged {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.life.Err() != nil {
		return
	}
	b.pending[method] = true
	if !b.refreshing {
		b.refreshing = true
		go b.refreshAll()
	}
}

func (b *bridge) refreshAll() {
	for {
		b.mu.Lock()
		methods := slices.Sorted(maps.Keys(b.pending))
		clear(b.pending)
		if len(methods) == 0 || b.life.Err() != nil {
			b.refreshing = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		b.refresh(methods)
	}
}

// refresh lists methods' listings again and publishes them as one generation.
// The listing waits on the plugin without holding b.gen, so status changes
// publish meanwhile; a refresh whose process changed status since is dropped.
func (b *bridge) refresh(methods []string) {
	select {
	case <-b.ready:
	case <-b.life.Done():
		return
	}
	b.gen.Lock()
	b.mu.Lock()
	epoch := b.epoch
	b.mu.Unlock()
	sess := b.p.Session()
	if sess == nil || b.p.Descriptor().Status.State != plugin.StateRunning {
		b.mu.Lock()
		b.stale = true // the running report lists again
		b.mu.Unlock()
		b.gen.Unlock()
		return
	}
	b.gen.Unlock()

	ctx, cancel := context.WithTimeout(b.life, proto.DefaultCallTimeout)
	defer cancel()
	var failed []string
	for _, m := range methods {
		if err := sess.Relist(ctx, m); err != nil {
			failed = append(failed, "listing again after "+m+": "+err.Error())
		}
	}

	b.gen.Lock()
	defer b.gen.Unlock()
	b.mu.Lock()
	moved := b.epoch != epoch
	b.mu.Unlock()
	if moved || b.life.Err() != nil {
		return
	}
	d := b.publish(sess, b.p.Descriptor())
	if len(failed) > 0 {
		msg := strings.Join(failed, "; ")
		b.p.quiet(func(d *plugin.Descriptor) { d.Status.Message = msg })
		d.Status.Message = msg
	}
	if b.notify != nil {
		b.notify(d)
	}
}

// publish registers sess's current listings as one generation in place of the
// last; b.gen held.
func (b *bridge) publish(sess *proto.Session, d plugin.Descriptor) plugin.Descriptor {
	var ds []*tools.Declaration
	var names []string
	for _, t := range sess.Tools() {
		ds = append(ds, b.declare(t))
		names = append(names, ToolName(b.id, t.Name))
	}
	skillNames := []string{}
	for _, s := range sess.Skills() {
		skillNames = append(skillNames, s.Name)
	}
	b.withdraw()
	b.p.quiet(func(d *plugin.Descriptor) { d.Skills = skillNames })
	d.Skills = slices.Clone(skillNames)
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
			b.served[run.CallID] = &servedCall{run: run}
			b.mu.Unlock()
			b.feed.served(string(run.Agent.Session))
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
				return nil, callFailure(b.id, err)
			}
			if res.IsError {
				return nil, &tools.Error{Code: tools.CodeFailed, Msg: render(res)}
			}
			return json.Marshal(render(res))
		},
	})
}

// callFailure is the tool error of a tools/call that failed in the session. A
// connection that closed while the call was in flight ends it
// plugin/connection-closed: the plugin may or may not have acted, so the
// outcome is unknown (extensions.md sec. 6.2).
func callFailure(id plugin.ID, err error) *tools.Error {
	if jsonrpc.HasReason(err, jsonrpc.ReasonClosed) || jsonrpc.HasReason(err, jsonrpc.ReasonWriteStalled) {
		return &tools.Error{Code: tools.CodeFailed, Msg: fmt.Sprintf("plugin %s: %s: the connection closed during the call; its outcome is unknown (%v)",
			id, plugin.ReasonConnectionClosed, err)}
	}
	return &tools.Error{Code: tools.CodeFailed, Msg: fmt.Sprintf("plugin %s: %v", id, err)}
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
	var seq int
	n := len(b.served)
	for _, s := range b.served {
		s.nested++
		parent, seq = s.run, s.nested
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
		Calls: []tools.CallRequest{{ID: parent.CallID + "/" + strconv.Itoa(seq) + "/" + in.Name, Name: in.Name, Arguments: args}}})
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
