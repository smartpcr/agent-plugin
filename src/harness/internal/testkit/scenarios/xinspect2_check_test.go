//go:build scenario

package scenarios

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// An input that is not set, and a service whose preflight fails, end
// DH-E-XINSPECT-2 with the row D-M5-5 gives it. The scenario runs in a child,
// being meant to fail before it reaches a model; its dsh is no program.
func TestXinspect2RowsOfItsPreflight(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	bin, ca, noCA := filepath.Join(dir, "dsh.txt"), filepath.Join(dir, "ca.pem"), filepath.Join(dir, "empty.pem")
	for path, data := range map[string][]byte{bin: []byte("no program"), noCA: nil,
		ca: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const (
		model   = "DSH_SCENARIO_CLAUDE_CODE_MODEL"
		layer   = "DSH_SCENARIO_PREFLIGHT_LAYER"
		command = "DSH_SCENARIO_XMISC1_PROXY"
		address = "DSH_SCENARIO_XMISC1_PROXY_URL"
		pemFile = "DSH_SCENARIO_XMISC1_PROXY_CA"
	)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, input, value, want string }{
		{"no model", model, "", "dropped (environment unavailable: model-route-claude-code)"},
		{"no route layer", layer, "", "dropped (environment unavailable: model-route-claude-code)"},
		{"no proxy", command, "", "dropped (environment unavailable: tls-proxy)"},
		{"no proxy address", address, "", "dropped (environment unavailable: tls-proxy)"},
		{"no proxy authority", pemFile, "", "dropped (environment unavailable: tls-proxy)"},
		{"an authority with no certificate", pemFile, noCA, "fail (preflight: tls-proxy)"},
		{"an address that names no host", address, "http://", "fail (preflight: tls-proxy)"},
		{"a route that completes nothing", model, "m", "fail (preflight: model-route-claude-code)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "report.jsonl")
			env := []string{scenario.BinEnv + "=" + bin, scenario.ReportEnv + "=" + report, scenario.RequireEnv + "="}
			for name, value := range map[string]string{model: "m", layer: "[]", command: "exit 0", address: srv.URL, pemFile: ca} {
				if name == c.input {
					value = c.value
				}
				env = append(env, name+"="+value)
			}
			h, err := launcher.Run(t, 2*time.Minute, launcher.Program{
				Argv: []string{self, "-test.run", "^TestTaskTreeSurvivesAKillAndReportsAreLogged$", "-test.v"}, Env: env})
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(report)
			if err != nil {
				t.Fatalf("%v\n%s", err, h.Stdout.String())
			}
			defer f.Close()
			rows, err := scenario.ReadReport(f)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].Result != scenario.Failed || !strings.HasPrefix(rows[0].Reason, c.want+";") {
				t.Errorf("rows %+v, want one with the reason %q\n%s", rows, c.want, h.Stdout.String())
			}
		})
	}
}

