package prune_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/prune"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// pieces mix plain text, line breaks and combining sequences: e + acute, a
// variation selector, and a family joined by zero-width joiners.
var pieces = []string{"a", "bc", "\n", "e\u0301", "\u2764\ufe0f", "\U0001f468\u200d\U0001f469\u200d\U0001f467", "x\u20dd", " "}

func joins(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Variation_Selector) || r == '\u200d'
}

// cleanCut: the cut between before and after is at a line break, or does not
// separate a rune from the combining sequence it belongs to.
func cleanCut(before, after string) bool {
	if before == "" || after == "" || strings.HasSuffix(before, "\n") || strings.HasPrefix(after, "\n") {
		return true
	}
	last, _ := utf8.DecodeLastRuneInString(before)
	first, _ := utf8.DecodeRuneInString(after)
	return !joins(first) && last != '\u200d'
}

// DH-ADR-CONTEXT-6: pruned text never exceeds the budget, pruning twice
// changes nothing, cuts fall on line boundaries or outside a combining
// sequence, and the marker carries the count and the locator.
//
//dsh:test DH-T-CONTEXT-16
func TestPruneKeepsHeadAndTailWithinBudget(t *testing.T) {
	r := rand.New(rand.NewPCG(16, 6))
	for range 400 {
		var b strings.Builder
		for range r.IntN(3000) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		s := b.String()
		budget := prune.MinBudget + r.IntN(1500)
		loc := []string{"", "spill:abc123", "session log seq 42"}[r.IntN(3)]

		out, cut := prune.Prune(s, budget, loc)
		n := utf8.RuneCountInString(s)
		if !cut {
			if n > budget || out != s {
				t.Fatalf("%d chars within budget %d: cut=false changed=%v", n, budget, out != s)
			}
			continue
		}
		if got := utf8.RuneCountInString(out); got > budget {
			t.Fatalf("pruned to %d chars, budget %d", got, budget)
		}
		if again, cut := prune.Prune(out, budget, loc); cut || again != out {
			t.Fatal("pruning twice changed the text")
		}
		i := strings.Index(out, "\n[... pruned ")
		j := strings.Index(out[i:], " ...]\n") + i + len(" ...]\n")
		head, marker, tail := out[:i], out[i:j], out[j:]
		if !strings.HasPrefix(s, head) || !strings.HasSuffix(s, tail) {
			t.Fatal("head or tail is not the original's")
		}
		removed := n - utf8.RuneCountInString(head) - utf8.RuneCountInString(tail)
		if marker != prune.Marker(removed, loc) {
			t.Fatalf("marker %q, want count %d and locator %q", marker, removed, loc)
		}
		if !cleanCut(head, s[len(head):]) || !cleanCut(s[:len(s)-len(tail)], tail) {
			t.Fatalf("a cut splits a combining sequence: head ends %q, tail starts %q", head[max(len(head)-8, 0):], tail[:min(len(tail), 8)])
		}
	}
}

// DH-D-CONTEXT-6: a pass prunes oversized tool output on model history through
// one compaction/prune rewrite that cites the results; the original events are
// unchanged, the marker names the spill file, and a second pass appends
// nothing.
//
//dsh:test DH-T-CONTEXT-16
func TestSessionPruneCitesAndKeepsTheOriginal(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	sess := must(session.NewService(root, memstore.New(), session.Config{}).Create(bg, nil, session.CreateOptions{}))
	t.Cleanup(func() { _ = sess.Close(bg) })

	big := strings.Repeat("line of tool output\n", 500)
	small := "ok"
	call := func(id string) event.Draft {
		m := must(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock(id, "read", json.RawMessage(`{}`))))
		return must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
	}
	result := func(id, text string, spill *event.Spill) event.Draft {
		m := must(vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock(id, false, vocab.TextPart(text))))
		return must(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: m, CallID: id, Spill: spill}))
	}
	user := must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("go")))}))
	must(sess.AppendGroup(bg, []event.Draft{user,
		call("c1"), result("c1", big, &event.Spill{Path: "abc123", Bytes: int64(len(big))}),
		call("c2"), result("c2", small, nil),
		call("c3"), result("c3", big, nil)}))
	before := must(sess.Read(bg, 0, 0))

	res := must(prune.Session(bg, sess, 1000))
	if len(res.Pruned) != 2 || res.Freed <= 0 {
		t.Fatalf("pruned %v, freed %d; want the two big results", res.Pruned, res.Freed)
	}
	after := must(sess.Read(bg, 0, 0))
	if len(after) != len(before)+1 || after[len(after)-1].Type() != "compaction/prune" {
		t.Fatalf("log grew by %d; want one compaction/prune", len(after)-len(before))
	}
	for i, ev := range before {
		if after[i].Raw() != ev.Raw() || after[i].Seq() != ev.Seq() {
			t.Fatalf("stored event %d changed", ev.Seq())
		}
	}

	h := sess.History()
	texts := map[event.Seq]string{}
	for i := range h.Len() {
		if n := h.At(i); n.Role() == vocab.RoleTool {
			texts[n.Seq()] = must(n.Message()).Blocks()[0].ToolResult.Parts[0].Text.Text
		}
	}
	if s := texts[res.Pruned[0]]; utf8.RuneCountInString(s) > 1000 || !strings.Contains(s, "full output: spill:abc123") {
		t.Fatalf("spilled result pruned to %d chars, marker %v", utf8.RuneCountInString(s), strings.Contains(s, "spill:abc123"))
	}
	if s := texts[res.Pruned[1]]; !strings.Contains(s, "full output: session log seq") {
		t.Fatal("an unspilled result's marker does not cite the log")
	}
	var kept int
	for _, s := range texts {
		if s == small {
			kept++
		}
	}
	if kept != 1 {
		t.Fatal("the small result changed")
	}

	if again := must(prune.Session(bg, sess, 1000)); len(again.Pruned) != 0 || len(must(sess.Read(bg, 0, 0))) != len(after) {
		t.Fatal("a second pass pruned again")
	}
}

