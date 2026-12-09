package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// attachment is one plugin attached to one agent's session.
type attachment struct {
	agent  agent.Ref
	root   string // <home>/plugins/attached/<session>/<id>
	d      plugin.Descriptor
	p      *Plugin
	h      *cordis.EffectHandle
	reason string // why the effect is disposed; DetachAgentEnded unless set
}

func (a *attachment) descriptor() plugin.Descriptor {
	if a.p != nil {
		return a.p.Descriptor()
	}
	return a.d.Clone()
}

// Bind ties the manager to plugin.host's context ctx: attaches read the agents,
// sessions and approval service there, and every agent created (resumed) gets
// plugin-host/detached{not-restored} for each attachment its log left open,
// since an attachment lives in its host's memory and is never restored.
func (m *Manager) Bind(ctx *cordis.Context) error {
	m.root = ctx
	_, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		sessions, ok := session.Key.Lookup(ctx)
		if !ok || sessions == nil {
			return nil
		}
		log, ok := sessions.Get(n.Agent.Ref().Session)
		if !ok {
			return nil
		}
		_, err := CloseNotRestored(context.Background(), log)
		return err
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
// modelAuthored is off, in safe mode, past the per-session cap, or for a capability an attached plugin may not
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
	rep := manifest.Inspect(r.Dir, manifest.Host{})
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
	key := attachKey{sess: r.Agent.Session, id: id}
	if err := m.attachRoom(key); err != nil {
		return plugin.Descriptor{}, err
	}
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

	root := filepath.Join(m.home, "plugins", "attached", string(r.Agent.Session), string(id))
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
	a := &attachment{agent: r.Agent, root: root, reason: DetachAgentEnded,
		d: plugin.Descriptor{ID: id, Title: man.Title, Version: man.Version, Dir: r.Dir, Digest: rep.Digest,
			Trust: TrustModelAuthored, Protocol: man.Protocol, Status: plugin.Status{State: plugin.StateStarting}}}
	m.mu.Lock()
	m.attached[key] = a
	m.mu.Unlock()
	if err := m.startAttached(ag.Scope(), key, a, man, e, code, log); err != nil {
		m.mu.Lock()
		delete(m.attached, key)
		m.mu.Unlock()
		_ = os.RemoveAll(root)
		_ = appendDetached(ctx, log, id, DetachStartFailed)
		return plugin.Descriptor{}, err
	}
	return a.descriptor(), nil
}

func credentialNote(m *plugin.Manifest) []string {
	if len(m.Credentials) == 0 {
		return nil
	}
	return []string{"credentials"}
}

// attachRoom refuses a second attach of one id to a session, or one past the cap.
func (m *Manager) attachRoom(key attachKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.attached[key]; ok {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is already attached to this session", key.id))
	}
	n := 0
	for k := range m.attached {
		if k.sess == key.sess {
			n++
		}
	}
	if n >= MaxAttachedPerSession {
		return plugin.Errorf(plugin.ReasonOverloaded, fmt.Sprintf("a session may attach at most %d plugins", MaxAttachedPerSession))
	}
	return nil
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
// capability with its reason.
func display(rep manifest.Report) string {
	m := rep.Manifest
	var b strings.Builder
	fmt.Fprintf(&b, "plugin %s %s (%s)\ndigest %s\ncommand %s %s\n", m.Name, m.Version, m.Title, rep.Digest,
		m.Run.Command, strings.Join(m.Run.Args, " "))
	for _, c := range m.Capabilities {
		fmt.Fprintf(&b, "capability %s: %s\n", c.Name, c.Reason)
	}
	return b.String()
}

// startAttached runs a's plugin as an effect of the agent's scope: its tools
// are filed in that scope's layer, and disposing the effect (Detach, the agent's
// disposal) stops it, removes its copy and state and appends detached.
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
		s := spec
		s.Prepare = Confined(m.root, state, e)
		s.Handlers = map[string]jsonrpc.Handler{
			plugin.MethodCallTool:     b.callTool,
			plugin.MethodAppendRecord: b.appendRecord,
		}
		s.OnNotify = b.notified
		s.OnChange = func(d plugin.Descriptor) {
			notify(b.change(d))
			if d.Status.State != plugin.StateStarting {
				started()
			}
		}
		p, err := start(context.Background(), s, m.stopTree)
		if err != nil {
			started()
			b.close()
			return nil, err
		}
		b.attach(p)
		m.mu.Lock()
		a.p = p
		m.mu.Unlock()
		return func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 4*DefaultCloseTimeout)
			defer cancel()
			defer b.withdraw()
			started()
			b.close()
			err := p.Close(ctx)
			m.mu.Lock()
			reason := a.reason
			delete(m.attached, key)
			m.mu.Unlock()
			if err == nil {
				err = removeSoon(a.root)
			}
			return errors.Join(err, appendDetached(ctx, log, key.id, reason))
		}, nil
	})
	if err != nil {
		return err
	}
	m.mu.Lock()
	a.h = h
	m.mu.Unlock()
	return nil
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
// session by that same agent; any other caller's attachment is not found.
func (m *Manager) Detach(_ context.Context, ag agent.Ref, id plugin.ID) error {
	m.mu.Lock()
	a, ok := m.attached[attachKey{sess: ag.Session, id: id}]
	if ok && a.agent != ag {
		ok = false
	}
	if ok {
		a.reason = DetachDetached
	}
	m.mu.Unlock()
	if !ok || a.h == nil {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is not attached to this session", id))
	}
	a.h.Dispose()
	return nil
}
