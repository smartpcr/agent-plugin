package corpus

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The tree corpus (K18, DH-S-18.md:312): a deterministic file tree with the shape
// of the repository the Windows RIPGREP-1 probe missed its budget on, so the search
// budget can be measured on every machine without that checkout. A TreeShape holds
// the measured counts; WriteTree turns a shape and its seed into the same tree,
// byte for byte, wherever it runs.
//
// Histogram buckets named "bits" hold the values v with bits.Len(v) == bits: bucket
// 0 is the value 0 and bucket b > 0 the values 2^(b-1) to 2^b-1.

//go:embed testdata/deepseek-harness.shape.json
var deepseekHarnessShape []byte

// TreeShape is the measured shape of a source tree (architecture.md sec. 4.8).
type TreeShape struct {
	Source string `json:"source"`
	Seed   uint64 `json:"seed"`
	Files  int    `json:"files"` // regular files, the root .gitignore included
	Dirs   int    `json:"dirs"`  // directories below the root
	Lines  int    `json:"lines"` // text lines of the measured tree
	// Hidden is how much of the tree lies under directories whose name starts
	// with a dot, which a search without Hidden does not visit.
	Hidden struct {
		Dirs  int `json:"dirs"`
		Files int `json:"files"`
	} `json:"hidden"`
	// DepthHistogram counts the directories and the files at each depth: a name
	// with depth path components (a root file has depth 1).
	DepthHistogram []struct {
		Depth int `json:"depth"`
		Dirs  int `json:"dirs"`
		Files int `json:"files"`
	} `json:"depthHistogram"`
	// FanoutHistogram counts directories (the root included) by how many files
	// they hold directly, in bits buckets.
	FanoutHistogram []struct {
		Bits int `json:"bits"`
		Dirs int `json:"dirs"`
	} `json:"fanoutHistogram"`
	// Extensions is each extension's share of the files, as a count; Binary
	// files start with a NUL byte, so a search skips them after its sniff.
	Extensions []struct {
		Ext    string `json:"ext"`
		Files  int    `json:"files"`
		Binary bool   `json:"binary"`
	} `json:"extensions"`
	// SizeHistogram counts files by size in bytes, in bits buckets.
	SizeHistogram []struct {
		Bits  int `json:"bits"`
		Files int `json:"files"`
	} `json:"sizeHistogram"`
	// Patterns are the probe patterns: Regex (Go RE2) matches each of Lines, and
	// HitsPerMillionLines of the text lines are one of Lines.
	Patterns []ProbePattern `json:"patterns"`
	// Ignore is the root .gitignore, one line each.
	Ignore []string `json:"ignore"`
}

// ProbePattern is one probe search of the shape.
type ProbePattern struct {
	Pattern             string   `json:"pattern"` // as the probe wrote it
	Regex               string   `json:"regex"`   // as Grep takes it
	HitsPerMillionLines float64  `json:"hitsPerMillionLines"`
	Lines               []string `json:"lines"` // the matching lines the generator writes
}

// DeepseekHarness is the committed shape of the DH-S-18 probe repository
// (testdata/deepseek-harness.shape.json): 22,247 files.
func DeepseekHarness() (*TreeShape, error) { return ParseTreeShape(deepseekHarnessShape) }

// ReadTreeShape reads and checks a shape file.
func ReadTreeShape(path string) (*TreeShape, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseTreeShape(b)
}

