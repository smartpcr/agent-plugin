package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

// owner answers every consent with outcome and counts the asks.
type owner struct {
	human.Registry
	outcome human.Outcome
	asks    atomic.Int32
}

func (o *owner) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	o.asks.Add(1)
	return human.Answer{Outcome: o.outcome}, human.Actor{Channel: "tui", Name: "ana"}, nil
}

// bare is an agent with a scope and nothing else.
type bare struct {
	ref  agent.Ref
	sess session.Session
	sc   *scope.Scope
}

func (a *bare) Ref() agent.Ref               { return a.ref }
func (a *bare) Session() session.ReadSession { return a.sess }
func (a *bare) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *bare) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *bare) Status() agent.Status         { return agent.StatusIdle }
func (a *bare) State() agent.State           { return agent.StateLive }
func (a *bare) Close(context.Context) error  { return a.sc.Close() }

type attachRig struct {
	m    *host.Manager
	svc  tools.Service
	ag   *bare
	log  session.Session
	home string
}

// rigAttach is plugin.host bound to a tree with sessions, one agent and an
// approval service answered by ask (nil: no answerer, as headless has); pre
// writes into the session's log before the agent is created.
func rigAttach(t *testing.T, ask human.Registry, safe bool, pre func(session.Session)) *attachRig {
	t.Helper()
	root, svc, _ := scoped(t, nil)
	tab, err := scope.TableKey.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.NewService(root, memstore.New(), session.Config{})
	reg := agent.NewRegistry(root)
	home := t.TempDir()
	m := host.NewManager(home, safe, "0.0.0-test")
	for _, err := range []error{
		second(session.Key.Provide(root, sessions)),
		second(agent.Agents.Provide(root, reg)),
		second(approval.Key.Provide(root, approval.New(approval.Config{Registry: ask}))),
		second(plugin.Key.Provide(root, plugin.Service(m))),
		m.Bind(root),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	s, err := sessions.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	log, _ := sessions.Get(s.ID())
	if pre != nil {
		pre(log)
	}
	r := &attachRig{m: m, svc: svc, log: log, home: home}
	if _, err := reg.SetFactory(root, agent.FactoryFunc(func(o *cordis.Context, c agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		sc, err := tab.New(o, string(c.Session))
		if err != nil {
			return nil, err
		}
		r.ag = &bare{ref: ref, sess: log, sc: sc}
		return r.ag, nil
	})); err != nil {
		t.Fatal(err)
	}
	h, err := reg.Create(root, agent.CreateOptions{Session: s.ID()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Dispose(context.Background()) })
	return r
}

func (r *attachRig) types(t *testing.T) []string {
	t.Helper()
	evs, err := r.log.Read(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Type())
	}
	return out
}

func (r *attachRig) declared(t *testing.T, tg tools.Target) []string {
	t.Helper()
	v, err := r.svc.Resolve(context.Background(), tg)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	var names []string
	for _, d := range tools.Declared(v) {
		names = append(names, d.Name())
	}
	return names
}

