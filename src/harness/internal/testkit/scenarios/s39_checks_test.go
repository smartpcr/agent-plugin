//go:build scenario

package scenarios

import (
	"strings"
	"testing"
	"time"
)

// Fixtures for the DH-S-39 scenarios' log checks, over payloads shaped as the
// product writes them (internal/tools/script.go NestedCall and NestedResult,
// internal/delegate/workflow/events.go, engine.ErrPolicyChanged).

func s39Recs(lines ...string) []tools3Record {
	var out []tools3Record
	for i, l := range lines {
		typ, payload, _ := strings.Cut(l, " ")
		out = append(out, tools3Record{Seq: int64(i + 1), Type: typ, Payload: payload})
	}
	return out
}

func TestNestedCheckReadsTheParentField(t *testing.T) {
	cases := []struct {
		name string
		recs []tools3Record
		want int // problems
	}{
		{"paired under the shell call", s39Recs(
			`tool/nested-call {"call_id":"c1","parent":"sh1","name":"read","arguments":{}}`,
			`tool/nested-result {"call_id":"c1","parent":"sh1","is_error":false}`,
			`tool/result {"call_id":"sh1"}`), 0},
		{"another parent", s39Recs(
			`tool/nested-call {"call_id":"c1","parent":"sh2","name":"read"}`,
			`tool/nested-result {"call_id":"c1","parent":"sh2"}`), 2},
		{"no nested result", s39Recs(
			`tool/nested-call {"call_id":"c1","parent":"sh1","name":"read"}`,
			`tool/result {"call_id":"sh1"}`), 1},
		{"after the shell result", s39Recs(
			`tool/result {"call_id":"sh1"}`,
			`tool/nested-call {"call_id":"c1","parent":"sh1","name":"read"}`,
			`tool/nested-result {"call_id":"c1","parent":"sh1"}`), 2},
	}
	for _, c := range cases {
		names, problems := nestedCheck(c.recs, "sh1")
		if len(problems) != c.want {
			t.Errorf("%s: problems %q, want %d", c.name, problems, c.want)
		}
		if c.want == 0 && (len(names) != 1 || names[0] != "read") {
			t.Errorf("%s: names %q, want [read]", c.name, names)
		}
	}
}

const (
	ptcStart = `workflow/run-start {"runId":"r1","hostingCall":"h1","sandbox":{"mode":"workspace-write","backend":"landlock","enforcement":"enforced"}}`
	ptcS1    = `workflow/member-start {"runId":"r1","member":{"seq":1,"label":"a"}}`
	ptcS2    = `workflow/member-start {"runId":"r1","member":{"seq":2,"label":"b"}}`
	ptcE1    = `workflow/member-end {"runId":"r1","member":{"seq":1,"outcome":"cancelled"}}`
	ptcE2    = `workflow/member-end {"runId":"r1","member":{"seq":2,"outcome":"cancelled"}}`
	ptcEnd   = `workflow/run-end {"runId":"r1","stop":"cancelled","code":"cancelled","cause":"policy-changed: the session's sandbox mode narrowed during the run"}`
)

func TestPtcRunMatchesMembers(t *testing.T) {
	cases := []struct {
		name  string
		recs  []tools3Record
		cause string
		ok    bool
	}{
		{"every member settled once, real policy cause", s39Recs(ptcStart, ptcS1, ptcS2, ptcE1, ptcE2, ptcEnd), ptcPolicyChanged, true},
		{"bare policy-changed is not the cause", s39Recs(ptcStart, ptcS1, ptcS2, ptcE1, ptcE2, ptcEnd), "policy-changed", false},
		{"one member ends twice, the other never", s39Recs(ptcStart, ptcS1, ptcS2, ptcE1, ptcE1, ptcEnd), "", false},
		{"an ending with no start", s39Recs(ptcStart, ptcS1, ptcE1, ptcE2, ptcEnd), "", false},
		{"a member of another run", s39Recs(ptcStart, ptcS1, ptcE1,
			`workflow/member-start {"runId":"r2","member":{"seq":2}}`, ptcEnd), "", false},
		{"a member after run-end", s39Recs(ptcStart, ptcS1, ptcE1, ptcEnd, ptcS2), "", false},
		{"no run-end", s39Recs(ptcStart, ptcS1, ptcE1), "", false},
	}
	for _, c := range cases {
		run := ptcOf(c.recs)
		problems := run.endProblems("cancelled", c.cause)
		if (len(problems) == 0) != c.ok {
			t.Errorf("%s: problems %q, want ok=%v", c.name, problems, c.ok)
		}
	}
	if r := ptcOf(s39Recs(ptcStart)); r.start == nil || r.start.Sandbox.Backend != "landlock" || r.start.HostingCall != "h1" {
		t.Errorf("run-start decoded as %+v", r.start)
	}
}

func TestBoot4NamedNeedsEntryLabelAndDump(t *testing.T) {
	dump := "goroutine 1 [running]:\nmain.main()\n"
	cases := []struct {
		text string
		want int
	}{
		{"effect cleanup stuck: entry probe1 effect watch-marker\n" + dump, 0},
		{"entry probe1\neffect watch-marker\n" + dump, 1},
		{"effect cleanup stuck: entry probe1 effect watch-marker\n", 1},
		{"shutdown timed out\n", 2},
	}
	for _, c := range cases {
		if got := boot4Named(c.text, "probe1", "watch-marker", true); len(got) != c.want {
			t.Errorf("%q: %q, want %d problems", c.text, got, c.want)
		}
	}
}

func TestBoot4ExitNeeds124WithinTheBound(t *testing.T) {
	limit := 7 * time.Second
	cases := []struct {
		name string
		code int
		took time.Duration
		want int
	}{
		{"watchdog exit in time", 124, 6 * time.Second, 0},
		{"watchdog exit too late", 124, 9 * time.Second, 1},
		{"clean exit", 0, time.Second, 1},
		{"killed late", -1, 30 * time.Second, 2},
	}
	for _, c := range cases {
		if got := boot4Exit(c.code, c.took, limit); len(got) != c.want {
			t.Errorf("%s: %q, want %d problems", c.name, got, c.want)
		}
	}
}

func TestBundle5EgressComparesHostsExactly(t *testing.T) {
	hosts := []string{"api.x.com"}
	cases := []struct {
		line string
		ok   bool
	}{
		{"api.x.com", true},
		{"API.X.COM.:443", true},
		{"CONNECT api.x.com:443 HTTP/1.1", true},
		{"POST https://api.x.com/v1/chat", true},
		{"GET https://evil.example/?q=api.x.com", false},
		{"CONNECT api.x.com.evil.example:443 HTTP/1.1", false},
		{"https://api.x.com@evil.example/", false},
		{"GET http://evil.example/api.x.com", false},
		{"-", false},
	}
	for _, c := range cases {
		n, problems := bundle5Egress(c.line+"\n\n", hosts)
		if n != 1 || (len(problems) == 0) != c.ok {
			t.Errorf("%q: %d requests, problems %q, want 1 and ok=%v", c.line, n, problems, c.ok)
		}
	}
}
