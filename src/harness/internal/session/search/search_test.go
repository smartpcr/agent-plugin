package search_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

func TestPrepareIsolatesCJKCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"rollback plan":  "rollback plan",
		"回滚计划":           " 回 滚 计 划",
		"run 回滚 now":     "run  回 滚  now",
		"テスト計画":          " テ ス ト 計 画",
		"한국어abc":         " 한 국 어 abc",
		"":               "",
		"mixed中x":        "mixed 中 x",
		"plain, no cjk!": "plain, no cjk!",
	} {
		if got := search.Prepare(in); got != want {
			t.Errorf("Prepare(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatchQuotesEveryOperator(t *testing.T) {
	for in, want := range map[string]string{
		"rollback plan":      `"rollback" "plan"`,
		"回滚":                 `" 回 滚"`,
		`a OR b NOT c*`:      `"a" "OR" "b" "NOT" "c*"`,
		`say "hi" NEAR(x y)`: `"say" """hi""" "NEAR(x" "y)"`,
		"col:val ^start (p)": `"col:val" "^start" "(p)"`,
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
	c := search.Cursor{Mode: search.Ranked, Rank: -1.2345678901234567e-6, DocID: 42}
	got, ok, err := search.ParseCursor(c.Encode(), search.Ranked)
	if err != nil || !ok || got != c {
		t.Fatalf("ParseCursor(Encode) = %+v, %v, %v; want %+v", got, ok, err, c)
	}
	if _, ok, err := search.ParseCursor("", search.Literal); ok || err != nil {
		t.Fatalf("empty cursor = %v, %v", ok, err)
	}
	for _, bad := range []string{c.Encode() + "x", "1:2", "x:y:z"} {
		if _, _, err := search.ParseCursor(bad, search.Ranked); !errors.Is(err, &store.Error{Code: search.CodeBadCursor}) {
			t.Errorf("ParseCursor(%q) = %v, want %s", bad, err, search.CodeBadCursor)
		}
	}
	if _, _, err := search.ParseCursor(c.Encode(), search.Literal); !errors.Is(err, &store.Error{Code: search.CodeBadCursor}) {
		t.Fatalf("a ranked cursor on a literal query = %v", err)
	}
}

func TestPageLimitIsBounded(t *testing.T) {
	for in, want := range map[int]int{0: search.DefaultLimit, -3: search.DefaultLimit, 7: 7, 10_000: search.MaxLimit} {
		if got := (search.Query{Limit: in}).PageLimit(); got != want {
			t.Errorf("PageLimit(%d) = %d, want %d", in, got, want)
		}
	}
}
