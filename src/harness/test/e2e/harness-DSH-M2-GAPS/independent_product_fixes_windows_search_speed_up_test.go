//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/search"
)

// wssuBudget is the DH-E-RIPGREP-1 budget (vscode-ripgrep.md sec. 7) that
// TestBudgetDirSourceFirstMatches asserts: the first 250 matching lines within
// 3 s at p95. Operator decision ripgrep1-budget-unreachable-on-defender-host
// keeps it at 3 s on every host; it is not relaxed here either.
const wssuBudget = 3 * time.Second

// wssuSearchCap stops one timed search that is already far over the budget, so
// a scanning host spends bounded time; such a search counts as over the budget.
const wssuSearchCap = 5 * wssuBudget

// wssuLinuxTolerance mirrors linuxBaselineTolerance of budget_test.go.
const wssuLinuxTolerance = 2.0

// wssuSearchDir is the search package's directory, which holds the committed
// reference hashes and Linux baseline.
var wssuSearchDir = filepath.Join("..", "..", "..", "internal", "util", "search")

// wssuTree is the generated deepseek-harness tree, written once per e2e binary
// (about a minute on a Windows host) and shared by the scenarios that search it.
var wssuTree struct {
	once  sync.Once
	dir   string
	shape *corpus.TreeShape
	stats corpus.TreeStats
	err   error
}

func wssuGeneratedTree() (string, *corpus.TreeShape, corpus.TreeStats, error) {
	wssuTree.once.Do(func() {
		g := &wssuTree
		if g.shape, g.err = corpus.DeepseekHarness(); g.err != nil {
			return
		}
		if g.dir, g.err = os.MkdirTemp("", "wssu-corpus-"); g.err != nil {
			return
		}
		if g.stats, g.err = corpus.WriteTree(g.dir, g.shape); g.err != nil {
			return
		}
		// Read every file once, as budget_test.go's warmTree does: it spares
		// the first scan of a just-written tree, not a scanning host's cost.
		g.err = wssuWarm(g.dir)
	})
	return wssuTree.dir, wssuTree.shape, wssuTree.stats, wssuTree.err
}

func wssuWarm(dir string) error {
	paths := make(chan string)
	var first atomic.Pointer[error]
	var wg sync.WaitGroup
	for range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for p := range paths {
				if _, err := os.ReadFile(p); err != nil {
					first.CompareAndSwap(nil, &err)
				}
			}
		})
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths <- p
		}
		return err
	})
	close(paths)
	wg.Wait()
	if e := first.Load(); e != nil {
		return *e
	}
	return err
}

// wssuMeasure is the budget measurement, taken once and shared by the budget
// and Linux-baseline scenarios.
type wssuMeasure struct {
	perPattern map[string][]time.Duration
	lines      map[string]int
	capped     map[string]int // searches stopped at wssuSearchCap
	total      time.Duration
	ops        int
	err        error
}

var wssuBudgetRun struct {
	once sync.Once
	m    wssuMeasure
}

// wssuMeasureBudget times, for each probe pattern, up to corpus.MinSamples
// searches for the first 250 matches through Grep and a DirSource, exactly as
// TestBudgetDirSourceFirstMatches does (unbounded files and bytes), stopping a
// pattern once more searches are over the budget than its p95 leaves room for.
func wssuMeasureBudget(dir string, shape *corpus.TreeShape) wssuMeasure {
	wssuBudgetRun.once.Do(func() {
		m := &wssuBudgetRun.m
		m.perPattern, m.lines, m.capped = map[string][]time.Duration{}, map[string]int{}, map[string]int{}
		src, err := search.OpenDir(dir)
		if err != nil {
			m.err = err
			return
		}
		defer src.Close()
		samples := corpus.MinSamples
		room := samples - int(math.Ceil(0.95*float64(samples)))
		for _, pattern := range shape.Probes() {
			slow := 0
			for range samples {
				ctx, cancel := context.WithTimeout(context.Background(), wssuSearchCap)
				lines := 0
				start := time.Now()
				sum, err := search.Grep(ctx, search.GrepQuery{From: src, Pattern: pattern,
					Limits: search.Limits{MaxMatches: search.DefaultMaxMatches, MaxFiles: -1, MaxBytes: -1}},
					func(search.Match) bool { lines++; return true })
				d := time.Since(start)
				timedOut := ctx.Err() == context.DeadlineExceeded
				cancel()
				if timedOut {
					// Over the budget whatever it would have taken: a sample of
					// at least the cap, with no line count.
					m.perPattern[pattern] = append(m.perPattern[pattern], max(d, wssuSearchCap))
					m.capped[pattern]++
					m.total += max(d, wssuSearchCap)
					m.ops++
					if slow++; slow > room {
						break
					}
					continue
				}
				if err != nil {
					m.err = fmt.Errorf("%q: %w", pattern, err)
					return
				}
				if sum.Incomplete && sum.Reason != search.CutMatches {
					m.err = fmt.Errorf("%q: cut short: %s", pattern, sum.Reason)
					return
				}
				m.perPattern[pattern] = append(m.perPattern[pattern], d)
				m.lines[pattern] = lines
				m.total += d
				m.ops++
				if d > wssuBudget {
					slow++
				}
				if slow > room {
					break
				}
			}
		}
	})
	return wssuBudgetRun.m
}

