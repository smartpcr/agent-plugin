package dirbrowse

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"path"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// chunk is how many entries Scan reads from the directory at a time.
const chunk = 256

// MaxOffset is the deepest offset Scan pages to. Sorting forces Scan to hold
// every entry before the window, so an unbounded offset would let any caller
// make it hold the whole directory.
const MaxOffset = 1 << 14

// Scan reads window w of the directories of dir in fsys, sorted by case-folded name
// (ties by the name itself). It keeps at most w.End()+1 entries (saturating at
// math.MaxInt) while it reads, and none when w.Offset is above MaxOffset, so memory
// follows the window and not the directory, and more reports a directory beyond the
// window. An offset above MaxOffset answers an empty page when the directory ends
// before it and is ReasonInvalid otherwise. Links and other non-plain entries count when they
// resolve to a directory inside fsys; broken, cyclic and escaping ones are skipped.
// The returned entries carry Name and Hidden; Path is the caller's to set. w must
// already be bounded (Window.Bounded). Cancelling ctx stops the scan.
func Scan(ctx context.Context, fsys fs.FS, dir string, w Window) (entries []Entry, more bool, err error) {
	if w.Limit <= 0 || w.Offset < 0 {
		return nil, false, herr.Newf(ReasonInvalid, "window %+v is not bounded", w)
	}
	f, err := fsys.Open(dir)
	if err != nil {
		return nil, false, Classify(err, dir)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, false, Classify(err, dir)
	} else if !st.IsDir() {
		return nil, false, herr.Newf(ReasonNotFound, "%s is not a directory", dir)
	}
	rd, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, false, herr.Newf(ReasonNotFound, "%s is not a directory", dir)
	}
	// keep is one past the window, to see whether more follows; it saturates at
	// math.MaxInt instead of wrapping. A saturated end says nothing about the
	// page, which the slicing below decides from what was actually read.
	end := w.End()
	keep := end
	if keep < math.MaxInt {
		keep++
	}
	// Past MaxOffset Scan keeps nothing and only counts, so it can still tell a page
	// past the end (empty) from one too deep to serve.
	deep := w.Offset > MaxOffset
	count := 0
	h := &largest{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		batch, rerr := rd.ReadDir(chunk)
		for _, d := range batch {
			c, ok := candidateOf(fsys, dir, d)
			if !ok {
				continue
			}
			count++
			if deep {
				continue
			}
			if h.Len() < keep {
				h.push(c)
			} else if before(c, (*h)[0]) {
				(*h)[0] = c
				h.fixTop()
			}
		}
		if errors.Is(rerr, io.EOF) || (rerr == nil && len(batch) == 0) {
			break
		}
		if rerr != nil {
			return nil, false, Classify(rerr, dir)
		}
	}
	if deep {
		if count <= w.Offset {
			return []Entry{}, false, nil
		}
		return nil, false, herr.Newf(ReasonInvalid, "offset %d is deeper than %d", w.Offset, MaxOffset)
	}
	kept := []candidate(*h)
	slices.SortFunc(kept, func(a, b candidate) int {
		if before(a, b) {
			return -1
		}
		if before(b, a) {
			return 1
		}
		return 0
	})
	more = len(kept) > end
	if w.Offset >= len(kept) {
		return []Entry{}, false, nil
	}
	kept = kept[w.Offset:min(len(kept), end)]
	entries = make([]Entry, 0, len(kept))
	for _, c := range kept {
		entries = append(entries, Entry{Name: c.name, Hidden: hidden(c.name, c.info, c.d)})
	}
	return entries, more, nil
}

// Classify maps a filesystem error on what to the browser's reasons.
func Classify(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return herr.Wrap(ReasonNotFound, err, what+" does not exist")
	case errors.Is(err, fs.ErrPermission):
		return herr.Wrap(ReasonDenied, err, what+" cannot be read")
	case errors.Is(err, fs.ErrExist):
		return herr.Wrap(ReasonExists, err, what+" already exists")
	}
	return err
}

// FoldKey is name as the window orders it.
func FoldKey(name string) string { return strings.ToLower(name) }

// candidate is one directory Scan may return.
type candidate struct {
	name, key string
	d         fs.DirEntry
	info      fs.FileInfo // set when the entry was resolved through Stat
}

func before(a, b candidate) bool {
	if a.key != b.key {
		return a.key < b.key
	}
	return a.name < b.name
}

// candidateOf is d when it is a directory, or resolves to one inside fsys.
func candidateOf(fsys fs.FS, dir string, d fs.DirEntry) (candidate, bool) {
	c := candidate{name: d.Name(), key: FoldKey(d.Name()), d: d}
	switch {
	case d.IsDir():
		return c, true
	case d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
		info, err := fs.Stat(fsys, path.Join(dir, d.Name()))
		if err != nil || !info.IsDir() {
			return candidate{}, false
		}
		c.info = info
		return c, true
	}
	return candidate{}, false
}

// largest is a max-heap of candidates: its top is the last of the kept window.
type largest []candidate

func (h largest) Len() int           { return len(h) }
func (h largest) Less(i, j int) bool { return before(h[j], h[i]) }
func (h largest) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }

// push adds c and sifts it up to its place.
func (h *largest) push(c candidate) {
	*h = append(*h, c)
	for i := len(*h) - 1; i > 0; {
		parent := (i - 1) / 2
		if !h.Less(i, parent) {
			break
		}
		h.Swap(i, parent)
		i = parent
	}
}

// fixTop sifts the top down after it was replaced.
func (h *largest) fixTop() {
	n := len(*h)
	for i := 0; ; {
		top, l, r := i, 2*i+1, 2*i+2
		if l < n && h.Less(l, top) {
			top = l
		}
		if r < n && h.Less(r, top) {
			top = r
		}
		if top == i {
			return
		}
		h.Swap(i, top)
		i = top
	}
}
