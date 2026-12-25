package sqlite_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// The budgets of fact F-2 (DH-T-STORE-18, DH-ADR-TOOLCHAIN-14), compiled in so no
// environment can relax them. They were set from the first measured run
// (docs/stories/harness-DSH-M1/evidence/DH-S-7.md) with headroom for slower disks
// and the fsync cost of CI runners. The append budget is per operating system:
// a synced commit on a windows-latest runner's disk takes about 4 ms at the
// median, so Windows gets the same ~4x headroom over that lane's measured p95
// (DH-S-7, "Budgets"). It is chosen by runtime.GOOS, never by the environment.
const (
	budgetOpenP95            = 250 * time.Millisecond
	budgetAppendP95Default   = 10 * time.Millisecond
	budgetAppendP95OnWindows = 30 * time.Millisecond
	budgetAppendFlushP95     = 50 * time.Millisecond
)

// budgetAppendP95 is the append budget of this build's operating system.
var budgetAppendP95 = map[bool]time.Duration{false: budgetAppendP95Default, true: budgetAppendP95OnWindows}[runtime.GOOS == "windows"]

const budgetAppends = 1000

func p(d []time.Duration, q float64) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[int(float64(len(s)-1)*q)]
}

// memoryDir is where Linux mounts a file system held in memory. A synced append
// there costs what the store itself takes, with no disk in it.
const memoryDir = "/dev/shm"

// diskSync writes one page to f and syncs it: the least a synced append can
// cost on this disk.
func diskSync(t *testing.T, f *os.File, page []byte) time.Duration {
	start := time.Now()
	if _, err := f.Write(page); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	return time.Since(start)
}

// timedAppends makes the budget's single-event appends to a new store at path,
// each followed by a flush, and returns their times or the store's first error.
// after runs untimed after each flush. The store is closed on return.
func timedAppends(t *testing.T, path string, after func()) (appendOnly, flushOnly, both []time.Duration, err error) {
	s, err := sqlite.Open(bg, path)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() { err = errors.Join(err, s.Close(bg)) }()
	w, err := s.Create(bg, store.Header{ID: "budget"}, store.CreateOptions{})
	if err != nil {
		return nil, nil, nil, err
	}
	recs := make([]store.Record, budgetAppends)
	for i := range recs {
		recs[i] = call(t, store.Seq(i))
	}
	for i, rec := range recs {
		start := time.Now()
		if err := w.Append(bg, store.Batch{First: store.Seq(i), Records: []store.Record{rec}}); err != nil {
			return nil, nil, nil, err
		}
		mid := time.Now()
		if err := w.Flush(bg); err != nil {
			return nil, nil, nil, err
		}
		end := time.Now()
		appendOnly = append(appendOnly, mid.Sub(start))
		flushOnly = append(flushOnly, end.Sub(mid))
		both = append(both, end.Sub(start))
		after()
	}
	if err := w.Close(bg); err != nil {
		return nil, nil, nil, err
	}
	if sum, err := s.Stat(bg, "budget"); err != nil || sum.NextSeq != budgetAppends || sum.Durable != budgetAppends {
		return nil, nil, nil, fmt.Errorf("stat = %+v, %v", sum, err)
	}
	return appendOnly, flushOnly, both, nil
}

// memoryRoom is more than the store of the budget's appends ever takes, so a
// store that ran out of space leaves less than this even after it is closed.
const memoryRoom = 16 << 20

// roomIn reports why dir cannot take memoryRoom more bytes, nil when it can.
func roomIn(dir string) error {
	path := filepath.Join(dir, "room")
	defer os.Remove(path)
	return os.WriteFile(path, make([]byte, memoryRoom), 0o600)
}

