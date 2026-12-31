//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/recall"
)

// The e2e suite of Stage 9.4 (DH-D-XINSPECT-6, C226; M5-TC-38,
// DH-T-XINSPECT-11): x.recall.tools with its default configuration, over the
// SQLite store of a temp home, called through the tool pipeline by a session.

const wsrFeature = "inspector_timeline_recall_and_chat_import_workspace_session_recall.feature"

// wsrSuiteT owns the scenarios' temp homes.
var wsrSuiteT *testing.T

// wsrAnswer is session_search's result as the model reads it. It is declared
// here, not taken from recall, so a renamed field fails the suite.
type wsrAnswer struct {
	Truncated  *bool  `json:"truncated"`
	NextCursor string `json:"next_cursor"`
	Sessions   []struct {
		SessionID string `json:"session_id"`
		Snippet   string `json:"snippet"`
	} `json:"sessions"`
	raw string
}

func (a wsrAnswer) ids() []string {
	ids := []string{}
	for _, s := range a.Sessions {
		ids = append(ids, s.SessionID)
	}
	slices.Sort(ids)
	return ids
}

type wsrState struct {
	home   home.Layout
	dirs   map[string]string // each workspace's directory
	in     map[string]string // each recorded session's workspace
	texts  map[string]string // and its prompt
	phrase string

	root    *cordis.Context
	st      *sqlite.Store
	reg     *workspace.Registry
	sess    session.Service
	svc     tools.Service
	callers map[string]session.Handle // each workspace's calling session
	step    int

	answer wsrAnswer
}

// create makes the temp home with workspaces A and B and opens its store.
func (s *wsrState) create() error {
	s.home = temphome.New(wsrSuiteT)
	s.dirs, s.in, s.texts = map[string]string{}, map[string]string{}, map[string]string{}
	if err := s.open(); err != nil {
		return err
	}
	for _, name := range []string{"A", "B"} {
		s.dirs[name] = filepath.Join(s.home.Root(), "ws", name)
		if err := os.MkdirAll(s.dirs[name], 0o700); err != nil {
			return err
		}
		if _, err := s.reg.Add(context.Background(), s.dirs[name]); err != nil {
			return err
		}
	}
	return nil
}

// open opens the home's store and mounts x.recall.tools beside a tool pipeline.
func (s *wsrState) open() error {
	ctx := context.Background()
	s.callers, s.step = map[string]session.Handle{}, 0
	s.root = cordis.New()
	s.root.Loggers().ClearExporters()
	var err error
	if s.st, err = sqlite.Open(ctx, s.home.DB()); err != nil {
		return err
	}
	if s.reg, err = workspace.Open(ctx, s.st); err != nil {
		return err
	}
	if _, err = session.StoreKey.Provide(s.root, store.Store(s.st)); err != nil {
		return err
	}
	if _, err = kv.DBKey.Provide(s.root, kv.DB(s.st)); err != nil {
		return err
	}
	table := scope.NewTable(s.root)
	s.svc = core.NewWith(s.root, table, core.Config{})
	if _, err = tools.Key.Provide(s.root, s.svc); err != nil {
		return err
	}
	ps, err := prompt.New(s.root, table, prompt.Config{})
	if err != nil {
		return err
	}
	if _, err = prompt.Key.Provide(s.root, ps); err != nil {
		return err
	}
	f, err := s.root.Use(recall.Component, recall.Config{})
	if err == nil {
		err = f.Wait()
	}
	s.sess = session.NewService(s.root, s.st, session.Config{})
	return err
}

// close ends the calling sessions, the tree and the store; the home stays.
func (s *wsrState) close() error {
	var errs []error
	for _, h := range s.callers {
		errs = append(errs, h.Close(context.Background()))
	}
	s.callers = nil
	if s.root != nil {
		s.root.Dispose()
		s.root = nil
	}
	if s.st != nil {
		errs = append(errs, s.st.Close(context.Background()))
		s.st = nil
	}
	return errors.Join(errs...)
}

func wsrAppend(h session.Handle, d event.Draft, err error) error {
	if err == nil {
		_, err = h.Append(context.Background(), d)
	}
	return err
}