// wssuRootSource is the reference Source: an os.Root, the body DirSource had
// before the Windows source (differential_test.go's rootSource).
type wssuRootSource struct{ root *os.Root }

func (s *wssuRootSource) ReadDir(name string) ([]fs.DirEntry, error) {
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (s *wssuRootSource) Open(name string) (io.ReadCloser, error) { return s.root.Open(name) }

// wssuSerial makes a Source list one directory at a time, so the reference walk
// cannot overlap listings whatever the walker's read-ahead.
type wssuSerial struct {
	mu  sync.Mutex
	src search.Source
}

func (s *wssuSerial) ReadDir(name string) ([]fs.DirEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.src.ReadDir(name)
}

func (s *wssuSerial) Open(name string) (io.ReadCloser, error) { return s.src.Open(name) }

// wssuFake is the in-memory DirSource: listings take longer the earlier their
// directory sorts, so read-ahead listings finish out of order. Each listing and
// each opened file holds a fake handle until it ends or is closed.
type wssuFake struct {
	fsys    fstest.MapFS
	delay   func(dir string) time.Duration
	handles atomic.Int64
	busy    atomic.Int64
	most    atomic.Int64
	started atomic.Int64
	after   func()
}

func (s *wssuFake) ReadDir(name string) ([]fs.DirEntry, error) {
	s.handles.Add(1)
	defer s.handles.Add(-1)
	n := s.busy.Add(1)
	defer s.busy.Add(-1)
	for m := s.most.Load(); n > m && !s.most.CompareAndSwap(m, n); m = s.most.Load() {
	}
	s.started.Add(1)
	if s.after != nil {
		s.after()
	}
	if s.delay != nil {
		time.Sleep(s.delay(name))
	}
	return fs.ReadDir(s.fsys, name)
}

func (s *wssuFake) Open(name string) (io.ReadCloser, error) {
	f, err := s.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	s.handles.Add(1)
	return &wssuFakeFile{File: f, src: s}, nil
}

type wssuFakeFile struct {
	fs.File
	src    *wssuFake
	closed atomic.Bool
}

func (f *wssuFakeFile) Close() error {
	if f.closed.CompareAndSwap(false, true) {
		f.src.handles.Add(-1)
	}
	return f.File.Close()
}

// wssuWideTree is 3 levels of 6 directories, each with two files and an ignore
// file that hides one more, so the walk opens files as well as listing.
func wssuWideTree() fstest.MapFS {
	m := fstest.MapFS{}
	var add func(dir string, depth int)
	add = func(dir string, depth int) {
		for _, f := range []string{"b.txt", "a.txt", "skip.log"} {
			m[path.Join(dir, f)] = &fstest.MapFile{Data: []byte("x\n")}
		}
		m[path.Join(dir, ".gitignore")] = &fstest.MapFile{Data: []byte("*.log\n")}
		if depth == 3 {
			return
		}
		for _, i := range []int{3, 0, 5, 1, 4, 2} {
			add(path.Join(dir, fmt.Sprintf("d%d", i)), depth+1)
		}
	}
	add(".", 0)
	return m
}

// wssuSortedWalk is the walk order, computed independently of the walker:
// a directory's names compared byte-wise, each subdirectory walked where it
// sorts, hidden names and ignored *.log files left out.
func wssuSortedWalk(fsys fstest.MapFS, dir string) []string {
	entries, _ := fs.ReadDir(fsys, dir)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, ".") || strings.HasSuffix(n, ".log") {
			continue
		}
		p := n
		if dir != "." {
			p = dir + "/" + n
		}
		if fi, err := fs.Stat(fsys, p); err == nil && fi.IsDir() {
			out = append(out, wssuSortedWalk(fsys, p)...)
			continue
		}
		out = append(out, p)
	}
	return out
}

