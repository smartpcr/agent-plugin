//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/logupload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/vendorlog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Stage 3.3 (session.logupload, C177): each scenario mounts the real
// component on a cordis root over a SQLite store on a temp home
// (service:sqlite-embedded), a sharing gate whose session-log-contribution
// kind names the fake vendor, and the transport's contribution registry, then
// runs real deepseek-official turns over egress to testkit/vendorlog, the fake
// vendor endpoint on the loopback (service:loopback-http).

// slcOuterT is the suite's *testing.T: fakes, homes and roots are cleaned up
// when it ends.
var slcOuterT *testing.T

// slcNote is the payload of the scenarios' own events.
type slcNote struct {
	Text string `json:"text"`
}

var (
	slcNoteType   = event.MustDefine(event.Default(), event.Spec[slcNote]{Name: "e2e/slc-note", Version: 1})
	slcBlobType   = event.MustDefine(event.Default(), event.Spec[slcNote]{Name: "e2e/slc-blob", Version: 1})
	slcSecretType = event.MustDefine(event.Default(), event.Spec[slcNote]{Name: "secret/x", Version: 1})
)

const slcSessionID = "s-slc-e2e"

// slcState is one scenario's rig and what its steps observed.
type slcState struct {
	t      *testing.T
	ctx    context.Context
	vendor *vendorlog.Vendor
	layout home.Layout
	store  *sqlite.Store
	root   *cordis.Context
	svc    *logupload.Service
	call   llm.Call
	h      session.Handle
	closed bool

	maxBytes int
	staged   []event.Draft
	turns    int
	// marks are the vendor's request count before each turn.
	marks []int
}

func (s *slcState) vendorUp() error {
	s.vendor = vendorlog.New(s.t)
	return nil
}

func (s *slcState) rigWithMax(maxBytes int) error {
	s.maxBytes = maxBytes
	return s.rig()
}

// rig mounts session.logupload (Enabled, s.maxBytes) and prepares the
// deepseek-official call to the fake vendor; it creates one session.
func (s *slcState) rig() error {
	if s.vendor == nil {
		return fmt.Errorf("the fake vendor endpoint is not started")
	}
	s.ctx = context.Background()
	s.layout = temphome.New(s.t)
	st, err := sqlite.OpenHome(s.ctx, s.layout)
	if err != nil {
		return fmt.Errorf("open the temp home store: %w", err)
	}
	s.store = st
	s.t.Cleanup(func() { _ = st.Close(context.Background()) })

	root := cordis.New()
	s.t.Cleanup(root.Dispose)
	s.root = root
	reg := views.New()
	f, err := root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return fmt.Errorf("provide views: %w", err)
	}
	sessions := session.NewService(root, st, session.Config{Folder: reg})
	contribs := transport.NewContributions(func(format string, args ...any) {
		fmt.Printf("    | contribution warning: %s\n", fmt.Sprintf(format, args...))
	})
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionLogContribution: {Enabled: true, Endpoint: s.vendor.URL()},
	}}, nil)
	if _, err := session.Key.Provide(root, sessions); err != nil {
		return err
	}
	if _, err := sharing.ConfiguredKey.Provide(root, gate); err != nil {
		return err
	}
	if _, err := transport.ContributionsKey.Provide(root, contribs); err != nil {
		return err
	}
	fiber, err := root.Use(logupload.Component, logupload.Config{Enabled: true, MaxBytes: s.maxBytes})
	if err == nil {
		err = fiber.Wait()
	}
	if err != nil {
		return fmt.Errorf("mount session.logupload: %w", err)
	}
	if s.svc, err = logupload.Key.Get(root); err != nil {
		return err
	}

	keys := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		return "sk-fake", name == deepseek.KeyRef.EnvName()
	}))
	egr := egress.New(egress.Config{})
	s.t.Cleanup(egr.CloseIdleConnections)
	tr, err := transport.New(egr, permit.New(s.t, transport.Kind, s.vendor.URL()),
		transport.Options{Label: "deepseek", HeaderWait: 10 * time.Second})
	if err != nil {
		return err
	}
	s.t.Cleanup(tr.Close)
	route, err := deepseek.Route(deepseek.Config{BaseURL: s.vendor.URL(), Secrets: keys, Transport: tr, Contributions: contribs})
	if err != nil {
		return err
	}
	if s.call, err = route.Adapter.Prepare(s.ctx, deepseek.RouteID, "deepseek-chat",
		vocab.CallConfig{Controls: vocab.Controls{MaxOutputTokens: 16}}); err != nil {
		return err
	}
	if s.h, err = sessions.Create(s.ctx, nil, session.CreateOptions{Header: session.Header{ID: slcSessionID}, Scope: scope.Key{}}); err != nil {
		return err
	}
	h := s.h
	s.t.Cleanup(func() {
		if !s.closed {
			_ = h.Close(context.Background())
		}
	})
	return nil
}

