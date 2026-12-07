package bench_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
)

// These tests check the package's own contract. Its users, test/bench/web's
// TestBudget* and the scenario speed lane, are skipped or untagged in the
// coverage gate, so without them nothing would measure this package (QG-3).

// The budgets and caps are found by name and handed out as copies, so a caller
// cannot change the compiled values; an unknown name is not found, and a cap
// left at zero is broken by any size.
func TestCompiledBudgetsAndCaps(t *testing.T) {
	bs := bench.Budgets()
	if len(bs) == 0 {
		t.Fatal("no budgets")
	}
	for _, b := range bs {
		got, ok := bench.Find(b.Name)
		if !ok || got != b {
			t.Errorf("Find(%q) = %+v, %v; want %+v", b.Name, got, ok, b)
		}
	}
	bs[0].Ceiling = time.Hour
	if again, _ := bench.Find(bench.Budgets()[0].Name); again.Ceiling == time.Hour {
		t.Error("changing the copy Budgets returned changed the compiled budget")
	}
	if b, ok := bench.Find("whole-reply"); !ok || b.Limit() != b.Ceiling+b.Above || b.Above == 0 {
		t.Errorf("whole-reply = %+v, %v; want a limit of its ceiling plus the paced time", b, ok)
	}
	if _, ok := bench.Find("no-such-budget"); ok {
		t.Error("an unknown budget was found")
	}

	cs := bench.Caps()
	for _, c := range cs {
		got, ok := bench.FindCap(c.Name)
		if !ok || got != c {
			t.Errorf("FindCap(%q) = %+v, %v; want %+v", c.Name, got, ok, c)
		}
		if c.Over(c.Max) || !c.Over(c.Max+1) {
			t.Errorf("cap %s: Over(Max) or not Over(Max+1)", c.Name)
		}
	}
	if _, ok := bench.FindCap("no-such-cap"); ok {
		t.Error("an unknown cap was found")
	}
	if !(bench.Cap{Name: "unset"}).Over(0) {
		t.Error("an unset cap passed")
	}
}

// The workload is the same bytes on every call: the session holds Turns lines
// and the reply Deltas pieces, so the digest names it.
func TestWorkloadIsFixed(t *testing.T) {
	s := bench.Session()
	da, db := bench.Digest(), bench.Digest()
	if !bytes.Equal(s, bench.Session()) || da != db {
		t.Fatal("the workload differs between calls")
	}
	if n := bytes.Count(s, []byte("\n")); n != bench.Turns {
		t.Errorf("the session holds %d lines, want %d", n, bench.Turns)
	}
	if n := len(bench.Reply()); n != bench.Deltas {
		t.Errorf("the reply holds %d deltas, want %d", n, bench.Deltas)
	}
	if bench.Call(7) != "call_007" {
		t.Errorf("Call(7) = %q", bench.Call(7))
	}
}

// A budget is judged on the median of exactly Samples runs, keeping the raw
// samples in run order; a zero limit fails every measurement, and the report line
// names the verdict, the samples and the median.
func TestJudgeOnTheMedian(t *testing.T) {
	b := bench.Budget{Name: "x", Ceiling: 100 * time.Millisecond}
	if _, err := bench.Judge(b, []time.Duration{time.Millisecond}); !errors.Is(err, bench.ErrSamples) {
		t.Errorf("Judge on one sample = %v, want ErrSamples", err)
	}
	samples := []time.Duration{300 * time.Millisecond, 50 * time.Millisecond, 90 * time.Millisecond}
	r, err := bench.Judge(b, samples)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Pass || r.Median != 90*time.Millisecond || r.Samples[0] != 300*time.Millisecond || r.Workload != bench.Digest() {
		t.Errorf("Judge = %+v, want a pass on the 90ms median with the samples in run order", r)
	}
	if line := r.String(); !strings.HasPrefix(line, "ok x samples=[300ms 50ms 90ms] median=90ms limit=100ms") {
		t.Errorf("report line %q", line)
	}
	r, err = bench.Judge(bench.Budget{Name: "unset"}, []time.Duration{0, 0, 0})
	if err != nil || r.Pass || !strings.HasPrefix(r.String(), "FAIL unset") {
		t.Errorf("a zero limit judged %+v, %v; want a FAIL", r, err)
	}
}

// SeedHome writes the workload into a new session of a fresh home, with the
// workload's counts checked; a second seed of the same id is refused.
func TestSeedHomeWritesTheWorkload(t *testing.T) {
	ctx := context.Background()
	tree := testkit.Tree(t)
	dir := t.TempDir()
	if err := bench.SeedHome(ctx, tree, dir, "bench-session", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := bench.SeedHome(ctx, tree, dir, "bench-session", t.TempDir()); err == nil {
		t.Error("a second seed of the same session id succeeded")
	}
}
