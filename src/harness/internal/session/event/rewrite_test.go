package event_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

type offload struct {
	Target event.Seq `json:"target"`
	Label  string    `json:"label"`
}

// relabel is a rewrite that sets the target node's text to prefix+label,
// keeping its id and role.
func relabel(prefix string) event.RewriteFunc {
	return func(ev event.Event, h event.HistoryView, emit func(event.NodeRewrite) error) error {
		var p offload
		if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
			return err
		}
		for n, err := range h.All() {
			if err != nil {
				return err
			}
			if n.Seq == p.Target {
				m, err := vocab.RestoreMessage(n.Message.ID(), n.Message.Role(), nil, vocab.TextBlock(prefix+p.Label))
				if err != nil {
					return err
				}
				return emit(event.NodeRewrite{Seq: n.Seq, Message: m})
			}
		}
		return nil
	}
}

func offloadRecord(t *testing.T, version int, target event.Seq) event.Record {
	t.Helper()
	return event.Record{Seq: 9, Type: "ext/offload", Version: version,
		Payload: `{"label":"img","target":` + string(must(json.Marshal(target))) + `}`}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// DH-T-SESSION-15: an event of payload version 1 uses the version 1 function,
// a result keeps every node's id and role, and a rewrite targets current nodes.
//
//dsh:test DH-T-SESSION-15
func TestRewriteBoundToPayloadVersion(t *testing.T) {
	r := event.NewRegistry()
	ty, err := event.Define(r, event.Spec[offload]{Name: "ext/offload", Version: 2,
		Upgrades: map[int]event.Upgrade{1: idUpgrade},
		Rewrites: map[int]event.RewriteFunc{1: relabel("v1:"), 2: relabel("v2:")}})
	if err != nil {
		t.Fatal(err)
	}
	if !ty.Info().Rewrites {
		t.Fatal("Info.Rewrites is false for a type that declares rewrites")
	}
	nodes := event.Nodes{
		{Seq: 1, Type: event.UserMessage.Name(), Message: msg(t, vocab.RoleUser, "hello")},
		{Seq: 3, Type: event.ToolResult.Name(), Message: must(vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.TextPart("big"))))},
	}
	for v, want := range map[int]string{1: "v1:img", 2: "v2:img"} {
		var st event.Collected
		err := r.Rewrite(offloadRecord(t, v, 1), nodes, &st)
		out := st.Out
		if err != nil {
			t.Fatalf("version %d: %v", v, err)
		}
		if len(out) != 1 || out[0].Seq != 1 || out[0].Message.ID() != nodes[0].Message.ID() || out[0].Message.Blocks()[0].Text.Text != want {
			t.Fatalf("version %d rewrote %+v, want node 1 as %q", v, out, want)
		}
	}
	var none event.Collected
	if err := r.Rewrite(event.Record{Type: "ext/other", Version: 1, Payload: `{}`}, nodes, &none); err != nil || none.Out != nil {
		t.Fatalf("an undeclared type rewrote %v, %v", none.Out, err)
	}

	// The identity rule: a target not on the surface, a changed id, a changed
	// role and a node named twice are each refused.
	user := nodes[0].Message
	bad := map[string][]event.NodeRewrite{
		"not current": {{Seq: 2, Message: user}},
		"new id":      {{Seq: 1, Message: msg(t, vocab.RoleUser, "x")}},
		"new role":    {{Seq: 1, Message: must(vocab.RestoreMessage(user.ID(), vocab.RoleAssistant, nil, vocab.TextBlock("x")))}},
		"twice":       {{Seq: 1, Message: user}, {Seq: 1, Message: user}},
		"no message":  {{Seq: 1}},
	}
	for name, rws := range bad {
		if err := event.CheckRewrites(nodes, rws); !errors.Is(err, event.ErrInvalidSurface) {
			t.Errorf("%s: CheckRewrites = %v, want session/invalid-surface", name, err)
		}
	}

	// A rewrite whose function breaks the rule as it emits, names a node twice,
	// ignores emit's error or panics is refused; Rewrite stops it at the first
	// bad output, whatever it returns.
	for name, fn := range map[string]event.RewriteFunc{
		"moved id": func(_ event.Event, _ event.HistoryView, emit func(event.NodeRewrite) error) error {
			return emit(event.NodeRewrite{Seq: 3, Message: user})
		},
		"twice": func(_ event.Event, _ event.HistoryView, emit func(event.NodeRewrite) error) error {
			if err := emit(event.NodeRewrite{Seq: 1, Message: user}); err != nil {
				return err
			}
			return emit(event.NodeRewrite{Seq: 1, Message: user})
		},
		"ignores emit": func(_ event.Event, _ event.HistoryView, emit func(event.NodeRewrite) error) error {
			_ = emit(event.NodeRewrite{Seq: 2, Message: user})
			return nil
		},
		"panics": func(event.Event, event.HistoryView, func(event.NodeRewrite) error) error { panic("boom") },
	} {
		r2 := event.NewRegistry()
		must(event.Define(r2, event.Spec[offload]{Name: "ext/offload", Version: 1, Rewrites: map[int]event.RewriteFunc{1: fn}}))
		var st event.Collected
		if err := r2.Rewrite(offloadRecord(t, 1, 3), nodes, &st); !errors.Is(err, event.ErrInvalidSurface) {
			t.Errorf("%s: Rewrite = %v, want session/invalid-surface", name, err)
		}
	}
}

// A rewrite declaration is refused for a version outside the type's range or a
// nil function.
func TestRewriteDeclarationRefused(t *testing.T) {
	for name, rws := range map[string]map[int]event.RewriteFunc{
		"version 0":     {0: relabel("")},
		"newer version": {2: relabel("")},
		"nil function":  {1: nil},
	} {
		_, err := event.Define(event.NewRegistry(), event.Spec[offload]{Name: "ext/offload", Version: 1, Rewrites: rws})
		if !errors.Is(err, event.ErrInvalidDeclaration) {
			t.Errorf("%s: Define = %v, want session/invalid-declaration", name, err)
		}
	}
}
