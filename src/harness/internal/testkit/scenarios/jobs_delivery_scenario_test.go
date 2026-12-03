//go:build scenario

package scenarios

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// jobs2WakeCap is the wake cap the scenario's layer gives jobs.schedule: the
// survivor must deliver within two of them of the deliverer's death.
const jobs2WakeCap = 5 * time.Second

// jobs2CrashEnv arms, in a testhook build, the fault that stops the firing
// goroutine after the durable send and before its receipt, holding the claim
// (schedule.CrashAfterSendEnv; the scenario imports no product package).
const jobs2CrashEnv = "DSH_TESTHOOK_SCHEDULE_CRASH_AFTER_SEND"

// jobs2Listing is the home's schedules and delivery rows as text, for the
// before-and-after record.
type jobs2Listing struct {
	schedules  []string
	deliveries []string
	claim      string
	rows       int
}

// listJobs2 reads the schedule tables of the home's database read-only.
func listJobs2(t *testing.T, ctx context.Context, home string) jobs2Listing {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(home, "dsh.db"))+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var l jobs2Listing
	rows, err := db.QueryContext(ctx, `SELECT id, status, target_session, claim_instance, claim_epoch FROM schedules ORDER BY id`)
	if err != nil {
		t.Fatalf("listing schedules: %v", err)
	}
	for rows.Next() {
		var id, status, target, claim string
		var epoch int64
		if err := rows.Scan(&id, &status, &target, &claim, &epoch); err != nil {
			t.Fatal(err)
		}
		l.claim = claim
		l.schedules = append(l.schedules, fmt.Sprintf("%s status=%s target=%s claim=%q epoch=%d", id, status, target, claim, epoch))
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, `SELECT schedule_id, occurrence, message_id, state FROM schedule_deliveries ORDER BY delivered_at`)
	if err != nil {
		t.Fatalf("listing deliveries: %v", err)
	}
	for rows.Next() {
		var id, occ, msg, state string
		if err := rows.Scan(&id, &occ, &msg, &state); err != nil {
			t.Fatal(err)
		}
		l.deliveries = append(l.deliveries, fmt.Sprintf("%s %s %s %s", id, occ, msg, state))
	}
	rows.Close()
	l.rows = len(l.deliveries)
	return l
}

func (l jobs2Listing) String() string {
	return fmt.Sprintf("schedules: %q; deliveries: %q", l.schedules, l.deliveries)
}

// jobs2Splice is the part of an agent/inbox/spliced payload the fold reads.
type jobs2Splice struct {
	List     string `json:"list"`
	Position int    `json:"position"`
	Removed  int    `json:"removed"`
	Inserted []struct {
		ID string `json:"id"`
	} `json:"inserted"`
	Outcome *struct {
		Kind  string `json:"kind"`
		Cause string `json:"cause"`
	} `json:"outcome"`
}

// scheduledAdmissions folds the inbox splices of evs into the scheduled
// messages ("sch:" ids) the inbox admitted, one entry per admission, and the
// seq of the first: an insert of an id a rouse or revision just discarded is
// that message moving under its id, not a new admission.
func scheduledAdmissions(t *testing.T, evs []protocol.Event) (ids []string, first int64) {
	t.Helper()
	first = -1
	lists := map[string][]string{}
	moving := map[string]bool{}
	for _, e := range ofType(evs, "agent/inbox/spliced") {
		var s jobs2Splice
		decode(t, e, &s)
		l := lists[s.List]
		pos := min(s.Position, len(l))
		end := min(pos+s.Removed, len(l))
		if o := s.Outcome; o != nil && o.Kind == "discarded" && (o.Cause == "roused" || o.Cause == "revised") {
			for _, m := range l[pos:end] {
				moving[m] = true
			}
		}
		var in []string
		for _, m := range s.Inserted {
			in = append(in, m.ID)
			if moving[m.ID] {
				delete(moving, m.ID)
			} else if strings.HasPrefix(m.ID, "sch:") {
				ids = append(ids, m.ID)
				if first < 0 {
					first = e.Seq
				}
			}
		}
		lists[s.List] = slices.Concat(l[:pos], in, l[end:])
	}
	return ids, first
}

