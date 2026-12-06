package web

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
)

// TestBudgetWorkloadIsByteIdentical: two builds of the workload are the same
// bytes, and they hold the counts the budgets were set for (DH-T-WEBAPP-13).
func TestBudgetWorkloadIsByteIdentical(t *testing.T) {
	a, b := bench.Session(), bench.Session()
	da, db := bench.Digest(), bench.Digest()
	if !bytes.Equal(a, b) || da != db {
		t.Fatal("the synthetic session differs between runs")
	}
	kinds := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(a))
	sc.Buffer(nil, 1<<20)
	n := 0
	for sc.Scan() {
		var turn bench.Turn
		if err := json.Unmarshal(sc.Bytes(), &turn); err != nil {
			t.Fatalf("turn %d: %v", n+1, err)
		}
		n++
		kinds[turn.Kind]++
	}
	if n != bench.Turns || kinds["tool-result"] != bench.ToolResults || kinds["fence"] != bench.Fences {
		t.Fatalf("turns %d, kinds %v; want %d turns, %d tool results, %d fences", n, kinds, bench.Turns, bench.ToolResults, bench.Fences)
	}
	if r := bench.Reply(); len(r) != bench.Deltas || !slices.Equal(r, bench.Reply()) {
		t.Fatalf("the reply has %d deltas or differs between runs", len(r))
	}
}

// TestBudgetZeroFails: a budget left at zero fails any measurement, and a
// median past the limit fails while one at it passes.
func TestBudgetZeroFails(t *testing.T) {
	r, err := bench.Judge(bench.Budget{Name: "unset"}, []time.Duration{time.Nanosecond, time.Nanosecond, time.Nanosecond})
	if err != nil || r.Pass {
		t.Fatalf("a zero budget passed: %+v, %v", r, err)
	}
	if r, _ := bench.Judge(bench.Budget{Name: "unset"}, []time.Duration{0, 0, 0}); r.Pass {
		t.Fatal("a zero budget passed zero samples")
	}
	b, _ := bench.Find("whole-reply")
	if b.Limit() != 4484*time.Millisecond {
		t.Fatalf("whole-reply limit %v, want 2500 ms above the paced 1984 ms", b.Limit())
	}
	if r, _ := bench.Judge(b, []time.Duration{b.Limit(), b.Limit() + 1, time.Second}); !r.Pass {
		t.Fatalf("a median at the limit failed: %v", r)
	}
	if r, _ := bench.Judge(b, []time.Duration{b.Limit() + 1, b.Limit() + 2, time.Second}); r.Pass {
		t.Fatalf("a median past the limit passed: %v", r)
	}
	if _, err := bench.Judge(b, []time.Duration{time.Second}); !errors.Is(err, bench.ErrSamples) {
		t.Fatalf("one sample judged: %v", err)
	}
	if !(bench.Cap{Name: "unset"}).Over(0) {
		t.Fatal("a zero cap passed")
	}
	if c := (bench.Cap{Name: "c", Max: 10}); c.Over(10) || !c.Over(11) {
		t.Fatal("a cap is not judged at its limit")
	}
}

// TestBudgetEnvironmentCannotLoosen: the compiled budgets are the ones the
// spec sets, the same with loosening variables set, and the bench package's
// source never reads the environment.
func TestBudgetEnvironmentCannotLoosen(t *testing.T) {
	want := map[string]time.Duration{
		"open-session": 1125, "load-earlier-page": 875, "first-trajectory-view": 650, "enter-to-first-reply": 2750,
		"whole-reply": 4484, "typing-while-streaming": 1250, "longest-stall": 250, "resume-baseline": 125,
		"launch-to-url": 3000,
	}
	before := bench.Budgets()
	for _, b := range before {
		if want[b.Name]*time.Millisecond != b.Limit() {
			t.Errorf("%s limit %v, want %v ms", b.Name, b.Limit(), want[b.Name])
		}
		t.Setenv("DSH_BUDGET_"+strings.ToUpper(strings.ReplaceAll(b.Name, "-", "_")), "999999")
	}
	if len(before) != len(want) {
		t.Fatalf("%d budgets, want %d", len(before), len(want))
	}
	wantCaps := map[string]int64{"embedded-ui-bytes": 1_179_648, "first-party-script-bytes": 131_072, "resume-baseline-bytes": 786_432}
	caps := bench.Caps()
	for _, c := range caps {
		if wantCaps[c.Name] != c.Max {
			t.Errorf("%s cap %d, want %d", c.Name, c.Max, wantCaps[c.Name])
		}
		t.Setenv("DSH_CAP_"+strings.ToUpper(strings.ReplaceAll(c.Name, "-", "_")), "999999999")
	}
	if len(caps) != len(wantCaps) {
		t.Fatalf("%d caps, want %d", len(caps), len(wantCaps))
	}
	t.Setenv("DSH_BENCH_SCALE", "100")
	if !slices.Equal(bench.Budgets(), before) || !slices.Equal(bench.Caps(), caps) {
		t.Fatal("a variable changed a budget or a cap")
	}
	// The budgets, caps and workload are compiled in internal/testkit/bench.
	mod, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(mod, "internal", "testkit", "bench", "*.go"))
	read := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		read++
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range []string{"os.Getenv", "os.LookupEnv", "os.Environ", "flag."} {
			if bytes.Contains(src, []byte(call)) {
				t.Errorf("%s calls %s: a budget could be set from outside the source", f, call)
			}
		}
	}
	if read == 0 {
		t.Fatalf("no source of the bench package under %s was read", mod)
	}
}

// TestBudgetReportHoldsSamplesAndMedian: the report keeps the raw samples in
// run order, judges their median and prints both.
func TestBudgetReportHoldsSamplesAndMedian(t *testing.T) {
	b, _ := bench.Find("open-session")
	samples := []time.Duration{900 * time.Millisecond, 1300 * time.Millisecond, 700 * time.Millisecond}
	r, err := bench.Judge(b, samples)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Samples, samples) || r.Median != 900*time.Millisecond || !r.Pass || r.Workload != bench.Digest() {
		t.Fatalf("report %+v", r)
	}
	samples[0] = 0
	if r.Samples[0] != 900*time.Millisecond {
		t.Fatal("the report shares the caller's samples")
	}
	line := r.String()
	for _, s := range []string{"ok open-session", "900ms 1.3s 700ms", "median=900ms", "limit=1.125s"} {
		if !strings.Contains(line, s) {
			t.Errorf("report line %q lacks %q", line, s)
		}
	}
	if _, err := json.Marshal(r); err != nil {
		t.Fatal(err)
	}
}
