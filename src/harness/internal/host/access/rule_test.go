package access_test

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
)

// The owner rule and the owner principal are distinct values: Owner() is a
// non-zero Rule, OwnerPrincipal() the owner with no ID, and the zero Rule declares
// nothing (TC-03a).
func TestOwnerRuleAndOwnerPrincipalAreDistinct(t *testing.T) {
	if r := access.Owner(); r.IsZero() || r.Kind() != access.RuleOwner {
		t.Errorf("Owner() = %+v; want a non-zero owner rule", r)
	}
	if p := access.OwnerPrincipal(); !p.IsOwner() || p.Kind != access.KindOwner || p.ID != "" {
		t.Errorf("OwnerPrincipal() = %+v; want the owner with an empty ID", p)
	}
	var r access.Rule
	if !r.IsZero() || r.Kind().String() != "none" {
		t.Errorf("zero Rule = %+v; want IsZero", r)
	}
}

// Every constructor gives a non-zero rule of its own kind; On keeps its From in
// order and On() with none is the global rule (TC-03a).
func TestRuleConstructors(t *testing.T) {
	pub, err := access.Public(access.ClassCallback, "auth callback")
	if err != nil {
		t.Fatalf("Public(callback, auth callback): %v", err)
	}
	for _, c := range []struct {
		rule access.Rule
		kind access.RuleKind
	}{
		{access.Owner(), access.RuleOwner},
		{access.On(), access.RuleOn},
		{access.Admitted(), access.RuleAdmitted},
		{pub, access.RulePublic},
	} {
		if c.rule.IsZero() || c.rule.Kind() != c.kind {
			t.Errorf("rule %+v; want non-zero %s", c.rule, c.kind)
		}
	}
	if pub.Class() != access.ClassCallback || pub.Reason() != "auth callback" {
		t.Errorf("public rule class %q reason %q", pub.Class(), pub.Reason())
	}
	if got := access.On().From(); len(got) != 0 {
		t.Errorf("On().From() = %+v; want none (global)", got)
	}

	if got := access.Owner(access.Workspace("wid")).From(); len(got) != 1 || got[0].Param() != "wid" {
		t.Errorf("Owner(Workspace).From() = %+v; want the bound parameter", got)
	}

	from := []access.From{access.Session("sid"), access.Workspace("wid"), access.Opaque("mid")}
	on := access.On(from...)
	from[0] = access.Opaque("changed")
	got := on.From()
	want := []struct {
		kind     access.FromKind
		param    string
		resource string
	}{
		{access.FromSession, "sid", access.ResourceSession},
		{access.FromWorkspace, "wid", access.ResourceWorkspace},
		{access.FromOpaque, "mid", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("On(...).From() = %+v; want %d entries", got, len(want))
	}
	for i, w := range want {
		if got[i].Kind() != w.kind || got[i].Param() != w.param || got[i].Resource() != w.resource {
			t.Errorf("From[%d] = %s %q -> %q; want %s %q -> %q", i, got[i].Kind(), got[i].Param(), got[i].Resource(), w.kind, w.param, w.resource)
		}
	}
}

// Public needs a class of A18 and a reason; a missing or unknown part is a
// construction error naming it, and the failed rule is the zero rule (TC-03a).
func TestPublicNeedsAClassAndAReason(t *testing.T) {
	for _, c := range []struct {
		class, reason, want string
	}{
		{"anonymous", "", "needs a reason"},
		{"", "sign-in link", "needs a class"},
		{"", "", "needs a class"},
		{"guest", "sign-in link", `class "guest"`},
	} {
		r, err := access.Public(c.class, c.reason)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Public(%q, %q) error %v; want one naming %q", c.class, c.reason, err, c.want)
		}
		if !r.IsZero() {
			t.Errorf("Public(%q, %q) = %+v; want the zero rule with the error", c.class, c.reason, r)
		}
	}
	if _, err := access.Public("", ""); err == nil || !strings.Contains(err.Error(), "needs a reason") {
		t.Errorf("Public(\"\", \"\") error %v; want both parts named", err)
	}
	for _, class := range []string{access.ClassAnonymous, access.ClassCallback} {
		if r, err := access.Public(class, "sign-in link"); err != nil || r.IsZero() {
			t.Errorf("Public(%q, sign-in link) = %+v, %v; want a public rule", class, r, err)
		}
	}
}
