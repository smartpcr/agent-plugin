//go:build e2e

package e2e

// Stage 6.6 "Telemetry Exporter Feedback and Credential Guarded Batch"
// (harness:DSH-M4; impl.md DH-S-35 steps 35.5 to 35.7).
//
//   - "Exporter bounded by bytes and switched off" (service:otlp-sink, TC-22)
//     opens host.otlplog under a sharing-gate telemetry permit toward
//     testkit/otlpsink over a recording egress, emits 1 MiB, then sets the
//     off-switch with one request held in flight.
//   - "Feedback saved locally with versions" (service:sqlite-embedded) runs
//     human.feedback over the modernc SQLite store on a temp home, with the
//     recording egress provided under egress.Key, and reopens the store.
//   - "Guarded 35.7 on Windows and Linux" (lab-bare-metal) runs the real
//     `harness-gate guarded --batch 35.7` on a lab lane that opts in through
//     DSH_E2E_GUARDED_35_7_LANE and requires all four IDs to pass; off the lab
//     it is skipped, saying so.
//   - "Guarded 35.7 rehearsed on this host's lane" (service:os-keychain) always
//     runs: the keychain preflight on this host's real keychain, the batch's
//     authored scenario tests (STORE-1 feedback form, STORE-5, HUMAN-3) as
//     required under dsh-scenario-driver, and the DH-E-HUMAN-3 keychain contract
//     through secret/file over the real keychain.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/otlpsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// tfbModuleRel is the harness module's directory relative to this package.
var tfbModuleRel = filepath.Join("..", "..", "..")

var (
	tfbOuterT   *testing.T
	tfbBG       = context.Background()
	tfbBuildMu  sync.Mutex
	tfbBuildDir string // the testhook dsh and the scenario driver, built once
)

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB for the test kit (otlpsink, egresstest): its
// cleanups run when the scenario ends and its failures fail the scenario.
// ---------------------------------------------------------------------------

type tfbFatal struct{}

type tfbTB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *tfbTB) Helper() {}
func (t *tfbTB) Cleanup(f func()) {
	t.mu.Lock()
	t.cleanups = append(t.cleanups, f)
	t.mu.Unlock()
}
func (t *tfbTB) TempDir() string {
	d, err := os.MkdirTemp("", "dsh-tfb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tfbRemoveAll(d) })
	return d
}
func (t *tfbTB) Error(args ...any)            { t.record(fmt.Sprint(args...)) }
func (t *tfbTB) Errorf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)) }
func (t *tfbTB) Fail()                        { t.record("failed") }
func (t *tfbTB) FailNow()                     { t.record("failed"); panic(tfbFatal{}) }
func (t *tfbTB) Fatal(args ...any)            { t.record(fmt.Sprint(args...)); panic(tfbFatal{}) }
func (t *tfbTB) Fatalf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)); panic(tfbFatal{}) }
func (t *tfbTB) Skip(...any)                  { t.Fatal("skip is not allowed in a required scenario") }
func (t *tfbTB) Skipf(string, ...any)         { t.Fatal("skip is not allowed in a required scenario") }
func (t *tfbTB) SkipNow()                     { t.Fatal("skip is not allowed in a required scenario") }
func (t *tfbTB) Skipped() bool                { return false }
func (t *tfbTB) Setenv(string, string)        { t.Fatal("Setenv is not allowed in a godog scenario") }
func (t *tfbTB) Failed() bool                 { t.mu.Lock(); defer t.mu.Unlock(); return len(t.errs) > 0 }
func (t *tfbTB) record(msg string)            { t.mu.Lock(); t.errs = append(t.errs, msg); t.mu.Unlock() }

func (t *tfbTB) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

func (t *tfbTB) close() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(tfbFatal); !ok {
						panic(r)
					}
				}
			}()
			cs[i]()
		}()
	}
	return t.err()
}

// try runs f, turning a Fatal of the kit into the step's error.
func (t *tfbTB) try(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(tfbFatal); !ok {
				panic(r)
			}
			err = t.err()
		}
	}()
	if err := f(); err != nil {
		return err
	}
	return t.err()
}

func tfbRemoveAll(dir string) {
	for range 40 {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func tfbRandom(prefix string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type tfbState struct {
	tb *tfbTB

	// exporter
	sink     *otlpsink.Sink
	gate     *sharing.Gate
	permit   *sharing.Permit
	egrec    *egresstest.Recorder
	ch       *otlplog.Channel
	outMu    sync.Mutex
	outcomes []otlplog.Outcome
	emitted  int
	before   int
	switched time.Time

	// feedback
	layout       home.Layout
	sid          session.ID
	fb           *feedback.Service
	item         feedback.Item
	closeF       func()
	wantVersions [][3]string

	// guarded 35.7
	probeValue  string
	store1Out   string
	store1Rows  []tfbRow
	store1Err   error
	store1Lists [2][]string
	h3Planted   string
	h3ItemValue string
	h3Account   string
	h3Log       []string
	h3Err       error

	// guarded 35.7 on the lab lane
	labLane   string
	labRecord string
	labOut    string
	labErr    error
}

func (s *tfbState) addOutcome(o otlplog.Outcome) {
	s.outMu.Lock()
	s.outcomes = append(s.outcomes, o)
	s.outMu.Unlock()
}

func (s *tfbState) records(st otlplog.Status) int {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	n := 0
	for _, o := range s.outcomes {
		if o.Status == st {
			n += o.Records
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// Scenario: Exporter bounded by bytes and switched off
// ---------------------------------------------------------------------------

func (s *tfbState) sinkAndPermit() error {
	return s.tb.try(func() error {
		s.sink = otlpsink.New(s.tb)
		s.gate = sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
			sharing.Telemetry: {Enabled: true, Endpoint: s.sink.Origin()},
		}}, nil)
		p, err := s.gate.PermitFor(nil, sharing.Telemetry)
		if err != nil {
			return fmt.Errorf("telemetry permit: %w", err)
		}
		s.permit = p
		s.tb.Cleanup(p.Release)
		s.egrec = egresstest.New(s.tb, s.sink.Origin())
		return nil
	})
}

func (s *tfbState) channelBounded(kib int) error {
	o := otlplog.Defaults(s.sink.Endpoint())
	o.MaxRequestBytes = kib << 10
	o.FlushInterval = 20 * time.Millisecond
	o.Scope = otlplog.Scope{Name: "dsh.e2e"}
	o.OnBatch = s.addOutcome
	ch, err := otlplog.New(s.egrec.Service()).Open(s.permit, o)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	s.ch = ch
	s.tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tfbBG, 5*time.Second)
		defer cancel()
		_ = ch.Shutdown(ctx)
	})
	return nil
}

const tfbBody = 1000

