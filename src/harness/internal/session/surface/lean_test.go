package surface_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

type leanElision struct {
	Target event.Seq `json:"target"`
}

// leanElide rewrites the node at Target to a placeholder, reading every node's
// message as a typed rewrite does.
var leanElide = event.MustDefine(event.Default(), event.Spec[leanElision]{Name: "surface-test/elide", Version: 1,
	Rewrites: map[int]event.RewriteFunc{1: func(ev event.Event, nodes []event.NodeView) ([]event.NodeRewrite, error) {
		var p leanElision
		if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
			return nil, err
		}
		for _, n := range nodes {
			if n.Message.ID() == "" {
				return nil, errors.New("a node reached the rewrite without its message")
			}
			if n.Seq == p.Target {
				m, err := vocab.RestoreMessage(n.Message.ID(), n.Message.Role(), nil, vocab.TextBlock("[elided]"))
				return []event.NodeRewrite{{Seq: n.Seq, Message: m}}, err
			}
		}
		return []event.NodeRewrite{{Seq: p.Target}}, nil
	}}})

// leanEqual checks that a lean fold of recs has the full fold's nodes, and
// that each node's message read back from its own event is the full node's.
func leanEqual(t *testing.T, recs []event.Record, full *surface.State) *surface.State {
	t.Helper()
	lean := surface.NewLeanState(context.Background(), nil, readSeqs(recs))
	for _, rec := range recs {
		if err := lean.Fold(rec, true); err != nil {
			t.Fatalf("lean fold of seq %d: %v", rec.Seq, err)
		}
	}
	if !lean.Lean() || full.Lean() {
		t.Fatal("Lean() does not tell the folds apart")
	}
	if got, want := lean.ToolHistory(), full.ToolHistory(); !reflect.DeepEqual(got, want) {
		t.Fatalf("tool history differs:\n%+v\n%+v", got, want)
	}
	if got, want := lean.Open(), full.Open(); !reflect.DeepEqual(got, want) || lean.Len() != full.Len() {
		t.Fatalf("brackets or length differ: %+v/%d, %+v/%d", got, lean.Len(), want, full.Len())
	}
	lh, fh := lean.History(), full.History()
	if lh.Len() != fh.Len() {
		t.Fatalf("lean history has %d nodes, full %d", lh.Len(), fh.Len())
	}
	for i := range lh.Len() {
		ln, fn := lh.At(i), fh.At(i)
		if ln.Seq() != fn.Seq() || ln.Revision() != fn.Revision() || ln.Type() != fn.Type() || ln.Role() != fn.Role() || ln.Rewritten() != fn.Rewritten() {
			t.Fatalf("node %d differs: %+v, %+v", i, ln, fn)
		}
		if !ln.Rewritten() && ln.Raw() != "" {
			t.Fatalf("node %d at seq %d keeps its message in the lean fold", i, ln.Seq())
		}
		got := must(vocab.Encode(must(ln.MessageFrom(recs[ln.Seq()]))))
		if want := must(vocab.Encode(must(fn.Message()))); string(got) != string(want) {
			t.Fatalf("node %d at seq %d:\n%s\n%s", i, ln.Seq(), got, want)
		}
	}
	return lean
}

// DH-T-VIEW-19: a lean fold keeps a node's structure, not its message, and
// gives the same history as the full fold once each message is read back from
// its event, through compactions, tool updates and typed rewrites.
func TestLeanFoldEqualsFullFold(t *testing.T) {
	for seed := uint64(1); seed <= 25; seed++ {
		r := rand.New(rand.NewPCG(seed, seed))
		l := genLog(t, r, 2+r.IntN(6))
		leanEqual(t, l.recs, l.st)
	}

	l := newLog(t)
	l.add(system(t, "m-sys", "sys"))
	l.add(user(t, "m1", "a very long paste"))
	target := l.add(user(t, "m2", "keep"))
	l.add(leanElide.Draft(leanElision{Target: target}))
	l.add(user(t, "m3", "after"))
	lean := leanEqual(t, l.recs, l.st)
	n := lean.History().At(2)
	if !n.Rewritten() || n.Raw() == "" {
		t.Fatalf("the rewritten node %+v does not keep its rewritten message", n)
	}

	if _, err := surface.Build(lean, "s"); err == nil {
		t.Fatal("Build of a lean state succeeded")
	}
	if _, err := surface.BuildFrom(lean, "s", l.recs[len(l.recs)-1]); err == nil {
		t.Fatal("BuildFrom of a lean state succeeded")
	}
}

// A lean fold whose reader returns other events than the ones asked for
// refuses the rewrite rather than rewriting the wrong messages.
func TestLeanFoldRefusesAMovedLog(t *testing.T) {
	l := newLog(t)
	l.add(user(t, "m1", "one"))
	target := l.add(user(t, "m2", "two"))
	l.add(leanElide.Draft(leanElision{Target: target}))
	lean := surface.NewLeanState(context.Background(), nil, func(context.Context, []event.Seq) ([]event.Record, error) {
		return l.recs[:1], nil
	})
	if err := lean.Fold(l.recs[0], true); err != nil {
		t.Fatal(err)
	}
	if err := lean.Fold(l.recs[1], true); err != nil {
		t.Fatal(err)
	}
	if err := lean.Fold(l.recs[2], false); err == nil {
		t.Fatal("a rewrite over a log that moved was folded")
	}
}
