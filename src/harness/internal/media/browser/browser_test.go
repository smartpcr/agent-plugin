package browser_test

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var (
	ctx   = context.Background()
	one   = agent.Ref{Session: "s1", Incarnation: 1}
	two   = agent.Ref{Session: "s2", Incarnation: 1}
	sites = map[string]fake.Site{
		"https://a.example/":      {Title: "A", Refs: []string{"e1", "e2"}},
		"https://a.example/login": {Title: "Sign in", Refs: []string{"user", "pw"}, Credential: []string{"pw"}},
		"https://b.example/":      {Title: "B", Refs: []string{"e1"}},
		"https://c.example/":      {Redirect: "http://169.254.169.254/latest"},
	}
)

func seam(t *testing.T, cfg browser.Config) (*browser.Seam, *fake.Provider) {
	t.Helper()
	s, err := browser.New(browser.Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	p := &fake.Provider{Sites: sites}
	release, err := s.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return s, p
}

func call(name, args string, r agent.Ref) tools.Call {
	return tools.NewCall("c", name, []byte(args), tools.OriginModel, "", r, nil, nil)
}

func TestReasonDeclarations(t *testing.T) {
	seen := map[herr.Reason]bool{}
	for _, r := range browser.Reasons {
		if !r.Valid() || r.Domain() != "browser" || seen[r] {
			t.Errorf("reason %q is not a unique browser/<reason> code", r)
		}
		seen[r] = true
	}
	if len(seen) != 8 {
		t.Fatalf("%d reasons, want the 8 of document-browser-computer.md §6.2", len(seen))
	}
	for _, n := range browser.ToolNames {
		if !strings.HasPrefix(n, tools.BrowserToolPrefix) {
			t.Errorf("tool %s lacks the browser prefix", n)
		}
	}
}

// The slot is exclusive, even under the same name, until release has closed
// every open browser; with no provider For is browser/unavailable.
//
//dsh:test DH-T-MEDIA-9
func TestRegisterIsExclusive(t *testing.T) {
	s, err := browser.New(browser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.For(ctx, one); herr.Kind(err) != browser.ReasonUnavailable {
		t.Fatalf("For with no provider: %v", err)
	}
	if st := s.Status(); st.State != browser.StateUnavailable || st.Mode != browser.ModeLaunch {
		t.Fatalf("empty status %+v", st)
	}
	p := &fake.Provider{Sites: sites}
	release, err := s.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Register(&fake.Provider{}); err == nil {
		t.Fatal("a second provider of the same name registered while the first is held")
	}
	if _, err := s.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != browser.StateAvailable || st.Provider != "fake" || st.Open != 1 {
		t.Fatalf("status %+v", st)
	}
	release()
	release()
	if opened, closed := p.Counts(); opened != 1 || closed != 1 {
		t.Fatalf("release left browsers open: opened %d closed %d", opened, closed)
	}
	if _, err := s.Register(&fake.Provider{}); err != nil {
		t.Fatalf("register after release: %v", err)
	}
}

// Each agent instance gets its own browser; maxBrowsers refuses one more with
// browser/busy; closing a session closes its browser and a new instance of the
// session (a resume) gets a fresh one; a stale ref is refused before any input.
//
//dsh:test DH-T-MEDIA-10
func TestOneBrowserPerSession(t *testing.T) {
	s, p := seam(t, browser.Config{MaxBrowsers: 2})
	b1, err := s.For(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.For(ctx, two); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.For(ctx, one); again != b1 {
		t.Fatal("a second For of one session opened another browser")
	}
	third := agent.Ref{Session: "s3", Incarnation: 1}
	if _, err := s.For(ctx, third); herr.Kind(err) != browser.ReasonBusy {
		t.Fatalf("third browser: %v", err)
	}
	if err := b1.Click(ctx, "", browser.Target{Ref: "e1"}); herr.Kind(err) != browser.ReasonStaleReference {
		t.Fatalf("click before a snapshot: %v", err)
	}
	if _, err := b1.Navigate(ctx, "", "https://a.example/"); err != nil {
		t.Fatal(err)
	}
	if _, err := b1.Snapshot(ctx, "", browser.SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b1.Click(ctx, "", browser.Target{Ref: "e9"}); herr.Kind(err) != browser.ReasonStaleReference {
		t.Fatalf("unknown ref: %v", err)
	}
	if err := b1.Click(ctx, "", browser.Target{Ref: "e1"}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.Contains(c, "click e9") || strings.HasSuffix(c, "click") }) {
		t.Fatalf("a refused click reached the provider: %v", p.Calls())
	}
	if err := s.Close(ctx, one); err != nil {
		t.Fatal(err)
	}
	if err := b1.Click(ctx, "", browser.Target{}); herr.Kind(err) != browser.ReasonLost {
		t.Fatalf("call on a closed browser: %v", err)
	}
	resumed := agent.Ref{Session: one.Session, Incarnation: 2}
	b2, err := s.For(ctx, resumed)
	if err != nil {
		t.Fatal(err)
	}
	if pg, _ := b2.Page(ctx, ""); pg.URL != "" {
		t.Fatalf("a resumed session saw the earlier page %q", pg.URL)
	}
	if opened, closed := p.Counts(); opened != 3 || closed != 1 {
		t.Fatalf("opened %d closed %d", opened, closed)
	}
}

// The approval table of §6.2 in launch and attach mode.
//
//dsh:test DH-T-MEDIA-11
func TestPolicyTable(t *testing.T) {
	s, _ := seam(t, browser.Config{})
	b, _ := s.For(ctx, one)
	nav := func(r agent.Ref, u string) tools.Call { return call(browser.ToolNavigate, `{"url":"`+u+`"}`, r) }
	if d := s.Policy(ctx, nav(one, "https://a.example/")); d.Verdict != tools.VerdictAllow {
		t.Fatalf("launch, not signed in: %+v", d)
	}
	if _, err := b.Navigate(ctx, "", "https://a.example/login"); err != nil {
		t.Fatal(err)
	}
	ask := s.Policy(ctx, call(browser.ToolClick, `{"ref":"user"}`, one))
	if ask.Verdict != tools.VerdictAsk || ask.Subject == nil || *ask.Subject != (tools.Subject{Kind: tools.SubjectWebsite, Name: "https://a.example", Label: "browser-origin:https://a.example"}) {
		t.Fatalf("act on a signed-in origin: %+v", ask)
	}
	if d := s.Policy(ctx, nav(one, "https://a.example/next")); d.Verdict != tools.VerdictAsk {
		t.Fatalf("navigate within a signed-in origin: %+v", d)
	}
	for _, c := range []tools.Call{call(browser.ToolSnapshot, `{}`, one), nav(one, "https://b.example/"), call(browser.ToolClick, `{}`, two), call("web_fetch", `{"url":"https://a.example"}`, one)} {
		if d := s.Policy(ctx, c); d.Verdict != tools.VerdictAllow {
			t.Fatalf("%s: %+v", c.Name(), d)
		}
	}

	at, _ := seam(t, browser.Config{Mode: browser.ModeAttach, AttachEndpoint: "http://127.0.0.1:9222"})
	first := at.Policy(ctx, nav(one, "https://a.example/"))
	if first.Verdict != tools.VerdictAsk || !strings.Contains(first.Reason, "attach") || first.Subject == nil || first.Subject.Name != "https://a.example" {
		t.Fatalf("attach, first call: %+v", first)
	}
	if _, err := at.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	if d := at.Policy(ctx, call(browser.ToolTabs, `{"action":"list"}`, one)); d.Verdict != tools.VerdictAsk || d.Subject != nil {
		t.Fatalf("attach, observe with no page: %+v", d)
	}
	if d := at.Policy(ctx, nav(one, "https://b.example/")); d.Verdict != tools.VerdictAsk || strings.Contains(d.Reason, "attach to") || d.Subject.Name != "https://b.example" {
		t.Fatalf("attach, later call: %+v", d)
	}
}

// The guard refuses a URL that is not http or https, a private, loopback or
// metadata address (literal, resolved, or reached by a redirect), and typing
// into a credential field, in every mode.
//
//dsh:test DH-T-MEDIA-12
func TestGuard(t *testing.T) {
	s, err := browser.New(browser.Options{Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "intranet.example" {
			return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	p := &fake.Provider{Sites: sites}
	release, _ := s.Register(p)
	defer release()
	for _, u := range []string{"file:///etc/passwd", "javascript:alert(1)", "http://169.254.169.254/", "http://localhost:8080/", "http://[::1]/", "https://intranet.example/"} {
		if d := s.Guard(ctx, call(browser.ToolNavigate, `{"url":"`+u+`"}`, one)); d == nil || d.Code != tools.Code(browser.ReasonNavigationRefused) {
			t.Errorf("%s: %+v", u, d)
		}
	}
	if d := s.Guard(ctx, call(browser.ToolNavigate, `{"url":"https://a.example/"}`, one)); d != nil {
		t.Fatalf("public URL refused: %+v", d)
	}
	b, _ := s.For(ctx, one)
	if _, err := b.Navigate(ctx, "", "https://c.example/"); herr.Kind(err) != browser.ReasonNavigationRefused {
		t.Fatalf("redirect to metadata: %v", err)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.Contains(c, "169.254") }) {
		t.Fatalf("the refused hop reached the provider: %v", p.Calls())
	}
	b.Navigate(ctx, "", "https://a.example/login")
	b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if d := s.Guard(ctx, call(browser.ToolType, `{"ref":"pw","text":"x"}`, one)); d == nil || d.Code != tools.Code(browser.ReasonCredentialField) {
		t.Fatalf("guard, type into password: %+v", d)
	}
	if err := b.Type(ctx, "", browser.Target{Ref: "pw"}, "x", false); herr.Kind(err) != browser.ReasonCredentialField {
		t.Fatalf("type into password past the guard: %v", err)
	}
	if err := b.Type(ctx, "", browser.Target{Ref: "user"}, "me", false); err != nil {
		t.Fatal(err)
	}
	// A click focuses the password field; a printable key, or a Tab inside
	// typed text, must not reach it either.
	if err := b.Click(ctx, "", browser.Target{Ref: "pw"}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"s", "Space", "Control+V"} {
		if d := s.Guard(ctx, call(browser.ToolPressKey, `{"key":"`+k+`"}`, one)); d == nil || d.Code != tools.Code(browser.ReasonCredentialField) {
			t.Fatalf("guard, press %q on a credential page: %+v", k, d)
		}
		if err := b.PressKey(ctx, "", k); herr.Kind(err) != browser.ReasonCredentialField {
			t.Fatalf("press %q past the guard: %v", k, err)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.Contains(c, "press_key") }) {
		t.Fatalf("a refused key reached the provider: %v", p.Calls())
	}
	if d := s.Guard(ctx, call(browser.ToolPressKey, `{"key":"Enter"}`, one)); d != nil {
		t.Fatalf("guard, Enter refused: %+v", d)
	}
	if err := b.PressKey(ctx, "", "Enter"); err != nil {
		t.Fatalf("Enter refused: %v", err)
	}
	if d := s.Guard(ctx, call(browser.ToolType, `{"ref":"user","text":"me\tsecret"}`, one)); d == nil || d.Code != tools.Code(browser.ReasonCredentialField) {
		t.Fatalf("guard, Tab in text: %+v", d)
	}
	if err := b.Type(ctx, "", browser.Target{Ref: "user"}, "me\tsecret", false); herr.Kind(err) != browser.ReasonCredentialField {
		t.Fatalf("Tab in text past the guard: %v", err)
	}

	open, _ := browser.New(browser.Options{Config: browser.Config{AllowPrivateAddresses: true}})
	if err := open.CheckURL(ctx, "http://127.0.0.1:3000/"); err != nil {
		t.Fatalf("allowPrivateAddresses: %v", err)
	}
	if err := open.CheckURL(ctx, "file:///x"); err == nil {
		t.Fatal("allowPrivateAddresses let a file URL through")
	}
}

func TestConfigValidate(t *testing.T) {
	for _, c := range []browser.Config{
		{Mode: "remote"},
		{Mode: browser.ModeAttach},
		{PreGrantedOrigins: []string{"https://a.example/"}},
		{Mode: browser.ModeAttach, AttachEndpoint: "http://192.168.1.5:9222"},
		{Mode: browser.ModeAttach, AttachEndpoint: "ws://browser.example:9222/devtools"},
		{Mode: browser.ModeAttach, AttachEndpoint: "http://127.0.0.1"},
		{Mode: browser.ModeAttach, AttachEndpoint: "file:///tmp/sock"},
		{Mode: browser.ModeAttach, AttachEndpoint: "127.0.0.1:9222"},
		{Mode: browser.ModeAttach, AttachEndpoint: "http://me@127.0.0.1:9222"},
		{Downloads: "quarantine"},
		{Downloads: "allow"},
	} {
		if _, err := browser.New(browser.Options{Config: c}); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	for _, c := range []browser.Config{
		{PreGrantedOrigins: []string{"https://a.example"}},
		{Mode: browser.ModeAttach, AttachEndpoint: "ws://localhost:9222/devtools/browser/x"},
		{Mode: browser.ModeAttach, AttachEndpoint: "http://[::1]:9222"},
		{Mode: browser.ModeAttach, AttachEndpoint: "http://127.0.0.2:9222"},
		{Downloads: browser.DownloadsDeny},
	} {
		if _, err := browser.New(browser.Options{Config: c}); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if herr.Kind(browser.Unavailable("x")) != browser.ReasonUnavailable {
		t.Fatal("Unavailable has no browser/unavailable code")
	}
}