const wssuFakeDirs = 1 + 6 + 36 + 216

// wssuWorld is one scenario's state.
type wssuWorld struct {
	dir   string
	shape *corpus.TreeShape
	stats corpus.TreeStats

	contractDir string
	contractRef search.Source
	contractChg *search.DirSource

	measure wssuMeasure
	baseNs  int64

	diffs     []string
	refHashes strings.Builder
	queries   int

	trees []struct {
		sum          string
		files, dirs  int
		statsF, stDs int
	}

	fake       *wssuFake
	fsys       fstest.MapFS
	walked     []string
	walkErr    error
	afterCount int
	lateStarts int64

	cleanups []func()
}

func (w *wssuWorld) cleanup() {
	for i := len(w.cleanups) - 1; i >= 0; i-- {
		w.cleanups[i]()
	}
	w.cleanups = nil
}

func (w *wssuWorld) theGeneratedTree() error {
	dir, shape, st, err := wssuGeneratedTree()
	if err != nil {
		return fmt.Errorf("generate deepseek-harness tree: %w", err)
	}
	if st.Files != 22247 || st.Files != shape.Files {
		return fmt.Errorf("generated tree holds %d files, want 22247", st.Files)
	}
	w.dir, w.shape, w.stats = dir, shape, st
	return nil
}

// wssuContractFiles are the search contract cases' fixture (search_test.go's
// fixture plus differential_test.go's deep directories): ignore files at two
// levels, .git/info/exclude, hidden and VCS directories, a binary file.
func wssuContractFiles() map[string]string {
	files := map[string]string{
		".gitignore":        "build/\n*.log\n!keep.log\n",
		".git/config":       "[core]\n",
		".git/info/exclude": "secret.txt\n",
		".hidden/h.txt":     "needle\n",
		"README.md":         "needle in the readme\n",
		"build/out.txt":     "needle\n",
		"build/sub/x.txt":   "needle\n",
		"docs/.gitignore":   "draft*\n",
		"docs/draft1.md":    "needle\n",
		"docs/guide.md":     "a\nneedle\nb\n",
		"secret.txt":        "needle\n",
		"src/app.log":       "needle\n",
		"src/build/gen.go":  "needle\n",
		"src/keep.log":      "needle\n",
		"src/main.go":       "package main\n\n// needle\nfunc main() {}\n",
		"src/zz.bin":        "needle\x00binary\n",
	}
	for i := range 40 {
		files[fmt.Sprintf("deep/d%02d/e/f/n%02d.txt", i%7, i)] = strings.Repeat("needle\nhay\n", i%5+1)
	}
	return files
}

func (w *wssuWorld) theContractCases() error {
	dir, err := os.MkdirTemp("", "wssu-contract-")
	if err != nil {
		return err
	}
	w.cleanups = append(w.cleanups, func() { os.RemoveAll(dir) })
	for name, body := range wssuContractFiles() {
		f := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			return err
		}
	}
	// A directory link exercises the reparse-point fallback to os.Root on
	// Windows (a junction when symlinks need a privilege the host lacks).
	target, name := filepath.Join(dir, "deep", "d01"), filepath.Join(dir, "linkdir")
	if os.Symlink(target, name) != nil && runtime.GOOS == "windows" {
		_ = exec.Command("cmd", "/c", "mklink", "/J", name, target).Run()
	}
	chg, err := search.OpenDir(dir)
	if err != nil {
		return err
	}
	w.cleanups = append(w.cleanups, func() { chg.Close() })
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	w.cleanups = append(w.cleanups, func() { r.Close() })
	w.contractDir, w.contractChg = dir, chg
	w.contractRef = &wssuSerial{src: &wssuRootSource{root: r}}
	return nil
}

