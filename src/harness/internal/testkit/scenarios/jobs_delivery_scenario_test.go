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
	l, err := readJobs2(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// readJobs2 is listJobs2 returning its error; every read is bounded by ctx and
// a lock wait by one second.
func readJobs2(ctx context.Context, home string) (jobs2Listing, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(home, "dsh.db"))+"?mode=ro&_pragma=busy_timeout(1000)")
	if err != nil {
		return jobs2Listing{}, err
	}
	defer db.Close()
	var l jobs2Listing
	rows, err := db.QueryContext(ctx, `SELECT id, status, target_session, claim_instance, claim_epoch FROM schedules ORDER BY id`)
	if err != nil {
		return l, fmt.Errorf("listing schedules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, status, target, claim string
		var epoch int64
		if err := rows.Scan(&id, &status, &target, &claim, &epoch); err != nil {
			return l, err
		}
		l.claim = claim
		l.schedules = append(l.schedules, fmt.Sprintf("%s status=%s target=%s claim=%q epoch=%d", id, status, target, claim, epoch))
	}
	if err := rows.Err(); err != nil {
		return l, err
	}
	drows, err := db.QueryContext(ctx, `SELECT schedule_id, occurrence, message_id, state FROM schedule_deliveries ORDER BY delivered_at`)
	if err != nil {
		return l, fmt.Errorf("listing deliveries: %w", err)
	}
	defer drows.Close()
	for drows.Next() {
		var id, occ, msg, state string
		if err := drows.Scan(&id, &occ, &msg, &state); err != nil {
			return l, err
		}
		l.deliveries = append(l.deliveries, fmt.Sprintf("%s %s %s %s", id, occ, msg, state))
	}
	l.rows = len(l.deliveries)
	return l, drows.Err()
}

// jobs2ReplayMarks select the keyless replay provider in a layer: the driver's
// serve flag and the catalogue item.
var jobs2ReplayMarks = []string{"--replay", "llm.replay"}

