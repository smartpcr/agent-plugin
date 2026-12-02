// Package prune is the model-free reduction of oversized tool output of
// DH-D-CONTEXT-6 (component C104, DH-ADR-CONTEXT-6). Prune is a pure function:
// it keeps the head and tail of a text within a character budget, cuts at line
// boundaries where one lies inside the budget and otherwise never before a
// combining mark, a variation selector or a joiner, and says in a marker how
// much it removed and where the full text is. A session pass appends one
// log-only compaction/prune event whose typed rewrite (DH-D-SESSION-7, step
// 23.6) applies Prune to the named tool results on model history; the
// original tool/result events are never changed (INV-10).
package prune

import (
	"context"
	"encoding/json"
	"fmt"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// MinBudget is the smallest budget accepted: room for the marker and some of
// the head and tail.
const MinBudget = 256

// Marker is the line put where text was removed. Budgets are characters
// (runes), the same for every route (DH-ADR-CONTEXT-6).
func Marker(removed int, locator string) string {
	where := ""
	if locator != "" {
		where = "; full output: " + locator
	}
	return fmt.Sprintf("\n[... pruned %d characters%s ...]\n", removed, where)
}

// Prune is s cut to at most budget characters, marker included, and whether it
// was cut. Text within the budget is returned unchanged, so pruning twice
// changes nothing.
func Prune(s string, budget int, locator string) (string, bool) {
	rs := []rune(s)
	n := len(rs)
	if n <= budget {
		return s, false
	}
	// The marker for removing all n characters is at least as long as the
	// final one, so the kept text never overshoots the budget.
	keep := max(budget-utf8.RuneCountInString(Marker(n, locator)), 0)
	head := cutHead(rs, keep-keep/2)
	tail := cutTail(rs, keep/2)
	return string(rs[:head]) + Marker(n-head-tail, locator) + string(rs[n-tail:]), true
}

// cutHead is the length of the kept head, at most k: through the last line
// break inside it, or else backed off so the cut does not split a combining
// sequence.
func cutHead(rs []rune, k int) int {
	for i := k - 1; i >= 0; i-- {
		if rs[i] == '\n' {
			return i + 1
		}
	}
	for k > 0 && (joins(rs[k]) || rs[k-1] == '\u200d') {
		k--
	}
	return k
}

// cutTail is the length of the kept tail, at most k: from the first line
// break inside it, or else shortened so it does not start inside a combining
// sequence.
func cutTail(rs []rune, k int) int {
	n := len(rs)
	start := n - k
	for i := start; i < n; i++ {
		if rs[i] == '\n' {
			return n - i
		}
	}
	for start < n && (joins(rs[start]) || rs[start-1] == '\u200d') {
		start++
	}
	return n - start
}

// joins reports a rune that belongs to the character before it.
func joins(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Variation_Selector) || r == '\u200d'
}

// Measure is the characters of tool output in blocks.
func Measure(blocks []vocab.Block) int {
	total := 0
	for _, b := range blocks {
		if b.ToolResult == nil {
			continue
		}
		for _, p := range b.ToolResult.Parts {
			if p.Text != nil {
				total += utf8.RuneCountInString(p.Text.Text)
			}
		}
	}
	return total
}

// PruneContent is blocks with each oversized text part of a tool result
// pruned to budget, and whether any was.
func PruneContent(blocks []vocab.Block, budget int, locator string) ([]vocab.Block, bool) {
	out := make([]vocab.Block, len(blocks))
	changed := false
	for i, b := range blocks {
		out[i] = b.Clone()
		if b.ToolResult == nil {
			continue
		}
		for j, p := range out[i].ToolResult.Parts {
			if p.Text == nil {
				continue
			}
			if s, cut := Prune(p.Text.Text, budget, locator); cut {
				out[i].ToolResult.Parts[j] = vocab.TextPart(s)
				changed = true
			}
		}
	}
	return out, changed
}

// Target is one pruned tool result: the seq of its surface event and where the
// full text is.
type Target struct {
	Seq     event.Seq `json:"seq"`
	Locator string    `json:"locator"`
}