// DH-D-EXT-7 (C194), DH-T-EXT-11: the owner's yes is asked and logged before
// plugin-host/attached, which precedes the start; the approved bytes are copied
// under <home>/plugins/attached/<session>/<id>; the plugin's tools reach the
// asking agent's scope only. Detach by another incarnation is not found; by the
// asker it stops the plugin, removes its copy and appends detached{detached}.
func TestAttachConsentedRunsInTheAgentScopeOnly(t *testing.T) {
	o := &owner{outcome: human.OutcomeAllowedOnce}
	r := rigAttach(t, o, false, nil)
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	ctx := context.Background()
	d, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir, Tool: "plugin_manager", Call: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "stub" || d.Trust != host.TrustModelAuthored || o.asks.Load() != 1 {
		t.Fatalf("descriptor %+v after %d asks", d, o.asks.Load())
	}
	copyDir := filepath.Join(r.home, "plugins", "attached", string(r.ag.ref.Session), "stub")
	if _, err := os.Stat(filepath.Join(manifest.CodeDir(filepath.Join(copyDir, "code"), src.Digest), plugin.ManifestFile)); err != nil {
		t.Fatal(err)
	}
	got := r.types(t)
	if i, j := slices.Index(got, approval.DecidedType.Name()), slices.Index(got, host.AttachedType.Name()); i < 0 || j < i {
		t.Fatalf("log %v: attached must follow the consent's decision", got)
	}
	greet := host.ToolName("stub", "greet")
	mine := tools.Target{Agent: r.ag.ref, Scope: r.ag.ScopeKey()}
	eventually(t, "greet in the agent's scope", func() bool { return slices.Contains(r.declared(t, mine), greet) })
	if slices.Contains(r.declared(t, tools.Target{}), greet) {
		t.Fatal("an attached plugin's tool reached the root layer")
	}
	if !slices.ContainsFunc(r.m.Plugins(), func(p plugin.Descriptor) bool { return p.ID == "stub" && p.Trust == host.TrustModelAuthored }) {
		t.Fatalf("plugins %+v omit the attachment", r.m.Plugins())
	}

	other := r.ag.ref
	other.Incarnation++
	if err := r.m.Detach(ctx, other, "stub"); !isReason(err, plugin.ReasonUnavailable) {
		t.Fatalf("detach by another incarnation: %v", err)
	}
	if err := r.m.Detach(ctx, r.ag.ref, "stub"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the copy removed", func() bool { _, err := os.Stat(copyDir); return errors.Is(err, os.ErrNotExist) })
	if slices.Contains(r.declared(t, mine), greet) {
		t.Fatal("the detached plugin's tool is still declared")
	}
	evs, _ := r.log.Read(ctx, 0, 1000)
	last := evs[len(evs)-1]
	if det, err := host.DetachedType.As(last); err != nil || det != (host.Detached{ID: "stub", Reason: host.DetachDetached}) {
		t.Fatalf("last event %s: %+v %v", last.Type(), det, err)
	}
}

// DH-T-EXT-11: with no answerer (headless) the attach is
// plugin/consent-unavailable; a no is plugin/consent-refused; a manifest asking
// skills.provide is refused before anyone is asked; safe mode attaches nothing;
// modelAuthored off (P-29) refuses after the inspection, asking nothing.
// None of them copies anything or appends plugin-host/attached.
func TestAttachRefusesBeforeCopying(t *testing.T) {
	plain := stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}
	for _, c := range []struct {
		name   string
		ask    *owner
		safe   bool
		o      stubplugin.Options
		reason string
		asks   int32
		off    bool
	}{
		{"headless", nil, false, plain, plugin.ReasonConsentUnavailable, 0, false},
		{"owner says no", &owner{outcome: human.OutcomeDenied}, false, plain, plugin.ReasonConsentRefused, 1, false},
		{"skills.provide", &owner{outcome: human.OutcomeAllowedOnce}, false,
			stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt", Skill: "deploy"}, plugin.ReasonCapabilityDenied, 0, false},
		{"safe mode", &owner{outcome: human.OutcomeAllowedOnce}, true, plain, plugin.ReasonSafeMode, 0, false},
		{"modelAuthored off", &owner{outcome: human.OutcomeAllowedOnce}, false, plain, plugin.ReasonModelAuthoredOff, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ask human.Registry
			if c.ask != nil {
				ask = c.ask
			}
			r := rigAttach(t, ask, c.safe, nil)
			if c.off {
				r.m.Configure(host.Config{ModelAuthored: host.ModelAuthoredOff})
			}
			src := source(t, c.o, nil, nil)
			_, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
			if !isReason(err, c.reason) {
				t.Fatalf("err %v, want %s", err, c.reason)
			}
			if c.ask != nil && c.ask.asks.Load() != c.asks {
				t.Fatalf("asked %d times, want %d", c.ask.asks.Load(), c.asks)
			}
			if _, err := os.Stat(filepath.Join(r.home, "plugins", "attached")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("something was copied: %v", err)
			}
			if slices.Contains(r.types(t), host.AttachedType.Name()) {
				t.Fatal("a refused attach appended plugin-host/attached")
			}
		})
	}
}

