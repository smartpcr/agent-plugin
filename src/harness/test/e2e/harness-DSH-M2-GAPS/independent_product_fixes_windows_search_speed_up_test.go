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

// wssuRefSource is the reference Source: an os.Root, the body DirSource had
// before the Windows source (differential_test.go's rootSource). It records
// each listing, and how many ran at once.
type wssuRefSource struct {
	root   *os.Root
	busy   atomic.Int64
	most   atomic.Int64
	mu     sync.Mutex
	listed []string
}

func (s *wssuRefSource) ReadDir(name string) ([]fs.DirEntry, error) {
	n := s.busy.Add(1)
	defer s.busy.Add(-1)
	for m := s.most.Load(); n > m && !s.most.CompareAndSwap(m, n); m = s.most.Load() {
	}
	s.mu.Lock()
	s.listed = append(s.listed, name)
	s.mu.Unlock()
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (s *wssuRefSource) Open(name string) (io.ReadCloser, error) { return s.root.Open(name) }

var wssuVCS = map[string]bool{".git": true, ".svn": true, ".hg": true, ".bzr": true, ".jj": true, ".sl": true}

// wssuRef is the read-ahead-0 reference search, built outside the changed
// walker: it lists each directory only when it enters it, one at a time, takes
// names byte-wise sorted, skips VCS directories, hidden names (unless hidden)
// and ignored paths (search.Matcher, the listing's own ignore rules), and greps
// each file on its own through an os.Root source with the file as the search
// root, so no directory listing of the changed walker is involved.
type wssuRef struct {
	walkSrc *wssuRefSource
	fileSrc wssuFileSource // per-file greps; it never lists, so it adds no walk listing
	match   *search.Matcher
	entered []string
}

// wssuFileSource serves the reference's one-file searches: every name is a file
// root, so ReadDir fails at once and the search opens the file.
type wssuFileSource struct{ root *os.Root }

func (wssuFileSource) ReadDir(name string) ([]fs.DirEntry, error) {
	return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
}

func (s wssuFileSource) Open(name string) (io.ReadCloser, error) { return s.root.Open(name) }

func wssuNewRef(root *os.Root, match *search.Matcher) *wssuRef {
	return &wssuRef{walkSrc: &wssuRefSource{root: root}, fileSrc: wssuFileSource{root: root}, match: match}
}

// walk visits the files in walk order; visit returning false stops it.
func (r *wssuRef) walk(dir string, hidden bool, visit func(string) bool) (bool, error) {
	r.entered = append(r.entered, dir)
	entries, err := r.walkSrc.ReadDir(dir)
	if err != nil {
		return false, err
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, e := range entries {
		name, isDir := e.Name(), e.IsDir()
		if isDir && wssuVCS[name] || !hidden && strings.HasPrefix(name, ".") {
			continue
		}
		p := name
		if dir != "." {
			p = dir + "/" + name
		}
		ignored, err := r.match.Check(p, isDir)
		if err != nil {
			return false, err
		}
		if ignored {
			continue
		}
		if isDir {
			if more, err := r.walk(p, hidden, visit); err != nil || !more {
				return more, err
			}
			continue
		}
		if !visit(p) {
			return false, nil
		}
	}
	return true, nil
}

// grep is the reference search for pattern's first limit matching lines (-1:
// all of them).
func (r *wssuRef) grep(pattern string, limit int) ([]search.Match, error) {
	if limit < 0 {
		return r.grepAll(pattern)
	}
	var out []search.Match
	var gerr error
	_, err := r.walk(".", false, func(p string) bool {
		rem := -1
		if limit > 0 {
			rem = limit - len(out)
		}
		_, gerr = search.Local{Workers: 1}.Grep(context.Background(), search.GrepQuery{
			From: r.fileSrc, Root: p, Pattern: pattern, NoIgnore: true,
			Limits: search.Limits{MaxMatches: rem, MaxFiles: -1, MaxBytes: -1},
		}, func(m search.Match) bool { out = append(out, m); return true })
		return gerr == nil && (limit < 0 || len(out) < limit)
	})
	return out, errors.Join(err, gerr)
}

// grepAll is the unlimited reference search. The walk still lists one directory
// at a time and only on entry; with no limit nothing depends on a file's
// result, so the one-file greps run side by side and join in walk order.
func (r *wssuRef) grepAll(pattern string) ([]search.Match, error) {
	paths, err := r.files(false)
	if err != nil {
		return nil, err
	}
	per := make([][]search.Match, len(paths))
	errs := make([]error, len(paths))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(paths); i = int(next.Add(1) - 1) {
				_, errs[i] = search.Local{Workers: 1}.Grep(context.Background(), search.GrepQuery{
					From: r.fileSrc, Root: paths[i], Pattern: pattern, NoIgnore: true,
					Limits: search.Limits{MaxMatches: -1, MaxFiles: -1, MaxBytes: -1},
				}, func(m search.Match) bool { per[i] = append(per[i], m); return true })
			}
		})
	}
	wg.Wait()
	return slices.Concat(per...), errors.Join(errs...)
}

