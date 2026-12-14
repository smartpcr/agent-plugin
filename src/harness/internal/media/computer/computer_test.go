package computer_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/fake"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var (
	ctx = context.Background()
	one = agent.Ref{Session: "s1", Incarnation: 1}
	two = agent.Ref{Session: "s2", Incarnation: 1}
)

func provider() *fake.Provider {
	return &fake.Provider{
		Running: []computer.App{
			{ID: "1", Name: "TextEdit", Identity: "com.apple.TextEdit"},
			{ID: "2", Name: "Notes", Identity: "com.apple.Notes"},
			{ID: "3", Name: "Terminal", Identity: "com.apple.Terminal"},
			{ID: "4", Name: "dsh", Identity: "/usr/local/bin/dsh"},
			{ID: "5", Name: "Security", Identity: "com.apple.SecurityAgent"},
		},
		Listed: map[computer.AppID][]computer.Window{"1": {{ID: "w1", Title: "a.txt"}}, "2": {{ID: "w2", Title: "note"}}, "3": {{ID: "w3"}}},
		Refs:   []string{"e1"},
	}
}

func seam(t *testing.T, cfg computer.Config, p *fake.Provider) *computer.Seam {
	t.Helper()
	s, err := computer.New(computer.Options{Config: cfg, Self: []string{"/usr/local/bin/dsh"}})
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return s
}

func call(name, args string, r agent.Ref) tools.Call {
	return tools.NewCall("c", name, []byte(args), tools.OriginModel, "", r, nil, nil)
}

func TestReasonDeclarations(t *testing.T) {
	seen := map[herr.Reason]bool{}
	for _, r := range computer.Reasons {
		if !r.Valid() || r.Domain() != "computer" || seen[r] {
			t.Errorf("reason %q is not a unique computer/<reason> code", r)
		}
		seen[r] = true
	}
	if len(seen) != 6 || len(computer.ToolNames) != 8 || len(computer.Profile) != 8 {
		t.Fatalf("%d reasons, %d tools, %d profile rows; want the 6, 8 and 8 of §6.2", len(seen), len(computer.ToolNames), len(computer.Profile))
	}
}

// The slot is exclusive, even under the same name, until release; release
// closes the provider and frees the lease.
//
//dsh:test DH-T-MEDIA-9
func TestRegisterIsExclusive(t *testing.T) {
	s, _ := computer.New(computer.Options{})
	if _, err := s.For(ctx, one); herr.Kind(err) != computer.ReasonUnavailable || !strings.Contains(err.Error(), "x.computermcp") {
		t.Fatalf("For with no provider: %v", err)
	}
	if st := s.Status(); st.State != computer.StateUnavailable || st.Reason != computer.NoProvider || st.Unconfined {
		t.Fatalf("empty status %+v", st)
	}
	p := provider()
	release, err := s.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Register(provider()); err == nil {
		t.Fatal("a second provider of the same name registered while the first is held")
	}
	if _, err := s.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != computer.StateAvailable || st.Provider != "fake" || st.Targeting != computer.TargetingWindow || !st.Unconfined || st.LeaseHolder != one.String() {
		t.Fatalf("status %+v", st)
	}
	release()
	release()
	if p.Closed() != 1 || s.Status().LeaseHolder != "" {
		t.Fatalf("release closed %d times, status %+v", p.Closed(), s.Status())
	}
	if _, err := s.Register(&fake.Provider{Name: "a:b"}); err == nil {
		t.Fatal("a provider name with a colon registered")
	}
	if _, err := s.Register(provider()); err != nil {
		t.Fatalf("register after release: %v", err)
	}
}

