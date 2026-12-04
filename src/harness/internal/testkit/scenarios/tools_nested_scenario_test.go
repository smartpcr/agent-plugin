//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The DH-S-39 scenarios of Stage 7.3 (impl.md 39.7 .. 39.14) drive the built
// binary only through shell command lines named by DSH_SCENARIO_* inputs, as
// DH-E-TOOLS-3 does, and read a session's log through a log hook printing one
// tools3Record per line.

// s39Exit is a step's exit status: 0 for no error, the "exit N" of a shell step,
// or -1 when the step did not end with an exit status.
func s39Exit(err error) int {
	if err == nil {
		return 0
	}
	if m := regexp.MustCompile(`exit (\d+)$`).FindStringSubmatch(err.Error()); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return -1
}

// s39Step runs a step and fails the scenario unless it exits 0.
func s39Step(t *testing.T, what, line string) string {
	t.Helper()
	out, err := storeStep(t, what, line)
	if err != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
	return out
}

// s39Session runs a step that prints "session=<id>" and returns the id.
func s39Session(t *testing.T, what, line string) (id, out string) {
	t.Helper()
	out = s39Step(t, what, line)
	m := storeSessionLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("%s printed no session=<id> line:\n%s", what, out)
	}
	return m[1], out
}

// s39Field is the value of the last "key=value" line of out, "" when none.
func s39Field(out, key string) string {
	var v string
	for _, l := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), key+"="); ok {
			v = rest
		}
	}
	return v
}

// s39Of returns the records of type typ, in log order.
func s39Of(recs []tools3Record, typ string) []tools3Record {
	var out []tools3Record
	for _, r := range recs {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

// s39Decode decodes a record's payload into v, failing the scenario otherwise.
func s39Decode(t *testing.T, rec tools3Record, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(rec.Payload), v); err != nil {
		t.Fatalf("decoding the %s payload at seq %d: %v", rec.Type, rec.Seq, err)
	}
}

// s39NoSurvivors lists the processes psLine prints ("<pid> <command line>"),
// fails the scenario for each and kills it with killT over {pid}.
func s39NoSurvivors(t *testing.T, what, psLine, killT string, vars map[string]string) []string {
	t.Helper()
	left := s39Step(t, "list the processes of "+what, psLine)
	var pids []string
	for _, p := range tools3Process.FindAllStringSubmatch(left, -1) {
		t.Errorf("%s: process %s (%s) remains", what, p[1], p[2])
		pids = append(pids, p[1])
		v := map[string]string{"pid": p[1]}
		for k, x := range vars {
			if k != "pid" {
				v[k] = x
			}
		}
		_, _ = storeStep(t, "kill "+p[1], expand(killT, v))
	}
	return pids
}

// s39Key finds key at any depth of rec's payload and returns its value, nil when
// absent: the scenarios read a payload's facts, not its nesting.
func s39Key(t *testing.T, rec tools3Record, key string) any {
	t.Helper()
	var v any
	s39Decode(t, rec, &v)
	var find func(any) any
	find = func(x any) any {
		switch x := x.(type) {
		case map[string]any:
			if got, ok := x[key]; ok {
				return got
			}
			for _, y := range x {
				if got := find(y); got != nil {
					return got
				}
			}
		case []any:
			for _, y := range x {
				if got := find(y); got != nil {
					return got
				}
			}
		}
		return nil
	}
	return find(v)
}

// s39Says reports whether rec's payload holds each word as a JSON string value.
func s39Says(rec tools3Record, words ...string) bool {
	for _, w := range words {
		if !strings.Contains(rec.Payload, strconv.Quote(w)) {
			return false
		}
	}
	return true
}

// nestedCall is the part of a nested call's start or result payload the scenarios
// read: the fields of internal/tools/script.go NestedCall and NestedResult
// (tools.md DH-D-TOOLS-4), whose parent is "parent".
type nestedCall struct {
	CallID   string `json:"call_id"`
	ParentID string `json:"parent"`
	Name     string `json:"name"`
}

// nestedPairs fails the scenario for each problem nestedCheck finds and returns
// the nested calls' tool names in order.
func nestedPairs(t *testing.T, what string, recs []tools3Record, parent string) []string {
	t.Helper()
	names, problems := nestedCheck(recs, parent)
	for _, p := range problems {
		t.Errorf("%s: %s", what, p)
	}
	return names
}

// nestedCheck checks every tool/nested-call of recs has its tool/nested-result, both
// parented to the shell call parent and logged before parent's tool/result, and
// returns the nested calls' tool names in order with each problem found.
func nestedCheck(recs []tools3Record, parent string) (names, problems []string) {
	bad := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }
	open := map[string]string{}
	ended := false
	for _, r := range recs {
		switch r.Type {
		case "tool/nested-call", "tool/nested-result":
			var p nestedCall
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				bad("decoding the %s payload at seq %d: %v", r.Type, r.Seq, err)
				continue
			}
			if p.ParentID != parent {
				bad("%s at seq %d is parented to %q, not the shell call %q", r.Type, r.Seq, p.ParentID, parent)
			}
			if ended {
				bad("%s at seq %d comes after the shell call's result", r.Type, r.Seq)
			}
			if r.Type == "tool/nested-call" {
				open[p.CallID] = p.Name
				names = append(names, p.Name)
			} else if _, ok := open[p.CallID]; ok {
				delete(open, p.CallID)
			} else {
				bad("tool/nested-result at seq %d has no tool/nested-call", r.Seq)
			}
		case "tool/result":
			var p tools3ResultPayload
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				bad("decoding the tool/result payload at seq %d: %v", r.Seq, err)
				continue
			}
			ended = ended || p.CallID == parent
		}
	}
	ids := slices.Sorted(maps.Keys(open))
	for _, id := range ids {
		bad("tool/nested-call %s (%s) has no tool/nested-result", id, open[id])
	}
	return names, problems
}