// ParseTreeShape decodes a shape and checks that its histograms agree with its
// totals.
func ParseTreeShape(b []byte) (*TreeShape, error) {
	var s TreeShape
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("corpus: tree shape: %w", err)
	}
	var dirs, files, exts, sizes int
	for i, d := range s.DepthHistogram {
		if d.Depth != i+1 || d.Dirs < 0 || d.Files < 0 {
			return nil, fmt.Errorf("corpus: tree shape: depth histogram entry %d is not depth %d", i, i+1)
		}
		dirs += d.Dirs
		files += d.Files
	}
	for _, e := range s.Extensions {
		exts += e.Files
	}
	for _, z := range s.SizeHistogram {
		if z.Bits < 0 || z.Bits > 40 {
			return nil, fmt.Errorf("corpus: tree shape: size bucket %d", z.Bits)
		}
		sizes += z.Files
	}
	for _, f := range s.FanoutHistogram {
		if f.Bits < 0 || f.Bits > 40 || f.Dirs < 0 {
			return nil, fmt.Errorf("corpus: tree shape: fan-out bucket %d with %d directories", f.Bits, f.Dirs)
		}
	}
	switch {
	case s.Files < 1:
		return nil, errors.New("corpus: tree shape: no files")
	case dirs != s.Dirs:
		return nil, fmt.Errorf("corpus: tree shape: the depth histogram holds %d directories, want %d", dirs, s.Dirs)
	case files != s.Files || exts != s.Files || sizes != s.Files:
		return nil, fmt.Errorf("corpus: tree shape: depth, extension and size histograms hold %d, %d and %d files, want %d",
			files, exts, sizes, s.Files)
	case len(s.DepthHistogram) == 0 || s.DepthHistogram[0].Files == 0:
		return nil, errors.New("corpus: tree shape: no root file to hold the .gitignore")
	}
	for i, d := range s.DepthHistogram[1:] {
		if (d.Files > 0 || d.Dirs > 0) && s.DepthHistogram[i].Dirs == 0 {
			return nil, fmt.Errorf("corpus: tree shape: names at depth %d but no directory at depth %d", d.Depth, i+1)
		}
	}
	for _, p := range s.Patterns {
		if len(p.Lines) == 0 || p.HitsPerMillionLines < 0 {
			return nil, fmt.Errorf("corpus: tree shape: pattern %q has no lines", p.Pattern)
		}
	}
	return &s, nil
}

// Probes are the shape's probe patterns as Grep takes them.
func (s *TreeShape) Probes() []string {
	out := make([]string, len(s.Patterns))
	for i, p := range s.Patterns {
		out[i] = p.Regex
	}
	return out
}

// TreeStats is what WriteTree wrote.
type TreeStats struct {
	Files, Dirs             int
	HiddenFiles, HiddenDirs int // under a dot-named directory, or dot-named themselves
	Lines                   int
	Bytes                   int64
	// Hits and VisibleHits count, per pattern, the matching lines written, and
	// those outside every hidden name.
	Hits, VisibleHits []int
}

// rng is SplitMix64: its sequence is fixed by its seed alone, so no library change
// can change a generated tree.
type rng struct{ s uint64 }

func (r *rng) next() uint64 {
	r.s += 0x9e3779b97f4a7c15
	z := r.s
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return z ^ z>>31
}

func (r *rng) intn(n int) int { return int(r.next() % uint64(n)) }

// float is uniform in [0, 1).
func (r *rng) float() float64 { return float64(r.next()>>11) / (1 << 53) }

// inBucket is a value of bits bucket b.
func (r *rng) inBucket(b int) int64 {
	if b <= 0 {
		return 0
	}
	lo := int64(1) << (b - 1)
	return lo + int64(r.next()%uint64(lo))
}

// words are the filler text. None holds a probe pattern ("todo", "license",
// "nil", "foo", "bar", "baz"), and a part of a line that does not match cannot.
var words = strings.Fields(`const let value index count result buffer handle config option state
	event stream source target window record entry module export import async await
	string number object array length offset parse format render update create remove
	select filter reduce mapping params request response client server router session
	token cache store queue worker thread signal timer delay retry limit range scope
	frame layer panel button input output schema field table column query update path
	file folder child parent node tree graph edge weight score total error status`)

type treeDir struct {
	name   string
	parent int
	depth  int
	files  []int // indices into plan.files
	kids   []int
	hidden bool
	path   string
}

type treeFile struct {
	name   string
	dir    int
	size   int64
	binary bool
	path   string
}

type treePlan struct {
	shape *TreeShape
	dirs  []treeDir // dirs[0] is the root
	files []treeFile
}