// replayMark returns the mark by which layer selects the replay provider, ""
// when it does not.
func replayMark(layer string) string {
	for _, m := range jobs2ReplayMarks {
		if strings.Contains(layer, m) {
			return m
		}
	}
	return ""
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
		Turn  int    `json:"turn"`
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

// jobs2Message is the id of the message a user/message event carries.
type jobs2Message struct {
	Message struct {
		ID string `json:"id"`
	} `json:"message"`
}

// jobs2Turn is the turn number of a turn/start or turn/end event.
type jobs2Turn struct {
	Turn int `json:"turn"`
}

// scheduledReply finds the reply to the inbox message id in evs: the turn whose
// claim splice removed id, that turn's user/message carrying id, and the first
// assistant/message after it before that turn ends. It returns the turn and the
// reply's seq, -1 when the message was not answered by the turn that took it:
// an assistant message of any other turn, even one logged after the message
// arrived, is no reply to it.
func scheduledReply(t *testing.T, evs []protocol.Event, id string) (turn int, reply int64) {
	t.Helper()
	lists := map[string][]string{}
	for _, e := range ofType(evs, "agent/inbox/spliced") {
		var s jobs2Splice
		decode(t, e, &s)
		l := lists[s.List]
		pos := min(s.Position, len(l))
		end := min(pos+s.Removed, len(l))
		if o := s.Outcome; o != nil && o.Kind == "claimed" && slices.Contains(l[pos:end], id) {
			turn = o.Turn
		}
		var in []string
		for _, m := range s.Inserted {
			in = append(in, m.ID)
		}
		lists[s.List] = slices.Concat(l[:pos], in, l[end:])
	}
	if turn <= 0 {
		return 0, -1
	}
	cur, asked := 0, false
	for _, e := range evs {
		switch e.Type {
		case "turn/start":
			var ts jobs2Turn
			decode(t, e, &ts)
			cur, asked = ts.Turn, false
		case "turn/end":
			cur, asked = 0, false
		case "user/message":
			var m jobs2Message
			decode(t, e, &m)
			if cur == turn && m.Message.ID == id {
				asked = true
			}
		case "assistant/message":
			if cur == turn && asked {
				return turn, e.Seq
			}
		}
	}
	return turn, -1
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
		text := layerInput(t, "DSH_SCENARIO_JOBS2_LAYER", "an sdk layer mounting jobs.schedule (fire) and tool.schedule on the signed-in route",
			map[string]string{"route": claudeCodeRoute.ID, "model": claudeCodeRoute.model(t), "wakecap": strconv.FormatInt(int64(jobs2WakeCap), 10)})
		// The scenario counts only the signed-in route's reply (no replay row
		// counts): a layer selecting replay fails before any host starts.
		if m := replayMark(text); m != "" {
			t.Fatalf("DSH_SCENARIO_JOBS2_LAYER selects the replay provider (%q)", m)
		}
		if !strings.Contains(text, claudeCodeRoute.ID) {
			t.Fatalf("DSH_SCENARIO_JOBS2_LAYER does not route to %s:\n%s", claudeCodeRoute.ID, text)
		}
		layer := writeLayer(t, text)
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
		// A is alive and stopped past its send: its claim is outstanding and no
		// delivery is recorded. B may recover the moment A dies, so this is read
		// before the kill.
		crashed := listJobs2(t, ctx, s.Home)
		t.Logf("evidence: DH-E-JOBS-2 listing after A's send, before its death: %s", crashed)
		if crashed.rows != 0 || crashed.claim == "" {
			t.Fatalf("after A's send: want no delivery row and A's claim: %s", crashed)
		}
		if err := a.Process.Kill(); err != nil {
			t.Fatalf("killing A: %v", err)
		}
		select {
		case <-a.Process.Exited():
		case <-time.After(time.Minute):
			t.Fatal("A outlived its SIGKILL")
		}
		// The deadline runs from A's death, not from any read: every read is
		// bounded by it and a delivery counts only when seen before it.
		died := time.Now()
		deadline := died.Add(2 * jobs2WakeCap)
		dctx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		var after jobs2Listing
		var seen time.Time
		for {
			l, err := readJobs2(dctx, s.Home)
			now := time.Now()
			if err == nil {
				after = l
				if l.rows == 1 && l.claim == "" {
					seen = now
					break
				}
			}
			if !now.Before(deadline) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if seen.IsZero() || seen.After(deadline) {
			t.Fatalf("B did not deliver within two wake caps (%s) of A's death: %s\nB:\n%s", 2*jobs2WakeCap, after, b.Stderr.String())
		}
		t.Logf("evidence: DH-E-JOBS-2 B's delivery seen %s after A's death (deadline %s); listing after: %s", seen.Sub(died).Round(time.Millisecond), 2*jobs2WakeCap, after)

		var evs []protocol.Event
		var sent []string
		var first, reply int64
		var turn int
		replied := func() bool {
			evs = b.history(t, tid)
			sent, first = scheduledAdmissions(t, evs)
			if len(sent) == 0 {
				return false
			}
			turn, reply = scheduledReply(t, evs, sent[0])
			return reply >= 0
		}
		if !pollUntil(10*time.Minute, 2*time.Second, replied) {
			t.Fatalf("no real-model reply in the turn that took the scheduled message in %s within 10m (admissions %v, claimed by turn %d)", tid, sent, turn)
		}
		if len(sent) != 1 || !strings.Contains(after.deliveries[0], sent[0]) {
			t.Fatalf("T admitted %v; want exactly the one message the delivery row names: %s", sent, after)
		}
		for i, e := range evs {
			if e.Seq != int64(i) {
				t.Fatalf("event %d of %s has seq %d: the log has a gap or a duplicate", i, tid, e.Seq)
			}
		}
		t.Logf("evidence: DH-E-JOBS-2 %s: one scheduled message %s at seq %d, seq 0 to %d with no gap, the reply of turn %d at seq %d", tid, sent[0], first, len(evs)-1, turn, reply)
	})
}