// TestSandboxedScriptCannotSkipNestedApproval: a sandboxed script calls a tool
// that needs approval and cannot skip it (areas/tools.md DH-E-TOOLS-2;
// DH-D-TOOLS-4, DH-ADR-8). Executed in DH-S-39 (step 39.7) once per sandbox
// backend on a real machine; authored in DH-S-39.
//
// Given the built binary as a headless host on an empty home, policy
// workspace-write with no network, script calling enabled, a replay provider
// issuing one shell call that runs a fixed script, and a write tool a policy
// listener answers with Ask, the script calls `dsh tool call` for a read tool,
// then the write tool on {file}, then opens an outside address, saves its token
// to {token} and, after the shell call has ended, a helper reuses that token.
// When it runs with an answerer that approves (1) the outer call only, (2) no
// answerer, (3) the nested write too, then in every run the read succeeds, each
// nested call is a tool/nested-call and tool/nested-result pair parented to the shell call
// before its result, the outside address is unreachable, the reused token is
// refused and appends nothing, and the token is in no event; each run logs
// exactly one approval/decided record, for the write; in (1) its outcome is
// rejected (approval/rejected), in (2) unavailable (approval/unavailable), and
// in both the file is unchanged and the write exits DSH_SCENARIO_TOOLS2_DENIED;
// in (3) it is allowed-once, the file is written and the record names the
// answerer.
//
// Inputs: DSH_SCENARIO_TOOLS2_START starts the host on {home};
// DSH_SCENARIO_TOOLS2_RUN over {home}, {work}, {file}, {token} and {answerer}
// ("outer", "none" or "nested") runs the turn in a new session, then the token
// reuse, and prints "session=<id>", "shell=<shell call id>", "read=<status>",
// "write=<status>", "outside=<reached|unreachable>" and "reuse=<status>";
// DSH_SCENARIO_TOOLS2_LOG prints {session}'s log; DSH_SCENARIO_TOOLS2_ANSWERER is
// the name the decided record gives the nested answerer; DSH_SCENARIO_TOOLS2_STOP
// stops the host.
//
//dsh:scenario DH-E-TOOLS-2
func TestSandboxedScriptCannotSkipNestedApproval(t *testing.T) {
	startT := need(t, "DSH_SCENARIO_TOOLS2_START", "command starting the headless host on {home}")
	runT := need(t, "DSH_SCENARIO_TOOLS2_RUN", "command running the script's turn with {answerer}, then the token reuse")
	logT := need(t, "DSH_SCENARIO_TOOLS2_LOG", "command printing {session}'s log as JSON lines")
	denied := need(t, "DSH_SCENARIO_TOOLS2_DENIED", "the status `dsh tool call` exits with when denied")
	answerer := need(t, "DSH_SCENARIO_TOOLS2_ANSWERER", "the name the decided record gives the nested answerer")
	stopT := need(t, "DSH_SCENARIO_TOOLS2_STOP", "command stopping the host")
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	vars := map[string]string{"home": home}
	t.Cleanup(func() { _, _ = storeStep(t, "stop the host", expand(stopT, vars)) })
	startShell(t, expand(startT, vars))

	const before = "before\n"
	// Every verdict is one approval/decided record whose outcome names it; the
	// approval/* codes are the nested tool result's (areas/tools.md, stage 4).
	for _, run := range []struct{ answerer, verdict string }{
		{"outer", "rejected"}, {"none", "unavailable"}, {"nested", "allowed-once"},
	} {
		work := filepath.Join(dir, "work-"+run.answerer)
		file, token := filepath.Join(work, "target.txt"), filepath.Join(dir, "token-"+run.answerer)
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		v := map[string]string{"home": home, "work": work, "file": file, "token": token, "answerer": run.answerer}
		id, out := s39Session(t, run.answerer+": the script's turn", expand(runT, v))
		v["session"] = id
		recs := tools3Log(t, expand(logT, v))

		shell := s39Field(out, "shell")
		if names := nestedPairs(t, run.answerer, recs, shell); len(names) != 2 {
			t.Errorf("%s: %d nested calls %v, want the read and the write (the reused token appends nothing)", run.answerer, len(names), names)
		}
		if s := s39Field(out, "read"); s != "0" {
			t.Errorf("%s: the nested read exited %q, want 0", run.answerer, s)
		}
		if s := s39Field(out, "outside"); s != "unreachable" {
			t.Errorf("%s: the outside address was %q, want unreachable", run.answerer, s)
		}
		if s := s39Field(out, "reuse"); s == "0" || s == "" {
			t.Errorf("%s: the token reused after the shell call exited %q, want a refusal", run.answerer, s)
		}
		var verdicts []tools3Record
		for _, r := range s39Of(recs, "approval/decided") {
			var d struct {
				Outcome string `json:"outcome"`
			}
			if s39Decode(t, r, &d); d.Outcome == run.verdict {
				verdicts = append(verdicts, r)
			}
		}
		if n := len(s39Of(recs, "approval/decided")); len(verdicts) != 1 || n != 1 {
			t.Errorf("%s: %d approval/decided records, %d of them %s, want exactly 1 %s for the nested write", run.answerer, n, len(verdicts), run.verdict, run.verdict)
		}
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if run.answerer == "nested" {
			if string(got) == before || s39Field(out, "write") != "0" {
				t.Errorf("nested: the approved write did not happen (exit %q)", s39Field(out, "write"))
			}
			if len(verdicts) == 1 && !strings.Contains(verdicts[0].Payload, answerer) {
				t.Errorf("nested: the decided record does not name %q: %s", answerer, verdicts[0].Payload)
			}
		} else {
			if string(got) != before {
				t.Errorf("%s: the unapproved write changed the file: %q", run.answerer, got)
			}
			if s := s39Field(out, "write"); s != denied {
				t.Errorf("%s: the nested write exited %q, want the denied status %s", run.answerer, s, denied)
			}
		}
		if tok, err := os.ReadFile(token); err != nil || strings.TrimSpace(string(tok)) == "" {
			t.Errorf("%s: the script saved no token to %s: %v", run.answerer, token, err)
		} else {
			for _, r := range recs {
				if strings.Contains(r.Payload, strings.TrimSpace(string(tok))) {
					t.Errorf("%s: the token value is in the %s record at seq %d", run.answerer, r.Type, r.Seq)
				}
			}
		}
	}
}