func (w *wssuWorld) timeProbes() error {
	w.measure = wssuMeasureBudget(w.dir, w.shape)
	return w.measure.err
}

func (w *wssuWorld) expectedLines() error {
	for i, pattern := range w.shape.Probes() {
		want := min(w.stats.VisibleHits[i], search.DefaultMaxMatches)
		if len(w.measure.perPattern[pattern]) == w.measure.capped[pattern] {
			return fmt.Errorf("%q: every search ran past %v, none returned its lines", pattern, wssuSearchCap)
		}
		if got := w.measure.lines[pattern]; got != want {
			return fmt.Errorf("%q: %d matching lines, want %d", pattern, got, want)
		}
	}
	return nil
}

func (w *wssuWorld) p95WithinBudget() error {
	probes := w.shape.Probes()
	if len(probes) != 4 {
		return fmt.Errorf("%d probe patterns, want the four DH-S-18 ones", len(probes))
	}
	var over []string
	for _, pattern := range probes {
		times := w.measure.perPattern[pattern]
		if len(times) == 0 {
			return fmt.Errorf("%q: no samples", pattern)
		}
		p95, bad := corpus.OverBudget(times, wssuBudget)
		fmt.Printf("    %q: n=%d (%d capped at %v) p50=%v p95=%v max=%v (budget %v, %s)\n", pattern, len(times),
			w.measure.capped[pattern], wssuSearchCap, corpus.Percentile(times, 50), p95, corpus.Percentile(times, 100), wssuBudget, runtime.GOOS)
		if bad {
			over = append(over, fmt.Sprintf("%q p95 %v over %d searches", pattern, p95, len(times)))
		}
	}
	if len(over) > 0 {
		return fmt.Errorf("over the %v budget: %s (a Windows host is qualified only when its temp tree is "+
			"excluded from Defender real-time scanning, operator decision ripgrep1-budget-unreachable-on-defender-host)",
			wssuBudget, strings.Join(over, "; "))
	}
	return nil
}

type wssuGrepOut struct {
	matches []search.Match
	sum     search.Summary
	err     string
}

func wssuGrep(src search.Source, q search.GrepQuery) wssuGrepOut {
	q.From = src
	var out wssuGrepOut
	sum, err := search.Local{}.Grep(context.Background(), q, func(m search.Match) bool {
		out.matches = append(out.matches, m)
		return true
	})
	out.sum, out.err = sum, fmt.Sprint(err)
	return out
}

func wssuFiles(src search.Source, q search.FilesQuery) wssuGrepOut {
	q.From = src
	var out wssuGrepOut
	sum, err := search.Local{}.Files(context.Background(), q, func(p string) bool {
		out.matches = append(out.matches, search.Match{Path: p})
		return true
	})
	out.sum, out.err = sum, fmt.Sprint(err)
	return out
}

func (w *wssuWorld) compare(what string, got, want wssuGrepOut) {
	w.queries++
	if got.err != want.err || got.sum != want.sum || !reflect.DeepEqual(got.matches, want.matches) {
		w.diffs = append(w.diffs, fmt.Sprintf("%s: %d results %+v %s; reference %d results %+v %s",
			what, len(got.matches), got.sum, got.err, len(want.matches), want.sum, want.err))
	}
}