// TestScheduleSurvivesTheDeathOfItsDeliverer is the DH-E-JOBS-2 scenario
// (harness:DSH-M4 e2e-scenarios.md Phase 7; TC-16, INV-4; guarded batch 30.8):
// a schedule occurrence produces one message and one delivery row across the
// death of the process that sent it.
//
// Given two dsh SDK hosts, A and B, on one ext4 scratch home, built with the
// testhook tag, each mounting jobs.schedule (fire, wake cap jobs2WakeCap) and
// tool.schedule on the signed-in route, A armed to stop after its send; and
// session T on A, whose real model creates a one-shot schedule targeting T;
// When the occurrence fires, A (T's holder) claims and sends, and A is killed
// with SIGKILL after the send and before its receipt;
// Then B delivers within two wake caps of A's death; T's log holds exactly one
// scheduled message and the store one delivery row; T's sequence numbers have
// no gap; and the real model's reply to the message is recorded. The schedule
// tables are listed before the fire, after the crash and after the delivery.
//
// Inputs: DSH_SCENARIO_JOBS2_LAYER, a layer template file over {route}, {model}
// and {wakecap} (nanoseconds) that makes the client route a new session's route
// and mounts jobs.schedule with fire and that wake cap, and tool.schedule.
//
//dsh:scenario DH-E-JOBS-2
func TestScheduleSurvivesTheDeathOfItsDeliverer(t *testing.T) {
	scenario.Run(t, "DH-E-JOBS-2", scenario.Needs{
		OS: []string{"linux"}, Deadline: 40 * time.Minute, Env: []string{"DSH_SCENARIO_JOBS2_LAYER"},
	}, func(s *scenario.S) {
		ctx := s.Context()
		bin := scenario.BinTagged(t, "testhook")
		r := claudeCodeRoute
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_JOBS2_LAYER", "an sdk layer mounting jobs.schedule (fire) and tool.schedule on the signed-in route",
			map[string]string{"route": r.ID, "model": r.model(t), "wakecap": strconv.FormatInt(int64(jobs2WakeCap), 10)}))
		args := []string{"--home", s.Home, "--layer", layer}
		a := startSDK(t, bin, []string{jobs2CrashEnv + "=1"}, args)
		b := startSDK(t, bin, nil, args)

		tid := a.create(t, nil)
		a.keepExport(t, tid)
		due := time.Now().UTC().Add(90 * time.Second).Truncate(time.Second)
		rule := "DTSTART:" + due.Format("20060102T150405Z") + "\nRRULE:FREQ=DAILY;COUNT=1"
		task := fmt.Sprintf("Call the schedule_create tool once with title %q, prompt %q, target %q and rrule exactly %q. Then answer done.",
			"jobs2", "Reply with the single word pong.", "this_session", rule)
		run := a.awaitRun(t, tid, a.prompt(t, tid, task), 10*time.Minute)
		t.Logf("evidence: DH-E-JOBS-2 the schedule-creating turn of %s finished %s: %q", tid, run.FinishReason, run.FinalResponse)
		before := listJobs2(t, ctx, s.Home)
		t.Logf("evidence: DH-E-JOBS-2 listing before the fire: %s", before)
		if len(before.schedules) != 1 || !strings.Contains(before.schedules[0], "target="+tid) || before.rows != 0 {
			t.Fatalf("the model did not leave one schedule on %s and no delivery: %s", tid, before)
		}

		// A holds T, so it claims; B leaves a held target's row due.
		bound := time.Until(due) + 5*time.Minute
		if !pollUntil(bound, 200*time.Millisecond, func() bool {
			return strings.Contains(a.Stderr.String(), "schedule: testhook crash after send")
		}) {
			t.Fatalf("A never reached its send within %s:\n%s", bound, a.Stderr.String())
		}
		if err := a.Process.Kill(); err != nil {
			t.Fatalf("killing A: %v", err)
		}
		select {
		case <-a.Process.Exited():
		case <-time.After(time.Minute):
			t.Fatal("A outlived its SIGKILL")
		}
		died := time.Now()
		crashed := listJobs2(t, ctx, s.Home)
		t.Logf("evidence: DH-E-JOBS-2 listing after A's death: %s", crashed)
		if crashed.rows != 0 || crashed.claim == "" {
			t.Fatalf("after the crash: want no delivery row and A's claim: %s", crashed)
		}

		var after jobs2Listing
		if !pollUntil(2*jobs2WakeCap, 100*time.Millisecond, func() bool {
			after = listJobs2(t, ctx, s.Home)
			return after.rows == 1 && after.claim == ""
		}) {
			t.Fatalf("B did not deliver within two wake caps (%s) of A's death: %s\nB:\n%s", 2*jobs2WakeCap, after, b.Stderr.String())
		}
		t.Logf("evidence: DH-E-JOBS-2 B delivered %s after A's death; listing after: %s", time.Since(died).Round(time.Millisecond), after)

		var evs []protocol.Event
		var sent []string
		var first int64
		replied := func() bool {
			evs = b.history(t, tid)
			sent, first = scheduledAdmissions(t, evs)
			for _, e := range ofType(evs, "assistant/message") {
				if first >= 0 && e.Seq > first {
					return true
				}
			}
			return false
		}
		if !pollUntil(10*time.Minute, 2*time.Second, replied) {
			t.Fatalf("no real-model reply to the scheduled message in %s within 10m (admissions %v)", tid, sent)
		}
		if len(sent) != 1 || !strings.Contains(after.deliveries[0], sent[0]) {
			t.Fatalf("T admitted %v; want exactly the one message the delivery row names: %s", sent, after)
		}
		for i, e := range evs {
			if e.Seq != int64(i) {
				t.Fatalf("event %d of %s has seq %d: the log has a gap or a duplicate", i, tid, e.Seq)
			}
		}
		t.Logf("evidence: DH-E-JOBS-2 %s: one scheduled message %s at seq %d, seq 0 to %d with no gap, a real-model reply after it", tid, sent[0], first, len(evs)-1)
	})
}
