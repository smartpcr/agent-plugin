package menu_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

func rows(ids ...string) func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
	return func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
		var out []menu.Item
		for _, id := range ids {
			out = append(out, menu.Item{ID: id, Label: kit.Verbatim(id), Href: "/" + id})
		}
		return out, nil
	}
}

func ids(items []menu.Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

var file = menu.Target{Kind: "file", Workspace: "w", Ref: "a.go"}

// DH-T-UIKIT-15: rows come by order then id; a contribution that errs, panics
// or outlasts the deadline is left out and named, and its context ends.
func TestRegistryResolvesByOrderAndContainsFailures(t *testing.T) {
	r := menu.NewRegistry(menu.RegistryOptions{ResolveTimeout: 100 * time.Millisecond})
	cancelled := make(chan struct{})
	for _, c := range []menu.Contribution{
		{ID: "b", Kind: "file", Order: 1, Resolve: rows("b1")},
		{ID: "a", Kind: "file", Order: 1, Resolve: rows("a1", "a2")},
		{ID: "first", Kind: "file", Order: 0, Resolve: rows("f1")},
		{ID: "errs", Kind: "file", Resolve: func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
			return []menu.Item{{ID: "e1", Href: "/e1"}}, errors.New("no")
		}},
		{ID: "panics", Kind: "file", Order: 2, Resolve: func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
			panic("boom")
		}},
		{ID: "slow", Kind: "file", Order: 3, Resolve: func(ctx context.Context, _ access.Principal, _ menu.Target) ([]menu.Item, error) {
			<-ctx.Done()
			close(cancelled)
			return rows("s1")(ctx, access.Principal{}, file)
		}},
		{ID: "other", Kind: "session", Resolve: rows("o1")},
	} {
		if _, err := r.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	items, omitted := r.Resolve(context.Background(), access.OwnerPrincipal(), file)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Resolve took %v, past its deadline", time.Since(start))
	}
	want := []string{"f1", "", "a1", "a2", "", "b1"}
	if got := ids(items); !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	if want := []string{"errs", "panics", "slow"}; !slices.Equal(omitted, want) {
		t.Fatalf("omitted %v, want %v", omitted, want)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the slow contribution's context was never cancelled")
	}
	if got := r.Kinds(); !slices.Equal(got, []string{"file", "session"}) {
		t.Fatalf("kinds %v", got)
	}
}

// ui-kit.md §6.3: a failing contribution is still an omitted row each time,
// but its failure, with the error or panic value, is logged once per
// registration; added anew, it is logged again.
func TestAFailingContributionIsLoggedOncePerRegistration(t *testing.T) {
	var mu sync.Mutex
	var logged []string
	r := menu.NewRegistry(menu.RegistryOptions{ResolveTimeout: 50 * time.Millisecond, Log: func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(f, a...))
	}})
	add := func(c menu.Contribution) func() {
		remove, err := r.Add(c)
		if err != nil {
			t.Fatal(err)
		}
		return remove
	}
	removeErrs := add(menu.Contribution{ID: "errs", Kind: "file", Resolve: func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
		return nil, errors.New("disk gone")
	}})
	add(menu.Contribution{ID: "panics", Kind: "file", Resolve: func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
		panic("boom")
	}})
	add(menu.Contribution{ID: "slow", Kind: "file", Resolve: func(ctx context.Context, _ access.Principal, _ menu.Target) ([]menu.Item, error) {
		<-ctx.Done()
		return nil, nil
	}})
	for range 3 {
		if _, omitted := r.Resolve(context.Background(), access.OwnerPrincipal(), file); len(omitted) != 3 {
			t.Fatalf("omitted %v, want all three each time", omitted)
		}
	}
	mu.Lock()
	got := slices.Clone(logged)
	mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("logged %q, want one line per failing registration", got)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"errs for file omitted: disk gone", "panics panicked: boom", "slow outlasted the 50ms deadline"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the log %q lacks %q", got, want)
		}
	}

	removeErrs()
	add(menu.Contribution{ID: "errs", Kind: "file", Resolve: func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
		return nil, errors.New("disk gone again")
	}})
	r.Resolve(context.Background(), access.OwnerPrincipal(), file)
	mu.Lock()
	defer mu.Unlock()
	if len(logged) != 4 || !strings.Contains(logged[3], "disk gone again") {
		t.Fatalf("the new registration's failure was not logged: %q", logged)
	}
}

func TestRegistryRefusesADuplicateIDForAKind(t *testing.T) {
	r := menu.NewRegistry(menu.RegistryOptions{})
	if _, err := r.Add(menu.Contribution{ID: "x", Kind: "file", Resolve: rows("1")}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Add(menu.Contribution{ID: "x", Kind: "file", Resolve: rows("2")}); !errors.Is(err, menu.ErrDuplicate) {
		t.Fatalf("a second x for file: %v, want ErrDuplicate", err)
	}
	if _, err := r.Add(menu.Contribution{ID: "x", Kind: "session", Resolve: rows("3")}); err != nil {
		t.Fatalf("x for another kind: %v", err)
	}
}

func TestUnloadingTheOwnerRemovesItsContribution(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	r := menu.NewRegistry(menu.RegistryOptions{})
	f, err := root.Apply("feature", func(c *cordis.Context) error {
		return r.Register(c, menu.Contribution{ID: "open", Kind: "file", Resolve: rows("open")})
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if items, _ := r.Resolve(context.Background(), access.OwnerPrincipal(), file); !slices.Equal(ids(items), []string{"open"}) {
		t.Fatalf("loaded: %v", ids(items))
	}
	f.Dispose()
	if items, _ := r.Resolve(context.Background(), access.OwnerPrincipal(), file); len(items) != 0 || r.Has("file") {
		t.Fatalf("after unloading the owner: %v, kinds %v", ids(items), r.Kinds())
	}
}

func TestAnItemThePrincipalMayNotCallIsAbsent(t *testing.T) {
	guest := access.Principal{Kind: "guest", ID: "g"}
	r := menu.NewRegistry(menu.RegistryOptions{Allows: func(_ context.Context, p access.Principal, route string, t menu.Target) bool {
		return p.IsOwner() || route != "file.delete"
	}})
	req := func(route string) *kit.Request { return &kit.Request{Route: route, Path: "/x", Token: "t"} }
	if _, err := r.Add(menu.Contribution{ID: "f", Kind: "file", Resolve: func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
		return []menu.Item{{ID: "rename", Label: kit.Verbatim("Rename"), Do: req("file.rename")}, {ID: "delete", Label: kit.Verbatim("Delete"), Do: req("file.delete")}, {ID: "copy", Label: kit.Verbatim("Copy"), Href: "/copy"}}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	if items, _ := r.Resolve(context.Background(), guest, file); !slices.Equal(ids(items), []string{"rename", "copy"}) {
		t.Fatalf("a guest sees %v", ids(items))
	}
	if items, _ := r.Resolve(context.Background(), access.OwnerPrincipal(), file); len(items) != 3 {
		t.Fatalf("the owner sees %v", ids(items))
	}
}
