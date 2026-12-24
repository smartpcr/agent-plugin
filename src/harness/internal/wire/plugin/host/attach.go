package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// TrustModelAuthored is the trust level of a plugin attached from inside a
// session (DH-ADR-SECURITY-4).
const TrustModelAuthored = "model-authored"

// MaxAttachedPerSession is host.Config's maxAttachedPerSession default.
const MaxAttachedPerSession = 4

// The detach reasons the host writes.
const (
	DetachDetached     = "detached"
	DetachAgentEnded   = "agent-disposed"
	DetachNotRestored  = "not-restored"
	DetachStartFailed  = "start-failed"
	DetachHostUnloaded = "host-unloaded"
)

// forbiddenAttached are the capabilities an attached plugin may not hold
// (extensions.md §6.2's capability table).
var forbiddenAttached = []string{plugin.CapSkillsProvide, plugin.CapCredentialUse}

// Attached is plugin-host/attached: the whole value of one consented attach.
type Attached struct {
	ID          plugin.ID           `json:"id"`
	Title       string              `json:"title,omitempty"`
	Version     string              `json:"version"`
	Digest      string              `json:"digest"`
	Trust       string              `json:"trust"`
	Granted     []plugin.Capability `json:"granted"`
	Consent     string              `json:"consent"`
	ConsentedBy string              `json:"consentedBy"`
}

// Detached is plugin-host/detached: an attachment ended, and why.
type Detached struct {
	ID     plugin.ID `json:"id"`
	Reason string    `json:"reason"`
}

// The two durable, log-only session events of an attachment (DH-D-EXT-7).
var (
	AttachedType = event.MustDefine(event.Default(), event.Spec[Attached]{Name: "plugin-host/attached", Version: 1})
	DetachedType = event.MustDefine(event.Default(), event.Spec[Detached]{Name: "plugin-host/detached", Version: 1})
)

type attachKey struct {
	sess session.ID
	id   plugin.ID
}

// attachment is one plugin attached to one agent's session. It is reserved
// (pending, no stop) from the cap check on, so a concurrent attach of the same
// id or past the cap is refused while this one waits for the owner.
type attachment struct {
	agent agent.Ref
	root  string // <home>/plugins/attached/<session>/<id>
	d     plugin.Descriptor
	p     *Plugin
	h     *cordis.EffectHandle
	// reason is why it is stopped, under Manager.mu: empty until a stop claims
	// it, which each does before calling close. A failed start and the agent's
	// disposal claim it only while it is empty (claimLocked).
	reason string
	// settled takes the plugin's first report past starting.
	settled chan plugin.Descriptor
	// stop ends the process and, once its tree is confirmed gone, removes the
	// copy and appends detached; nil while pending. A stop that is not
	// confirmed keeps the attachment, so a later stop retries it.
	stop    func() error
	stopMu  sync.Mutex
	stopped bool
	// live is set, under Manager.mu, once stop and h are both published: only
	// a live attachment is detached, listed or ended by plugin.host's unload.
	live bool
}

func (a *attachment) descriptor() plugin.Descriptor {
	if a.p != nil {
		return a.p.Descriptor()
	}
	return a.d.Clone()
}

// claimLocked makes reason why a is stopped unless a stop has already claimed
// it. The caller holds Manager.mu.
func (a *attachment) claimLocked(reason string) {
	if a.reason == "" {
		a.reason = reason
	}
}

// close runs a's stop until one is confirmed; later calls do nothing.
func (a *attachment) close() error {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	if a.stopped || a.stop == nil {
		return nil
	}
	if err := a.stop(); err != nil {
		return err
	}
	a.stopped = true
	return nil
}

// Bind ties the manager to plugin.host's context ctx: attaches read the agents,
// sessions and approval service there, and every agent created (resumed) gets
// plugin-host/detached{not-restored} for each attachment its log left open,
// since an attachment lives in its host's memory and is never restored; the
// copies and state a killed host left go with it (extensions.md §6.3). When ctx
// unloads, every attachment is stopped with detached{host-unloaded}, though
// its agent lives on.
func (m *Manager) Bind(ctx *cordis.Context) error {
	m.root = ctx
	if _, err := ctx.Effect("plugin.host.attachments", func() (cordis.Disposer, error) { return m.unloadAttached, nil }); err != nil {
		return err
	}
	_, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		sessions, ok := session.Key.Lookup(ctx)
		if !ok || sessions == nil {
			return nil
		}
		log, ok := sessions.Get(n.Agent.Ref().Session)
		if !ok {
			return nil
		}
		if _, err := CloseNotRestored(context.Background(), log); err != nil {
			return err
		}
		// A file still held must not fail the resume; the next one tries again.
		if err := m.dropLeft(log.ID()); err != nil {
			ctx.Logger().Warnf("plugin.host: removing the attached copies session %s left: %v", log.ID(), err)
		}
		return nil
	})
	return err
}

