package interaction_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
)

var en = ui.Req{Lang: "en", Dir: "ltr", FormToken: "form-p1"}

func writeUnder(path string) human.Item {
	return human.Item{ID: "apr-1", Kind: human.KindApproval, Session: "s1", Payload: approval.Prompt{Tool: "write",
		Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: path}}}
}

// Option set and default (TC-13a): a pending write under /w/a offers "Allow
// once" (the default), "Allow for this session" scoped to /w/a, and "Deny", and
// the drawn form focuses "Allow once" and passes the accessibility lint.
func TestOptionSetAndDefault(t *testing.T) {
	it := interaction.Build(writeUnder("/w/a"))
	if it.ID != "apr-1" || it.Session != "s1" || it.Kind != human.KindApproval || it.Subject == nil || it.Subject.Path != "/w/a" {
		t.Fatalf("item = %+v", it)
	}
	want := []human.Outcome{human.OutcomeAllowedOnce, human.OutcomeAllowedSession, human.OutcomeDenied}
	if len(it.Options) != len(want) {
		t.Fatalf("options = %+v, want %v", it.Options, want)
	}
	for i, o := range it.Options {
		if o.Outcome != want[i] {
			t.Errorf("option %d = %s, want %s", i, o.Outcome, want[i])
		}
		if (o.Scope != nil) != (o.Outcome == human.OutcomeAllowedSession) || o.Scope != nil && o.Scope.Path != "/w/a" {
			t.Errorf("option %s scope = %+v", o.Outcome, o.Scope)
		}
	}
	if it.Default != human.OutcomeAllowedOnce {
		t.Fatalf("default = %s", it.Default)
	}
	h, err := interaction.Pending(en, it)
	if err != nil {
		t.Fatal(err)
	}
	s := string(h.HTML())
	for _, frag := range []string{
		`action="/interactions/apr-1"`, `name="_token" value="form-p1"`,
		`value="allowed-once" autofocus data-default="true">Allow once<`,
		`value="allowed-session">Allow for this session: /w/a<`, `value="denied">Deny<`,
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("form lacks %q:\n%s", frag, s)
		}
	}
	if strings.Count(s, "autofocus") != 1 {
		t.Errorf("more than one focused option:\n%s", s)
	}
	if err := kit.Lint(s); err != nil {
		t.Errorf("lint: %v\n%s", err, s)
	}
	// With no subject there is nothing to grant: no session option.
	bare := interaction.Build(human.Item{ID: "apr-2", Kind: human.KindApproval, Payload: &approval.Prompt{Tool: "bash"}})
	if len(bare.Options) != 2 || bare.Options[0].Outcome != human.OutcomeAllowedOnce || bare.Options[1].Outcome != human.OutcomeDenied {
		t.Fatalf("options with no subject = %+v", bare.Options)
	}
}

// The answerer keeps a delivered item until it is withdrawn, then reports it
// settled with its reason; each change wakes Changed.
func TestAnswererSettles(t *testing.T) {
	a := interaction.NewAnswerer()
	ch := a.Changed()
	if err := a.Deliver(t.Context(), writeUnder("/w/a")); err != nil {
		t.Fatal(err)
	}
	<-ch
	if _, settled, _, ok := a.Lookup("apr-1"); !ok || settled {
		t.Fatalf("delivered item: ok %v settled %v", ok, settled)
	}
	ch = a.Changed()
	a.Withdraw("apr-1", human.Reason(human.OutcomeDenied))
	<-ch
	if _, settled, why, ok := a.Lookup("apr-1"); !ok || !settled || why != human.Reason(human.OutcomeDenied) {
		t.Fatalf("withdrawn item: ok %v settled %v why %s", ok, settled, why)
	}
	h, err := interaction.Settled(en, "apr-1", human.Reason(human.OutcomeDenied), false)
	if err != nil || !strings.Contains(string(h.HTML()), `data-state="settled"`) || !strings.Contains(string(h.HTML()), "Answered: Deny") {
		t.Fatalf("settled row = %s, %v", h.HTML(), err)
	}
}

