package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// owner answers every consent with outcome, counts the asks and keeps the
// last consent's display.
type owner struct {
	human.Registry
	outcome human.Outcome
	asks    atomic.Int32
	display atomic.Value
}

func (o *owner) Ask(_ context.Context, it human.Item) (human.Answer, human.Actor, error) {
	o.asks.Add(1)
	if p, ok := it.Payload.(approval.Prompt); ok {
		o.display.Store(p.Display)
	}
	return human.Answer{Outcome: o.outcome}, human.Actor{Channel: "tui", Name: "ana"}, nil
}

// held answers each consent with outcome once release closes, after telling
// entered that it was asked.
type held struct {
	human.Registry
	outcome human.Outcome
	entered chan struct{}
	release chan struct{}
}

func (h *held) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	h.entered <- struct{}{}
	<-h.release
	return human.Answer{Outcome: h.outcome}, human.Actor{Channel: "tui", Name: "ana"}, nil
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
	m        *host.Manager
	svc      tools.Service
	ag       *bare
	log      session.Session
	home     string
	sessions session.Service
	root     *cordis.Context
	handle   agent.Handle
	host     *cordis.Fiber // plugin.host's own fiber, with rigOpts.child
}

// rigOpts shapes rigWith: ask answers the consents (nil: no answerer, as
// headless has); pre writes into the session's log before the agent is
// created; stop replaces the tree stop; child binds plugin.host to a fiber of
// its own that the test can unload while the agent lives on.
type rigOpts struct {
	ask   human.Registry
	safe  bool
	pre   func(session.Session)
	stop  host.StopTree
	child bool
	// seam, when set, is the tree's sandbox seam in place of the trusted one.
	seam sandbox.Service
}

// heldSeam plans no start until the start's context ends: a plugin that cannot
// reach running before a stop cancels its start.
type heldSeam struct{ trustedSeam }

func (heldSeam) Prepare(ctx context.Context, _ sandbox.Policy, _ []string) (sandbox.Launch, error) {
	<-ctx.Done()
	return sandbox.Launch{}, ctx.Err()
}

// rigAttach is plugin.host bound to a tree with sessions, one agent and an
// approval service answered by ask.
func rigAttach(t *testing.T, ask human.Registry, safe bool, pre func(session.Session)) *attachRig {
	t.Helper()
	return rigWith(t, rigOpts{ask: ask, safe: safe, pre: pre})
}