func (s *tfbState) emitMiB(mib int) error {
	body := strings.Repeat("x", tfbBody)
	for sent := 0; sent < mib<<20; sent += len(body) {
		if _, ok := s.ch.Emit(otlplog.Record{EventName: "e2e.record", Body: body, Attrs: []slog.Attr{slog.Int("n", s.emitted)}}); !ok {
			return fmt.Errorf("record %d refused", s.emitted)
		}
		s.emitted++
	}
	return nil
}

func (s *tfbState) sinkReceivesAll() error {
	if !s.sink.Wait(15*time.Second, func(reqs []otlpsink.Request) bool {
		n := 0
		for _, q := range reqs {
			n += len(q.Records)
		}
		return n == s.emitted
	}) {
		return fmt.Errorf("the sink received %d records, want %d", len(s.sink.Records()), s.emitted)
	}
	for i, q := range s.sink.Requests() {
		if q.Err != "" {
			return fmt.Errorf("request %d: %s", i, q.Err)
		}
	}
	return nil
}

func (s *tfbState) batchesWithin(kib int) error {
	for i, q := range s.sink.Requests() {
		if q.Bytes > kib<<10 {
			return fmt.Errorf("request %d is %d bytes, over the %d KiB bound", i, q.Bytes, kib)
		}
	}
	return nil
}

func (s *tfbState) splitOver(n int) error {
	reqs, total := s.sink.Requests(), 0
	for _, q := range reqs {
		total += q.Bytes
	}
	if len(reqs) < n || total < 1<<20 {
		return fmt.Errorf("%d bytes in %d requests: the bound was not exercised", total, len(reqs))
	}
	fmt.Printf("    evidence: %d records in %d requests, %d bytes, largest within bound\n", s.emitted, len(reqs), total)
	return nil
}

func (s *tfbState) holdAndSwitchOff(n int) error {
	s.before = len(s.sink.Requests())
	s.sink.Script(otlpsink.Reply{Hang: true})
	body := strings.Repeat("x", tfbBody)
	for range n {
		if _, ok := s.ch.Emit(otlplog.Record{Body: body}); !ok {
			return errors.New("a record before the switch was refused")
		}
	}
	if !s.sink.Wait(5*time.Second, func(q []otlpsink.Request) bool { return len(q) > s.before }) {
		return errors.New("the held request never arrived")
	}
	s.gate.SetOff(true)
	s.switched = time.Now()
	return nil
}

func (s *tfbState) channelEnds() error {
	select {
	case <-s.ch.Done():
	case <-time.After(5 * time.Second):
		return errors.New("the channel did not end after the off-switch")
	}
	if _, ok := s.ch.Emit(otlplog.Record{Body: "after"}); ok {
		return errors.New("Emit accepted a record after the off-switch")
	}
	return nil
}

func (s *tfbState) inFlightCancelled() error {
	if !s.sink.Wait(5*time.Second, func(q []otlpsink.Request) bool { return q[s.before].Cancelled }) {
		return errors.New("the in-flight request was not cancelled by the off-switch")
	}
	return nil
}

func (s *tfbState) nothingAfterSwitch() error {
	time.Sleep(200 * time.Millisecond)
	reqs := s.sink.Requests()
	for i, q := range reqs {
		if q.At.After(s.switched) {
			return fmt.Errorf("request %d reached the sink after the off-switch", i)
		}
	}
	if len(reqs) != s.before+1 {
		return fmt.Errorf("%d requests, want %d (the held one the last)", len(reqs), s.before+1)
	}
	return nil
}

func (s *tfbState) cancelledAndDelivered(n int) error {
	if got := s.records(otlplog.Cancelled); got != n {
		return fmt.Errorf("%d records reported cancelled, want %d", got, n)
	}
	if got := s.records(otlplog.Delivered); got != s.emitted {
		return fmt.Errorf("%d records reported delivered, want %d", got, s.emitted)
	}
	return nil
}

