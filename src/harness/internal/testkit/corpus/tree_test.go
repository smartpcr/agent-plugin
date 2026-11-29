package corpus

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// deepseekHarnessTreeHash is HashTree of the tree the committed shape writes.
// A change to the shape or the generator that changes the tree must change it.
const deepseekHarnessTreeHash = "048c76fae160298ec7dd47747d85daa8532b53cef329333c1151da0e4045a227"

func TestWriteTreeDeterministic(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the 22,247-file tree twice")
	}
	s, err := DeepseekHarness()
	if err != nil {
		t.Fatal(err)
	}
	var first TreeStats
	for i := range 2 {
		dir := t.TempDir()
		st, err := WriteTree(dir, s)
		if err != nil {
			t.Fatal(err)
		}
		sum, files, dirs, err := HashTree(dir)
		if err != nil {
			t.Fatal(err)
		}
		if sum != deepseekHarnessTreeHash || files != 22247 || files != s.Files || dirs != s.Dirs || st.Files != files || st.Dirs != dirs {
			t.Fatalf("tree %d: hash %s, %d files, %d dirs (stats %d, %d); want %s, 22247 files, %d dirs",
				i, sum, files, dirs, st.Files, st.Dirs, deepseekHarnessTreeHash, s.Dirs)
		}
		if i == 0 {
			first = st
			checkHits(t, dir, s, st)
			continue
		}
		if st.Lines != first.Lines || st.Bytes != first.Bytes || !equalInts(st.Hits, first.Hits) {
			t.Fatalf("second tree stats %+v, first %+v", st, first)
		}
	}
}

// checkHits scans the text files with each probe regex: the matching lines must
// be the hits the generator says it wrote, so filler never matches by accident.
func checkHits(t *testing.T, dir string, s *TreeShape, st TreeStats) {
	t.Helper()
	res := make([]*regexp.Regexp, len(s.Patterns))
	for i, p := range s.Patterns {
		res[i] = regexp.MustCompile(p.Regex)
	}
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != ".gitignore" {
			paths = append(paths, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]int, len(res))
	var mu sync.Mutex
	var errs []error
	next := make(chan string)
	var wg sync.WaitGroup
	for range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			n := make([]int, len(res))
			for p := range next {
				b, err := os.ReadFile(p)
				if err == nil && bytes.IndexByte(b, 0) < 0 {
					sc := bufio.NewScanner(bytes.NewReader(b))
					sc.Buffer(nil, 1<<24)
					for sc.Scan() {
						for i, re := range res {
							if re.Match(sc.Bytes()) {
								n[i]++
							}
						}
					}
					err = sc.Err()
				}
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
			mu.Lock()
			for i := range n {
				got[i] += n[i]
			}
			mu.Unlock()
		})
	}
	for _, p := range paths {
		next <- p
	}
	close(next)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatal(errs[0])
	}
	if !equalInts(got, st.Hits) {
		t.Fatalf("regex scan finds %v matching lines, the generator wrote %v", got, st.Hits)
	}
	for i, n := range st.VisibleHits {
		if n == 0 {
			t.Errorf("pattern %q has no hit outside hidden names", s.Patterns[i].Regex)
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestParseTreeShapeRejects(t *testing.T) {
	good := `{"seed":1,"files":2,"dirs":1,
		"depthHistogram":[{"depth":1,"dirs":1,"files":1},{"depth":2,"dirs":0,"files":1}],
		"extensions":[{"ext":".go","files":2}],
		"sizeHistogram":[{"bits":10,"files":2}],
		"patterns":[{"pattern":"TODO","regex":"TODO","hitsPerMillionLines":10,"lines":["// TODO x"]}],
		"ignore":["bin/"]}`
	if _, err := ParseTreeShape([]byte(good)); err != nil {
		t.Fatalf("good shape: %v", err)
	}
	for name, bad := range map[string]string{
		"unknown field": strings.Replace(good, `"seed"`, `"sed"`, 1),
		"not json":      good[:20],
		"no files":      strings.NewReplacer(`"files":2,`, `"files":0,`, `"files":1}`, `"files":0}`, `".go","files":2`, `".go","files":0`, `"bits":10,"files":2`, `"bits":10,"files":0`).Replace(good),
		"dirs total":    strings.Replace(good, `"dirs":1,`, `"dirs":2,`, 1),
		"files total":   strings.Replace(good, `".go","files":2`, `".go","files":3`, 1),
		"depth order":   strings.Replace(good, `"depth":2`, `"depth":3`, 1),
		"size bucket":   strings.Replace(good, `"bits":10`, `"bits":41`, 1),
		"no root file":  strings.Replace(strings.Replace(good, `"depth":1,"dirs":1,"files":1`, `"depth":1,"dirs":1,"files":0`, 1), `"depth":2,"dirs":0,"files":1`, `"depth":2,"dirs":0,"files":2`, 1),
		"orphan depth":  strings.Replace(strings.Replace(good, `"dirs":1,"depthHistogram"`, `"dirs":0,"depthHistogram"`, 1), `"depth":1,"dirs":1`, `"depth":1,"dirs":0`, 1),
		"no lines":      strings.Replace(good, `"lines":["// TODO x"]`, `"lines":[]`, 1),
		"fan-out bits":  strings.Replace(good, `"extensions"`, `"fanoutHistogram":[{"bits":65,"dirs":1}],"extensions"`, 1),
		"fan-out neg":   strings.Replace(good, `"extensions"`, `"fanoutHistogram":[{"bits":-1,"dirs":1}],"extensions"`, 1),
		"fan-out dirs":  strings.Replace(good, `"extensions"`, `"fanoutHistogram":[{"bits":3,"dirs":-1}],"extensions"`, 1),
	} {
		if _, err := ParseTreeShape([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
