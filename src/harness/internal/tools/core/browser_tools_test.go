package core_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
	browsertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

func navigate(url string) [2]string {
	raw, _ := json.Marshal(browsertools.NavigateIn{URL: url})
	return [2]string{browser.ToolNavigate, string(raw)}
}

// Scenario "website grant per origin" (Stage 6.1): with an attached browser,
// the browser tools through the pipeline ask for a.example and the person
// allows it for the session; a second page of a.example is approved by that
// grant with no prompt, and b.example is asked again.
//
//dsh:test DH-T-MEDIA-11
func TestWebsiteGrantPerOrigin(t *testing.T) {
	e := newEnv(t)
	grants := approval.NewGrants()
	reg := &countingRegistry{answer: func(n int) human.Answer {
		if n == 1 {
			return human.Answer{Outcome: human.OutcomeAllowedSession}
		}
		return human.Answer{Outcome: human.OutcomeAllowedOnce}
	}}
	svc := e.pipeline(t, core.Config{Approval: approval.New(approval.Config{Registry: reg, Grants: grants})})
	seam, err := browser.New(browser.Options{Config: browser.Config{Mode: browser.ModeAttach, AttachEndpoint: "http://127.0.0.1:9222"}})
	if err != nil {
		t.Fatal(err)
	}
	p := &fake.Provider{Sites: map[string]fake.Site{
		"https://a.example/": {Title: "A"}, "https://a.example/next": {Title: "A2"}, "https://b.example/": {Title: "B"},
	}}
	release, err := seam.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	set := browsertools.New(browsertools.Options{Service: func() (browser.Service, bool) { return seam, true }})
	for _, d := range set.Declarations() {
		e.register(t, e.root, d)
	}
	if _, err := svc.Decide(e.root, browser.PolicyName, seam.Policy); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Guard(e.root, browser.GuardName, seam.Guard); err != nil {
		t.Fatal(err)
	}

	calls := [][2]string{navigate("https://a.example/"), navigate("https://a.example/next"), navigate("https://b.example/")}
	h := openSession(t, memstore.New(), calls...)
	res := execute(t, svc, view(t, svc), h, calls...)

	live := grants.List(me)
	if len(live) != 1 || live[0].Subject.Kind != approval.ScopeWebsite || live[0].Subject.Origin != "https://a.example" {
		t.Fatalf("grants %+v, want one website grant of https://a.example", live)
	}
	if r := res[0]; r.IsError || r.Approval != string(approval.OutcomeAllowedOnce) || r.Grant != live[0].ID {
		t.Fatalf("first call %+v", r)
	}
	if r := res[1]; r.IsError || r.Approval != string(approval.OutcomeAllowedByGrant) {
		t.Fatalf("same origin %+v, want allowed by grant", r)
	}
	if r := res[2]; r.IsError || r.Approval != string(approval.OutcomeAllowedOnce) || r.Grant != "" {
		t.Fatalf("second origin %+v, want asked and allowed once", r)
	}
	ps := prompts(t, reg)
	if len(ps) != 2 || ps[0].Call != "c1" || ps[1].Call != "c3" {
		t.Fatalf("prompts %+v, want the first and third calls", ps)
	}
	for i, o := range []string{"https://a.example", "https://b.example"} {
		if s := ps[i].Subject; s == nil || s.Kind != approval.ScopeWebsite || s.Origin != o {
			t.Fatalf("prompt %d subject %+v, want website %s", i, s, o)
		}
	}
	if got := p.Calls(); len(got) != 3 {
		t.Fatalf("provider calls %v, want three navigations", got)
	}
}

// A browser tool with no provider answers browser/unavailable, naming what is
// missing.
func TestBrowserToolWithNoProvider(t *testing.T) {
	e := newEnv(t)
	svc := e.pipeline(t, core.Config{})
	seam, _ := browser.New(browser.Options{})
	for _, d := range browsertools.New(browsertools.Options{Service: func() (browser.Service, bool) { return seam, true }}).Declarations() {
		e.register(t, e.root, d)
	}
	call := navigate("https://a.example/")
	h := openSession(t, memstore.New(), call)
	if r := execute(t, svc, view(t, svc), h, call)[0]; !r.IsError || !strings.Contains(r.Text, string(browser.ReasonUnavailable)+": Browser use is not available") {
		t.Fatalf("result %+v, want browser/unavailable", r)
	}
}
