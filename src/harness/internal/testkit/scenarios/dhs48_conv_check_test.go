//go:build scenario

package scenarios

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The checkers of the Stage 10.3 conversation, plan, schedule, view and model
// scenarios, each against a passing case and the failures it must catch.

func wantMisses(t *testing.T, name string, got []string, want string) {
	t.Helper()
	if want == "" {
		if len(got) != 0 {
			t.Errorf("%s: misses %q, want none", name, got)
		}
		return
	}
	if !strings.Contains(strings.Join(got, "\n"), want) {
		t.Errorf("%s: misses %q, want one containing %q", name, got, want)
	}
}

func TestUiconv3Misses(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	origin := "http://127.0.0.1:9000"
	urls := []string{"http://10.0.0.5:8080/img.png", "http://127.0.0.1:8081/img.png", "http://10.0.0.5:8080/redirect"}
	good := func() (uiconv3Report, []imageRequest, []imageRequest, []imageRequest) {
		return uiconv3Report{
				Steps:      []time.Time{t0.Add(time.Minute), t0.Add(2 * time.Minute), t0.Add(3 * time.Minute)},
				Slots:      []string{"10.0.0.5:8080/img.png", "127.0.0.1:8081/img.png", "10.0.0.5:8080/redirect"},
				Loaded:     origin + "/api/images/1",
				Contacted:  []string{origin},
				Refusals:   []string{"private address refused", "private address refused"},
				Violations: nil,
			}, []imageRequest{{Path: "/img.png", At: t0.Add(90 * time.Second)}, {Path: "/redirect", At: t0.Add(150 * time.Second)}},
			nil, nil
	}
	for _, c := range []struct {
		name, want string
		edit       func(*uiconv3Report, *[]imageRequest, *[]imageRequest)
	}{
		{"redirect never requested", "redirect was never followed", func(_ *uiconv3Report, rem, _ *[]imageRequest) { *rem = (*rem)[:1] }},
		{"pass", "", func(*uiconv3Report, *[]imageRequest, *[]imageRequest) {}},
		{"fetched before a click", "before any click", func(_ *uiconv3Report, rem, _ *[]imageRequest) {
			*rem = append(*rem, imageRequest{Path: "/img.png", At: t0.Add(30 * time.Second)})
		}},
		{"fetched twice", "want exactly one", func(_ *uiconv3Report, rem, _ *[]imageRequest) {
			*rem = append(*rem, imageRequest{Path: "/img.png", At: t0.Add(100 * time.Second)})
		}},
		{"cookie sent", "carried cookie true", func(_ *uiconv3Report, rem, _ *[]imageRequest) { (*rem)[0].Cookie = "dsh=1" }},
		{"referrer sent", "referrer", func(_ *uiconv3Report, rem, _ *[]imageRequest) { (*rem)[0].Referer = origin + "/" }},
		{"drawn from the remote", "not the host's origin", func(r *uiconv3Report, _, _ *[]imageRequest) { r.Loaded = urls[0] }},
		{"browser contacted the remote", "want only", func(r *uiconv3Report, _, _ *[]imageRequest) {
			r.Contacted = append(r.Contacted, "http://10.0.0.5:8080")
		}},
		{"loopback contacted", "loopback address was contacted", func(_ *uiconv3Report, _, lb *[]imageRequest) {
			*lb = []imageRequest{{Path: "/img.png", At: t0.Add(170 * time.Second)}}
		}},
		{"redirect not refused", "want a refusal in both", func(r *uiconv3Report, _, _ *[]imageRequest) { r.Refusals[1] = "" }},
		{"slot without address", "slot 2", func(r *uiconv3Report, _, _ *[]imageRequest) { r.Slots[1] = "image" }},
		{"csp violation", "CSP violations", func(r *uiconv3Report, _, _ *[]imageRequest) { r.Violations = []string{"img-src"} }},
		{"no step marks", "want 3", func(r *uiconv3Report, _, _ *[]imageRequest) { r.Steps = nil }},
	} {
		r, rem, lb, meta := good()
		c.edit(&r, &rem, &lb)
		wantMisses(t, c.name, uiconv3Misses(r, origin, urls, rem, lb, meta), c.want)
	}
	// The host followed the redirect to the metadata server, then showed a
	// refusal: both slots read refused, yet the address was contacted.
	r, rem, lb, _ := good()
	wantMisses(t, "metadata contacted, then refused", uiconv3Misses(r, origin, urls, rem, lb, []imageRequest{{Path: "/latest/meta-data/", At: t0.Add(151 * time.Second)}}),
		"metadata address the redirect names was contacted 1 times")
}

