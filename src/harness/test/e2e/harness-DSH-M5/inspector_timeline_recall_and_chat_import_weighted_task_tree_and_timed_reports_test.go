//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline/report"
)

// The e2e suite of Stage 9.3 (DH-D-XINSPECT-4 and -5, C225; M5-TC-39,
// DH-T-XINSPECT-8, -9 and -10): the task tree and the timed reports over the
// SQLite store of a temp home, and through a killed and restarted dsh.

const (
	ttrFeature                    = "inspector_timeline_recall_and_chat_import_weighted_task_tree_and_timed_reports.feature"
	ttrRoute        vocab.RouteID = "timeline-e2e"
	ttrDueInterval                = 15 * time.Minute
	ttrMinimumWatch               = 3 * time.Second
	// ttrSleepRunning is what testkit_sleep writes on standard error once it runs.
	ttrSleepRunning = "testkit_sleep: running"
)

var (
	ttrBG = context.Background()
	// ttrSuiteT owns the scenarios' temp homes, hosts and fakes.
	ttrSuiteT *testing.T
)

// ttrTable is the feature table's tree, its priorities apart: only a person sets those.
func ttrTable(table *godog.Table) (timeline.Tree, map[string]timeline.Priority, error) {
	t := timeline.Tree{ID: "plan", Title: "The plan"}
	top := map[string]timeline.Priority{}
	for _, r := range table.Rows[1:] {
		c := r.Cells
		w, err := strconv.Atoi(c[3].Value)
		if err != nil {
			return t, nil, err
		}
		if p := c[5].Value; p != "" {
			top[c[0].Value] = timeline.Priority(p)
		}
		t.Tasks = append(t.Tasks, timeline.Task{ID: c[0].Value, Parent: c[1].Value, Title: c[2].Value, Weight: w,
			Status: timeline.Status(c[4].Value), Note: c[6].Value})
	}
	return t, top, nil
}

// ttrRecords is every record of session id, read over a connection of its own.
func ttrRecords(path string, id session.ID) ([]event.Record, error) {
	st, err := sqlite.Open(ttrBG, path)
	if err != nil {
		return nil, err
	}
	r, err := st.OpenRead(ttrBG, string(id))
	if err != nil {
		return nil, errors.Join(err, st.Close(ttrBG))
	}
	recs, err := r.Read(ttrBG, 0, 0, store.ReadOptions{})
	return recs, errors.Join(err, r.Close(ttrBG), st.Close(ttrBG))
}

