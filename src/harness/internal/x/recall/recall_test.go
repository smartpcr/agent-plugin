package recall_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/recall"
)

var bg = context.Background()

// epoch is the time of the fixture's first session; each later one, and each
// event, is a minute on.
var epoch = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

// fixture is a home store with workspaces A and B, and x.recall.tools mounted
// on a tree with a tool executor. "me", in A, is the calling session.
type fixture struct {
	t    *testing.T
	fork *cordis.Fiber
	st   *sqlite.Store
	reg  *workspace.Registry
	svc  htools.Service
	ps   *prompt.Service
	sess session.Service
	me   session.Handle
	dirs map[string]string
	now  time.Time
	step int
	// as is the session calls are attributed to; "" is "me".
	as session.ID
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func newFixture(t *testing.T, cfg recall.Config) *fixture {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	home := t.TempDir()
	f := &fixture{t: t, dirs: map[string]string{}, now: epoch}
	f.st = must[*sqlite.Store](t)(sqlite.Open(bg, filepath.Join(home, "sessions.db")))
	t.Cleanup(func() { _ = f.st.Close(bg) })
	f.reg = must[*workspace.Registry](t)(workspace.Open(bg, f.st))
	for _, name := range []string{"A", "B"} {
		f.dirs[name] = filepath.Join(home, name)
		if err := os.MkdirAll(f.dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
		must[workspace.Workspace](t)(f.reg.Add(bg, f.dirs[name]))
	}
	session.StoreKey.Provide(root, store.Store(f.st))
	kv.DBKey.Provide(root, kv.DB(f.st))
	table := scope.NewTable(root)
	f.svc = core.NewWith(root, table, core.Config{})
	htools.Key.Provide(root, f.svc)
	f.ps = must[*prompt.Service](t)(prompt.New(root, table, prompt.Config{}))
	prompt.Key.Provide(root, f.ps)
	f.fork = must[*cordis.Fiber](t)(root.Use(recall.Component, cfg))
	if err := f.fork.Wait(); err != nil {
		t.Fatal(err)
	}
	f.sess = session.NewService(root, f.st, session.Config{Clock: func() int64 {
		f.now = f.now.Add(time.Minute)
		return f.now.UnixMilli()
	}})
	f.me = f.open("A", session.Header{ID: "me"})
	t.Cleanup(func() { _ = f.me.Close(bg) })
	return f
}

// open creates session h in the workspace at dir, a name of f.dirs or a path.
func (f *fixture) open(dir string, h session.Header) session.Handle {
	f.t.Helper()
	if d, ok := f.dirs[dir]; ok {
		dir = d
	}
	h.Cwd = dir
	f.now = f.now.Add(time.Minute)
	h.CreatedAt = f.now
	hd := must[session.Handle](f.t)(f.sess.Create(bg, nil, session.CreateOptions{Header: h}))
	ws := must[workspace.Workspace](f.t)(f.reg.ByPath(bg, dir))
	if err := f.reg.Attach(bg, ws.ID, session.ID(h.ID)); err != nil {
		f.t.Fatal(err)
	}
	return hd
}

// sub is a closed session of creator's subagent with one prompt. Like the ones
// delegate/subagent makes it names its creator and is attached to no workspace.
func (f *fixture) sub(dir string, id, creator session.ID, text string) {
	f.t.Helper()
	f.now = f.now.Add(time.Minute)
	h := must[session.Handle](f.t)(f.sess.Create(bg, nil, session.CreateOptions{Header: session.Header{
		ID: string(id), Cwd: f.dirs[dir], Creator: string(creator), Origin: "subagent", CreatedAt: f.now}}))
	f.say(h, string(id)+"-0", text)
	if err := h.Close(bg); err != nil {
		f.t.Fatal(err)
	}
}

// add is a closed session of the workspace at dir with one prompt per text.
func (f *fixture) add(dir string, id session.ID, texts ...string) {
	f.t.Helper()
	h := f.open(dir, session.Header{ID: string(id)})
	for i, text := range texts {
		f.say(h, fmt.Sprintf("%s-%d", id, i), text)
	}
	if err := h.Close(bg); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) append(h session.Handle, d event.Draft, err error) event.Seq {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
	e, err := h.Append(bg, d)
	if err != nil {
		f.t.Fatal(err)
	}
	return e.Seq
}

func (f *fixture) say(h session.Handle, id, text string) event.Seq {
	f.t.Helper()
	m := must[vocab.Message](f.t)(vocab.RestoreMessage(id, vocab.RoleUser, nil, vocab.TextBlock(text)))
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	return f.append(h, d, err)
}

// call has the model of "me" call name through the executor in a step of its
// own, as a turn does.
func (f *fixture) call(name, args string) (text string, failed bool) {
	f.t.Helper()
	f.step++
	if f.step == 1 {
		d, err := event.TurnStartType.Draft(event.TurnStart{Turn: 1})
		f.append(f.me, d, err)
		f.say(f.me, "ask", "what did we do about the zebra rollout?")
	}
	d, err := event.StepStartType.Draft(event.StepStart{Turn: 1, Step: f.step})
	f.append(f.me, d, err)
	id := fmt.Sprintf("c%d", f.step)
	m := must[vocab.Message](f.t)(vocab.RestoreMessage("a"+id, vocab.RoleAssistant, nil, vocab.ToolUseBlock(id, name, json.RawMessage(args))))
	d, err = event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
	f.append(f.me, d, err)
	as := f.as
	if as == "" {
		as = "me"
	}
	v, err := f.svc.Resolve(bg, htools.Target{Agent: agent.Ref{Session: as, Incarnation: 1}})
	if err != nil {
		f.t.Fatal(err)
	}
	res, err := f.svc.ExecuteBatch(bg, htools.Batch{View: v, Log: f.me, Calls: []htools.CallRequest{{ID: id, Name: name, Arguments: args}}})
	if err != nil {
		f.t.Fatal(err)
	}
	d, err = event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: f.step})
	f.append(f.me, d, err)
	return res.Results[0].Text, res.Results[0].IsError
}

