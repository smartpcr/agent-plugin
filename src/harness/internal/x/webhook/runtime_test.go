package webhook_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/webhooksender"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook/github"
)

func delivery(id string) webhook.Delivery {
	d := push(id)
	return webhook.Delivery{Kind: github.Kind, Source: source, ID: id, Event: d.Event, Payload: d.Body, ReceivedAt: time.Now()}
}

func (r *rig) dispatch(d webhook.Delivery) bool {
	r.t.Helper()
	ok, err := r.runtime.Dispatch(r.t.Context(), d)
	if err != nil {
		r.t.Fatalf("dispatch %s: %v", d.ID, err)
	}
	return ok
}

// DH-T-XHOOKS-7: a delivery no rule matches is recorded and starts nothing.
func TestNoMatchIsRecorded(t *testing.T) {
	r := newRig(t, nil)
	if res := r.post(webhooksender.Delivery{ID: "ping", Event: "ping", Body: []byte(`{"zen":"x"}`)}); res.Status != http.StatusAccepted {
		t.Fatalf("ping: %d, want 202", res.Status)
	}
	if rec := r.settled("ping"); rec.State != webhook.NoMatch || len(r.stored()) != 0 {
		t.Errorf("record %+v and %d sessions, want no-match and none", rec, len(r.stored()))
	}
}

// DH-T-XHOOKS-7: a rule that cannot start leaves no session behind, says why and
// is the delivery's last; a redelivery runs the rules again.
func TestFailedDeliveryRunsAgain(t *testing.T) {
	r := newRig(t, func(c *webhook.Config, r *rig) {
		late := r.rule("late")
		late.Session.Workspace = filepath.Join(r.folder, "late")
		c.Rules = []webhook.Rule{late, r.rule("on-push")}
	}, model.Reply("ok"))
	r.dispatch(delivery("d-1"))
	rec := r.settled("d-1")
	if rec.State != webhook.Failed || rec.Category != webhook.WorkspaceUnknown || len(rec.Rules) != 1 || len(r.stored()) != 0 {
		t.Fatalf("record %+v and %d sessions, want failed (workspace-unknown) by the first rule and none", rec, len(r.stored()))
	}
	folder := filepath.Join(r.folder, "late")
	must(0, os.Mkdir(folder, 0o700))
	must(must(workspace.Open(t.Context(), kv.DB(r.st))).Add(t.Context(), folder))
	if !r.dispatch(delivery("d-1")) {
		t.Fatal("a redelivery of a failed delivery was not accepted")
	}
	if again := r.settled("d-1"); again.State != webhook.Admitted || again.Rules[0].Rule != "late" || len(r.stored()) != 1 {
		t.Errorf("after the redelivery: %+v and %d sessions, want one session of the first rule", again, len(r.stored()))
	}
	r.asked()
}

// INV-M5-13: two rules that match one delivery start one session, the first rule's
// in configuration order.
func TestOverlappingRulesStartOneSession(t *testing.T) {
	r := newRig(t, func(c *webhook.Config, r *rig) { c.Rules = append(c.Rules, r.rule("also-on-push")) }, model.Reply("ok"))
	r.dispatch(delivery("d-1"))
	rec := r.settled("d-1")
	if rec.State != webhook.Admitted || len(rec.Rules) != 1 || rec.Rules[0].Rule != "on-push" || len(r.stored()) != 1 {
		t.Errorf("record %+v and %d sessions, want one session of on-push", rec, len(r.stored()))
	}
	r.asked()
}