// AttachLog is a session log as attach reads and writes it.
type AttachLog interface {
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
	Len() event.Offset
	Read(ctx context.Context, from event.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
}

// CloseNotRestored appends plugin-host/detached{not-restored} for each
// plugin-host/attached of log with no detached after it, returning their ids.
func CloseNotRestored(ctx context.Context, log AttachLog) ([]plugin.ID, error) {
	var open []plugin.ID
	const page = 256
	for from, n := event.Offset(0), log.Len(); from < n; from += page {
		evs, err := log.Read(ctx, from, page)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			switch ev.Type() {
			case AttachedType.Name():
				if a, err := AttachedType.As(ev); err == nil {
					open = append(open, a.ID)
				}
			case DetachedType.Name():
				if d, err := DetachedType.As(ev); err == nil {
					open = slices.DeleteFunc(open, func(id plugin.ID) bool { return id == d.ID })
				}
			}
		}
	}
	for _, id := range open {
		if err := appendDetached(ctx, log, id, DetachNotRestored); err != nil {
			return nil, err
		}
	}
	return open, nil
}

func appendDetached(ctx context.Context, log AttachLog, id plugin.ID, reason string) error {
	d, err := DetachedType.Draft(Detached{ID: id, Reason: reason})
	if err == nil {
		_, err = log.Append(context.WithoutCancel(ctx), d)
	}
	return err
}