// "Allow for this session" is offered only when the approval service could
// grant the subject (approval.Grantable): never for a consent, a process id or
// an application missing its provider or app.
func TestSessionOptionOnlyWhenGrantable(t *testing.T) {
	app := func(provider, name string, pid int) *approval.Subject {
		return &approval.Subject{Kind: approval.ScopeApplication, Provider: provider, App: name, PID: pid}
	}
	for name, c := range map[string]struct {
		kind approval.Kind
		s    *approval.Subject
		want bool
	}{
		"application":          {approval.KindApproval, app("macos", "com.example.App", 0), true},
		"directory":            {"", &approval.Subject{Kind: approval.ScopeDirectory, Path: "/w/a"}, true},
		"process id":           {approval.KindApproval, app("macos", "com.example.App", 42), false},
		"no app":               {approval.KindApproval, app("macos", "", 0), false},
		"no provider":          {approval.KindApproval, app("", "com.example.App", 0), false},
		"directory, no path":   {approval.KindApproval, &approval.Subject{Kind: approval.ScopeDirectory}, false},
		"unknown kind":         {approval.KindApproval, &approval.Subject{Kind: "origin", Path: "/w/a"}, false},
		"consent with subject": {approval.KindConsent, &approval.Subject{Kind: approval.ScopeDirectory, Path: "/w/a"}, false},
	} {
		it := interaction.Build(human.Item{ID: "apr-1", Kind: human.KindApproval, Payload: approval.Prompt{Kind: c.kind, Tool: "t", Subject: c.s}})
		got := slices.ContainsFunc(it.Options, func(o interaction.Option) bool { return o.Outcome == human.OutcomeAllowedSession })
		if got != c.want || approval.Grantable(c.kind, c.s) != c.want {
			t.Errorf("%s: session option %v, want %v", name, got, c.want)
		}
	}
}

// Two approvals of the same tool are told apart by their context: the agent,
// the root it asks through, the call and its parent, the origin, the reason,
// the sandbox mode, the scope and the display, each escaped.
func TestApprovalContext(t *testing.T) {
	draw := func(it human.Item) string {
		b := interaction.Build(it)
		b.Root = "root"
		h, err := interaction.Pending(en, b)
		if err != nil {
			t.Fatal(err)
		}
		if err := kit.Lint(string(h.HTML())); err != nil {
			t.Errorf("lint: %v\n%s", err, h.HTML())
		}
		return string(h.HTML())
	}
	a := draw(human.Item{ID: "apr-1", Kind: human.KindApproval, Session: "child", To: human.Audience{Agent: agent.Ref{Session: "child", Incarnation: 2}},
		Payload: approval.Prompt{Tool: "write", Call: "c1", Parent: "p0", Origin: "model", Reason: "writes <outside>", Display: `{"path":"/w/a/x"}`, Mode: "workspace-write",
			Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: "/w/a"}}})
	b := draw(human.Item{ID: "apr-2", Kind: human.KindApproval, Session: "root", To: human.Audience{Agent: agent.Ref{Session: "root", Incarnation: 1}},
		Payload: approval.Prompt{Tool: "write", Call: "c2", Origin: "user", Reason: "overwrites", Display: `{"path":"/w/b/y"}`}})
	for _, frag := range []string{`data-fact="agent">child#2<`, `data-fact="via">root<`, `data-fact="call">c1 ← p0<`, `data-fact="origin">model<`,
		`data-fact="reason">writes &lt;outside&gt;<`, `data-fact="mode">workspace-write<`, `data-fact="scope">/w/a<`, `/w/a/x`, `>Reason<`, `>Sandbox mode<`} {
		if !strings.Contains(a, frag) {
			t.Errorf("first approval lacks %q:\n%s", frag, a)
		}
	}
	for _, frag := range []string{`data-fact="call">c2<`, `data-fact="origin">user<`, `data-fact="reason">overwrites<`, `/w/b/y`} {
		if !strings.Contains(b, frag) {
			t.Errorf("second approval lacks %q:\n%s", frag, b)
		}
	}
	for _, frag := range []string{`data-fact="via"`, `data-fact="mode"`, `data-fact="scope"`, `<outside>`} {
		if strings.Contains(b, frag) || frag == `<outside>` && strings.Contains(a, frag) {
			t.Errorf("unexpected %q", frag)
		}
	}
}

// pendingOnly is a human registry whose pending items are set by the test.
type pendingOnly struct {
	human.Registry
	mu    sync.Mutex
	items []human.Item
	// read, when set, runs once after PendingAll took its snapshot.
	read func()
}

func (p *pendingOnly) set(items ...human.Item) { p.mu.Lock(); p.items = items; p.mu.Unlock() }
func (p *pendingOnly) PendingAll() []human.Item {
	p.mu.Lock()
	out, read := slices.Clone(p.items), p.read
	p.read = nil
	p.mu.Unlock()
	if read != nil {
		read()
	}
	return out
}

