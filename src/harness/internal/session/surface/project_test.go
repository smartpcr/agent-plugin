package surface_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

type elision struct {
	Target event.Seq `json:"target"`
}

// elide rewrites the node at Target to a placeholder, reading the history as
// a typed rewrite does: every node through All, the target through Find.
var elide = event.MustDefine(event.Default(), event.Spec[elision]{Name: "surface-test/elide", Version: 1,
	Rewrites: map[int]event.RewriteFunc{1: func(ev event.Event, h event.HistoryView) ([]event.NodeRewrite, error) {
		var p elision
		if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
			return nil, err
		}
		n := 0
		for v, err := range h.All() {
			if err != nil {
				return nil, err
			}
			if v.Message.ID() == "" {
				return nil, errors.New("a node reached the rewrite without its message")
			}
			n++
		}
		if n != h.Len() {
			return nil, fmt.Errorf("All gave %d nodes, Len is %d", n, h.Len())
		}
		v, ok, err := h.Find(p.Target)
		if err != nil || !ok {
			return nil, fmt.Errorf("finding %d: %v, %v", p.Target, ok, err)
		}
		m, err := vocab.RestoreMessage(v.Message.ID(), v.Message.Role(), nil, vocab.TextBlock("[elided]"))
		return []event.NodeRewrite{{Seq: v.Seq, Message: m}}, err
	}}})

// memTable is a surface.Table in a slice, ordered by Ord.
type memTable struct{ rows []surface.Row }

func (m *memTable) at(ord event.Seq) (int, bool) {
	return slices.BinarySearchFunc(m.rows, ord, func(r surface.Row, o event.Seq) int { return int(r.Ord) - int(o) })
}

func (m *memTable) Get(_ context.Context, seq event.Seq) (surface.Row, bool, error) {
	for _, r := range m.rows {
		if r.Seq == seq {
			return r, true, nil
		}
	}
	return surface.Row{}, false, nil
}

func (m *memTable) Rows(_ context.Context, from event.Seq, limit int) ([]surface.Row, error) {
	i, _ := m.at(from)
	return slices.Clone(m.rows[i:min(len(m.rows), i+limit)]), nil
}

func (m *memTable) Put(_ context.Context, r surface.Row) error {
	if i, ok := m.at(r.Ord); ok {
		m.rows[i] = r
	} else {
		m.rows = slices.Insert(m.rows, i, r)
	}
	return nil
}

func (m *memTable) Delete(_ context.Context, from, to event.Seq) error {
	i, _ := m.at(from)
	j, _ := m.at(to + 1)
	m.rows = slices.Delete(m.rows, i, j)
	return nil
}

// projectEqual checks that projecting recs gives the full fold's history:
// each node's seq, revision, type, role and message, in order.
func projectEqual(t *testing.T, recs []event.Record, full *surface.State) {
	t.Helper()
	p := surface.NewProjector(context.Background(), nil, &memTable{}, readSeqs(recs))
	for _, rec := range recs {
		if err := p.Fold(rec); err != nil {
			t.Fatalf("projecting seq %d: %v", rec.Seq, err)
		}
	}
	fh := full.History()
	if p.Len() != fh.Len() {
		t.Fatalf("projected %d nodes, the fold has %d", p.Len(), fh.Len())
	}
	i := 0
	err := p.Each(func(r surface.Row, m vocab.Message) error {
		fn := fh.At(i)
		if r.Seq != fn.Seq() || r.Rev != fn.Revision() || r.Type != fn.Type() || r.Role != fn.Role() {
			return fmt.Errorf("node %d: projected %+v, folded seq %d rev %d %s %s", i, r, fn.Seq(), fn.Revision(), fn.Type(), fn.Role())
		}
		got := must(vocab.Encode(m))
		if want := must(vocab.Encode(must(fn.Message()))); string(got) != string(want) {
			return fmt.Errorf("node %d at seq %d:\n%s\n%s", i, r.Seq, got, want)
		}
		i++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if i != fh.Len() {
		t.Fatalf("Each gave %d nodes, want %d", i, fh.Len())
	}
}

// DH-T-VIEW-19: a projector holds the history in a table, not the heap, and
// gives the fold's history: through compactions, tool updates, replacements
// across its pages and typed rewrites that read the whole history.
func TestProjectorEqualsFold(t *testing.T) {
	for seed := uint64(1); seed <= 25; seed++ {
		r := rand.New(rand.NewPCG(seed, seed))
		l := genLog(t, r, 2+r.IntN(6))
		projectEqual(t, l.recs, l.st)
	}

	l := newLog(t)
	l.add(system(t, "m-sys", "sys"))
	var seqs []event.Seq
	for i := range 700 {
		seqs = append(seqs, l.add(user(t, fmt.Sprintf("m%d", i), fmt.Sprintf("message %d", i))))
	}
	l.add(elide.Draft(elision{Target: seqs[650]}))
	l.add(userReplace(t, "sum", "summary", seqs[100], seqs[500], seqs[100:501]...))
	again := l.add(userReplace(t, "m3", "three again", seqs[3], seqs[3], seqs[3]))
	l.add(elide.Draft(elision{Target: again}))
	l.add(elide.Draft(elision{Target: seqs[699]}))
	l.add(user(t, "after", "after"))
	projectEqual(t, l.recs, l.st)
}

// A projector whose reader returns other events than the ones asked for
// refuses the rewrite rather than rewriting the wrong messages.
func TestProjectorRefusesAMovedLog(t *testing.T) {
	l := newLog(t)
	l.add(user(t, "m1", "one"))
	target := l.add(user(t, "m2", "two"))
	l.add(elide.Draft(elision{Target: target}))
	p := surface.NewProjector(context.Background(), nil, &memTable{}, func(context.Context, []event.Seq) ([]event.Record, error) {
		return l.recs[:1], nil
	})
	for _, rec := range l.recs[:2] {
		if err := p.Fold(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Fold(l.recs[2]); !errors.Is(err, surface.ErrBrokenStore) {
		t.Fatalf("a rewrite over a log that moved: %v, want ErrBrokenStore", err)
	}
}
