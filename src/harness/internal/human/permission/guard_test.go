package permission_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// passes is a Reviewer that passes the calls it holds, once each.
type passes map[string]bool

func (p passes) Reviewed(_ agent.Ref, id string) bool {
	ok := p[id]
	delete(p, id)
	return ok
}

func mounted(t *testing.T, f *cordis.Fiber, err error) *cordis.Fiber {
	t.Helper()
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// guarded is w with the tool registry, one tool and permission.guard. The
// returned call runs the tool for ag as a nested call, which needs no message.
func guarded(t *testing.T, w *world) func(ag agent.Ref, h session.Session, id string) tools.Result {
	t.Helper()
	svc := core.NewWith(w.root, scope.NewTable(w.root), core.Config{Approval: w.approval})
	if _, err := svc.Register(w.root, tools.Define(tools.Spec[struct{}, string]{Name: "probe", Description: "Runs.",
		Run: func(context.Context, struct{}, tools.Run) (string, error) { return "ran", nil }})); err != nil {
		t.Fatal(err)
	}
	f, err := w.root.Apply("test.tools", func(c *cordis.Context) error {
		if _, err := session.Key.Provide(c, w.sessions); err != nil {
			return err
		}
		_, err := tools.Key.Provide(c, svc)
		return err
	})
	mounted(t, f, err)
	f, err = w.root.Use(permission.GuardComponent, cordis.None{})
	mounted(t, f, err)
	return func(ag agent.Ref, h session.Session, id string) tools.Result {
		t.Helper()
		v, err := svc.Resolve(bg, tools.Target{Agent: ag})
		if err != nil {
			t.Fatal(err)
		}
		out, err := svc.ExecuteBatch(bg, tools.Batch{View: v, Log: h, Origin: tools.OriginScript, Parent: "outer",
			Calls: []tools.CallRequest{{ID: id, Name: "probe", Arguments: "{}"}}})
		if err != nil {
			t.Fatal(err)
		}
		return out.Results[0]
	}
}

// The guard passes the calls of a session outside auto, refuses every call of an
// auto session no reviewer passed, passes a reviewed call once, and refuses a
// call of an auto session that ended.
func TestGuardRefusesAnUnreviewedCall(t *testing.T) {
	w := newWorld(t, table())
	call := guarded(t, w)
	h := w.live(t, me.Session)
	if res := call(me, h, "n1"); res.IsError {
		t.Fatalf("outside auto: %+v", res)
	}
	if _, err := w.svc.Set(bg, me, permission.Auto, approval.By{Principal: "alice"}); err != nil {
		t.Fatal(err)
	}
	if res := call(me, h, "n2"); res.Code != permission.CodeNoReviewer {
		t.Fatalf("auto without a reviewer: %+v", res)
	}
	f, err := w.root.Apply("test.reviewer", func(c *cordis.Context) error {
		_, err := permission.ReviewerKey.Provide(c, passes{"n3": true})
		return err
	})
	mounted(t, f, err)
	if res := call(me, h, "n3"); res.IsError {
		t.Fatalf("a reviewed call: %+v", res)
	}
	if res := call(me, h, "n4"); res.Code != permission.CodeNoReviewer {
		t.Fatalf("a call the reviewer did not pass: %+v", res)
	}
	other := w.live(t, "s-other")
	if res := call(agent.Ref{Session: "s-gone", Incarnation: 1}, other, "n5"); res.IsError {
		t.Fatalf("a call of a session never live: %+v", res)
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if res := call(me, other, "n6"); res.Code != permission.CodeUnreadable {
		t.Fatalf("a call of an auto session that ended: %+v", res)
	}
}

// A log that cannot be read is no answer, and the next read starts where the
// failed one did.
func TestSelectionsReportAnUnreadableLog(t *testing.T) {
	w := newWorld(t, table())
	h := w.live(t, me.Session)
	if _, err := w.svc.Set(bg, me, permission.Auto, approval.By{Principal: "alice"}); err != nil {
		t.Fatal(err)
	}
	sel := permission.NewSelections()
	if _, err := sel.Auto(bg, &flakyLog{Session: h, readErr: errors.New("log unreadable")}); err == nil {
		t.Fatal("an unreadable log was answered")
	}
	if auto, err := sel.Auto(bg, h); err != nil || !auto {
		t.Fatalf("auto = %t, %v after the log came back", auto, err)
	}
}

// OfferAuto adds auto while its owner lives and is refused twice; an operator's
// own entry auto stands in its place.
func TestOfferAuto(t *testing.T) {
	cfg := table()
	cfg.Presets = slices.DeleteFunc(cfg.Presets, func(p permission.Preset) bool { return p.Name == permission.Auto })
	w := newWorld(t, cfg)
	offer := func(svc *permission.Service, name string) *cordis.Fiber {
		f, err := w.root.Apply(name, func(c *cordis.Context) error { _, err := svc.OfferAuto(c); return err })
		return mounted(t, f, err)
	}
	if _, ok := w.svc.Lookup(permission.Auto); ok {
		t.Fatal("auto is offered without a review layer")
	}
	f := offer(w.svc, "test.offer")
	p, ok := w.svc.Lookup(permission.Auto)
	if !ok || p.Mode != sandbox.DangerFullAccess || p.Approval != approval.PolicyAsk {
		t.Fatalf("auto = %+v, %t", p, ok)
	}
	if _, err := w.svc.OfferAuto(owner(t, w.root, "test.second")); err == nil {
		t.Fatal("a second offer was accepted")
	}
	f.Dispose()
	if _, ok := w.svc.Lookup(permission.Auto); ok {
		t.Fatal("auto is offered after its owner ended")
	}

	own := newWorld(t, table())
	offer(own.svc, "test.offer.own")
	if p, _ := own.svc.Lookup(permission.Auto); p.Approval != approval.PolicyNever || len(own.svc.Presets()) != len(table().Presets) {
		t.Fatalf("the operator's auto became %+v", p)
	}
}

// A profile without a command registry still has the preset table.
func TestComponentLoadsWithoutCommands(t *testing.T) {
	w := newWorld(t, table())
	f, err := w.root.Apply("test.providers", func(c *cordis.Context) error {
		_, e1 := session.Key.Provide(c, w.sessions)
		_, e2 := views.Key.Provide(c, views.New())
		_, e3 := sandbox.ResolverKey.Provide(c, sandbox.Resolver(w.resolver))
		_, e4 := approval.Key.Provide(c, w.approval)
		return errors.Join(e1, e2, e3, e4)
	})
	mounted(t, f, err)
	f, err = w.root.Use(permission.Component, table())
	mounted(t, f, err)
	if _, err := permission.Key.Get(w.root); err != nil {
		t.Fatal(err)
	}
}

// A new subagent of an auto session is recorded auto with its own sandbox mode,
// so its calls need a review; a subagent of another session is not, and one whose
// parent is not live is not created.
func TestSubagentOfAnAutoSessionIsAuto(t *testing.T) {
	w := newWorld(t, table())
	call := guarded(t, w)
	reg := lifecycle(t, w)
	create := func(id session.ID, parent agent.Ref) (agent.Ref, session.Session) {
		t.Helper()
		a, err := reg.Create(w.root, agent.CreateOptions{Session: id, Parent: parent})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Dispose(bg) })
		h, _ := w.sessions.Get(id)
		return a.Agent().Ref(), h
	}
	parent, _ := create("s-parent", agent.Ref{})
	plain, h := create("s-plain", parent)
	if res := call(plain, h, "n1"); res.IsError {
		t.Fatalf("a subagent of a session outside auto: %+v", res)
	}
	if _, err := w.svc.Set(bg, parent, permission.Auto, approval.By{Principal: "alice"}); err != nil {
		t.Fatal(err)
	}
	child, h := create("s-child", parent)
	if res := call(child, h, "n2"); res.Code != permission.CodeNoReviewer {
		t.Fatalf("a subagent of an auto session: %+v", res)
	}
	if m, err := w.resolver.Mode(bg, child.Session); err != nil || m != sandbox.ReadOnly {
		t.Fatalf("the subagent's mode is %s, %v; want its own read-only", m, err)
	}
	if _, err := reg.Create(w.root, agent.CreateOptions{Session: "s-orphan", Parent: agent.Ref{Session: "s-gone", Incarnation: 1}}); err == nil {
		t.Fatal("a subagent of a session not live was created")
	}
}