func wsrSay(h session.Handle, text string) error {
	m, err := vocab.RestoreMessage("m-"+string(h.ID()), vocab.RoleUser, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	return wsrAppend(h, d, err)
}

// start is a new live session of workspace ws whose person said text.
func (s *wsrState) start(ws, id, text string) (session.Handle, error) {
	ctx := context.Background()
	dir, ok := s.dirs[ws]
	if !ok {
		return nil, fmt.Errorf("session %s: no workspace %q", id, ws)
	}
	h, err := s.sess.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: dir, CreatedAt: time.Now()}})
	if err != nil {
		return nil, err
	}
	w, err := s.reg.ByPath(ctx, dir)
	if err == nil {
		err = s.reg.Attach(ctx, w.ID, session.ID(id))
	}
	if err == nil {
		err = wsrSay(h, text)
	}
	if err != nil {
		return nil, errors.Join(err, h.Close(ctx))
	}
	return h, nil
}

// record is an earlier, ended session.
func (s *wsrState) record(ws, id, text string) error {
	h, err := s.start(ws, id, text)
	if err != nil {
		return err
	}
	s.in[id], s.texts[id] = ws, text
	return h.Close(context.Background())
}

// search has the model of ws's calling session call session_search through the
// pipeline, in a step of its own, with args beside the phrase. The caller's own
// prompt holds the phrase too.
func (s *wsrState) search(ws string, args map[string]any) (wsrAnswer, error) {
	ctx := context.Background()
	h := s.callers[ws]
	if h == nil {
		var err error
		if h, err = s.start(ws, "caller-"+strings.ToLower(ws), "what did we do about the "+s.phrase+"?"); err != nil {
			return wsrAnswer{}, err
		}
		s.callers[ws] = h
		d, err := event.TurnStartType.Draft(event.TurnStart{Turn: 1})
		if err := wsrAppend(h, d, err); err != nil {
			return wsrAnswer{}, err
		}
	}
	in := map[string]any{"query": s.phrase}
	for k, v := range args {
		in[k] = v
	}
	b, err := json.Marshal(in)
	if err != nil {
		return wsrAnswer{}, err
	}
	s.step++
	d, err := event.StepStartType.Draft(event.StepStart{Turn: 1, Step: s.step})
	if err := wsrAppend(h, d, err); err != nil {
		return wsrAnswer{}, err
	}
	call := fmt.Sprintf("call-%d", s.step)
	m, err := vocab.RestoreMessage("a-"+call, vocab.RoleAssistant, nil, vocab.ToolUseBlock(call, "session_search", b))
	if err != nil {
		return wsrAnswer{}, err
	}
	d, err = event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
	if err := wsrAppend(h, d, err); err != nil {
		return wsrAnswer{}, err
	}
	v, err := s.svc.Resolve(ctx, tools.Target{Agent: agent.Ref{Session: h.ID(), Incarnation: 1}})
	if err != nil {
		return wsrAnswer{}, err
	}
	defer v.Release()
	res, err := s.svc.ExecuteBatch(ctx, tools.Batch{View: v, Log: h, Calls: []tools.CallRequest{{ID: call, Name: "session_search", Arguments: string(b)}}})
	if err != nil {
		return wsrAnswer{}, err
	}
	d, err = event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: s.step})
	if err := wsrAppend(h, d, err); err != nil {
		return wsrAnswer{}, err
	}
	if len(res.Results) != 1 || res.Results[0].IsError {
		return wsrAnswer{}, fmt.Errorf("session_search %s: %+v", b, res.Results)
	}
	out := wsrAnswer{raw: res.Results[0].Text}
	if err := json.Unmarshal([]byte(out.raw), &out); err != nil {
		return wsrAnswer{}, fmt.Errorf("session_search %s: %w in %s", b, err, out.raw)
	}
	if out.Truncated == nil {
		return wsrAnswer{}, fmt.Errorf("session_search %s: no truncated field in %s", b, out.raw)
	}
	return out, nil
}