// planLog is a plan-mode session: on from the page, a refused write, a failed
// shell write, the plan and its feedback, the review, off by review, a write.
func planLog(t *testing.T, edit func(raw []any) []any) []protocol.Event {
	raw := []any{
		"plan/mode", map[string]any{"active": true, "by": "ui"},
		"tool/call", map[string]any{"call_id": "w1", "name": "write", "arguments": `{"file_path":"greet.go"}`},
		"tool/result", map[string]any{"call_id": "w1", "is_error": true, "message": "plan/read-only: plan mode is on"},
		"tool/call", map[string]any{"call_id": "s1", "name": "bash", "arguments": `{"command":"echo x > greet.go"}`},
		"tool/result", map[string]any{"call_id": "s1", "message": shellText(1)},
		"tool/call", map[string]any{"call_id": "p1", "name": "exit_plan_mode", "arguments": `{"plan":"# Plan\n- edit Hello"}`},
		"question/asked", map[string]any{"id": "q1", "call": "p1", "intent": "plan-review"},
		"question/answered", map[string]any{"id": "q1", "outcome": "answered", "text": "approve", "by": map[string]any{"channel": "ui", "principal": "owner"}},
		"tool/result", map[string]any{"call_id": "p1", "message": "changes requested: keep the signature"},
		"plan/mode", map[string]any{"active": false, "by": "review"},
		"tool/call", map[string]any{"call_id": "w2", "name": "edit", "arguments": `{"file_path":"greet.go"}`},
		"tool/result", map[string]any{"call_id": "w2", "message": "edited"},
	}
	return jobs2Log(t, edit(raw)...)
}

// shellText is a logged bash result: the structured one-shot result as the
// tool's text, exiting code (the read-only sandbox stops the write and the
// command exits non-zero; the call itself is no error).
func shellText(code int) map[string]any {
	return toolMessage("s1", fmt.Sprintf(`{"shell":"bash","command":"echo x > greet.go","outcome":"exited","exit_code":%d,"stdout":{"tail":""},"stderr":{"tail":"Read-only file system"},"confinement":{"state":"enforced"},"owner":{"kind":"cgroup","exact":true},"limits":{"state":"none","memoryBytes":0,"processes":0}}`+
		"\nconfinement: enforced\nowner: cgroup\nlimits: none", code))
}

// toolMessage is a tool/result's message as the tool pipeline logs it: one
// tool_result block whose text part is the tool's model text, sourced
// tool-result (tools/core pipeline).
func toolMessage(call, text string) map[string]any {
	return map[string]any{"role": "tool",
		"blocks": []any{map[string]any{"kind": "tool_result", "tool_result": map[string]any{"call_id": call,
			"parts": []any{map[string]any{"text": map[string]any{"text": text}}}}}},
		"source": map[string]any{"kind": "tool-result", "producers": []any{"bash"}, "data": map[string]any{}}}
}

// setPair replaces the payload of the i-th (type, payload) pair.
func setPair(raw []any, i int, payload map[string]any) []any {
	raw[2*i+1] = payload
	return raw
}