func (s *slcState) stage(typ *event.Type[slcNote], text string) error {
	d, err := typ.Draft(slcNote{Text: text})
	if err != nil {
		return err
	}
	s.staged = append(s.staged, d)
	return nil
}

func (s *slcState) holdsOversized(before, after string) error {
	if err := s.stage(slcNoteType, before); err != nil {
		return err
	}
	if err := s.stage(slcBlobType, strings.Repeat("x", 5<<20)); err != nil {
		return err
	}
	return s.stage(slcNoteType, after)
}

func (s *slcState) holdsSecret(one, body, two string) error {
	if err := s.stage(slcNoteType, one); err != nil {
		return err
	}
	if err := s.stage(slcSecretType, body); err != nil {
		return err
	}
	return s.stage(slcNoteType, two)
}

func (s *slcState) exclusion(pattern string) error {
	remove, err := s.svc.RegisterExclusion(pattern)
	if err != nil {
		return err
	}
	s.t.Cleanup(remove)
	return nil
}

func (s *slcState) answerOnce(status int) error {
	s.vendor.Answer(status)
	return nil
}

// turn runs one turn: its opening group, the staged events, the request
// header and user message, the model attempt, and its closing group.
func (s *slcState) turn() error {
	if s.h == nil {
		return fmt.Errorf("no session: the rig step did not run")
	}
	s.turns++
	n := s.turns
	s.marks = append(s.marks, len(s.vendor.Requests()))
	open := []event.Draft{}
	for _, d := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: n}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1}) },
	} {
		x, err := d()
		if err != nil {
			return err
		}
		open = append(open, x)
	}
	if _, err := s.h.AppendGroup(s.ctx, open); err != nil {
		return fmt.Errorf("turn %d: open: %w", n, err)
	}
	for _, d := range s.staged {
		if _, err := s.h.Append(s.ctx, d); err != nil {
			return fmt.Errorf("turn %d: append staged event: %w", n, err)
		}
	}
	s.staged = nil
	user, err := vocab.RestoreMessage(fmt.Sprintf("u%d", n), vocab.RoleUser, nil, vocab.TextBlock("hello"))
	if err != nil {
		return err
	}
	hd, err := event.RequestHeader.Draft(event.RequestHeaderPayload{Route: deepseek.RouteID})
	if err != nil {
		return err
	}
	um, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
	if err != nil {
		return err
	}
	if _, err := s.h.AppendGroup(s.ctx, []event.Draft{hd, um}); err != nil {
		return fmt.Errorf("turn %d: request: %w", n, err)
	}
	req, err := s.h.NextRequest()
	if err != nil {
		return err
	}
	var attemptErr error
	for _, err := range s.call.Attempt(s.ctx, req) {
		if err != nil {
			attemptErr = err
			break
		}
	}
	se, err := event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1})
	if err != nil {
		return err
	}
	te, err := event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}})
	if err != nil {
		return err
	}
	if _, err := s.h.AppendGroup(s.ctx, []event.Draft{se, te}); err != nil {
		return fmt.Errorf("turn %d: close: %w", n, err)
	}
	if attemptErr != nil {
		return fmt.Errorf("turn %d: the model attempt failed: %w", n, attemptErr)
	}
	return nil
}

func (s *slcState) turns2() error {
	for i := 0; i < 2; i++ {
		if err := s.turn(); err != nil {
			return err
		}
	}
	return nil
}

// field is the one contribution the fake received; it is an error unless
// there is exactly one.
func (s *slcState) field() (vendorlog.Request, error) {
	cs := s.vendor.Contributions()
	if len(cs) != 1 {
		return vendorlog.Request{}, fmt.Errorf("the fake received %d session-log fields, want 1", len(cs))
	}
	return cs[0], nil
}

func (s *slcState) oneAccepted() error {
	q, err := s.field()
	if err != nil {
		return err
	}
	if q.Status != http.StatusOK || q.Session != slcSessionID {
		return fmt.Errorf("the field was for session %q and answered %d, want %q answered 200", q.Session, q.Status, slcSessionID)
	}
	if len(q.Lines) == 0 {
		return fmt.Errorf("the field carries no lines")
	}
	return nil
}

