package authz_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/authz"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// chanAnswerer is a carrier's answerer that hands each delivered item to the test.
type chanAnswerer struct{ items chan human.Item }

func (a chanAnswerer) Deliver(_ context.Context, it human.Item) error { a.items <- it; return nil }
func (chanAnswerer) Withdraw(human.ID, human.Reason)                  {}

// DH-T-HUMAN-14, DH-ADR-HUMAN-10, mounted: human.authorization loads over the
// secret store and finds a registry provided after it; it registers no flow
// (M4-DIS-1). A flow's prompt is an authorization item addressed to the peer
// that began the attempt: another peer on the same channel cannot answer it, it
// stays in PendingAll for a reload to re-attach, the starting peer's secret
// answer is committed and observed, a decline settles the next attempt
// cancelled, and unloading the component cancels a running one.
func TestMountedServiceAsksTheStartingPeerThroughTheRegistry(t *testing.T) {
	ctx := context.Background()
	root := testkit.Tree(t)
	st := store(t)
	must(t, provide(root, secret.Key.Name(), st))
	f, err := root.Use(authz.Component, authz.Config{Owners: []string{"acct"}})
	must(t, err)
	must(t, f.Wait())
	svc, ok := authz.Key.Lookup(root)
	if !ok {
		t.Fatal("human.authorization provided no service")
	}
	if _, err := svc.Authorize(ctx, grant, authz.Peer("ui", "tab-1")); !herr.Has(err, authz.ReasonUnknown) {
		t.Fatalf("Authorize with no flow registered = %v, want %s (sign-in stays off)", err, authz.ReasonUnknown)
	}

	asked := make(chan authz.Reply, 1)
	register(t, svc, &flow{key: grant, run: func(ctx context.Context, a *authz.Attempt) error {
		r, err := a.Ask(ctx, authz.Prompt{Kind: authz.PromptSecret, Label: "API key"})
		if err != nil {
			return err
		}
		asked <- r
		return a.Commit(ctx, r.Secret)
	}})
	start := func() chan authz.Outcome {
		out := make(chan authz.Outcome, 1)
		go func() {
			o, err := svc.Authorize(ctx, grant, authz.Peer("ui", "tab-1"))
			if err != nil {
				t.Errorf("Authorize: %v", err)
			}
			out <- o
		}()
		return out
	}
	if o := <-start(); o != authz.OutcomeCancelled {
		t.Fatalf("with no registry mounted the attempt is %s, want cancelled", o)
	}

	reg := human.New()
	must(t, provide(root, human.Key.Name(), reg))
	ans := chanAnswerer{items: make(chan human.Item, 1)}
	_, err = reg.RegisterAnswerer(root, "ui", ans)
	must(t, err)

	out := start()
	it := recv(t, ans.items)
	if p, _ := it.Payload.(authz.Prompt); it.Kind != human.KindAuthorization || it.To.Peer != "tab-1" || it.To.Channel != "ui" || !it.To.Agent.IsZero() || p.Kind != authz.PromptSecret {
		t.Fatalf("delivered %+v, want an authorization item for ui peer tab-1 with the secret prompt", it)
	}
	if pend := reg.PendingAll(); len(pend) != 1 || pend[0].ID != it.ID {
		t.Fatalf("PendingAll = %+v, want the prompt for a reload to re-attach", pend)
	}
	if err := reg.Answer(ctx, human.Actor{Channel: "ui", Peer: "tab-2"}, it.ID, human.Answer{Outcome: human.OutcomeAnswered, Text: "sk-stolen"}); !errors.Is(err, human.ErrNotYours) {
		t.Fatalf("another peer's answer = %v, want interaction/not-yours", err)
	}
	must(t, reg.Answer(ctx, human.Actor{Channel: "ui", Peer: "tab-1"}, it.ID, human.Answer{Outcome: human.OutcomeAnswered, Text: token}))
	if r := <-asked; r.Secret.Reveal() != token || r.Text != "" {
		t.Fatalf("the flow got %+v, want the answer as secret text only", r)
	}
	if o := <-out; o != authz.OutcomeAuthorized {
		t.Fatalf("outcome %s, want authorized", o)
	}
	if v, _, err := st.Resolve(ctx, grant); err != nil || v.Reveal() != token {
		t.Fatalf("the store holds %v, %v; want the answered value", v.Reveal(), err)
	}

	out = start()
	it = recv(t, ans.items)
	must(t, reg.Answer(ctx, human.Actor{Channel: "ui", Peer: "tab-1"}, it.ID, human.Answer{Outcome: human.OutcomeDenied}))
	if o := <-out; o != authz.OutcomeCancelled {
		t.Fatalf("after a decline the attempt is %s, want cancelled", o)
	}

	out = start()
	recv(t, ans.items)
	f.Dispose()
	select {
	case o := <-out:
		if o != authz.OutcomeCancelled {
			t.Fatalf("after unload the attempt is %s, want cancelled", o)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("unloading human.authorization left its attempt running")
	}
	if pend := reg.PendingAll(); len(pend) != 0 {
		t.Fatalf("the cancelled attempt left %+v pending", pend)
	}
}

func provide(c *cordis.Context, name string, v any) error {
	_, err := c.Provide(name, v)
	return err
}

func recv(t *testing.T, ch chan human.Item) human.Item {
	t.Helper()
	select {
	case it := <-ch:
		return it
	case <-time.After(10 * time.Second):
		t.Fatal("no prompt was delivered")
	}
	return human.Item{}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
