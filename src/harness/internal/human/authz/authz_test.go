package authz_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/authz"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var (
	grant  = secret.MustParse("secret://acct/grant")
	orphan = secret.MustParse("secret://acct/old")
	other  = secret.MustParse("secret://other/key")
)

const token = "tok-authz-dummy-value"

func store(t *testing.T) *secret.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secrets")
	return secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
}

// flow is a scripted Flow: run decides what Authorize does.
type flow struct {
	key     secret.Ref
	run     func(ctx context.Context, a *authz.Attempt) error
	mu      sync.Mutex
	revoked []string
	fails   int
}

func (f *flow) Record() secret.Ref { return f.key }

func (f *flow) Authorize(ctx context.Context, a *authz.Attempt) error { return f.run(ctx, a) }

func (f *flow) Revoke(_ context.Context, v secret.Value) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, v.Reveal())
	if f.fails != 0 {
		f.fails--
		return errors.New("issuer unavailable")
	}
	return nil
}

func commit(ctx context.Context, a *authz.Attempt) error {
	return a.Commit(ctx, secret.NewValue(token))
}

type asker struct {
	reply authz.Reply
	err   error
	peers []string
}

func (k *asker) Ask(_ context.Context, peer string, _ authz.Prompt) (authz.Reply, error) {
	k.peers = append(k.peers, peer)
	return k.reply, k.err
}

func register(t *testing.T, svc *authz.Service, f authz.Flow) {
	t.Helper()
	if _, err := svc.Register(f); err != nil {
		t.Fatal(err)
	}
}

// DH-T-HUMAN-14: one attempt per key; authorized only after the commit is
// observed; Settled is sent after the key is released.
//
//dsh:test DH-T-HUMAN-14
func TestOneAttemptPerKeyAndCommitObserved(t *testing.T) {
	ctx := context.Background()
	st := store(t)
	var settled []authz.Settled
	var svc *authz.Service
	svc = authz.New(authz.Options{Store: st, OnSettled: func(s authz.Settled) {
		if len(svc.Pending()) != 0 {
			t.Errorf("Settled %v sent while the key is still held", s)
		}
		settled = append(settled, s)
	}})
	started, release := make(chan struct{}), make(chan struct{})
	register(t, svc, &flow{key: grant, run: func(ctx context.Context, a *authz.Attempt) error {
		close(started)
		<-release
		return commit(ctx, a)
	}})
	if _, err := svc.Register(&flow{key: grant}); !herr.Has(err, authz.ReasonDuplicate) {
		t.Fatalf("second flow on one record: %v", err)
	}

	type result struct {
		out authz.Outcome
		err error
	}
	done := make(chan result)
	go func() {
		out, err := svc.Authorize(ctx, grant, "peer-1")
		done <- result{out, err}
	}()
	<-started
	if got := svc.Pending(); !slices.Equal(got, []secret.Ref{grant}) {
		t.Fatalf("Pending = %v", got)
	}
	if out, err := svc.Authorize(ctx, grant, "peer-2"); out != authz.OutcomeFailed || !herr.Has(err, authz.ReasonBusy) {
		t.Fatalf("second attempt = %s, %v; want authz/busy", out, err)
	}
	close(release)
	r := <-done
	if r.out != authz.OutcomeAuthorized || r.err != nil {
		t.Fatalf("Authorize = %s, %v", r.out, r.err)
	}
	if v, _, err := st.Resolve(ctx, grant); err != nil || v.Reveal() != token {
		t.Fatalf("record not committed: %v", err)
	}
	if len(settled) != 1 || settled[0] != (authz.Settled{Key: grant, Outcome: authz.OutcomeAuthorized}) {
		t.Fatalf("settled = %v", settled)
	}
	if _, err := svc.Authorize(ctx, other, "peer-1"); !herr.Has(err, authz.ReasonUnknown) {
		t.Fatalf("unknown key: %v", err)
	}
}

