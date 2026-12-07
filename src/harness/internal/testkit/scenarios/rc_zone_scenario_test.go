//go:build scenario

package scenarios

import (
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// rcScheduleLayer mounts jobs.schedule (an optional component no shipped
// profile mounts; not firing) on the web host, with the launch disabled.
const rcScheduleLayer = "- insert:\n    - id: schedule\n      name: jobs.schedule\n" + s19NoOpen

// rcNoZoneDatabase fails unless the machine is the Given of DH-E-UTIL-3 and
// DH-E-JOBS-6: no ZONEINFO and no Go installation the product could borrow a
// zone database from. It runs on the clean VM (rcOnCleanVM), never the
// controller.
func rcNoZoneDatabase(t *testing.T) []string {
	t.Helper()
	if z := os.Getenv("ZONEINFO"); z != "" {
		t.Fatalf("ZONEINFO is set (%s); the scenario needs a machine with no zone database", z)
	}
	if g := os.Getenv("GOROOT"); g != "" {
		t.Fatalf("GOROOT is set (%s); the scenario needs a machine with no Go installation", g)
	}
	if p, err := exec.LookPath("go"); err == nil {
		t.Fatalf("a Go installation is on PATH (%s); the scenario needs a clean machine", p)
	}
	return []string{"ZONEINFO="}
}

// TestZoneRulesResolveWithoutZoneDatabase is the DH-E-UTIL-3 scenario
// (docs/harness/areas/util-test-support.md; DH-D-UTIL-11; authored and run in
// DH-S-48, 48.1).
//
// Given the released candidate on a clean Windows machine with no Go and no
// ZONEINFO, and an empty home,
// When the owner previews the cron rule `30 2 * * *` in America/New_York, the
// same wall time pinned to the next spring and autumn change dates and `30 1`
// pinned to the autumn date, and creates the rule,
// Then the rule is accepted; its occurrences equal the reference rules
// (time/tzdata); the spring date has no occurrence, the autumn date has one at
// 02:30 and `30 1` fires once at the earlier instant; the list shows the next
// run; and a diagnostic names the embedded zone data as the source.
// Cleanup: the schedule is deleted, the host stopped, the home removed by
// scenario.Run; the VM's run directory is removed by rcRemote.
//
// Inputs: DSH_BIN; DSH_CLEAN_VM_WIN, the VM the body runs on (rcOnCleanVM).
//
//dsh:scenario DH-E-UTIL-3
func TestZoneRulesResolveWithoutZoneDatabase(t *testing.T) {
	scenario.Run(t, "DH-E-UTIL-3", rcZoneNeeds(), func(s *scenario.S) {
		if !rcOnCleanVM(t, s, "TestZoneRulesResolveWithoutZoneDatabase") {
			return
		}
		env := rcNoZoneDatabase(t)
		loc, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Fatal(err)
		}
		r := startRC(t, s, s.Home, rcScheduleLayer, env...)
		now := time.Now()
		spring, autumn := rcChanges(loc, now)
		if spring.IsZero() || autumn.IsZero() {
			t.Fatal("the reference has no spring or autumn change for America/New_York")
		}
		rule := func(expr string) url.Values {
			return url.Values{"kind": {"cron"}, "expr": {expr}, "zone": {"America/New_York"}}
		}
		check := func(expr string, want []time.Time) []time.Time {
			t.Helper()
			got := rcPreview(t, r.c, rule(expr))
			if len(got) != len(want) {
				t.Errorf("%s: preview %v, reference %v", expr, got, want)
				return got
			}
			for i := range want {
				if !got[i].Equal(want[i]) {
					t.Errorf("%s: occurrence %d is %s, reference %s", expr, i, got[i].UTC(), want[i])
				}
			}
			return got
		}
		check("30 2 * * *", rcWall(loc, 2, 30, now, 3, nil))
		for _, c := range []struct {
			hh, on int
			date   time.Time
		}{{2, 0, spring}, {2, 1, autumn}, {1, 1, autumn}} {
			expr := "30 " + strconv.Itoa(c.hh) + " " + strconv.Itoa(c.date.Day()) + " " + strconv.Itoa(int(c.date.Month())) + " *"
			got := check(expr, rcWall(loc, c.hh, 30, now, 3, sameDay(c.date.Month(), c.date.Day())))
			y, m, d := c.date.Date()
			var on []time.Time
			for _, g := range got {
				if gy, gm, gd := g.In(loc).Date(); gy == y && gm == m && gd == d {
					on = append(on, g)
				}
			}
			if len(on) != c.on {
				t.Errorf("%s: the candidate has %d occurrences on %s, want %d", expr, len(on), c.date.Format("2006-01-02"), c.on)
			} else if c.hh == 1 && !on[0].Before(autumn) {
				t.Errorf("%s: the autumn occurrence %s is not the earlier instant (change at %s)", expr, on[0].UTC(), autumn.UTC())
			}
		}
		id, rev, list := rcSchedule(t, r.c, "util3", rule("30 2 * * *"))
		if next := rcWall(loc, 2, 30, time.Now(), 1, nil)[0].Format("2006-01-02 15:04 MST"); !strings.Contains(list, next) {
			t.Errorf("the list does not show the next run %s", next)
		}
		rcZoneSource(t, s, r, append([]string{"DSH_HOME=" + s.Home}, env...))
		rcUnschedule(t, r.c, id, rev)
	})
}

