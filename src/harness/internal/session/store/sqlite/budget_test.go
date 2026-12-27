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

const (
	budgetAppends = 1000
	budgetOpens   = 100
)

func p(d []time.Duration, q float64) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[int(float64(len(s)-1)*q)]
}

// memoryDir is where Linux mounts a file system held in memory. An open or a
// synced append there costs what the store itself takes, with no disk in it.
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

// openDiskWork makes the file work of opening a new store, without a store, in a
// new directory beside the home of the store at path, and returns its time: six
// files created, six synced pages, and the rollback journal removed.
func openDiskWork(t *testing.T, path string) time.Duration {
	dir, err := os.MkdirTemp(filepath.Dir(filepath.Dir(path)), "disk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Mkdir(filepath.Join(dir, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	page := make([]byte, 4096)
	start := time.Now()
	for _, file := range []struct {
		name  string
		syncs int
	}{
		{"db", 1},
		{filepath.Join("run", "instance.lock"), 0},
		{filepath.Join("run", "open.lock"), 0},
		{"db-journal", 2},
		{"db-wal", 3},
		{"db-shm", 0},
	} {
		f, err := os.Create(filepath.Join(dir, file.name))
		if err != nil {
			t.Fatal(err)
		}
		for range file.syncs {
			diskSync(t, f, page)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "db-journal")); err != nil {
		t.Fatal(err)
	}
	return time.Since(start)
}

// timedOpen returns how long opening the store at path took. The store is closed
// on return.
func timedOpen(path string) (time.Duration, error) {
	start := time.Now()
	s, err := sqlite.Open(bg, path)
	took := time.Since(start)
	if err != nil {
		return 0, err
	}
	return took, s.Close(bg)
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

// memoryAppends runs the appends, or one open, on a new store under dir, a memory
// file system.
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

// samples is 100 times: the median, and from the 90th on the slow tail.
func samples(median, tail time.Duration) []time.Duration {
	return append(slices.Repeat([]time.Duration{median}, 90), slices.Repeat([]time.Duration{tail}, 10)...)
}

func TestAppendBudgetTellsASlowDiskFromASlowStore(t *testing.T) {
	const ms = time.Millisecond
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

// openOverBudget reports whether the open p95 is over its budget for a reason the
// disk does not explain. Within the budget nothing else is read. disk is the time
// of the same file work without a store. It explains an excess only when all of
// these hold: the open p95 is at most four times the disk's; the median open is at
// most twice the disk's and a quarter of the budget; and, where memoryNeeded, the
// opens without a disk were measured and stay within a quarter of the budget at
// p95, so the store's own time has no slow tail. A system without a memory file
// system cannot see such a tail under four times the disk's p95 (DH-S-7).
func openOverBudget(opens, disk, memory []time.Duration, budget time.Duration, memoryNeeded bool) bool {
	if p(opens, .95) <= budget {
		return false
	}
	return p(opens, .95) > 4*p(disk, .95) || p(opens, .5) > 2*p(disk, .5)+budget/4 ||
		memoryNeeded && (len(memory) == 0 || p(memory, .95) > budget/4)
}

func TestOpenBudgetTellsASlowDiskFromASlowStore(t *testing.T) {
	const ms = time.Millisecond
	fast := samples(10*ms, 20*ms)
	for _, c := range []struct {
		name                string
		opens, disk, memory []time.Duration
		memoryNeeded, over  bool
	}{
		{"at the budget", samples(200*ms, 250*ms), samples(ms, 2*ms), nil, true, false},
		{"slow store on a fast disk", samples(30*ms, 300*ms), samples(20*ms, 40*ms), fast, true, true},
		{"slow disk", samples(60*ms, 700*ms), samples(50*ms, 600*ms), fast, true, false},
		{"slow disk, a system without a memory file system", samples(60*ms, 700*ms), samples(50*ms, 600*ms), nil, false, false},
		{"slow disk, no usable memory file system", samples(60*ms, 700*ms), samples(50*ms, 600*ms), nil, true, true},
		{"slow tail of the store on a slow disk", samples(60*ms, 700*ms), samples(50*ms, 600*ms), samples(10*ms, 500*ms), true, true},
		{"slower than the disk explains", samples(60*ms, 900*ms), samples(50*ms, 200*ms), fast, true, true},
		{"slow median on a slow disk", samples(180*ms, 700*ms), samples(50*ms, 600*ms), nil, false, true},
	} {
		if got := openOverBudget(c.opens, c.disk, c.memory, 250*ms, c.memoryNeeded); got != c.over {
			t.Errorf("%s: over budget = %v, want %v", c.name, got, c.over)
		}
	}
}

// memoryOpens times the budget's opens of new stores without a disk, one store at
// a time. unusable is memoryAppends', and then there are no times.
func memoryOpens() (times []time.Duration, unusable, err error) {
	for range budgetOpens {
		took, unusable, err := memoryAppends(memoryDir, roomIn, func(path string) ([]time.Duration, error) {
			d, err := timedOpen(path)
			return []time.Duration{d}, err
		})
		if unusable != nil || err != nil {
			return nil, unusable, err
		}
		times = append(times, took...)
	}
	return times, nil, nil
}

// TestBudgetStoreAppend measures the pinned driver (fact F-2): opening a new
// dsh.db (migrations included) and reopening it, and 1,000 single-event appends
// each followed by a flush, the append and the flush also timed apart. The file
// work of an open follows each new store without one, so the disk is timed over
// the same seconds; on Linux a plain synced write follows each append likewise,
// and the same opens and appends are then timed without a disk.
func TestBudgetStoreAppend(t *testing.T) {
	var open, openDisk, openMemory, reopen []time.Duration
	for range budgetOpens {
		path := dbPath(t)
		took, err := timedOpen(path)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, took)
		openDisk = append(openDisk, openDiskWork(t, path))
		if took, err = timedOpen(path); err != nil {
			t.Fatal(err)
		}
		reopen = append(reopen, took)
	}
	if runtime.GOOS == "linux" {
		var unusable, err error
		openMemory, unusable, err = memoryOpens()
		if err != nil {
			t.Fatalf("open (no disk): %v", err)
		}
		if unusable != nil {
			t.Logf("F-2 no memory file system for the opens: %v", unusable)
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
		{"open's disk work", openDisk},
		{"open (no disk)", openMemory},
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
	if openOverBudget(open, openDisk, openMemory, budgetOpenP95, runtime.GOOS == "linux") {
		t.Errorf("open p95 = %v, over its budget of %v", p(open, .95), budgetOpenP95)
	}
	if got := p(both, .95); got > budgetAppendFlushP95 {
		t.Errorf("append+flush p95 = %v, over its budget of %v", got, budgetAppendFlushP95)
	}
	if appendOverBudget(appendOnly, syncs, memory, budgetAppendP95) {
		t.Errorf("append p95 = %v, over its budget of %v", p(appendOnly, .95), budgetAppendP95)
	}
}