func (w *wssuWorld) searchProbesBoth() error {
	chg, err := search.OpenDir(w.dir)
	if err != nil {
		return err
	}
	defer chg.Close()
	r, err := os.OpenRoot(w.dir)
	if err != nil {
		return err
	}
	defer r.Close()
	ref := &wssuSerial{src: &wssuRootSource{root: r}}
	type job struct {
		pattern   string
		limit     int
		got, want wssuGrepOut
	}
	var jobs []*job
	for _, pattern := range w.shape.Probes() {
		for _, limit := range []int{1, 250, -1} {
			jobs = append(jobs, &job{pattern: pattern, limit: limit})
		}
	}
	// The queries are independent and untimed: run them side by side, each
	// side of a pair on its own source, and compare in the committed order.
	gate := make(chan struct{}, max(2, runtime.GOMAXPROCS(0)/2))
	var wg sync.WaitGroup
	for _, j := range jobs {
		q := search.GrepQuery{Pattern: j.pattern, Limits: search.Limits{MaxMatches: j.limit, MaxFiles: -1, MaxBytes: -1}}
		for _, side := range []struct {
			src search.Source
			out *wssuGrepOut
		}{{chg, &j.got}, {ref, &j.want}} {
			wg.Go(func() {
				gate <- struct{}{}
				defer func() { <-gate }()
				*side.out = wssuGrep(side.src, q)
			})
		}
	}
	wg.Wait()
	for _, j := range jobs {
		w.compare(fmt.Sprintf("grep %q limit %d", j.pattern, j.limit), j.got, j.want)
		// The hash line differential_test.go commits for the reference.
		h := sha256.New()
		for _, m := range j.want.matches {
			fmt.Fprintf(h, "%s:%d:%s\n", m.Path, m.Line, m.Text)
		}
		fmt.Fprintf(&w.refHashes, "%q\t%d\t%d\t%x\n", j.pattern, j.limit, len(j.want.matches), h.Sum(nil))
	}
	for i, q := range []search.FilesQuery{
		{Limits: search.Limits{MaxFiles: -1}},
		{Hidden: true, Limits: search.Limits{MaxFiles: -1}},
		{Pattern: "**/*.go", Limits: search.Limits{MaxFiles: -1}},
		{Order: search.ByTime, Limits: search.Limits{MaxMatches: 50, MaxFiles: -1}},
	} {
		w.compare(fmt.Sprintf("tree files query %d", i), wssuFiles(chg, q), wssuFiles(ref, q))
	}
	return nil
}

func (w *wssuWorld) runContractCasesBoth() error {
	for _, q := range []search.GrepQuery{
		{Pattern: "needle"},
		{Pattern: "needle", Hidden: true},
		{Pattern: "needle", NoIgnore: true},
		{Pattern: "needle", Hidden: true, NoIgnore: true},
		{Pattern: "needle", Include: "*.go"},
		{Pattern: "needle", Include: "deep/**/*.txt"},
		{Pattern: "needle", Root: "docs"},
		{Pattern: "needle", Root: "deep/d03"},
		{Pattern: "needle", Root: "linkdir"},
		{Pattern: "needle", Root: "src/main.go"},
		{Pattern: "needle", Root: "missing"},
		{Pattern: "needle", Offset: 5, Limits: search.Limits{MaxMatches: 7}},
		{Pattern: "needle", Output: search.OutputFiles},
		{Pattern: "needle", Output: search.OutputCounts},
		{Pattern: "needle", Limits: search.Limits{MaxFiles: 9}},
		{Pattern: "needle", Limits: search.Limits{MaxBytes: 60}},
		{Pattern: "needle", Limits: search.Limits{MaxMatches: 1}},
	} {
		w.compare(fmt.Sprintf("contract grep %+v", q), wssuGrep(w.contractChg, q), wssuGrep(w.contractRef, q))
	}
	for _, q := range []search.FilesQuery{
		{},
		{Hidden: true},
		{NoIgnore: true},
		{Exclude: []string{"d0[24]", "*.md"}},
		{Pattern: "src/**/*.go"},
		{Pattern: "*.txt", Root: "deep"},
		{Root: "linkdir"},
		{Order: search.ByTime},
		{Offset: 3, Limits: search.Limits{MaxMatches: 4}},
		{Sample: true, Limits: search.Limits{MaxMatches: 5}},
		{Limits: search.Limits{MaxFiles: 6}},
	} {
		w.compare(fmt.Sprintf("contract files %+v", q), wssuFiles(w.contractChg, q), wssuFiles(w.contractRef, q))
	}
	return nil
}

func (w *wssuWorld) equalToReference() error {
	if w.queries == 0 {
		return errors.New("no query was compared")
	}
	if len(w.diffs) > 0 {
		return fmt.Errorf("%d of %d queries differ from the reference:\n%s", len(w.diffs), w.queries, strings.Join(w.diffs, "\n"))
	}
	return nil
}