// Attach implements plugin.Service (DH-D-EXT-7): inspect r.Dir; refuse when
// modelAuthored is off, in safe mode, past the per-session cap, for an id an
// installed plugin holds on this host, or for a capability an attached plugin may not
// hold; ask the owner one consent whose display is the inspection report (no
// answerer, as headless has, refuses plugin/consent-unavailable); then copy the
// approved bytes under <home>/plugins/attached/<session>/<id>, append
// plugin-host/attached and start the plugin with its tools in the asking agent's
// scope only. Nothing is copied before the consent, and no config layer is written.
func (m *Manager) Attach(ctx context.Context, r plugin.AttachRequest) (plugin.Descriptor, error) {
	if m.safe {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonSafeMode, "safe mode attaches no plugin")
	}
	if m.root == nil || m.home == "" {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonUnavailable, "plugin.host is not bound to a harness home")
	}
	if r.Agent.IsZero() {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonUnavailable, "an attach needs the asking agent")
	}
	rep := manifest.Inspect(r.Dir, manifest.Host{DSH: m.dsh})
	if !rep.OK() {
		return plugin.Descriptor{}, rep.Err()
	}
	if m.attachOff.Load() {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonModelAuthoredOff, "plugin.host has modelAuthored: off, so no plugin may be attached")
	}
	man := rep.Manifest
	id := man.Name
	if man.Protocol != plugin.ProtocolPlugin {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonManifestInvalid, "an attached plugin speaks protocol "+plugin.ProtocolPlugin)
	}
	var denied []string
	for _, c := range man.Capabilities {
		if slices.Contains(forbiddenAttached, c.Name) {
			denied = append(denied, c.Name)
		}
	}
	if len(denied) > 0 || len(man.Credentials) > 0 {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonCapabilityDenied,
			fmt.Sprintf("an attached plugin may not hold %s", strings.Join(append(denied, credentialNote(man)...), ", ")))
	}
	dir, ok := m.attachedDir(r.Agent.Session)
	if !ok {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("session %q cannot hold a plugin: its id is not a directory name", r.Agent.Session))
	}
	key := attachKey{sess: r.Agent.Session, id: id}
	a, err := m.reserve(key, r.Agent)
	if err != nil {
		return plugin.Descriptor{}, err
	}
	// Until a stop owns the attachment, every failure releases the reservation.
	owned := false
	defer func() {
		if !owned {
			m.unreserve(key, a)
		}
	}()
	agents, ok := agent.Agents.Lookup(m.root)
	if !ok || agents == nil {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonUnavailable, "no agent registry is mounted")
	}
	ag, err := agents.Resolve(r.Agent)
	if err != nil {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonUnavailable, err.Error())
	}
	sessions, ok := session.Key.Lookup(m.root)
	if !ok || sessions == nil {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonUnavailable, "no session service is mounted")
	}
	log, ok := sessions.Get(r.Agent.Session)
	if !ok {
		return plugin.Descriptor{}, plugin.Errorf(plugin.ReasonUnavailable, "session "+string(r.Agent.Session)+" is not live here")
	}
	decision, err := m.consent(ctx, log, r, rep)
	if err != nil {
		return plugin.Descriptor{}, err
	}

	root := filepath.Join(dir, string(id))
	code, err := manifest.Copy(r.Dir, filepath.Join(root, "code"), rep.Digest)
	if err != nil {
		_ = os.RemoveAll(root)
		return plugin.Descriptor{}, err
	}
	e := plugin.Entry{Dir: r.Dir, Digest: rep.Digest, Version: man.Version, Grants: slices.Clone(man.Capabilities)}
	if err := e.Validate(man, rep.Digest); err != nil {
		_ = os.RemoveAll(root)
		return plugin.Descriptor{}, err
	}
	rec, err := AttachedType.Draft(Attached{ID: id, Title: man.Title, Version: man.Version, Digest: rep.Digest,
		Trust: TrustModelAuthored, Granted: e.Grants, Consent: decision.ID, ConsentedBy: decision.By.Principal})
	if err == nil {
		_, err = log.Append(ctx, rec)
	}
	if err != nil {
		_ = os.RemoveAll(root)
		return plugin.Descriptor{}, err
	}
	m.mu.Lock()
	unbound := m.unbound
	// An installed plugin of this id may have started during the consent.
	_, installed := m.run[id]
	if !unbound && !installed {
		// plugin.host's unload waits for this start to publish (or fail)
		// before it collects the attachments it ends.
		m.starting.Add(1)
	}
	a.root = root
	a.d = plugin.Descriptor{ID: id, Title: man.Title, Version: man.Version, Dir: r.Dir, Digest: rep.Digest,
		Trust: TrustModelAuthored, Protocol: man.Protocol, Status: plugin.Status{State: plugin.StateStarting}}
	m.mu.Unlock()
	if unbound {
		_ = os.RemoveAll(root)
		return plugin.Descriptor{}, errors.Join(plugin.Errorf(plugin.ReasonUnavailable, "plugin.host unloaded during the consent"),
			appendDetached(ctx, log, id, DetachHostUnloaded))
	}
	if installed {
		_ = os.RemoveAll(root)
		return plugin.Descriptor{}, errors.Join(installedHere(id), appendDetached(ctx, log, id, DetachStartFailed))
	}
	if m.beforeStart != nil {
		m.beforeStart()
	}
	err = m.startAttached(ag.Scope(), key, a, man, e, code, log)
	m.starting.Done()
	if err != nil {
		_ = os.RemoveAll(root)
		return plugin.Descriptor{}, errors.Join(err, appendDetached(ctx, log, id, DetachStartFailed))
	}
	owned = true
	// The start returns before the sandbox, process and handshake: the model is
	// told the outcome of those, and a plugin that does not reach running is
	// stopped, its copy removed and detached{start-failed} appended.
	var failed error
	select {
	case d := <-a.settled:
		if d.Status.State == plugin.StateRunning {
			return a.descriptor(), nil
		}
		reason := d.Status.Reason
		if reason == "" {
			reason = plugin.ReasonUnavailable
		}
		why := d.Status.String()
		if d.Status.Message != "" && !strings.Contains(why, d.Status.Message) {
			why += ": " + d.Status.Message
		}
		failed = plugin.Errorf(reason, fmt.Sprintf("plugin %s did not start: %s", id, why))
	case <-ctx.Done():
		failed = ctx.Err()
	}
	m.mu.Lock()
	// A stop already claimed (plugin.host's unload, Detach, the agent's
	// disposal) is what ended the start: its close reported the plugin's last
	// status, and its reason stays.
	a.claimLocked(DetachStartFailed)
	m.mu.Unlock()
	if m.startSettled != nil {
		m.startSettled()
	}
	if err := a.close(); err != nil {
		return plugin.Descriptor{}, errors.Join(failed, err)
	}
	a.h.Dispose()
	return plugin.Descriptor{}, failed
}

