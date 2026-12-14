package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// Gate is one step of the fixed gate list (QG-1). Run writes what it did to w and
// returns an error when the gate fails. There is no "skipped" outcome: a gate that
// cannot run fails (QG-4).
type Gate struct {
	Name  string // printed on failure, e.g. "gofmt"
	Title string // what the gate checks
	Run   func(ctx context.Context, w io.Writer) error
}

// Result is the outcome of one gate that ran.
type Result struct {
	Name    string
	Err     error
	Elapsed time.Duration
}

// Passed reports whether the gate passed.
func (r Result) Passed() bool { return r.Err == nil }

// Run executes gates in order and stops at the first failure: no later gate is
// started. It prints every gate as it starts and ends, and on failure a final line
// naming the failed gate. It returns the results of the gates that ran.
func Run(ctx context.Context, w io.Writer, gates []Gate) []Result {
	return runGates(ctx, w, gates, false)
}

// RunKeepGoing executes every gate in order whatever the earlier ones found
// (harness-gate --keep-going), so one run shows the result of each gate: a lane
// whose test gate failed still proves or fails every gate after it, instead of
// leaving them unrun. A cancelled context starts no further gate. When a gate
// failed, the run ends with a line listing every failed gate and then Run's own
// final line, naming the first failed gate, so a reader of that line classifies
// the run as it classifies a run that stopped there.
func RunKeepGoing(ctx context.Context, w io.Writer, gates []Gate) []Result {
	return runGates(ctx, w, gates, true)
}

func runGates(ctx context.Context, w io.Writer, gates []Gate, keepGoing bool) []Result {
	var results []Result
	var failed []string
	for i, g := range gates {
		fmt.Fprintf(w, "harness-gate: gate %d/%d %s -- %s\n", i+1, len(gates), g.Name, g.Title)
		start := time.Now()
		err := ctx.Err()
		if err == nil {
			err = g.Run(ctx, w)
		}
		r := Result{Name: g.Name, Err: err, Elapsed: time.Since(start).Round(time.Millisecond)}
		results = append(results, r)
		if err == nil {
			fmt.Fprintf(w, "harness-gate: PASS %s (%s)\n", g.Name, r.Elapsed)
			continue
		}
		fmt.Fprintf(w, "harness-gate: FAIL %s (%s)\n%v\n", g.Name, r.Elapsed, err)
		failed = append(failed, g.Name)
		if !keepGoing || ctx.Err() != nil {
			break
		}
	}
	if len(failed) == 0 {
		fmt.Fprintf(w, "harness-gate: PASSED all %d gates\n", len(gates))
		return results
	}
	if keepGoing {
		fmt.Fprintf(w, "harness-gate: --keep-going: ran %d of %d gates, failed %d: %s\n", len(results), len(gates), len(failed), strings.Join(failed, " "))
	}
	fmt.Fprintf(w, "harness-gate: FAILED at gate %s\n", failed[0])
	return results
}

// GatesThrough returns the gates of the fixed list from the first up to and
// including the one named last, in their order (harness-gate --through). An unknown
// name is an error that lists the gate names.
func GatesThrough(gates []Gate, last string) ([]Gate, error) {
	names := make([]string, 0, len(gates))
	for i, g := range gates {
		if g.Name == last {
			return gates[:i+1], nil
		}
		names = append(names, g.Name)
	}
	return nil, fmt.Errorf("--through %q: no such gate; the gates are %s", last, strings.Join(names, ", "))
}

// ExitCode is the process exit status for results: 0 when every gate passed, 1
// when one failed.
func ExitCode(results []Result) int {
	for _, r := range results {
		if !r.Passed() {
			return 1
		}
	}
	return 0
}