func (w *wssuWorld) matchCommittedHashes() error {
	b, err := os.ReadFile(filepath.Join(wssuSearchDir, "testdata", "differential-hashes.golden"))
	if err != nil {
		return err
	}
	golden := strings.ReplaceAll(string(b), "\r\n", "\n")
	if got := w.refHashes.String(); got != golden {
		return fmt.Errorf("reference output hashes differ from the committed ones:\n%s\nwant\n%s", got, golden)
	}
	return nil
}

func (w *wssuWorld) committedShape() error {
	s, err := corpus.DeepseekHarness()
	if err != nil {
		return err
	}
	if s.Seed == 0 || s.Files != 22247 {
		return fmt.Errorf("committed shape: seed %d, %d files", s.Seed, s.Files)
	}
	w.shape = s
	return nil
}

func (w *wssuWorld) writeTwice() error {
	// The first write is the shared tree (its own temp dir, written by
	// corpus.WriteTree from the same shape); the second is a fresh one.
	first, _, firstStats, err := wssuGeneratedTree()
	if err != nil {
		return err
	}
	for i := range 2 {
		dir, st := first, firstStats
		if i == 1 {
			if dir, err = os.MkdirTemp("", "wssu-gen-"); err != nil {
				return err
			}
			w.cleanups = append(w.cleanups, func() { os.RemoveAll(dir) })
			if st, err = corpus.WriteTree(dir, w.shape); err != nil {
				return err
			}
		}
		sum, files, dirs, err := corpus.HashTree(dir)
		if err != nil {
			return err
		}
		w.trees = append(w.trees, struct {
			sum          string
			files, dirs  int
			statsF, stDs int
		}{sum, files, dirs, st.Files, st.Dirs})
	}
	return nil
}

// wssuGoldenTree reads the committed tree hash, file and directory counts, and
// checks the corpus package's own test pins the same hash.
func wssuGoldenTree() (string, int, int, error) {
	b, err := os.ReadFile(filepath.Join("testdata", "windows_search_speed_up_tree.golden"))
	if err != nil {
		return "", 0, 0, err
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) != 3 {
		return "", 0, 0, fmt.Errorf("tree golden: last line %q is not hash, files, dirs", lines[len(lines)-1])
	}
	files, err1 := strconv.Atoi(f[1])
	dirs, err2 := strconv.Atoi(f[2])
	if err := errors.Join(err1, err2); err != nil {
		return "", 0, 0, err
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "testkit", "corpus", "tree_test.go"))
	if err != nil {
		return "", 0, 0, err
	}
	if !strings.Contains(string(src), `deepseekHarnessTreeHash = "`+f[0]+`"`) {
		return "", 0, 0, errors.New("tree golden hash is not the deepseekHarnessTreeHash corpus/tree_test.go pins")
	}
	return f[0], files, dirs, nil
}

func (w *wssuWorld) committedTreeHash() error {
	want, _, wantDirs, err := wssuGoldenTree()
	if err != nil {
		return err
	}
	if len(w.trees) != 2 {
		return fmt.Errorf("%d trees written, want 2", len(w.trees))
	}
	for i, tr := range w.trees {
		if tr.sum != want || tr.dirs != wantDirs || tr.stDs != tr.dirs {
			return fmt.Errorf("tree %d: hash %s, %d dirs (stats %d); want %s, %d dirs", i, tr.sum, tr.dirs, tr.stDs, want, wantDirs)
		}
	}
	return nil
}

func (w *wssuWorld) exactFiles(n int) error {
	_, wantFiles, _, err := wssuGoldenTree()
	if err != nil {
		return err
	}
	if wantFiles != n {
		return fmt.Errorf("tree golden holds %d files, the scenario says %d", wantFiles, n)
	}
	for i, tr := range w.trees {
		if tr.files != n || tr.statsF != n {
			return fmt.Errorf("tree %d: %d files hashed, %d written; want exactly %d", i, tr.files, tr.statsF, n)
		}
	}
	return nil
}

