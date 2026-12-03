//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/authority"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	scheduletools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	sessionstore "github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// dsdOuterT is the suite's *testing.T; each scenario runs on an sllTB over it.
var dsdOuterT *testing.T

// dsdT0 is the fixed acceptance time of the race scenario's schedule.
var dsdT0 = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

// dsdRRule is an hourly rule for the authority scenario's tool calls.
const dsdRRule = "DTSTART:20260302T090000Z\nRRULE:FREQ=HOURLY"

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

func dsdOpenHome(tb testing.TB, ctx context.Context, path string) *sqlite.Store {
	tb.Helper()
	h, err := sqlite.Open(ctx, path)
	if err != nil {
		tb.Fatalf("sqlite.Open: %v", err)
	}
	return h
}

func dsdOpenStore(tb testing.TB, ctx context.Context, h schedule.Home) *schedule.Store {
	tb.Helper()
	st, err := schedule.Open(ctx, h, schedule.DefaultConfig())
	if err != nil {
		tb.Fatalf("schedule.Open: %v", err)
	}
	return st
}

// dsdRows is the schedule's delivery rows and its claim instance.
func dsdRows(ctx context.Context, tb testing.TB, h *sqlite.Store, id schedule.ID) (rows int, claim string) {
	tb.Helper()
	err := h.ReadTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM schedule_deliveries WHERE schedule_id = ?`, id).Scan(&rows); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT claim_instance FROM schedules WHERE id = ?`, id).Scan(&claim)
	})
	if err != nil {
		tb.Fatal(err)
	}
	return rows, claim
}

// dsdLog is the payloads of typ in session id's durable log under dir.
func dsdLog(ctx context.Context, tb testing.TB, dir, id, typ string) []string {
	tb.Helper()
	st, err := sqlite.Open(ctx, home.New(dir).DB())
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	rd, err := st.OpenRead(ctx, id)
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, err := rd.Read(ctx, 0, 0, sessionstore.ReadOptions{})
	if err != nil {
		tb.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		if r.Type == typ {
			out = append(out, r.Payload)
		}
	}
	return out
}

