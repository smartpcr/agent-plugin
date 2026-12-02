package search

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// rootSource is the reference Source on every OS: the os.Root body DirSource had
// before the Windows source (and still has on other systems).
type rootSource struct{ root *os.Root }

func openReference(t *testing.T, dir string) *rootSource {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return &rootSource{root: r}
}

func (s *rootSource) ReadDir(name string) ([]fs.DirEntry, error) {
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (s *rootSource) Open(name string) (io.ReadCloser, error) { return s.root.Open(name) }

// reference is the walk and source the changed ones must agree with.
var reference = Local{noReadAhead: true}

// pair is the changed path (DirSource, read-ahead) and the reference over one
// directory.
type pair struct{ changed, ref Source }

func pairOf(t *testing.T, dir string) pair {
	t.Helper()
	src, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	return pair{src, openReference(t, dir)}
}

// grepBoth runs q through both and fails unless matches, summaries and errors are
// equal; it returns the reference matches.
func (p pair) grepBoth(t *testing.T, q GrepQuery) []Match {
	t.Helper()
	run := func(l Local, src Source) ([]Match, Summary, error) {
		q := q
		q.From = src
		var got []Match
		sum, err := l.Grep(context.Background(), q, func(m Match) bool { got = append(got, m); return true })
		return got, sum, err
	}
	got, gotSum, gotErr := run(Local{}, p.changed)
	want, wantSum, wantErr := run(reference, p.ref)
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || gotSum != wantSum {
		t.Fatalf("%+v: summary %+v, %v; reference %+v, %v", q, gotSum, gotErr, wantSum, wantErr)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v: %d matches differ from the reference's %d; first difference at %d", q, len(got), len(want), firstDiff(got, want))
	}
	return want
}

// filesBoth is grepBoth for Files.
func (p pair) filesBoth(t *testing.T, q FilesQuery) {
	t.Helper()
	run := func(l Local, src Source) ([]string, Summary, error) {
		q := q
		q.From = src
		var got []string
		sum, err := l.Files(context.Background(), q, func(s string) bool { got = append(got, s); return true })
		return got, sum, err
	}
	got, gotSum, gotErr := run(Local{}, p.changed)
	want, wantSum, wantErr := run(reference, p.ref)
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || gotSum != wantSum || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v: %q %+v %v; reference %q %+v %v", q, got, gotSum, gotErr, want, wantSum, wantErr)
	}
}

func firstDiff(a, b []Match) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// TestDifferentialGeneratedTree (INV-G5): on the generated deepseek-harness tree,
// for every probe pattern at limits 1, 250 and unlimited, the Windows source and
// the read-ahead walk return the files, lines and order of the reference
// (os.Root, readAhead 0), and the reference output hashes equal the committed
// ones.
func TestDifferentialGeneratedTree(t *testing.T) {
	dir, shape, _ := generatedTree(t)
	p := pairOf(t, dir)
	limits := []int{1, 250, -1}
	if raceEnabled {
		// Each search under -race reads the tree many times slower: the test
		// gate's -race run searches to the first match only, for races; the
		// coverage and budget runs (uninstrumented by -race) compare every limit
		// with the reference and the committed hashes.
		limits = limits[:1]
	}
	var hashes strings.Builder
	for _, pattern := range shape.Probes() {
		for _, limit := range limits {
			want := p.grepBoth(t, GrepQuery{Pattern: pattern, Limits: Limits{MaxMatches: limit, MaxFiles: -1, MaxBytes: -1}})
			h := sha256.New()
			for _, m := range want {
				fmt.Fprintf(h, "%s:%d:%s\n", m.Path, m.Line, m.Text)
			}
			fmt.Fprintf(&hashes, "%q\t%d\t%d\t%x\n", pattern, limit, len(want), h.Sum(nil))
		}
	}
	if raceEnabled {
		b, err := os.ReadFile(filepath.Join("testdata", "differential-hashes.golden"))
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(hashes.String()) {
			if !strings.Contains(string(b), line) {
				t.Errorf("reference output %q is not in the committed hashes", line)
			}
		}
		return
	}
	golden.Assert(t, "differential-hashes", hashes.String())
	for _, q := range []FilesQuery{
		{Limits: Limits{MaxFiles: -1}},
		{Hidden: true, Limits: Limits{MaxFiles: -1}},
		{Pattern: "**/*.go", Limits: Limits{MaxFiles: -1}},
		{Order: ByTime, Limits: Limits{MaxMatches: 50, MaxFiles: -1}},
	} {
		p.filesBoth(t, q)
	}
}