// fakeSub is an always-on stream subscription that keeps each region's
// latest render, as the stream does, until flush writes them.
type fakeSub struct {
	ctx     context.Context
	mu      sync.Mutex
	pending map[string]func() (ui.SafeHTML, error)
	calls   map[string]int
}

func (s *fakeSub) Context() context.Context     { return s.ctx }
func (s *fakeSub) Principal() access.Principal  { return access.OwnerPrincipal() }
func (s *fakeSub) Env() ui.Req                  { return en }
func (s *fakeSub) Key() string                  { return "" }
func (s *fakeSub) Session() session.ID          { return "" }
func (s *fakeSub) Delivered() (event.Seq, bool) { return 0, false }
func (s *fakeSub) Notify(stream.Event)          {}
func (s *fakeSub) Replace(region string, render func() (ui.SafeHTML, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[region] = render
	s.calls[region]++
}

func (s *fakeSub) count(region string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[region]
}

func (s *fakeSub) waitCalls(t *testing.T, region string, n int) {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(5 * time.Second); ; <-tick.C {
		s.mu.Lock()
		got := s.calls[region]
		s.mu.Unlock()
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s replaced %d times, want %d", region, got, n)
		}
	}
}

func (s *fakeSub) flush(t *testing.T) map[string]string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for region, render := range s.pending {
		h, err := render()
		if err != nil {
			t.Fatal(err)
		}
		out[region] = string(h.HTML())
	}
	clear(s.pending)
	return out
}

// Each item is drawn pending once, however often the answerer changes, and an
// item settled before its pending form was written (the stream keeps only a
// region's latest value) is appended settled rather than replacing an element
// the tab never had. The baseline is one whole replacement of the region.
func TestPendingDrawnOnce(t *testing.T) {
	reg, a := &pendingOnly{}, interaction.NewAnswerer()
	item := func(id human.ID) human.Item {
		it := writeUnder("/w/a")
		it.ID = id
		return it
	}
	for _, id := range []human.ID{"a", "b"} {
		_ = a.Deliver(t.Context(), item(id))
	}
	reg.set(item("a"), item("b"))
	sub := &fakeSub{ctx: t.Context(), pending: map[string]func() (ui.SafeHTML, error){}, calls: map[string]int{}}
	if err := interaction.Source(reg, a, nil).Open(sub); err != nil {
		t.Fatal(err)
	}
	if out := sub.flush(t); strings.Count(out["#interactions"], `data-state="pending"`) != 2 || len(out) != 1 {
		t.Fatalf("first draw = %v, want the region with a and b pending", out)
	}
	a.Withdraw("a", human.Reason(human.OutcomeDenied))
	reg.set(item("b"))
	sub.waitCalls(t, "#ia-a", 1)
	// The registry holds an item pending before its answerer is given it
	// (human registry.Ask), so the change Deliver signals finds it there.
	reg.set(item("b"), item("c"))
	_ = a.Deliver(t.Context(), item("c"))
	sub.waitCalls(t, "#ia-c", 1)
	a.Withdraw("c", human.Reason(human.OutcomeAllowedOnce))
	reg.set(item("b"))
	sub.waitCalls(t, "#ia-c", 2)
	out := sub.flush(t)
	if _, again := out["#ia-b"]; again {
		t.Errorf("b was drawn again: %s", out["#ia-b"])
	}
	if s := out["#ia-a"]; !strings.Contains(s, `data-state="settled"`) || !strings.Contains(s, `hx-swap-oob="true"`) || strings.Contains(s, "beforeend") {
		t.Errorf("a's settled row is no replacement: %s", s)
	}
	if s := out["#ia-c"]; !strings.Contains(s, `data-state="settled"`) || !strings.Contains(s, `hx-swap-oob="beforeend:#interactions"`) || strings.Contains(s, `hx-swap-oob="true"`) {
		t.Errorf("c, settled before its form was written, is not appended settled: %s", s)
	}

	// A reconnect attaches again: its baseline replaces the region whole, with
	// a and c settled and b pending, each once, and no row of its own.
	again := &fakeSub{ctx: t.Context(), pending: map[string]func() (ui.SafeHTML, error){}, calls: map[string]int{}}
	if err := interaction.Source(reg, a, nil).Open(again); err != nil {
		t.Fatal(err)
	}
	out = again.flush(t)
	s := out["#interactions"]
	if len(out) != 1 || !strings.Contains(s, `<div id="interactions" hx-swap-oob="true"`) || strings.Count(s, "hx-swap-oob") != 1 {
		t.Fatalf("reconnect baseline = %v, want one whole replacement of #interactions", out)
	}
	for id, state := range map[string]string{"a": "settled", "b": "pending", "c": "settled"} {
		if n := strings.Count(s, `data-iid="`+id+`"`); n != 1 || !strings.Contains(s, `data-iid="`+id+`" data-state="`+state+`"`) {
			t.Errorf("%s drawn %d times, want once %s:\n%s", id, n, state, s)
		}
	}
	if err := kit.Lint(s); err != nil {
		t.Errorf("lint: %v\n%s", err, s)
	}
}