// dsdSent is the schedule's message ids the session's inbox admitted, one
// entry per admission. It folds the agent/inbox/spliced records: an insert of
// an id a rouse or revision just discarded is that message moving under its
// id (agent.Inbox.Rouse, Revise), not a new admission.
func dsdSent(ctx context.Context, tb testing.TB, dir, sess string, id schedule.ID) []string {
	tb.Helper()
	var ids []string
	lists := map[agent.List][]string{}
	moving := map[string]bool{}
	for _, p := range dsdLog(ctx, tb, dir, sess, agent.SplicedType.Name()) {
		var s agent.Splice
		if err := json.Unmarshal([]byte(p), &s); err != nil {
			tb.Fatal(err)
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

// dsdCoded fails unless err is target and names code.
func dsdCoded(err, target error, code string) error {
	if !errors.Is(err, target) || !strings.Contains(err.Error(), code) {
		return fmt.Errorf("got %v, want %s", err, code)
	}
	return nil
}

type dsdState struct {
	tb  *sllTB
	ctx context.Context

	// race
	path    string
	homes   [2]*sqlite.Store
	stores  [2]*schedule.Store
	sch     schedule.Schedule
	now     time.Time
	won     int
	first   schedule.Lease
	second  schedule.Lease
	stale   *schedule.Store
	staleDB *sqlite.Store

	// fault
	bin    string
	shared *launcher.Shared
	dir    string
	firstH *launcher.Host
	root   string
	db     *sqlite.Store
	st     *schedule.Store
	sent   []string

	// authority
	set    *scheduletools.Set
	tstore *schedule.Store
	caller agent.Ref
	err    error
}

func (s *dsdState) do(f func() error) error { return sllTry(s.tb, f) }

// ---------------------------------------------------------------------------
// Two instances race one occurrence (DH-T-JOBS-14)
// ---------------------------------------------------------------------------

func (s *dsdState) twoInstancesOnOneFile() error {
	return s.do(func() error {
		s.path = filepath.Join(s.tb.TempDir(), "dsh.db")
		for i := range s.homes {
			h := dsdOpenHome(s.tb, s.ctx, s.path)
			s.tb.Cleanup(func() { _ = h.Close(s.ctx) })
			s.homes[i] = h
			s.stores[i] = dsdOpenStore(s.tb, s.ctx, h)
			s.stores[i].Now = func() time.Time { return dsdT0 }
		}
		if s.homes[0].Instance() == s.homes[1].Instance() {
			return fmt.Errorf("both instances are %q", s.homes[0].Instance())
		}
		return nil
	})
}

func (s *dsdState) aDueScheduleOfSession(sess string) error {
	return s.do(func() error {
		var err error
		s.sch, err = s.stores[0].Create(s.ctx, schedule.Caller{Session: sess}, schedule.CreateRequest{
			Title: "check", Prompt: "check the build",
			Timing: schedule.Timing{Kind: schedule.KindEvery, Ms: time.Minute.Milliseconds()},
			Target: schedule.Target{Kind: schedule.TargetSession, Session: sess}})
		if err != nil {
			return err
		}
		if _, err := s.stores[1].Claim(s.ctx, s.sch.ID, dsdT0); !errors.Is(err, schedule.ErrNotDue) {
			return fmt.Errorf("claim before due: %v, want schedule/not-due", err)
		}
		s.now = dsdT0.Add(61 * time.Second)
		return nil
	})
}

func (s *dsdState) bothClaimAtOnce() error {
	return s.do(func() error {
		var wg sync.WaitGroup
		start := make(chan struct{})
		leases := make([]schedule.Lease, 2)
		errs := make([]error, 2)
		for i, st := range s.stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				leases[i], errs[i] = st.Claim(s.ctx, s.sch.ID, s.now)
			}()
		}
		close(start)
		wg.Wait()
		s.won = -1
		for i, err := range errs {
			if err == nil {
				if s.won >= 0 {
					return fmt.Errorf("both instances claimed: %+v", leases)
				}
				s.won = i
			}
		}
		if s.won < 0 {
			return fmt.Errorf("no instance claimed: %v", errs)
		}
		s.first = leases[s.won]
		s.err = errs[1-s.won]
		return nil
	})
}

func (s *dsdState) oneWinsLoserSees(code string) error {
	if err := dsdCoded(s.err, schedule.ErrClaimed, code); err != nil {
		return fmt.Errorf("the loser: %w", err)
	}
	f := s.first
	if f.Takeover || f.Epoch != 1 || f.MessageID != schedule.MessageID(s.sch.ID, f.Occurrence, 0) ||
		f.Instance != s.homes[s.won].Instance() {
		return fmt.Errorf("the winning lease = %+v", f)
	}
	return nil
}

func (s *dsdState) loserAgainSees(code string) error {
	_, err := s.stores[1-s.won].Claim(s.ctx, s.sch.ID, s.now)
	return dsdCoded(err, schedule.ErrClaimed, code)
}

func (s *dsdState) winnerDies() error {
	return s.homes[s.won].Close(s.ctx)
}

func (s *dsdState) survivorTakesOver() error {
	var err error
	s.second, err = s.stores[1-s.won].Claim(s.ctx, s.sch.ID, s.now)
	if err != nil {
		return fmt.Errorf("takeover: %w", err)
	}
	if !s.second.Takeover || s.second.Epoch != s.first.Epoch+1 || s.second.MessageID != s.first.MessageID ||
		s.second.Instance != s.homes[1-s.won].Instance() {
		return fmt.Errorf("takeover lease = %+v, first %+v", s.second, s.first)
	}
	return nil
}

func (s *dsdState) deadReceiptRefused(code string) error {
	return s.do(func() error {
		// The dead holder's receipt, replayed through a fresh instance.
		s.staleDB = dsdOpenHome(s.tb, s.ctx, s.path)
		s.tb.Cleanup(func() { _ = s.staleDB.Close(s.ctx) })
		s.stale = dsdOpenStore(s.tb, s.ctx, s.staleDB)
		_, err := s.stale.Record(s.ctx, s.first, schedule.Receipt{TargetSession: s.sch.Target.Session}, s.now)
		if err := dsdCoded(err, schedule.ErrStaleClaim, code); err != nil {
			return fmt.Errorf("stale receipt: %w", err)
		}
		if rows, _ := dsdRows(s.ctx, s.tb, s.staleDB, s.sch.ID); rows != 0 {
			return fmt.Errorf("the stale receipt wrote %d delivery rows", rows)
		}
		return nil
	})
}

func (s *dsdState) takeoverReceiptIsOnlyRow() error {
	return s.do(func() error {
		d, err := s.stores[1-s.won].Record(s.ctx, s.second, schedule.Receipt{TargetSession: s.sch.Target.Session}, s.now)
		if err != nil {
			return fmt.Errorf("receipt: %w", err)
		}
		if d.State != schedule.DeliveryEnqueued || d.MessageID != s.first.MessageID {
			return fmt.Errorf("delivery = %+v", d)
		}
		if _, err := s.stores[1-s.won].Record(s.ctx, s.second, schedule.Receipt{}, s.now); !errors.Is(err, schedule.ErrStaleClaim) {
			return fmt.Errorf("a second receipt of the settled lease: %v", err)
		}
		rows, claim := dsdRows(s.ctx, s.tb, s.staleDB, s.sch.ID)
		if rows != 1 || claim != "" {
			return fmt.Errorf("%d delivery rows, claim %q; want 1 and released", rows, claim)
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// Fault between send and receipt delivers once (DH-T-JOBS-15)
// ---------------------------------------------------------------------------

func (s *dsdState) spawn(env ...string) *launcher.Host {
	return s.shared.Spawn(s.tb, launcher.Program{Argv: []string{s.bin, "headless", "hold"}, Env: env, Dir: s.tb.TempDir()})
}

func (s *dsdState) waitFor(what string, h *launcher.Host, ok func() bool) {
	for !ok() {
		select {
		case <-s.ctx.Done():
			s.tb.Fatalf("%s never happened:\n%s", what, h.Stderr.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *dsdState) firstDshHoldsATurn() error {
	return s.do(func() error {
		s.bin = launcher.Build(s.tb, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Minute)
		s.ctx = ctx
		s.tb.Cleanup(cancel)
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			amsSSE(w, amsTool(fmt.Sprintf("s%d", time.Now().UnixNano()), "testkit_sleep", map[string]any{}), amsCalls)
		}))
		s.tb.Cleanup(model.Close)
		s.shared = launcher.SharedHome(s.tb)
		s.dir = s.shared.Home.Root()
		temphome.Layer(s.tb, s.dir, profile.Headless, dsdLayer(model.URL))

		s.firstH = s.spawn(schedule.CrashAfterSendEnv + "=1")
		s.waitFor("the first dsh's held turn", s.firstH, func() bool {
			return strings.Contains(s.firstH.Stderr.String(), "testkit_sleep: running")
		})
		run := amsRunLine.FindStringSubmatch(s.firstH.Stderr.String())
		if run == nil {
			return fmt.Errorf("no run line:\n%s", s.firstH.Stderr.String())
		}
		s.root = run[1]
		return nil
	})
}

func (s *dsdState) oneShotTargetsRoot() error {
	return s.do(func() error {
		var err error
		if s.db, err = sqlite.Open(s.ctx, home.New(s.dir).DB()); err != nil {
			return err
		}
		db := s.db
		s.tb.Cleanup(func() { _ = db.Close(context.Background()) })
		s.st = dsdOpenStore(s.tb, s.ctx, s.db)
		s.sch, err = s.st.Create(s.ctx, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Title: "ping", Prompt: "ping",
			Timing: schedule.Timing{Kind: schedule.KindAfter, Ms: 1000},
			Target: schedule.Target{Kind: schedule.TargetSession, Session: s.root}})
		return err
	})
}

func (s *dsdState) firstKilledBetweenSendAndReceipt() error {
	return s.do(func() error {
		s.waitFor("the first dsh's send", s.firstH, func() bool {
			return strings.Contains(s.firstH.Stderr.String(), "testhook crash after send")
		})
		// The crash: the forced rung alone (TerminateProcess, SIGKILL), with
		// the send durable and its claim held, before any receipt.
		if err := s.firstH.Process.Kill(); err != nil {
			return err
		}
		if !s.firstH.Await(time.Minute) {
			return fmt.Errorf("the first dsh outlived its kill:\n%s", s.firstH.Stderr.String())
		}
		return nil
	})
}

func (s *dsdState) oneMessageNoRowAfterCrash() error {
	return s.do(func() error {
		if rows, claim := dsdRows(s.ctx, s.tb, s.db, s.sch.ID); rows != 0 || claim == "" {
			return fmt.Errorf("after the crash: %d delivery rows, claim %q; want none and the dead claim", rows, claim)
		}
		if ids := dsdSent(s.ctx, s.tb, s.dir, s.root, s.sch.ID); len(ids) != 1 {
			return fmt.Errorf("the target admitted %v before the crash, want one message", ids)
		}
		return nil
	})
}

func (s *dsdState) secondDshResumes() error {
	return s.do(func() error {
		second := s.spawn()
		s.waitFor("the second dsh's receipt", second, func() bool {
			rows, claim := dsdRows(s.ctx, s.tb, s.db, s.sch.ID)
			return rows == 1 && claim == ""
		})
		return nil
	})
}

func (s *dsdState) targetLogHasExactlyOne() error {
	return s.do(func() error {
		s.sent = dsdSent(s.ctx, s.tb, s.dir, s.root, s.sch.ID)
		if len(s.sent) != 1 {
			return fmt.Errorf("the target admitted %v, want exactly one message", s.sent)
		}
		return nil
	})
}

func (s *dsdState) oneReceiptRow() error {
	return s.do(func() error {
		if rows, _ := dsdRows(s.ctx, s.tb, s.db, s.sch.ID); rows != 1 {
			return fmt.Errorf("%d receipts, want 1", rows)
		}
		var receipt string
		if err := s.db.ReadTx(s.ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(s.ctx, `SELECT message_id FROM schedule_deliveries WHERE schedule_id = ?`, s.sch.ID).Scan(&receipt)
		}); err != nil || receipt != s.sent[0] {
			return fmt.Errorf("the receipt is for %q (%v); want the admitted %q", receipt, err, s.sent[0])
		}
		return nil
	})
}

func (s *dsdState) oneShotEnded() error {
	got, err := s.st.Get(s.ctx, schedule.Caller{}, s.sch.ID)
	if err != nil || got.Status != schedule.StatusEnded {
		return fmt.Errorf("the one-shot schedule after its receipt: %+v, %v", got, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Authority confines the model
// ---------------------------------------------------------------------------

func (s *dsdState) sessionsScheduleTool(sess string) error {
	return s.do(func() error {
		h := dsdOpenHome(s.tb, s.ctx, filepath.Join(s.tb.TempDir(), "dsh.db"))
		s.tb.Cleanup(func() { _ = h.Close(s.ctx) })
		s.tstore = dsdOpenStore(s.tb, s.ctx, h)
		s.caller = agent.Ref{Session: session.ID(sess), Incarnation: 1}
		depth := func(agent.Ref) (int, error) { return 0, nil }
		s.set = scheduletools.New(schedule.NewService(s.tstore, nil), depth, scheduletools.NewTurns())
		return nil
	})
}

func (s *dsdState) createFor(target string) (scheduletools.CreateOut, error) {
	return s.set.Create(s.ctx, scheduletools.CreateIn{Title: "check", Prompt: "check the build", RRule: dsdRRule,
		Target: target}, tools.Run{CallID: "c1", Agent: s.caller})
}

func (s *dsdState) triesToTarget(other string) error {
	_, s.err = s.createFor(other)
	return nil
}

func (s *dsdState) isDenied(code string) error {
	return dsdCoded(s.err, authority.ErrOtherSession, code)
}

func (s *dsdState) noScheduleFor(sess string) error {
	all, err := s.tstore.List(s.ctx, schedule.Caller{}, schedule.Query{})
	if err != nil {
		return err
	}
	for _, sch := range all {
		if sch.Target.Session == sess || sch.Creator == sess {
			return fmt.Errorf("a schedule exists for %s: %+v", sess, sch)
		}
	}
	if len(all) != 0 {
		return fmt.Errorf("the denied create left %d schedules", len(all))
	}
	return nil
}

func (s *dsdState) ownSessionStillAllowed() error {
	out, err := s.createFor(scheduletools.TargetThisSession)
	if err != nil {
		return fmt.Errorf("own-session create: %w", err)
	}
	if out.Schedule.Target != string(s.caller.Session) {
		return fmt.Errorf("own-session create targets %q, want %q", out.Schedule.Target, s.caller.Session)
	}
	return nil
}

func InitializeScenario_delegation_schedules_and_workflows_durable_schedules_and_delivery_authority(ctx *godog.ScenarioContext) {
	s := &dsdState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = dsdState{tb: &sllTB{TB: dsdOuterT}, ctx: context.Background()}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if err := s.tb.finish(); err != nil && stepErr == nil {
			return c, fmt.Errorf("scenario cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^two schedule service instances on one temp-home database file$`, s.twoInstancesOnOneFile)
	ctx.Step(`^a schedule of session "([^"]+)" that is due$`, s.aDueScheduleOfSession)
	ctx.Step(`^both instances claim the same due occurrence at once$`, s.bothClaimAtOnce)
	ctx.Step(`^exactly one claim wins and the loser sees "([^"]+)"$`, s.oneWinsLoserSees)
	ctx.Step(`^the loser claiming again while the winner lives sees "([^"]+)"$`, s.loserAgainSees)
	ctx.Step(`^the winning instance dies holding its claim$`, s.winnerDies)
	ctx.Step(`^the surviving instance takes the dead claim over under the same message id$`, s.survivorTakesOver)
	ctx.Step(`^the dead holder's receipt is refused with "([^"]+)"$`, s.deadReceiptRefused)
	ctx.Step(`^the takeover's receipt is recorded as the only delivery row$`, s.takeoverReceiptIsOnlyRow)

	ctx.Step(`^a first dsh process holding a turn on its root session, armed to crash after a schedule send$`, s.firstDshHoldsATurn)
	ctx.Step(`^a one-shot schedule due one second later targets that root session$`, s.oneShotTargetsRoot)
	ctx.Step(`^the first dsh is killed after the send is durable and before its receipt$`, s.firstKilledBetweenSendAndReceipt)
	ctx.Step(`^the target's log has one message from the schedule and the delivery table no row$`, s.oneMessageNoRowAfterCrash)
	ctx.Step(`^a second dsh process resumes on the same home$`, s.secondDshResumes)
	ctx.Step(`^the target's log has exactly one message from the schedule$`, s.targetLogHasExactlyOne)
	ctx.Step(`^the delivery table has exactly one row, the receipt for that message$`, s.oneReceiptRow)
	ctx.Step(`^the one-shot schedule has ended$`, s.oneShotEnded)

	ctx.Step(`^session "([^"]+)"'s schedule tool$`, s.sessionsScheduleTool)
	ctx.Step(`^it tries to create a schedule targeting session "([^"]+)"$`, s.triesToTarget)
	ctx.Step(`^it is denied "([^"]+)"$`, s.isDenied)
	ctx.Step(`^no schedule exists for session "([^"]+)"$`, s.noScheduleFor)
	ctx.Step(`^the same tool may still create a schedule targeting its own session$`, s.ownSessionStillAllowed)
}

//dsh:test DH-T-JOBS-14, DH-T-JOBS-15
func TestE2E_delegation_schedules_and_workflows_durable_schedules_and_delivery_authority(t *testing.T) {
	dsdOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_delegation_schedules_and_workflows_durable_schedules_and_delivery_authority,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"delegation_schedules_and_workflows_durable_schedules_and_delivery_authority.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
