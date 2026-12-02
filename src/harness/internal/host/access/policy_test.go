package access_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
)

func role(t *testing.T, name string) access.Role {
	t.Helper()
	r, ok := access.SessionRole(name)
	if !ok {
		t.Fatalf("no role %q", name)
	}
	return r
}

func sess(id string) access.Resource { return access.Resource{Kind: access.ResourceSession, ID: id} }

// Roles grant fixed actions on their resource only; a binding on one session
// says nothing of another; a session binding covers that session's workspace;
// an expired binding denies; a panicking policy denies with policy-failed; and
// Allows equals Decide throughout.
//
//dsh:test DH-T-API-8
func TestPolicyRolesAndBindings(t *testing.T) {
	svc, _ := service(t)
	ctx := context.Background()
	grants := access.NewGrants(svc)
	if err := svc.RegisterPolicy(nil, "share", grants); err != nil {
		t.Fatal(err)
	}
	alice, bob := access.Principal{Kind: "share", ID: "alice"}, access.Principal{Kind: "share", ID: "bob"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(grants.Grant(alice, access.Binding{Role: role(t, "reader"), Resource: sess("s1")}))
	must(grants.Grant(alice, access.Binding{Role: role(t, "operator"), Resource: sess("s2")}))
	must(grants.Grant(bob, access.Binding{Role: role(t, "admin"), Resource: sess("s1"), Until: time.Now().Add(-time.Second)}))

	// The workspace Resolve derives from a session names that session; a
	// workspace the request names itself does not.
	wsOf := func(sid string) access.Resource {
		return access.Resource{Kind: access.ResourceWorkspace, ID: "w1", Session: sid}
	}
	ws := access.Resource{Kind: access.ResourceWorkspace, ID: "w1"}
	cases := []struct {
		p      access.Principal
		action string
		rs     []access.Resource
		want   string
	}{
		{alice, "session.open", []access.Resource{sess("s1"), wsOf("s1")}, access.ReasonPolicy},
		{alice, "session.prompt", []access.Resource{sess("s1"), wsOf("s1")}, access.ReasonNoAllow},
		{alice, "session.prompt", []access.Resource{sess("s2"), wsOf("s2")}, access.ReasonPolicy},
		{alice, "session.open", []access.Resource{sess("s1"), ws}, access.ReasonNoAllow},
		{alice, "session.rename", []access.Resource{sess("s2")}, access.ReasonNoAllow},
		{alice, "session.open", []access.Resource{sess("s3")}, access.ReasonNoAllow},
		{alice, "session.open", []access.Resource{ws}, access.ReasonNoAllow},
		{alice, "session.open", []access.Resource{wsOf("s1")}, access.ReasonNoAllow},
		{alice, "session.list", []access.Resource{{Kind: access.ResourceGlobal}}, access.ReasonNoAllow},
		{alice, "session.open", nil, access.ReasonNoAllow},
		{bob, "session.open", []access.Resource{sess("s1")}, access.ReasonNoAllow},
	}
	for _, c := range cases {
		d := svc.Decide(ctx, c.p, c.action, c.rs)
		if d.Reason != c.want || d.Allowed != (c.want == access.ReasonPolicy) {
			t.Errorf("%s %s on %v: %+v, want %s", c.p.ID, c.action, c.rs, d, c.want)
		}
		if len(c.rs) == 1 && svc.Allows(ctx, c.p, c.action, c.rs[0]) != d.Allowed {
			t.Errorf("%s %s on %v: Allows disagrees with Decide", c.p.ID, c.action, c.rs)
		}
	}
	if d := svc.Decide(ctx, access.OwnerPrincipal(), "session.delete", []access.Resource{sess("s9")}); !d.Allowed {
		t.Errorf("owner %+v", d)
	}

	f := svc.Filter(ctx, alice, access.ResourceSession)
	if !f.Allows("s1") || !f.Allows("s2") || f.Allows("s3") {
		t.Errorf("alice's filter: s1 %v s2 %v s3 %v", f.Allows("s1"), f.Allows("s2"), f.Allows("s3"))
	}
	if svc.Filter(ctx, bob, access.ResourceSession).Allows("s1") {
		t.Error("an expired binding passes the filter")
	}

	grants.Revoke(alice, sess("s1"))
	if svc.Allows(ctx, alice, "session.open", sess("s1")) || !svc.Allows(ctx, alice, "session.open", sess("s2")) {
		t.Error("revoking s1 did not deny s1 alone")
	}

	panics := access.PolicyFunc(func(access.Principal) []access.Binding { panic("boom") })
	must(svc.RegisterPolicy(nil, "broken", panics))
	broken := access.Principal{Kind: "broken", ID: "x"}
	if d := svc.Decide(ctx, broken, "session.open", []access.Resource{sess("s1")}); d.Allowed || d.Reason != access.ReasonPolicyFailed {
		t.Errorf("a panicking policy decided %+v", d)
	}
	if svc.Filter(ctx, broken, access.ResourceSession).Allows("s1") {
		t.Error("a panicking policy's filter allows")
	}
}

// A grant and a revocation invalidate their principal, a binding's expiry does
// so on its own, and a policy registered on a context goes when it unloads.
//
//dsh:test DH-T-API-10
func TestPolicyChangesInvalidate(t *testing.T) {
	svc, root := service(t)
	changed := make(chan access.Change, 16)
	if _, err := access.Changed.On(root, func(_ *cordis.Context, c access.Change) error {
		changed <- c
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	next := func(want *access.Principal) {
		t.Helper()
		select {
		case c := <-changed:
			if (want == nil) != (c.Principal == nil) || (want != nil && *want != *c.Principal) {
				t.Fatalf("change %+v, want %+v", c.Principal, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no change for %+v", want)
		}
	}
	grants := access.NewGrants(svc)
	owner, err := root.Apply("policy", func(ctx *cordis.Context) error { return svc.RegisterPolicy(ctx, "share", grants) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Dispose)
	if err := owner.Wait(); err != nil {
		t.Fatal(err)
	}
	next(nil)
	alice := access.Principal{Kind: "share", ID: "alice"}
	if err := grants.Grant(alice, access.Binding{Role: role(t, "reader"), Resource: sess("s1"), Until: time.Now().Add(150 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	next(&alice)
	ctx := context.Background()
	if !svc.Allows(ctx, alice, "session.open", sess("s1")) {
		t.Fatal("an unexpired binding denies")
	}
	next(&alice) // the expiry, with no request
	if svc.Allows(ctx, alice, "session.open", sess("s1")) {
		t.Fatal("an expired binding allows")
	}
	grants.Revoke(alice, sess("s1"))
	next(&alice)

	if err := grants.Grant(alice, access.Binding{Role: role(t, "reader"), Resource: sess("s1")}); err != nil {
		t.Fatal(err)
	}
	next(&alice)
	owner.Dispose()
	next(nil)
	if d := svc.Decide(ctx, alice, "session.open", []access.Resource{sess("s1")}); d.Reason != access.ReasonNoPolicy {
		t.Fatalf("after the policy's owner unloaded: %+v", d)
	}
}

// Grants refuses the owner and a binding whose role is of another kind than its
// resource, and is safe to use from many goroutines.
func TestGrantsRefusesAndIsConcurrent(t *testing.T) {
	svc, _ := service(t)
	grants := access.NewGrants(svc)
	if err := grants.Grant(access.OwnerPrincipal(), access.Binding{Role: role(t, "reader"), Resource: sess("s1")}); err == nil {
		t.Error("a grant to the owner was accepted")
	}
	ws := access.Resource{Kind: access.ResourceWorkspace, ID: "w1"}
	if err := grants.Grant(access.Principal{Kind: "share", ID: "a"}, access.Binding{Role: role(t, "reader"), Resource: ws}); err == nil {
		t.Error("a session role on a workspace was accepted")
	}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := access.Principal{Kind: "share", ID: string(rune('a' + i))}
			_ = grants.Grant(p, access.Binding{Role: role(t, "reader"), Resource: sess("s1")})
			_ = grants.Bindings(p)
			grants.Revoke(p, sess("s1"))
		}()
	}
	wg.Wait()
}