func ttrOf(recs []event.Record, typ string) (out []event.Record) {
	for _, r := range recs {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

// ttrOne decodes the only record of the type.
func ttrOne[T any](recs []event.Record, typ string) (p T, seq event.Seq, err error) {
	of := ttrOf(recs, typ)
	if len(of) != 1 {
		return p, 0, fmt.Errorf("the store holds %d %s records, want 1", len(of), typ)
	}
	return p, of[0].Seq, json.Unmarshal([]byte(of[0].Payload), &p)
}

type ttrState struct {
	home home.Layout
	root *cordis.Context
	st   *sqlite.Store
	sess session.Service
	tl   *timeline.Service
	live []session.Handle

	// Export and import.
	want           timeline.Tree
	s1, s2         session.ID
	before         timeline.TreeView
	beforeSelected timeline.TreeID
	records        []event.Record

	// The report before the call.
	work     chan func() error
	answered chan error
	ended    chan struct{}
	scripted *tkmodel.Scripted
	h        session.Handle
	calls    ttrDispatches

	// The host kill.
	id     session.ID
	dir    string
	model  *ttrModel
	host   *launcher.Host
	result string

	// Off by default.
	cfg      report.Config
	fake     *clock.Manual
	fold     report.State
	at       []time.Time
	requests []report.Window
}

// open opens the home's store with the task tree over it.
func (s *ttrState) open() error {
	var err error
	if s.st, err = sqlite.Open(ttrBG, s.home.DB()); err != nil {
		return err
	}
	s.root = cordis.New()
	s.root.Loggers().ClearExporters()
	reg := views.New()
	if s.tl, err = timeline.New(reg, timeline.Config{}, nil); err != nil {
		return err
	}
	s.sess = session.NewService(s.root, s.st, session.Config{Folder: reg})
	_, e1 := views.Key.Provide(s.root, reg)
	_, e2 := session.Key.Provide(s.root, s.sess)
	_, e3 := timeline.Key.Provide(s.root, s.tl)
	return errors.Join(e1, e2, e3)
}

func (s *ttrState) create(id string) (session.Handle, error) {
	h, err := s.sess.Create(ttrBG, nil, session.CreateOptions{Header: session.Header{ID: id, CreatedAt: time.Now()}})
	if err == nil {
		s.live = append(s.live, h)
	}
	return h, err
}

// close ends the sessions, the tree and the store; the home stays.
func (s *ttrState) close() error {
	var errs []error
	for _, h := range s.live {
		errs = append(errs, h.Close(ttrBG))
	}
	s.live = nil
	if s.root != nil {
		s.root.Dispose()
		s.root = nil
	}
	if s.st != nil {
		errs = append(errs, s.st.Close(ttrBG))
		s.st = nil
	}
	return errors.Join(errs...)
}

// finish closes the scenario, on its fake clock when it has one.
func (s *ttrState) finish() error {
	if s.model != nil {
		s.model.release()
	}
	if s.work == nil {
		return s.close()
	}
	err := s.timed(s.close)
	close(s.work)
	<-s.ended
	return err
}

// ---- Export then import ----

func (s *ttrState) homeWithTree(table *godog.Table) error {
	tree, top, err := ttrTable(table)
	if err != nil {
		return err
	}
	s.home = temphome.New(ttrSuiteT)
	if err := s.open(); err != nil {
		return err
	}
	h, err := s.create("s1")
	if err != nil {
		return err
	}
	if _, err := s.tl.Write(ttrBG, h, "call-1", tree); err != nil {
		return err
	}
	for i, k := range tree.Tasks {
		if p := top[k.ID]; p != "" {
			tree.Tasks[i].Priority = p
			if err := s.tl.Edit(ttrBG, h, access.OwnerPrincipal(), timeline.Edit{Kind: timeline.EditPriority, Tree: tree.ID, Task: k.ID, Priority: p}); err != nil {
				return err
			}
		}
	}
	s.want, s.s1 = tree, h.ID()
	v, _, err := s.tl.View(ttrBG, h)
	if err != nil {
		return err
	}
	if len(v.Trees) != 1 || !reflect.DeepEqual(v.Trees[0].Tree, tree) {
		return fmt.Errorf("S1's view is %+v, want the tree %+v", v, tree)
	}
	s.before, s.beforeSelected = v.Trees[0], v.Selected
	s.records, err = ttrRecords(s.home.DB(), s.s1)
	return err
}

func (s *ttrState) exportImportReopen() error {
	var out bytes.Buffer
	if err := s.tl.Export(ttrBG, s.live[0], s.want.ID, &out); err != nil {
		return err
	}
	h, err := s.create("s2")
	if err != nil {
		return err
	}
	s.s2 = h.ID()
	if _, err := s.tl.Import(ttrBG, h, &out, timeline.ImportOptions{}); err != nil {
		return err
	}
	if err := s.close(); err != nil {
		return err
	}
	return s.open()
}

func (s *ttrState) importedRecord(typ string) error {
	recs, err := ttrRecords(s.home.DB(), s.s2)
	if err != nil {
		return err
	}
	p, _, err := ttrOne[timeline.TreePayload](recs, typ)
	if err != nil {
		return err
	}
	if p.Origin != timeline.OriginImport || !reflect.DeepEqual(p.Tree, s.want) {
		return fmt.Errorf("S2's record is %+v, want the import of %+v", p, s.want)
	}
	return nil
}

func (s *ttrState) sameView(percent float64) error {
	rs, release, err := s.sess.OpenRead(ttrBG, s.s2)
	if err != nil {
		return err
	}
	defer release()
	v, _, err := s.tl.View(ttrBG, rs)
	if err != nil {
		return err
	}
	if len(v.Trees) != 1 || v.Selected != s.beforeSelected {
		return fmt.Errorf("S2's view is %+v, want one tree, %q selected", v, s.beforeSelected)
	}
	got, want := v.Trees[0], s.before
	if got.Origin != timeline.OriginImport || want.Origin != timeline.OriginModel {
		return fmt.Errorf("the origins are %q and %q", want.Origin, got.Origin)
	}
	got.Origin = want.Origin
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("S2's view is %+v, want %+v", got, want)
	}
	if d := got.Progress*100 - percent; d > 1e-9 || d < -1e-9 {
		return fmt.Errorf("the tree is %v%% done, want %v%%", got.Progress*100, percent)
	}
	return nil
}

func (s *ttrState) sourceUnchanged() error {
	recs, err := ttrRecords(s.home.DB(), s.s1)
	if err != nil {
		return err
	}
	if len(s.records) == 0 || !slices.EqualFunc(recs, s.records, event.Record.Equal) {
		return fmt.Errorf("S1's records are %+v, want %+v", recs, s.records)
	}
	return nil
}

// ---- The report before the call ----

// ttrDispatch is what the model handler saw when it was called.
type ttrDispatch struct {
	recs         []event.Record
	durable, end session.Offset
	err          error
}

// ttrDispatches is every call's dispatch: the model's goroutine adds them, the
// steps read them.
type ttrDispatches struct {
	mu   sync.Mutex
	seen []ttrDispatch
}

func (c *ttrDispatches) add(d ttrDispatch) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, d)
}