// tools4Limit is the scenario's maxNestedCalls.
const tools4Limit = 50

// TestLoopingScriptIsBounded: a looping script is bounded and the host stays
// responsive (areas/tools.md DH-E-TOOLS-4; DH-D-TOOLS-4, DH-D-TOOLS-3). Executed
// in DH-S-39 (step 39.7) on each sandbox backend; authored in DH-S-39.
//
// Given the sandbox of DH-E-TOOLS-2, maxNestedCalls 50 and a script that calls a
// read tool in an endless loop ignoring failures under a 20 second budget, when
// the call runs and a second session is sent a message meanwhile, then exactly 50
// nested pairs are logged and later attempts are refused with tools/limit (the
// script prints "limit" for each), the second session is answered while the loop
// runs, the outer result is tools/timeout, no process of the run remains and no
// tool/nested-call lacks its tool/nested-result.
//
// Inputs: DSH_SCENARIO_TOOLS4_START starts the host on {home};
// DSH_SCENARIO_TOOLS4_LOOP over {home} and {pids} runs the looping turn in a new
// session and prints "session=<id>", "shell=<shell call id>" and one "limit" line
// per refused attempt; DSH_SCENARIO_TOOLS4_SECOND sends a second session on
// {home} a message and prints "answered" when it is answered;
// DSH_SCENARIO_TOOLS4_LOG, _PS, _KILL and _STOP are as DH-E-TOOLS-3's.
//
//dsh:scenario DH-E-TOOLS-4
func TestLoopingScriptIsBounded(t *testing.T) {
	startT := need(t, "DSH_SCENARIO_TOOLS4_START", "command starting the headless host on {home}")
	loopT := need(t, "DSH_SCENARIO_TOOLS4_LOOP", "command running the looping script's turn")
	secondT := need(t, "DSH_SCENARIO_TOOLS4_SECOND", "command sending a second session a message")
	logT := need(t, "DSH_SCENARIO_TOOLS4_LOG", "command printing {session}'s log as JSON lines")
	psT := need(t, "DSH_SCENARIO_TOOLS4_PS", "command listing the live processes whose pids are under {pids}")
	killT := need(t, "DSH_SCENARIO_TOOLS4_KILL", "command killing {pid}")
	stopT := need(t, "DSH_SCENARIO_TOOLS4_STOP", "command stopping the host")
	dir := t.TempDir()
	vars := map[string]string{"home": filepath.Join(dir, "home"), "pids": filepath.Join(dir, "pids")}
	if err := os.MkdirAll(vars["pids"], 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = storeStep(t, "stop the host", expand(stopT, vars)) })
	startShell(t, expand(startT, vars))

	loop := startShell(t, expand(loopT, vars))
	if out := s39Step(t, "the second session", expand(secondT, vars)); !strings.Contains(out, "answered") {
		t.Errorf("the second session was not answered:\n%s", out)
	}
	if loop.exited() {
		t.Error("the loop's turn ended before the second session was answered; the host's responsiveness is unproven")
	}
	loop.wait(t)
	m := storeSessionLine.FindStringSubmatch(loop.out)
	if m == nil {
		t.Fatalf("the looping turn printed no session=<id>:\n%s", loop.out)
	}
	recs := tools3Log(t, expand(logT, map[string]string{"home": vars["home"], "session": m[1]}))
	shell := s39Field(loop.out, "shell")
	if n := len(nestedPairs(t, "loop", recs, shell)); n != tools4Limit {
		t.Errorf("%d nested pairs logged, want exactly %d", n, tools4Limit)
	}
	limits := 0
	for _, l := range strings.Split(loop.out, "\n") {
		if strings.TrimSpace(l) == "limit" {
			limits++
		}
	}
	if limits == 0 {
		t.Error("no attempt past the limit was refused with tools/limit")
	}
	var outer []string
	for _, r := range s39Of(recs, "tool/result") {
		var p tools3ResultPayload
		s39Decode(t, r, &p)
		if p.CallID == shell {
			outer = append(outer, r.Payload)
		}
	}
	if len(outer) != 1 || !strings.Contains(outer[0], "tools/timeout") {
		t.Errorf("the shell call's results %v, want one tools/timeout", outer)
	}
	s39NoSurvivors(t, "the loop", expand(psT, vars), killT, vars)
}
