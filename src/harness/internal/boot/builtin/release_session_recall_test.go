package builtin_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/recall"
)

// DH-T-XINSPECT-11 in keyless replay: a release dsh that stacks the shipped
// x.session-recall bundle, switched on, resumes a session of workspace A and
// replays a turn that calls session_search and session_event_read. The search
// finds the earlier session of A and not the one of B; the read returns an event
// of the former, and answers for the latter as for a session that does not
// exist. All three sessions were recorded by earlier runs in the same home.
//
//dsh:test DH-T-XINSPECT-11
func TestReleaseRecallInKeylessReplay(t *testing.T) {
	root := t.TempDir()
	bundle, err := os.ReadFile(filepath.Join("..", "profile", "bundles", "x.session-recall.yml"))
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"A": filepath.Join(root, "a"), "B": filepath.Join(root, "b")}
	for _, dir := range dirs {
		writeFile(t, filepath.Join(dir, "README.md"), "no instructions here\n")
	}
	run := func(name, workdir, script string, args ...string) (out, requests string) {
		t.Helper()
		dir := filepath.Join(root, name)
		requests = filepath.Join(dir, "requests")
		writeFile(t, filepath.Join(requests, ".keep"), "")
		sc := replayScenario(t, dir)
		if script != "" {
			writeFile(t, filepath.Join(sc, "session.jsonl"), script)
		}
		layer := replayLayer(t, dir, sc, requests)
		text, err := os.ReadFile(layer)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, layer, string(text)+string(bundle)+"- id: x.session-recall\n  disabled: false\n")
		code, out := headlessRun(t, workdir, layer, releaseHome(root), args...)
		if code != 0 {
			t.Fatalf("%s: exit %d:\n%s", name, code, out)
		}
		return out, requests
	}
	record := func(name, workdir, prompt string) string {
		t.Helper()
		out, _ := run(name, workdir, "", prompt)
		return resultSession(t, out)
	}
	earlier := record("earlier", dirs["A"], "the zebra rollout starts on port 7431")
	outside := record("outside", dirs["B"], "the zebra rollout code is OCELOT-58")
	me := record("me", dirs["A"], "hello")

	// A headless run attaches its session to no workspace; the web host does.
	h := home.New(filepath.Join(root, "dsh_home"))
	st, err := sqlite.Open(t.Context(), h.DB())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := workspace.Open(t.Context(), st)
	for name, ids := range map[string][]string{"A": {earlier, me}, "B": {outside}} {
		var ws workspace.Workspace
		if err == nil {
			ws, err = reg.Add(t.Context(), dirs[name])
		}
		for _, id := range ids {
			if err == nil {
				err = reg.Attach(t.Context(), ws.ID, session.ID(id))
			}
		}
	}
	if cerr := st.Close(t.Context()); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}

	const missing = "ses_missing"
	calls := []struct{ name, args string }{
		{recall.SearchName, `{"query":"zebra rollout"}`},
		{recall.EventReadName, fmt.Sprintf(`{"session_id":%q,"seq":0}`, earlier)},
		{recall.EventReadName, fmt.Sprintf(`{"session_id":%q,"seq":0}`, outside)},
		{recall.EventReadName, fmt.Sprintf(`{"session_id":%q,"seq":0}`, missing)},
	}
	script := `{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}` + "\n"
	reply := func(n int, block string) {
		t.Helper()
		data := fmt.Sprintf(`{"message":{"blocks":[%s],"id":"<msg:%d>","role":"assistant"},"request_digest":"<digest:%d>","served_by":"replay"}`, block, n+1, n+1)
		script += fmt.Sprintf(`{"seq":%d,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":%s}`+"\n", n, jsonQuote(t, data))
	}
	for i, c := range calls {
		reply(i, fmt.Sprintf(`{"kind":"tool_use","tool_use":{"id":"<call:%d>","name":%q,"args":%s}}`, i+1, c.name, c.args))
	}
	reply(len(calls), `{"kind":"text","text":{"text":"port 7431"}}`)
	_, requests := run("replay", dirs["A"], script, "--session", me, "what did we decide about the zebra rollout?")

	if r := readRequest(t, requests); !strings.Contains(r, `"session_search"`) || !strings.Contains(r, "Earlier sessions of this workspace are searchable") {
		t.Errorf("the request lacks the recall tools or their section:\n%s", r)
	}
	type result struct {
		IsError bool `json:"is_error"`
		Message struct {
			Blocks []json.RawMessage `json:"blocks"`
		} `json:"message"`
	}
	var results []result
	for _, line := range sessionLog(t, h, me) {
		var ev struct{ Type, Data string }
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("export line %q: %v", line, err)
		}
		if ev.Type == "tool/result" {
			var r result
			if err := json.Unmarshal([]byte(ev.Data), &r); err != nil {
				t.Fatal(err)
			}
			results = append(results, r)
		}
	}
	if len(results) != len(calls) {
		t.Fatalf("%d tool results in the replayed session, want %d", len(results), len(calls))
	}
	text := func(i int) string { return fmt.Sprintf("%s", results[i].Message.Blocks) }
	if got := text(0); results[0].IsError || !strings.Contains(got, earlier) || strings.Contains(got, outside) {
		t.Errorf("session_search = %s, want session %s and not %s", got, earlier, outside)
	}
	if results[1].IsError {
		t.Errorf("reading the session of A failed: %s", text(1))
	}
	// Only the ids of the call and of the session differ between the refusals.
	refusal := func(i int, id string) string {
		var b struct {
			ToolResult struct {
				Parts json.RawMessage `json:"parts"`
			} `json:"tool_result"`
		}
		if err := json.Unmarshal(results[i].Message.Blocks[0], &b); err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b.ToolResult.Parts), id, "<id>")
	}
	if got, want := refusal(2, outside), refusal(3, missing); !results[2].IsError || !results[3].IsError || got != want || !strings.Contains(got, "session/not-found: no session <id>") {
		t.Errorf("reading the session of B = %s, a missing one = %s; want the same missing-session error", text(2), text(3))
	}
}