// TestDifferentialContractCases: the search contract cases (ignore files,
// hidden and VCS directories, include globs, roots, offsets, outputs and
// bounds) give the reference's results through the changed source and walk.
func TestDifferentialContractCases(t *testing.T) {
	dir := t.TempDir()
	files := maps.Clone(fixture)
	for i := range 40 {
		files[fmt.Sprintf("deep/d%02d/e/f/n%02d.txt", i%7, i)] = strings.Repeat("needle\nhay\n", i%5+1)
	}
	for name, body := range files {
		f := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Links exercise the reparse-point fallback to os.Root on Windows.
	dirLink := link(filepath.Join(dir, "deep", "d01"), filepath.Join(dir, "linkdir"), true)
	fileLink := link(filepath.Join(dir, "README.md"), filepath.Join(dir, "linkfile.md"), false)
	t.Logf("directory link: %s; file link: %s (%s)", dirLink, fileLink, runtime.GOOS)
	p := pairOf(t, dir)
	for _, q := range []GrepQuery{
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
		{Pattern: "needle", Offset: 5, Limits: Limits{MaxMatches: 7}},
		{Pattern: "needle", Output: OutputFiles},
		{Pattern: "needle", Output: OutputCounts},
		{Pattern: "needle", Limits: Limits{MaxFiles: 9}},
		{Pattern: "needle", Limits: Limits{MaxBytes: 60}},
		{Pattern: "needle", Limits: Limits{MaxMatches: 1}},
	} {
		p.grepBoth(t, q)
	}
	for _, q := range []FilesQuery{
		{},
		{Hidden: true},
		{NoIgnore: true},
		{Exclude: []string{"d0[24]", "*.md"}},
		{Pattern: "src/**/*.go"},
		{Pattern: "*.txt", Root: "deep"},
		{Root: "linkdir"},
		{Root: "linkfile.md"},
		{Order: ByTime},
		{Offset: 3, Limits: Limits{MaxMatches: 4}},
		{Sample: true, Limits: Limits{MaxMatches: 5}},
		{Limits: Limits{MaxFiles: 6}},
	} {
		p.filesBoth(t, q)
	}
	for _, name := range []string{".", "deep", "deep/d01/e", "linkdir", "missing", "src/main.go", "deep/../src", `src\build`, "CON", "docs."} {
		got, gerr := p.changed.ReadDir(name)
		want, werr := p.ref.ReadDir(name)
		if (gerr == nil) != (werr == nil) || entryNames(got) != entryNames(want) {
			t.Errorf("ReadDir(%q) = %s, %v; reference %s, %v", name, entryNames(got), gerr, entryNames(want), werr)
		}
	}
}

// link makes name a symbolic link to target, or on Windows without the symlink
// privilege a directory junction, and says which it made.
func link(target, name string, dir bool) string {
	if err := os.Symlink(target, name); err == nil {
		return "symlink"
	}
	if runtime.GOOS == "windows" && dir {
		if exec.Command("cmd", "/c", "mklink", "/J", name, target).Run() == nil {
			return "junction"
		}
	}
	return "none"
}

// entryNames is a listing as sorted "name type" pairs.
func entryNames(es []fs.DirEntry) string {
	var out []string
	for _, e := range es {
		out = append(out, fmt.Sprintf("%s %v %v", e.Name(), e.IsDir(), e.Type()))
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

// writeFiles writes files into a new temporary directory and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		f := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// wrap is p with each side passed through w.
func (p pair) wrap(w func(Source) Source) pair { return pair{w(p.changed), w(p.ref)} }

// TestDifferentialContractFixtures runs the fixtures of the other search
// contract tests through both paths: the ignore-rule table, unreadable and
// oversized ignore files, long lines, the byte budget under out-of-order
// scheduling, and cancellation once the walk is done.
func TestDifferentialContractFixtures(t *testing.T) {
	t.Run("ignore rules", func(t *testing.T) {
		for _, c := range ignoreRuleCases {
			p := pairOf(t, writeFiles(t, c.files))
			p.filesBoth(t, FilesQuery{})
			p.filesBoth(t, FilesQuery{Hidden: true})
			p.grepBoth(t, GrepQuery{Pattern: "^"})
		}
	})
	t.Run("ignore file failures", func(t *testing.T) {
		files := withIgnore(map[string]string{"keep.txt": "k\n", "build/out.txt": "o\n", "sub/a.txt": "a\n"})
		unreadable := pairOf(t, writeFiles(t, files)).wrap(func(s Source) Source {
			return failing{s, map[string]bool{".gitignore": true}}
		})
		files["sub/.gitignore"] = strings.Repeat("# padding\n", maxIgnoreSize/10+1) + "a.txt\n"
		oversized := pairOf(t, writeFiles(t, files))
		for _, p := range []pair{unreadable, oversized} {
			p.filesBoth(t, FilesQuery{})
			p.grepBoth(t, GrepQuery{Pattern: "."})
		}
	})
	t.Run("long line", func(t *testing.T) {
		big := strings.Repeat("a", maxScanLine+10)
		p := pairOf(t, writeFiles(t, map[string]string{"beyond": big + "needle\nshort needle\n", "anchor": big + "b\n"}))
		for _, q := range []GrepQuery{{Pattern: "needle"}, {Pattern: "a$"}, {Pattern: "needle", Root: "beyond"}, {Pattern: "needle", Limits: Limits{MaxBytes: maxScanLine / 2}}} {
			p.grepBoth(t, q)
		}
	})
	t.Run("byte budget", func(t *testing.T) {
		files := map[string]string{}
		for _, name := range []string{"a", "b", "c", "d", "e"} {
			files[name] = strings.Repeat("hay\n", 15) + strings.Repeat("needle "+name+"\n", 5)
		}
		base := pairOf(t, writeFiles(t, files))
		for _, output := range []Output{OutputLines, OutputCounts, OutputFiles} {
			p := base.wrap(func(s Source) Source { return &lagging{Source: s, first: "a", others: 4, go_: make(chan struct{})} })
			p.grepBoth(t, GrepQuery{Pattern: "needle", Output: output, Limits: Limits{MaxBytes: 250}})
		}
	})
	t.Run("cancel after walk", func(t *testing.T) {
		p := pairOf(t, writeFiles(t, map[string]string{"a.txt": "needle\n"}))
		run := func(l Local, src Source) string {
			s := &stalled{Source: src, opened: make(chan struct{}), release: make(chan struct{}, 1)}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type out struct {
				sum Summary
				err error
			}
			done := make(chan out, 1)
			released := make(chan struct{})
			t.Cleanup(func() {
				cancel()
				select {
				case <-released:
				case <-time.After(5 * time.Second):
					t.Error("goroutine not released")
				}
			})
			go func() {
				defer close(released)
				l.Workers = 1
				sum, err := l.Grep(ctx, GrepQuery{From: s, Pattern: "needle"}, func(Match) bool { return true })
				done <- out{sum, err}
			}()
			<-s.opened
			cancel()
			s.release <- struct{}{}
			got := <-done
			return fmt.Sprintf("%+v %v", got.sum, got.err)
		}
		if got, want := run(Local{}, p.changed), run(reference, p.ref); got != want {
			t.Fatalf("cancelled: %s; reference %s", got, want)
		}
	})
}