// With no provider registered every computer tool is allowed by the policy and
// passed by the guard, so its call answers computer/unavailable.
// A Targeting none provider lists only the desktop.
//
//dsh:test DH-T-MEDIA-13
func TestTargetingNoneListsOnlyTheDesktop(t *testing.T) {
	empty, _ := computer.New(computer.Options{})
	for _, n := range computer.ToolNames {
		if d := empty.Policy(ctx, call(n, `{"app":"1","window":"w1"}`, one)); d.Verdict != tools.VerdictAllow {
			t.Errorf("%s with no provider: %+v", n, d)
		}
		if d := empty.Guard(ctx, call(n, `{"app":"1","window":"w1"}`, one)); d != nil {
			t.Errorf("%s with no provider: %+v", n, d)
		}
	}
	p := &fake.Provider{Targeting: computer.TargetingNone}
	s := seam(t, computer.Config{}, p)
	d, _ := s.For(ctx, one)
	apps, err := d.Apps(ctx)
	if err != nil || len(apps) != 1 || apps[0].ID != computer.DesktopID {
		t.Fatalf("apps %+v %v", apps, err)
	}
	if ws, err := d.Windows(ctx, computer.DesktopID); err != nil || len(ws) != 1 || ws[0].ID != computer.DesktopID {
		t.Fatalf("windows %+v %v", ws, err)
	}
	ask := s.Policy(ctx, call(computer.ToolClick, `{"app":"desktop","window":"desktop"}`, one))
	if ask.Subject == nil || ask.Subject.Name != "fake:desktop" || !strings.Contains(ask.Reason, "entire desktop") {
		t.Fatalf("desktop grant %+v", ask)
	}
	if err := d.Click(ctx, computer.WindowRef{App: computer.DesktopID, Window: computer.DesktopID}, computer.Target{X: 1, Y: 1}); err != nil || slices.Contains(p.Calls(), "apps") {
		t.Fatalf("click %v, calls %v", err, p.Calls())
	}
}

// The approval rules of §6.2 and the refused targets: list_apps is ordinary
// policy; every other call asks for app:<identity> of the app it names; a
// window listed under A cannot be used with B; refused targets and stale
// references are denied by the guard, before any prompt, and never reach the
// provider.
//
//dsh:test DH-T-MEDIA-14
func TestApplicationGrantsAndRefusedTargets(t *testing.T) {
	p := provider()
	s := seam(t, computer.Config{PreGrantedApps: []string{"com.apple.Notes"}}, p)
	if d := s.Policy(ctx, call(computer.ToolListApps, `{}`, one)); d.Verdict != tools.VerdictAllow {
		t.Fatalf("list apps: %+v", d)
	}
	if g := s.Guard(ctx, call(computer.ToolListWindows, `{"app":"1"}`, one)); g == nil || g.Code != tools.Code(computer.ReasonStaleReference) {
		t.Fatalf("an app before any listing: %+v", g)
	}
	d, _ := s.For(ctx, one)
	if _, err := d.Apps(ctx); err != nil {
		t.Fatal(err)
	}
	for _, a := range []computer.AppID{"1", "2", "3"} {
		if _, err := d.Windows(ctx, a); err != nil && a != "3" {
			t.Fatal(err)
		}
	}
	ask := s.Policy(ctx, call(computer.ToolSnapshot, `{"app":"1","window":"w1"}`, one))
	want := tools.Subject{Kind: tools.SubjectApplication, Name: "fake:com.apple.TextEdit", Label: "app:com.apple.TextEdit"}
	if ask.Verdict != tools.VerdictAsk || ask.Subject == nil || *ask.Subject != want {
		t.Fatalf("snapshot of TextEdit: %+v", ask)
	}
	if d := s.Policy(ctx, call(computer.ToolClick, `{"app":"2","window":"w2"}`, one)); d.Verdict != tools.VerdictAllow {
		t.Fatalf("a pre-granted app: %+v", d)
	}
	if d := s.Policy(ctx, call(computer.ToolClick, `{"app":"1","window":"w1"}`, two)); d.Subject != nil {
		t.Fatalf("another session's listing named a subject: %+v", d)
	}
	refusals := map[string]herr.Reason{
		`{"app":"2","window":"w1"}`: computer.ReasonStaleReference,
		`{"app":"1","window":"w9"}`: computer.ReasonStaleReference,
		`{"app":"3","window":"w3"}`: computer.ReasonTargetRefused,
		`{"app":"4","window":"x"}`:  computer.ReasonTargetRefused,
		`{"app":"5","window":"x"}`:  computer.ReasonTargetRefused,
	}
	for args, want := range refusals {
		if g := s.Guard(ctx, call(computer.ToolClick, args, one)); g == nil || g.Code != tools.Code(want) {
			t.Errorf("guard %s: %+v", args, g)
		}
	}
	if g := s.Guard(ctx, call(computer.ToolClick, `{"app":"1","window":"w1"}`, one)); g != nil {
		t.Fatalf("a listed window: %+v", g)
	}
	w1 := computer.WindowRef{App: "1", Window: "w1"}
	if err := d.Click(ctx, computer.WindowRef{App: "2", Window: "w1"}, computer.Target{}); herr.Kind(err) != computer.ReasonStaleReference {
		t.Fatalf("w1 under app 2: %v", err)
	}
	if err := d.Click(ctx, w1, computer.Target{Ref: "e1"}); herr.Kind(err) != computer.ReasonStaleReference {
		t.Fatalf("a ref before a snapshot: %v", err)
	}
	if _, err := d.Snapshot(ctx, w1, computer.SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := d.Type(ctx, w1, computer.Target{Ref: "e1"}, "hi"); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.HasPrefix(c, "click") || strings.Contains(c, "/3") }) {
		t.Fatalf("a refused call reached the provider: %v", p.Calls())
	}

	allowed := seam(t, computer.Config{AllowedSensitiveTargets: []string{"com.apple.Terminal"}}, provider())
	ad, _ := allowed.For(ctx, one)
	ad.Apps(ctx)
	if _, err := ad.Windows(ctx, "3"); err != nil {
		t.Fatalf("a listed terminal: %v", err)
	}
	if _, err := ad.Windows(ctx, "5"); herr.Kind(err) != computer.ReasonTargetRefused {
		t.Fatalf("a system prompt cannot be allowed: %v", err)
	}
}