func (s *tfbState) egressOnlySink() error {
	reqs := s.egrec.Requests()
	if len(reqs) == 0 {
		return errors.New("the recording egress saw no request: the exporter did not go through util/egress")
	}
	for i, r := range reqs {
		if !strings.HasPrefix(fmt.Sprint(r.URL), s.sink.Origin()) {
			return fmt.Errorf("egress request %d went to %v, not the sink", i, r.URL)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Feedback saved locally with versions
// ---------------------------------------------------------------------------

// openFeedback opens the SQLite store on s.layout, a session service and
// human.feedback, with the recording egress under egress.Key.
func (s *tfbState) openFeedback() (*feedback.Service, session.Service, func(), error) {
	st, err := sqlite.OpenHome(tfbBG, s.layout)
	if err != nil {
		return nil, nil, nil, err
	}
	root := cordis.New()
	closeAll := func() { root.Dispose(); _ = st.Close(tfbBG) }
	fail := func(err error) (*feedback.Service, session.Service, func(), error) {
		closeAll()
		return nil, nil, nil, err
	}
	if err := s.egrec.Provide(root); err != nil {
		return fail(err)
	}
	reg := views.New()
	f, err := root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	})
	if err != nil {
		return fail(err)
	}
	if err := f.Wait(); err != nil {
		return fail(err)
	}
	sessions := session.NewService(root, st, session.Config{Folder: reg})
	if _, err := session.Key.Provide(root, sessions); err != nil {
		return fail(err)
	}
	fiber, err := root.Use(feedback.Component, feedback.Config{})
	if err == nil {
		err = fiber.Wait()
	}
	if err != nil {
		return fail(fmt.Errorf("human.feedback: %w", err))
	}
	svc, err := feedback.Key.Get(root)
	if err != nil {
		return fail(err)
	}
	return svc, sessions, closeAll, nil
}

func (s *tfbState) feedbackHome() error {
	return s.tb.try(func() error {
		dir, err := os.MkdirTemp("", "dsh-tfb-home-")
		if err != nil {
			return err
		}
		s.tb.Cleanup(func() { tfbRemoveAll(dir) })
		s.layout = home.New(filepath.Join(dir, "home"))
		if err := home.Ensure(s.layout); err != nil {
			return err
		}
		s.egrec = egresstest.New(s.tb)
		svc, sessions, closeAll, err := s.openFeedback()
		if err != nil {
			return err
		}
		s.fb = svc
		h, err := sessions.Create(tfbBG, nil, session.CreateOptions{Header: session.Header{ID: "s-e2e-fb"}, Scope: scope.Key{}})
		if err != nil {
			closeAll()
			return err
		}
		s.sid = h.ID()
		s.closeF = func() { _ = h.Close(tfbBG); closeAll() }
		s.tb.Cleanup(func() {
			if s.closeF != nil {
				s.closeF()
			}
		})
		return nil
	})
}

func tfbApplied(res feedback.Result, err error) (feedback.Item, error) {
	if err == nil && res.Outcome != feedback.Applied {
		err = fmt.Errorf("outcome %s, want applied", res.Outcome)
	}
	return res.Item, err
}

func (s *tfbState) records_(who, text string) error {
	it, err := tfbApplied(s.fb.Record(tfbBG, s.sid, feedback.By{Principal: who, Channel: "e2e"}, feedback.Remark{Category: "bug", Text: text}))
	if err != nil {
		return err
	}
	if it.Current.Version != 1 || it.State() != feedback.Active {
		return fmt.Errorf("recorded item = %+v, want active version 1", it)
	}
	s.item = it
	return nil
}

func (s *tfbState) edits(who string, version int, text string) error {
	it, err := tfbApplied(s.fb.Record(tfbBG, s.sid, feedback.By{Principal: who}, feedback.Remark{ID: s.item.ID, Category: "bug", Text: text, Version: version}))
	if err != nil {
		return err
	}
	s.item = it
	return nil
}

func (s *tfbState) withdraws(who string, version int) error {
	it, err := tfbApplied(s.fb.Withdraw(tfbBG, s.sid, feedback.By{Principal: who}, s.item.ID, version))
	if err != nil {
		return err
	}
	s.item = it
	return nil
}

func tfbOneItem(fb *feedback.Service, id session.ID) (feedback.Item, error) {
	items, err := fb.List(tfbBG, id)
	if err != nil || len(items) != 1 {
		return feedback.Item{}, fmt.Errorf("list = %+v, %v; want one item", items, err)
	}
	return items[0], nil
}

func (s *tfbState) listShows(state string, n int) error {
	it, err := tfbOneItem(s.fb, s.sid)
	if err != nil {
		return err
	}
	if string(it.State()) != state || len(it.Versions) != n {
		return fmt.Errorf("item state %s with %d versions, want %s with %d", it.State(), len(it.Versions), state, n)
	}
	return nil
}

func tfbVersions(it feedback.Item, want [][3]string) error {
	if len(it.Versions) != len(want) {
		return fmt.Errorf("%d versions, want %d", len(it.Versions), len(want))
	}
	for i, v := range it.Versions {
		w := want[i]
		if v.Version != i+1 || string(v.State) != w[0] || (w[1] != "" && v.Text != w[1]) || v.By.Principal != w[2] || (i > 0 && v.Seq <= it.Versions[i-1].Seq) {
			return fmt.Errorf("version %d = %+v, want %q", i+1, v, w)
		}
	}
	return nil
}

func (s *tfbState) versionsAre(s1, t1, b1, s2, t2, b2, s3, b3 string) error {
	s.wantVersions = [][3]string{{s1, t1, b1}, {s2, t2, b2}, {s3, t2, b3}}
	it, err := tfbOneItem(s.fb, s.sid)
	if err != nil {
		return err
	}
	return tfbVersions(it, s.wantVersions)
}

func (s *tfbState) staleRefused(version int, reason string) error {
	_, err := s.fb.Record(tfbBG, s.sid, feedback.By{Principal: "alice"}, feedback.Remark{ID: s.item.ID, Text: "late", Version: version})
	if string(herr.Kind(err)) != reason {
		return fmt.Errorf("edit at version %d: %v, want %s", version, err, reason)
	}
	return nil
}

func (s *tfbState) withdrawnRefused(reason string) error {
	_, err := s.fb.Record(tfbBG, s.sid, feedback.By{Principal: "alice"}, feedback.Remark{ID: s.item.ID, Text: "again", Version: s.item.Current.Version})
	if string(herr.Kind(err)) != reason {
		return fmt.Errorf("edit of the withdrawn remark: %v, want %s", err, reason)
	}
	return nil
}

func (s *tfbState) reopenedSame(n int) error {
	s.closeF()
	s.closeF = nil
	svc, _, closeAll, err := s.openFeedback()
	if err != nil {
		return fmt.Errorf("reopen: %w", err)
	}
	s.closeF = closeAll
	it, err := tfbOneItem(svc, s.sid)
	if err != nil {
		return fmt.Errorf("after reopening the store: %w", err)
	}
	if len(it.Versions) != n || it.State() != feedback.StateWithdrawn {
		return fmt.Errorf("after reopening: %s with %d versions", it.State(), len(it.Versions))
	}
	if _, err := os.Stat(filepath.Join(s.layout.Root(), home.DBName)); err != nil {
		return fmt.Errorf("the SQLite database is not under the home: %w", err)
	}
	return tfbVersions(it, s.wantVersions)
}

func (s *tfbState) noNetwork() error {
	if n, m := len(s.egrec.Requests()), len(s.egrec.Lookups()); n+m != 0 {
		return fmt.Errorf("%d requests and %d lookups, want none", n, m)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Guarded 35.7 on Windows and Linux
// ---------------------------------------------------------------------------

var (
	tfbBatchFile    = filepath.Join(tfbModuleRel, "..", "..", "tools", "harness-gate", "guarded", "batch.go")
	tfbInputsFile   = filepath.Join(tfbModuleRel, "..", "..", "tools", "harness-gate", "inputs", "guarded-dh-s-35.env")
	tfbEvidenceFile = filepath.Join(tfbModuleRel, "..", "..", "docs", "stories", "harness-DSH-M4", "evidence", "DH-S-35.md")
)

func (s *tfbState) gateDeclares(a, b, c, d string) error {
	raw, err := os.ReadFile(tfbBatchFile)
	if err != nil {
		return err
	}
	_, rest, ok := strings.Cut(string(raw), `"35.7": {`)
	block, _, closed := strings.Cut(rest, "\n\t},")
	if !ok || !closed {
		return fmt.Errorf("the gate's batch table %s has no batch 35.7", tfbBatchFile)
	}
	ids := fmt.Sprintf(`IDs:\s*\[\]string\{%q, %q, %q, %q\}`, a, b, c, d)
	for _, want := range []string{`Step:\s*"35\.7"`, ids, `Lanes:\s*\[\]Lane\{WSL, Windows\}`, `Keychain:\s*true`, `SecretScan:\s*true`, `"DH-E-STORE-1":\s*FeedbackFormTest`} {
		if !regexp.MustCompile(want).MatchString(block) {
			return fmt.Errorf("the gate's batch 35.7 lacks %s:\n%s", want, block)
		}
	}
	return nil
}

func (s *tfbState) hostIsLane() error {
	switch runtime.GOOS {
	case "windows", "linux":
		return nil
	}
	return fmt.Errorf("batch 35.7 runs on the Windows and Linux (WSL) lanes, not %s (macOS returns with its stage)", runtime.GOOS)
}

// osKeychainPreflight is the batch's os-keychain preflight through the
// product's backend: a probe item stored, read back, deleted, verified gone.
func (s *tfbState) osKeychainPreflight() error {
	ring := keychain.System()
	account := keychain.ProbePrefix + tfbRandom("e2e-")[:24]
	s.probeValue = tfbRandom("")
	if err := ring.Set(keychain.Service, account, s.probeValue); err != nil {
		return fmt.Errorf("os-keychain preflight: store: %v", err)
	}
	got, gerr := ring.Get(keychain.Service, account)
	if derr := ring.Delete(keychain.Service, account); derr != nil {
		return fmt.Errorf("os-keychain preflight: delete of %s: %v", account, derr)
	}
	if gerr != nil || got != s.probeValue {
		return fmt.Errorf("os-keychain preflight: read back failed or differs (%v)", gerr)
	}
	if _, err := ring.Get(keychain.Service, account); !errors.Is(err, keychain.ErrNotFound) {
		return fmt.Errorf("os-keychain preflight: verify gone: %v", err)
	}
	fmt.Printf("    evidence: os-keychain: %s/%s stored, read back, deleted and verified gone\n", keychain.Service, account)
	return nil
}

// tfbRow is a scenario report row (testkit/scenario.Row).
type tfbRow struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason"`
	OS     string `json:"os"`
}

func tfbExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// tfbBuilds builds the testhook dsh (DSH_BIN) and dsh-scenario-driver once,
// as the guarded runner does.
func tfbBuilds() (string, error) {
	tfbBuildMu.Lock()
	defer tfbBuildMu.Unlock()
	for _, b := range [][]string{
		{"build", "-tags", "testhook", "-o", filepath.Join(tfbBuildDir, tfbExe("dsh")), "./cmd/dsh"},
		{"build", "-tags", "testhook,e2e", "-o", filepath.Join(tfbBuildDir, tfbExe("dsh-scenario-driver")), "./internal/testkit/scenariodriver/cmd/dsh-scenario-driver"},
	} {
		if _, err := os.Stat(b[4]); err == nil {
			continue
		}
		cmd := exec.Command("go", b...)
		cmd.Dir = tfbModuleRel
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("go %s: %v\n%s", strings.Join(b, " "), err, out)
		}
	}
	return tfbBuildDir, nil
}

// tfbInputs are the batch's committed DH-E-STORE-1 templates.
func tfbInputs() ([]string, error) {
	raw, err := os.ReadFile(tfbInputsFile)
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`^(DSH_SCENARIO_STORE1_\w+)='(.*)'$`)
	var env []string
	for _, l := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if m := re.FindStringSubmatch(l); m != nil {
			env = append(env, m[1]+"="+m[2])
		}
	}
	if len(env) < 8 {
		return nil, fmt.Errorf("%s holds %d STORE1 templates, want 8", tfbInputsFile, len(env))
	}
	return env, nil
}

