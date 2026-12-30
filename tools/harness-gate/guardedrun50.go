package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
)

// startable is run less each ID the credential policy withholds, recorded open
// (closure.ResultCredentialPolicy), and each ID whose outside service nobody
// provided, recorded dropped (closure.DroppedEnvironment). The runner preflights a
// provided service itself (provided) unless the batch's scenarios do
// (guarded.Batch.OwnPreflights). An input's value is never printed: only its name.
func (g *guardedRun) startable(ctx context.Context, run []string, lookup func(string) (string, bool), w io.Writer) ([]string, error) {
	run = slices.DeleteFunc(slices.Clone(run), func(id string) bool {
		if !slices.Contains(g.batch.CredentialPolicy, id) {
			return false
		}
		fmt.Fprintf(w, "preflight: %s needs a vendor credential the credential policy withholds; it starts nothing (D-M5-3)\n", id)
		g.out = append(g.out, guarded.Excluded{ID: id, Row: closure.ResultCredentialPolicy})
		return true
	})
	if !g.batch.OwnPreflights {
		return g.provided(ctx, run, lookup, w)
	}
	missing := g.batch.Missing(run, lookup)
	start := slices.DeleteFunc(slices.Clone(run), func(id string) bool { return len(missing[id]) > 0 })
	for _, name := range slices.Sorted(maps.Keys(g.batch.Provided)) {
		svc := g.batch.Provided[name]
		if v, _ := lookup(svc.Input); strings.TrimSpace(v) == "" {
			fmt.Fprintf(w, "preflight: service:%s: %s is unset: nobody provided it; %s start nothing\n", name, svc.Input, strings.Join(svc.IDs, ", "))
			continue
		}
		checked := strings.Join(slices.DeleteFunc(slices.Clone(svc.IDs), func(id string) bool { return !slices.Contains(start, id) }), ", ")
		if checked == "" {
			checked = "no scenario that needs it starts, so none"
		}
		fmt.Fprintf(w, "preflight: service:%s: %s is set; %s preflight it\n", name, svc.Input, checked)
	}
	// One row per scenario: it names the first service the scenario lacks, and the
	// preflight line names them all.
	for _, id := range run {
		if lacks := missing[id]; len(lacks) > 0 {
			fmt.Fprintf(w, "preflight: %s is dropped: not provided: %s\n", id, strings.Join(lacks, ", "))
			g.out = append(g.out, guarded.Excluded{ID: id, Row: closure.DroppedEnvironment(lacks[0])})
		}
	}
	return start, nil
}

// preflightLink links the preflight lines of record from a harness:DSH-M5 stage
// record, which stands beside the runs directory its runner records are in.
func preflightLink(record string) string {
	if file, ok := strings.CutPrefix(record, closure.M5RunsDir+"/"); ok {
		record = "runs/" + file
	}
	return "[preflight record](" + record + "#preflight)"
}