// refuse makes the store refuse every write of a record whose JSON contains text.
func (r *rig) refuse(text string) (allow func()) {
	r.t.Helper()
	exec := func(q string) {
		must(0, r.st.WriteTx(r.t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(r.t.Context(), q)
			return err
		}))
	}
	for _, op := range []string{"INSERT", "UPDATE"} {
		exec(`CREATE TRIGGER refuse_` + op + ` BEFORE ` + op + ` ON kv WHEN instr(CAST(NEW.value AS TEXT), '` + text + `') > 0
			BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
	}
	return func() { exec(`DROP TRIGGER refuse_INSERT`); exec(`DROP TRIGGER refuse_UPDATE`) }
}

// restart disposes the runtime and starts it again on the same store.
func (r *rig) restart() {
	r.t.Helper()
	r.fiber.Dispose()
	r.fiber = must(r.root.Use(webhook.Component, webhook.Config{Listen: webhook.Listen{Addr: "127.0.0.1:0"}, Rules: []webhook.Rule{r.rule("on-push")}}))
	must(0, r.fiber.Wait())
	r.bind()
}

// INV-M5-13: when the prompt was kept but the record of it was not, neither a
// redelivery nor a restart starts another session: the reserved one is found.
func TestUnrecordedSessionIsFoundAgain(t *testing.T) {
	r := newRig(t, nil, model.Reply("ok"))
	allow := r.refuse(`"state":"admitted"`)
	r.dispatch(delivery("d-1"))
	r.asked()
	if r.dispatch(delivery("d-1")) {
		t.Error("a redelivery was accepted while the first is unsettled")
	}
	r.fiber.Dispose() // waits for the delivery and its refused write
	allow()
	r.restart()
	rec := r.record("d-1")
	if rec.State != webhook.Admitted || rec.Reserved != nil || rec.Rules[0].Rule != "on-push" {
		t.Fatalf("after the restart: %+v, want admitted", rec)
	}
	if r.dispatch(delivery("d-1")) {
		t.Error("a redelivery after the restart was accepted")
	}
	if all := r.stored(); len(all) != 1 || all[0].Header.ID != string(rec.Session()) {
		t.Errorf("stored sessions %+v, want the one of %+v", all, rec)
	}
}

// INV-M5-13: a process that died between creating the session and its prompt
// leaves one that does nothing; it is removed and a redelivery starts its own. The
// notice that creation queues for a missing directory is not the prompt.
func TestSessionWithoutPromptIsReplaced(t *testing.T) {
	for name, c := range map[string]struct{ create, notice bool }{
		"not created":    {},
		"created":        {create: true},
		"workdir notice": {create: true, notice: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil, model.Reply("ok"))
			r.fiber.Dispose()
			const left session.ID = "01890a5d-ac96-774b-bcce-b302099a8057"
			if c.create {
				h := must(r.svc.Create(t.Context(), r.root, session.CreateOptions{Header: session.Header{ID: string(left), Cwd: r.folder}}))
				if c.notice {
					must(h.Append(t.Context(), must(agent.SplicedType.Draft(agent.Splice{List: agent.ListNextStep, Inserted: []agent.InboxMessage{
						{ID: "notice", Source: workdir.NoticeSource, Text: "The working directory is unavailable."},
					}}))))
				}
				must(0, h.Close(t.Context()))
				must(0, must(workspace.Open(t.Context(), kv.DB(r.st))).Attach(t.Context(), r.wsID, left))
			}
			ns := must(kv.Open(t.Context(), kv.DB(r.st), kv.Spec[webhook.Record]{Namespace: webhook.Namespace, Version: 1, Authority: kv.Authoritative}))
			must(0, ns.Update(t.Context(), func(tx *kv.Txn[webhook.Record]) error {
				return tx.Put(source+"/d-1", webhook.Record{Source: source, ID: "d-1", State: webhook.Received, Matched: true,
					ReceivedAt: time.Now(), Reserved: &webhook.Outcome{Rule: "on-push", Session: left}})
			}))
			r.restart()
			if rec := r.record("d-1"); rec.State != webhook.Failed || rec.Category != webhook.Interrupted || rec.Reserved != nil || len(r.stored()) != 0 {
				t.Fatalf("after the restart: %+v and %d sessions, want failed (interrupted) and none", rec, len(r.stored()))
			}
			if !r.dispatch(delivery("d-1")) {
				t.Fatal("the redelivery was not accepted")
			}
			if rec := r.settled("d-1"); rec.State != webhook.Admitted || rec.Session() == left || len(r.stored()) != 1 {
				t.Errorf("after the redelivery: %+v and %d sessions, want one new session", rec, len(r.stored()))
			}
			r.asked()
		})
	}
}

// INV-M5-13: two processes share a home, each with a runtime on its own port. One
// that starts while the other works on a delivery leaves the delivery alone, and
// refuses a redelivery of it as a duplicate.
func TestLiveRuntimeKeepsItsDelivery(t *testing.T) {
	held := heldHooks{entered: make(chan struct{}), release: make(chan struct{})}
	a := newRig(t, func(c *webhook.Config, r *rig) {
		c.Rules = []webhook.Rule{{ID: "cmd", Kind: github.Kind, Source: source, Events: []string{"push"}, Command: []string{"held"}}}
		held.say = string(must(json.Marshal(r.rule("x").Session)))
		must(hooks.Key.Provide(r.root, hooks.Service(held)))
	}, model.Reply("ok"))
	a.dispatch(delivery("d-1"))
	select {
	case <-held.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the first runtime's command did not start")
	}
	b := newRigIn(t, a.home, nil)
	if a.origin == b.origin || a.st.Instance() == b.st.Instance() {
		t.Fatalf("the runtimes share %s or %s, want two of each", a.origin, a.st.Instance())
	}
	if rec := b.record("d-1"); rec.State != webhook.Received || rec.Owner == nil || rec.Owner.Instance != a.st.Instance() {
		t.Errorf("after the second start: %+v, want received by the first", rec)
	}
	if b.dispatch(delivery("d-1")) {
		t.Error("the second runtime accepted a redelivery of a live delivery")
	}
	close(held.release)
	rec := a.settled("d-1")
	if rec.State != webhook.Admitted || rec.Owner != nil || rec.Duplicates != 1 || len(b.stored()) != 1 {
		t.Errorf("record %+v and %d sessions, want one session and one duplicate", rec, len(b.stored()))
	}
	if b.dispatch(delivery("d-1")) {
		t.Error("the second runtime accepted a redelivery of an admitted delivery")
	}
	a.asked()
}

// died records d-1 as received by the runtime of a process that then ends when end
// is called.
func (r *rig) died() (end func()) {
	r.t.Helper()
	st := must(sqlite.Open(r.t.Context(), filepath.Join(r.home, "dsh.db")))
	ns := must(kv.Open(r.t.Context(), kv.DB(st), kv.Spec[webhook.Record]{Namespace: webhook.Namespace, Version: 1, Authority: kv.Authoritative}))
	must(0, ns.Update(r.t.Context(), func(tx *kv.Txn[webhook.Record]) error {
		return tx.Put(source+"/d-1", webhook.Record{Source: source, ID: "d-1", State: webhook.Received, Matched: true, ReceivedAt: time.Now(),
			Owner:    &webhook.Owner{Instance: st.Instance(), Runtime: "gone"},
			Reserved: &webhook.Outcome{Rule: "on-push", Session: "01890a5d-ac96-774b-bcce-b302099a8057"}})
	}))
	return func() { must(0, st.Close(context.Background())) }
}

// A delivery whose runtime dies while another runs is taken over at its redelivery.
func TestDeadRuntimesDeliveryIsTakenOver(t *testing.T) {
	r := newRig(t, nil, model.Reply("ok"))
	end := r.died()
	if r.dispatch(delivery("d-1")) {
		t.Error("a redelivery was accepted while its runtime lives")
	}
	end()
	if !r.dispatch(delivery("d-1")) {
		t.Fatal("a redelivery was not accepted after its runtime died")
	}
	if rec := r.settled("d-1"); rec.State != webhook.Admitted || len(r.stored()) != 1 {
		t.Errorf("record %+v and %d sessions, want one session", rec, len(r.stored()))
	}
	r.asked()
}

// Two runtimes can find the same dead one. The slower does not write over the
// delivery that the faster has settled and run again meanwhile.
func TestRecoveryKeepsANewerRecord(t *testing.T) {
	a := newRig(t, nil, model.Reply("ok"))
	b := newRigIn(t, a.home, nil)
	a.died()()
	var won webhook.Record
	must(0, webhook.Recover(t.Context(), b.runtime, func(session.ID) (bool, error) {
		if !a.dispatch(delivery("d-1")) {
			t.Error("the faster runtime did not accept the redelivery")
		}
		won = a.settled("d-1")
		return false, nil
	}))
	if rec := b.record("d-1"); won.State != webhook.Admitted || rec.State != won.State || rec.Session() != won.Session() {
		t.Errorf("after the slower recovery: %+v, want %+v", rec, won)
	}
	if b.dispatch(delivery("d-1")) || len(b.stored()) != 1 {
		t.Errorf("a redelivery was accepted, or %d sessions, want one", len(b.stored()))
	}
	a.asked()
}

// INV-M5-13: a runtime that reads a delivery's record can find its owner dead only
// after the owner has reserved a session, started it and died. The session is the
// delivery's; the record read before is not what the delivery is settled by.
func TestRecoverySeesTheOwnersLastReservation(t *testing.T) {
	held := heldHooks{entered: make(chan struct{}), release: make(chan struct{})}
	owner := newRig(t, func(c *webhook.Config, r *rig) {
		c.Rules = []webhook.Rule{{ID: "cmd", Kind: github.Kind, Source: source, Events: []string{"push"}, Command: []string{"held"}}}
		held.say = string(must(json.Marshal(r.rule("x").Session)))
		must(hooks.Key.Provide(r.root, hooks.Service(held)))
	}, model.Reply("ok"))
	owner.dispatch(delivery("d-1"))
	select {
	case <-held.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the owner's command did not start")
	}
	other := newRigIn(t, owner.home, nil)
	if rec := other.record("d-1"); rec.State != webhook.Received || rec.Reserved != nil {
		t.Fatalf("before the owner reserved a session: %+v, want received and none", rec)
	}
	var last webhook.Record
	webhook.BeforeProbe(other.runtime, func() {
		allow := owner.refuse(`"state":"admitted"`)
		close(held.release)
		owner.asked()
		owner.fiber.Dispose() // waits for the delivery and its refused write
		allow()
		last = owner.record("d-1")
		owner.root.Dispose()
		must(0, owner.st.Close(context.Background()))
	})
	if other.dispatch(delivery("d-1")) {
		t.Error("a redelivery was accepted although the dead owner started the session")
	}
	if last.State != webhook.Received || last.Reserved == nil {
		t.Fatalf("the owner left %+v, want received with a reserved session", last)
	}
	rec := other.record("d-1")
	if all := other.stored(); rec.State != webhook.Admitted || rec.Session() != last.Reserved.Session || rec.Reserved != nil || len(all) != 1 {
		t.Errorf("record %+v and %d sessions, want the one session %s", rec, len(all), last.Reserved.Session)
	}
}

// A record whose reservation changed while the one before was looked up is settled
// by the new one.
func TestRecoveryRetriesOnANewReservation(t *testing.T) {
	r := newRig(t, nil)
	r.died()()
	ns := must(kv.Open(t.Context(), kv.DB(r.st), kv.Spec[webhook.Record]{Namespace: webhook.Namespace, Version: 1, Authority: kv.Authoritative}))
	const next session.ID = "01890a5d-ac96-774b-bcce-b302099a8058"
	var asked []session.ID
	must(0, webhook.Recover(t.Context(), r.runtime, func(id session.ID) (bool, error) {
		asked = append(asked, id)
		if id == next {
			return true, nil
		}
		return false, ns.Update(t.Context(), func(tx *kv.Txn[webhook.Record]) error {
			rec, _, err := tx.Get(source + "/d-1")
			rec.Reserved = &webhook.Outcome{Rule: "on-push", Session: next}
			return errors.Join(err, tx.Put(source+"/d-1", rec))
		})
	}))
	if rec := r.record("d-1"); rec.State != webhook.Admitted || rec.Session() != next || len(asked) != 2 {
		t.Errorf("record %+v after looking up %v, want admitted with %s", rec, asked, next)
	}
}

// A prompt that was queued but not flushed, by a store error or because the rule's
// time ran out, is flushed again and runs.
func TestUnflushedPromptRuns(t *testing.T) {
	for name, fault := range map[string]func(context.Context) error{
		"store error":  func(context.Context) error { return errors.New("disk gone") },
		"rule timeout": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	} {
		t.Run(name, func(t *testing.T) {
			var flushes atomic.Int32
			r := newRig(t, func(c *webhook.Config, r *rig) {
				c.RuleTimeout = 3 * time.Second
				r.flush = func(ctx context.Context) error {
					if flushes.Add(1) == 1 {
						return fault(ctx)
					}
					return nil
				}
			}, model.Reply("ok"))
			r.dispatch(delivery("d-1"))
			if rec := r.settled("d-1"); rec.State != webhook.Admitted || len(r.stored()) != 1 {
				t.Fatalf("record %+v and %d sessions, want admitted and one", rec, len(r.stored()))
			}
			if flushes.Load() < 2 {
				t.Errorf("the prompt was flushed %d times, want a failure and a retry", flushes.Load())
			}
			r.asked()
		})
	}
}

// A prompt that stays in the log but cannot be flushed does not run. Its delivery is
// admitted, so the host log has to say so, with the error.
func TestUnflushablePromptIsReported(t *testing.T) {
	r := newRig(t, func(_ *webhook.Config, r *rig) {
		r.flush = func(context.Context) error { return errors.New("disk gone") }
	})
	r.dispatch(delivery("d-1"))
	rec := r.settled("d-1")
	if rec.State != webhook.Admitted || rec.Session() == "" || len(r.agents.List()) != 0 {
		t.Fatalf("record %+v and %d live agents, want admitted and none", rec, len(r.agents.List()))
	}
	want := []string{source + "/d-1", `"on-push"`, string(rec.Session()), "disk gone"}
	if !slices.ContainsFunc(strings.Split(r.logged(), "\n"), func(line string) bool {
		return !slices.ContainsFunc(want, func(s string) bool { return !strings.Contains(line, s) })
	}) {
		t.Errorf("no line of the log has all of %q:\n%s", want, r.logged())
	}
	if r.dispatch(delivery("d-1")) {
		t.Error("a redelivery of an admitted delivery was accepted")
	}
}

// A session whose ID cannot be reserved is not created.
func TestUnreservedSessionIsNotCreated(t *testing.T) {
	r := newRig(t, nil)
	r.refuse(`"reserved"`)
	r.dispatch(delivery("d-1"))
	if rec := r.settled("d-1"); rec.State != webhook.Failed || len(r.stored()) != 0 {
		t.Errorf("record %+v and %d sessions, want failed and none", rec, len(r.stored()))
	}
}

// DH-T-XHOOKS-7: each refusal before the first prompt has its category and leaves
// no live agent.
func TestRuleRefusals(t *testing.T) {
	cases := map[webhook.Category]func(*webhook.Session){
		webhook.IncludeRefused:    func(s *webhook.Session) { s.Include = []string{"/no/such"} },
		webhook.PresetUnavailable: func(s *webhook.Session) { s.Preset = "nobody" },
		webhook.PermissionRefused: func(s *webhook.Session) { s.Permission = "not-a-preset" },
	}
	r := newRig(t, func(c *webhook.Config, r *rig) {
		c.Rules, c.AllowedPresets = nil, []string{"read-only", "not-a-preset"}
		for category, change := range cases {
			rule := r.rule(string(category))
			rule.Events = []string{string(category)}
			change(rule.Session)
			c.Rules = append(c.Rules, rule)
		}
	})
	for category := range cases {
		d := delivery("d-" + string(category))
		d.Event = string(category)
		r.dispatch(d)
		if rec := r.settled(d.ID); rec.State != webhook.Failed || rec.Category != category {
			t.Errorf("record %+v, want failed (%s)", rec, category)
		}
	}
	if live := r.agents.List(); len(live) != 0 {
		t.Errorf("%d live agents, want none", len(live))
	}
}

// DH-T-XHOOKS-7: without the permission table no session can be made read-only, so
// none is started.
func TestNoPermissionTableStartsNothing(t *testing.T) {
	r := newRig(t, nil)
	r.table.Dispose()
	r.dispatch(delivery("d-1"))
	if rec := r.settled("d-1"); rec.State != webhook.Failed || rec.Category != webhook.PermissionRefused || len(r.stored()) != 0 {
		t.Errorf("record %+v and %d sessions, want failed (permission-refused) and none", rec, len(r.stored()))
	}
}

// DH-T-XHOOKS-7: a session above maxActive is refused as capacity, and a delivery
// above maxPerHour is refused without a record.
func TestLimits(t *testing.T) {
	r := newRig(t, func(c *webhook.Config, _ *rig) { c.MaxActive, c.MaxPerHour = 1, 2 }, model.Turn{Hang: true})
	r.dispatch(delivery("d-1"))
	if rec := r.settled("d-1"); rec.State != webhook.Admitted {
		t.Fatalf("record %+v, want admitted", rec)
	}
	r.asked()
	r.dispatch(delivery("d-2"))
	if rec := r.settled("d-2"); rec.State != webhook.Failed || rec.Category != webhook.Capacity {
		t.Errorf("record %+v, want failed (capacity)", rec)
	}
	res := r.post(push("d-3"))
	if res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Errorf("the third in an hour: %d, want 429 with Retry-After", res.Status)
	}
	if recs := must(r.runtime.Records(webhook.Page{})); len(recs) != 2 {
		t.Errorf("%d records, want 2: a refused delivery is not kept", len(recs))
	}
}

// DH-T-XHOOKS-7: what a dead process left received is failed (interrupted) at the
// start, and a record past the window is pruned by the next delivery.
func TestRecordsAcrossRestart(t *testing.T) {
	r := newRig(t, nil)
	r.fiber.Dispose()
	ns := must(kv.Open(t.Context(), kv.DB(r.st), kv.Spec[webhook.Record]{Namespace: webhook.Namespace, Version: 1, Authority: kv.Authoritative}))
	must(0, ns.Update(t.Context(), func(tx *kv.Txn[webhook.Record]) error {
		return errors.Join(
			tx.Put(source+"/old", webhook.Record{Source: source, ID: "old", State: webhook.Admitted, ReceivedAt: time.Now().Add(-73 * time.Hour)}),
			tx.Put(source+"/cut", webhook.Record{Source: source, ID: "cut", State: webhook.Received, Matched: true, ReceivedAt: time.Now()}))
	}))
	cfg := webhook.Config{Listen: webhook.Listen{Addr: "127.0.0.1:0"}}
	must(0, must(r.root.Use(webhook.Component, cfg)).Wait())
	r.bind()
	if rec := r.settled("cut"); rec.State != webhook.Failed || rec.Category != webhook.Interrupted {
		t.Errorf("record %+v, want failed (interrupted)", rec)
	}
	r.dispatch(delivery("new"))
	for _, rec := range must(r.runtime.Records(webhook.Page{})) {
		if rec.ID == "old" {
			t.Errorf("the 73 hour old record is still kept: %+v", rec)
		}
	}
	if first := must(r.runtime.Records(webhook.Page{Limit: 1})); len(first) != 1 || first[0].ID != "new" {
		t.Errorf("the first page of one is %+v, want the newest", first)
	}
}

// DH-T-XHOOKS-8: a command rule reads the delivery and answers with one session
// request, nothing, or a refusal; without x.hooks it cannot run.
func TestCommandRule(t *testing.T) {
	// The program prints what the payload's say field holds.
	run := hooks.Runner{}
	program := []string{must(executable()), "-test.run=^TestHelperCommand$", helperArg}
	r := newRig(t, func(c *webhook.Config, r *rig) {
		c.Rules = []webhook.Rule{{ID: "cmd", Kind: github.Kind, Source: source, Events: []string{"push"}, Command: program}}
	}, model.Reply("ok"))
	say := func(id, text string) webhook.Record {
		d := delivery(id)
		d.Payload = must(json.Marshal(map[string]string{"say": text}))
		r.dispatch(d)
		return r.settled(id)
	}
	if rec := say("off", ""); rec.Category != webhook.RunnerUnavailable {
		t.Errorf("without x.hooks: %+v, want runner-unavailable", rec)
	}
	must(hooks.Key.Provide(r.root, hooks.Service(fakeHooks{run: &run})))
	request := func(permission string) string {
		s := *r.rule("x").Session
		s.Permission, s.Include = permission, []string{"/say"}
		return string(must(json.Marshal(s)))
	}
	for id, c := range map[string]struct {
		text     string
		state    webhook.State
		category webhook.Category
	}{
		"nothing": {"", webhook.NoMatch, ""},
		"request": {request("workspace-write"), webhook.Admitted, ""},
		"raised":  {request("danger-full-access"), webhook.Failed, webhook.PermissionRefused},
		"unknown": {`{"workspace":"w","prompt":"p","sudo":true}`, webhook.Failed, webhook.CommandOutput},
		"two":     {request("") + request(""), webhook.Failed, webhook.CommandOutput},
		"exit":    {"exit 3", webhook.Failed, webhook.CommandFailed},
	} {
		if rec := say(id, c.text); rec.State != c.state || rec.Category != c.category {
			t.Errorf("%s: %+v, want %s %s", id, rec, c.state, c.category)
		}
	}
	r.asked()
}

func TestDispatchRefusesBadDeliveries(t *testing.T) {
	r := newRig(t, nil)
	for name, change := range map[string]func(*webhook.Delivery){
		"array payload": func(d *webhook.Delivery) { d.Payload = []byte(`[1]`) },
		"null payload":  func(d *webhook.Delivery) { d.Payload = []byte(`null`) },
		"two objects":   func(d *webhook.Delivery) { d.Payload = []byte(`{} {}`) },
		"id with space": func(d *webhook.Delivery) { d.ID = "a b" },
		"long id":       func(d *webhook.Delivery) { d.ID = strings.Repeat("a", 201) },
		"source slash":  func(d *webhook.Delivery) { d.Source = "a/b" },
	} {
		d := delivery("d")
		change(&d)
		if ok, err := r.runtime.Dispatch(t.Context(), d); ok || !errors.Is(err, webhook.ErrDelivery) {
			t.Errorf("%s: %t, %v, want ErrDelivery", name, ok, err)
		}
	}
	r.fiber.Dispose()
	if _, err := r.runtime.Dispatch(t.Context(), delivery("late")); !errors.Is(err, webhook.ErrClosed) {
		t.Errorf("after the component stopped: %v, want ErrClosed", err)
	}
}

func TestConfigValidate(t *testing.T) {
	good := func() webhook.Config {
		return webhook.Config{Listen: webhook.Listen{Addr: "127.0.0.1:3081"}, Rules: []webhook.Rule{{
			ID: "r", Kind: "github", Source: "s", Events: []string{"push"}, Session: &webhook.Session{Workspace: "w", Prompt: "p"},
			Where: []webhook.Condition{{Pointer: "/a~1b/0", In: []any{"x", 1, true}}},
		}}}
	}
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
	for want, change := range map[string]func(*webhook.Config){
		"listen.addr":    func(c *webhook.Config) { c.Listen.Addr = "" },
		"negative":       func(c *webhook.Config) { c.MaxActive = -1 },
		"dedupWindow":    func(c *webhook.Config) { c.DedupWindow = time.Minute },
		"used twice":     func(c *webhook.Config) { c.Rules = append(c.Rules, c.Rules[0]) },
		"id, kind":       func(c *webhook.Config) { c.Rules[0].Source = "a/b" },
		"no event":       func(c *webhook.Config) { c.Rules[0].Events = nil },
		"JSON pointer":   func(c *webhook.Config) { c.Rules[0].Where[0].Pointer = "a" },
		"followed by 0":  func(c *webhook.Config) { c.Rules[0].Session.Include = []string{"/a~2"} },
		"in is a list":   func(c *webhook.Config) { c.Rules[0].Where[0].In = []any{[]any{}} },
		"exactly one":    func(c *webhook.Config) { c.Rules[0].Command = []string{"x"} },
		"no program":     func(c *webhook.Config) { c.Rules[0].Session, c.Rules[0].Command = nil, []string{""} },
		"workspace":      func(c *webhook.Config) { c.Rules[0].Session.Workspace = " " },
		"prompt":         func(c *webhook.Config) { c.Rules[0].Session.Prompt = "" },
		"allowedPresets": func(c *webhook.Config) { c.Rules[0].Session.Permission = "danger-full-access" },
	} {
		c := good()
		change(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// Where conditions compare payload values by JSON type, through objects and arrays.
func TestWhere(t *testing.T) {
	configured := func(in string) (v webhook.Values) {
		must(0, json.Unmarshal([]byte(in), &v))
		return v
	}
	r := newRig(t, func(c *webhook.Config, r *rig) {
		c.Rules = nil
		for i, w := range []webhook.Condition{
			{Pointer: "/repo/full_name", In: []any{"a/b", "c/d"}},
			{Pointer: "/n", In: []any{7}},
			{Pointer: "/list/1/ok", In: []any{true}},
			{Pointer: "/a~1b", In: []any{"slash"}},
			{Pointer: "/big", In: configured(`[9007199254740993]`)},
			{Pointer: "/big", In: []any{uint64(18446744073709551615), int64(-9007199254740993)}},
			{Pointer: "/part", In: []any{0.1, 1e300}},
		} {
			rule := r.rule(fmt.Sprintf("w%d", i))
			rule.Where, rule.Session.Include = []webhook.Condition{w}, []string{"/absent"}
			c.Rules = append(c.Rules, rule)
		}
	})
	for id, c := range map[string]struct {
		payload string
		want    string
	}{
		"name":    {`{"repo":{"full_name":"c/d"}}`, "w0"},
		"number":  {`{"n":7.0}`, "w1"},
		"power":   {`{"n":0.70e1}`, "w1"},
		"near":    {`{"n":7.00000000000000000001}`, ""},
		"big":     {`{"big":9007199254740993}`, "w4"},
		"below":   {`{"big":9007199254740992}`, ""},
		"above":   {`{"big":9007199254740994}`, ""},
		"max":     {`{"big":18446744073709551615}`, "w5"},
		"max+1":   {`{"big":18446744073709551616}`, ""},
		"minus":   {`{"big":-9007199254740993}`, "w5"},
		"minus-1": {`{"big":-9007199254740992}`, ""},
		"part":    {`{"part":0.10}`, "w6"},
		"huge":    {`{"part":1e999999999,"n":1e99999999999}`, ""},
		"array":   {`{"list":[0,{"ok":true}]}`, "w2"},
		"escaped": {`{"a/b":"slash"}`, "w3"},
		"types":   {`{"repo":{"full_name":null},"n":"7","list":[0,{"ok":"true"}]}`, ""},
		"shape":   {`{"repo":"a/b","list":{"1":0},"n":[7]}`, ""},
	} {
		d := delivery(id)
		d.Payload = []byte(c.payload)
		r.dispatch(d)
		got := ""
		for _, o := range r.settled(id).Rules {
			got += o.Rule
		}
		if got != c.want {
			t.Errorf("%s matched %q, want %q", id, got, c.want)
		}
	}
}
