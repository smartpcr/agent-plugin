package forge_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
)

var bg = context.Background()

// host is a scripted provider: answer gives each ref's result, a missing one
// when ok is false, and hold keeps every fetch open until it is closed.
type host struct {
	family forge.Family
	hosts  []string

	mu      sync.Mutex
	answer  func(forge.Ref) (forge.Result, bool)
	hold    chan struct{}
	fetches [][]forge.Ref
	asked   int // FindByHead and Readiness calls
	times   []time.Time
	active  int
	most    int
}

func (h *host) Describe() forge.Description {
	return forge.Description{Family: h.family, Label: string(h.family), Noun: forge.PullRequest, Hosts: h.hosts}
}

func (h *host) RepositoryFromRemote(url string) (forge.Repository, bool) {
	path, ok := strings.CutPrefix(url, "https://"+h.hosts[0]+"/")
	return forge.Repository{Family: h.family, Host: h.hosts[0], Path: strings.TrimSuffix(path, ".git")}, ok
}

func (h *host) ChangeRequestFromURL(url string) (forge.Ref, bool) {
	path, num, _ := strings.Cut(url, "/pull/")
	repo, ok := h.RepositoryFromRemote(path)
	n, err := strconv.Atoi(num)
	return forge.Ref{Repository: repo, Number: n}, ok && err == nil
}

func (h *host) URL(r forge.Ref) string {
	return "https://" + r.Host + "/" + r.Path + "/pull/" + strconv.Itoa(r.Number)
}

func (h *host) FindByHead(_ context.Context, repo forge.Repository, branch string) ([]forge.Ref, error) {
	h.asked++
	return []forge.Ref{{Repository: repo, Number: len(branch)}}, nil
}

func (h *host) Readiness(context.Context, string) forge.Readiness {
	h.asked++
	return forge.Readiness{State: forge.Ready}
}

func (h *host) Fetch(ctx context.Context, refs []forge.Ref) map[forge.RefKey]forge.Result {
	h.mu.Lock()
	h.fetches, h.times = append(h.fetches, refs), append(h.times, time.Now())
	h.active++
	h.most = max(h.most, h.active)
	hold, answer := h.hold, h.answer
	h.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
		}
	}
	out := map[forge.RefKey]forge.Result{}
	for _, r := range refs {
		if res, ok := answer(r); ok {
			out[r.Key()] = res
		}
	}
	h.mu.Lock()
	h.active--
	h.mu.Unlock()
	return out
}

func (h *host) set(answer func(forge.Ref) (forge.Result, bool), hold chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answer, h.hold = answer, hold
}

func (h *host) calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.fetches)
}

// gaps are the waits between h's fetches.
func (h *host) gaps() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []time.Duration
	for i := 1; i < len(h.times); i++ {
		out = append(out, h.times[i].Sub(h.times[i-1]))
	}
	return out
}

func always(s forge.Snapshot) func(forge.Ref) (forge.Result, bool) {
	return func(forge.Ref) (forge.Result, bool) { return forge.Result{Snapshot: s}, true }
}

func failing(f forge.Failure) func(forge.Ref) (forge.Result, bool) {
	return func(forge.Ref) (forge.Result, bool) { return forge.Result{Failure: &f}, true }
}

var (
	pending = forge.Snapshot{Title: "Add x", State: forge.StateOpen, Checks: forge.ChecksPending, Mergeability: forge.MergeClean}
	passing = forge.Snapshot{Title: "Add x", State: forge.StateOpen, Checks: forge.ChecksPassing, Mergeability: forge.MergeClean}
	merged  = forge.Snapshot{Title: "Add x", State: forge.StateMerged, Checks: forge.ChecksPassing}
)

func ref(n int) forge.Ref {
	return forge.Ref{Repository: forge.Repository{Family: "github", Host: "github.com", Path: "o/r"}, Number: n}
}

type rig struct {
	t    *testing.T
	root *cordis.Context
	svc  forge.Service
}

