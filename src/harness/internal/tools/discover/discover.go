// Package discover is the disclosure tool of on-demand tool disclosure
// (DH-D-TOOLS-6): tool_search searches the names and descriptions of the step's
// reachable tools the model has not been shown, returns their schemas and
// appends tool/disclosed, so from the next step on they are declared in full.
package discover

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the disclosure tool's model-facing name.
const Name = "tool_search"

// DefaultLimit and MaxLimit bound how many tools one search discloses.
const (
	DefaultLimit = 5
	MaxLimit     = 20
)

// Input is tool_search's arguments.
type Input struct {
	// Query is matched, case-insensitively, against each word of a tool's name
	// and description; an exact tool name matches that tool alone.
	Query string `json:"query"`
	// Limit is the most tools returned; 0 is DefaultLimit, at most MaxLimit.
	Limit int `json:"limit,omitempty"`
}

// Tool is the tool_search declaration. It is Full and direct-only: the model
// always sees it, and a script has nothing to disclose.
func Tool() *tools.Declaration {
	return tools.Define(tools.Spec[Input, string]{
		Name: Name,
		Description: "Search the tools available to you that are not yet listed, by name or keyword. " +
			"Returns the matching tools' schemas; from your next step on you can call them like any listed tool.",
		Reach:   tools.ReachDirect,
		Effects: []tools.Effect{tools.EffectSession},
		Overlap: func(Input) tools.Overlap { return tools.Writes(tools.DisclosedKey) },
		Run:     run,
	})
}

func run(ctx context.Context, in Input, r tools.Run) (string, error) {
	limit := in.Limit
	switch {
	case limit <= 0:
		limit = DefaultLimit
	case limit > MaxLimit:
		limit = MaxLimit
	}
	found := Search(r.Undisclosed(), in.Query, limit)
	if len(found) == 0 {
		return fmt.Sprintf("No unlisted tool matches %q.", in.Query), nil
	}
	names := make([]string, 0, len(found))
	schemas := make([]vocab.ToolSchema, 0, len(found))
	for _, d := range found {
		names = append(names, d.Name())
		schemas = append(schemas, d.Schema())
	}
	if err := r.Disclose(ctx, names); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(schemas, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Search is the tools of ds matching query, best first, at most limit: an exact
// name alone; otherwise tools ranked by how many query words their name and
// description contain, a name hit counting double, ties in ds order.
func Search(ds []*tools.Declaration, query string, limit int) []*tools.Declaration {
	q := strings.TrimSpace(query)
	for _, d := range ds {
		if d.Name() == q {
			return []*tools.Declaration{d}
		}
	}
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 || limit <= 0 {
		return nil
	}
	type hit struct {
		d     *tools.Declaration
		score int
	}
	var hits []hit
	for _, d := range ds {
		name, desc := strings.ToLower(d.Name()), strings.ToLower(d.Description())
		score := 0
		for _, w := range words {
			if strings.Contains(name, w) {
				score += 2
			} else if strings.Contains(desc, w) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, hit{d, score})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	out := make([]*tools.Declaration, 0, min(limit, len(hits)))
	for _, h := range hits[:min(limit, len(hits))] {
		out = append(out, h.d)
	}
	return out
}