// The proxy's record must hold each answered request once and not before it was
// logged: an earlier dispatch within the same second is one, a dispatch in the
// millisecond of the event is not.
func TestXinspect2WitnessedOrdersByTheMillisecond(t *testing.T) {
	logged := time.Date(2026, 1, 2, 3, 4, 5, 600_000_000, time.UTC)
	event := func(seq int64, kind string, data any) protocol.Event {
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return protocol.Event{Seq: seq, Type: kind, Time: logged.Format(time.RFC3339Nano), Data: b}
	}
	evs := []protocol.Event{
		event(7, "timeline/report-request", xinspect2Request{System: "Write a report.", Prompt: "Period: today"}),
		event(8, "timeline/report-attempt", xinspect2Attempt{RequestSeq: 7, Outcome: "ok"}),
	}
	sent := func(after time.Duration, prompt string) proxyRequest {
		return proxyRequest{At: logged.Add(after), Body: `{"system":"Write a report.","messages":[{"role":"user","content":"` + prompt + `"}]}`}
	}
	for _, c := range []struct {
		name, want string
		qs         []proxyRequest
	}{
		{"after the event", "", []proxyRequest{sent(20*time.Millisecond, "Period: today")}},
		{"in its millisecond", "", []proxyRequest{sent(400*time.Microsecond, "Period: today")}},
		{"earlier in its second", "before it was logged", []proxyRequest{sent(-time.Millisecond, "Period: today")}},
		{"twice", "2 times", []proxyRequest{sent(time.Millisecond, "Period: today"), sent(time.Second, "Period: today")}},
		{"never", "0 times", nil},
		{"with another prompt", "a logged request's", []proxyRequest{sent(time.Millisecond, "Period: today"), sent(time.Second, "unlogged")}},
	} {
		_, wrong := xinspect2Witnessed(t, evs, c.qs)
		if got := strings.Join(wrong, "; "); (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A run whose last report sums up earlier ones is witnessed as a whole: each
// call is matched with the request of its own level, and one that matches none
// is wrong whichever level it is of.
func TestXinspect2WitnessedMatchesEveryLevel(t *testing.T) {
	logged := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base, rollup := "Write a report.\nBe brief.", "Write a report.\nBe brief.\nSum up the earlier reports."
	var evs []protocol.Event
	event := func(kind string, data any) {
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, protocol.Event{Seq: int64(len(evs)), Type: kind, Time: logged.Format(time.RFC3339Nano), Data: b})
	}
	call := func(system, prompt string) proxyRequest {
		b, err := json.Marshal(map[string]any{"system": system, "messages": []map[string]string{{"role": "user", "content": prompt}}})
		if err != nil {
			t.Fatal(err)
		}
		return proxyRequest{At: logged.Add(time.Millisecond), Body: string(b)}
	}
	for i, q := range []xinspect2Request{{System: base, Prompt: "Period: 1"}, {System: base, Prompt: "Period: 2"}, {Level: 1, System: rollup, Prompt: "Period: 1 to 2"}} {
		event("timeline/report-request", q)
		event("timeline/report-attempt", xinspect2Attempt{RequestSeq: int64(2 * i), Outcome: "ok"})
	}
	one, two, sum := call(base, "Period: 1"), call(base, "Period: 2"), call(rollup, "Period: 1 to 2")
	chat := call("You are an agent.", "Do this task.")
	for _, c := range []struct {
		name, want string
		seen       int
		qs         []proxyRequest
	}{
		{"every level", "", 3, []proxyRequest{chat, one, two, sum}},
		{"the rollup is missing", "request 4 (ok) 0 times", 2, []proxyRequest{one, two}},
		{"a base report is missing", "request 2 (ok) 0 times", 2, []proxyRequest{one, sum}},
		{"a base report is sent twice", "request 0 (ok) 2 times", 4, []proxyRequest{one, one, two, sum}},
		{"a base report is not logged", "not a logged request's", 4, []proxyRequest{one, two, sum, call(base, "Period: 9")}},
		{"a rollup is not logged", "not a logged request's", 4, []proxyRequest{one, two, sum, call(rollup, "Period: 9")}},
	} {
		seen, wrong := xinspect2Witnessed(t, evs, c.qs)
		if got := strings.Join(wrong, "; "); seen != c.seen || (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: saw %d, %q, want %d, %q", c.name, seen, got, c.seen, c.want)
		}
	}
}

// The notice must be in the conversation's first request after the edit: one
// that tells it later, and another caller's request that holds it, do not count.
func TestXinspect2ToldReadsTheNextRequestOfTheConversation(t *testing.T) {
	const notice = "The person asks you to pause task"
	request := func(tools, content string) proxyRequest {
		return proxyRequest{Body: `{"tools":[` + tools + `],"messages":[{"role":"user","content":[{"type":"text","text":"` + content + `"}]}]}`}
	}
	const tree = `{"name":"mcp__dsh__bash"},{"name":"mcp__dsh__timeline_tree"}`
	told, untold := request(tree, "Go on. "+notice+" s5."), request(tree, "Go on.")
	report, ping := request("", "Person: "+notice+" s5."), proxyRequest{Method: "GET"}
	for _, c := range []struct {
		name string
		qs   []proxyRequest
		want int
		ok   bool
	}{
		{"in the next request", []proxyRequest{told, told}, 1, true},
		{"after other traffic", []proxyRequest{ping, report, told}, 1, true},
		{"only in a later request", []proxyRequest{untold, told}, 0, true},
		{"only in a report before it", []proxyRequest{report, untold}, 0, true},
		{"twice", []proxyRequest{request(tree, notice+". "+notice)}, 2, true},
		{"no request of the conversation", []proxyRequest{ping, report}, 0, false},
	} {
		if n, err := xinspect2Told(c.qs, notice); n != c.want || (err == nil) != c.ok {
			t.Errorf("%s: %d, %v, want %d", c.name, n, err, c.want)
		}
	}
}

// The task that is steered is the one the model added when asked, not another
// pending one.
func TestXinspect2NewIsTheAddedTask(t *testing.T) {
	tree := func(tasks ...xinspect2Task) (v xinspect2Tree) {
		v.Tree.Tasks = tasks
		return v
	}
	old := xinspect2Task{ID: "s4", Title: "List the files", Status: "pending"}
	added := xinspect2Task{ID: "s5", Title: "write the word five", Status: "pending"}
	if got, err := xinspect2New(tree(old), tree(old, added)); err != nil || got != added {
		t.Errorf("the new task = %+v, %v, want %+v", got, err, added)
	}
	started := added
	started.Status = "active"
	for name, now := range map[string]xinspect2Tree{"none": tree(old), "started": tree(old, started), "two": tree(added, xinspect2Task{ID: "s6", Title: added.Title, Status: "pending"})} {
		if got, err := xinspect2New(tree(old), now); err == nil {
			t.Errorf("%s: the new task = %+v, want an error", name, got)
		}
	}
	if got := xinspect2Status(tree(old, started), "s5"); got != "active" {
		t.Errorf("status = %q", got)
	}
}