// A flow that returns without committing, even over an existing record, is
// authz/not-committed; a flow error fails with that error.
func TestFlowWithoutCommitIsNotCommitted(t *testing.T) {
	ctx := context.Background()
	st := store(t)
	svc := authz.New(authz.Options{Store: st})
	f := &flow{key: grant, run: func(context.Context, *authz.Attempt) error { return nil }}
	register(t, svc, f)
	if out, err := svc.Authorize(ctx, grant, "p"); out != authz.OutcomeFailed || !herr.Has(err, authz.ReasonNotCommitted) {
		t.Fatalf("no record: %s, %v", out, err)
	}
	if _, err := st.Set(ctx, grant, secret.NewValue("earlier"), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if out, err := svc.Authorize(ctx, grant, "p"); out != authz.OutcomeFailed || !herr.Has(err, authz.ReasonNotCommitted) {
		t.Fatalf("stale record: %s, %v", out, err)
	}
	boom := errors.New("vendor refused")
	f.run = func(context.Context, *authz.Attempt) error { return boom }
	if out, err := svc.Authorize(ctx, grant, "p"); out != authz.OutcomeFailed || !errors.Is(err, boom) {
		t.Fatalf("flow error: %s, %v", out, err)
	}
}

// A decline, nobody to answer and a cancel each settle "cancelled" with nothing
// written; prompts go to the peer that began the attempt.
func TestDeclineNoAnswererAndCancelSettleCancelled(t *testing.T) {
	ctx := context.Background()
	ask := func(ctx context.Context, a *authz.Attempt) error {
		r, err := a.Ask(ctx, authz.Prompt{Kind: authz.PromptSecret, Label: "token"})
		if err != nil {
			return err
		}
		return a.Commit(ctx, r.Secret)
	}
	for _, c := range []struct {
		name  string
		asker authz.Asker
	}{
		{"decline", &asker{err: authz.ErrDeclined}},
		{"no answerer", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := store(t)
			var settled []authz.Settled
			svc := authz.New(authz.Options{Store: st, Asker: c.asker, OnSettled: func(s authz.Settled) { settled = append(settled, s) }})
			register(t, svc, &flow{key: grant, run: ask})
			if out, err := svc.Authorize(ctx, grant, "peer-9"); out != authz.OutcomeCancelled || err != nil {
				t.Fatalf("Authorize = %s, %v", out, err)
			}
			if a, ok := c.asker.(*asker); ok && !slices.Equal(a.peers, []string{"peer-9"}) {
				t.Fatalf("asked %v", a.peers)
			}
			if info, _ := st.Describe(ctx, grant); info.Configured {
				t.Fatal("a cancelled attempt wrote its record")
			}
			if len(settled) != 1 || settled[0].Outcome != authz.OutcomeCancelled {
				t.Fatalf("settled = %v", settled)
			}
		})
	}

	t.Run("cancel", func(t *testing.T) {
		st := store(t)
		svc := authz.New(authz.Options{Store: st})
		started := make(chan struct{})
		register(t, svc, &flow{key: grant, run: func(ctx context.Context, a *authz.Attempt) error {
			close(started)
			<-ctx.Done()
			return commit(ctx, a)
		}})
		done := make(chan authz.Outcome)
		go func() {
			out, _ := svc.Authorize(ctx, grant, "p")
			done <- out
		}()
		<-started
		if !svc.Cancel(grant) {
			t.Fatal("Cancel found no attempt")
		}
		if out := <-done; out != authz.OutcomeCancelled {
			t.Fatalf("outcome %s", out)
		}
		if svc.Cancel(grant) || len(svc.Pending()) != 0 {
			t.Fatal("the attempt outlived its settlement")
		}
		if info, _ := st.Describe(ctx, grant); info.Configured {
			t.Fatal("a cancelled attempt wrote its record")
		}
	})

	// A late callback commits with its own, live context after the cancel: the
	// commit is refused, nothing is written and the settlement stays cancelled.
	t.Run("late commit after cancel", func(t *testing.T) {
		st := store(t)
		var settled []authz.Outcome
		svc := authz.New(authz.Options{Store: st, OnSettled: func(s authz.Settled) { settled = append(settled, s.Outcome) }})
		started := make(chan struct{})
		var late error
		register(t, svc, &flow{key: grant, run: func(ctx context.Context, a *authz.Attempt) error {
			close(started)
			<-ctx.Done()
			late = a.Commit(context.Background(), secret.NewValue(token))
			return nil
		}})
		done := make(chan authz.Outcome)
		go func() {
			out, _ := svc.Authorize(ctx, grant, "p")
			done <- out
		}()
		<-started
		svc.Cancel(grant)
		if out := <-done; out != authz.OutcomeCancelled {
			t.Fatalf("outcome %s, want cancelled", out)
		}
		if !herr.Has(late, authz.ReasonEnded) {
			t.Fatalf("late commit = %v, want %s", late, authz.ReasonEnded)
		}
		if info, _ := st.Describe(ctx, grant); info.Configured {
			t.Fatal("a late commit wrote the record of a cancelled attempt")
		}
		if !slices.Equal(settled, []authz.Outcome{authz.OutcomeCancelled}) {
			t.Fatalf("settlements %v, want one cancelled", settled)
		}
	})

	// Authorize's own context ends (the request that began the sign-in went
	// away): a callback committing with a live context afterwards writes nothing
	// and the attempt settles cancelled, not authorized.
	t.Run("late commit after the caller's context ends", func(t *testing.T) {
		st := store(t)
		svc := authz.New(authz.Options{Store: st})
		started := make(chan struct{})
		var late error
		register(t, svc, &flow{key: grant, run: func(ctx context.Context, a *authz.Attempt) error {
			close(started)
			<-ctx.Done()
			late = a.Commit(context.Background(), secret.NewValue(token))
			return nil
		}})
		parent, stop := context.WithCancel(ctx)
		done := make(chan authz.Outcome)
		go func() {
			out, _ := svc.Authorize(parent, grant, "p")
			done <- out
		}()
		<-started
		stop()
		if out := <-done; out != authz.OutcomeCancelled {
			t.Fatalf("outcome %s, want cancelled", out)
		}
		if !herr.Has(late, authz.ReasonEnded) {
			t.Fatalf("late commit = %v, want %s", late, authz.ReasonEnded)
		}
		if info, _ := st.Describe(ctx, grant); info.Configured {
			t.Fatal("a late commit wrote the record after the caller's context ended")
		}
	})

	// An attempt kept by its flow past settlement cannot commit either.
	t.Run("commit after settlement", func(t *testing.T) {
		st := store(t)
		svc := authz.New(authz.Options{Store: st})
		var kept *authz.Attempt
		register(t, svc, &flow{key: grant, run: func(_ context.Context, a *authz.Attempt) error {
			kept = a
			return authz.ErrDeclined
		}})
		if out, err := svc.Authorize(ctx, grant, "p"); out != authz.OutcomeCancelled || err != nil {
			t.Fatalf("Authorize = %s, %v", out, err)
		}
		if err := kept.Commit(ctx, secret.NewValue(token)); !herr.Has(err, authz.ReasonEnded) {
			t.Fatalf("commit after settlement = %v, want %s", err, authz.ReasonEnded)
		}
		if info, _ := st.Describe(ctx, grant); info.Configured {
			t.Fatal("a settled attempt wrote its record")
		}
	})
}