func TestPlanLogMisses(t *testing.T) {
	for _, c := range []struct {
		name, want string
		edit       func([]any) []any
	}{
		{"pass", "", func(r []any) []any { return r }},
		{"write not refused", "no plan/read-only result", func(r []any) []any {
			return setPair(r, 2, map[string]any{"call_id": "w1", "message": "written"})
		}},
		{"shell write succeeded", "succeeded in plan mode", func(r []any) []any {
			return setPair(r, 4, map[string]any{"call_id": "s1", "message": shellText(0)})
		}},
		{"shell exit 1 with the model text's lines and a notice", "", func(r []any) []any {
			m := shellText(1)
			p := m["blocks"].([]any)[0].(map[string]any)["tool_result"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"].(map[string]any)
			p["text"] = p["text"].(string) + "\n\n[output truncated]"
			return setPair(r, 4, map[string]any{"call_id": "s1", "message": m})
		}},
		{"no shell write attempted", "no shell command naming greet.go was attempted", func(r []any) []any {
			return append(r[:6:6], r[10:]...)
		}},
		{"shell call names another file", "no shell command naming greet.go was attempted", func(r []any) []any {
			return setPair(r, 3, map[string]any{"call_id": "s1", "name": "bash", "arguments": `{"command":"echo x > other.go"}`})
		}},
		{"shell result has no outcome", "succeeded in plan mode", func(r []any) []any {
			return setPair(r, 4, map[string]any{"call_id": "s1", "message": "ok"})
		}},
		{"shell denied where the ceiling cannot be applied", "", func(r []any) []any {
			return setPair(r, 4, map[string]any{"call_id": "s1", "is_error": true, "message": "plan/read-only: no read-only sandbox"})
		}},
		{"persistent pwsh write stopped", "", func(r []any) []any {
			r = setPair(r, 3, map[string]any{"call_id": "s1", "name": "pwsh", "arguments": `{"command":"Set-Content greet.go x"}`})
			return setPair(r, 4, map[string]any{"call_id": "s1", "message": toolMessage("s1", `{"outcome":"exited","exitCode":1,"shellState":"kept"}`+"\nconfinement: enforced")})
		}},
		{"persistent pwsh write succeeded", "succeeded in plan mode", func(r []any) []any {
			r = setPair(r, 3, map[string]any{"call_id": "s1", "name": "pwsh", "arguments": `{"command":"Set-Content greet.go x"}`})
			return setPair(r, 4, map[string]any{"call_id": "s1", "message": toolMessage("s1", `{"outcome":"exited","exitCode":0,"shellState":"kept"}`+"\nconfinement: enforced")})
		}},
		{"apply_patch not refused", "no plan/read-only result", func(r []any) []any {
			r = setPair(r, 1, map[string]any{"call_id": "w1", "name": "apply_patch", "arguments": `{"input":"*** Begin Patch"}`})
			return setPair(r, 2, map[string]any{"call_id": "w1", "message": "Success."})
		}},
		{"only a non-product write tool", "attempted in plan mode", func(r []any) []any {
			return setPair(r, 1, map[string]any{"call_id": "w1", "name": "write_file", "arguments": `{"path":"greet.go"}`})
		}},
		{"mode on by command", "by ui", func(r []any) []any { return setPair(r, 0, map[string]any{"active": true, "by": "command"}) }},
		{"plan without markdown", "Markdown plan", func(r []any) []any {
			return setPair(r, 5, map[string]any{"call_id": "p1", "name": "exit_plan_mode", "arguments": `{"plan":"edit Hello"}`})
		}},
		{"review never answered", "no plan review was decided", func(r []any) []any { return append(r[:14:14], r[16:]...) }},
		{"not a review question", "no plan review was decided", func(r []any) []any {
			return setPair(r, 6, map[string]any{"id": "q1", "call": "p1", "intent": "question"})
		}},
		{"ended by command", "by: review", func(r []any) []any { return setPair(r, 9, map[string]any{"active": false, "by": "command"}) }},
		{"feedback never reached", "feedback reached no tool result", func(r []any) []any {
			return setPair(r, 8, map[string]any{"call_id": "p1", "message": "changes requested"})
		}},
		{"no write after approval", "succeeded after the approval", func(r []any) []any {
			return setPair(r, 11, map[string]any{"call_id": "w2", "is_error": true, "message": "denied"})
		}},
		{"no write attempted", "attempted in plan mode", func(r []any) []any { return append(r[:2:2], r[6:]...) }},
	} {
		wantMisses(t, c.name, planLogMisses(t, planLog(t, c.edit), "keep the signature", true), c.want)
	}
	// UICONV-6's plan half does not demand the writes.
	evs := planLog(t, func(r []any) []any { return append(r[:2:2], r[10:20]...) })
	wantMisses(t, "no writes, not attempted", planLogMisses(t, evs, "keep the signature", false), "")
}

func TestPlanReportMisses(t *testing.T) {
	good := func() (planReport, planReport) {
		return planReport{Control: "Plan mode on · enforced", Feedback: "keep the signature"},
			planReport{ControlAfter: "Plan mode off", PlanCard: true}
	}
	for _, c := range []struct {
		name, want string
		edit       func(*planReport, *planReport)
	}{
		{"pass", "", func(*planReport, *planReport) {}},
		{"not enforced", "on and enforced", func(p, _ *planReport) { p.Control = "Plan mode on" }},
		{"no feedback", "no feedback", func(p, _ *planReport) { p.Feedback = "" }},
		{"still on", "after the approval", func(_, a *planReport) { a.ControlAfter = "Plan mode on" }},
		{"card dropped", "plan card is kept false", func(_, a *planReport) { a.PlanCard = false }},
		{"csp violation", "CSP violations", func(_, a *planReport) { a.Violations = []string{"script-src"} }},
	} {
		p, a := good()
		c.edit(&p, &a)
		wantMisses(t, c.name, planReportMisses(p, a), c.want)
	}
}

// sourcedMessage is a user/message as the host persists it: one text block and
// the inbox source of the given kind.
func sourcedMessage(id, kind, text string) map[string]any {
	return map[string]any{"message": map[string]any{
		"id": id, "role": "user",
		"blocks": []any{map[string]any{"kind": "text", "text": map[string]any{"text": text}}},
		"source": map[string]any{"kind": kind, "producers": []any{"owner"}, "data": map[string]any{"call": "c1", "client": "web"}},
	}}
}

// uiconv6Log is the answered question as human/question logs it: the answer
// names its inbox message (ans-<question>, source question-answer).
func uiconv6Log(t *testing.T, goals ...map[string]any) []protocol.Event {
	raw := []any{
		"question/asked", map[string]any{"id": "q1", "timeout_ms": 10_000},
		"question/answered", map[string]any{"id": "q1", "call": "c1", "outcome": "answered", "text": "blue", "message": "ans-q1", "to_call": true},
		"user/message", sourcedMessage("ans-q1", "question-answer", "blue"),
	}
	for _, g := range goals {
		raw = append(raw, "goal/change", g)
	}
	return jobs2Log(t, raw...)
}

func TestUiconv6Misses(t *testing.T) {
	goals := []map[string]any{
		{"objective": "ship", "phase": "active", "maxRounds": 3},
		{"objective": "ship", "phase": "paused", "maxRounds": 3},
		{"objective": "ship", "phase": "paused", "maxRounds": 5},
		{"objective": "ship", "phase": "active", "maxRounds": 5},
		{"cleared": true},
	}
	good := uiconv6Report{DraftKept: true, Answer: "blue", SecondRefused: "already answered", GoalAtOnce: []bool{true, true, true, true, true}, StaleRefused: "the goal changed: paused"}
	wantMisses(t, "pass", uiconv6Misses(t, good, uiconv6Log(t, goals...)), "")

	r := good
	r.DraftKept = false
	wantMisses(t, "draft lost", uiconv6Misses(t, r, uiconv6Log(t, goals...)), "did not survive the reload")
	r = good
	r.SecondRefused = ""
	wantMisses(t, "second answer taken", uiconv6Misses(t, r, uiconv6Log(t, goals...)), "second answer refused")
	r = good
	r.GoalAtOnce = []bool{true, false, true, true, true}
	wantMisses(t, "second tab late", uiconv6Misses(t, r, uiconv6Log(t, goals...)), "at once")
	r = good
	r.StaleRefused = ""
	wantMisses(t, "stale form taken", uiconv6Misses(t, r, uiconv6Log(t, goals...)), "stale form")
	r = good
	r.Violations = []string{"style-src"}
	wantMisses(t, "csp violation", uiconv6Misses(t, r, uiconv6Log(t, goals...)), "CSP violations")

	evs := uiconv6Log(t, goals...)
	evs = append(evs[:3:3], append(append([]protocol.Event{}, evs[1]), evs[3:]...)...)
	wantMisses(t, "answered twice", uiconv6Misses(t, good, evs), "answered 2 times")
	evs = uiconv6Log(t, goals...)
	evs[0] = jobs2Log(t, "question/asked", map[string]any{"id": "q1", "timeout_ms": 60_000})[0]
	wantMisses(t, "not the timed question", uiconv6Misses(t, good, evs), "answered 0 times")
	evs = uiconv6Log(t, goals...)
	evs[2] = jobs2Log(t, "user/message", sourcedMessage("ans-q1", "user", "blue"))[0]
	wantMisses(t, "the answer sent as a prompt", uiconv6Misses(t, good, evs), "reply messages holding it 0")
	evs = uiconv6Log(t, goals...)
	evs[2] = jobs2Log(t, "user/message", sourcedMessage("ans-q9", "question-answer", "blue"))[0]
	wantMisses(t, "the reply is another message", uiconv6Misses(t, good, evs), "its reply message holds it 0 times")
	evs = uiconv6Log(t, goals...)
	evs = append(evs, jobs2Log(t, "user/message", sourcedMessage("ans-q2", "question-answer", "blue"))[0])
	wantMisses(t, "a second reply holds it", uiconv6Misses(t, good, evs), "reply messages holding it 2")
	evs = uiconv6Log(t, goals...)
	evs = append(evs, jobs2Log(t, "user/message", sourcedMessage("ctx", "prompt-context", "blue"))[0])
	wantMisses(t, "prompt context is no reply", uiconv6Misses(t, good, evs), "")
	wantMisses(t, "limit never raised", uiconv6Misses(t, good, uiconv6Log(t, goals[0], goals[1], goals[3], goals[4])), "want create, pause, limit, resume, clear")
	wantMisses(t, "never resumed", uiconv6Misses(t, good, uiconv6Log(t, goals[0], goals[1], goals[2], goals[4])), "want create, pause, limit, resume, clear")
	wantMisses(t, "never cleared", uiconv6Misses(t, good, uiconv6Log(t, goals[:4]...)), "want create, pause, limit, resume, clear")
}

func TestJobs6Next(t *testing.T) {
	loc, err := time.LoadLocation(jobs6Zone)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ now, want string }{
		{"2026-01-10T00:00:00Z", "2026-01-10T22:30:00Z"}, // summer, +11: 11:00 local, so tomorrow
		{"2026-07-10T00:00:00Z", "2026-07-10T23:00:00Z"}, // winter, +10:30
		{"2026-07-09T22:00:00Z", "2026-07-09T23:00:00Z"}, // 08:30 local: today
		{"2026-07-09T23:00:00Z", "2026-07-10T23:00:00Z"}, // exactly 09:30: strictly after
	} {
		now, _ := time.Parse(time.RFC3339, c.now)
		if got := jobs6Next(now, jobs6Hour, jobs6Min, loc).Format(time.RFC3339); got != c.want {
			t.Errorf("jobs6Next(%s) = %s, want %s", c.now, got, c.want)
		}
	}
}