// of is the recorded sessions of ws whose prompt holds the phrase, sorted.
func (s *wsrState) of(ws string) []string {
	ids := []string{}
	for id, in := range s.in {
		if in == ws && strings.Contains(s.texts[id], s.phrase) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (s *wsrState) sessionsInBoth(table *godog.Table) error {
	if err := s.create(); err != nil {
		return err
	}
	for _, r := range table.Rows[1:] {
		if err := s.record(r.Cells[1].Value, r.Cells[0].Value, r.Cells[2].Value); err != nil {
			return err
		}
	}
	return nil
}

// phraseInBoth reads the reopened store itself, without recall, so a phrase
// missing from B cannot make the search look limited.
func (s *wsrState) phraseInBoth(phrase string) error {
	if err := s.close(); err != nil {
		return err
	}
	if err := s.open(); err != nil {
		return err
	}
	s.phrase = phrase
	ctx := context.Background()
	for id, text := range s.texts {
		r, err := s.st.OpenRead(ctx, id)
		if err != nil {
			return err
		}
		recs, err := r.Read(ctx, 0, 0, store.ReadOptions{})
		if err := errors.Join(err, r.Close(ctx)); err != nil {
			return err
		}
		if !slices.ContainsFunc(recs, func(rec store.Record) bool { return strings.Contains(string(rec.Payload), text) }) {
			return fmt.Errorf("the reopened store does not hold %s's prompt %q", id, text)
		}
	}
	for _, ws := range []string{"A", "B"} {
		if len(s.of(ws)) == 0 {
			return fmt.Errorf("no session of %s holds %q", ws, phrase)
		}
	}
	return nil
}

func (s *wsrState) searchFrom(ws string) error {
	var err error
	s.answer, err = s.search(ws, nil)
	return err
}

func (s *wsrState) onlySessionsOf(ws string) error {
	if len(s.answer.Sessions) == 0 {
		return errors.New("the search returned no session")
	}
	for _, h := range s.answer.Sessions {
		if s.in[h.SessionID] != ws {
			return fmt.Errorf("%s is not an earlier session of %s; the answer is %s", h.SessionID, ws, s.answer.raw)
		}
	}
	return nil
}

func wsrSame(a wsrAnswer, list string) error {
	if got := strings.Join(a.ids(), ", "); got != list {
		return fmt.Errorf("the search returned %q, want %q", got, list)
	}
	return nil
}

func (s *wsrState) returned(list string) error { return wsrSame(s.answer, list) }

func (s *wsrState) nothingOf(ws string) error {
	for id, in := range s.in {
		if in == ws && (strings.Contains(s.answer.raw, id) || strings.Contains(s.answer.raw, s.texts[id])) {
			return fmt.Errorf("the answer tells of %s, a session of %s: %s", id, ws, s.answer.raw)
		}
	}
	return nil
}

func (s *wsrState) byIDNone(ws string) error {
	a, err := s.search("A", map[string]any{"session_ids": s.of(ws)})
	if err != nil {
		return err
	}
	return wsrSame(a, "")
}

func (s *wsrState) sameFrom(ws, list string) error {
	a, err := s.search(ws, nil)
	if err != nil {
		return err
	}
	return wsrSame(a, list)
}

func (s *wsrState) homeWithMatching(n int, ws string) error {
	if err := s.create(); err != nil {
		return err
	}
	s.phrase = "zebra rollout"
	return s.matching(n, ws)
}

func (s *wsrState) matching(n int, ws string) error {
	for i := range n {
		if err := s.record(ws, fmt.Sprintf("%s-%03d", strings.ToLower(ws), i), fmt.Sprintf("%s, part %d", s.phrase, i)); err != nil {
			return err
		}
	}
	return nil
}

func wsrPage(a wsrAnswer, n int, truncated bool) error {
	if len(a.Sessions) != n || *a.Truncated != truncated {
		return fmt.Errorf("%d results with truncated: %v, want %d with truncated: %v", len(a.Sessions), *a.Truncated, n, truncated)
	}
	return nil
}

func (s *wsrState) page(n int, truncated string) error {
	return wsrPage(s.answer, n, truncated == "true")
}

func (s *wsrState) differentOf(n int, ws string) error {
	if got := len(slices.Compact(s.answer.ids())); got != n {
		return fmt.Errorf("%d different sessions, want %d", got, n)
	}
	return s.onlySessionsOf(ws)
}

func (s *wsrState) nextPage(n int, truncated string) error {
	if s.answer.NextCursor == "" {
		return errors.New("the truncated page has no next_cursor")
	}
	a, err := s.search("A", map[string]any{"cursor": s.answer.NextCursor})
	if err != nil {
		return err
	}
	if err := wsrPage(a, n, truncated == "true"); err != nil {
		return err
	}
	both := slices.Sorted(slices.Values(append(s.answer.ids(), a.ids()...)))
	if want := s.of("A"); !slices.Equal(both, want) {
		return fmt.Errorf("the two pages hold %v, want each of A's %d matching sessions once", both, len(want))
	}
	return nil
}

func (s *wsrState) exactly(n, want int, truncated string) error {
	a, err := s.search("A", map[string]any{"session_ids": s.of("A")[:n]})
	if err != nil {
		return err
	}
	return wsrPage(a, want, truncated == "true")
}

// wsrKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var wsrKW map[string][]string

func wsrKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(wsrFeature)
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

// wsrTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type wsrTrace struct {
	name       string
	want, done []string
	start      time.Time
	failed     bool
}

func (tr *wsrTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = wsrTrace{name: sc.Name}
		for _, st := range sc.Steps {
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		if len(wsrKW[sc.Name]) != len(sc.Steps) {
			return c, fmt.Errorf("trace check: %d keywords for %d steps", len(wsrKW[sc.Name]), len(sc.Steps))
		}
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if !tr.failed && len(tr.done) < len(tr.want) {
			fmt.Printf("  %s %s\n", wsrKW[tr.name][len(tr.done)], st.Text)
			tr.start = time.Now()
		}
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		took := time.Since(tr.start).Seconds()
		if err == nil && status == godog.StepPassed {
			tr.done = append(tr.done, st.Text)
			fmt.Printf("  -> done. (%.3fs)\n", took)
			return c, nil
		}
		tr.failed = true
		if err == nil {
			err = fmt.Errorf("step %s", status)
		}
		first, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Printf("  -> error: %s (%.3fs)\n", first, took)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if err == nil && !slices.Equal(tr.done, tr.want) {
			err = fmt.Errorf("trace check: steps done %q, want %q", tr.done, tr.want)
		}
		return c, err
	})
}