func (c *ttrDispatches) all() []ttrDispatch {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen)
}

// ttrProbe reads the store at each call's dispatch, before the scripted model answers.
type ttrProbe struct {
	*tkmodel.Scripted
	read func()
}

func (p ttrProbe) Prepare(ctx context.Context, r vocab.RouteID, m string, cfg vocab.CallConfig) (llm.Call, error) {
	c, err := p.Scripted.Prepare(ctx, r, m, cfg)
	return ttrProbeCall{c, p.read}, err
}

type ttrProbeCall struct {
	llm.Call
	read func()
}

func (c ttrProbeCall) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	c.read()
	return c.Call.Attempt(ctx, req)
}

// bubble opens a fake clock for the scenario. Its body waits for work on a channel
// made outside it, so no time passes between one step and the next.
func (s *ttrState) bubble(first func(*testing.T) error) error {
	s.work, s.answered, s.ended = make(chan func() error), make(chan error), make(chan struct{})
	var bt *testing.T
	go func() {
		defer close(s.ended)
		clock.Run(ttrSuiteT, func(t *testing.T) {
			bt = t
			for f := range s.work {
				s.answered <- f()
			}
		})
	}()
	return s.timed(func() error { return first(bt) })
}

// timed runs f, a step's body, on the fake clock.
func (s *ttrState) timed(f func() error) error {
	select {
	case s.work <- f:
	case <-s.ended:
		return errors.New("the fake clock's test ended")
	}
	select {
	case err := <-s.answered:
		return err
	case <-s.ended:
		return errors.New("the fake clock's test ended in this step")
	}
}

func (s *ttrState) reportsOn() error {
	s.home = temphome.New(ttrSuiteT)
	return s.bubble(func(t *testing.T) error {
		if err := s.open(); err != nil {
			return err
		}
		s.scripted = tkmodel.NewScripted(t, tkmodel.Answer("The API is done."), tkmodel.Answer("Nothing new."))
		rt := llm.New(llm.WithInterception(s.root))
		tkmodel.RegisterRoute(t, rt, llm.Route{ID: ttrRoute, Models: []llm.Model{{Name: "m1"}}, Adapter: ttrProbe{s.scripted, func() {
			d := ttrDispatch{durable: s.h.Durable(), end: s.h.Len()}
			d.recs, d.err = ttrRecords(s.home.DB(), s.h.ID())
			s.calls.add(d)
		}}})
		if _, err := llm.RuntimeKey.Provide(s.root, rt); err != nil {
			return err
		}
		f, err := s.root.Use(report.Component, report.Config{Reports: true})
		if err != nil {
			return err
		}
		return f.Wait()
	})
}

func (s *ttrState) openTurn(said string) error {
	return s.timed(func() error {
		var err error
		if s.h, err = s.create("s1"); err != nil {
			return err
		}
		if _, err := s.tl.Write(ttrBG, s.h, "", timeline.Tree{ID: "plan", Title: "The plan", Tasks: []timeline.Task{
			{ID: "herd", Title: "Herd the zebras", Status: timeline.Done}}}); err != nil {
			return err
		}
		m, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock(said))
		if err != nil {
			return err
		}
		header, e1 := event.RequestHeader.Draft(event.RequestHeaderPayload{Route: ttrRoute})
		turn, e2 := event.TurnStartType.Draft(event.TurnStart{Turn: 1})
		user, e3 := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
		if err := errors.Join(e1, e2, e3); err != nil {
			return err
		}
		_, err = s.h.AppendGroup(ttrBG, []event.Draft{header, turn, user})
		return err
	})
}