func tfbListing(root string) []string {
	var names []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if rel, rerr := filepath.Rel(root, p); rerr == nil && rel != "." {
			names = append(names, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(names)
	return names
}

// tfbBatchTests are the batch's authored scenario tests the rehearsal runs as
// required: STORE-1 in its feedback form, STORE-5 and the HUMAN-3 venue form.
var tfbBatchTests = map[string]string{
	"DH-E-STORE-1": "TestTwoProcessesFileFeedbackAcrossATakeover",
	"DH-E-STORE-5": "TestNonHolderFollowsAndHandsItsHolderAChange",
	"DH-E-HUMAN-3": "TestStoredKeyStaysInTheKeychain",
}

// tfbWarm runs one serve, pid and kill cycle of the freshly built driver and dsh
// on a throwaway home before the required run. A first launch of a new binary
// can be slow (an on-access scan, a cold page cache) and would otherwise be
// charged to the scenario's fixed 30 s serve wait (scenariodriver.ServeWait).
func tfbWarm(bin string, env []string, scratch string) error {
	driver := filepath.Join(bin, tfbExe("dsh-scenario-driver"))
	warm := filepath.Join(scratch, "warm-home")
	ctx, cancel := context.WithTimeout(tfbBG, 3*time.Minute)
	defer cancel()
	serve := exec.CommandContext(ctx, driver, "serve", "--home", warm, "--proc", "warm", "--replay", "1")
	serve.Env, serve.Dir = env, scratch
	var serveOut bytes.Buffer
	serve.Stdout, serve.Stderr = &serveOut, &serveOut
	serve.WaitDelay = 10 * time.Second
	if err := serve.Start(); err != nil {
		return fmt.Errorf("warm-up: starting %s serve: %w", driver, err)
	}
	defer func() { _ = serve.Process.Kill(); _ = serve.Wait() }()
	run := func(args ...string) (string, error) {
		c := exec.CommandContext(ctx, driver, args...)
		c.Env, c.Dir = env, scratch
		out, err := c.CombinedOutput()
		return string(out), err
	}
	var last string
	for range 3 {
		out, err := run("pid", "--await-serve", "--home", warm, "--proc", "warm")
		if err == nil {
			fmt.Printf("    evidence: warm-up: the built dsh served once on a throwaway home (%s)\n", strings.TrimSpace(out))
			_, _ = run("kill", "--home", warm, "--proc", "warm")
			return nil
		}
		last = out
	}
	return fmt.Errorf("warm-up: the built dsh did not serve within 3 x 30 s on this host:\n%s\nserve: %s", last, serveOut.String())
}

func (s *tfbState) runsBatch() error {
	if dl, ok := tfbOuterT.Deadline(); ok && time.Until(dl) < 15*time.Minute {
		return fmt.Errorf("only %s of the go test deadline remains; the batch run needs 15m: rerun with a larger -timeout", time.Until(dl).Round(time.Second))
	}
	bin, err := tfbBuilds()
	if err != nil {
		return err
	}
	inputs, err := tfbInputs()
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "dsh-s35-")
	if err != nil {
		return err
	}
	s.tb.Cleanup(func() { tfbRemoveAll(scratch) })
	tmp, report := filepath.Join(scratch, "tmp"), filepath.Join(scratch, "report.jsonl")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	s.store1Lists[0] = tfbListing(tmp)
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch uk := strings.ToUpper(k); {
		case uk == "PATH", uk == "TMP", uk == "TEMP", uk == "TMPDIR", uk == "DSH_HOME", uk == "DSH_BIN",
			strings.HasPrefix(uk, "DSH_SCENARIO"), strings.HasPrefix(uk, "DSH_REQUIRE_SCENARIOS"):
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "DSH_BIN="+filepath.Join(bin, tfbExe("dsh")))
	warmTmp := filepath.Join(scratch, "warm-tmp")
	if err := os.Mkdir(warmTmp, 0o700); err != nil {
		return err
	}
	if err := tfbWarm(bin, append(slices.Clone(env), "TMP="+warmTmp, "TEMP="+warmTmp, "TMPDIR="+warmTmp), scratch); err != nil {
		return err
	}
	ids := []string{"DH-E-STORE-1", "DH-E-STORE-5", "DH-E-HUMAN-3"}
	var tests []string
	for _, id := range ids {
		tests = append(tests, tfbBatchTests[id])
	}
	ctx, cancel := context.WithTimeout(tfbBG, 11*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-tags", "scenario", "-count=1", "-p", "1", "-v", "-timeout", "10m",
		"-run", "^("+strings.Join(tests, "|")+")$", "./internal/testkit/scenarios/")
	cmd.Dir = tfbModuleRel
	cmd.WaitDelay = 30 * time.Second
	env = append(env, "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp,
		"DSH_REQUIRE_SCENARIOS="+strings.Join(ids, ","), "DSH_SCENARIO_REPORT="+report)
	cmd.Env = append(env, inputs...)
	raw, runErr := cmd.CombinedOutput()
	s.store1Out, s.store1Err = string(raw), runErr
	s.store1Lists[1] = tfbListing(tmp)
	fmt.Printf("    [batch 35.7 scenario tests: %s]\n      %s\n", strings.Join(tests, ", "),
		strings.ReplaceAll(strings.TrimRight(s.store1Out, "\n"), "\n", "\n      "))
	f, err := os.Open(report)
	if err != nil {
		return fmt.Errorf("the batch run wrote no report (%v): %w", runErr, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var row tfbRow
		if json.Unmarshal(sc.Bytes(), &row) == nil && row.Kind == "scenario" {
			s.store1Rows = append(s.store1Rows, row)
		}
	}
	return nil
}

func (s *tfbState) h3logf(format string, args ...any) {
	l := fmt.Sprintf(format, args...)
	s.h3Log = append(s.h3Log, l)
	fmt.Println("    evidence: DH-E-HUMAN-3:", strings.ReplaceAll(l, "\n", "\n      "))
}

// runsHuman3 is the DH-E-HUMAN-3 keychain contract on a scratch home over the
// real keychain: before set no item; after set exactly the store's item, no
// file under the home holds K and a restarted store reads K back with
// protection keychain; after the reset the item is gone and the store refuses.
func (s *tfbState) runsHuman3() error {
	s.h3Err = s.human3()
	return nil
}

func (s *tfbState) human3() error {
	dir, err := os.MkdirTemp("", "dsh-h3-")
	if err != nil {
		return err
	}
	s.tb.Cleanup(func() { tfbRemoveAll(dir) })
	layout := home.New(filepath.Join(dir, "home"))
	if err := home.Ensure(layout); err != nil {
		return err
	}
	ring, secrets := keychain.System(), layout.Secrets()
	item := keychain.Key(ring, secrets)
	s.h3Account = item.Account()
	s.tb.Cleanup(func() { _ = item.Delete(tfbBG) })
	ref, err := secret.Parse("secret://dsh-e2e/test-key")
	if err != nil {
		return err
	}
	s.h3Planted = tfbRandom("dsh-human3-")
	open := func() *file.Store { return file.New(secrets, file.Options{Keys: item}) }
	itemCount := func() (int, error) {
		v, err := ring.Get(keychain.Service, s.h3Account)
		switch {
		case errors.Is(err, keychain.ErrNotFound):
			return 0, nil
		case err != nil:
			return 0, err
		}
		s.h3ItemValue = v
		return 1, nil
	}

	s.h3logf("home before: %q", tfbListing(layout.Root()))
	if n, err := itemCount(); err != nil || n != 0 {
		return fmt.Errorf("keychain listing before set: %d items of %s, %v; want 0", n, s.h3Account, err)
	}
	s.h3logf("keychain before set: items=0 (%s/%s)", keychain.Service, s.h3Account)
	if _, err := open().Set(tfbBG, ref, secret.NewValue(s.h3Planted), secret.AnyRevision); err != nil {
		return fmt.Errorf("set: %w", err)
	}
	if n, err := itemCount(); err != nil || n != 1 {
		return fmt.Errorf("keychain listing after set: %d items, %v; want 1", n, err)
	}
	if strings.Contains(s.h3ItemValue, s.h3Planted) {
		return errors.New("the keychain item holds K itself, not the store's data key")
	}
	s.h3logf("keychain after set: items=1 protection=%s", keychain.Protection)
	var holding []string
	_ = filepath.WalkDir(layout.Root(), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, rerr := os.ReadFile(p); rerr == nil && bytes.Contains(b, []byte(s.h3Planted)) {
				holding = append(holding, p)
			}
		}
		return nil
	})
	if len(holding) > 0 {
		return fmt.Errorf("files under the home hold K: %q", holding)
	}
	if _, err := os.Lstat(filepath.Join(secrets, file.KeyFileName)); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("a keychain store left %s beside it: %v", file.KeyFileName, err)
	}
	again := open()
	v, err := again.Get(tfbBG, ref)
	if err != nil || v.Reveal() != s.h3Planted {
		return fmt.Errorf("a restarted store does not read K back: %v", err)
	}
	if st, err := again.Stat(tfbBG, ref); err != nil || !st.Present || st.Protection != keychain.Protection {
		return fmt.Errorf("Stat after restart = %+v, %v; want present, protection keychain", st, err)
	}
	s.h3logf("restarted store read K back with protection keychain; no file under the home holds K")
	if err := item.Delete(tfbBG); err != nil {
		return fmt.Errorf("reset: %w", err)
	}
	if n, err := itemCount(); err != nil || n != 0 {
		return fmt.Errorf("keychain listing after reset: %d items, %v; want 0", n, err)
	}
	if _, err := open().Get(tfbBG, ref); !herr.Has(err, secret.ReasonKeyMissing) {
		return fmt.Errorf("Get after reset = %v, want %s", err, secret.ReasonKeyMissing)
	}
	s.h3logf("keychain after reset: items=0; the store reports %s", secret.ReasonKeyMissing)
	s.h3logf("home after: %q", tfbListing(layout.Root()))
	return nil
}