func (s *slcState) oneAcceptedAtMost(limit int) error {
	if err := s.oneAccepted(); err != nil {
		return err
	}
	q, _ := s.field()
	if len(q.Field) > limit {
		return fmt.Errorf("the field is %d bytes, above %d", len(q.Field), limit)
	}
	return nil
}

func (s *slcState) carriesWhole(a, b string) error {
	q, err := s.field()
	if err != nil {
		return err
	}
	var got []string
	for _, l := range q.Lines {
		if l.Type == slcNoteType.Name() && !l.Omitted {
			got = append(got, l.Data)
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], `"`+a+`"`) || !strings.Contains(got[1], `"`+b+`"`) {
		return fmt.Errorf("the field's %s lines are %q, want %q then %q", slcNoteType.Name(), got, a, b)
	}
	return nil
}

func (s *slcState) logged(typ string) ([]event.Event, error) {
	evs, err := s.h.Read(s.ctx, 0, 0)
	if err != nil {
		return nil, err
	}
	var out []event.Event
	for _, e := range evs {
		if e.Type() == typ {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *slcState) bigSeq() (event.Seq, error) {
	big, err := s.logged(slcBlobType.Name())
	if err != nil {
		return 0, err
	}
	if len(big) != 1 {
		return 0, fmt.Errorf("the session holds %d %s events, want 1", len(big), slcBlobType.Name())
	}
	return big[0].Seq(), nil
}

func (s *slcState) oneElision() error {
	q, err := s.field()
	if err != nil {
		return err
	}
	big, err := s.bigSeq()
	if err != nil {
		return err
	}
	var el []vendorlog.Line
	for _, l := range q.Lines {
		if l.Omitted {
			el = append(el, l)
		} else if l.Type == slcBlobType.Name() {
			return fmt.Errorf("the 5 MiB event (seq %d) was sent whole", l.Seq)
		}
	}
	if len(el) != 1 {
		return fmt.Errorf("the field carries %d elision records, want 1", len(el))
	}
	e := el[0]
	if e.Seq != uint64(big) || e.Type != slcBlobType.Name() {
		return fmt.Errorf("the elision record names seq %d type %q, want the big event's seq %d", e.Seq, e.Type, big)
	}
	line, err := s.exportLine(big)
	if err != nil {
		return err
	}
	if len(line) <= 5<<20 || e.Size != int64(len(line)) {
		return fmt.Errorf("the elision record's size is %d, want the big event's export line size %d (above 5 MiB)", e.Size, len(line))
	}
	if sum := sha256.Sum256(line); e.SHA256 != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("the elision record's sha256 is %q, want %x, the big event's export line's", e.SHA256, sum)
	}
	if e.Data != "" || bytes.Contains(q.Field, []byte("xxxxxxxxxxxxxxxx")) {
		return fmt.Errorf("the elision record carries the big event's data")
	}
	return nil
}

// exportLine is event seq's line in the store's own export of the session,
// with its cold data and without the trailing newline: the bytes an elision
// record's size and SHA-256 describe.
func (s *slcState) exportLine(seq event.Seq) ([]byte, error) {
	var buf bytes.Buffer
	if err := s.store.Export(s.ctx, &buf, slcSessionID, sqlite.ExportOptions{}); err != nil {
		return nil, fmt.Errorf("export %s: %w", slcSessionID, err)
	}
	prefix := []byte(fmt.Sprintf(`{"seq":%d,`, seq))
	for _, l := range bytes.Split(buf.Bytes(), []byte("\n")) {
		if bytes.HasPrefix(l, prefix) {
			return l, nil
		}
	}
	return nil, fmt.Errorf("the export of %s holds no line for seq %d", slcSessionID, seq)
}

func (s *slcState) elidedAndAccepted() error {
	q, err := s.field()
	if err != nil {
		return err
	}
	big, err := s.bigSeq()
	if err != nil {
		return err
	}
	el, err := s.logged(logupload.ElidedType.Name())
	if err != nil {
		return err
	}
	if len(el) != 1 {
		return fmt.Errorf("the log holds %d logupload/elided events, want 1", len(el))
	}
	var sent *vendorlog.Line
	for i := range q.Lines {
		if q.Lines[i].Omitted {
			sent = &q.Lines[i]
			break
		}
	}
	if sent == nil {
		return fmt.Errorf("the field carries no elision record")
	}
	if e, err := logupload.ElidedType.As(el[0]); err != nil || e.Seq != big || e.Size <= 5<<20 || e.Size != sent.Size {
		return fmt.Errorf("logupload/elided is %+v (%v), want seq %d with the field's elision size %d (above 5 MiB)", e, err, big, sent.Size)
	}
	acc, err := s.logged(logupload.AcceptedType.Name())
	if err != nil {
		return err
	}
	last := event.Seq(q.Lines[len(q.Lines)-1].Seq)
	if len(acc) != 1 {
		return fmt.Errorf("the log holds %d logupload/accepted events, want 1", len(acc))
	}
	if a, err := logupload.AcceptedType.As(acc[0]); err != nil || a.Seq != last {
		return fmt.Errorf("logupload/accepted is %+v (%v), want the field's last seq %d", a, err, last)
	}
	return nil
}

func (s *slcState) secondStartsAfter() error {
	cs := s.vendor.Contributions()
	if len(cs) != 2 {
		return fmt.Errorf("the fake received %d session-log fields, want 2", len(cs))
	}
	if cs[1].Status != http.StatusOK || len(cs[1].Lines) == 0 {
		return fmt.Errorf("the second field was answered %d with %d lines", cs[1].Status, len(cs[1].Lines))
	}
	// The second field must resume right after the accepted seq and lose
	// nothing: it holds exactly the logged events after prev, in seq order,
	// minus logupload's own records, which never leave (scenario 1 registers
	// no other exclusion).
	prev := cs[0].Lines[len(cs[0].Lines)-1].Seq
	end := cs[1].Lines[len(cs[1].Lines)-1].Seq
	evs, err := s.h.Read(s.ctx, 0, 0)
	if err != nil {
		return err
	}
	var want []uint64
	for _, e := range evs {
		if q := uint64(e.Seq()); q > prev && q <= end && !strings.HasPrefix(e.Type(), "logupload/") {
			want = append(want, q)
		}
	}
	got := make([]uint64, 0, len(cs[1].Lines))
	for _, l := range cs[1].Lines {
		if l.Type == slcBlobType.Name() {
			return fmt.Errorf("the second field resent the big event (seq %d)", l.Seq)
		}
		got = append(got, l.Seq)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		return fmt.Errorf("the second field carries seqs %v; the first was accepted through %d, want %v", got, prev, want)
	}
	return nil
}

func (s *slcState) exactlyOneRejected(status int) error {
	q, err := s.field()
	if err != nil {
		return err
	}
	if q.Status != status {
		return fmt.Errorf("the request that carried the session log was answered %d, want %d", q.Status, status)
	}
	return nil
}

func (s *slcState) othersPlain() error {
	reqs := s.vendor.Requests()
	// The rejected request, the transport's one resend of it without the
	// field, and one request for each of the two later turns.
	if len(reqs) != 4 {
		return fmt.Errorf("the fake received %d requests, want 4 (rejected, its resend, two turns)", len(reqs))
	}
	for i, q := range reqs[1:] {
		if q.Contributed() || q.Status != http.StatusOK {
			return fmt.Errorf("request %d carried the field=%v and was answered %d, want no field and 200", i+2, q.Contributed(), q.Status)
		}
	}
	if len(s.marks) != 3 || s.marks[1] != 2 || s.marks[2] != 3 {
		return fmt.Errorf("requests per turn start at %v, want [0 2 3]", s.marks)
	}
	return nil
}

func (s *slcState) breakerOpen() error {
	b, ok := s.svc.Breaker(s.h.ID())
	if !ok || b.OpenedAt.IsZero() || b.Reason == "" {
		return fmt.Errorf("the breaker is %+v (open %v), want open with a time and a reason", b, ok)
	}
	return nil
}

// reopenedHolds closes the session and the store, reopens the temp home's
// store and counts the session's persisted records of each type.
func (s *slcState) reopenedHolds(open, accepted string) error {
	if err := s.h.Close(s.ctx); err != nil {
		return fmt.Errorf("close the session: %w", err)
	}
	s.closed = true
	if err := s.store.Close(s.ctx); err != nil {
		return fmt.Errorf("close the store: %w", err)
	}
	st, err := sqlite.OpenHome(s.ctx, s.layout)
	if err != nil {
		return fmt.Errorf("reopen the home store: %w", err)
	}
	defer func() { _ = st.Close(context.Background()) }()
	r, err := st.OpenRead(s.ctx, slcSessionID)
	if err != nil {
		return fmt.Errorf("open %s: %w", slcSessionID, err)
	}
	defer func() { _ = r.Close(context.Background()) }()
	recs, err := r.Read(s.ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		return err
	}
	n := map[string]int{}
	for _, rec := range recs {
		n[rec.Type]++
	}
	if n[open] != 1 || n[accepted] != 0 {
		return fmt.Errorf("the reopened store holds %d %q and %d %q events, want 1 and 0", n[open], open, n[accepted], accepted)
	}
	return nil
}

func (s *slcState) neverLeaves(typ, body string) error {
	reqs := s.vendor.Requests()
	if len(reqs) == 0 {
		return fmt.Errorf("the fake received no request")
	}
	quoted := []byte(fmt.Sprintf("%q", typ))
	for i, q := range reqs {
		if bytes.Contains(q.Body, []byte(body)) {
			return fmt.Errorf("request %d carries the body %q", i+1, body)
		}
		if bytes.Contains(q.Field, quoted) {
			return fmt.Errorf("request %d's field carries a %s line", i+1, typ)
		}
		for _, l := range q.Lines {
			if l.Type == typ || strings.HasPrefix(l.Type, "logupload/") {
				return fmt.Errorf("request %d's field carries a %s line (seq %d)", i+1, l.Type, l.Seq)
			}
		}
	}
	return nil
}

// ---- the step trace Forge reads ----

const slcFeature = "senders_uploads_importer_and_updater_session_log_contribution_to_the_vendor.feature"

// slcKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var slcKW map[string][]string

func slcKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(slcFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type slcTraced struct {
	id, text string
	done     bool
}

// slcTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type slcTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []slcTraced
	start   time.Time
	failed  bool
}

func (tr *slcTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = slcTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(slcKW[tr.name]) {
			kw = slcKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, slcTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := slcKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_senders_uploads_importer_and_updater_session_log_contribution_to_the_vendor(ctx *godog.ScenarioContext) {
	// godog calls the initializer once per scenario: each gets its own rig.
	s := &slcState{t: slcOuterT}
	(&slcTrace{}).register(ctx)

	ctx.Step(`^the fake vendor endpoint on the loopback$`, s.vendorUp)
	ctx.Step(`^a session on a temp home store with session-log contribution on and maxBytes (\d+)$`, s.rigWithMax)
	ctx.Step(`^a session on a temp home store with session-log contribution on$`, s.rig)
	ctx.Step(`^the exclusion "([^"]*)" is registered$`, s.exclusion)
	ctx.Step(`^the fake vendor answers (\d+) to the next request that carries the session log$`, s.answerOnce)
	ctx.Step(`^the session's next turn holds a small "([^"]*)" event, a 5 MiB event and a small "([^"]*)" event$`, s.holdsOversized)
	ctx.Step(`^the session's next turn holds a small "([^"]*)" event, a "secret/x" event with the body "([^"]*)" and a small "([^"]*)" event$`, s.holdsSecret)

	ctx.Step(`^the session's next turn sends its model request to the fake vendor$`, s.turn)
	ctx.Step(`^two more turns run$`, s.turns2)

	ctx.Step(`^the fake received exactly one session-log field, accepted, for the session and at most (\d+) bytes$`, s.oneAcceptedAtMost)
	ctx.Step(`^the fake received exactly one session-log field, accepted, for the session$`, s.oneAccepted)
	ctx.Step(`^the field carries the "([^"]*)" and "([^"]*)" events whole$`, s.carriesWhole)
	ctx.Step(`^the field carries exactly one elision record, naming the big event's seq with its size and SHA-256 and without its data$`, s.oneElision)
	ctx.Step(`^the session's log records the big event elided and the field's last seq accepted$`, s.elidedAndAccepted)
	ctx.Step(`^the second session-log field starts after the accepted seq$`, s.secondStartsAfter)
	ctx.Step(`^exactly one request carried the session log, and it was answered (\d+)$`, s.exactlyOneRejected)
	ctx.Step(`^every other request carried no session log and was answered 200$`, s.othersPlain)
	ctx.Step(`^the session's breaker is open$`, s.breakerOpen)
	ctx.Step(`^the reopened home store holds exactly one "([^"]*)" event and no "([^"]*)" event$`, s.reopenedHolds)
	ctx.Step(`^no request the fake received carries a "([^"]*)" line or the body "([^"]*)"$`, s.neverLeaves)
}

func TestE2E_senders_uploads_importer_and_updater_session_log_contribution_to_the_vendor(t *testing.T) {
	slcOuterT = t
	var err error
	if slcKW, err = slcKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_session_log_contribution_to_the_vendor",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_session_log_contribution_to_the_vendor,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{slcFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the session log contribution scenarios failed")
	}
}
