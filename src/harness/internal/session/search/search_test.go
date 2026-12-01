package search_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

func TestPreparePiecesCJKRuns(t *testing.T) {
	for in, want := range map[string]string{
		"rollback plan": "rollback plan",
		"回滚计划":          " 回滚 滚计 计划 划 ",
		"run 回滚 now":    "run  回滚 滚  now",
		"テスト計画":         " テス スト ト計 計画 画 ",
		"한국어abc":        " 한국 국어 어 abc",
		"":              "",
		"mixed中x":       "mixed 中 x",
	} {
		if got := search.Prepare(in); got != want {
			t.Errorf("Prepare(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatchIsOneQuotedPhrase(t *testing.T) {
	for in, want := range map[string]string{
		"rollback plan":      `"rollback plan"`,
		"  回滚计划 ":            `" 回滚 滚计 计划 "`,
		"計":                  `" 計 "*`,
		"plan 計":             `"plan  計 "*`,
		"回滚计划 now":           `" 回滚 滚计 计划 划  now"`,
		"a 計 b":              `"a  計  b"`,
		`a OR b NOT c*`:      `"a OR b NOT c*"`,
		`say "hi" NEAR(x y)`: `"say ""hi"" NEAR(x y)"`,
	} {
		got, ok := search.Match(in)
		if !ok || got != want {
			t.Errorf("Match(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "   ", "*** ()", `"`} {
		if got, ok := search.Match(in); ok {
			t.Errorf("Match(%q) = %q, want no expression", in, got)
		}
	}
}

func TestExtractFollowsTheRule(t *testing.T) {
	for _, tc := range []struct {
		typ, payload, role, text string
	}{
		{"user/message", `{"message":{"id":"m","role":"user","blocks":[{"kind":"text","text":{"text":"hello"}}]}}`, "user", "hello"},
		{"assistant/message", `{"message":{"id":"m","role":"assistant","blocks":[
			{"kind":"reasoning","reasoning":{"text":"private thought"}},
			{"kind":"text","text":{"text":"answer"}},
			{"kind":"tool_use","tool_use":{"id":"c","name":"grep","args":{"q":"x"}}}]}}`, "assistant", "answer\ngrep\n{\"q\":\"x\"}"},
		{"tool/result", `{"call_id":"c","message":{"id":"m","role":"tool","blocks":[
			{"kind":"tool_result","tool_result":{"call_id":"c","parts":[{"text":{"text":"found it"}},{"image":{"media_type":"image/png","ref":"r"}}]}}]}}`, "tool", "found it"},
		{"tool/call", `{"call_id":"c","name":"shell","arguments":"{\"cmd\":\"ls\"}"}`, "tool-call", "shell\n{\"cmd\":\"ls\"}"},
		{"session/title", `{"title":"Deploy fix","source":"user","pinned":true}`, "title", "Deploy fix"},
		{"turn/end", `{"turn":1,"reason":{"kind":"failed","failure":{"code":"x","class":"permanent","message":"quota exceeded"}}}`, "failure", "quota exceeded"},
		{"assistant/attempt", `{"failure":{"code":"x","class":"transient","message":"timeout"}}`, "failure", "timeout"},
		{"assistant/attempt", `{"usage":{}}`, "", ""},
		{"turn/start", `{"turn":1}`, "", ""},
		{"user/message", `not json`, "", ""},
	} {
		role, text := search.Extract(tc.typ, tc.payload)
		if role != tc.role || text != tc.text {
			t.Errorf("Extract(%s) = %q, %q; want %q, %q", tc.typ, role, text, tc.role, tc.text)
		}
	}
}

func TestDocumentsBoundEachText(t *testing.T) {
	long := strings.Repeat("界", search.MaxDocBytes) // 3 bytes each
	recs := []store.Record{
		{Seq: 0, Type: "tool/call", Payload: `{"name":"n","arguments":"` + long + `"}`},
		{Seq: 1, Type: "turn/start", Payload: `{"turn":1}`},
	}
	docs := search.Documents(recs)
	if len(docs) != 1 || docs[0].Seq != 0 {
		t.Fatalf("Documents = %+v, want one for seq 0", docs)
	}
	if n := len(docs[0].Text); n > search.MaxDocBytes || n < search.MaxDocBytes-3 {
		t.Fatalf("document of %d bytes, want at most %d", n, search.MaxDocBytes)
	}
	if !strings.HasSuffix(docs[0].Text, "界") {
		t.Fatal("the cut split a rune")
	}
}

func TestSnippetCentresOnTheMatch(t *testing.T) {
	text := strings.Repeat("a ", 50) + "the Rollback Plan is here" + strings.Repeat(" z", 50)
	got := search.Snippet(text, "rollback plan", 5)
	if got != "…the Rollback Plan is h…" {
		t.Fatalf("Snippet = %q", got)
	}
	if got := search.Snippet("我们需要一个回滚计划来处理", "回滚", 2); got != "…一个回滚计划…" {
		t.Fatalf("CJK Snippet = %q", got)
	}
	if got := search.Snippet("short text", "absent", 3); got != "sho…" {
		t.Fatalf("no-match Snippet = %q", got)
	}
}

func TestCursorRoundTripsAndKeepsItsMode(t *testing.T) {
	c := search.Cursor{Mode: search.Ranked, Key: search.Key{Count: 3, Len: 120, Time: 1_750_000_000_123, Session: "odd:id", Seq: 42}}
	got, ok, err := search.ParseCursor(c.Encode(), search.Ranked)
	if err != nil || !ok || got != c {
		t.Fatalf("ParseCursor(Encode) = %+v, %v, %v; want %+v", got, ok, err, c)
	}
	if _, ok, err := search.ParseCursor("", search.Literal); ok || err != nil {
		t.Fatalf("empty cursor = %v, %v", ok, err)
	}
	for _, bad := range []string{"0:1:2:3:x:s", "1:2", "x:y:z:a:b:c"} {
		if _, _, err := search.ParseCursor(bad, search.Ranked); !errors.Is(err, &store.Error{Code: search.CodeBadCursor}) {
			t.Errorf("ParseCursor(%q) = %v, want %s", bad, err, search.CodeBadCursor)
		}
	}
	if _, _, err := search.ParseCursor(c.Encode(), search.Literal); !errors.Is(err, &store.Error{Code: search.CodeBadCursor}) {
		t.Fatalf("a ranked cursor on a literal query = %v", err)
	}
}

func keys(p search.Page) string {
	var out []string
	for _, h := range p.Hits {
		out = append(out, fmt.Sprintf("%s/%d", h.Session, h.Seq))
	}
	return strings.Join(out, " ")
}

// The order is more occurrences, then shorter, then newer, then session and
// seq; a search of one session lists its events, any other its sessions'
// strongest events; unseen sessions are dropped before grouping and paging.
func TestRankOrdersGroupsAndFilters(t *testing.T) {
	cands := []search.Candidate{
		{Session: "a", Seq: 0, Text: "plan", Time: 1},
		{Session: "a", Seq: 1, Text: "plan plan", Time: 2},
		{Session: "b", Seq: 0, Text: "a longer plan", Time: 3},
		{Session: "b", Seq: 1, Text: "the plan", Time: 3},
		{Session: "c", Seq: 0, Text: "the plan", Time: 9},
		{Session: "h", Seq: 0, Text: "plan plan plan", Time: 9},
	}
	q := search.Query{Text: "plan", Limit: 10}
	if got := keys(must(search.Rank(q, cands, false))); got != "h/0 a/1 c/0 b/1" {
		t.Fatalf("grouped = %s", got)
	}
	q.Sessions = []string{"b"}
	if got := keys(must(search.Rank(q, cands[2:4], false))); got != "b/1 b/0" {
		t.Fatalf("one session = %s", got)
	}
	q = search.Query{Text: "plan", Limit: 10, Visible: func(id string) (bool, error) { return id != "h", nil }}
	p := must(search.Rank(q, cands, true))
	if got := keys(p); got != "a/1 c/0 b/1" || !p.Truncated || p.Hits[0].Count != 2 {
		t.Fatalf("visible = %s, %+v", got, p)
	}
	boom := errors.New("boom")
	q.Visible = func(string) (bool, error) { return false, boom }
	if _, err := search.Rank(q, cands, false); !errors.Is(err, boom) {
		t.Fatalf("a failing Visible = %v", err)
	}
}

// The cursor is the last hit's key, so the next page is the same whatever
// documents appear or disappear around it in the meantime (session-views.md:
// "a keyset cursor stays valid when other sessions change").
func TestRankCursorSurvivesCorpusChanges(t *testing.T) {
	cands := []search.Candidate{
		{Session: "x", Seq: 0, Text: "rollback plan", Time: 1},
		{Session: "x", Seq: 1, Text: "rollback plan", Time: 1},
	}
	q := search.Query{Text: "rollback plan", Sessions: []string{"x"}, Limit: 1}
	first := must(search.Rank(q, cands, false))
	if keys(first) != "x/0" || first.Next == "" {
		t.Fatalf("first page = %s, next %q", keys(first), first.Next)
	}
	more := append([]search.Candidate{{Session: "y", Seq: 0, Text: strings.Repeat("unrelated words ", 50) + "rollback plan", Time: 5}}, cands...)
	q.Cursor = first.Next
	if got := keys(must(search.Rank(q, more, false))); got != "x/1" {
		t.Fatalf("after a change elsewhere the next page = %q, want x/1", got)
	}
	if _, err := search.Rank(search.Query{Cursor: "junk"}, cands, false); !errors.Is(err, &store.Error{Code: search.CodeBadCursor}) {
		t.Fatalf("bad cursor = %v", err)
	}
}

// A phrase counts only adjacent words in order; a one-character CJK query
// counts the pieces it starts; literal counts substrings.
func TestRankCountsOccurrences(t *testing.T) {
	for _, tc := range []struct {
		q    search.Query
		text string
		n    int
	}{
		{search.Query{Text: "rollback plan"}, "Rollback plan, then rollback PLAN again", 2},
		{search.Query{Text: "rollback plan"}, "plan before rollback", 1},
		{search.Query{Text: "回滚"}, "回滚计划和回滚", 2},
		{search.Query{Text: "滚"}, "回滚计划和回滚", 2},
		{search.Query{Text: "回滚计划 now"}, "回滚计划 now, 回滚计划 later", 1},
		{search.Query{Text: "plan 計"}, "plan 計画 and plan 計", 2},
		{search.Query{Text: "ab", Mode: search.Literal}, "abcAB ab", 3},
	} {
		p := must(search.Rank(tc.q, []search.Candidate{{Session: "s", Text: tc.text}}, false))
		if p.Hits[0].Count != tc.n {
			t.Errorf("%q in %q: count %d, want %d", tc.q.Text, tc.text, p.Hits[0].Count, tc.n)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestPageLimitIsBounded(t *testing.T) {
	for in, want := range map[int]int{0: search.DefaultLimit, -3: search.DefaultLimit, 7: 7, 10_000: search.MaxLimit} {
		if got := (search.Query{Limit: in}).PageLimit(); got != want {
			t.Errorf("PageLimit(%d) = %d, want %d", in, got, want)
		}
	}
}