// Pruned is the compaction/prune payload: the budget and the results it cuts.
type Pruned struct {
	Budget  int      `json:"budget"`
	Targets []Target `json:"targets"`
}

// Type is compaction/prune, a log-only event whose version-1 rewrite prunes
// each target's tool output to the budget it carries.
var Type = event.MustDefine(event.Default(), event.Spec[Pruned]{Name: "compaction/prune", Version: 1, Ignorable: true,
	Validate: func(p Pruned) error {
		if p.Budget < MinBudget || len(p.Targets) == 0 {
			return fmt.Errorf("a prune needs a budget of at least %d and a target", MinBudget)
		}
		return nil
	},
	Rewrites: map[int]event.RewriteFunc{1: rewrite}})

func rewrite(ev event.Event, h event.HistoryView, emit func(event.NodeRewrite) error) error {
	var p Pruned
	if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
		return err
	}
	for _, t := range p.Targets {
		n, ok, err := h.Find(t.Seq)
		if err != nil {
			return err
		}
		if !ok || n.Message.Role() != vocab.RoleTool {
			continue
		}
		blocks, changed := PruneContent(n.Message.Blocks(), p.Budget, t.Locator)
		if !changed {
			continue
		}
		m, err := Restore(n.Message, blocks)
		if err != nil {
			return err
		}
		if err := emit(event.NodeRewrite{Seq: n.Seq, Message: m}); err != nil {
			return err
		}
	}
	return nil
}

// Restore is m with new blocks: the same id, role and source.
func Restore(m vocab.Message, blocks []vocab.Block) (vocab.Message, error) {
	var src *vocab.Source
	if s, ok := m.Source(); ok {
		src = &s
	}
	return vocab.RestoreMessage(m.ID(), m.Role(), src, blocks...)
}

// Log is the part of a session a pass uses.
type Log interface {
	History() surface.History
	Read(ctx context.Context, from event.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
}

// Result is what a pass did: the results it pruned and the characters freed.
type Result struct {
	Pruned []event.Seq
	Freed  int
}

// Session prunes every tool result on log's model history whose output exceeds
// budget, appending one compaction/prune event that cites them. A history with
// nothing over the budget appends nothing, so a second pass is a no-op.
func Session(ctx context.Context, log Log, budget int) (Result, error) {
	if budget < MinBudget {
		return Result{}, fmt.Errorf("prune budget %d is below %d", budget, MinBudget)
	}
	h := log.History()
	var (
		res     Result
		targets []Target
	)
	for i := range h.Len() {
		n := h.At(i)
		if n.Role() != vocab.RoleTool {
			continue
		}
		m, err := n.Message()
		if err != nil {
			return Result{}, err
		}
		before := Measure(m.Blocks())
		if before <= budget {
			continue
		}
		loc, err := locator(ctx, log, n.Seq())
		if err != nil {
			return Result{}, err
		}
		after, changed := PruneContent(m.Blocks(), budget, loc)
		if !changed {
			continue
		}
		targets = append(targets, Target{Seq: n.Seq(), Locator: loc})
		res.Pruned = append(res.Pruned, n.Seq())
		res.Freed += before - Measure(after)
	}
	if len(targets) == 0 {
		return Result{}, nil
	}
	d, err := Type.Draft(Pruned{Budget: budget, Targets: targets}, res.Pruned...)
	if err != nil {
		return Result{}, err
	}
	if _, err := log.Append(ctx, d); err != nil {
		return Result{}, err
	}
	return res, nil
}

// locator is where the full output of the result at seq is: its spill file
// when area A07 spilled it, else the event itself.
func locator(ctx context.Context, log Log, seq event.Seq) (string, error) {
	evs, err := log.Read(ctx, seq, 1)
	if err != nil {
		return "", err
	}
	if len(evs) == 1 && evs[0].Seq() == seq {
		var p struct {
			Spill *event.Spill `json:"spill"`
		}
		if err := json.Unmarshal([]byte(evs[0].Raw()), &p); err != nil {
			return "", err
		}
		if p.Spill != nil && p.Spill.Path != "" {
			return "spill:" + p.Spill.Path, nil
		}
	}
	return fmt.Sprintf("session log seq %d", seq), nil
}