func (s *tfbState) store1Records(want string) error {
	var rows []tfbRow
	for _, r := range s.store1Rows {
		if r.ID == "DH-E-STORE-1" {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		return fmt.Errorf("the run reported %d DH-E-STORE-1 rows, want 1: %+v (go test: %v)", len(rows), s.store1Rows, s.store1Err)
	}
	verdict := map[string]string{"passed": "pass", "failed": "fail", "skipped": "skip"}[rows[0].Result]
	fmt.Printf("    evidence: row: | DH-E-STORE-1 | %s | rehearsal | required | scratch home | | %s | |\n", rows[0].OS, verdict)
	if verdict != want || rows[0].OS != runtime.GOOS {
		return fmt.Errorf("DH-E-STORE-1 recorded %q on %s (%s), want %q on %s", verdict, rows[0].OS, rows[0].Reason, want, runtime.GOOS)
	}
	if !strings.Contains(s.store1Out, "--- PASS: "+tfbBatchTests["DH-E-STORE-1"]) {
		return fmt.Errorf("go test did not report %s passed (go test: %v)", tfbBatchTests["DH-E-STORE-1"], s.store1Err)
	}
	for _, m := range regexp.MustCompile(`--- (FAIL|SKIP): (\S+)`).FindAllStringSubmatch(s.store1Out, -1) {
		if m[1] == "SKIP" || (m[2] != tfbBatchTests["DH-E-STORE-5"] && m[2] != tfbBatchTests["DH-E-HUMAN-3"]) {
			return fmt.Errorf("the batch run reported %s %s; only the STORE-5 and HUMAN-3 venue forms may fail, and none may skip", m[1], m[2])
		}
	}
	return nil
}

// failsClosed: a batch scenario whose venue inputs the product cannot supply yet
// ran as required and failed at its first missing input; it neither passed nor
// skipped.
func (s *tfbState) failsClosed(id, input string) error {
	var rows []tfbRow
	for _, r := range s.store1Rows {
		if r.ID == id {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		return fmt.Errorf("the run reported %d %s rows, want 1: %+v", len(rows), id, s.store1Rows)
	}
	fmt.Printf("    evidence: row: | %s | %s | rehearsal | required | scratch home | | %s (%s) | |\n", id, rows[0].OS, rows[0].Result, rows[0].Reason)
	if rows[0].Result != "failed" || !strings.HasPrefix(rows[0].Reason, input+" is not set") {
		return fmt.Errorf("%s recorded %q (%s); want failed closed at %s", id, rows[0].Result, rows[0].Reason, input)
	}
	if !strings.Contains(s.store1Out, "--- FAIL: "+tfbBatchTests[id]) {
		return fmt.Errorf("go test did not report %s failed", tfbBatchTests[id])
	}
	return nil
}

// llm6NoTest: no scenario test claims DH-E-LLM-6 yet (its keyless binding is open
// question m4-llm6-guarded-binding), so no run can record it; the scan is proved
// live by finding the batch's authored IDs.
func (s *tfbState) llm6NoTest() error {
	dir := filepath.Join(tfbModuleRel, "internal", "testkit", "scenarios")
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("no scenario tests under %s: %v", dir, err)
	}
	re := regexp.MustCompile(`(?m)^//dsh:scenario(?:-form)?\s+(DH-E-[A-Z0-9]+-\d+)\b`)
	found := map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
			found[m[1]] = true
		}
	}
	for _, id := range []string{"DH-E-STORE-1", "DH-E-STORE-5", "DH-E-HUMAN-3"} {
		if !found[id] {
			return fmt.Errorf("the scan found no //dsh:scenario %s; it cannot be trusted", id)
		}
	}
	if found["DH-E-LLM-6"] {
		return errors.New("a scenario test now claims DH-E-LLM-6: run it in the batch instead of recording it unrun")
	}
	fmt.Println("    evidence: DH-E-LLM-6: no //dsh:scenario test (binding m4-llm6-guarded-binding open); not run")
	return nil
}

