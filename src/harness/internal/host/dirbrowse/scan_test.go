package dirbrowse_test

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// TC-06a: over 300 entries mixing files and directories, a window of 100 from
// offset 50 is 100 directories in case-folded order, with More set.
//
//dsh:test DH-T-HOST-25
func TestWindowIsBoundedAndSorted(t *testing.T) {
	fsys := fstest.MapFS{}
	var dirs []string
	for i := range 300 {
		name := fmt.Sprintf("Entry-%03d", (i*7919)%300) // not in name order
		if i%3 == 0 {
			name = strings.ToLower(name)
		}
		if i%4 == 3 {
			fsys["top/"+name+".txt"] = &fstest.MapFile{Data: []byte("x")}
			continue
		}
		fsys["top/"+name+"/keep"] = &fstest.MapFile{}
		dirs = append(dirs, name)
	}
	slices.SortFunc(dirs, func(a, b string) int {
		if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})

	got, more, err := dirbrowse.Scan(context.Background(), fsys, "top", dirbrowse.Window{Offset: 50, Limit: 100}.Bounded(1000))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 100 || !more {
		t.Fatalf("len = %d, more = %v; want 100 and true (%d directories)", len(got), more, len(dirs))
	}
	for i, e := range got {
		if e.Name != dirs[50+i] {
			t.Fatalf("entry %d = %q, want %q", i, e.Name, dirs[50+i])
		}
		if strings.HasSuffix(e.Name, ".txt") {
			t.Fatalf("entry %d is a file: %q", i, e.Name)
		}
	}

	// The last window has no More; an offset past the end is empty.
	tail, more, err := dirbrowse.Scan(context.Background(), fsys, "top", dirbrowse.Window{Offset: len(dirs) - 10, Limit: 100})
	if err != nil || len(tail) != 10 || more {
		t.Fatalf("tail = %d entries, more %v, err %v", len(tail), more, err)
	}
	if past, more, err := dirbrowse.Scan(context.Background(), fsys, "top", dirbrowse.Window{Offset: 1000, Limit: 5}); err != nil || len(past) != 0 || more {
		t.Fatalf("past the end = %v %v %v", past, more, err)
	}
}

// The window is bounded by the configured maximum, and a scan of a file, a missing
// path or under a cancelled context is refused.
//
//dsh:test DH-T-HOST-25
func TestWindowBoundsAndRefusals(t *testing.T) {
	if w := (dirbrowse.Window{Offset: -3, Limit: 5000}).Bounded(dirbrowse.Config{}.Max()); w.Offset != 0 || w.Limit != dirbrowse.DefaultMaxEntries {
		t.Errorf("bounded = %+v", w)
	}
	if w := (dirbrowse.Window{}).Bounded(dirbrowse.Config{MaxEntries: 20}.Max()); w.Limit != 20 {
		t.Errorf("zero limit bounded = %+v", w)
	}
	fsys := fstest.MapFS{"a/file.txt": &fstest.MapFile{}, "a/.hidden/x": &fstest.MapFile{}}
	w := dirbrowse.Window{Limit: 10}
	if got, _, err := dirbrowse.Scan(context.Background(), fsys, "a", w); err != nil || len(got) != 1 || !got[0].Hidden {
		t.Errorf("hidden entry = %+v %v", got, err)
	}
	if _, _, err := dirbrowse.Scan(context.Background(), fsys, "a/file.txt", w); herr.Kind(err) != dirbrowse.ReasonNotFound {
		t.Errorf("file: %v", err)
	}
	if _, _, err := dirbrowse.Scan(context.Background(), fsys, "missing", w); herr.Kind(err) != dirbrowse.ReasonNotFound {
		t.Errorf("missing: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := dirbrowse.Scan(ctx, fsys, "a", w); err == nil {
		t.Error("a cancelled scan succeeded")
	}
}

// A window whose end would overflow int is past every directory's end: Scan
// answers an empty page without panicking, still after checking the directory.
//
//dsh:test DH-T-HOST-25
func TestWindowNearMaxIntIsPastTheEnd(t *testing.T) {
	fsys := fstest.MapFS{"a/b/x": &fstest.MapFile{}, "a/c/x": &fstest.MapFile{}}
	for _, off := range []int{math.MaxInt, math.MaxInt - 10, math.MaxInt - 11} {
		w := dirbrowse.Window{Offset: off, Limit: 10}.Bounded(0)
		got, more, err := dirbrowse.Scan(context.Background(), fsys, "a", w)
		if err != nil || len(got) != 0 || more {
			t.Errorf("offset %d: %+v more=%v %v", off, got, more, err)
		}
		if _, _, err := dirbrowse.Scan(context.Background(), fsys, "missing", w); herr.Kind(err) != dirbrowse.ReasonNotFound {
			t.Errorf("offset %d, missing: %v", off, err)
		}
	}
	if e := (dirbrowse.Window{Offset: math.MaxInt, Limit: 10}).End(); e != math.MaxInt {
		t.Errorf("end = %d", e)
	}
}

// A window whose end saturates from a small offset and a math.MaxInt limit (which
// MaxEntries = math.MaxInt permits) still lists what the directory holds.
//
//dsh:test DH-T-HOST-25
func TestSaturatedEndListsTheDirectory(t *testing.T) {
	fsys := fstest.MapFS{"a/B/x": &fstest.MapFile{}, "a/c/x": &fstest.MapFile{}, "a/a/x": &fstest.MapFile{}, "a/f.txt": &fstest.MapFile{}}
	for _, tc := range []struct {
		off  int
		want []string
	}{{0, []string{"a", "B", "c"}}, {1, []string{"B", "c"}}, {3, nil}} {
		w := dirbrowse.Window{Offset: tc.off, Limit: math.MaxInt}.Bounded(math.MaxInt)
		if w.Limit != math.MaxInt || w.End() != math.MaxInt {
			t.Fatalf("window %+v end %d", w, w.End())
		}
		got, more, err := dirbrowse.Scan(context.Background(), fsys, "a", w)
		var names []string
		for _, e := range got {
			names = append(names, e.Name)
		}
		if err != nil || more || !slices.Equal(names, tc.want) {
			t.Errorf("offset %d: %v more=%v %v, want %v", tc.off, names, more, err, tc.want)
		}
	}
}