// elapse passes one report interval and checks that call number n is made at its
// end and not a second earlier. It runs on the fake clock.
func (s *ttrState) elapse(n int) error {
	for _, p := range []struct {
		d     time.Duration
		calls int
	}{{ttrDueInterval - time.Second, n - 1}, {time.Second, n}} {
		clock.Advance(p.d)
		clock.Settle()
		if got := len(s.calls.all()); got != p.calls {
			return fmt.Errorf("%d model calls after %v more, want %d", got, p.d, p.calls)
		}
	}
	return nil
}

func (s *ttrState) committedAtDispatch(typ string) error {
	return s.timed(func() error {
		d := s.calls.all()[0]
		if d.err != nil {
			return d.err
		}
		if _, _, err := ttrOne[timeline.ReportRequest](d.recs, typ); err != nil {
			return fmt.Errorf("when the handler ran: %w", err)
		}
		if n := len(ttrOf(d.recs, timeline.ReportAttemptType.Name())); n != 0 || d.durable != d.end {
			return fmt.Errorf("when the handler ran the store held %d attempts, and the log was durable to %d of %d", n, d.durable, d.end)
		}
		return nil
	})
}

func (s *ttrState) sentAsLogged(said string) error {
	return s.timed(func() error {
		rq, _, err := ttrOne[timeline.ReportRequest](s.calls.all()[0].recs, timeline.ReportRequestType.Name())
		if err != nil {
			return err
		}
		at := s.scripted.Attempts()
		if len(at) != 1 {
			return fmt.Errorf("the model was called %d times, want 1", len(at))
		}
		ms, err := at[0].Request.Messages()
		if err != nil {
			return err
		}
		var sent []string
		for _, m := range ms {
			for _, b := range m.Blocks() {
				if b.Text == nil {
					return fmt.Errorf("the request holds a %s block", b.Kind)
				}
				sent = append(sent, b.Text.Text)
			}
		}
		if !slices.Equal(sent, []string{rq.System, rq.Prompt}) {
			return fmt.Errorf("the handler was sent %q, the log holds %q and %q", sent, rq.System, rq.Prompt)
		}
		for _, want := range []string{said, "Herd the zebras", "100% done"} {
			if !strings.Contains(rq.Prompt, want) {
				return fmt.Errorf("the logged prompt lacks %q:\n%s", want, rq.Prompt)
			}
		}
		return nil
	})
}

func (s *ttrState) oneAttempt(typ string) error {
	return s.timed(func() error { return s.settled(typ) })
}

// settled checks that the store holds one request and its one ok attempt.
func (s *ttrState) settled(typ string) error {
	recs, err := ttrRecords(s.home.DB(), s.h.ID())
	if err != nil {
		return err
	}
	_, seq, err := ttrOne[timeline.ReportRequest](recs, timeline.ReportRequestType.Name())
	if err != nil {
		return err
	}
	a, _, err := ttrOne[timeline.ReportAttempt](recs, typ)
	if err != nil {
		return err
	}
	if a.RequestSeq != seq || a.Outcome != timeline.OutcomeOK {
		return fmt.Errorf("the attempt is %+v, want ok for request %d", a, seq)
	}
	return nil
}

func (s *ttrState) quietUntilNext() error {
	return s.timed(func() error {
		clock.Advance(ttrDueInterval - 2*time.Second)
		clock.Settle()
		if n := len(s.calls.all()); n != 1 {
			return fmt.Errorf("%d model calls within one interval, want 1", n)
		}
		if err := s.settled(timeline.ReportAttemptType.Name()); err != nil {
			return err
		}
		// The reporter was still at work: the next interval's report does come.
		clock.Advance(2 * time.Second)
		clock.Settle()
		if n := len(s.calls.all()); n != 2 {
			return fmt.Errorf("%d model calls after two intervals, want 2", n)
		}
		return nil
	})
}

// ---- The host kill ----

// ttrModel is the model of the host. It answers the main loop with the queued
// calls and holds two requests open: every report's, and the one that brings the
// result of timeline_read, so that the restarted host's turn stays open.
type ttrModel struct {
	url  string
	read chan string // the result of timeline_read
	free chan struct{}
	once sync.Once

	mu              sync.Mutex
	calls           []string
	reports         int
	first, reported time.Time
}

func ttrNewModel(t *testing.T) *ttrModel {
	m := &ttrModel{read: make(chan string, 1), free: make(chan struct{})}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	t.Cleanup(m.release)
	m.url = srv.URL
	return m
}