func (s *tfbState) human3Records(want string) error {
	verdict := "pass"
	if s.h3Err != nil {
		verdict = "fail"
	}
	fmt.Printf("    evidence: row: | DH-E-HUMAN-3 (keychain contract) | %s | rehearsal | required | scratch home, OS keychain | | %s | |\n", runtime.GOOS, verdict)
	if verdict != want {
		return fmt.Errorf("DH-E-HUMAN-3 keychain contract recorded %q, want %q: %v", verdict, want, s.h3Err)
	}
	return nil
}

func (s *tfbState) listingsLogged() error {
	if !strings.Contains(s.store1Out, "evidence: log of ") {
		return errors.New("the DH-E-STORE-1 run logged no evidence of its session log")
	}
	fmt.Printf("    evidence: DH-E-STORE-1 scratch before: %q\n    evidence: DH-E-STORE-1 scratch after: %q\n", s.store1Lists[0], s.store1Lists[1])
	if len(s.store1Lists[0]) != 0 {
		return fmt.Errorf("the scratch was not empty before the run: %q", s.store1Lists[0])
	}
	var before, after bool
	for _, l := range s.h3Log {
		before = before || strings.HasPrefix(l, "home before: ")
		after = after || strings.HasPrefix(l, "home after: ")
	}
	if !before || !after {
		return errors.New("the DH-E-HUMAN-3 contract logged no home listing before and after")
	}
	return nil
}

func (s *tfbState) secretScan() error {
	records := map[string]string{"batch run": s.store1Out, "DH-E-HUMAN-3 log": strings.Join(s.h3Log, "\n")}
	for _, r := range s.store1Rows {
		records["batch report"] += fmt.Sprintf("%+v\n", r)
	}
	if s.h3Err != nil {
		records["DH-E-HUMAN-3 error"] = s.h3Err.Error()
	}
	values := map[string]string{"planted K": s.h3Planted, "probe value": s.probeValue, "keychain item value": s.h3ItemValue}
	for vn, v := range values {
		if len(v) < 8 {
			return fmt.Errorf("the secret scan has no %s to look for", vn)
		}
		for rn, rec := range records {
			if strings.Contains(rec, v) {
				return fmt.Errorf("secret scan: the %s appears in the %s", vn, rn)
			}
		}
	}
	fmt.Printf("    evidence: secret scan: %d values over %d records, none found\n", len(values), len(records))
	return nil
}

func (s *tfbState) noItemLeft() error {
	if _, err := keychain.System().Get(keychain.Service, s.h3Account); !errors.Is(err, keychain.ErrNotFound) {
		return fmt.Errorf("the keychain still answers for %s/%s: %v", keychain.Service, s.h3Account, err)
	}
	return nil
}