func InitializeScenario_inspector_timeline_recall_and_chat_import_workspace_session_recall(ctx *godog.ScenarioContext) {
	s := &wsrState{}
	(&wsrTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return c, errors.Join(err, s.close())
	})

	ctx.Step(`^a temp home with sessions in workspaces A and B:$`, s.sessionsInBoth)
	ctx.Step(`^the home's store, closed and opened again, holds the phrase "([^"]*)" in sessions of both workspaces$`, s.phraseInBoth)
	ctx.Step(`^a session in (A|B) searches a phrase present in both$`, s.searchFrom)
	ctx.Step(`^only (A|B)'s sessions are returned$`, s.onlySessionsOf)
	ctx.Step(`^the sessions returned are "([^"]*)"$`, s.returned)
	ctx.Step(`^the answer names no session of (A|B) and quotes none of their text$`, s.nothingOf)
	ctx.Step(`^the same search asked for (B)'s sessions by id returns none$`, s.byIDNone)
	ctx.Step(`^the same search by a session in (A|B) returns "([^"]*)"$`, s.sameFrom)

	ctx.Step(`^a temp home with (\d+) matching sessions in workspace (A|B)$`, s.homeWithMatching)
	ctx.Step(`^(\d+) matching sessions in workspace (A|B)$`, s.matching)
	ctx.Step(`^recall searches$`, func() error { return s.searchFrom("A") })
	ctx.Step(`^(\d+) results are returned with "truncated: (true|false)"$`, s.page)
	ctx.Step(`^they are (\d+) different sessions of (A|B)$`, s.differentOf)
	ctx.Step(`^the next page returns the other (\d+) with "truncated: (true|false)"$`, s.nextPage)
	ctx.Step(`^a search of exactly (\d+) matching sessions returns (\d+) with "truncated: (true|false)"$`, s.exactly)
}

func TestE2E_inspector_timeline_recall_and_chat_import_workspace_session_recall(t *testing.T) {
	wsrSuiteT = t
	var err error
	if wsrKW, err = wsrKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "inspector_timeline_recall_and_chat_import_workspace_session_recall",
		ScenarioInitializer: InitializeScenario_inspector_timeline_recall_and_chat_import_workspace_session_recall,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{wsrFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the workspace session recall scenarios failed")
	}
}