func credentialNote(m *plugin.Manifest) []string {
	if len(m.Credentials) == 0 {
		return nil
	}
	return []string{"credentials"}
}

// installedHere refuses an attach whose id an installed plugin holds: its
// tools (plugin__<id>__<tool>, origin plugin:<id>) would shadow the installed
// plugin's in the agent's scope, indistinguishable at the approval prompt.
func installedHere(id plugin.ID) error {
	return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is installed on this host", id))
}

// reserve holds key for one attach, under the same lock that checks it: an id
// an installed plugin holds, a second attach of one id to a session, one past
// the cap, or one after plugin.host unloaded is refused.
func (m *Manager) reserve(key attachKey, ag agent.Ref) (*attachment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unbound {
		return nil, plugin.Errorf(plugin.ReasonUnavailable, "plugin.host has unloaded")
	}
	if _, ok := m.run[key.id]; ok {
		return nil, installedHere(key.id)
	}
	if _, ok := m.attached[key]; ok {
		return nil, plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is already attached to this session", key.id))
	}
	n := 0
	for k := range m.attached {
		if k.sess == key.sess {
			n++
		}
	}
	if n >= MaxAttachedPerSession {
		return nil, plugin.Errorf(plugin.ReasonOverloaded, fmt.Sprintf("a session may attach at most %d plugins", MaxAttachedPerSession))
	}
	a := &attachment{agent: ag, settled: make(chan plugin.Descriptor, 1),
		d: plugin.Descriptor{ID: key.id, Trust: TrustModelAuthored, Status: plugin.Status{State: plugin.StateStarting}}}
	m.attached[key] = a
	return a, nil
}

// unreserve drops a's reservation of key, if it still holds it.
func (m *Manager) unreserve(key attachKey, a *attachment) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.attached[key] == a {
		delete(m.attached, key)
	}
}

// consent asks the owner through approval.Service (kind consent, the inspection
// report as its display). No service, or an unavailable outcome, is
// plugin/consent-unavailable; a no is plugin/consent-refused.
func (m *Manager) consent(ctx context.Context, log AttachLog, r plugin.AttachRequest, rep manifest.Report) (approval.Decision, error) {
	svc, ok := approval.Key.Lookup(m.root)
	if !ok || svc == nil {
		return approval.Decision{}, plugin.Errorf(plugin.ReasonConsentUnavailable, "no owner can be asked to consent here")
	}
	tool := r.Tool
	if tool == "" {
		tool = "plugin_manager"
	}
	d, err := svc.Request(ctx, log, approval.Request{Agent: r.Agent, Kind: approval.KindConsent, Tool: tool, Call: r.Call,
		Origin: string(tools.OriginModel), Reason: "attach plugin " + string(rep.Manifest.Name) + " to this session", Display: display(rep)})
	if err != nil {
		return approval.Decision{}, err
	}
	switch {
	case d.Outcome == approval.OutcomeUnavailable:
		return d, plugin.Errorf(plugin.ReasonConsentUnavailable, "no owner answered the consent: "+d.Detail)
	case !d.Approved():
		return d, plugin.Errorf(plugin.ReasonConsentRefused, "the owner did not consent to attaching "+string(rep.Manifest.Name))
	}
	return d, nil
}

// display is the consent's text: identity, digest, start command and each
// capability with its parameters -- the exact tools it may call, event types it
// may read -- and its reason, as the attach grants them.
func display(rep manifest.Report) string {
	m := rep.Manifest
	var b strings.Builder
	fmt.Fprintf(&b, "plugin %s %s (%s)\ndigest %s\ncommand %s %s\n", m.Name, m.Version, m.Title, rep.Digest,
		m.Run.Command, strings.Join(m.Run.Args, " "))
	for _, c := range m.Capabilities {
		fmt.Fprintf(&b, "capability %s%s: %s\n", c.Name, parameters(c.Parameters), c.Reason)
	}
	return b.String()
}

// parameters is a capability's parameters as display shows them.
func parameters(p *plugin.Parameters) string {
	if p == nil {
		return ""
	}
	var parts []string
	if len(p.Tools) > 0 {
		parts = append(parts, "tools "+strings.Join(p.Tools, ", "))
	}
	if len(p.Types) > 0 {
		parts = append(parts, "event types "+strings.Join(p.Types, ", "))
	}
	if p.Name != "" {
		parts = append(parts, "name "+p.Name)
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, "; ") + "]"
}