func newRig(t *testing.T, path string) *rig {
	t.Helper()
	db, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	r := &rig{t: t, root: testkit.Tree(t)}
	if _, err := kv.DBKey.Provide(r.root, kv.DB(db)); err != nil {
		t.Fatal(err)
	}
	f, err := r.root.Use(forge.Component, forge.Config{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if r.svc, err = forge.Key.Get(r.root); err != nil {
		t.Fatal(err)
	}
	return r
}

// owner is a context of its own, and the func that unloads it.
func (r *rig) owner() (*cordis.Context, func()) {
	r.t.Helper()
	f, err := r.root.Use(cordis.Define("test.owner", func(*cordis.Context, cordis.None) error { return nil }), cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return f.Ctx(), f.Dispose
}

func (r *rig) register(h *host) (unload func()) {
	r.t.Helper()
	ctx, unload := r.owner()
	if err := r.svc.Register(ctx, h); err != nil {
		r.t.Fatal(err)
	}
	return unload
}

// watch records the updates of n; each watch has an owner of its own.
func (r *rig) watch(n int) (seen func() []forge.Update, stop func()) {
	r.t.Helper()
	var (
		mu  sync.Mutex
		got []forge.Update
	)
	ctx, stop := r.owner()
	if err := r.svc.Watch(ctx, ref(n), func(u forge.Update) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, u)
	}); err != nil {
		r.t.Fatal(err)
	}
	return func() []forge.Update {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}, stop
}

// refresh runs Refresh of n in the background; the test's end cancels and joins it.
func (r *rig) refresh(n int) <-chan error {
	r.t.Helper()
	ctx, cancel := context.WithCancel(bg)
	out, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		out <- r.svc.Refresh(ctx, ref(n))
	}()
	r.t.Cleanup(func() {
		cancel()
		<-done
	})
	return out
}

func inBubble(t *testing.T, fn func(t *testing.T, r *rig, h *host)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dsh.db")
	clock.Run(t, func(t *testing.T) {
		h := &host{family: "github", hosts: []string{"github.com"}, answer: always(passing)}
		fn(t, newRig(t, path), h)
	})
}

// Checks still running are polled each 30 s, settled ones each 120 s, a merged
// change request never again; two viewers share each read, and with none left
// nothing is read until one comes back.
//
//dsh:test DH-T-XFORGE-7
func TestPollCadenceIsSharedAndOnlyWhileWatched(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		h.set(always(pending), nil)
		r.register(h)
		clock.Advance(5 * time.Minute)
		if n := h.calls(); n != 0 {
			t.Fatalf("%d reads with nobody watching, want 0", n)
		}
		one, stopOne := r.watch(1)
		clock.Settle() // the first viewer's read, before the second joins
		two, stopTwo := r.watch(1)
		clock.Advance(30 * time.Second)
		h.set(always(passing), nil)
		clock.Advance(30 * time.Second)
		clock.Advance(120 * time.Second)
		want := []time.Duration{30 * time.Second, 30 * time.Second, 120 * time.Second}
		if got := h.gaps(); !slices.Equal(got, want) {
			t.Errorf("waits between reads %v, want %v", got, want)
		}
		if a, b := len(one()), len(two()); a != 4 || b != 3 {
			t.Errorf("viewers were told %d and %d times, want 4 and 3 of 4 reads", a, b)
		}

		stopOne()
		stopTwo()
		clock.Advance(5 * time.Minute)
		if n := h.calls(); n != 4 {
			t.Errorf("%d reads after the last viewer left, want still 4", n)
		}
		h.set(always(merged), nil)
		r.watch(1)
		clock.Advance(time.Hour)
		if n := h.calls(); n != 5 {
			t.Errorf("%d reads, want one more on the new viewer and none once merged", n)
		}
		if u, ok := r.svc.Latest(ref(1)); !ok || u.Snapshot == nil || u.Snapshot.State != forge.StateMerged {
			t.Errorf("Latest = %+v, %v", u, ok)
		}
	})
}

