package search

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
)

// budgetFirstMatches is the DH-E-RIPGREP-1 budget (vscode-ripgrep.md sec. 7): the
// first 250 matching lines of a search, or all of them when there are fewer,
// within 3 s. Operator decision ripgrep1-windows-budget (DH-S-18.md:312) keeps
// it; it is compiled in so no environment can relax it.
const budgetFirstMatches = 3 * time.Second

// budgetMatches is the grep tool's default MaxMatches, the "first 250 matches".
const budgetMatches = DefaultMaxMatches

// linuxBaselineTolerance is how much slower than the committed Linux baseline
// (testdata/budget-linux-baseline.txt) a Linux run's ns/op may be: the baseline
// is one machine's figure, and gate hosts differ.
const linuxBaselineTolerance = 2.0

// TestBudgetDirSourceFirstMatches times the first 250 matches of each DH-S-18
// probe pattern through Grep and a DirSource over the generated deepseek-harness
// tree (K18, 22,247 files) in the temp directory, the p95 over
// corpus.MinSamples searches against the 3 s budget, and again under the soft
// memory limit corpus.MemoryLimit (R-6). On Linux it also compares the mean
// search time (ns/op) with the committed Linux baseline and reports the
// comparison without failing: the design makes it non-blocking for this stage
// (harness-DSH-M2-GAPS architecture.md, "Linux no-regression ... is
// non-blocking"; scenario E2E-G8-07 is @informational), and the baseline is a
// 32-thread development machine's figure that a 4-vCPU CI runner cannot meet.
// The 3 s budget above is the gate.
//
// Windows host prerequisite (operator decision
// ripgrep1-budget-unreachable-on-defender-host): the 3 s budget is judged only
// on a Windows gate host whose temp and work trees are excluded from Microsoft
// Defender real-time scanning. Defender scans each file as it is opened, and on
// a scanning host that is about 88% of the time, so the search cannot meet the
// budget there. Operators configure the exclusion; this test does not check it
// or change the host. On a host without the exclusion the test still asserts
// 3 s and is expected to fail. Such a failure is not budget evidence, either
// passed or failed, and budget evidence for the stage stays pending until the
// test runs on a qualified host.
//
// Before timing, every file is read once in parallel. That is not a substitute
// for the exclusion: it only spares the first scan of a just-written tree,
// which a checked-out repository has long paid.
func TestBudgetDirSourceFirstMatches(t *testing.T) {
	dir, shape, st := generatedTree(t)
	src, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })

	samples := corpus.MinSamples
	runs := []struct {
		suffix string
		bytes  int64
	}{{"", -1}, {"/gomemlimit-4GiB", corpus.MemoryLimit}}
	if raceEnabled {
		// The test gate runs this under -race to catch a race in it; the budget
		// gate runs it uninstrumented, where the budget is judged (QG-7).
		samples, runs = 1, runs[:1]
	}
	var total time.Duration
	var ops int
	for _, limit := range runs {
		for i, pattern := range shape.Probes() {
			want := min(st.VisibleHits[i], budgetMatches)
			t.Run(strconv.Quote(pattern)+limit.suffix, func(t *testing.T) {
				if limit.bytes > 0 {
					prev := debug.SetMemoryLimit(limit.bytes)
					defer debug.SetMemoryLimit(prev)
				}
				times := make([]time.Duration, 0, samples)
				// Once more searches are over the budget than the p95 of all
				// samples leaves room for, that p95 is over whatever the rest
				// take: stop there rather than spend the host's time.
				room, slow := samples-int(math.Ceil(0.95*float64(samples))), 0
				for range samples {
					d, lines := timeFirst(t, src, pattern)
					if lines != want {
						t.Fatalf("%d matching lines, want %d", lines, want)
					}
					times = append(times, d)
					if d > budgetFirstMatches {
						slow++
					}
					if slow > room && !raceEnabled {
						break
					}
				}
				if limit.bytes < 0 {
					for _, d := range times {
						total += d
					}
					ops += len(times)
				}
				p95, over := corpus.OverBudget(times, budgetFirstMatches)
				t.Logf("n=%d p50=%v p95=%v max=%v lines=%d (budget %v)", len(times),
					corpus.Percentile(times, 50), p95, corpus.Percentile(times, 100), want, budgetFirstMatches)
				if over && !raceEnabled {
					t.Errorf("p95 = %v over %d searches, over the budget of %v", p95, len(times), budgetFirstMatches)
				}
			})
		}
	}
	if ops == 0 || raceEnabled {
		return
	}
	nsPerOp := total.Nanoseconds() / int64(ops)
	t.Logf("ns/op %d over %d searches (%s/%s)", nsPerOp, ops, runtime.GOOS, runtime.GOARCH)
	base, err := linuxBaseline()
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(float64(base) * linuxBaselineTolerance)
	switch {
	case runtime.GOOS != "linux":
		t.Logf("Linux baseline %d ns/op (tolerance %.1fx): not compared on %s (non-blocking)", base, linuxBaselineTolerance, runtime.GOOS)
	case nsPerOp > limit:
		t.Logf("ns/op %d is over the Linux baseline %d times %.1f (non-blocking: informational for this stage)", nsPerOp, base, linuxBaselineTolerance)
	default:
		t.Logf("ns/op %d within the Linux baseline %d times %.1f", nsPerOp, base, linuxBaselineTolerance)
	}
}

// timeFirst times one search for the first budgetMatches lines of pattern, the
// whole source unbounded but for that count (as DH-E-RIPGREP-1 does).
func timeFirst(t *testing.T, src Source, pattern string) (time.Duration, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*budgetFirstMatches)
	defer cancel()
	lines := 0
	start := time.Now()
	sum, err := Grep(ctx, GrepQuery{From: src, Pattern: pattern,
		Limits: Limits{MaxMatches: budgetMatches, MaxFiles: -1, MaxBytes: -1}},
		func(Match) bool { lines++; return true })
	d := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Incomplete && sum.Reason != CutMatches {
		t.Fatalf("cut short: %s", sum.Reason)
	}
	return d, lines
}

// warmTree reads every file under dir once, in parallel.
func warmTree(dir string) error {
	paths := make(chan string)
	errs := make(chan error, 1)
	var wg sync.WaitGroup
	for range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for p := range paths {
				if _, err := os.ReadFile(p); err != nil {
					select {
					case errs <- err:
					default:
					}
				}
			}
		})
	}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths <- p
		}
		return err
	})
	close(paths)
	wg.Wait()
	select {
	case e := <-errs:
		return e
	default:
		return err
	}
}

// linuxBaseline reads the committed Linux ns/op of this test: the first line of
// testdata/budget-linux-baseline.txt that is not a comment.
func linuxBaseline() (int64, error) {
	f, err := os.Open(filepath.Join("testdata", "budget-linux-baseline.txt"))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		n, err := strconv.ParseInt(strings.Fields(line)[0], 10, 64)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("budget-linux-baseline.txt: %q is not a positive ns/op", line)
		}
		return n, nil
	}
	return 0, fmt.Errorf("budget-linux-baseline.txt: no ns/op line")
}