// evidenceHonest reads the 35.7 rows of evidence/DH-S-35.md: every ID has a
// Windows and a Linux (WSL) row, and a row that says pass names its commit.
func (s *tfbState) evidenceHonest() error {
	raw, err := os.ReadFile(tfbEvidenceFile)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, l := range strings.Split(string(raw), "\n") {
		c := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), "|")
		if len(c) < 7 {
			continue
		}
		for i := range c {
			c[i] = strings.TrimSpace(c[i])
		}
		id, variant, commit, result := c[0], c[1], c[5], c[6]
		if !slices.Contains([]string{"DH-E-STORE-5", "DH-E-HUMAN-3", "DH-E-LLM-6", "DH-E-STORE-1"}, id) || variant == "macOS" {
			continue
		}
		seen[id+"|"+variant] = true
		if strings.HasPrefix(result, "pass") && commit == "" {
			return fmt.Errorf("the DH-S-35 evidence claims %s on %s %q with no commit", id, variant, result)
		}
	}
	for _, id := range []string{"DH-E-STORE-5", "DH-E-HUMAN-3", "DH-E-LLM-6", "DH-E-STORE-1"} {
		for _, v := range []string{"Windows", "Linux (WSL)"} {
			if !seen[id+"|"+v] {
				return fmt.Errorf("the DH-S-35 evidence has no %s row for %s", v, id)
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Guarded 35.7 on Windows and Linux (lab-bare-metal)
// ---------------------------------------------------------------------------

// tfbLabLaneEnv opts a lab lane machine in; the lab jobs of
// e2e-connectors-plugins-credentials-and-operations.yml set it.
const tfbLabLaneEnv = "DSH_E2E_GUARDED_35_7_LANE"

var tfbLaneVariant = map[string]string{"windows": "Windows", "wsl": "Linux (WSL)"}

func (s *tfbState) labOptIn() error {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(tfbLabLaneEnv)))
	if v == "" {
		msg := fmt.Sprintf("guarded 35.7 lab scenario: skipped off the lab (%s unset; the forge-lab-hw dsh-m4-guarded lane jobs set it to windows or wsl)", tfbLabLaneEnv)
		fmt.Println("    " + msg)
		tfbOuterT.Log(msg)
		return godog.ErrSkip
	}
	want := map[string]string{"windows": "windows", "wsl": "linux"}[v]
	if want == "" || want != runtime.GOOS {
		return fmt.Errorf("%s=%q does not name this host's lane (GOOS %s): want windows or wsl", tfbLabLaneEnv, v, runtime.GOOS)
	}
	s.labLane = v
	return nil
}

// tfbEnvFile reads the committed 35.7 inputs file (NAME='VALUE' lines).
func tfbEnvFile() (map[string]string, error) {
	raw, err := os.ReadFile(tfbInputsFile)
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`^([A-Z_][A-Z0-9_]*)='(.*)'$`)
	out := map[string]string{}
	for _, l := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if m := re.FindStringSubmatch(l); m != nil {
			out[m[1]] = m[2]
		}
	}
	return out, nil
}

func (s *tfbState) labRuns() error {
	if dl, ok := tfbOuterT.Deadline(); ok && time.Until(dl) < 115*time.Minute {
		return fmt.Errorf("only %s of the go test deadline remains; the guarded batch needs 115m: rerun with -timeout 150m", time.Until(dl).Round(time.Second))
	}
	repo, err := filepath.Abs(filepath.Join(tfbModuleRel, "..", ".."))
	if err != nil {
		return err
	}
	inputs, err := tfbEnvFile()
	if err != nil {
		return err
	}
	env := os.Environ()
	for k, v := range inputs {
		if _, set := os.LookupEnv(k); !set {
			env = append(env, k+"="+v)
		}
	}
	scratch, err := os.MkdirTemp("", "dsh-s35-lab-")
	if err != nil {
		return err
	}
	s.tb.Cleanup(func() { tfbRemoveAll(scratch) })
	record := filepath.Join(scratch, "DH-S-35-"+s.labLane+".md")
	ctx, cancel := context.WithTimeout(tfbBG, 110*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "run", ".", "guarded", "--root", repo, "--batch", "35.7", "--lane", s.labLane, "--evidence", record)
	cmd.Dir, cmd.Env, cmd.WaitDelay = filepath.Join(repo, "tools", "harness-gate"), env, 30*time.Second
	raw, runErr := cmd.CombinedOutput()
	s.labOut, s.labErr = string(raw), runErr
	rec, err := os.ReadFile(record)
	s.labRecord = string(rec)
	fmt.Printf("    [harness-gate guarded --batch 35.7 --lane %s]\n      %s\n    [record]\n      %s\n", s.labLane,
		strings.ReplaceAll(strings.TrimRight(s.labOut, "\n"), "\n", "\n      "),
		strings.ReplaceAll(strings.TrimRight(s.labRecord, "\n"), "\n", "\n      "))
	if err != nil {
		return fmt.Errorf("the guarded run wrote no record (%v): %w", runErr, err)
	}
	return nil
}

func (s *tfbState) labExits0() error {
	if s.labErr != nil {
		return fmt.Errorf("harness-gate guarded --batch 35.7 failed on the %s lane: %v", s.labLane, s.labErr)
	}
	head, err := exec.Command("git", "-C", filepath.Join(tfbModuleRel, "..", ".."), "rev-parse", "HEAD").Output()
	if err != nil || len(strings.TrimSpace(string(head))) < 7 {
		return fmt.Errorf("git rev-parse HEAD: %v", err)
	}
	sha7 := strings.TrimSpace(string(head))[:7]
	n := 0
	for _, l := range strings.Split(s.labRecord, "\n") {
		if strings.Contains(l, "row: | ") && strings.Contains(l, "| "+tfbLaneVariant[s.labLane]+" |") {
			n++
			if !strings.Contains(l, "| "+sha7+" |") {
				return fmt.Errorf("a row does not name commit %s: %s", sha7, l)
			}
		}
	}
	if n == 0 {
		return fmt.Errorf("the record has no %s row", tfbLaneVariant[s.labLane])
	}
	return nil
}

func (s *tfbState) labRows(a, b, c, d, want string) error {
	for _, id := range []string{a, b, c, d} {
		re := regexp.MustCompile(`row: \| ` + regexp.QuoteMeta(id) + ` \| ` + regexp.QuoteMeta(tfbLaneVariant[s.labLane]) +
			` \| guarded \| required \| [^|]* \| [0-9a-f]{7} \| ` + regexp.QuoteMeta(want) + ` \|`)
		if !re.MatchString(s.labRecord) {
			return fmt.Errorf("the record has no %q row for %s on %s", want, id, tfbLaneVariant[s.labLane])
		}
	}
	return nil
}

func (s *tfbState) labListings() error {
	for _, want := range []string{"scratch before: ", "scratch after: ", "inputs: batch 35.7: the OS keychain stored, read back, deleted and verified gone a probe item"} {
		if !strings.Contains(s.labRecord, want) {
			return fmt.Errorf("the record lacks %q", want)
		}
	}
	return nil
}