// A failure doubles the wait up to ten minutes and keeps the last snapshot; a
// ref missing from the answer fails alone.
func TestFailuresBackOffAndKeepTheLastSnapshot(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		r.register(h)
		r.watch(1)
		clock.Settle()
		h.set(func(forge.Ref) (forge.Result, bool) { return forge.Result{}, false }, nil)
		clock.Advance(40 * time.Minute)
		s := time.Second
		want := []time.Duration{120 * s, 30 * s, 60 * s, 120 * s, 240 * s, 480 * s, 600 * s, 600 * s}
		if got := h.gaps(); !slices.Equal(got, want) {
			t.Errorf("waits %v, want %v", got, want)
		}
		u, _ := r.svc.Latest(ref(1))
		if u.Snapshot == nil || u.Snapshot.Checks != forge.ChecksPassing || u.Failure == nil || u.Failure.Reason != forge.ReasonUnavailable {
			t.Errorf("Latest = %+v, want the last snapshot beside the failure", u)
		}
	})
}

// A rate limit is waited out to its reset for every change request of the host,
// by polls and by Refresh.
func TestRateLimitHoldsTheHostUntilItsReset(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		r.register(h)
		r.watch(1)
		clock.Settle()
		h.set(failing(forge.Failure{Reason: forge.ReasonRateLimited, Message: "limited", RetryAt: time.Now().Add(17 * time.Minute)}), nil)
		if err := r.svc.Refresh(bg, ref(2)); !herr.Has(err, forge.ReasonRateLimited) {
			t.Fatalf("Refresh = %v, want %s", err, forge.ReasonRateLimited)
		}
		r.watch(3)
		h.set(always(passing), nil)
		clock.Advance(16 * time.Minute)
		if err := r.svc.Refresh(bg, ref(1)); !herr.Has(err, forge.ReasonRateLimited) {
			t.Errorf("Refresh before the reset = %v", err)
		}
		if n := h.calls(); n != 2 {
			t.Errorf("%d reads before the reset, want 2", n)
		}
		clock.Advance(time.Minute)
		if n := h.calls(); n != 3 || len(h.fetches[2]) != 2 {
			t.Errorf("%d reads at the reset, the last of %v; want one of both watched refs", n, h.fetches[n-1])
		}
	})
}

// Refreshes that wait together share one read, a family never has two reads in
// flight, and a caller that gives up stops waiting.
func TestRefreshesShareOneReadInFlight(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		hold := make(chan struct{})
		h.set(always(passing), hold)
		r.register(h)
		r.watch(1)
		clock.Settle()
		waiting := []<-chan error{r.refresh(1), r.refresh(1), r.refresh(1)}
		ctx, cancel := context.WithCancel(bg)
		cancel()
		if err := r.svc.Refresh(ctx, ref(1)); err == nil {
			t.Error("a cancelled Refresh succeeded")
		}
		clock.Settle()
		close(hold)
		for _, errs := range waiting {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		if n := h.calls(); n != 2 || h.most != 1 {
			t.Errorf("%d reads, at most %d at once; want the poll and one shared refresh, one at a time", n, h.most)
		}

		h.set(failing(forge.Failure{Reason: forge.ReasonNotFound}), make(chan struct{}))
		short, stop := context.WithTimeout(bg, time.Second)
		defer stop()
		if err := r.svc.Refresh(short, ref(1)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a Refresh given up during its read = %v", err)
		}
		if u, _ := r.svc.Latest(ref(1)); u.Failure != nil {
			t.Errorf("a read given up published %+v", u.Failure)
		}
	})
}

// A Refresh joins one already reading the same change request, but not one
// given up, which answered nothing.
func TestRefreshJoinsTheRefreshUnderWay(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		hold := make(chan struct{})
		h.set(always(passing), hold)
		r.register(h)
		first := r.refresh(1)
		clock.Settle() // the first Refresh is reading
		second := r.refresh(1)
		clock.Settle()
		close(hold)
		if err := errors.Join(<-first, <-second); err != nil {
			t.Error(err)
		}
		if n := h.calls(); n != 1 {
			t.Errorf("%d reads, want one for both", n)
		}

		h.set(always(pending), make(chan struct{}))
		short, stop := context.WithTimeout(bg, time.Second)
		defer stop()
		third := make(chan error, 1)
		context.AfterFunc(short, func() { h.set(always(pending), nil) })
		go func() { third <- r.svc.Refresh(short, ref(1)) }()
		t.Cleanup(stop)
		clock.Settle()
		fourth := r.refresh(1)
		clock.Advance(time.Second)
		if err := <-third; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the Refresh given up = %v", err)
		}
		if err := <-fourth; err != nil || h.calls() != 3 {
			t.Errorf("the Refresh behind it = %v after %d reads, want its own", err, h.calls())
		}
	})
}

