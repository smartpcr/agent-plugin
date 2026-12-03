//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// dsdLayer mounts jobs.schedule, firing with a one-second wake cap, beside a
// fake route whose every reply calls testkit_sleep, so each turn holds.
func dsdLayer(url string) string {
	return fmt.Sprintf(`- insert:
    - id: route
      name: llm.testkit-route
      config: {id: fake, url: %q}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Fake, contextWindow: 200000}
    - id: sleep
      name: tools.testkit-sleep
    - id: schedule
      name: jobs.schedule
      config: {fire: true, wakeCap: 1000000000}
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
`, url)
}

// dsdRows is the schedule's delivery rows and its claim instance.
func dsdRows(ctx context.Context, t *testing.T, h *sqlite.Store, id schedule.ID) (rows int, claim string) {
	t.Helper()
	err := h.ReadTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM schedule_deliveries WHERE schedule_id = ?`, id).Scan(&rows); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT claim_instance FROM schedules WHERE id = ?`, id).Scan(&claim)
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows, claim
}

// dsdSent is the schedule's message ids the session's inbox admitted, one
// entry per admission. It folds the agent/inbox/spliced records: an insert of
// an id a rouse or revision just discarded is that message moving under its
// id (agent.Inbox.Rouse, Revise), not a new admission.
func dsdSent(ctx context.Context, t *testing.T, dir, session string, id schedule.ID) []string {
	t.Helper()
	var ids []string
	lists := map[agent.List][]string{}
	moving := map[string]bool{}
	for _, p := range amsLog(ctx, t, dir, session, agent.SplicedType.Name()) {
		var s agent.Splice
		if err := json.Unmarshal([]byte(p), &s); err != nil {
			t.Fatal(err)
		}
		l := lists[s.List]
		pos := min(s.Position, len(l))
		end := min(pos+s.Removed, len(l))
		if o := s.Outcome; o != nil && o.Kind == agent.OutcomeDiscarded && (o.Cause == agent.CauseRoused || o.Cause == agent.CauseRevised) {
			for _, m := range l[pos:end] {
				moving[m] = true
			}
		}
		var in []string
		for _, m := range s.Inserted {
			in = append(in, m.ID)
			if moving[m.ID] {
				delete(moving, m.ID)
			} else if strings.HasPrefix(m.ID, "sch:"+string(id)+":") {
				ids = append(ids, m.ID)
			}
		}
		lists[s.List] = slices.Concat(l[:pos], in, l[end:])
	}
	return ids
}

// DH-T-JOBS-15, Stage 4.3 "fault between send and receipt": two dsh
// processes via testkit/launcher on one temp home. The first holds a turn on
// its root session; a schedule due a second later targets that session, and
// the first process ends (the testhook fault) right after the send is
// durable, before its receipt. The second takes the dead holder's claim over,
// re-sends the same message id, which the target's inbox refuses, and records:
// one durable target message, one receipt.
//
//dsh:test DH-T-JOBS-15
func TestE2E_durable_schedules_fault_between_send_and_receipt(t *testing.T) {
	bin := launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		amsSSE(w, amsTool(fmt.Sprintf("s%d", time.Now().UnixNano()), "testkit_sleep", map[string]any{}), amsCalls)
	}))
	defer model.Close()
	shared := launcher.SharedHome(t)
	dir := shared.Home.Root()
	temphome.Layer(t, dir, profile.Headless, dsdLayer(model.URL))
	spawn := func(env ...string) *launcher.Host {
		return shared.Spawn(t, launcher.Program{Argv: []string{bin, "headless", "hold"}, Env: env, Dir: t.TempDir()})
	}
	waitFor := func(what string, h *launcher.Host, ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-ctx.Done():
				t.Fatalf("%s never happened:\n%s", what, h.Stderr.String())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	first := spawn(schedule.CrashAfterSendEnv + "=1")
	waitFor("the first dsh's held turn", first, func() bool {
		return strings.Contains(first.Stderr.String(), "testkit_sleep: running")
	})
	run := amsRunLine.FindStringSubmatch(first.Stderr.String())
	if run == nil {
		t.Fatalf("no run line:\n%s", first.Stderr.String())
	}
	root := run[1]

	db, err := sqlite.Open(ctx, home.New(dir).DB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	st, err := schedule.Open(ctx, db, schedule.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	sch, err := st.Create(ctx, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Title: "ping", Prompt: "ping",
		Timing: schedule.Timing{Kind: schedule.KindAfter, Ms: 1000},
		Target: schedule.Target{Kind: schedule.TargetSession, Session: root}})
	if err != nil {
		t.Fatal(err)
	}

	waitFor("the first dsh's send", first, func() bool {
		return strings.Contains(first.Stderr.String(), "testhook crash after send")
	})
	// The crash: the forced rung alone (TerminateProcess, SIGKILL), with the
	// send durable and its claim held, before any receipt.
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if !first.Await(time.Minute) {
		t.Fatalf("the first dsh outlived its kill:\n%s", first.Stderr.String())
	}
	if rows, claim := dsdRows(ctx, t, db, sch.ID); rows != 0 || claim == "" {
		t.Fatalf("after the crash: %d delivery rows, claim %q; want none and the dead claim", rows, claim)
	}
	if ids := dsdSent(ctx, t, dir, root, sch.ID); len(ids) != 1 {
		t.Fatalf("the target admitted %v before the crash, want one message", ids)
	}

	second := spawn()
	waitFor("the second dsh's receipt", second, func() bool {
		rows, claim := dsdRows(ctx, t, db, sch.ID)
		return rows == 1 && claim == ""
	})
	ids := dsdSent(ctx, t, dir, root, sch.ID)
	if len(ids) != 1 {
		t.Fatalf("the target admitted %v, want exactly one message", ids)
	}
	var receipt string
	if err := db.ReadTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT message_id FROM schedule_deliveries WHERE schedule_id = ?`, sch.ID).Scan(&receipt)
	}); err != nil || receipt != ids[0] {
		t.Fatalf("the receipt is for %q (%v); want the admitted %q", receipt, err, ids[0])
	}
	got, err := st.Get(ctx, schedule.Caller{}, sch.ID)
	if err != nil || got.Status != schedule.StatusEnded {
		t.Fatalf("the one-shot schedule after its receipt: %+v, %v", got, err)
	}
	if rows, _ := dsdRows(ctx, t, db, sch.ID); rows != 1 {
		t.Fatalf("%d receipts, want 1", rows)
	}
}