// memoryAppends runs the appends on a new store under dir, a memory file system.
// unusable says why dir cannot hold that store: it is missing or not writable,
// or room finds it full before the appends or after they failed. A failure with
// room left is the store's own and is returned as err.
func memoryAppends(dir string, room func(dir string) error, run func(path string) ([]time.Duration, error)) (times []time.Duration, unusable, err error) {
	home, err := os.MkdirTemp(dir, "dsh-budget-")
	if err != nil {
		return nil, err, nil
	}
	defer os.RemoveAll(home)
	if full := room(home); full != nil {
		return nil, full, nil
	}
	if times, err = run(filepath.Join(home, "dsh.db")); err == nil {
		return times, nil, nil
	}
	if full := room(home); full != nil {
		return nil, errors.Join(full, err), nil
	}
	return nil, nil, err
}

func TestMemoryAppendsTellsAFullFileSystemFromAStoreError(t *testing.T) {
	storeErr := errors.New("append failed")
	for _, c := range []struct {
		name          string
		missing       bool
		room          []error // what each look for room finds
		run           error
		ran           bool
		unusable, err error
	}{
		{name: "usable", room: []error{nil}, ran: true},
		{name: "missing", missing: true, unusable: os.ErrNotExist},
		{name: "full before the store", room: []error{syscall.ENOSPC}, unusable: syscall.ENOSPC},
		{name: "full under the store", room: []error{nil, syscall.ENOSPC}, run: storeErr, ran: true, unusable: syscall.ENOSPC},
		{name: "store error with room left", room: []error{nil, nil}, run: storeErr, ran: true, err: storeErr},
	} {
		dir := t.TempDir()
		if c.missing {
			dir = filepath.Join(dir, "missing")
		}
		looks, ran := 0, false
		times, unusable, err := memoryAppends(dir, func(string) error {
			looks++
			return c.room[looks-1]
		}, func(string) ([]time.Duration, error) {
			ran = true
			if c.run != nil {
				return nil, c.run
			}
			return []time.Duration{time.Millisecond}, nil
		})
		if !errors.Is(unusable, c.unusable) || !errors.Is(err, c.err) || ran != c.ran || looks != len(c.room) {
			t.Errorf("%s: unusable = %v, err = %v, ran = %v, looks = %d", c.name, unusable, err, ran, looks)
		}
		if usable := c.unusable == nil && c.err == nil; (len(times) == 1) != usable {
			t.Errorf("%s: times = %v", c.name, times)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s: left %v behind", c.name, left)
		}
	}
}

// appendOverBudget reports whether the append p95 is over its budget for a
// reason the disk does not explain. Within the budget nothing else is read. An
// append budget is about four times the p95 of the disk it was set from
// (DH-S-7), so the disk explains an excess only when all of these hold: the
// same appends without a disk stay within a quarter of the budget at p95, so
// the store's own time has no slow tail; the excess is at most what the disk's
// sync p95 has over that quarter; and the median append costs one sync. Where
// no memory file system could be used, nothing explains an excess.
func appendOverBudget(appends, syncs, memory []time.Duration, budget time.Duration) bool {
	over := p(appends, .95) - budget
	if over <= 0 {
		return false
	}
	return len(memory) == 0 || p(memory, .95) > budget/4 ||
		over > p(syncs, .95)-budget/4 || p(appends, .5) > p(syncs, .5)*3/2
}

func TestAppendBudgetTellsASlowDiskFromASlowStore(t *testing.T) {
	const ms = time.Millisecond
	// 100 samples: the median, and from the 90th on the slow tail.
	samples := func(median, tail time.Duration) []time.Duration {
		return append(slices.Repeat([]time.Duration{median}, 90), slices.Repeat([]time.Duration{tail}, 10)...)
	}
	fast := samples(ms/5, ms/2)
	for _, c := range []struct {
		name                   string
		appends, syncs, memory []time.Duration
		over                   bool
	}{
		{"at the budget", samples(9*ms, 10*ms), samples(ms, 2*ms), nil, false},
		{"slow store on a fast disk", samples(2*ms, 11*ms), samples(2*ms, 2*ms), fast, true},
		{"slow disk", samples(6*ms, 18*ms), samples(5*ms, 16*ms), fast, false},
		{"slow tail of the store on a slow disk", samples(6*ms, 18*ms), samples(5*ms, 16*ms), samples(ms/5, 12*ms), true},
		{"slower than the slow disk explains", samples(6*ms, 24*ms), samples(5*ms, 16*ms), fast, true},
		{"two syncs on a slow disk", samples(10*ms, 20*ms), samples(5*ms, 16*ms), fast, true},
		{"no memory file system", samples(6*ms, 18*ms), samples(5*ms, 16*ms), nil, true},
	} {
		if got := appendOverBudget(c.appends, c.syncs, c.memory, 10*ms); got != c.over {
			t.Errorf("%s: over budget = %v, want %v", c.name, got, c.over)
		}
	}
}