// A host the provider did not list is refused before the provider is asked
// anything, though its family is served.
func TestAnUnlistedHostNeverReachesTheProvider(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		r.register(h)
		r.register(&host{family: "gitlab", hosts: []string{"gitlab.com"}, answer: always(passing)})
		for _, name := range []string{"unlisted.example", "gitlab.com", ""} {
			other := ref(1)
			other.Host = name
			if err := r.svc.Refresh(bg, other); !herr.Has(err, forge.ReasonUnavailable) || !strings.Contains(err.Error(), strconv.Quote(name)) {
				t.Errorf("Refresh on %q = %v", name, err)
			}
			if _, err := r.svc.FindByHead(bg, other.Repository, "fix"); !herr.Has(err, forge.ReasonUnavailable) {
				t.Errorf("FindByHead on %q = %v", name, err)
			}
			if s := r.svc.Readiness(bg, other.Repository); s.State != forge.Unavailable {
				t.Errorf("Readiness of %q = %+v", name, s)
			}
			if u, ok := r.svc.URL(other); ok {
				t.Errorf("URL on %q = %q", name, u)
			}
			if err := r.svc.Watch(r.root, other, func(forge.Update) {}); err != nil {
				t.Fatal(err)
			}
			clock.Advance(time.Hour)
			if u, _ := r.svc.Latest(other); u.Failure == nil || u.Failure.Reason != forge.ReasonUnavailable {
				t.Errorf("Latest on %q = %+v", name, u)
			}
		}
		if h.calls() != 0 || h.asked != 0 {
			t.Errorf("the provider was asked %d reads and %d questions, want none", h.calls(), h.asked)
		}
	})
}

// A provider that never answers is cut off at the fetch timeout, and one that
// unloads during a read settles its viewers as unavailable; its return resumes
// the polls.
func TestSlowAndUnloadedProvidersSettleAsUnavailable(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		none := func(forge.Ref) (forge.Result, bool) { return forge.Result{}, false }
		h.set(none, make(chan struct{}))
		unload := r.register(h)
		seen, _ := r.watch(1)
		clock.Advance(29 * time.Second)
		if n := len(seen()); n != 0 {
			t.Fatalf("%d updates before the timeout", n)
		}
		clock.Advance(time.Second)
		if u := seen(); len(u) != 1 || u[0].Failure == nil || u[0].Failure.Reason != forge.ReasonUnavailable {
			t.Fatalf("after the timeout: %+v", u)
		}
		clock.Advance(35 * time.Second) // the next read is in flight
		var changed []forge.Family
		if _, err := forge.ProvidersChanged.On(r.root, func(_ *cordis.Context, f forge.Family) error {
			changed = append(changed, f)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		waiting := r.refresh(1)
		clock.Settle()
		unload()
		clock.Settle()
		if err := <-waiting; !herr.Has(err, forge.ReasonUnavailable) {
			t.Errorf("a Refresh waiting at the unload = %v", err)
		}
		if u := seen(); len(u) != 2 || !strings.Contains(u[1].Failure.Message, "no provider") {
			t.Fatalf("after the unload: %+v", u)
		}
		if err := r.svc.Refresh(bg, ref(1)); !herr.Has(err, forge.ReasonUnavailable) {
			t.Errorf("Refresh with no provider = %v", err)
		}
		clock.Advance(time.Hour)
		if n := h.calls(); n != 2 {
			t.Errorf("%d reads, want none after the unload", n)
		}
		h.set(always(passing), nil)
		r.register(h)
		clock.Settle()
		if u := seen(); len(u) != 3 || u[2].Failure != nil || u[2].Snapshot == nil {
			t.Errorf("after the provider came back: %+v", u)
		}
		if !slices.Equal(changed, []forge.Family{"github", "github"}) {
			t.Errorf("providers-changed notified %v", changed)
		}
	})
}