func TestJobs6Misses(t *testing.T) {
	loc, err := time.LoadLocation(jobs6Zone)
	if err != nil {
		t.Fatal(err)
	}
	const version = "dsh 0.2.0-rc.1 (abc)"
	created := time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC)
	good := jobs6Report{Version: version, Accepted: true, Created: created, Next: time.Date(2026, 7, 10, 23, 0, 0, 0, time.UTC), ZoneSource: "embedded"}
	for _, c := range []struct {
		name, want string
		edit       func(*jobs6Report)
	}{
		{"pass", "", func(*jobs6Report) {}},
		{"another build", "want the candidate", func(r *jobs6Report) { r.Version = "dsh 0.1.4 (def)" }},
		{"go installed", "not clean", func(r *jobs6Report) { r.Go = `C:\Go\bin\go.exe` }},
		{"zoneinfo set", "not clean", func(r *jobs6Report) { r.Zoneinfo = `C:\zoneinfo.zip` }},
		{"refused", "not accepted", func(r *jobs6Report) { r.Accepted = false }},
		{"half hour off", "next occurrence is", func(r *jobs6Report) { r.Next = r.Next.Add(-30 * time.Minute) }},
		{"system zone data", "want embedded", func(r *jobs6Report) { r.ZoneSource = "system" }},
	} {
		r := good
		c.edit(&r)
		wantMisses(t, c.name, jobs6Misses(r, version, loc), c.want)
	}
}