// startAttached runs a's plugin as an effect of the agent's scope: its tools
// are filed in that scope's layer, and a session.events.read grant reads the
// asking session's committed events only. a.stop (Detach, the agent's disposal,
// plugin.host's unload, a failed start) stops it, removes its copy and state
// and appends detached; the plugin's first settled report reaches a.settled.
func (m *Manager) startAttached(scope *cordis.Context, key attachKey, a *attachment, man *plugin.Manifest, e plugin.Entry, code string, log AttachLog) error {
	svc, err := tools.Key.Get(m.root)
	if err != nil {
		return err
	}
	store, _ := secret.Key.Lookup(m.root)
	state := filepath.Join(a.root, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	spec := Spec{Manifest: man, Entry: e, Code: code, StateDir: state, Trust: TrustModelAuthored,
		Mask: store.MaskString, HostVersion: m.version}
	if store != nil {
		spec.Secrets = store
	}
	h, err := scope.Effect("plugin.attached."+string(key.id), func() (cordis.Disposer, error) {
		notify := Notifier(m.root)
		b := newBridge(scope, svc, nil, key.id, notify)
		started := markStarting(svc)
		// The plugin's share ends with the agent scope's fiber (DH-D-EXT-9),
		// watched from that fiber, even though its listener lives on
		// plugin.host's fiber.
		o, err := own(scope, b, m.shareEnded)
		if err != nil {
			started()
			b.close()
			return nil, err
		}
		if slices.ContainsFunc(e.Grants, func(c plugin.Capability) bool { return c.Name == plugin.CapEventsRead }) {
			h, ferr := session.Committed.On(m.root, func(c *cordis.Context, ev session.CommittedArgs) error {
				if ev.Session == nil || ev.Session.ID() != key.sess {
					return nil
				}
				return b.feed.committed(c, ev)
			})
			if ferr != nil {
				started()
				o.end()
				return nil, ferr
			}
			o.add(h)
		}
		var once sync.Once
		settle := func(d plugin.Descriptor) { once.Do(func() { a.settled <- d }) }
		s := spec
		s.Prepare = Confined(m.root, state, e)
		s.Handlers = map[string]jsonrpc.Handler{
			plugin.MethodCallTool:     b.callTool,
			plugin.MethodSubscribe:    b.subscribeHandler(true),
			plugin.MethodUnsubscribe:  b.subscribeHandler(false),
			plugin.MethodAppendRecord: b.appendRecord,
		}
		s.OnNotify = b.notified
		s.OnChange = func(d plugin.Descriptor) {
			left := b.change(d)
			notify(left)
			if d.Status.State != plugin.StateStarting {
				started()
				settle(left)
			}
		}
		p, err := start(context.Background(), s, m.stopTree)
		if err != nil {
			started()
			o.end()
			return nil, err
		}
		b.attach(p)
		var quiet sync.Once
		stop := func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 4*DefaultCloseTimeout)
			defer cancel()
			quiet.Do(func() {
				started()
				o.end()
			})
			if err := p.Close(ctx); err != nil {
				return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s: its stop is not confirmed, so it stays attached: %v", key.id, err))
			}
			if m.beforeStopReason != nil {
				m.beforeStopReason()
			}
			m.mu.Lock()
			reason := a.reason
			if m.attached[key] == a {
				delete(m.attached, key)
			}
			m.mu.Unlock()
			// An attach still waiting for the first report learns of the stop.
			settle(p.Descriptor())
			return errors.Join(m.dropCopy(key.sess, a.root), appendDetached(ctx, log, key.id, reason))
		}
		m.mu.Lock()
		a.p, a.stop = p, stop
		m.mu.Unlock()
		// Run by the agent's disposal, and by a.h.Dispose after another stop,
		// whose reason stays.
		return func() error {
			m.mu.Lock()
			a.claimLocked(DetachAgentEnded)
			m.mu.Unlock()
			return a.close()
		}, nil
	})
	if err != nil {
		return err
	}
	m.mu.Lock()
	a.h, a.live = h, true
	m.mu.Unlock()
	return nil
}

// dropCopy removes the approved copy at root and, once no attachment of sess is
// reserved, the session's directory. A reservation comes before its copy, so an
// attach under way keeps the directory.
func (m *Manager) dropCopy(sess session.ID, root string) error {
	if err := removeSoon(root); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.attached {
		if k.sess == sess {
			return nil
		}
	}
	_ = os.Remove(filepath.Dir(root)) // it stays while anything is in it
	return nil
}

