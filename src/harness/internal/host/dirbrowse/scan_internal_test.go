package dirbrowse

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// The typed heap keeps the same window container/heap kept: fed shuffled
// candidates exactly as Scan's loop feeds them, it holds the first keep in
// sorted order, and its top is always the last of them.
func TestLargestKeepsTheFirstKeepCandidates(t *testing.T) {
	cmp := func(a, b candidate) int {
		switch {
		case before(a, b):
			return -1
		case before(b, a):
			return 1
		}
		return 0
	}
	var all []candidate
	for i := range 200 {
		name := fmt.Sprintf("Dir%03d", i)
		if i%3 == 0 {
			name = fmt.Sprintf("dir%03d", i)
		}
		all = append(all, candidate{name: name, key: FoldKey(name)})
	}
	want := slices.Clone(all)
	slices.SortFunc(want, cmp)
	for _, keep := range []int{1, 2, 7, 64, 199, 200, 250} {
		for seed := range uint64(5) {
			in := slices.Clone(all)
			r := rand.New(rand.NewPCG(seed, uint64(keep)))
			r.Shuffle(len(in), func(i, j int) { in[i], in[j] = in[j], in[i] })
			h := &largest{}
			for _, c := range in {
				if h.Len() < keep {
					h.push(c)
				} else if before(c, (*h)[0]) {
					(*h)[0] = c
					h.fixTop()
				}
				for i := 1; i < h.Len(); i++ {
					if h.Less(i, (i-1)/2) {
						t.Fatalf("keep %d seed %d: heap order broken at %d", keep, seed, i)
					}
				}
			}
			kept := slices.Clone([]candidate(*h))
			slices.SortFunc(kept, cmp)
			n := min(keep, len(want))
			if !slices.EqualFunc(kept, want[:n], func(a, b candidate) bool { return a.name == b.name }) {
				t.Fatalf("keep %d seed %d: kept %v, want the first %d sorted", keep, seed, kept, n)
			}
			if (*h)[0].name != want[n-1].name {
				t.Errorf("keep %d seed %d: top %q, want %q", keep, seed, (*h)[0].name, want[n-1].name)
			}
		}
	}
}
