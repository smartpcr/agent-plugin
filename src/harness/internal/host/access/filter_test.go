package access_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
)

func service(t *testing.T) (access.Service, *cordis.Context) {
	t.Helper()
	root := testkit.Tree(t)
	f, err := root.Use(access.Component, cordis.None{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	svc, err := access.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	return svc, root
}

// Filter lets the owner see every resource of a registered kind and any other
// principal none; an unregistered kind is none for everyone until RegisterKind.
func TestFilterIsOwnerOnly(t *testing.T) {
	svc, _ := service(t)
	ctx := context.Background()
	share := access.Principal{Kind: "share", ID: "p1"}
	ids := []string{"a", "b", "c"}
	id := func(s string) string { return s }
	for _, kind := range []string{access.ResourceSession, access.ResourceWorkspace, access.ResourceDirectory,
		access.ResourceInteraction, access.ResourceGrant} {
		if f := svc.Filter(ctx, access.OwnerPrincipal(), kind); f.Kind() != kind || !slices.Equal(access.Keep(f, ids, id), ids) {
			t.Errorf("owner filter of %s keeps %v", kind, access.Keep(f, ids, id))
		}
		if got := access.Keep(svc.Filter(ctx, share, kind), ids, id); len(got) != 0 {
			t.Errorf("share filter of %s keeps %v", kind, got)
		}
	}
	if svc.Filter(ctx, access.OwnerPrincipal(), "note").Allows("a") {
		t.Fatal("an unregistered kind is allowed")
	}
	if err := svc.RegisterKind(access.Kind{Name: "note"}); err != nil {
		t.Fatal(err)
	}
	if !svc.Filter(ctx, access.OwnerPrincipal(), "note").Allows("a") || svc.Filter(ctx, share, "note").Allows("a") {
		t.Fatal("registered kind: owner denied or share allowed")
	}
	if (access.Filter{}).Allows("a") {
		t.Fatal("the zero Filter allows")
	}
}

// RegisterKind refuses a duplicate, a malformed name and global; RegisterPolicy
// refuses every policy, so the owner-only decision stays the only path.
func TestRegistrationSurface(t *testing.T) {
	svc, _ := service(t)
	for _, k := range []access.Kind{{Name: access.ResourceSession}, {Name: ""}, {Name: "Bad"}, {Name: access.ResourceGlobal}} {
		if err := svc.RegisterKind(k); err == nil {
			t.Errorf("RegisterKind(%q) accepted", k.Name)
		}
	}
	allow := func(context.Context, access.Principal, string, []access.Resource) access.Decision {
		return access.Decision{Allowed: true}
	}
	if err := svc.RegisterPolicy(access.Policy{Name: "share", Principal: "share", Decide: allow}); !errors.Is(err, access.ErrNoPolicies) {
		t.Fatalf("valid policy: %v, want ErrNoPolicies", err)
	}
	for _, p := range []access.Policy{{Principal: "share", Decide: allow}, {Name: "o", Principal: access.KindOwner, Decide: allow},
		{Name: "n", Principal: "share"}} {
		if err := svc.RegisterPolicy(p); err == nil || errors.Is(err, access.ErrNoPolicies) {
			t.Errorf("malformed policy %+v: %v", p, err)
		}
	}
	share := access.Principal{Kind: "share", ID: "p1"}
	if d := svc.Decide(context.Background(), share, "session.open", nil); d.Allowed || d.Reason != access.ReasonNoPolicy {
		t.Fatalf("after RegisterPolicy share decided %+v", d)
	}
}

// Invalidate raises Changed with a copy of the principal (nil for all), and a
// registered kind raises it for every principal.
func TestInvalidateRaisesChanged(t *testing.T) {
	svc, root := service(t)
	var mu sync.Mutex
	var got []access.Change
	if _, err := access.Changed.On(root, func(_ *cordis.Context, c access.Change) error {
		mu.Lock()
		got = append(got, c)
		mu.Unlock()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := access.Principal{Kind: "share", ID: "p1"}
	svc.Invalidate(&p)
	p.ID = "changed"
	svc.Invalidate(nil)
	if err := svc.RegisterKind(access.Kind{Name: "note"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0].Principal == nil || *got[0].Principal != (access.Principal{Kind: "share", ID: "p1"}) ||
		got[1].Principal != nil || got[2].Principal != nil {
		t.Fatalf("changes %+v", got)
	}
	// A service on no tree raises nothing and does not panic.
	access.NewService(nil).Invalidate(&p)
}