// attachedDir is the directory of sess's approved copies,
// <home>/plugins/attached/<session>. An id can come from a client, so one that
// does not name exactly one directory there has none: a separator or ".." leads
// elsewhere, and Windows reads a trailing dot or space as another session's name.
func (m *Manager) attachedDir(sess session.ID) (string, bool) {
	s := string(sess)
	if !filepath.IsLocal(s) || strings.ContainsAny(s, `/\:`) || strings.TrimRight(s, ". ") != s {
		return "", false
	}
	return filepath.Join(m.home, "plugins", "attached", s), true
}

// dropLeft removes what an earlier host left of sess's attachments, unless this
// host holds one. The lock keeps an attach from reserving, and so from copying,
// meanwhile. Only a directory of exactly sess's name goes: where a file system
// ignores case, another session's directory answers to it too.
func (m *Manager) dropLeft(sess session.ID) error {
	dir, ok := m.attachedDir(sess)
	if m.home == "" || !ok {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.attached {
		if strings.EqualFold(string(k.sess), string(sess)) {
			return nil
		}
	}
	all, err := os.ReadDir(filepath.Dir(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !slices.ContainsFunc(all, func(e os.DirEntry) bool { return e.Name() == string(sess) }) {
		return err
	}
	return os.RemoveAll(dir)
}

// removeSoon removes dir, retrying briefly while a just-stopped tree's files
// are still held (Windows).
func removeSoon(dir string) error {
	var err error
	for range 20 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// Detach implements plugin.Service: it stops plugin id attached to ag's
// session by that same agent; any other caller's attachment is not found. A
// stop that cannot be confirmed is returned and keeps the attachment, so a
// later Detach retries it.
func (m *Manager) Detach(_ context.Context, ag agent.Ref, id plugin.ID) error {
	m.mu.Lock()
	a, ok := m.attached[attachKey{sess: ag.Session, id: id}]
	if ok && (a.agent != ag || !a.live) {
		ok = false
	}
	if ok {
		a.reason = DetachDetached
	}
	m.mu.Unlock()
	if !ok {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is not attached to this session", id))
	}
	if err := a.close(); err != nil {
		return err
	}
	a.h.Dispose()
	return nil
}

// Attachments implements plugin.AttachmentLister: the plugins attached to ag's
// session, by id, started or still starting.
func (m *Manager) Attachments(ag agent.Ref) []plugin.Descriptor {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []plugin.Descriptor
	for _, id := range slices.Sorted(func(yield func(plugin.ID) bool) {
		for k, a := range m.attached {
			if k.sess == ag.Session && a.live && !yield(k.id) {
				return
			}
		}
	}) {
		out = append(out, m.attached[attachKey{sess: ag.Session, id: id}].descriptor())
	}
	return out
}

// EveryAttachment implements plugin.AttachmentInspector: every session's
// attachments, by session then id, for the host's inspection.
func (m *Manager) EveryAttachment() []plugin.Attachment {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []plugin.Attachment{}
	for _, a := range m.attached {
		if a.live {
			out = append(out, plugin.Attachment{Agent: a.agent, Descriptor: a.descriptor()})
		}
	}
	slices.SortFunc(out, func(x, y plugin.Attachment) int {
		if c := strings.Compare(string(x.Agent.Session), string(y.Agent.Session)); c != 0 {
			return c
		}
		return strings.Compare(string(x.ID), string(y.ID))
	})
	return out
}

// unloadAttached stops every attachment as plugin.host unloads; a stop that is
// not confirmed keeps its attachment (and its error is logged). No attach
// starts once unbound is set, and unload waits for the starts already past
// that check to publish, so none is left running unseen.
func (m *Manager) unloadAttached() error {
	m.mu.Lock()
	m.unbound = true
	m.mu.Unlock()
	m.starting.Wait()
	m.mu.Lock()
	var all []*attachment
	for _, a := range m.attached {
		if a.live {
			a.reason = DetachHostUnloaded
			all = append(all, a)
		}
	}
	m.mu.Unlock()
	var errs []error
	for _, a := range all {
		if err := a.close(); err != nil {
			errs = append(errs, err)
			continue
		}
		a.h.Dispose()
	}
	return errors.Join(errs...)
}