func rigWith(t *testing.T, o rigOpts) *attachRig {
	t.Helper()
	seam := o.seam
	if seam == nil {
		seam = trustedSeam{}
	}
	root, svc, _ := scopedWith(t, nil, seam)
	tab, err := scope.TableKey.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.NewService(root, memstore.New(), session.Config{})
	reg := agent.NewRegistry(root)
	home := t.TempDir()
	m := host.NewManager(home, o.safe, "0.0.0-test")
	if o.stop != nil {
		m = host.NewManagerWithStop(home, "0.0.0-test", o.stop)
	}
	r := &attachRig{m: m, svc: svc, home: home, sessions: sessions, root: root}
	bind := func() error { return m.Bind(root) }
	if o.child {
		bind = func() error {
			f, err := root.Use(cordis.Define("test.plugin-host", func(ctx *cordis.Context, _ cordis.None) error { return m.Bind(ctx) }), cordis.None{})
			if err == nil {
				err = f.Wait()
			}
			r.host = f
			return err
		}
	}
	for _, err := range []error{
		second(session.Key.Provide(root, sessions)),
		second(agent.Agents.Provide(root, reg)),
		second(approval.Key.Provide(root, approval.New(approval.Config{Registry: o.ask}))),
		second(plugin.Key.Provide(root, plugin.Service(m))),
		bind(),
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
	if o.pre != nil {
		o.pre(log)
	}
	r.log = log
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
	r.handle = h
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
	if !slices.Contains(r.declared(t, mine), greet) {
		t.Fatal("Attach returned before the plugin's tools reached the agent's scope")
	}
	if slices.Contains(r.declared(t, tools.Target{}), greet) {
		t.Fatal("an attached plugin's tool reached the root layer")
	}
	if got := r.m.Attachments(r.ag.ref); len(got) != 1 || got[0].ID != "stub" || got[0].Trust != host.TrustModelAuthored {
		t.Fatalf("attachments %+v, want the stub", got)
	}
	if slices.ContainsFunc(r.m.Plugins(), func(p plugin.Descriptor) bool { return p.ID == "stub" }) {
		t.Fatalf("plugins %+v hold the attachment as if installed", r.m.Plugins())
	}

	other := r.ag.ref
	other.Incarnation++
	if err := r.m.Detach(ctx, other, "stub"); !isReason(err, plugin.ReasonUnavailable) {
		t.Fatalf("detach by another incarnation: %v", err)
	}
	if err := r.m.Detach(ctx, r.ag.ref, "stub"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(copyDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Detach returned with the copy still there: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(copyDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Detach left the session's empty directory: %v", err)
	}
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
// modelAuthored off (P-29) refuses after the inspection, asking nothing; a
// plugin whose requires.dsh excludes the running version is refused by the
// inspection, before anyone is asked.
// None of them copies anything or appends plugin-host/attached.
func TestAttachRefusesBeforeCopying(t *testing.T) {
	plain := stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}
	for _, c := range []struct {
		name     string
		ask      *owner
		safe     bool
		o        stubplugin.Options
		reason   string
		asks     int32
		off      bool
		requires string
	}{
		{"headless", nil, false, plain, plugin.ReasonConsentUnavailable, 0, false, ""},
		{"owner says no", &owner{outcome: human.OutcomeDenied}, false, plain, plugin.ReasonConsentRefused, 1, false, ""},
		{"skills.provide", &owner{outcome: human.OutcomeAllowedOnce}, false,
			stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt", Skill: "deploy"}, plugin.ReasonCapabilityDenied, 0, false, ""},
		{"safe mode", &owner{outcome: human.OutcomeAllowedOnce}, true, plain, plugin.ReasonSafeMode, 0, false, ""},
		{"modelAuthored off", &owner{outcome: human.OutcomeAllowedOnce}, false, plain, plugin.ReasonModelAuthoredOff, 0, true, ""},
		{"requires a newer dsh", &owner{outcome: human.OutcomeAllowedOnce}, false, plain, plugin.ReasonVersionUnsupported, 0, false, ">=0.4.0"},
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
			if c.requires != "" {
				requireDSH(t, src.Dir, c.requires)
			}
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

// The requires.dsh check reads the build's version as a release spells it: a
// Go module version's "v" is dropped, and a build with none checks no range.
func TestAttachChecksTheRunningVersion(t *testing.T) {
	for in, want := range map[string]string{"v0.4.2": "0.4.2", "0.5.0-rc.1": "0.5.0-rc.1", "(devel)": "", "": "", "dev": ""} {
		if got := host.RunningVersion(host.NewManager(t.TempDir(), false, in)); got != want {
			t.Errorf("running version of %q is %q, want %q", in, got, want)
		}
	}
}

// requireDSH rewrites dir's manifest to require dsh rng.
func requireDSH(t *testing.T, dir, rng string) {
	t.Helper()
	p := filepath.Join(dir, plugin.ManifestFile)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m plugin.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Requires = &plugin.Requires{DSH: rng}
	if raw, err = json.Marshal(m); err == nil {
		err = os.WriteFile(p, raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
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

// DH-D-EXT-7: the copy and state a killed host left of an attachment go when
// its session is resumed; those of a process this host has not confirmed gone
// stay.
func TestResumeDropsTheCopiesAKilledHostLeft(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%v", held), func(t *testing.T) {
			stop := &flakyStop{}
			r := rigWith(t, rigOpts{ask: &owner{outcome: human.OutcomeAllowedOnce}, stop: stop.stop})
			ctx := context.Background()
			if held {
				src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
				if _, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); err != nil {
					t.Fatal(err)
				}
				stop.failing.Store(-1)
			}
			_ = r.handle.Dispose(ctx) // an unconfirmed stop is not this call's error
			if held && !slices.ContainsFunc(r.m.EveryAttachment(), func(a plugin.Attachment) bool { return a.Status.State == plugin.StateStoppingUnconfirmed }) {
				t.Fatalf("the attachments %+v hold no unconfirmed stop", r.m.EveryAttachment())
			}
			for _, f := range []string{"code/d1/plugin.py", "state/notes"} {
				p := filepath.Join(r.copyDir("left"), filepath.FromSlash(f))
				if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte("x"), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			reg, err := agent.Agents.Get(r.root)
			if err != nil {
				t.Fatal(err)
			}
			h, err := reg.Create(r.root, agent.CreateOptions{Session: r.log.ID()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Dispose(ctx) })
			stop.failing.Store(0)
			left, err := os.ReadDir(filepath.Join(r.home, "plugins", "attached"))
			if err != nil || (len(left) != 0) != held {
				t.Fatalf("after the resume the home holds %v (%v)", left, err)
			}
		})
	}
}

// A resume removes the directory of exactly its own session. An id that names
// none, which a client can choose, removes nothing and may attach nothing.
func TestResumeLeavesOtherSessionsCopies(t *testing.T) {
	kept := []string{"plugins/attached/a/p/code", "plugins/attached/other/p/code", "plugins/installed", "config"}
	for id, gone := range map[session.ID]string{
		"a": kept[0], "A": "", "a.": "", "a/p": "", `a\p`: "", "a/": "",
		".": "", "..": "", "../attached/other": "", "../..": "", "none": "",
	} {
		t.Run(string(id), func(t *testing.T) {
			ask := &owner{outcome: human.OutcomeAllowedOnce}
			r := rigAttach(t, ask, false, nil)
			ctx := context.Background()
			for _, f := range kept {
				p := filepath.Join(r.home, filepath.FromSlash(f))
				if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte("x"), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.sessions.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: string(id)}}); err != nil {
				t.Fatal(err)
			}
			reg, err := agent.Agents.Get(r.root)
			if err != nil {
				t.Fatal(err)
			}
			h, err := reg.Create(r.root, agent.CreateOptions{Session: id})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Dispose(ctx) })
			for _, f := range kept {
				if _, err := os.Stat(filepath.Join(r.home, filepath.FromSlash(f))); errors.Is(err, os.ErrNotExist) != (f == gone) {
					t.Errorf("after the resume of %q, %s: %v", id, f, err)
				}
			}
			if id == "a" || id == "A" || id == "none" {
				return
			}
			src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
			_, err = r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
			if !isReason(err, plugin.ReasonUnavailable) || !strings.Contains(err.Error(), "not a directory name") || ask.asks.Load() != 0 {
				t.Errorf("attach to %q = %v after %d consents; want it refused before any", id, err, ask.asks.Load())
			}
		})
	}
}

func isReason(err error, reason string) bool {
	var pe *plugin.Error
	return errors.As(err, &pe) && pe.Reason() == reason
}

// lastDetached is the last event of r's log as plugin-host/detached.
func (r *attachRig) lastDetached(t *testing.T) host.Detached {
	t.Helper()
	evs, err := r.log.Read(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	d, err := host.DetachedType.As(evs[len(evs)-1])
	if err != nil {
		t.Fatalf("last event %s: %v", evs[len(evs)-1].Type(), err)
	}
	return d
}

// copyDir is where r's session holds id's approved copy.
func (r *attachRig) copyDir(id string) string {
	return filepath.Join(r.home, "plugins", "attached", string(r.ag.ref.Session), id)
}

// editManifest rewrites the manifest in dir with edit.
func editManifest(t *testing.T, dir string, edit func(*plugin.Manifest)) {
	t.Helper()
	file := filepath.Join(dir, plugin.ManifestFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var m plugin.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	edit(&m)
	if raw, err = json.Marshal(m); err == nil {
		err = os.WriteFile(file, raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// DH-D-EXT-7: a consented plugin that fails after the start returned -- here
// its handshake names another version -- is the attach's error: the model is
// told, the copy is removed, detached{start-failed} follows the attached, and
// nothing stays attached or declared.
func TestAttachThatCannotStartIsDetached(t *testing.T) {
	r := rigAttach(t, &owner{outcome: human.OutcomeAllowedOnce}, false, nil)
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	editManifest(t, src.Dir, func(m *plugin.Manifest) { m.Version = "9.9.9" })
	_, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
	if !isReason(err, plugin.ReasonIdentityMismatch) || !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("attach err %v, want the failed start", err)
	}
	if got := r.lastDetached(t); got != (host.Detached{ID: "stub", Reason: host.DetachStartFailed}) {
		t.Fatalf("last event %+v, want detached{start-failed}", got)
	}
	if !slices.Contains(r.types(t), host.AttachedType.Name()) {
		t.Fatal("no plugin-host/attached precedes the detached")
	}
	if _, err := os.Stat(r.copyDir("stub")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the failed attach left its copy: %v", err)
	}
	if got := r.m.Attachments(r.ag.ref); len(got) != 0 {
		t.Fatalf("a failed attach stays attached: %+v", got)
	}
	if slices.Contains(r.declared(t, tools.Target{Agent: r.ag.ref, Scope: r.ag.ScopeKey()}), host.ToolName("stub", "greet")) {
		t.Fatal("a failed attach declared a tool")
	}
}

// DH-D-EXT-7: the id and the per-session room are reserved before the owner is
// asked. While four attaches wait for consent, the same id again is refused as
// already attached and a fifth plugin as past the cap, without asking; the
// refusals then release every reservation, so the fifth reaches the owner.
func TestAttachReservesItsIDAndRoomBeforeTheConsent(t *testing.T) {
	o := &held{outcome: human.OutcomeDenied, entered: make(chan struct{}, 8), release: make(chan struct{})}
	r := rigAttach(t, o, false, nil)
	ctx := context.Background()
	dir := map[string]string{}
	for _, n := range []string{"s1", "s2", "s3", "s4", "s5"} {
		dir[n] = source(t, stubplugin.Options{Name: n, Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil).Dir
	}
	var wg sync.WaitGroup
	var once sync.Once
	t.Cleanup(func() {
		once.Do(func() { close(o.release) })
		wg.Wait()
	})
	errs := make(chan error, 5)
	attach := func(n string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: dir[n]})
			errs <- err
		}()
	}
	for _, n := range []string{"s1", "s2", "s3", "s4"} {
		attach(n)
	}
	for range 4 {
		<-o.entered
	}
	if _, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: dir["s1"]}); !isReason(err, plugin.ReasonUnavailable) ||
		!strings.Contains(err.Error(), "already attached") {
		t.Fatalf("the same id while its consent is pending: %v", err)
	}
	if _, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: dir["s5"]}); !isReason(err, plugin.ReasonOverloaded) {
		t.Fatalf("a fifth plugin while four consents are pending: %v", err)
	}
	once.Do(func() { close(o.release) })
	for range 4 {
		if err := <-errs; !isReason(err, plugin.ReasonConsentRefused) {
			t.Fatalf("a held attach ended %v, want consent-refused", err)
		}
	}
	attach("s5")
	<-o.entered
	if err := <-errs; !isReason(err, plugin.ReasonConsentRefused) {
		t.Fatalf("after the refusals the fifth ended %v, want it asked and refused", err)
	}
}

