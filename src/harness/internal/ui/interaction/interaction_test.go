package interaction_test

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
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
	h, err := interaction.Settled(en, "apr-1", human.Reason(human.OutcomeDenied))
	if err != nil || !strings.Contains(string(h.HTML()), `data-state="settled"`) || !strings.Contains(string(h.HTML()), "Answered: Deny") {
		t.Fatalf("settled row = %s, %v", h.HTML(), err)
	}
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