// plan lays out every directory and file name and size, from the seed alone.
func plan(s *TreeShape) *treePlan {
	r := &rng{s: s.Seed}
	p := &treePlan{shape: s, dirs: []treeDir{{parent: -1}}}
	byDepth := [][]int{{0}}
	for _, d := range s.DepthHistogram {
		var level []int
		parents := byDepth[d.Depth-1]
		for range d.Dirs {
			par := parents[r.intn(len(parents))]
			i := len(p.dirs)
			name := words[r.intn(len(words))] + "-" + strconv.FormatInt(int64(i), 36)
			p.dirs = append(p.dirs, treeDir{name: name, parent: par, depth: d.Depth})
			p.dirs[par].kids = append(p.dirs[par].kids, i)
			level = append(level, i)
		}
		byDepth = append(byDepth, level)
	}

	// Extensions and sizes are dealt out exactly as measured, in seeded order.
	type kind struct {
		ext    string
		binary bool
	}
	var kinds []kind
	for _, e := range s.Extensions {
		for range e.Files {
			kinds = append(kinds, kind{e.Ext, e.Binary})
		}
	}
	var sizes []int
	for _, z := range s.SizeHistogram {
		for range z.Files {
			sizes = append(sizes, z.Bits)
		}
	}
	shuffle(r, kinds)
	shuffle(r, sizes)

	// Each directory draws a weight from the fan-out histogram; the files of a
	// depth go to the directories above them in proportion to it.
	var fan []int
	for _, f := range s.FanoutHistogram {
		for range f.Dirs {
			fan = append(fan, f.Bits)
		}
	}
	weight := make([]int64, len(p.dirs))
	for i := range weight {
		if len(fan) > 0 {
			weight[i] = r.inBucket(fan[r.intn(len(fan))])
		}
	}
	for _, d := range s.DepthHistogram {
		holders := byDepth[d.Depth-1]
		cum := make([]int64, len(holders))
		var total int64
		for i, h := range holders {
			total += weight[h]
			cum[i] = total
		}
		for range d.Files {
			var h int
			if total == 0 {
				h = holders[r.intn(len(holders))]
			} else {
				x := int64(r.next() % uint64(total))
				h = holders[sort.Search(len(cum), func(i int) bool { return cum[i] > x })]
			}
			i := len(p.files)
			k := kinds[i]
			name := words[r.intn(len(words))] + "-" + strconv.FormatInt(int64(i), 36) + k.ext
			p.files = append(p.files, treeFile{name: name, dir: h, size: r.inBucket(sizes[i]), binary: k.binary})
			p.dirs[h].files = append(p.dirs[h].files, i)
		}
	}
	// The first root file is the .gitignore.
	gi := p.dirs[0].files[0]
	p.files[gi].name, p.files[gi].binary = ".gitignore", false

	p.hide(r)
	for i := range p.dirs[1:] {
		d := &p.dirs[i+1]
		d.path = path(p.dirs[d.parent].path, d.name)
	}
	for i := range p.files {
		f := &p.files[i]
		f.path = path(p.dirs[f.dir].path, f.name)
	}
	return p
}

// hide dot-names whole subtrees, in seeded order, while their files fit the
// shape's hidden file count.
func (p *treePlan) hide(r *rng) {
	order := make([]int, len(p.dirs)-1)
	for i := range order {
		order[i] = i + 1
	}
	shuffle(r, order)
	want := p.shape.Hidden.Files
	got := 0
	for _, i := range order {
		if got >= want {
			return
		}
		if p.hiddenAbove(i) {
			continue
		}
		n := p.subtreeFiles(i)
		if n == 0 || got+n > want {
			continue
		}
		p.dirs[i].name = "." + p.dirs[i].name
		p.markHidden(i)
		got += n
	}
}

func (p *treePlan) hiddenAbove(i int) bool {
	for ; i >= 0; i = p.dirs[i].parent {
		if p.dirs[i].hidden {
			return true
		}
	}
	return false
}

func (p *treePlan) subtreeFiles(i int) int {
	n := len(p.dirs[i].files)
	for _, k := range p.dirs[i].kids {
		n += p.subtreeFiles(k)
	}
	return n
}

func (p *treePlan) markHidden(i int) {
	p.dirs[i].hidden = true
	for _, k := range p.dirs[i].kids {
		p.markHidden(k)
	}
}

func shuffle[T any](r *rng, s []T) {
	for i := len(s) - 1; i > 0; i-- {
		j := r.intn(i + 1)
		s[i], s[j] = s[j], s[i]
	}
}

