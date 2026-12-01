package sqlite_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// The full-text index of DH-D-VIEW-6 (C92, TC-03; DH-T-VIEW-16).

const searchChildEnv = "DSH_SQLITE_SEARCH_CHILD"

// searchQueries are what process B asks in the two-process scenario.
var searchQueries = []string{"回滚计划", "回滚", "rollback plan", "llback"}

// TestSearchChild is process B: it opens the home named by
// DSH_SQLITE_SEARCH_CHILD as its own instance, reports how event_fts was
// declared, and prints one line per hit of each query in each mode.
func TestSearchChild(t *testing.T) {
	path := os.Getenv(searchChildEnv)
	if path == "" {
		t.Skip("the child of the search scenario")
	}
	s, err := sqlite.Open(bg, path, sqlite.WithKind("searcher"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(bg)
	var decl string
	if err := fresh(t, path).QueryRow(`SELECT sql FROM sqlite_schema WHERE name = 'event_fts'`).Scan(&decl); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("decl %s\n", decl)
	for _, q := range searchQueries {
		for _, m := range []search.Mode{search.Ranked, search.Literal} {
			p, err := s.Search(bg, search.Query{Text: q, Mode: m})
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range p.Hits {
				fmt.Printf("hit %s %s %s %d\n", m, strings.ReplaceAll(q, " ", "_"), h.Session, h.Seq)
			}
		}
	}
}

// message is a user or assistant message record at seq.
func message(t testing.TB, seq store.Seq, role vocab.Role, blocks ...vocab.Block) store.Record {
	t.Helper()
	m, err := vocab.NewMessage(role, blocks...)
	if err != nil {
		t.Fatal(err)
	}
	var d event.Draft
	if role == vocab.RoleUser {
		d, err = event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	} else {
		d, err = event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
	}
	if err != nil {
		t.Fatal(err)
	}
	ms++
	r, err := d.Stamp(seq, ms)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// seedSearch creates session id holding one message per text, alternating
// user and assistant, and returns its writer.
func seedSearch(t *testing.T, s *sqlite.Store, id string, texts ...string) store.Writer {
	t.Helper()
	w, err := s.Create(bg, store.Header{ID: id}, store.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var recs []store.Record
	for i, text := range texts {
		role := vocab.RoleUser
		if i%2 == 1 {
			role = vocab.RoleAssistant
		}
		recs = append(recs, message(t, store.Seq(i), role, vocab.TextBlock(text)))
	}
	if err := w.Append(bg, store.Batch{First: 0, Records: recs}); err != nil {
		t.Fatal(err)
	}
	return w
}

func hitKeys(p search.Page) []string {
	var out []string
	for _, h := range p.Hits {
		out = append(out, fmt.Sprintf("%s/%d", h.Session, h.Seq))
	}
	return out
}

func mustSearch(t *testing.T, s *sqlite.Store, q search.Query) search.Page {
	t.Helper()
	p, err := s.Search(bg, q)
	if err != nil {
		t.Fatalf("Search(%+v): %v", q, err)
	}
	return p
}

// Scenario "FTS5 search finds CJK and Latin text in a second process" (Stage
// 2.3): process A appends a Chinese sentence and "rollback plan" and keeps the
// home open; process B, a re-exec'd instance, finds both in ranked and literal
// mode, and event_fts is the stock fts5 module, no extension loaded.
//
//dsh:test DH-T-VIEW-16
func TestSearchFindsCJKAndLatinInASecondProcess(t *testing.T) {
	path := dbPath(t)
	a := open(t, path)
	w := seedSearch(t, a, "s1", "我们需要一个回滚计划来处理失败的部署", "Here is the rollback plan for the deploy.")
	defer w.Close(bg)
	think := message(t, 2, vocab.RoleAssistant, vocab.ReasoningBlock("secret rollback musing", "", false), vocab.TextBlock("ok"))
	if err := w.Append(bg, store.Batch{First: 2, Records: []store.Record{think}}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSearchChild$", "-test.count=1")
	cmd.Env = append(childEnviron(), searchChildEnv+"="+path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("process B: %v\n%s", err, out)
	}
	got := string(out)
	if !strings.Contains(got, "decl CREATE VIRTUAL TABLE event_fts USING fts5") {
		t.Fatalf("event_fts is not a stock fts5 table:\n%s", got)
	}
	for _, want := range []string{
		"hit ranked 回滚计划 s1 0", "hit literal 回滚计划 s1 0",
		"hit ranked 回滚 s1 0", "hit literal 回滚 s1 0",
		"hit ranked rollback_plan s1 1", "hit literal rollback_plan s1 1",
		"hit literal llback s1 1",
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("process B did not report %q:\n%s", want, got)
		}
	}
	// Reasoning is never indexed; ranked mode matches whole tokens only.
	for _, never := range []string{"s1 2\n", "hit ranked llback"} {
		if strings.Contains(got, never) {
			t.Errorf("process B reported %q:\n%s", never, got)
		}
	}
}

// DH-T-VIEW-16: Japanese and Korean one- and two-character queries hit;
// operators are literal text; literal mode finds a substring inside a token;
// keyset pages return every hit once in a stable order; the Sessions filter
// scopes the result; a cursor of the other mode is refused.
//
//dsh:test DH-T-VIEW-16
func TestSearchModesPagesAndScope(t *testing.T) {
	s := open(t, dbPath(t))
	for i := range 5 {
		w := seedSearch(t, s, fmt.Sprintf("s%d", i),
			fmt.Sprintf("deploy number %d failed", i), "テスト計画を作成しました", "한국어 문서를 검색합니다", "use a OR b NOT c")
		w.Close(bg)
	}
	for _, tc := range []struct {
		q    string
		mode search.Mode
		n    int
	}{
		{"計", search.Ranked, 5}, {"計画", search.Ranked, 5}, {"검색", search.Ranked, 5}, {"문", search.Literal, 5},
		{"OR", search.Ranked, 5}, {"NOT c", search.Ranked, 5}, {"a OR z", search.Ranked, 0},
		{"ploy numb", search.Literal, 5}, {"DEPLOY", search.Ranked, 5}, {"*", search.Ranked, 0}, {"  ", search.Literal, 0},
	} {
		p := mustSearch(t, s, search.Query{Text: tc.q, Mode: tc.mode, Limit: 50})
		if len(p.Hits) != tc.n || p.Next != "" {
			t.Errorf("%s %q: %v (next %q), want %d hits", tc.mode, tc.q, hitKeys(p), p.Next, tc.n)
		}
	}

	for _, mode := range []search.Mode{search.Ranked, search.Literal} {
		all := hitKeys(mustSearch(t, s, search.Query{Text: "deploy", Mode: mode, Limit: 50}))
		var paged []string
		q := search.Query{Text: "deploy", Mode: mode, Limit: 2}
		for pages := 0; ; pages++ {
			if pages > 5 {
				t.Fatalf("%s paging does not end", mode)
			}
			p := mustSearch(t, s, q)
			paged = append(paged, hitKeys(p)...)
			if p.Next == "" {
				break
			}
			q.Cursor = p.Next
		}
		if len(all) != 5 || !slices.Equal(all, paged) {
			t.Fatalf("%s: one page %v, paged %v", mode, all, paged)
		}
		if again := hitKeys(mustSearch(t, s, search.Query{Text: "deploy", Mode: mode, Limit: 50})); !slices.Equal(all, again) {
			t.Fatalf("%s order is not stable: %v then %v", mode, all, again)
		}
	}

	p := mustSearch(t, s, search.Query{Text: "deploy", Sessions: []string{"s3", "s1", "nope"}})
	if got := hitKeys(p); len(got) != 2 || !slices.Contains(got, "s1/0") || !slices.Contains(got, "s3/0") {
		t.Fatalf("scoped search = %v, want s1/0 and s3/0", got)
	}
	first := mustSearch(t, s, search.Query{Text: "deploy", Limit: 1})
	if _, err := s.Search(bg, search.Query{Text: "deploy", Mode: search.Literal, Cursor: first.Next}); err == nil {
		t.Fatal("a ranked cursor was accepted by a literal query")
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := s.Search(ctx, search.Query{Text: "deploy"}); err == nil {
		t.Fatal("a cancelled search returned without error")
	}
}

// docRows is every (session, seq, role, text) the index holds, in order.
func docRows(t *testing.T, path string) []string {
	t.Helper()
	rs, err := fresh(t, path).Query(`SELECT s.id, d.seq, d.role, d.text, f.text_prepared FROM search_docs d
		JOIN sessions s ON s.uid = d.session JOIN event_fts f ON f.rowid = d.doc_id ORDER BY s.id, d.seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var id, role, text, prepared string
		var seq int64
		if err := rs.Scan(&id, &seq, &role, &text, &prepared); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s/%d %s %q %q", id, seq, role, text, prepared))
	}
	return out
}

// DH-T-VIEW-16, DH-T-VIEW-8: a fork indexes the prefix it inherits; deleting
// the parent removes its documents and leaves the fork's; Rebuild rewrites the
// index equal to the incremental one; an upgrade to the search layout indexes
// the events logged before it.
//
//dsh:test DH-T-VIEW-16
func TestSearchIndexFollowsForkDeleteRebuildAndUpgrade(t *testing.T) {
	path := dbPath(t)
	s := open(t, path)
	w := seedSearch(t, s, "parent", "alpha rollback", "beta answer", "gamma later")
	w.Close(bg)
	fw, err := s.Create(bg, store.Header{ID: "fork"}, store.CreateOptions{ForkOf: &store.ForkOf{ID: "parent", Through: 1}})
	if err != nil {
		t.Fatal(err)
	}
	fw.Close(bg)
	if got := hitKeys(mustSearch(t, s, search.Query{Text: "rollback"})); !slices.Equal(got, []string{"fork/0", "parent/0"}) {
		t.Fatalf("after the fork: %v", got)
	}
	if got := hitKeys(mustSearch(t, s, search.Query{Text: "gamma"})); !slices.Equal(got, []string{"parent/2"}) {
		t.Fatalf("the fork indexed past its boundary: %v", got)
	}
	incremental := docRows(t, path)
	rep, err := s.Rebuild(bg, sqlite.RebuildOptions{Refold: func(context.Context, store.Reader) ([]store.Checkpoint, error) { return nil, nil }})
	if err != nil || rep.Sessions != 2 {
		t.Fatalf("Rebuild = %+v, %v", rep, err)
	}
	if rebuilt := docRows(t, path); !slices.Equal(incremental, rebuilt) {
		t.Fatalf("rebuilt index differs:\nincremental %v\nrebuilt     %v", incremental, rebuilt)
	}
	if err := s.Delete(bg, "parent", store.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := hitKeys(mustSearch(t, s, search.Query{Text: "rollback", Mode: search.Literal})); !slices.Equal(got, []string{"fork/0"}) {
		t.Fatalf("after deleting the parent: %v", got)
	}
	if n := countWhere(t, fresh(t, path), `SELECT count(*) FROM event_fts`); n != 2 {
		t.Fatalf("event_fts holds %d rows after the delete, want the fork's 2", n)
	}

	old := dbPath(t)
	atLayout(t, old, sqlite.LayoutVersion-1)
	up := open(t, old)
	if got := hitKeys(mustSearch(t, up, search.Query{Text: "grep", Sessions: []string{"s"}})); len(got) != 3 {
		t.Fatalf("after the upgrade: %v, want the three tool calls of s", got)
	}
}

// DH-T-VIEW-16: a ranked query is one phrase, so its words match only adjacent
// and in order; and a cursor is a key of one document, so appends between two
// pages (a long unrelated document, a stronger match in another session) never
// empty or shift the next page.
//
//dsh:test DH-T-VIEW-16
func TestSearchPhraseAndCursorAcrossAppends(t *testing.T) {
	s := open(t, dbPath(t))
	for id, texts := range map[string][]string{
		"x":   {"rollback plan", "rollback plan"},
		"y":   {"rollback plan"},
		"neg": {"plan before rollback", "rollback something else plan"},
	} {
		seedSearch(t, s, id, texts...).Close(bg)
	}
	if got := hitKeys(mustSearch(t, s, search.Query{Text: "rollback plan", Sessions: []string{"neg"}})); len(got) != 0 {
		t.Fatalf("the phrase matched words apart or out of order: %v", got)
	}
	if got := hitKeys(mustSearch(t, s, search.Query{Text: "rollback", Sessions: []string{"neg"}})); len(got) != 2 {
		t.Fatalf("one word = %v, want both neg events", got)
	}

	one := search.Query{Text: "rollback plan", Sessions: []string{"x"}, Limit: 1}
	all := search.Query{Text: "rollback plan", Limit: 1}
	p1, a1 := mustSearch(t, s, one), mustSearch(t, s, all)
	if got := hitKeys(p1); !slices.Equal(got, []string{"x/1"}) || p1.Next == "" {
		t.Fatalf("first page of x = %v, next %q", got, p1.Next)
	}
	if got := hitKeys(a1); len(got) != 1 || a1.Next == "" {
		t.Fatalf("first grouped page = %v, next %q", got, a1.Next)
	}
	seedSearch(t, s, "noise", strings.Repeat("unrelated filler token ", 40)+"rollback plan").Close(bg)
	seedSearch(t, s, "strong", "rollback plan rollback plan").Close(bg)

	one.Cursor = p1.Next
	if got := hitKeys(mustSearch(t, s, one)); !slices.Equal(got, []string{"x/0"}) {
		t.Fatalf("second page of x after appends elsewhere = %v, want [x/0]", got)
	}
	var rest []string
	for all.Cursor = a1.Next; all.Cursor != ""; {
		p := mustSearch(t, s, all)
		rest = append(rest, hitKeys(p)...)
		all.Cursor = p.Next
	}
	// The other of x and y follows; the stronger "strong" sorts before the
	// cursor and is left to a new search; the long "noise" sorts last.
	firstSession, _, _ := strings.Cut(hitKeys(a1)[0], "/")
	other := map[string]string{"x": "y/0", "y": "x/1"}[firstSession]
	if !slices.Equal(rest, []string{other, "noise/0"}) {
		t.Fatalf("grouped pages after the first %v: %v, want [%s noise/0]", hitKeys(a1), rest, other)
	}
}

// A CJK run inside a query keeps its last character, so a phrase that mixes
// scripts matches the text it was cut from; a trailing one-character run is a
// prefix of the next piece.
//
//dsh:test DH-T-VIEW-16
func TestSearchMixedScriptPhrase(t *testing.T) {
	s := open(t, dbPath(t))
	seedSearch(t, s, "m", "回滚计划 now", "plan 計画 today", "now 回滚计划").Close(bg)
	for q, want := range map[string]string{
		"回滚计划 now": "[m/0]",
		"now 回滚计划": "[m/2]",
		"plan 計":   "[m/1]",
		"计划 now":   "[m/0]",
		"回滚 now":   "[]",
	} {
		for _, mode := range []search.Mode{search.Ranked, search.Literal} {
			if got := fmt.Sprint(hitKeys(mustSearch(t, s, search.Query{Text: q, Mode: mode, Sessions: []string{"m"}}))); got != want {
				t.Errorf("%s %q = %s, want %s", mode, q, got, want)
			}
		}
	}
}
