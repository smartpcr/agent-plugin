package session_test

import (
	"encoding/json"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

type elision struct {
	Target event.Seq `json:"target"`
}

// elideType is a log-only event whose rewrite replaces the content of the node
// at Target with a placeholder.
var elideType = event.MustDefine(event.Default(), event.Spec[elision]{Name: "ext/elide", Version: 1,
	Rewrites: map[int]event.RewriteFunc{1: func(ev event.Event, h event.HistoryView, emit func(event.NodeRewrite) error) error {
		var p elision
		if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
			return err
		}
		for n, err := range h.All() {
			if err != nil {
				return err
			}
			if n.Seq == p.Target {
				m, err := vocab.RestoreMessage(n.Message.ID(), n.Message.Role(), nil, vocab.TextBlock("[elided]"))
				if err != nil {
					return err
				}
				return emit(event.NodeRewrite{Seq: n.Seq, Message: m})
			}
		}
		return emit(event.NodeRewrite{Seq: p.Target})
	}}})

func historyOf(h surface.History) []string {
	out := make([]string, h.Len())
	for i := range out {
		n := h.At(i)
		out[i] = string(rune('0'+n.Revision())) + " " + n.Raw()
	}
	return out
}

// DH-D-SESSION-6: a typed rewrite logged as an event changes model history as
// a new node revision, and the live history, a replay of the log and a reopen
// from the closing checkpoint agree; an invalid rewrite commits nothing.
//
//dsh:test DH-T-SESSION-20
func TestRewriteEventsChangeHistoryAlikeLiveAndReplayed(t *testing.T) {
	e := newEnv(t, session.Config{})
	h := e.create(t, scope.Key{})
	must(h.AppendGroup(bg, []event.Draft{userDraft(t, "u1", "a very long paste"), userDraft(t, "u2", "keep")}))
	target := h.Len() - 2
	before := h.History()
	must(h.AppendGroup(bg, []event.Draft{must(elideType.Draft(elision{Target: target}))}))

	live := historyOf(h.History())
	if got := historyOf(before); got[len(got)-2] == live[len(live)-2] {
		t.Fatal("the rewrite did not change the node")
	}
	n := h.History().At(h.History().Len() - 2)
	if n.Seq() != target || n.Revision() != 1 || n.Role() != vocab.RoleUser {
		t.Fatalf("rewritten node = seq %d rev %d role %s", n.Seq(), n.Revision(), n.Role())
	}
	if historyOf(before)[len(live)-2] == live[len(live)-2] {
		t.Fatal("an earlier snapshot changed")
	}

	length := h.Len()
	if _, err := h.AppendGroup(bg, []event.Draft{must(elideType.Draft(elision{Target: 999}))}); err == nil || h.Len() != length {
		t.Fatalf("an invalid rewrite = %v, log length %d -> %d", err, length, h.Len())
	}
	if _, err := h.Flush(bg); err != nil {
		t.Fatal(err)
	}

	replayed := must(surface.Replay(nil, rows(t, e.st, string(h.ID()))))
	if got := historyOf(replayed.History()); !equal(got, live) {
		t.Fatalf("replay history\n%v\nlive\n%v", got, live)
	}
	id := h.ID()
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	re, _, err := e.svc.Open(bg, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = re.Close(bg) }()
	if got := historyOf(re.History()); !equal(got, live) {
		t.Fatalf("reopened history\n%v\nlive\n%v", got, live)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