// TestBudgetStoreAppend measures the pinned driver (fact F-2): opening a new
// dsh.db (migrations included) and reopening it, and 1,000 single-event appends
// each followed by a flush, the append and the flush also timed apart. On Linux
// a plain synced write follows each of them, so the disk is timed over the same
// seconds, and the same appends are then timed without a disk.
func TestBudgetStoreAppend(t *testing.T) {
	const opens = 20
	var open, reopen []time.Duration
	for range opens {
		path := dbPath(t)
		start := time.Now()
		s, err := sqlite.Open(bg, path)
		open = append(open, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(bg); err != nil {
			t.Fatal(err)
		}
		start = time.Now()
		s, err = sqlite.Open(bg, path)
		reopen = append(reopen, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(bg); err != nil {
			t.Fatal(err)
		}
	}

	var syncs, memory []time.Duration
	timeDisk := func() {}
	if runtime.GOOS == "linux" {
		disk, err := os.Create(filepath.Join(t.TempDir(), "disk"))
		if err != nil {
			t.Fatal(err)
		}
		defer disk.Close()
		page := make([]byte, 4096)
		timeDisk = func() { syncs = append(syncs, diskSync(t, disk, page)) }
	}
	appendOnly, flushOnly, both, err := timedAppends(t, dbPath(t), timeDisk)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		var unusable error
		memory, unusable, err = memoryAppends(memoryDir, roomIn, func(path string) ([]time.Duration, error) {
			d, _, _, err := timedAppends(t, path, func() {})
			return d, err
		})
		if err != nil {
			t.Fatalf("append (no disk): %v", err)
		}
		if unusable != nil {
			t.Logf("F-2 no memory file system: %v", unusable)
		}
	}

	// The figures for the evidence record.
	for _, m := range []struct {
		name string
		d    []time.Duration
	}{
		{"open (new, migrate)", open},
		{"open (existing)", reopen},
		{"append", appendOnly},
		{"flush", flushOnly},
		{"append+flush", both},
		{"disk sync", syncs},
		{"append (no disk)", memory},
	} {
		if len(m.d) == 0 {
			continue
		}
		t.Logf("F-2 %-20s n=%4d p50=%v p95=%v p99=%v max=%v", m.name, len(m.d), p(m.d, .5), p(m.d, .95), p(m.d, .99), p(m.d, 1))
	}
	// The test gate runs this under -race with every other package, to catch a
	// race in it; the budget gate runs it alone and uninstrumented, which is
	// where the budgets measure the real code and are enforced (QG-7).
	if raceEnabled {
		t.Log("F-2 budgets not asserted: race-instrumented build")
		return
	}
	for _, b := range []struct {
		name   string
		got    time.Duration
		budget time.Duration
	}{
		{"open p95", p(open, .95), budgetOpenP95},
		{"append+flush p95", p(both, .95), budgetAppendFlushP95},
	} {
		if b.got > b.budget {
			t.Errorf("%s = %v, over its budget of %v", b.name, b.got, b.budget)
		}
	}
	if appendOverBudget(appendOnly, syncs, memory, budgetAppendP95) {
		t.Errorf("append p95 = %v, over its budget of %v", p(appendOnly, .95), budgetAppendP95)
	}
}