func (w *wssuWorld) fakeSource() error {
	w.fsys = wssuWideTree()
	w.fake = &wssuFake{fsys: w.fsys, delay: func(dir string) time.Duration {
		// d0 slowest, d5 fastest: later siblings finish first.
		if b := path.Base(dir); len(b) == 2 && b[0] == 'd' {
			return time.Duration(6-int(b[1]-'0')) * time.Millisecond
		}
		return 0
	}}
	return nil
}

func (w *wssuWorld) listDefault() error {
	w.walked = nil
	_, w.walkErr = search.Local{}.Files(context.Background(), search.FilesQuery{From: w.fake, Limits: search.Limits{MaxFiles: -1}},
		func(p string) bool { w.walked = append(w.walked, p); return true })
	return w.walkErr
}

func (w *wssuWorld) sortedWalkOrder() error {
	want := wssuSortedWalk(w.fsys, ".")
	if len(want) != 2*wssuFakeDirs {
		return fmt.Errorf("expected walk has %d files, want %d", len(want), 2*wssuFakeDirs)
	}
	if !slices.Equal(w.walked, want) {
		return fmt.Errorf("read-ahead walk order differs from sorted walk order (%d vs %d files)", len(w.walked), len(want))
	}
	return nil
}

func (w *wssuWorld) listingsAtOnce(lo, hi int) error {
	if m := w.fake.most.Load(); m < int64(lo) || m > int64(hi) {
		return fmt.Errorf("%d listings ran at once, want %d..%d", m, lo, hi)
	}
	return nil
}

func (w *wssuWorld) handlesReleased() error {
	if n := w.fake.handles.Load(); n != 0 {
		return fmt.Errorf("%d fake handles still held after the walk returned", n)
	}
	return nil
}

func (w *wssuWorld) listAndCancel(after int) error {
	w.fake = &wssuFake{fsys: w.fsys, delay: func(string) time.Duration { return time.Millisecond }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelled atomic.Bool
	var late atomic.Int64
	w.fake.after = func() {
		if cancelled.Load() {
			late.Add(1)
		}
	}
	visits := 0
	w.afterCount = 0
	_, w.walkErr = search.Local{}.Files(ctx, search.FilesQuery{From: w.fake, Limits: search.Limits{MaxFiles: -1}}, func(string) bool {
		if cancelled.Load() {
			w.afterCount++
		}
		visits++
		if visits == after {
			cancel()
			cancelled.Store(true)
		}
		return true
	})
	w.lateStarts = late.Load()
	return nil
}

func (w *wssuWorld) endsAborted() error {
	var serr *search.Error
	if !errors.As(w.walkErr, &serr) || serr.Reason() != search.ReasonAborted {
		return fmt.Errorf("search returned %v, want an aborted search", w.walkErr)
	}
	return nil
}

func (w *wssuWorld) noFileAfterCancel() error {
	if w.afterCount != 0 {
		return fmt.Errorf("%d files handed on after cancel", w.afterCount)
	}
	return nil
}

func (w *wssuWorld) lateListings(max int) error {
	// A listing already past its cancellation check may still begin; the walk
	// starts none once it has seen the cancel, so at most readAhead do.
	if w.lateStarts > int64(max) {
		return fmt.Errorf("%d listings began after cancel, more than the %d in flight", w.lateStarts, max)
	}
	return nil
}

func (w *wssuWorld) notWholeTree() error {
	if n := w.fake.started.Load(); n >= wssuFakeDirs {
		return fmt.Errorf("%d of %d directories listed: the walk did not stop", n, wssuFakeDirs)
	}
	return nil
}

func (w *wssuWorld) linuxBaseline() error {
	f, err := os.Open(filepath.Join(wssuSearchDir, "testdata", "budget-linux-baseline.txt"))
	if err != nil {
		return err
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
			return fmt.Errorf("budget-linux-baseline.txt: %q is not a positive ns/op", line)
		}
		w.baseNs = n
		return nil
	}
	return errors.New("budget-linux-baseline.txt: no ns/op line")
}