func (m *ttrModel) release() { m.once.Do(func() { close(m.free) }) }

func (m *ttrModel) hold(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-m.free:
	}
}

func (m *ttrModel) queue(tool string, args any) error {
	in, err := json.Marshal(args)
	if err != nil {
		return err
	}
	call, err := json.Marshal(map[string]any{"index": 0, "id": "call-" + tool, "type": "function",
		"function": map[string]string{"name": tool, "arguments": string(in)}})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, string(call))
	return err
}

func (m *ttrModel) sentReports() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reports
}

// ttrToolResult is the text of the tool message that answers call id.
func ttrToolResult(body []byte, id string) (string, bool) {
	var rq struct {
		Messages []struct {
			Role       string          `json:"role"`
			ToolCallID string          `json:"tool_call_id"`
			Content    json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &rq) != nil {
		return "", false
	}
	for _, m := range rq.Messages {
		if m.Role != "tool" || m.ToolCallID != id {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) != nil {
			text = string(m.Content)
		}
		return text, true
	}
	return "", false
}

func (m *ttrModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if bytes.Contains(body, []byte("You write a short progress report")) {
		m.mu.Lock()
		m.reports++
		m.reported = time.Now()
		m.mu.Unlock()
		m.hold(r)
		return
	}
	call := ""
	if text, ok := ttrToolResult(body, "call-"+timeline.ReadTool); ok {
		select {
		case m.read <- text:
		default:
		}
		m.hold(r)
	} else {
		m.mu.Lock()
		if m.first.IsZero() {
			m.first = time.Now()
		}
		if len(m.calls) > 0 {
			call, m.calls = m.calls[0], m.calls[1:]
		}
		m.mu.Unlock()
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if call == "" {
		fmt.Fprint(w, tkmodel.ChatText("ok").Body)
		return
	}
	fmt.Fprint(w, tkmodel.SSE(
		`{"choices":[{"index":0,"delta":{"tool_calls":[`+call+`]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
		`[DONE]`,
	).Body)
}

// ttrLayer mounts the task tree and the reports, switched on, on the fake route.
func ttrLayer(url string) string {
	return fmt.Sprintf(`- insert:
    - id: route
      name: llm.openai-chat
      config: {route: fake, baseURL: %[1]q, key: "secret://timeline/fake", models: [scripted]}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Fake, contextWindow: 200000}
    - id: human.secrets
      name: human.secrets
    - id: sleep
      name: tools.testkit-sleep
    - id: timeline.tree
      name: x.timeline.tree
    - id: timeline.reports
      name: x.timeline.reports
      config: {reports: true, route: fake}
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]q
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
`, url+"/v1")
}

// seed stores a session whose one turn ended twenty minutes ago, so the report of
// level 0 is overdue, and no higher one, when a host resumes it.
func (s *ttrState) seed() error {
	st, err := sqlite.OpenHome(ttrBG, s.home)
	if err != nil {
		return err
	}
	at := time.Now().Add(-20 * time.Minute).UnixMilli()
	svc := session.NewService(cordis.New(), st, session.Config{Folder: views.New(), Clock: func() int64 { return at }})
	h, err := svc.Create(ttrBG, nil, session.CreateOptions{Header: session.Header{Cwd: s.dir}})
	if err != nil {
		return errors.Join(err, st.Close(ttrBG))
	}
	s.id = h.ID()
	d, err := event.TurnStartType.Draft(event.TurnStart{Turn: 1})
	if err == nil {
		_, err = h.Append(ttrBG, d)
	}
	if err == nil {
		_, err = h.CloseOpen(ttrBG, surface.CauseInterrupted)
	}
	return errors.Join(err, h.Close(ttrBG), st.Close(ttrBG))
}

func (s *ttrState) spawn(prompt string) {
	root := s.home.Root()
	s.host = launcher.Spawn(ttrSuiteT, launcher.Program{
		Argv: []string{dshbin.Path(ttrSuiteT, "testhook"), "--home", root, "headless", "--session", string(s.id), prompt},
		Env:  []string{"DSH_HOME=" + root, "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}, Dir: s.dir})
}

func (s *ttrState) exited() bool {
	select {
	case <-s.host.Process.Exited():
		return true
	default:
		return false
	}
}

// await waits until the running host has made done true.
func (s *ttrState) await(what string, done func() bool) error {
	ctx, cancel := context.WithTimeout(ttrBG, 3*time.Minute)
	defer cancel()
	err := procwait.Poll(ctx, func() bool { return done() || s.exited() })
	if err != nil || !done() {
		return fmt.Errorf("no %s (host ended %v, %v):\n%s", what, s.exited(), err, s.host.Stderr.String())
	}
	return nil
}

// stored reports whether the store holds a record of the type; a read that fails
// is tried again by the caller's poll.
func (s *ttrState) stored(typ string) bool {
	recs, err := ttrRecords(s.home.DB(), s.id)
	return err == nil && len(ttrOf(recs, typ)) > 0
}

func (s *ttrState) hostWithTree(table *godog.Table) error {
	var err error
	if s.want, _, err = ttrTable(table); err != nil {
		return err
	}
	s.home, s.dir, s.model = temphome.New(ttrSuiteT), ttrSuiteT.TempDir(), ttrNewModel(ttrSuiteT)
	temphome.Layer(ttrSuiteT, s.home.Root(), profile.Headless, ttrLayer(s.model.url))
	if err := s.seed(); err != nil {
		return err
	}
	if _, err := secret.NewStore(file.New(s.home.Secrets(), file.Options{})).Set(ttrBG, secret.MustParse("secret://timeline/fake"), secret.NewValue("not-a-real-key"), ""); err != nil {
		return err
	}
	if err := errors.Join(s.model.queue(timeline.TreeTool, s.want), s.model.queue("testkit_sleep", map[string]string{})); err != nil {
		return err
	}
	s.spawn("plan the work")
	if err := s.await("stored tree", func() bool { return s.stored(timeline.TreeType.Name()) }); err != nil {
		return err
	}
	// The host has taken the last queued call, so the restarted one cannot get it.
	return s.await("running testkit_sleep", func() bool { return strings.Contains(s.host.Stderr.String(), ttrSleepRunning) })
}

func (s *ttrState) reportAsked() error {
	if err := s.await("report request", func() bool { return s.model.sentReports() > 0 }); err != nil {
		return err
	}
	recs, err := ttrRecords(s.home.DB(), s.id)
	if err != nil {
		return err
	}
	if _, _, err := ttrOne[timeline.ReportRequest](recs, timeline.ReportRequestType.Name()); err != nil {
		return err
	}
	if n := len(ttrOf(recs, timeline.ReportAttemptType.Name())); n != 0 {
		return fmt.Errorf("the unanswered request already has %d attempts", n)
	}
	return nil
}

func (s *ttrState) killAndRestart() error {
	if s.exited() {
		return fmt.Errorf("the host ended by itself:\n%s", s.host.Stderr.String())
	}
	if err := s.host.Process.Kill(); err != nil {
		return err
	}
	if !s.host.Await(time.Minute) {
		return errors.New("the killed host did not exit")
	}
	if err := s.model.queue(timeline.ReadTool, map[string]string{}); err != nil {
		return err
	}
	s.spawn("go on")
	return s.await("timeline_read result", func() bool {
		select {
		case s.result = <-s.model.read:
		default:
		}
		return s.result != ""
	})
}

func (s *ttrState) sameTreeToModel(string) error {
	var got timeline.TreeView
	if err := json.Unmarshal([]byte(s.result), &got); err != nil {
		return fmt.Errorf("timeline_read gave %q: %w", s.result, err)
	}
	if !reflect.DeepEqual(got.Tree, s.want) || got.Origin != timeline.OriginModel || got.Progress != 0.5 {
		return fmt.Errorf("timeline_read gave %+v, want %+v, half done", got, s.want)
	}
	return nil
}

// noSecondReport watches the restarted host's open turn for longer than the first
// host took to ask, from when it has settled the old request and so runs its
// schedule.
func (s *ttrState) noSecondReport() error {
	if err := s.await("settled report request", func() bool { return s.stored(timeline.ReportAttemptType.Name()) }); err != nil {
		return err
	}
	s.model.mu.Lock()
	watch := max(3*s.model.reported.Sub(s.model.first), ttrMinimumWatch)
	s.model.mu.Unlock()
	fmt.Printf("    | watched the restarted host for %v\n", watch)
	if s.host.Await(watch) {
		return fmt.Errorf("the restarted host ended with its turn open:\n%s", s.host.Stderr.String())
	}
	if n := s.model.sentReports(); n != 1 {
		return fmt.Errorf("%d report requests reached the model, want 1", n)
	}
	return nil
}

func (s *ttrState) storeAfterRestart(outcome string) error {
	s.model.release()
	if !s.host.Await(2*time.Minute) || s.host.Process.ExitCode() != 0 {
		return fmt.Errorf("the restarted host did not end well:\n%s", s.host.Stderr.String())
	}
	recs, err := ttrRecords(s.home.DB(), s.id)
	if err != nil {
		return err
	}
	p, _, err := ttrOne[timeline.TreePayload](recs, timeline.TreeType.Name())
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(p.Tree, s.want) {
		return fmt.Errorf("the stored tree is %+v, want %+v", p.Tree, s.want)
	}
	_, seq, err := ttrOne[timeline.ReportRequest](recs, timeline.ReportRequestType.Name())
	if err != nil {
		return err
	}
	a, _, err := ttrOne[timeline.ReportAttempt](recs, timeline.ReportAttemptType.Name())
	if err != nil {
		return err
	}
	if a.RequestSeq != seq || string(a.Outcome) != outcome {
		return fmt.Errorf("the attempt is %+v, want %s for request %d", a, outcome, seq)
	}
	if n := s.model.sentReports(); n != 1 {
		return fmt.Errorf("%d report requests reached the model, want 1", n)
	}
	return nil
}

// ---- Off by default ----

func (s *ttrState) shippedDefaults() error {
	layer, err := profile.Bundle("x.timeline")
	if err != nil {
		return err
	}
	tree, _, issues := loader.Compose([]loader.Layer{layer})
	if len(issues) > 0 || len(tree) != 1 {
		return fmt.Errorf("the bundle composes to %d entries, %v", len(tree), issues)
	}
	if !tree[0].Disabled {
		return errors.New("the bundle is not disabled by default")
	}
	i := slices.IndexFunc(tree[0].Children, func(e loader.EntryOptions) bool { return e.Name == report.Name })
	if i < 0 {
		return errors.New("the bundle does not mount the reports")
	}
	var c report.Config
	if err := json.Unmarshal(tree[0].Children[i].Config, &c); err != nil {
		return err
	}
	if s.cfg, err = c.WithDefaults(); err != nil {
		return err
	}
	if s.cfg.Interval != ttrDueInterval {
		return fmt.Errorf("the default interval is %v, want %v", s.cfg.Interval, ttrDueInterval)
	}
	s.fake = clock.NewManual(time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC))
	s.fold = report.State{Open: true, Since: s.fake.Now().UnixMilli()}
	return nil
}

func (s *ttrState) threeIntervals() error {
	for range 3 {
		s.fake.Advance(s.cfg.Interval)
		s.at = append(s.at, s.fake.Now())
		if w, due := report.Due(s.cfg, s.fold, s.fake.Now()); due {
			s.requests = append(s.requests, w)
		}
	}
	return nil
}

func (s *ttrState) noRequest() error {
	if len(s.requests) != 0 {
		return fmt.Errorf("the scheduler emitted %+v", s.requests)
	}
	return nil
}

func (s *ttrState) onIsDue() error {
	on, st := s.cfg, s.fold
	on.Reports = true
	for i, now := range s.at {
		if w, due := report.Due(on, st, now.Add(-time.Second)); due {
			return fmt.Errorf("interval %d: due a second early: %+v", i+1, w)
		}
		w, due := report.Due(on, st, now)
		if !due || w.Level != 0 || w.End != now.UnixMilli() {
			return fmt.Errorf("interval %d: due %v, %+v", i+1, due, w)
		}
		st.Levels = []report.Level{{Asked: w.End}}
		if w, due := report.Due(on, st, now); due {
			return fmt.Errorf("interval %d: due twice: %+v", i+1, w)
		}
	}
	return nil
}

// ---- The step trace ----

// ttrKeywords is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
func ttrKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(ttrFeature)
	if err != nil {
		return nil, err
	}
	m, cur := map[string][]string{}, ""
	for l := range strings.Lines(string(b)) {
		l = strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(l, "Scenario: "); ok {
			cur = n
			continue
		}
		if k, _, _ := strings.Cut(l, " "); cur != "" && slices.Contains([]string{"Given", "When", "Then", "And", "But"}, k) {
			m[cur] = append(m[cur], k)
		}
	}
	return m, nil
}

var ttrKW map[string][]string

// ttrTrace prints each step and its outcome, and checks at the scenario's end
// that every feature step was traced in order and ended "-> done.".
func ttrTrace(ctx *godog.ScenarioContext) {
	var kw, want, done []string
	var start time.Time
	failed := false
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		fmt.Printf("Scenario: %s\n", sc.Name)
		for _, st := range sc.Steps {
			want = append(want, st.Text)
		}
		if kw = ttrKW[sc.Name]; len(kw) != len(want) {
			return c, fmt.Errorf("trace check: %d keywords for %d steps", len(kw), len(want))
		}
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if !failed && len(done) < len(kw) {
			fmt.Printf("  %s %s\n", kw[len(done)], st.Text)
			start = time.Now()
		}
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if failed {
			return c, nil
		}
		took := time.Since(start).Seconds()
		if err == nil && status == godog.StepPassed {
			done = append(done, st.Text)
			fmt.Printf("  -> done. (%.3fs)\n", took)
			return c, nil
		}
		failed = true
		if err == nil {
			err = fmt.Errorf("step %s", status)
		}
		first, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Printf("  -> error: %s (%.3fs)\n", first, took)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if err == nil && !slices.Equal(done, want) {
			err = fmt.Errorf("trace check: steps done %q, want %q", done, want)
		}
		return c, err
	})
}

func InitializeScenario_inspector_timeline_recall_and_chat_import_weighted_task_tree_and_timed_reports(ctx *godog.ScenarioContext) {
	s := &ttrState{}
	ttrTrace(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return c, errors.Join(err, s.finish())
	})

	ctx.Step(`^a temp home with session S1 holding a three-level weighted tree:$`, s.homeWithTree)
	ctx.Step(`^the tree is exported, imported into a new session S2 and the home is reopened$`, s.exportImportReopen)
	ctx.Step(`^the one "([^"]*)" record of S2 read back from the store holds S1's tree$`, s.importedRecord)
	ctx.Step(`^S2's View equals S1's: the same tree and shares, selected, ([\d.]+)% done$`, s.sameView)
	ctx.Step(`^S1's records are unchanged$`, s.sourceUnchanged)

	ctx.Step(`^a temp home with reports switched on and a scripted model fake whose handler reads the store when called$`, s.reportsOn)
	ctx.Step(`^a session on the fake clock with a tree, whose open turn says "([^"]*)"$`, s.openTurn)
	ctx.Step(`^one report interval elapses on the fake clock$`, func() error { return s.timed(func() error { return s.elapse(1) }) })
	ctx.Step(`^the durable "([^"]*)" event was already committed in the store when the model handler ran$`, s.committedAtDispatch)
	ctx.Step(`^the handler was sent exactly the logged system text and prompt, which hold the tree and "([^"]*)"$`, s.sentAsLogged)
	ctx.Step(`^after the call exactly one "([^"]*)" event referencing that request is persisted$`, s.oneAttempt)
	ctx.Step(`^until the next interval elapses there is no second request, attempt or call$`, s.quietUntilNext)

	ctx.Step(`^dshbin started by launcher on a test-owned temp home with a two-level tree:$`, s.hostWithTree)
	ctx.Step(`^the host asked its model for the report of an elapsed interval and has no answer$`, s.reportAsked)
	ctx.Step(`^the host is killed and restarted on the same home$`, s.killAndRestart)
	ctx.Step(`^"([^"]*)" returns the same tree to the restarted host's model$`, s.sameTreeToModel)
	ctx.Step(`^no report fires twice for one interval while the restarted host's turn stays open$`, s.noSecondReport)
	ctx.Step(`^the store holds one tree, one report request and its one attempt, "([^"]*)"$`, s.storeAfterRestart)

	ctx.Step(`^the default bundle and the pure scheduler with a fake clock$`, s.shippedDefaults)
	ctx.Step(`^three intervals elapse$`, s.threeIntervals)
	ctx.Step(`^the scheduler emits no report request$`, s.noRequest)
	ctx.Step(`^with the bundle's one switch on it emits one at each of the three intervals$`, s.onIsDue)
}

func TestE2E_inspector_timeline_recall_and_chat_import_weighted_task_tree_and_timed_reports(t *testing.T) {
	ttrSuiteT = t
	var err error
	if ttrKW, err = ttrKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "inspector_timeline_recall_and_chat_import_weighted_task_tree_and_timed_reports",
		ScenarioInitializer: InitializeScenario_inspector_timeline_recall_and_chat_import_weighted_task_tree_and_timed_reports,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ttrFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the weighted task tree and timed reports scenarios failed")
	}
}