// An item that settles while a baseline is being built still reaches the tab
// settled, without another reconnect: settled between the registry's pending
// read and its lookup, it is listed settled in the baseline; dropped from the
// registry's pending before the answerer settles it, it is in neither read and
// is appended settled at the change its settlement signals.
func TestSettledDuringBaseline(t *testing.T) {
	item := func(id human.ID) human.Item {
		it := writeUnder("/w/a")
		it.ID = id
		return it
	}
	newSub := func() *fakeSub {
		return &fakeSub{ctx: t.Context(), pending: map[string]func() (ui.SafeHTML, error){}, calls: map[string]int{}}
	}

	t.Run("between the pending read and the lookup", func(t *testing.T) {
		reg, a := &pendingOnly{}, interaction.NewAnswerer()
		for _, id := range []human.ID{"a", "b"} {
			_ = a.Deliver(t.Context(), item(id))
		}
		reg.set(item("a"), item("b"))
		reg.read = func() { a.Withdraw("a", human.Reason(human.OutcomeDenied)) }
		sub := newSub()
		if err := interaction.Source(reg, a, nil).Open(sub); err != nil {
			t.Fatal(err)
		}
		s := sub.flush(t)["#interactions"]
		if strings.Count(s, `data-iid="a"`) != 1 || !strings.Contains(s, `data-iid="a" data-state="settled" data-outcome="denied"`) ||
			!strings.Contains(s, `data-iid="b" data-state="pending"`) {
			t.Fatalf("baseline = %s, want a settled and b pending", s)
		}
	})

	t.Run("before the answerer settles it", func(t *testing.T) {
		reg, a := &pendingOnly{}, interaction.NewAnswerer()
		for _, id := range []human.ID{"a", "b"} {
			_ = a.Deliver(t.Context(), item(id))
		}
		reg.set(item("b"))
		sub := newSub()
		if err := interaction.Source(reg, a, nil).Open(sub); err != nil {
			t.Fatal(err)
		}
		if s := sub.flush(t)["#interactions"]; strings.Contains(s, `data-iid="a"`) {
			t.Fatalf("baseline = %s, want a, in neither read, absent", s)
		}
		a.Withdraw("a", human.Reason(human.OutcomeAllowedOnce))
		sub.waitCalls(t, "#ia-a", 1)
		s := sub.flush(t)["#ia-a"]
		if !strings.Contains(s, `hx-swap-oob="beforeend:#interactions"`) || !strings.Contains(s, `data-iid="a" data-state="settled"`) {
			t.Fatalf("a's settlement = %s, want its settled row appended", s)
		}
		a.Withdraw("b", human.Reason(human.OutcomeDenied))
		reg.set()
		sub.waitCalls(t, "#ia-b", 1)
		if s := sub.flush(t); strings.Contains(s["#ia-b"], "beforeend") || sub.count("#ia-a") != 1 {
			t.Fatalf("after b settled: %v (a drawn %d times), want b replaced and a not drawn again", s, sub.count("#ia-a"))
		}
	})
}

// The grant strip lists each live grant with its revoke (grant.revoke) and
// passes the lint; with no grant it says so.
func TestGrantStrip(t *testing.T) {
	h, err := interaction.Strip(en, "s1", []approval.Grant{{ID: "grt-1", Subject: approval.Subject{Kind: approval.ScopeDirectory, Path: "/w/a"}}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(h.HTML())
	for _, frag := range []string{`hx-delete="/sessions/s1/grants/grt-1"`, `/w/a`, `X-DSH-Token`, `form-p1`, `>Revoke<`} {
		if !strings.Contains(s, frag) {
			t.Errorf("strip lacks %q:\n%s", frag, s)
		}
	}
	if err := kit.Lint(s); err != nil {
		t.Errorf("lint: %v\n%s", err, s)
	}
	h, err = interaction.Strip(en, "s1", nil)
	if err != nil || !strings.Contains(string(h.HTML()), "Nothing is allowed for this session.") {
		t.Fatalf("empty strip = %s, %v", h.HTML(), err)
	}
}