// files is the reference file listing.
func (r *wssuRef) files(hidden bool) ([]string, error) {
	var out []string
	_, err := r.walk(".", hidden, func(p string) bool { out = append(out, p); return true })
	return out, err
}

// serial reports whether the reference walk listed one directory at a time,
// exactly the directories it entered, in the order it entered them.
func (r *wssuRef) serial() error {
	if m := r.walkSrc.most.Load(); m != 1 {
		return fmt.Errorf("reference walk ran %d listings at once", m)
	}
	if !slices.Equal(r.walkSrc.listed, r.entered) {
		return fmt.Errorf("reference walk listed %d directories, entered %d: not each only on entry", len(r.walkSrc.listed), len(r.entered))
	}
	return nil
}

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

	cancelled      atomic.Bool
	completed      atomic.Int64 // listings returned
	consumedBefore atomic.Int64 // listings first read by the walker before the cancel
	consumedAfter  atomic.Int64 // ... and after it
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
		// The fake's own listing latency (the input the read-ahead walker is
		// measured against), not a wait for another goroutine or process.
		if d := s.delay(name); d > 0 {
			<-time.NewTimer(d).C
		}
	}
	entries, err := fs.ReadDir(s.fsys, name)
	if err != nil {
		return nil, err
	}
	s.completed.Add(1)
	l := &wssuListing{src: s}
	out := make([]fs.DirEntry, len(entries))
	for i, e := range entries {
		out[i] = wssuEntry{DirEntry: e, l: l}
	}
	return out, nil
}

// wssuListing is one returned listing. The walker consumes a listing when it
// reads its entries (to sort and filter them); the first such read is recorded
// as before or after the cancel.
type wssuListing struct {
	src  *wssuFake
	used atomic.Bool
}

func (l *wssuListing) touch() {
	if l.used.CompareAndSwap(false, true) {
		if l.src.cancelled.Load() {
			l.src.consumedAfter.Add(1)
		} else {
			l.src.consumedBefore.Add(1)
		}
	}
}

type wssuEntry struct {
	fs.DirEntry
	l *wssuListing
}

func (e wssuEntry) Name() string               { e.l.touch(); return e.DirEntry.Name() }
func (e wssuEntry) IsDir() bool                { e.l.touch(); return e.DirEntry.IsDir() }
func (e wssuEntry) Type() fs.FileMode          { e.l.touch(); return e.DirEntry.Type() }
func (e wssuEntry) Info() (fs.FileInfo, error) { e.l.touch(); return e.DirEntry.Info() }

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

	measure wssuMeasure
	baseNs  int64

	diffs     []string
	refHashes strings.Builder
	queries   int
	root      *os.Root
	match     *search.Matcher
	refs      []*wssuRef

	contractOut string
	contractErr error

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

// wssuCompare records a difference in files, lines or order between the changed
// path's matches and the reference's.
func (w *wssuWorld) wssuCompare(what string, got, want []search.Match, gotErr, wantErr error) {
	w.queries++
	switch {
	case gotErr != nil || wantErr != nil:
		w.diffs = append(w.diffs, fmt.Sprintf("%s: changed error %v, reference error %v", what, gotErr, wantErr))
	case !reflect.DeepEqual(got, want):
		i := 0
		for i < min(len(got), len(want)) && got[i] == want[i] {
			i++
		}
		w.diffs = append(w.diffs, fmt.Sprintf("%s: %d results, reference %d; first difference at %d", what, len(got), len(want), i))
	}
}