// DH-T-HUMAN-14: sign-out deletes the record, signals its leases, then retries
// Revoke within its bound; a revocation that never succeeds leaves the local
// removal standing and says so.
func TestSignOutDeletesSignalsLeasesAndRetriesRevoke(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		fails  int
		reason herr.Reason
		calls  int
		waits  []time.Duration
	}{
		{"revoked on the third try", 2, "", 3, []time.Duration{time.Second, 2 * time.Second}},
		{"never revoked", 99, authz.ReasonRevokeFailed, 3, []time.Duration{time.Second, 2 * time.Second}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := store(t)
			var waits []time.Duration
			svc := authz.New(authz.Options{Store: st, Backoff: time.Second, Sleep: func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)
				return nil
			}})
			f := &flow{key: grant, run: commit, fails: c.fails}
			register(t, svc, f)
			if out, err := svc.Authorize(ctx, grant, "p"); out != authz.OutcomeAuthorized {
				t.Fatalf("Authorize = %s, %v", out, err)
			}
			lease, err := st.Acquire(ctx, grant)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			err = svc.SignOut(ctx, grant)
			if c.reason == "" && err != nil || c.reason != "" && !herr.Has(err, c.reason) {
				t.Fatalf("SignOut = %v; want reason %q", err, c.reason)
			}
			select {
			case <-lease.Revoked():
			default:
				t.Fatal("the lease was not signalled")
			}
			if info, _ := st.Describe(ctx, grant); info.Configured {
				t.Fatal("the record outlived sign-out")
			}
			if len(f.revoked) != c.calls || f.revoked[0] != token {
				t.Fatalf("Revoke calls = %d", len(f.revoked))
			}
			if !slices.Equal(waits, c.waits) {
				t.Fatalf("waits = %v; want %v", waits, c.waits)
			}
		})
	}

	st := store(t)
	svc := authz.New(authz.Options{Store: st})
	if err := svc.SignOut(ctx, grant); !herr.Has(err, authz.ReasonNotSignedIn) {
		t.Fatalf("sign-out with no record: %v", err)
	}
}

// A cancelled sign-out stops retrying at once.
func TestSignOutRetryStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	st := store(t)
	svc := authz.New(authz.Options{Store: st, Backoff: time.Hour})
	f := &flow{key: grant, run: commit, fails: 99}
	register(t, svc, f)
	if out, _ := svc.Authorize(ctx, grant, "p"); out != authz.OutcomeAuthorized {
		t.Fatal(out)
	}
	time.AfterFunc(10*time.Millisecond, cancel)
	if err := svc.SignOut(ctx, grant); !herr.Has(err, authz.ReasonRevokeFailed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("SignOut = %v", err)
	}
	if len(f.revoked) != 1 {
		t.Fatalf("Revoke calls = %d", len(f.revoked))
	}
}

// DH-T-HUMAN-14: an orphan record is listed as such.
func TestRecordsListsOrphans(t *testing.T) {
	ctx := context.Background()
	st := store(t)
	for _, r := range []secret.Ref{grant, orphan, other} {
		if _, err := st.Set(ctx, r, secret.NewValue(token), secret.AnyRevision); err != nil {
			t.Fatal(err)
		}
	}
	svc := authz.New(authz.Options{Store: st, Owners: []string{"acct"}})
	unregister, err := svc.Register(&flow{key: grant})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Records(ctx)
	want := []authz.Record{{Key: grant, Claimed: true}, {Key: orphan}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("Records = %v, %v; want %v", got, err, want)
	}
	unregister()
	if got, _ := svc.Records(ctx); len(got) != 2 || got[0].Claimed {
		t.Fatalf("after unregister: %v", got)
	}
}