// ask is call's decoded result; a failed call fails the test.
func ask[Out any](f *fixture, name, args string) Out {
	f.t.Helper()
	text, failed := f.call(name, args)
	if failed {
		f.t.Fatalf("%s %s: %s", name, args, text)
	}
	var out Out
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		f.t.Fatalf("%s %s: %v in %s", name, args, err, text)
	}
	return out
}

func (f *fixture) search(args string) []string {
	f.t.Helper()
	ids := []string{}
	for _, h := range ask[recall.SearchOut](f, recall.SearchName, args).Sessions {
		ids = append(ids, h.SessionID)
	}
	slices.Sort(ids)
	return ids
}

func (f *fixture) events(args string) []uint64 {
	f.t.Helper()
	seqs := []uint64{}
	for _, h := range ask[recall.EventSearchOut](f, recall.EventSearchName, args).Events {
		seqs = append(seqs, h.Seq)
	}
	slices.Sort(seqs)
	return seqs
}

func (f *fixture) want(what string, got any, want string) {
	f.t.Helper()
	if fmt.Sprint(got) != want {
		f.t.Errorf("%s = %v, want %s", what, got, want)
	}
}

// Stage 9.4, scenario "Recall limited to the workspace": a phrase in both
// workspaces finds only the caller's, by search and by id, however its
// workspace's directory is spelt; a session it may not see is answered as one
// that does not exist.
//
//dsh:test DH-T-XINSPECT-11
func TestRecallStaysInTheWorkspace(t *testing.T) {
	f := newFixture(t, recall.Config{})
	f.add("A", "a1", "the zebra rollout waits for the audit")
	f.add("A", "a2", "zebra rollout done")
	f.add("A", "old", "zebra rollout archived")
	f.add("B", "b1", "zebra rollout of the other team")
	if err := f.reg.SetArchive(bg, "old", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	want := "[a1 a2]"
	link := filepath.Join(filepath.Dir(f.dirs["A"]), "link")
	if err := os.Symlink(f.dirs["A"], link); err != nil {
		t.Logf("no symlink here, so the linked workspace is not checked: %v", err)
	} else {
		f.add(link, "a3", "zebra rollout through the link")
		want = "[a1 a2 a3]"
	}
	f.want("sessions found", f.search(`{"query":"zebra rollout"}`), want)
	f.want("literal", f.search(`{"query":"EBRA ROLL","mode":"literal"}`), want)
	f.want("hidden sessions asked for by id", f.search(`{"query":"zebra rollout","session_ids":["b1","old","me"]}`), "[]")

	for name, args := range map[string]string{
		recall.EventSearchName: `{"session_id":%q,"query":"zebra"}`, recall.TraceName: `{"session_id":%q}`,
		recall.EventTraceName: `{"session_id":%q,"seq":0}`, recall.EventReadName: `{"session_id":%q,"seq":0}`,
	} {
		missing, failed := f.call(name, fmt.Sprintf(args, "nope"))
		if !failed {
			t.Fatalf("%s of a missing session = %s", name, missing)
		}
		for _, id := range []string{"b1", "old"} {
			got, failed := f.call(name, fmt.Sprintf(args, id))
			if !failed || strings.ReplaceAll(got, id, "nope") != missing {
				t.Errorf("%s of hidden %s = %q, want the answer for a missing one, %q", name, id, got, missing)
			}
		}
	}
}

// A subagent's session, which no workspace holds, belongs to the workspace of
// the session that created it, for the caller and for the session read alike:
// its workspace finds and reads it, no other caller does, and it is hidden with
// its creator. One whose creator is gone is nobody's.
//
//dsh:test DH-T-XINSPECT-11
func TestRecallCountsASubagentToItsCreator(t *testing.T) {
	f := newFixture(t, recall.Config{})
	f.add("A", "a1", "zebra")
	f.add("A", "old", "zebra")
	f.add("B", "b1", "zebra")
	f.sub("A", "a1-kid", "a1", "zebra")
	f.sub("A", "a1-grandkid", "a1-kid", "zebra")
	f.sub("A", "old-kid", "old", "zebra")
	f.sub("B", "b1-kid", "b1", "zebra")
	f.sub("A", "loose", "", "zebra")
	f.sub("A", "loose-kid", "loose", "zebra")
	f.sub("A", "orphan", "never-was", "zebra")
	if err := f.reg.SetArchive(bg, "old", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	all := []string{"a1", "a1-grandkid", "a1-kid", "b1", "b1-kid", "loose", "loose-kid", "old", "old-kid", "orphan"}
	for _, c := range []struct {
		as   session.ID
		sees []string
	}{
		{"me", []string{"a1", "a1-grandkid", "a1-kid"}},
		{"a1-kid", []string{"a1", "a1-grandkid", "a1-kid"}},
		{"b1", []string{"b1", "b1-kid"}},
		{"b1-kid", []string{"b1", "b1-kid"}},
		{"loose", []string{"loose", "loose-kid"}},
	} {
		f.as = c.as
		found := f.search(`{"query":"zebra"}`)
		want := slices.DeleteFunc(slices.Clone(c.sees), func(id string) bool { return id == string(c.as) })
		if c.as == "a1-kid" {
			// The fixture logs every call in "me", which is in A too.
			found = slices.DeleteFunc(found, func(id string) bool { return id == "me" })
		}
		f.want(fmt.Sprintf("found as %s", c.as), found, fmt.Sprint(want))
		for _, id := range all {
			text, failed := f.call(recall.EventReadName, fmt.Sprintf(`{"session_id":%q,"seq":0}`, id))
			if failed == slices.Contains(c.sees, id) || failed && !strings.Contains(text, "no session "+id) {
				t.Errorf("%s reads %s = %q (error %v)", c.as, id, text, failed)
			}
		}
	}
	f.as = "a1-kid"
	f.want("a subagent's own events, its default", ask[recall.EventSearchOut](f, recall.EventSearchName, `{"query":"zebra"}`).SessionID, "a1-kid")
}

// Stage 9.4, scenario "Result cap": 150 matching sessions give one page of 100
// that says it is truncated, within the pipeline's result bound, and the
// cursor gives the other 50.
//
//dsh:test DH-T-XINSPECT-11
func TestRecallCapsAPage(t *testing.T) {
	f := newFixture(t, recall.Config{})
	for i := range 150 {
		f.add("A", session.ID(fmt.Sprintf("s%03d", i)), "zebra "+strings.Repeat("padding of a long prompt ", 40))
	}
	first := ask[recall.SearchOut](f, recall.SearchName, `{"query":"zebra"}`)
	if len(first.Sessions) != 100 || !first.Truncated || first.NextCursor == "" {
		t.Fatalf("first page: %d sessions, truncated %v, cursor %q", len(first.Sessions), first.Truncated, first.NextCursor)
	}
	rest := ask[recall.SearchOut](f, recall.SearchName, fmt.Sprintf(`{"query":"zebra","cursor":%q}`, first.NextCursor))
	seen := map[string]bool{}
	for _, h := range append(first.Sessions, rest.Sessions...) {
		seen[h.SessionID] = true
	}
	if len(rest.Sessions) != 50 || rest.Truncated || len(seen) != 150 {
		t.Fatalf("second page: %d sessions, truncated %v; %d distinct", len(rest.Sessions), rest.Truncated, len(seen))
	}
	if text, failed := f.call(recall.SearchName, `{"query":"zebra","cursor":"junk"}`); !failed || !strings.Contains(text, "cursor") {
		t.Errorf("a foreign cursor = %q (error %v)", text, failed)
	}
}

// The caller's own session is never found by session_search, and
// session_event_search over it, its default, ends before the calling step.
//
//dsh:test DH-T-XINSPECT-11
func TestRecallLeavesOutTheCall(t *testing.T) {
	f := newFixture(t, recall.Config{})
	f.add("A", "a1", "the zebra rollout")
	f.want("sessions", f.search(`{"query":"zebra"}`), "[a1]")
	// seq 1 is the prompt; the first step's message (3), call (4) and
	// result (5) name zebra too, and belong to an earlier step by now; this one's
	// start at 7.
	got := f.events(`{"query":"zebra"}`)
	f.want("own events of the earlier step, not of the call", got, "[1 3 4 5]")
	f.want("up to a seq in the call itself", f.events(`{"query":"zebra","seq_from":100,"seq_to":10000}`), "[]")
	f.want("a word only the call holds", f.events(`{"query":"quagga"}`), "[]")
	f.want("another session", f.events(`{"query":"zebra","session_id":"a1"}`), "[0]")
}

// The windows and the lists of the two searches narrow in the search itself: an
// event window leaves out a session whose only match lies outside it, a
// creation window goes by the session.
//
//dsh:test DH-T-XINSPECT-11
func TestRecallFilters(t *testing.T) {
	f := newFixture(t, recall.Config{})
	f.add("A", "early", "zebra", "filler", "filler") // created 03:02, events 03:03 to 03:05
	f.add("A", "late", "filler", "filler", "zebra")  // created 03:06, events 03:07 to 03:09
	child := f.open("A", session.Header{ID: "child", Creator: "early", Origin: "subagent"})
	f.say(child, "child-0", "zebra")
	if err := child.Close(bg); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ args, want string }{
		{`"event_seq_from":1`, "[late]"},
		{`"event_seq_to":0`, "[child early]"},
		{`"event_time_from":"2026-01-02T03:04:00Z","event_time_to":"2026-01-02T03:09:00Z"`, "[late]"},
		{`"created_at_from":"2026-01-02T03:05:00Z"`, "[child late]"},
		{`"created_at_to":"2026-01-02T04:05:00+01:00"`, "[early]"},
		{`"parent_session_ids":["early"]`, "[child]"},
		{`"parent_session_ids":["early"],"include_root_sessions":true`, "[child early late]"},
		{`"include_root_sessions":true`, "[early late]"},
		{`"session_ids":["late","child"]`, "[child late]"},
		{`"event_types":["user/message"]`, "[child early late]"},
		{`"event_types":["tool/result"]`, "[]"},
		{`"event_surfaces":["current"]`, "[child early late]"},
		{`"event_surfaces":["shadowed","log-only"]`, "[]"},
		// Every argument name of the upstream tool.
		{`"session_ids":["late"],"created_at_from":"2026-01-02T03:00:00Z","created_at_to":"2026-01-02T04:00:00Z","parent_session_ids":["x"],"include_root_sessions":true,` +
			`"event_seq_from":0,"event_seq_to":9,"event_time_from":"2026-01-02T03:00:00Z","event_time_to":"2026-01-02T04:00:00Z","event_types":["user/message"],"event_surfaces":["current"]`, "[late]"},
	} {
		f.want(c.args, f.search(`{"query":"zebra",`+c.args+`}`), c.want)
	}
	for _, c := range []struct{ args, want string }{
		{`"seq_from":1`, "[1 2]"}, {`"seq_from":1,"seq_to":1`, "[1]"},
		{`"time_from":"2026-01-02T03:05:00Z"`, "[2]"}, {`"time_to":"2026-01-02T03:04:00Z"`, "[1]"},
		{`"event_types":["assistant/message"]`, "[]"}, {`"surfaces":["log-only"]`, "[]"},
	} {
		f.want(c.args, f.events(`{"query":"filler","session_id":"early",`+c.args+`}`), c.want)
	}
	for name, args := range map[string]string{recall.SearchName: `{"query":"zebra","event_surfaces":["hidden"]}`, recall.EventSearchName: `{"query":"zebra","time_to":"yesterday"}`} {
		if text, failed := f.call(name, args); !failed || !strings.Contains(text, "hidden") && !strings.Contains(text, "RFC 3339") {
			t.Errorf("%s %s = %q (error %v), want an argument error", name, args, text, failed)
		}
	}
}

// session_trace names the readable part of a lineage and marks the rest without
// its id; session_event_trace and session_event_read answer for one event.
//
//dsh:test DH-T-XINSPECT-11
func TestRecallTraces(t *testing.T) {
	f := newFixture(t, recall.Config{})
	f.add("A", "top", "zebra one", "zebra two")
	fork := func(from, id string, through event.Seq) {
		t.Helper()
		h, _, err := f.sess.Fork(bg, nil, session.ForkOptions{Source: session.ID(from), Through: through, Header: session.Header{ID: id, Cwd: f.dirs["A"]}})
		if err == nil {
			err = h.Close(bg)
		}
		if err != nil {
			t.Fatal(err)
		}
		ws := must[workspace.Workspace](t)(f.reg.ByPath(bg, f.dirs["A"]))
		if err := f.reg.Attach(bg, ws.ID, session.ID(id)); err != nil {
			t.Fatal(err)
		}
	}
	// Every fork listed is no cut, however many there are; ancestors past the
	// chain bound are one.
	f.add("A", "wide", "zebra")
	for i := range query.MaxLineage + 1 {
		fork("wide", fmt.Sprintf("w%02d", i), 0)
	}
	if out := ask[recall.TraceOut](f, recall.TraceName, `{"session_id":"wide"}`); len(out.Descendants) != query.MaxLineage+1 || out.Truncated {
		t.Errorf("trace of %d forks: %d descendants, truncated %v", query.MaxLineage+1, len(out.Descendants), out.Truncated)
	}
	from := "wide"
	for i := range query.MaxLineage {
		id := fmt.Sprintf("d%02d", i)
		fork(from, id, 0)
		from = id
	}
	if out := ask[recall.TraceOut](f, recall.TraceName, fmt.Sprintf(`{"session_id":%q}`, from)); len(out.Ancestors) != query.MaxLineage-1 || !out.Truncated {
		t.Errorf("trace of a chain past the bound: %d ancestors, truncated %v", len(out.Ancestors), out.Truncated)
	}

	fork("top", "mid", 1)
	fork("mid", "leaf", 0)
	out := ask[recall.TraceOut](f, recall.TraceName, `{"session_id":"leaf"}`)
	f.want("ancestors", out.Ancestors, "[{top false 1} {mid false 0}]")
	out = ask[recall.TraceOut](f, recall.TraceName, `{"session_id":"top"}`)
	f.want("descendants", out.Descendants, "[{mid top 1} {leaf mid 0}]")
	if err := f.reg.SetArchive(bg, "mid", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	text, _ := f.call(recall.TraceName, `{"session_id":"leaf"}`)
	if !strings.Contains(text, `"unavailable":true`) || strings.Contains(text, "mid") || strings.Contains(text, "top") {
		t.Errorf("trace over a hidden parent = %s, want a marker without an id", text)
	}
	f.want("descendants past a hidden one", ask[recall.TraceOut](f, recall.TraceName, `{"session_id":"top"}`).Descendants, "[]")

	h := f.open("A", session.Header{ID: "edited"})
	f.say(h, "e0", "first zebra")
	f.say(h, "e1", strings.Repeat("long zebra ", 100))
	m := must[vocab.Message](t)(vocab.RestoreMessage("e2", vocab.RoleUser, nil, vocab.TextBlock("both, summed up")))
	d, err := event.UserMessage.Draft(event.Replace(0, 1), event.UserMessagePayload{Message: m}, 0, 1)
	by := f.append(h, d, err)
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	was := ask[recall.EventTraceOut](f, recall.EventTraceName, `{"session_id":"edited","seq":0}`)
	if was.Surface != "shadowed" || was.ReplacedBy == nil || *was.ReplacedBy != uint64(by) || was.Type != "user/message" {
		t.Errorf("trace of a replaced event = %+v", was)
	}
	f.want("what cites it", was.CitedBy, fmt.Sprintf("[%d]", by))
	f.want("what the replacement cites", ask[recall.EventTraceOut](f, recall.EventTraceName, `{"session_id":"edited","seq":2}`).Cites, "[0 1]")
	f.want("shadowed matches", f.events(`{"query":"zebra","session_id":"edited","surfaces":["shadowed"]}`), "[0 1]")
	read := ask[recall.EventReadOut](f, recall.EventReadName, `{"session_id":"edited","seq":2,"before":1,"after":0}`)
	if len(read.Before) != 1 || read.Before[0].Seq != 1 || !strings.HasSuffix(read.Before[0].Text, "…") || len(read.After) != 0 || !strings.Contains(string(read.Data), "summed up") {
		t.Errorf("event read = %+v, data %s", read, read.Data)
	}
	if text, failed := f.call(recall.EventReadName, `{"session_id":"edited","seq":99}`); !failed {
		t.Errorf("an event past the end = %s", text)
	}
}

// The section goes only into a step that has the tools, and both leave with the
// component.
//
//dsh:test DH-T-XINSPECT-11
func TestRecallSection(t *testing.T) {
	f := newFixture(t, recall.Config{})
	assembled := func() (tools int, section bool) {
		t.Helper()
		v, err := f.svc.Resolve(bg, htools.Target{Agent: agent.Ref{Session: "me", Incarnation: 1}})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{recall.SearchName, recall.EventSearchName, recall.TraceName, recall.EventTraceName, recall.EventReadName} {
			if _, ok := v.Lookup(name); ok {
				tools++
			}
		}
		a, err := f.ps.Assemble(bg, prompt.Input{View: v})
		if err != nil {
			t.Fatal(err)
		}
		return tools, slices.ContainsFunc(a.Sections, func(s prompt.RenderedSection) bool { return s.Name == recall.SectionName && s.Text != "" })
	}
	if tools, section := assembled(); tools != 5 || !section {
		t.Errorf("mounted: %d tools, section %v", tools, section)
	}
	f.fork.Dispose()
	if tools, section := assembled(); tools != 0 || section {
		t.Errorf("unloaded: %d tools, section %v", tools, section)
	}
}

func TestRecallConfig(t *testing.T) {
	for _, cfg := range []recall.Config{{MaxSearchResults: -1}, {MaxSearchResults: 201}, {SearchTimeout: -1}} {
		if cfg.Validate() == nil {
			t.Errorf("%+v is accepted", cfg)
		}
	}
	f := newFixture(t, recall.Config{MaxSearchResults: 1})
	f.add("A", "a1", "zebra")
	f.add("A", "a2", "zebra")
	if out := ask[recall.SearchOut](f, recall.SearchName, `{"query":"zebra"}`); len(out.Sessions) != 1 || !out.Truncated {
		t.Errorf("a page of one = %+v", out)
	}
}