func (w *wssuWorld) searchProbesBoth() error {
	chg, err := search.OpenDir(w.dir)
	if err != nil {
		return err
	}
	defer chg.Close()
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		return err
	}
	w.cleanups = append(w.cleanups, func() { root.Close() })
	w.root = root
	w.match = search.NewMatcher(&wssuRefSource{root: root})
	type job struct {
		pattern         string
		limit           int
		ref             *wssuRef
		got, want       []search.Match
		gotErr, wantErr error
	}
	var jobs []*job
	byPattern := map[string][]*job{}
	for _, pattern := range w.shape.Probes() {
		for _, limit := range []int{1, 250, -1} {
			j := &job{pattern: pattern, limit: limit}
			jobs = append(jobs, j)
			byPattern[pattern] = append(byPattern[pattern], j)
		}
	}
	// The queries are independent and untimed: run them side by side (each
	// reference serial within itself) and compare in the committed order.
	gate := make(chan struct{}, max(2, runtime.GOMAXPROCS(0)))
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Go(func() {
			gate <- struct{}{}
			defer func() { <-gate }()
			_, j.gotErr = search.Local{}.Grep(context.Background(), search.GrepQuery{From: chg, Pattern: j.pattern,
				Limits: search.Limits{MaxMatches: j.limit, MaxFiles: -1, MaxBytes: -1}},
				func(m search.Match) bool { j.got = append(j.got, m); return true })
		})
	}
	for _, pj := range byPattern {
		full := pj[2]
		wg.Go(func() {
			gate <- struct{}{}
			full.ref = wssuNewRef(root, w.match)
			full.want, full.wantErr = full.ref.grep(full.pattern, -1)
			<-gate
			for _, j := range pj[:2] {
				if len(full.want) <= j.limit {
					// A search stopped at limit that never reaches it walks
					// the whole tree: it is the unlimited search, already run.
					j.ref, j.want, j.wantErr = full.ref, full.want, full.wantErr
					continue
				}
				wg.Go(func() {
					gate <- struct{}{}
					defer func() { <-gate }()
					j.ref = wssuNewRef(root, w.match)
					j.want, j.wantErr = j.ref.grep(j.pattern, j.limit)
				})
			}
		})
	}
	wg.Wait()
	for _, j := range jobs {
		w.wssuCompare(fmt.Sprintf("grep %q limit %d", j.pattern, j.limit), j.got, j.want, j.gotErr, j.wantErr)
		w.refs = append(w.refs, j.ref)
		// The hash line differential_test.go commits for the reference.
		h := sha256.New()
		for _, m := range j.want {
			fmt.Fprintf(h, "%s:%d:%s\n", m.Path, m.Line, m.Text)
		}
		fmt.Fprintf(&w.refHashes, "%q\t%d\t%d\t%x\n", j.pattern, j.limit, len(j.want), h.Sum(nil))
	}
	return nil
}