// TestZonedScheduleWithoutZoneDatabase is a second test of DH-E-JOBS-6
// (docs/harness/areas/jobs-schedule-goal-plan.md; DH-D-JOBS-4). It is not the
// scenario's test and carries no scenario directive: one test per ID, and the
// row is Stage 10.3's (implementation-plan Stage 9.6 and step 48.8;
// s48ChatScenarios), whose test is TestZonedScheduleOnCleanWindows. Its stage
// owner decides whether to remove it.
//
// Given the released candidate on a Windows machine with no Go and no
// ZONEINFO, and an empty home,
// When the owner creates a daily 02:15 schedule in Australia/Lord_Howe (a
// half-hour clock change) through the host's schedule route -- the candidate
// has no schedule command -- and reads it back with the list and `dsh status`,
// Then it is accepted; its next run equals the reference rule (time/tzdata)
// for that date; the status names the embedded zone data as the source.
// Cleanup: the schedule is deleted, the host stopped, the home removed by
// scenario.Run; the VM's run directory is removed by rcRemote.
//
// Inputs: DSH_BIN; DSH_CLEAN_VM_WIN, the VM the body runs on (rcOnCleanVM).
func TestZonedScheduleWithoutZoneDatabase(t *testing.T) {
	scenario.Run(t, "DH-E-JOBS-6", rcZoneNeeds(), func(s *scenario.S) {
		if !rcOnCleanVM(t, s, "TestZonedScheduleWithoutZoneDatabase") {
			return
		}
		env := rcNoZoneDatabase(t)
		loc, err := time.LoadLocation("Australia/Lord_Howe")
		if err != nil {
			t.Fatal(err)
		}
		r := startRC(t, s, s.Home, rcScheduleLayer, env...)
		rule := url.Values{"kind": {"daily"}, "clock": {"02:15"}, "zone": {"Australia/Lord_Howe"}}
		got := rcPreview(t, r.c, rule)
		if want := rcWall(loc, 2, 15, time.Now(), 1, nil); len(got) == 0 || !got[0].Equal(want[0]) {
			t.Errorf("the preview's first occurrence %v is not the reference %v", got, want)
		}
		id, rev, list := rcSchedule(t, r.c, "jobs6", rule)
		if next := rcWall(loc, 2, 15, time.Now(), 1, nil)[0].Format("2006-01-02 15:04 MST"); !strings.Contains(list, next) {
			t.Errorf("the list does not show the next run %s", next)
		}
		rcZoneSource(t, s, r, append([]string{"DSH_HOME=" + s.Home}, env...))
		rcUnschedule(t, r.c, id, rev)
	})
}