func path(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// fileStats is what one file's content holds.
type fileStats struct {
	lines int
	bytes int64
	hits  []int
}

// content is file i's bytes, from the seed and i alone.
func (p *treePlan) content(i int) ([]byte, fileStats) {
	f := p.files[i]
	st := fileStats{hits: make([]int, len(p.shape.Patterns))}
	if i == p.dirs[0].files[0] {
		b := []byte(strings.Join(p.shape.Ignore, "\n") + "\n")
		st.lines = len(p.shape.Ignore)
		return b, st
	}
	r := &rng{s: p.shape.Seed ^ (uint64(i)+1)*0xd1b54a32d192ed03}
	r.next()
	buf := make([]byte, 0, f.size)
	if f.binary {
		for int64(len(buf)) < f.size {
			buf = append(buf, byte(r.next()))
		}
		if len(buf) > 0 {
			buf[min(len(buf)-1, 9)] = 0
		}
		return buf, st
	}
	var line []byte
	for int64(len(buf)) < f.size {
		line = line[:0]
		hit := -1
		u, acc := r.float(), 0.0
		for j, pat := range p.shape.Patterns {
			acc += pat.HitsPerMillionLines / 1e6
			if u < acc {
				hit = j
				break
			}
		}
		if hit >= 0 {
			pat := p.shape.Patterns[hit]
			line = append(line, pat.Lines[r.intn(len(pat.Lines))]...)
			if int64(len(buf)+len(line)+1) > f.size {
				hit, line = -1, line[:0]
			}
		}
		if hit < 0 {
			line = filler(r, line)
		}
		st.lines++
		if room := f.size - int64(len(buf)); int64(len(line)+1) > room {
			// The last line is cut to the size: a part of a filler line matches
			// no pattern, as the whole does not.
			buf = append(buf, line[:room]...)
			break
		}
		buf = append(append(buf, line...), '\n')
		if hit >= 0 {
			st.hits[hit]++
		}
	}
	return buf, st
}

// filler is a line of code-like text: one in ten is empty, the rest are indented
// words with an occasional call, block or statement end.
func filler(r *rng, line []byte) []byte {
	if r.intn(10) == 0 {
		return line
	}
	for range 2 * r.intn(4) {
		line = append(line, ' ')
	}
	n := 4 + r.intn(12)
	for k := range n {
		if k > 0 {
			line = append(line, ' ')
		}
		line = append(line, words[r.intn(len(words))]...)
		if r.intn(6) == 0 {
			line = append(line, "()"...)
		}
	}
	switch r.intn(4) {
	case 0:
		line = append(line, ';')
	case 1:
		line = append(line, " {"...)
	}
	return line
}

// WriteTree writes the tree of s into dir, which it creates when missing; dir
// should be empty. The same shape writes the same tree, byte for byte, whatever
// the machine (HashTree).
func WriteTree(dir string, s *TreeShape) (TreeStats, error) {
	p := plan(s)
	st := TreeStats{Hits: make([]int, len(s.Patterns)), VisibleHits: make([]int, len(s.Patterns))}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return st, err
	}
	for _, d := range p.dirs[1:] {
		if err := os.Mkdir(filepath.Join(dir, filepath.FromSlash(d.path)), 0o755); err != nil {
			return st, err
		}
		st.Dirs++
		if d.hidden {
			st.HiddenDirs++
		}
	}
	per := make([]fileStats, len(p.files))
	errs := make([]error, len(p.files))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				b, fst := p.content(i)
				fst.bytes = int64(len(b))
				per[i] = fst
				errs[i] = os.WriteFile(filepath.Join(dir, filepath.FromSlash(p.files[i].path)), b, 0o644)
			}
		})
	}
	for i := range p.files {
		next <- i
	}
	close(next)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return st, err
	}
	for i, f := range p.files {
		st.Files++
		st.Lines += per[i].lines
		st.Bytes += per[i].bytes
		hidden := p.dirs[f.dir].hidden || strings.HasPrefix(f.name, ".")
		if hidden {
			st.HiddenFiles++
		}
		for j, n := range per[i].hits {
			st.Hits[j] += n
			if !hidden {
				st.VisibleHits[j] += n
			}
		}
	}
	return st, nil
}

// HashTree is the SHA-256 of a tree's names and contents, and its file and
// directory counts: equal hashes are equal trees. Files are read in parallel (a
// virus scanner makes a fresh file's first serial read slow); the hash takes
// them in walk order.
func HashTree(dir string) (sum string, files, dirs int, err error) {
	type entry struct {
		rel string
		dir bool
		sum [sha256.Size]byte
		err error
	}
	var entries []*entry
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		entries = append(entries, &entry{rel: filepath.ToSlash(rel), dir: d.IsDir()})
		return nil
	})
	if err != nil {
		return "", 0, 0, err
	}
	next := make(chan *entry)
	var wg sync.WaitGroup
	for range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for e := range next {
				var b []byte
				if b, e.err = os.ReadFile(filepath.Join(dir, filepath.FromSlash(e.rel))); e.err == nil {
					e.sum = sha256.Sum256(b)
				}
			}
		})
	}
	for _, e := range entries {
		if !e.dir {
			next <- e
		}
	}
	close(next)
	wg.Wait()
	h := sha256.New()
	for _, e := range entries {
		if e.dir {
			dirs++
			fmt.Fprintf(h, "d %s\n", e.rel)
			continue
		}
		if e.err != nil {
			return "", files, dirs, e.err
		}
		files++
		fmt.Fprintf(h, "f %s %x\n", e.rel, e.sum)
	}
	return hex.EncodeToString(h.Sum(nil)), files, dirs, nil
}