func (w *wssuWorld) linuxNoRegress() error {
	if w.measure.ops == 0 {
		return errors.New("no timed search")
	}
	nsPerOp := w.measure.total.Nanoseconds() / int64(w.measure.ops)
	limit := int64(float64(w.baseNs) * wssuLinuxTolerance)
	if runtime.GOOS != "linux" {
		fmt.Printf("    ns/op %d over %d searches on %s/%s; Linux baseline %d ns/op (tolerance %.1fx): not compared (non-blocking)\n",
			nsPerOp, w.measure.ops, runtime.GOOS, runtime.GOARCH, w.baseNs, wssuLinuxTolerance)
		return nil
	}
	if nsPerOp > limit {
		return fmt.Errorf("ns/op %d is over the Linux baseline %d times %.1f", nsPerOp, w.baseNs, wssuLinuxTolerance)
	}
	fmt.Printf("    ns/op %d within the Linux baseline %d times %.1f\n", nsPerOp, w.baseNs, wssuLinuxTolerance)
	return nil
}

func InitializeScenario_independent_product_fixes_windows_search_speed_up(ctx *godog.ScenarioContext) {
	w := &wssuWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = wssuWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.cleanup()
		return c, nil
	})

	ctx.Step(`^the generated deepseek-harness tree in a temp dir$`, w.theGeneratedTree)
	ctx.Step(`^the first 250 matches of each probe pattern are timed through DirSource over corpus\.MinSamples searches$`, w.timeProbes)
	ctx.Step(`^each probe pattern returns its expected number of matching lines$`, w.expectedLines)
	ctx.Step(`^the p95 time to the 250th match is at most 3 s for each of the four probe patterns$`, w.p95WithinBudget)

	ctx.Step(`^the existing search contract cases written to a temp dir$`, w.theContractCases)
	ctx.Step(`^the changed source and walker and the os\.Root reference both search each probe pattern at limits 1, 250 and unlimited$`, w.searchProbesBoth)
	ctx.Step(`^the changed source and walker and the os\.Root reference both run every contract case$`, w.runContractCasesBoth)
	ctx.Step(`^files, lines and order are equal between the changed path and the reference$`, w.equalToReference)
	ctx.Step(`^the reference output hashes match the committed reference hashes$`, w.matchCommittedHashes)

	ctx.Step(`^the committed tree shape and seed$`, w.committedShape)
	ctx.Step(`^the generator writes the tree twice into two temp dirs$`, w.writeTwice)
	ctx.Step(`^both trees have the committed tree hash$`, w.committedTreeHash)
	ctx.Step(`^both trees hold exactly (\d+) files$`, w.exactFiles)

	ctx.Step(`^a fake in-memory DirSource whose listings complete out of order$`, w.fakeSource)
	ctx.Step(`^the walker lists it with the default read-ahead of 8$`, w.listDefault)
	ctx.Step(`^files are handed on in sorted walk order$`, w.sortedWalkOrder)
	ctx.Step(`^between (\d+) and (\d+) listings ran at once$`, w.listingsAtOnce)
	ctx.Step(`^every fake handle is released$`, w.handlesReleased)
	ctx.Step(`^the walker lists it again and is cancelled after (\d+) files$`, w.listAndCancel)
	ctx.Step(`^the search ends as aborted$`, w.endsAborted)
	ctx.Step(`^no file is handed on after the cancel$`, w.noFileAfterCancel)
	ctx.Step(`^no more listings begin after the cancel than the (\d+) in flight$`, w.lateListings)
	ctx.Step(`^the walk did not list the whole tree$`, w.notWholeTree)

	ctx.Step(`^the committed Linux baseline$`, w.linuxBaseline)
	ctx.Step(`^the mean ns/op is within the Linux baseline times its tolerance on a Linux gate host, reported non-blocking otherwise$`, w.linuxNoRegress)
}

func TestE2E_independent_product_fixes_windows_search_speed_up(t *testing.T) {
	t.Cleanup(func() {
		if wssuTree.dir != "" {
			os.RemoveAll(wssuTree.dir)
		}
	})
	suite := godog.TestSuite{
		Name:                "independent_product_fixes_windows_search_speed_up",
		ScenarioInitializer: InitializeScenario_independent_product_fixes_windows_search_speed_up,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"independent_product_fixes_windows_search_speed_up.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("windows search speed-up e2e scenarios failed")
	}
}