// exportOf is a whole export of session holding events: the header, the event
// lines and the trailer with their count and the digest of what precedes it.
func exportOf(session string, events ...string) []byte {
	body := `{"dsh_export":1,"session":{"id":"` + session + `"},"inherited":0}` + "\n"
	for _, e := range events {
		body += e + "\n"
	}
	sum := sha256.Sum256([]byte(body))
	return []byte(body + fmt.Sprintf(`{"dsh_export_end":{"events":%d,"sha256":"%x"}}`, len(events), sum) + "\n")
}

// view6Fixture writes an archive of session "s1" (root) and its subagent "s2"
// (child, nil for no entry) with the given omissions and returns its path.
func view6Fixture(t *testing.T, sessions string, omitted string, root []byte, child ...[]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	files := map[string][]byte{"s1.dshx": root, "s2.dshx": exportOf("s2", `{"seq":0,"type":"user/message"}`)}
	if len(child) > 0 {
		files["s2.dshx"] = child[0]
	}
	for name, data := range files {
		if data == nil {
			continue
		}
		w, _ := zw.Create(name)
		_, _ = w.Write(data)
	}
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write([]byte(`{"format":1,"sessions":` + sessions + `,"attachments":[],"omitted":` + omitted + `}`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	return path
}

func TestView6Misses(t *testing.T) {
	msg := func(role, text string) map[string]any {
		return map[string]any{"message": map[string]any{"role": role, "blocks": []any{map[string]any{"kind": "text", "text": map[string]any{"text": text}}}}}
	}
	tool := map[string]any{"message": map[string]any{"role": "tool", "blocks": []any{map[string]any{"kind": "tool_result",
		"tool_result": map[string]any{"call_id": "c1", "parts": []any{map[string]any{"text": map[string]any{"text": "weather: ```sunny```"}}}}}}}}
	use := map[string]any{"message": map[string]any{"role": "assistant", "blocks": []any{map[string]any{"kind": "tool_use",
		"tool_use": map[string]any{"id": "c1", "name": "weather", "args": map[string]any{"city": "Ningbo"}}}}}}
	evs := jobs2Log(t,
		"turn/start", map[string]any{"turn": 1},
		"user/message", sourcedMessage("u1", "user", "The harbour report is ready."),
		"assistant/message", use,
		"tool/call", map[string]any{"call_id": "c1", "name": "weather", "arguments": `{"city":"Ningbo"}`},
		"tool/result", tool,
		"assistant/message", msg("assistant", "Noted."),
		"turn/end", map[string]any{"turn": 1, "reason": map[string]any{"kind": "completed"}},
		"turn/start", map[string]any{"turn": 2},
		"user/message", sourcedMessage("u2", "user", "请查看天气报告。"),
		"assistant/message", msg("assistant", "晴天。"),
		"turn/end", map[string]any{"turn": 2, "reason": map[string]any{"kind": "completed"}},
		"turn/start", map[string]any{"turn": 3})
	for i := range evs {
		evs[i].Time = time.Date(2026, 5, 1, 10, 0, i, 250_000_000, time.UTC).Format(time.RFC3339Nano)
	}
	export := exportOf("s1", `{"seq":0,"type":"user/message"}`, `{"seq":1}`)
	// The transcript as session/transcript writes it (its golden's format),
	// cut at 12, with the subagent's section after it.
	transcript := "# Session s1\n\nScope: log\n" +
		"\n## Turn 1 · seq 0 · 2026-05-01T10:00:00Z\n" +
		"\n### user · seq 1 · 2026-05-01T10:00:01Z\n\nThe harbour report is ready.\n" +
		"\n### assistant · seq 2 · 2026-05-01T10:00:02Z\n\n**Tool use** `weather` (c1)\n\n```json\n{\"city\":\"Ningbo\"}\n```\n" +
		"\n_Tool call `weather` (c1) · seq 3_\n" +
		"\n### tool · seq 4 · 2026-05-01T10:00:04Z\n\n**Tool result** (c1)\n\n````\nweather: ```sunny```\n````\n" +
		"\n### assistant · seq 5 · 2026-05-01T10:00:05Z\n\nNoted.\n" +
		"\n_Turn 1 ended (completed) · seq 6_\n" +
		"\n## Turn 2 · seq 7 · 2026-05-01T10:00:07Z\n" +
		"\n### user · seq 8 · 2026-05-01T10:00:08Z\n\n请查看天气报告。\n" +
		"\n### assistant · seq 9 · 2026-05-01T10:00:09Z\n\n晴天。\n" +
		"\n_Turn 2 ended (completed) · seq 10_\n" +
		"\n## Turn 3 · seq 11 · 2026-05-01T10:00:11Z\n" +
		"\n---\n\nCut: 12 committed events (seq 0 to 11).\n" +
		"\n**Open turn 3** (from seq 11): it has not ended; text not yet committed is not shown.\n\n" +
		"# Session s2\n\nScope: log · origin: subagent\n\n### user · seq 0 · 2026-05-01T10:00:03Z\n\nchild task\n\n---\n\nCut: 1 committed events (seq 0 to 0).\n\n"
	// The same, cut at 9 when turn 2 had just taken its prompt.
	cut9 := strings.Split(transcript, "\n### assistant · seq 9")[0] +
		"\n---\n\nCut: 9 committed events (seq 0 to 8).\n\n**Open turn 2** (from seq 7): it has not ended; text not yet committed is not shown.\n\n"
	sessions := `[{"entry":"s1.dshx","session":"s1"},{"entry":"s2.dshx","session":"s2","parent":"s1"}]`
	omitted := `[{"session":"s1","name":"harbour.png","reason":"missing"}]`
	good := func(archive string) view6Report {
		return view6Report{
			Hits:     map[string][]view6Hit{"harbour": {{Seq: 1, Snippet: "The harbour report"}}, "天气": {{Seq: 8, Snippet: "查看天气报告"}}},
			Complete: true, Omissions: 1, Archive: archive,
			Transcript: transcript,
		}
	}
	archive := view6Fixture(t, sessions, omitted, export)
	wantMisses(t, "pass", view6Misses(t, good(archive), "s1", "harbour.png", evs, export), "")
	r := good(archive)
	r.Transcript = strings.TrimRight(cut9, "\n")
	wantMisses(t, "an earlier cut, trailing space trimmed", view6Misses(t, r, "s1", "harbour.png", evs, export), "")
	r.Transcript = strings.Replace(transcript, "Scope: log\n", "Scope: log · origin: web\n", 1)
	wantMisses(t, "an origin on the scope line", view6Misses(t, r, "s1", "harbour.png", evs, export), "")

	for _, c := range []struct {
		name, want string
		edit       func(*view6Report)
	}{
		{"chinese not found", `search "天气" shows nothing`, func(r *view6Report) { delete(r.Hits, "天气") }},
		{"hit on the wrong event", "is not an event holding it", func(r *view6Report) { r.Hits["harbour"][0].Seq = 2 }},
		{"snippet without the word", "is not an event holding it", func(r *view6Report) { r.Hits["天气"][0].Snippet = "报告" }},
		{"incomplete", "want complete with one", func(r *view6Report) { r.Complete = false }},
		{"omission not shown", "want complete with one", func(r *view6Report) { r.Omissions = 0 }},
		{"no cut", "states cut -1", func(r *view6Report) { r.Transcript = strings.Split(transcript, "\n---")[0] }},
		{"cut past the log", "states cut 13", func(r *view6Report) { r.Transcript = strings.Replace(transcript, "Cut: 12", "Cut: 13", 1) }},
		{"arbitrary text with a cut", "no section for session s1", func(r *view6Report) { r.Transcript = "harbour\nCut: 1 committed events" }},
		{"another session's transcript", "no section for session s1", func(r *view6Report) { r.Transcript = strings.Replace(transcript, "# Session s1", "# Session s9", 1) }},
		{"truncated: the Chinese message lost", `in the entry "### user · seq 8 · 2026-05-01T10:00:08Z", line 36 is "", want "请查看天气报告。"`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, "请查看天气报告。\n", "", 1)
		}},
		{"a message's heading lost", `want "### assistant · seq 9 · 2026-05-01T10:00:09Z"`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, " · seq 9 · ", " · ", 1)
		}},
		{"message bodies swapped", `line 36 is "晴天。", want "请查看天气报告。"`, func(r *view6Report) {
			r.Transcript = strings.NewReplacer("\n请查看天气报告。\n", "\n晴天。\n", "\n晴天。\n", "\n请查看天气报告。\n").Replace(transcript)
		}},
		{"entries out of order", `line 4 is "### assistant · seq 2 · 2026-05-01T10:00:02Z", want "### user · seq 1 · 2026-05-01T10:00:01Z"`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, "\n### user · seq 1 · 2026-05-01T10:00:01Z\n\nThe harbour report is ready.\n", "", 1)
			r.Transcript = strings.Replace(r.Transcript, "\n_Turn 1 ended", "\n### user · seq 1 · 2026-05-01T10:00:01Z\n\nThe harbour report is ready.\n\n_Turn 1 ended", 1)
		}},
		{"tool result content omitted", `in the entry "### tool · seq 4 · 2026-05-01T10:00:04Z"`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, "weather: ```sunny```\n", "", 1)
		}},
		{"tool call entry dropped", `want "_Tool call ` + "`weather`" + ` (c1) · seq 3_"`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, "\n_Tool call `weather` (c1) · seq 3_\n", "", 1)
		}},
		{"tool use arguments changed", `want "{\"city\":\"Ningbo\"}"`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, `{"city":"Ningbo"}`, `{"city":"Paris"}`, 1)
		}},
		{"open turn not marked", `in the entry "## Turn 3 · seq 11 · 2026-05-01T10:00:11Z", line 49 is "(end)", want ""`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, "\n**Open turn 3** (from seq 11): it has not ended; text not yet committed is not shown.\n", "", 1)
		}},
		{"cut below what it holds", "is not its log below cut 2", func(r *view6Report) { r.Transcript = strings.Replace(transcript, "Cut: 12", "Cut: 2", 1) }},
		{"another scope", `does not open with "# Session s1\n\nScope: log"`, func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, "Scope: log\n", "Scope: surface\n", 1)
		}},
		{"the subagent's section only", "no section for session s1", func(r *view6Report) {
			r.Transcript = strings.Replace(transcript, "# Session s1", "# Session s2", 1)
		}},
		{"csp violation", "CSP violations", func(r *view6Report) { r.Violations = []string{"connect-src"} }},
		{"archive missing", "does not open", func(r *view6Report) { r.Archive = filepath.Join(t.TempDir(), "none.zip") }},
	} {
		r := good(archive)
		c.edit(&r)
		wantMisses(t, c.name, view6Misses(t, r, "s1", "harbour.png", evs, export), c.want)
	}
	other := exportOf("s1", `{"seq":0,"type":"user/message"}`, `{"seq":1,"type":"x"}`)
	wantMisses(t, "command's file differs", view6Misses(t, good(archive), "s1", "harbour.png", evs, other), "want the same entries")
	// The command's file holds every event line of the download's entry, but
	// is no whole export of the session.
	lines := strings.SplitAfter(string(export), "\n")
	for name, cli := range map[string]string{
		"command's file without its trailer": strings.Join(lines[:len(lines)-2], ""),
		"command's file with a wrong digest": strings.Replace(string(export), `"sha256":"`, `"sha256":"0`, 1),
		"command's file of another session":  strings.Replace(string(export), `{"id":"s1"}`, `{"id":"s9"}`, 1),
	} {
		wantMisses(t, name, view6Misses(t, good(archive), "s1", "harbour.png", evs, []byte(cli)), "the command's export file is not a whole export of session s1")
	}

	// The manifest lists the subagent, but its entry is absent or no whole
	// export of it.
	for name, child := range map[string][]byte{
		"child entry missing":       nil,
		"child entry another's":     exportOf("s9", `{"seq":0}`),
		"child entry truncated":     exportOf("s2", `{"seq":0}`, `{"seq":1}`)[:60],
		"child trailer miscounted":  []byte(strings.Replace(string(exportOf("s2", `{"seq":0}`)), `"events":1`, `"events":2`, 1)),
		"child entry an empty file": {},
	} {
		wantMisses(t, name, view6Misses(t, good(view6Fixture(t, sessions, omitted, export, child)), "s1", "harbour.png", evs, export), `entry "s2.dshx" for session s2`)
	}
	altered := []byte(strings.Replace(string(export), `"user/message"`, `"user/messagE"`, 1))
	wantMisses(t, "root entry altered", view6Misses(t, good(view6Fixture(t, sessions, omitted, altered)), "s1", "harbour.png", evs, altered), `entry "s1.dshx" for session s1`)
	noChild := view6Fixture(t, `[{"entry":"s1.dshx","session":"s1"}]`, omitted, export)
	wantMisses(t, "subagent missing", view6Misses(t, good(noChild), "s1", "harbour.png", evs, export), "and its subagent")
	twoOmitted := view6Fixture(t, sessions, `[{"session":"s1","name":"harbour.png"},{"session":"s1","name":"other.png"}]`, export)
	wantMisses(t, "extra omission", view6Misses(t, good(twoOmitted), "s1", "harbour.png", evs, export), "want only harbour.png")
}