func (w *wssuWorld) listBoth() error {
	chg, err := search.OpenDir(w.dir)
	if err != nil {
		return err
	}
	defer chg.Close()
	for _, hidden := range []bool{false, true} {
		var got []search.Match
		_, gotErr := search.Local{}.Files(context.Background(), search.FilesQuery{From: chg, Hidden: hidden,
			Limits: search.Limits{MaxFiles: -1}}, func(p string) bool { got = append(got, search.Match{Path: p}); return true })
		ref := wssuNewRef(w.root, w.match)
		paths, wantErr := ref.files(hidden)
		want := make([]search.Match, len(paths))
		for i, p := range paths {
			want[i] = search.Match{Path: p}
		}
		w.wssuCompare(fmt.Sprintf("files hidden=%v", hidden), got, want, gotErr, wantErr)
		w.refs = append(w.refs, ref)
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

func (w *wssuWorld) referenceSerial() error {
	if len(w.refs) == 0 {
		return errors.New("no reference walk ran")
	}
	for i, r := range w.refs {
		if err := r.serial(); err != nil {
			return fmt.Errorf("reference %d: %w", i, err)
		}
	}
	return nil
}

// wssuContractTests are the search package's differential tests over the
// contract cases and fixtures, which compare DirSource and the read-ahead walk
// with the in-package reference Local{noReadAhead: true} (os.Root, read-ahead
// 0), plus the test that the reference option lists one directory at a time.
var wssuContractTests = []string{"TestDifferentialContractCases", "TestDifferentialContractFixtures", "TestReferenceOptionListsSerially"}

func (w *wssuWorld) runContractCases() error {
	gobin, err := exec.LookPath("go")
	if err != nil {
		gobin = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	cmd := exec.Command(gobin, "test", "-v", "-run", "^("+strings.Join(wssuContractTests, "|")+")$", "./internal/util/search")
	cmd.Dir = filepath.Join("..", "..", "..")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	w.contractOut, w.contractErr = string(out), err
	return nil
}

func (w *wssuWorld) contractCasesEqual() error {
	if w.contractErr != nil {
		return fmt.Errorf("contract cases against the read-ahead-0 reference: %v\n%s", w.contractErr, w.contractOut)
	}
	for _, name := range wssuContractTests {
		if !strings.Contains(w.contractOut, "--- PASS: "+name+" ") {
			return fmt.Errorf("%s did not pass:\n%s", name, w.contractOut)
		}
	}
	if strings.Contains(w.contractOut, "--- SKIP") || strings.Contains(w.contractOut, "--- FAIL") {
		return fmt.Errorf("a contract case skipped or failed:\n%s", w.contractOut)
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
	second, err := os.MkdirTemp("", "wssu-gen-")
	if err != nil {
		return err
	}
	w.cleanups = append(w.cleanups, func() { os.RemoveAll(second) })
	type tree struct {
		sum         string
		files, dirs int
		err         error
	}
	// Hash the first tree while the second is written: the two are independent.
	firstHash := make(chan tree, 1)
	go func() {
		var t tree
		t.sum, t.files, t.dirs, t.err = corpus.HashTree(first)
		firstHash <- t
	}()
	secondStats, werr := corpus.WriteTree(second, w.shape)
	var t2 tree
	if werr == nil {
		t2.sum, t2.files, t2.dirs, t2.err = corpus.HashTree(second)
	}
	t1 := <-firstHash
	if err := errors.Join(werr, t1.err, t2.err); err != nil {
		return err
	}
	for i, t := range []tree{t1, t2} {
		st := []corpus.TreeStats{firstStats, secondStats}[i]
		w.trees = append(w.trees, struct {
			sum          string
			files, dirs  int
			statsF, stDs int
		}{t.sum, t.files, t.dirs, st.Files, st.Dirs})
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
	var late atomic.Int64
	cancelled := &w.fake.cancelled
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
			// Marked before the cancel: a listing first read from here on is
			// one consumed after it.
			cancelled.Store(true)
			cancel()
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

func (w *wssuWorld) noListingConsumedAfterCancel() error {
	f := w.fake
	if f.consumedBefore.Load() == 0 {
		return errors.New("no listing was consumed before the cancel: the probe saw nothing")
	}
	if n := f.consumedAfter.Load(); n != 0 {
		return fmt.Errorf("%d listings consumed after the cancel (%d before, %d returned)", n, f.consumedBefore.Load(), f.completed.Load())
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

	ctx.Step(`^the changed source and walker and a read-ahead-0 os\.Root reference both search each probe pattern at limits 1, 250 and unlimited$`, w.searchProbesBoth)
	ctx.Step(`^the changed source and walker and the read-ahead-0 os\.Root reference both list the tree$`, w.listBoth)
	ctx.Step(`^files, lines and order are equal between the changed path and the reference$`, w.equalToReference)
	ctx.Step(`^the reference output hashes match the committed reference hashes$`, w.matchCommittedHashes)
	ctx.Step(`^the reference walk listed one directory at a time, each only when it entered it$`, w.referenceSerial)
	ctx.Step(`^the existing search contract cases run against the in-package reference Local with read-ahead 0$`, w.runContractCases)
	ctx.Step(`^every contract case gives the reference's files, lines and order through the changed source and walker$`, w.contractCasesEqual)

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
	ctx.Step(`^no listing is consumed after the cancel$`, w.noListingConsumedAfterCancel)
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