// SetReadOnly switches to the read-only entry only while it is a read-only
// sandbox; otherwise it writes nothing.
func TestSetReadOnlyNeedsAReadOnlySandbox(t *testing.T) {
	by := approval.By{Principal: "alice"}
	with := func(mode sandbox.Mode) permission.Config {
		c := table()
		c.Presets = append(c.Presets, permission.Preset{Name: permission.PresetReadOnly, Mode: mode, Approval: approval.PolicyAsk})
		return c
	}
	for name, c := range map[string]struct {
		cfg permission.Config
		ok  bool
	}{"read-only": {with(sandbox.ReadOnly), true}, "wider": {with(sandbox.WorkspaceWrite), false}, "missing": {table(), false}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, c.cfg)
			h := w.live(t, me.Session)
			if _, err := w.svc.Set(bg, me, permission.Auto, by); err != nil {
				t.Fatal(err)
			}
			before := h.Len()
			if err := w.svc.SetReadOnly(bg, me, by); (err == nil) != c.ok {
				t.Fatalf("SetReadOnly: %v", err)
			}
			if wrote := h.Len() != before; wrote != c.ok {
				t.Fatalf("wrote events: %t", wrote)
			}
			if m, err := w.resolver.Mode(bg, me.Session); err != nil || (m == sandbox.ReadOnly) != c.ok {
				t.Fatalf("mode %s, %v", m, err)
			}
		})
	}
}