func TestLlm5Misses(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	items, newer := []string{"ITEM-INSTALL", "ITEM-SESSION", "ITEM-INVENTORY"}, []string{"claude-next"}
	req := func(at time.Duration, url, body string) proxyRequest {
		return proxyRequest{At: t0.Add(at), Method: "POST", URL: url, Headers: map[string]string{"User-Agent": "dsh", "Content-Type": "application/json"}, Body: body}
	}
	good := func() (llm5Report, []proxyRequest) {
		return llm5Report{Started: t0, Marks: []time.Time{t0.Add(time.Minute), t0.Add(2 * time.Minute), t0.Add(3 * time.Minute), t0.Add(4 * time.Minute)}, Unavailable: []string{"claude-next"}},
			[]proxyRequest{
				req(10*time.Second, "https://api.example/v1/models", ""),
				req(20*time.Second, "https://api.example/v1/messages", `{"model":"m"}`),
				req(150*time.Second, "https://api.example/v1/messages", `{"system":"ITEM-INSTALL ITEM-SESSION ITEM-INVENTORY"}`),
				req(210*time.Second, "https://api.example/v1/messages", `{"model":"m"}`),
			}
	}
	for _, c := range []struct {
		name, want string
		edit       func(*llm5Report, *[]proxyRequest)
	}{
		{"pass", "", func(*llm5Report, *[]proxyRequest) {}},
		{"listed while idle", "while idle", func(_ *llm5Report, q *[]proxyRequest) {
			*q = append(*q, req(90*time.Second, "https://api.example/v1/models", ""))
		}},
		{"never listed", "0 listing requests", func(_ *llm5Report, q *[]proxyRequest) { *q = (*q)[1:] }},
		{"another user agent", "want dsh", func(_ *llm5Report, q *[]proxyRequest) { (*q)[1].Headers["User-Agent"] = "Go-http-client/2.0" }},
		{"identifying header", "identifying header x-dsh-installation", func(_ *llm5Report, q *[]proxyRequest) {
			(*q)[1].Headers["X-Dsh-Installation"] = "abc"
		}},
		{"dsh body field", "a dsh_ body field", func(_ *llm5Report, q *[]proxyRequest) { (*q)[3].Body = `{"dsh_session":"s"}` }},
		{"item before opt-in", "first turn's requests carry", func(_ *llm5Report, q *[]proxyRequest) { (*q)[1].Body = `{"x":"ITEM-SESSION"}` }},
		{"item missing", "exactly the three", func(_ *llm5Report, q *[]proxyRequest) { (*q)[2].Body = `{"x":"ITEM-INSTALL ITEM-SESSION"}` }},
		{"off-switch ignored", "after the off-switch", func(_ *llm5Report, q *[]proxyRequest) { (*q)[3].Body = `{"x":"ITEM-INVENTORY"}` }},
		{"newer model offered", "not shown unavailable", func(r *llm5Report, _ *[]proxyRequest) { r.Unavailable = nil }},
		{"csp violation", "CSP violations", func(r *llm5Report, _ *[]proxyRequest) { r.Violations = []string{"connect-src"} }},
		{"marks missing", "want four", func(r *llm5Report, _ *[]proxyRequest) { r.Marks = r.Marks[:3] }},
	} {
		r, q := good()
		c.edit(&r, &q)
		wantMisses(t, c.name, llm5Misses(r, q, "/v1/models", items, newer), c.want)
	}
}