// The desktop lease: a second session gets computer/busy naming the holder
// while the first holds it, and succeeds after the first's turn ends or it
// closes; nothing waits.
//
//dsh:test DH-T-MEDIA-15
func TestDesktopLease(t *testing.T) {
	s := seam(t, computer.Config{}, provider())
	d1, err := s.For(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	d1.Apps(ctx)
	d1.Windows(ctx, "1")
	if _, err := s.For(ctx, two); herr.Kind(err) != computer.ReasonBusy || !strings.Contains(err.Error(), one.String()) {
		t.Fatalf("second session: %v", err)
	}
	if g := s.Guard(ctx, call(computer.ToolClick, `{"app":"1","window":"w1"}`, two)); g == nil || g.Code != tools.Code(computer.ReasonBusy) {
		t.Fatalf("guard for the second session: %+v", g)
	}
	s.EndTurn(two.Session, 1)
	if s.Status().LeaseHolder != one.String() {
		t.Fatal("another session's turn end released the lease")
	}
	s.EndTurn(one.Session, 1)
	d2, err := s.For(ctx, two)
	if err != nil {
		t.Fatalf("after the first's turn end: %v", err)
	}
	if _, err := d1.Apps(ctx); herr.Kind(err) != computer.ReasonBusy {
		t.Fatalf("the first session's handle during the second's turn: %v", err)
	}
	s.Close(two.Session)
	if _, err := d1.Screenshot(ctx, computer.WindowRef{App: "1", Window: "w1"}); err != nil {
		t.Fatalf("the first session's listing after the second closed: %v", err)
	}
	if _, err := d2.Apps(ctx); herr.Kind(err) != computer.ReasonBusy {
		t.Fatalf("closed session while the first holds the lease: %v", err)
	}
}

func TestConfigValidate(t *testing.T) {
	for _, c := range []computer.Config{
		{PreGrantedApps: []string{""}},
		{PreGrantedApps: []string{computer.DesktopID}},
		{AllowedSensitiveTargets: []string{" com.apple.Terminal"}},
	} {
		if _, err := computer.New(computer.Options{Config: c}); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	if _, err := computer.New(computer.Options{Config: computer.Config{PreGrantedApps: []string{"com.apple.Notes"}, AllowedSensitiveTargets: []string{`C:\Windows\System32\cmd.exe`}}}); err != nil {
		t.Fatal(err)
	}
}