// DH-D-EXT-7: an attachment is never restored. An agent created over a log
// whose attach of stub has no detached gains detached{not-restored} for it,
// and one already detached is left alone.
func TestResumeClosesOpenAttachments(t *testing.T) {
	put := func(t *testing.T, log session.Session, d event.Draft, err error) {
		t.Helper()
		if err == nil {
			_, err = log.Append(context.Background(), d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	r := rigAttach(t, nil, false, func(log session.Session) {
		d, err := host.AttachedType.Draft(host.Attached{ID: "stub", Version: "1.0.0", Trust: host.TrustModelAuthored})
		put(t, log, d, err)
		d, err = host.AttachedType.Draft(host.Attached{ID: "done", Version: "1.0.0", Trust: host.TrustModelAuthored})
		put(t, log, d, err)
		d, err = host.DetachedType.Draft(host.Detached{ID: "done", Reason: host.DetachDetached})
		put(t, log, d, err)
	})
	evs, err := r.log.Read(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var closed []host.Detached
	for _, ev := range evs[3:] {
		if d, err := host.DetachedType.As(ev); err == nil {
			closed = append(closed, d)
		}
	}
	if want := []host.Detached{{ID: "stub", Reason: host.DetachNotRestored}}; !slices.Equal(closed, want) {
		t.Fatalf("resume appended %+v, want %+v", closed, want)
	}
}

func isReason(err error, reason string) bool {
	var pe *plugin.Error
	return errors.As(err, &pe) && pe.Reason() == reason
}

// P-29: plugin.host's config resolves an empty config to modelAuthored ask and
// {modelAuthored: off} to off; {modelAuthored: maybe} fails the load with an
// error naming modelAuthored and provides no plugin.Service. An update is
// accepted in place: the same Manager reads the new value, unrestarted.
func TestConfigModelAuthoredIsAskOrOff(t *testing.T) {
	for _, c := range []struct {
		name, raw, want string
	}{
		{"empty", ``, host.ModelAuthoredAsk},
		{"off", `{"modelAuthored":"off"}`, host.ModelAuthoredOff},
		{"maybe", `{"modelAuthored":"maybe"}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, _, _ := scoped(t, nil)
			f, err := root.Use(host.Component, json.RawMessage(c.raw))
			if err == nil {
				err = f.Wait()
			}
			if c.want == "" {
				if err == nil || !strings.Contains(err.Error(), "modelAuthored") {
					t.Fatalf("load err %v, want one naming modelAuthored", err)
				}
				if _, ok := plugin.Key.Lookup(root); ok {
					t.Fatal("a refused config provided plugin.Service")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			svc, err := plugin.Key.Get(root)
			if err != nil {
				t.Fatal(err)
			}
			m := svc.(*host.Manager)
			if got := m.ModelAuthored(); got != c.want {
				t.Fatalf("modelAuthored %q, want %q", got, c.want)
			}
			flip := host.ModelAuthoredOff
			if c.want == flip {
				flip = host.ModelAuthoredAsk
			}
			if err := f.Update(json.RawMessage(`{"modelAuthored":"`+flip+`"}`), true); err != nil {
				t.Fatal(err)
			}
			now, err := plugin.Key.Get(root)
			if err != nil {
				t.Fatal(err)
			}
			if now != svc || m.ModelAuthored() != flip {
				t.Fatalf("after the update: same manager %v, modelAuthored %q, want in place %q", now == svc, m.ModelAuthored(), flip)
			}
		})
	}
}