func (s *tfbState) labSecrets() error {
	if !strings.Contains(s.labRecord, "secrets: passed: ") {
		return errors.New("the record's secret scan did not pass")
	}
	n := 0
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		uk := strings.ToUpper(k)
		if len(v) < 8 || !(strings.Contains(uk, "TOKEN") || strings.Contains(uk, "SECRET") || strings.Contains(uk, "PASSWORD") || strings.HasSuffix(uk, "_KEY")) {
			continue
		}
		n++
		if strings.Contains(s.labRecord, v) || strings.Contains(s.labOut, v) {
			return fmt.Errorf("secret scan: the value of %s appears in the guarded record or output", k)
		}
	}
	// This step only runs on an opted-in lab lane; a scan that looked for no
	// value is missing evidence, never a pass.
	if n == 0 {
		return fmt.Errorf("secret scan checked nothing: no credential variable (name containing TOKEN, SECRET or PASSWORD, or ending _KEY, value of 8+ characters) is set on the %s lane; map the lane's credentials into the job env", s.labLane)
	}
	fmt.Printf("    evidence: secret scan: %d credential values of the environment, none in the record\n", n)
	return nil
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_telemetry_exporter_feedback_and_credential_guarded_batch(ctx *godog.ScenarioContext) {
	s := &tfbState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if tfbOuterT == nil || tfbBuildDir == "" {
			return c, errors.New("the suite must run from TestE2E_connectors_plugins_credentials_and_operations_telemetry_exporter_feedback_and_credential_guarded_batch")
		}
		*s = tfbState{tb: &tfbTB{TB: tfbOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if cerr := s.tb.close(); cerr != nil && err == nil {
			return c, fmt.Errorf("scenario cleanup: %w", cerr)
		}
		return c, nil
	})

	ctx.Step(`^the OTLP sink and a telemetry permit from the sharing gate naming it$`, s.sinkAndPermit)
	ctx.Step(`^an exporter channel to the sink bounded at (\d+) KiB per request$`, s.channelBounded)
	ctx.Step(`^(\d+) MiB of records are emitted$`, s.emitMiB)
	ctx.Step(`^the sink receives every emitted record$`, s.sinkReceivesAll)
	ctx.Step(`^each received batch is within the (\d+) KiB bound$`, s.batchesWithin)
	ctx.Step(`^the bound split the records over at least (\d+) requests$`, s.splitOver)
	ctx.Step(`^a request is held in flight with (\d+) more records queued and the off-switch is set$`, s.holdAndSwitchOff)
	ctx.Step(`^the channel ends and refuses a further record$`, s.channelEnds)
	ctx.Step(`^the in-flight request is cancelled$`, s.inFlightCancelled)
	ctx.Step(`^no request reaches the sink after the switch$`, s.nothingAfterSwitch)
	ctx.Step(`^(\d+) records are reported cancelled and every earlier record delivered$`, s.cancelledAndDelivered)
	ctx.Step(`^every request the exporter made went to the sink$`, s.egressOnlySink)

	ctx.Step(`^a temp home with the SQLite store, one session and human\.feedback over a recording egress that allows nothing$`, s.feedbackHome)
	ctx.Step(`^"([^"]+)" records remark "([^"]+)"$`, s.records_)
	ctx.Step(`^"([^"]+)" edits it at version (\d+) to "([^"]+)"$`, s.edits)
	ctx.Step(`^"([^"]+)" withdraws it at version (\d+)$`, s.withdraws)
	ctx.Step(`^the list shows one item "([^"]+)" with (\d+) versions$`, s.listShows)
	ctx.Step(`^the versions are "([^"]+)" "([^"]+)" by "([^"]+)", "([^"]+)" "([^"]+)" by "([^"]+)" and "([^"]+)" by "([^"]+)", in rising seq$`, s.versionsAre)
	ctx.Step(`^an edit at version (\d+) is refused "([^"]+)"$`, s.staleRefused)
	ctx.Step(`^an edit of the withdrawn remark is refused "([^"]+)"$`, s.withdrawnRefused)
	ctx.Step(`^the store reopened on the same home lists the same (\d+) versions$`, s.reopenedSame)
	ctx.Step(`^no network call was attempted$`, s.noNetwork)

	ctx.Step(`^the gate declares batch 35\.7 running "([^"]+)", "([^"]+)", "([^"]+)" and "([^"]+)" on the WSL and Windows lanes with the keychain preflight and a secret scan$`, s.gateDeclares)
	ctx.Step(`^this host is one of the batch's lanes$`, s.hostIsLane)
	ctx.Step(`^the os-keychain preflight stores, reads back and deletes a probe item on this host's keychain$`, s.osKeychainPreflight)
	ctx.Step(`^the batch runs DH-E-STORE-1, DH-E-STORE-5 and DH-E-HUMAN-3 as required scenarios on scratch homes with the committed 35\.7 inputs$`, s.runsBatch)
	ctx.Step(`^the batch runs the DH-E-HUMAN-3 keychain contract on a scratch home over this host's keychain$`, s.runsHuman3)
	ctx.Step(`^DH-E-STORE-1 records "([^"]+)" on this host's lane$`, s.store1Records)
	ctx.Step(`^"([^"]+)" fails closed on this host's lane naming "([^"]+)"$`, s.failsClosed)
	ctx.Step(`^DH-E-LLM-6 has no scenario test, so no run can record it$`, s.llm6NoTest)
	ctx.Step(`^the DH-E-HUMAN-3 keychain contract records "([^"]+)" on this host's lane$`, s.human3Records)
	ctx.Step(`^each run logged its scratch listing before and after$`, s.listingsLogged)
	ctx.Step(`^no planted value, probe value or keychain item value appears in any run record$`, s.secretScan)
	ctx.Step(`^no keychain item of the scratch homes is left on this host$`, s.noItemLeft)
	ctx.Step(`^the DH-S-35 evidence claims no 35\.7 pass without a commit$`, s.evidenceHonest)

	ctx.Step(`^the lab lane opts in to guarded batch 35\.7 through DSH_E2E_GUARDED_35_7_LANE$`, s.labOptIn)
	ctx.Step(`^harness-gate guarded --batch 35\.7 runs on that lane with the committed 35\.7 inputs$`, s.labRuns)
	ctx.Step(`^the guarded run exits 0 and its rows name this checkout's commit$`, s.labExits0)
	ctx.Step(`^"([^"]+)", "([^"]+)", "([^"]+)" and "([^"]+)" each record "([^"]+)" on that lane$`, s.labRows)
	ctx.Step(`^the record lists the scratch tree before and after and the os-keychain preflight$`, s.labListings)
	ctx.Step(`^the record's secret scan passed and no credential value of this environment appears in it$`, s.labSecrets)
}

// TestE2E_connectors_plugins_credentials_and_operations_telemetry_exporter_feedback_and_credential_guarded_batch
// runs the stage 6.6 scenarios (impl.md DH-S-35): TC-22 against otlpsink,
// local feedback on SQLite, and the guarded 35.7 batch on this host's lane.
func TestE2E_connectors_plugins_credentials_and_operations_telemetry_exporter_feedback_and_credential_guarded_batch(t *testing.T) {
	tfbOuterT = t
	tfbBuildDir = t.TempDir()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_telemetry_exporter_feedback_and_credential_guarded_batch,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_telemetry_exporter_feedback_and_credential_guarded_batch.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("telemetry exporter, feedback and credential guarded batch scenarios failed")
	}
}