// extensions.md §6.2: the consent displays each capability's parameters --
// the exact tools a tools.call may call and the event types a
// session.events.read may read -- since the attach grants exactly those.
func TestAttachConsentShowsCapabilityParameters(t *testing.T) {
	o := &owner{outcome: human.OutcomeDenied}
	r := rigAttach(t, o, false, nil)
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt", Subscribe: []string{"plugin:writer/note"}}, nil, nil)
	editManifest(t, src.Dir, func(m *plugin.Manifest) {
		m.Capabilities = append(m.Capabilities, plugin.Capability{Name: plugin.CapToolsCall, Reason: "reads files",
			Parameters: &plugin.Parameters{Tools: []string{"read_file", "glob"}}})
	})
	if _, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); !isReason(err, plugin.ReasonConsentRefused) {
		t.Fatal(err)
	}
	shown, _ := o.display.Load().(string)
	for _, want := range []string{
		"capability " + plugin.CapEventsRead + " [event types plugin:writer/note]",
		"capability " + plugin.CapToolsCall + " [tools read_file, glob]: reads files",
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("the consent's display lacks %q:\n%s", want, shown)
		}
	}
}

// extensions.md §6.2: an attachment granted session.events.read is sent the
// subscribed events of its own session only; another session's never arrive.
func TestAttachedPluginReadsOnlyItsSessionEvents(t *testing.T) {
	r := rigAttach(t, &owner{outcome: human.OutcomeAllowedOnce}, false, nil)
	file := filepath.Join(t.TempDir(), "events.jsonl")
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt",
		Subscribe: []string{"plugin:writer/note"}, EventsFile: file}, nil, nil)
	ctx := context.Background()
	if _, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); err != nil {
		t.Fatal(err)
	}
	if l := awaitLines(t, file, func(ls []map[string]any) bool { return len(ls) >= 1 })[0]; l["request"] != plugin.MethodSubscribe || l["outcome"] != "ok" {
		t.Fatalf("subscribe: %v", l)
	}
	other, err := r.sessions.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	// Another session's event first: delivered in order, it would arrive first.
	if _, err := other.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{"n":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{"n":2}`)); err != nil {
		t.Fatal(err)
	}
	lines := awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "method", plugin.MethodEventsNotify) >= 1 })
	for _, l := range lines {
		if l["method"] != plugin.MethodEventsNotify {
			continue
		}
		var ev struct{ Session string }
		b, _ := json.Marshal(l["params"])
		_ = json.Unmarshal(b, &ev)
		if ev.Session != string(r.log.ID()) {
			t.Fatalf("event of session %q reached a plugin attached to %q", ev.Session, r.log.ID())
		}
	}
}

// extensions.md §6.2 ownership: unloading plugin.host ends its attachments
// while their agent lives on -- the process stops, its tools leave the agent's
// scope, its copy is removed and detached{host-unloaded} is appended -- and no
// attach starts after.
func TestHostUnloadEndsAttachmentsButNotTheAgent(t *testing.T) {
	r := rigWith(t, rigOpts{ask: &owner{outcome: human.OutcomeAllowedOnce}, child: true})
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	ctx := context.Background()
	if _, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); err != nil {
		t.Fatal(err)
	}
	r.host.Dispose()
	if got := r.lastDetached(t); got != (host.Detached{ID: "stub", Reason: host.DetachHostUnloaded}) {
		t.Fatalf("last event %+v, want detached{host-unloaded}", got)
	}
	if got := r.m.Attachments(r.ag.ref); len(got) != 0 {
		t.Fatalf("attachments after the unload: %+v", got)
	}
	if _, err := os.Stat(r.copyDir("stub")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unload left the copy: %v", err)
	}
	// The agent's scope still resolves; the plugin's tool is gone from it.
	if slices.Contains(r.declared(t, tools.Target{Agent: r.ag.ref, Scope: r.ag.ScopeKey()}), host.ToolName("stub", "greet")) {
		t.Fatal("the unloaded host's attached tool is still declared")
	}
	if _, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); !isReason(err, plugin.ReasonUnavailable) {
		t.Fatalf("attach after the unload: %v", err)
	}
}

// A plugin.host unload that begins while an attach is between its unbound
// check and its start waits for that start to publish, then ends it like any
// other attachment: nothing is left running, declared or on disk, and the log
// ends detached{host-unloaded}.
func TestHostUnloadDuringAStartEndsTheAttachment(t *testing.T) {
	r := rigWith(t, rigOpts{ask: &owner{outcome: human.OutcomeAllowedOnce}, child: true})
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	host.SetBeforeStart(r.m, func() { close(entered); <-release })
	var wg sync.WaitGroup
	var once sync.Once
	t.Cleanup(func() {
		once.Do(func() { close(release) })
		wg.Wait()
	})
	attached, unloaded := make(chan error, 1), make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
		attached <- err
	}()
	<-entered
	go func() {
		defer wg.Done()
		r.host.Dispose()
		close(unloaded)
	}()
	eventually(t, "the unload to begin", func() bool { return host.Unbound(r.m) })
	once.Do(func() { close(release) })
	<-unloaded
	// Whether the attach saw running before the unload stopped it is timing;
	// either way the unload must have ended it.
	<-attached
	if got := r.m.Attachments(r.ag.ref); len(got) != 0 {
		t.Fatalf("attachments after the unload: %+v", got)
	}
	if got := r.lastDetached(t); got != (host.Detached{ID: "stub", Reason: host.DetachHostUnloaded}) {
		t.Fatalf("last event %+v, want detached{host-unloaded}", got)
	}
	if _, err := os.Stat(r.copyDir("stub")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unload left the copy: %v", err)
	}
	if slices.Contains(r.declared(t, tools.Target{Agent: r.ag.ref, Scope: r.ag.ScopeKey()}), host.ToolName("stub", "greet")) {
		t.Fatal("the attachment started during the unload is still declared")
	}
}

// The unload's stop of a plugin still starting reports its closed status to the
// waiting attach; that report must not turn the unload's detached{host-unloaded}
// into detached{start-failed}. The sandbox seam holds the start until the
// unload's close cancels it, so the plugin never reaches running, and the stop
// is held, its tree gone, until the attach has settled its reason, the order in
// which the overwrite was seen.
func TestHostUnloadInterruptingAStartKeepsItsReason(t *testing.T) {
	r := rigWith(t, rigOpts{ask: &owner{outcome: human.OutcomeAllowedOnce}, child: true, seam: heldSeam{}})
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	entered, release, decided := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var letGo, decide sync.Once
	settled := func() { decide.Do(func() { close(decided) }) }
	host.SetBeforeStart(r.m, func() { close(entered); <-release })
	host.SetStartSettled(r.m, settled)
	host.SetBeforeStopReason(r.m, func() { <-decided })
	var wg sync.WaitGroup
	t.Cleanup(func() {
		letGo.Do(func() { close(release) })
		settled()
		wg.Wait()
	})
	attached, unloaded := make(chan error, 1), make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
		// Should the attach return without settling a reason, the stop goes on
		// and the check below fails rather than the test hanging.
		settled()
		attached <- err
	}()
	<-entered
	go func() {
		defer wg.Done()
		r.host.Dispose()
		close(unloaded)
	}()
	eventually(t, "the unload to begin", func() bool { return host.Unbound(r.m) })
	letGo.Do(func() { close(release) })
	<-unloaded
	if err := <-attached; err == nil {
		t.Fatal("the attach returned running; the held start must end in the unload's close")
	}
	if got := r.lastDetached(t); got != (host.Detached{ID: "stub", Reason: host.DetachHostUnloaded}) {
		t.Fatalf("last event %+v, want detached{host-unloaded}", got)
	}
	if got := r.m.Attachments(r.ag.ref); len(got) != 0 {
		t.Fatalf("attachments after the unload: %+v", got)
	}
}

// The agent's disposal of a plugin still starting is held to the same order as
// the unload above: the closed status its stop reports to the waiting attach
// must not turn detached{agent-disposed} into detached{start-failed}.
func TestAgentDisposalInterruptingAStartKeepsItsReason(t *testing.T) {
	r := rigWith(t, rigOpts{ask: &owner{outcome: human.OutcomeAllowedOnce}, seam: heldSeam{}})
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	decided := make(chan struct{})
	var decide sync.Once
	settled := func() { decide.Do(func() { close(decided) }) }
	host.SetStartSettled(r.m, settled)
	host.SetBeforeStopReason(r.m, func() { <-decided })
	ctx, cancel := context.WithCancel(context.Background())
	attached := make(chan error, 1)
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		settled()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
		// As above: an attach that settles no reason fails the check below
		// rather than hanging the stop.
		settled()
		attached <- err
	}()
	eventually(t, "the start to publish", func() bool { return len(r.m.Attachments(r.ag.ref)) == 1 })
	if err := r.ag.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-attached; err == nil {
		t.Fatal("the attach returned running; the held start must end in the disposal's close")
	}
	if got := r.lastDetached(t); got != (host.Detached{ID: "stub", Reason: host.DetachAgentEnded}) {
		t.Fatalf("last event %+v, want detached{agent-disposed}", got)
	}
	if got := r.m.Attachments(r.ag.ref); len(got) != 0 {
		t.Fatalf("attachments after the disposal: %+v", got)
	}
}

// The host's plugins inspection keeps installed and attached apart without
// hiding either: list and get read the installed plugins, attachments lists
// every session's attachments with its agent and model-authored trust, and
// get with a session reads that session's attachment.
func TestInspectionListsAttachmentsApartFromInstalled(t *testing.T) {
	r := rigAttach(t, &owner{outcome: human.OutcomeAllowedOnce}, false, nil)
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	if _, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); err != nil {
		t.Fatal(err)
	}
	var pv inspect.Provider
	for _, p := range inspect.Builtin(inspect.Sources{Plugins: func() (plugin.Service, bool) { return r.m, true }}) {
		if p.Name == "Plugins" {
			pv = p
		}
	}
	read := func(method, input string) (any, error) {
		for _, m := range pv.Methods {
			if m.Name == method {
				return m.Read(inspect.Request{Provider: pv.Name, Method: method, Input: json.RawMessage(input)})
			}
		}
		t.Fatalf("plugins has no method %q", method)
		return nil, nil
	}
	got, err := read("attachments", "")
	if err != nil {
		t.Fatal(err)
	}
	as, _ := got.([]plugin.Attachment)
	if len(as) != 1 || as[0].ID != "stub" || as[0].Agent != r.ag.ref || as[0].Trust != host.TrustModelAuthored {
		t.Fatalf("attachments %+v, want the stub attached by the agent", got)
	}
	got, err = read("get", `{"id":"stub","session":"`+string(r.ag.ref.Session)+`"}`)
	if a, ok := got.(plugin.Attachment); err != nil || !ok || a.ID != "stub" || a.Status.State != plugin.StateRunning {
		t.Fatalf("get in the session: %+v %v", got, err)
	}
	if got, err := read("list", ""); err != nil || slices.ContainsFunc(got.([]plugin.Descriptor), func(d plugin.Descriptor) bool { return d.ID == "stub" }) {
		t.Fatalf("list %+v %v holds the attachment as installed", got, err)
	}
	if _, err := read("get", `{"id":"stub"}`); err == nil {
		t.Fatal("get without a session found the attachment as an installed plugin")
	}
}

// The owner inventory (A18, DH-D-HOST-10) shows an attached plugin beside the
// installed ones, its row naming the session it runs in, and drops it on
// detach; the page draws it as attached to that session in every language.
func TestInventoryListsAttachmentsWithTheirSession(t *testing.T) {
	r := rigAttach(t, &owner{outcome: human.OutcomeAllowedOnce}, false, nil)
	installed, err := r.m.Run(r.root, source(t, stubplugin.Options{Name: "kept", Version: "2.0.0"}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(installed.Dispose)
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	if _, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); err != nil {
		t.Fatal(err)
	}
	inv := inventory.New(r.root)
	ps := inv.Plugins()
	sid := string(r.ag.ref.Session)
	i := slices.IndexFunc(ps.Rows, func(p inventory.Plugin) bool { return p.Name == "stub" })
	if !ps.Available || i < 0 || ps.Rows[i].Session != sid || ps.Rows[i].State != string(plugin.StateRunning) || ps.Rows[i].Version != "1.0.0" {
		t.Fatalf("inventory plugins %+v, want the stub running attached to %s", ps, sid)
	}
	if !slices.ContainsFunc(ps.Rows, func(p inventory.Plugin) bool { return p.Name == "kept" && p.Session == "" }) {
		t.Fatalf("inventory plugins %+v lack the installed plugin as host scope", ps)
	}
	for _, lang := range ui.Langs {
		html, err := inventory.PluginsView.HTML(ui.Req{Lang: lang}, ps)
		if err != nil {
			t.Fatal(err)
		}
		label := msg.Table(lang)[msg.InventoryPluginsAttached]
		if label == "" || !strings.Contains(html.String(), `data-session="`+sid+`"`) || !strings.Contains(html.String(), label+" "+sid) {
			t.Errorf("%s: the plugin section does not draw the attachment's session: %s", lang, html)
		}
	}
	if err := r.m.Detach(context.Background(), r.ag.ref, "stub"); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(inv.Plugins().Rows, func(p inventory.Plugin) bool { return p.Name == "stub" }) {
		t.Fatalf("inventory plugins %+v still hold the detached plugin", inv.Plugins())
	}
}

// A detach whose stop cannot confirm the tree gone is an error, not a success:
// the attachment, its copy and its retry stay, and no detached is appended.
// The next detach confirms the stop and ends it.
func TestDetachThatCannotConfirmTheStopKeepsTheAttachment(t *testing.T) {
	stop := &flakyStop{}
	r := rigWith(t, rigOpts{ask: &owner{outcome: human.OutcomeAllowedOnce}, stop: stop.stop})
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	ctx := context.Background()
	if _, err := r.m.Attach(ctx, plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir}); err != nil {
		t.Fatal(err)
	}
	stop.failing.Store(-1)
	if err := r.m.Detach(ctx, r.ag.ref, "stub"); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("detach with an unconfirmed stop: %v", err)
	}
	if got := r.m.Attachments(r.ag.ref); len(got) != 1 || got[0].Status.State != plugin.StateStoppingUnconfirmed {
		t.Fatalf("after the unconfirmed stop: %+v", got)
	}
	if _, err := os.Stat(r.copyDir("stub")); err != nil {
		t.Fatalf("the copy of a surviving process was removed: %v", err)
	}
	if slices.Contains(r.types(t), host.DetachedType.Name()) {
		t.Fatal("an unconfirmed stop appended detached")
	}
	stop.failing.Store(0)
	if err := r.m.Detach(ctx, r.ag.ref, "stub"); err != nil {
		t.Fatal(err)
	}
	if got := r.lastDetached(t); got != (host.Detached{ID: "stub", Reason: host.DetachDetached}) {
		t.Fatalf("last event %+v after the retry", got)
	}
	if got := r.m.Attachments(r.ag.ref); len(got) != 0 {
		t.Fatalf("after the confirmed stop: %+v", got)
	}
	if _, err := os.Stat(r.copyDir("stub")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the confirmed stop left the copy: %v", err)
	}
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

// An attach of an id an installed plugin holds is refused: its tools would
// carry the installed plugin's names and origin and shadow them in the asking
// agent's scope. Refused before the consent when the installed plugin already
// runs, and after it when the installed plugin started during the consent.
func TestAttachRefusesAnIDAnInstalledPluginHolds(t *testing.T) {
	o := &owner{outcome: human.OutcomeAllowedOnce}
	r := rigAttach(t, o, false, nil)
	installed, err := r.m.Run(r.root, source(t, stubplugin.Options{Name: "stub", Version: "2.0.0"}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	src := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	_, err = r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
	if !isReason(err, plugin.ReasonUnavailable) || !strings.Contains(err.Error(), "installed on this host") {
		t.Fatalf("attach over an installed id: %v", err)
	}
	if o.asks.Load() != 0 || len(r.m.Attachments(r.ag.ref)) != 0 || slices.Contains(r.types(t), host.AttachedType.Name()) {
		t.Fatalf("a refused attach asked %d times, left %+v, logged %v", o.asks.Load(), r.m.Attachments(r.ag.ref), r.types(t))
	}
	installed.Dispose()

	h := &held{outcome: human.OutcomeAllowedOnce, entered: make(chan struct{}, 1), release: make(chan struct{})}
	r = rigAttach(t, h, false, nil)
	done := make(chan error, 1)
	go func() {
		_, err := r.m.Attach(context.Background(), plugin.AttachRequest{Agent: r.ag.ref, Dir: src.Dir})
		done <- err
	}()
	<-h.entered
	installed, err = r.m.Run(r.root, source(t, stubplugin.Options{Name: "stub", Version: "2.0.0"}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(installed.Dispose)
	close(h.release)
	if err := <-done; !isReason(err, plugin.ReasonUnavailable) || !strings.Contains(err.Error(), "installed on this host") {
		t.Fatalf("attach whose id was installed during the consent: %v", err)
	}
	if len(r.m.Attachments(r.ag.ref)) != 0 {
		t.Fatalf("attachments %+v after the refusal", r.m.Attachments(r.ag.ref))
	}
	if _, err := os.Stat(filepath.Join(r.home, "plugins", "attached", string(r.ag.ref.Session), "stub")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused attach left its copy: %v", err)
	}
	evs, _ := r.log.Read(context.Background(), 0, 1000)
	last := evs[len(evs)-1]
	if det, err := host.DetachedType.As(last); err != nil || det != (host.Detached{ID: "stub", Reason: host.DetachStartFailed}) {
		t.Fatalf("last event %s: %+v %v", last.Type(), det, err)
	}
	if !slices.ContainsFunc(r.m.Plugins(), func(p plugin.Descriptor) bool { return p.ID == "stub" && p.Version == "2.0.0" }) {
		t.Fatalf("plugins %+v lost the installed stub", r.m.Plugins())
	}
}