// After a restart Latest serves the stored snapshot with the time it was read.
func TestStoredSnapshotSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	threads := 2
	want := passing
	want.UnresolvedThreads, want.LinkedIssues = &threads, []string{"#4"}
	var at time.Time
	clock.Run(t, func(t *testing.T) {
		r := newRig(t, path)
		r.register(&host{family: "github", hosts: []string{"github.com"}, answer: always(want)})
		if _, ok := r.svc.Latest(ref(1)); ok {
			t.Fatal("Latest knows a change request never read")
		}
		if err := r.svc.Refresh(bg, ref(1)); err != nil {
			t.Fatal(err)
		}
		u, _ := r.svc.Latest(ref(1))
		at = u.FetchedAt
		u.Snapshot.LinkedIssues[0] = "changed by the caller"
	})
	clock.Run(t, func(t *testing.T) {
		clock.Advance(time.Hour)
		u, ok := newRig(t, path).svc.Latest(ref(1))
		if !ok || u.Failure != nil || !u.FetchedAt.Equal(at) || u.Snapshot.LinkedIssues[0] != "#4" || *u.Snapshot.UnresolvedThreads != 2 {
			t.Errorf("Latest after a restart = %+v, %v; want the snapshot read at %s", u, ok, at)
		}
	})
}

func TestRegisterRefusesATakenFamilyOrHost(t *testing.T) {
	inBubble(t, func(t *testing.T, r *rig, h *host) {
		unload := r.register(h)
		for _, c := range []struct {
			h    *host
			want herr.Reason
		}{
			{&host{family: "github", hosts: []string{"other.example"}}, forge.ReasonProviderConflict},
			{&host{family: "gitlab", hosts: []string{"gitlab.com", "GitHub.com"}}, forge.ReasonProviderConflict},
			{&host{family: "", hosts: []string{"gitlab.com"}}, forge.ReasonProviderInvalid},
			{&host{family: "gitlab"}, forge.ReasonProviderInvalid},
		} {
			if err := r.svc.Register(r.root, c.h); !herr.Has(err, c.want) {
				t.Errorf("Register(%s %v) = %v, want %s", c.h.family, c.h.hosts, err, c.want)
			}
		}

		got, ok := r.svc.Resolve("https://github.com/o/r/pull/7")
		if !ok || got != ref(7) {
			t.Errorf("Resolve = %+v, %v", got, ok)
		}
		if u, ok := r.svc.URL(got); !ok || u != "https://github.com/o/r/pull/7" {
			t.Errorf("URL = %q, %v", u, ok)
		}
		repo, ok := r.svc.Repository("https://github.com/o/r.git")
		if refs, err := r.svc.FindByHead(bg, repo, "fix"); !ok || err != nil || !slices.Equal(refs, []forge.Ref{ref(3)}) {
			t.Errorf("FindByHead(%+v) = %v, %v", repo, refs, err)
		}
		if _, ok := r.svc.Resolve("https://unlisted.example/o/r/pull/7"); ok {
			t.Error("an unlisted host resolved")
		}

		unload()
		if s := r.svc.Readiness(bg, repo); s.State != forge.Unavailable {
			t.Errorf("Readiness with no provider = %+v", s)
		}
		r.register(&host{family: "gitlab", hosts: []string{"github.com"}})
	})
}

func TestReasonsAndConfigAreChecked(t *testing.T) {
	for _, r := range []herr.Reason{forge.ReasonUnavailable, forge.ReasonUnauthenticated, forge.ReasonRateLimited, forge.ReasonNotFound,
		forge.ReasonOutputTooLarge, forge.ReasonProviderInvalid, forge.ReasonProviderConflict} {
		if !r.Valid() {
			t.Errorf("reason %q is not valid", r)
		}
	}
	root := testkit.Tree(t)
	db, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	if _, err := kv.DBKey.Provide(root, kv.DB(db)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []forge.Config{{IdleInterval: -time.Second}, {ActiveInterval: time.Hour}} {
		f, err := root.Use(forge.Component, c)
		if err == nil {
			err = f.Wait()
		}
		if err == nil {
			t.Errorf("config %+v accepted", c)
		} else if f != nil {
			f.Dispose()
		}
	}
}