// DH-D-CONTEXT-6: the budget bounds a tool result as a whole. Parts that
// together exceed it are pruned to an aggregate within it, a part within its
// share is kept whole, and pruning the result twice changes nothing.
//
//dsh:test DH-T-CONTEXT-16
func TestPruneContentBoundsTheWholeResult(t *testing.T) {
	part := func(n int) vocab.Part { return vocab.TextPart(strings.Repeat("x", n)) }
	for _, tc := range []struct {
		name   string
		blocks []vocab.Block
		whole  []int // indexes, in part order, of parts kept unchanged
	}{
		{"two parts", []vocab.Block{vocab.ToolResultBlock("c1", false, part(600), part(600))}, nil},
		{"short part kept", []vocab.Block{vocab.ToolResultBlock("c1", false, part(100), part(900), part(600))}, []int{0}},
		{"across results", []vocab.Block{vocab.ToolResultBlock("c1", false, part(700)), vocab.ToolResultBlock("c2", false, part(700))}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := prune.Measure(tc.blocks)
			out, changed := prune.PruneContent(tc.blocks, 1000, "session log seq 7")
			if !changed || prune.Measure(out) > 1000 {
				t.Fatalf("%d chars pruned to %d (changed=%v); budget 1000", before, prune.Measure(out), changed)
			}
			k := 0
			for i, b := range out {
				for j, p := range b.ToolResult.Parts {
					orig := tc.blocks[i].ToolResult.Parts[j].Text.Text
					if slices.Contains(tc.whole, k) != (p.Text.Text == orig) {
						t.Fatalf("part %d kept whole = %v, want %v", k, p.Text.Text == orig, slices.Contains(tc.whole, k))
					}
					k++
				}
			}
			if again, changed := prune.PruneContent(out, 1000, "session log seq 7"); changed || prune.Measure(again) != prune.Measure(out) {
				t.Fatal("pruning the result twice changed it")
			}
		})
	}
}

// DH-ADR-CONTEXT-6: however many parts a result has, what pruning removes is
// named by one marker with the count and the locator: 1000 one-character parts
// under a budget of 256 keep a head and a tail, drop the parts between, and say
// so once.
//
//dsh:test DH-T-CONTEXT-16
func TestPruneContentMarksEveryRemoval(t *testing.T) {
	parts := make([]vocab.Part, 1000)
	for i := range parts {
		parts[i] = vocab.TextPart(string(rune('a' + i%26)))
	}
	loc := "spill:abc123"
	out, changed := prune.PruneContent([]vocab.Block{vocab.ToolResultBlock("c1", false, parts...)}, prune.MinBudget, loc)
	kept := out[0].ToolResult.Parts
	var text strings.Builder
	for _, p := range kept {
		text.WriteString(p.Text.Text)
	}
	got := text.String()
	if !changed || utf8.RuneCountInString(got) > prune.MinBudget {
		t.Fatalf("pruned to %d chars (changed=%v), budget %d", utf8.RuneCountInString(got), changed, prune.MinBudget)
	}
	if strings.Count(got, "[... pruned ") != 1 {
		t.Fatalf("want exactly one marker in %q", got)
	}
	i := strings.Index(got, "\n[... pruned ")
	j := strings.Index(got, " ...]\n") + len(" ...]\n")
	removed := 1000 - utf8.RuneCountInString(got[:i]) - utf8.RuneCountInString(got[j:])
	if got[i:j] != prune.Marker(removed, loc) {
		t.Fatalf("marker %q, want %q", got[i:j], prune.Marker(removed, loc))
	}
	if again, changed := prune.PruneContent(out, prune.MinBudget, loc); changed || len(again[0].ToolResult.Parts) != len(kept) {
		t.Fatal("pruning the result twice changed it")
	}
}

// DH-ADR-CONTEXT-6: a locator too long for the budget is shortened, and a
// budget too small for any marker gets the marker cut, so the pruned text is
// never over the budget and pruning it again changes nothing.
//
//dsh:test DH-T-CONTEXT-16
func TestPruneBoundsAnOverlongLocator(t *testing.T) {
	s := strings.Repeat("line of tool output\n", 100)
	loc := "spill:" + strings.Repeat("p", 300)
	for _, budget := range []int{prune.MinBudget, 64, 20, 0} {
		out, cut := prune.Prune(s, budget, loc)
		if n := utf8.RuneCountInString(out); !cut || n > budget {
			t.Fatalf("budget %d: pruned to %d chars (cut=%v)", budget, n, cut)
		}
		if again, cut := prune.Prune(out, budget, loc); cut || again != out {
			t.Fatalf("budget %d: pruning twice changed the text", budget)
		}
		if budget == prune.MinBudget && !strings.Contains(out, "full output: spill:ppp") {
			t.Fatalf("budget %d: marker %q lost the locator's head", budget, out)
		}
	}
}
