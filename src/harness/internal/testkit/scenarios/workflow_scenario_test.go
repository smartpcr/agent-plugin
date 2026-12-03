//go:build scenario

package scenarios

import (
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// TestRealModelWorkflowLogsEveryMember is the DH-E-PTC-1 scenario
// (docs/harness/areas/ptc-workflow.md; DH-D-PTC-2..5, C129). Authored in
// DH-S-31 (step 31.4) and run in DH-S-32 (step 32.11), on the Linux lane with a
// signed-in route.
//
// Given workspace-write, six known source files and a preset with the workflow
// tool and a subagent provider (the layer), When the model is asked to review
// each file with its own agent and return JSON findings, Then the parent log has
// one workflow call, its workflow/run-start, six member-start/member-end pairs
// with six distinct children, run-end "completed" with cleanup "complete", then
// the call's tool/result; and every client invocation rebuilt from the log
// equals the one sent.
// Cleanup: the launcher stops dsh and deletes the home; the workspace lies under
// t.TempDir(). On failure the export (its path is logged) is kept.
//
// Inputs: DSH_SCENARIO_PTC1_LAYER a layer template over {route} and {workspace}
// that registers that client route, permission workspace-write, the workflow
// tool and a subagent provider; DSH_SCENARIO_<route>_MODEL; and
// DSH_SCENARIO_PTC1_REPLAY the session/query text that rebuilds the client
// invocations (rebuiltInvocations).
//
//dsh:scenario DH-E-PTC-1
func TestRealModelWorkflowLogsEveryMember(t *testing.T) {
	selfCheckInvocationOracle(t)
	layerT := need(t, "DSH_SCENARIO_PTC1_LAYER", "a layer over {route} and {workspace} with workspace-write, workflow and a subagent provider")
	replay := need(t, "DSH_SCENARIO_PTC1_REPLAY", "the session/query text that rebuilds the client invocations")
	bin := dshBinary(t)
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		model := r.model(t)
		ws := t.TempDir()
		files := map[string]string{}
		for i := 1; i <= 6; i++ {
			files[fmt.Sprintf("unit%d.go", i)] = fmt.Sprintf("package units\n\n// Div%d divides; it does not check b.\nfunc Div%d(a, b int) int { return a / b }\n", i, i)
		}
		writeFiles(t, ws, files)
		vars := map[string]string{"workspace": filepath.ToSlash(ws), "route": r.ID}
		h := startSDK(t, bin, nil, []string{"--layer", writeLayer(t, expand(layerT, vars))})
		session := h.createIn(t, &protocol.ModelRoute{Provider: r.ID, Model: model}, ws, "workspace-write")
		h.keepExport(t, session)

		prompt := "Use one workflow: review each of the six files unit1.go to unit6.go in the workspace with its own agent, " +
			"one agent per file, and return the findings as one JSON array of {\"file\",\"finding\"} objects."
		run := h.awaitRun(t, session, h.prompt(t, session, prompt), 30*time.Minute)
		all := h.history(t, session)
		logInvocations(t, all)
		evs := inRun(all, run.FirstSeq, run.LastSeq)
		assertWorkflowLogged(t, evs, 6)
		assertInvocationsRebuilt(t, h, session, replay, ofType(all, "assistant/message", "assistant/attempt"), r)
	})
}

// assertWorkflowLogged checks evs for one workflow call bracketing its run:
// run-start, members distinct pairs, run-end completed with a complete cleanup,
// then the call's tool/result.
func assertWorkflowLogged(t *testing.T, evs []protocol.Event, members int) {
	t.Helper()
	var call *toolOutcome
	for _, o := range toolOutcomes(t, evs) {
		if o.Name == "workflow" {
			if call != nil {
				t.Fatalf("two workflow calls: %s and %s", call.ID, o.ID)
			}
			call = o
		}
	}
	if call == nil {
		t.Fatal("the turn made no workflow call")
	}
	type member struct {
		Seq     int    `json:"seq"`
		Child   string `json:"child"`
		Outcome string `json:"outcome"`
	}
	var runStart, runEnd int64
	starts, ends := map[int]int64{}, map[int]int64{}
	children := map[string]bool{}
	for _, e := range evs {
		switch e.Type {
		case "workflow/run-start":
			var p struct {
				HostingCall string `json:"hostingCall"`
			}
			decode(t, e, &p)
			if runStart != 0 || p.HostingCall != call.ID {
				t.Fatalf("run-start %d for call %q (want one, for %s)", e.Seq, p.HostingCall, call.ID)
			}
			runStart = e.Seq
		case "workflow/member-start", "workflow/member-end":
			var p struct {
				Member member `json:"member"`
			}
			decode(t, e, &p)
			if e.Type == "workflow/member-start" {
				starts[p.Member.Seq] = e.Seq
				children[p.Member.Child] = true
			} else {
				ends[p.Member.Seq] = e.Seq
				t.Logf("evidence: member %d (child %s) ended %s", p.Member.Seq, p.Member.Child, p.Member.Outcome)
			}
		case "workflow/run-end":
			var p struct {
				Stop    string `json:"stop"`
				Cleanup struct {
					State     string   `json:"state"`
					Survivors []string `json:"survivors"`
				} `json:"cleanup"`
			}
			decode(t, e, &p)
			if p.Stop != "completed" || p.Cleanup.State != "complete" {
				t.Fatalf("run-end %d: stop %q, cleanup %q %v; want completed, complete", e.Seq, p.Stop, p.Cleanup.State, p.Cleanup.Survivors)
			}
			runEnd = e.Seq
		}
	}
	if runStart == 0 || runEnd == 0 || !(call.Call < runStart && runEnd < call.Result) {
		t.Fatalf("workflow call %d..%d, run-start %d, run-end %d: want the run inside the call", call.Call, call.Result, runStart, runEnd)
	}
	delete(children, "")
	if len(starts) != members || len(ends) != members || len(children) != members {
		t.Fatalf("%d member-start, %d member-end, %d distinct children; want %d each", len(starts), len(ends), len(children), members)
	}
	for seq, at := range starts {
		if end, ok := ends[seq]; !ok || !(runStart < at && at < end && end < runEnd) {
			t.Fatalf("member %d: start %d, end %d; want both inside run %d..%d, start first", seq, at, end, runStart, runEnd)
		}
	}
}

// TestScriptCallingModeLoopsFromOneScript is the DH-E-PTC-5 scenario
// (docs/harness/areas/ptc-workflow.md; DH-D-PTC-1, C111). Authored in DH-S-31
// and run in DH-S-32 (step 32.5) on the Linux lane.
//
// Given the program.mode component, a shell tool and forty files of which
// thirteen contain a marker, When the model is asked for the count "using one
// script", Then one shell call uses "dsh tool call", each nested call is a
// tool/nested-call and tool/nested-result pair under it in the log, and the
// answer is correct; But with the component unmounted the same prompt yields no
// token and no nested call: no tool/nested-call and no tool/endpoint-call.
// Cleanup: as DH-E-PTC-1.
//
// Inputs: DSH_SCENARIO_PTC5_LAYER (program.mode mounted) and
// DSH_SCENARIO_PTC5_BARE_LAYER (the same without program.mode), layer
// templates over {route} and {workspace} with a shell tool; and
// DSH_SCENARIO_<route>_MODEL.
//
//dsh:scenario DH-E-PTC-5
func TestScriptCallingModeLoopsFromOneScript(t *testing.T) {
	selfCheckCountOracle(t)
	mounted := need(t, "DSH_SCENARIO_PTC5_LAYER", "a layer over {route} and {workspace} with program.mode and a shell tool")
	bare := need(t, "DSH_SCENARIO_PTC5_BARE_LAYER", "the PTC5 layer without program.mode")
	bin := dshBinary(t)
	const marked, total = 13, 40
	prompt := "Count how many of the files f01.txt to f40.txt in the workspace contain the word PTCMARK, " +
		"using one script: one shell command that reads them with dsh tool call. Answer with the count as digits."
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		for _, leg := range []struct {
			name, layer string
			mounted     bool
		}{{"mounted", mounted, true}, {"unmounted", bare, false}} {
			t.Run(leg.name, func(t *testing.T) {
				ws := t.TempDir()
				files := map[string]string{}
				for i := 1; i <= total; i++ {
					text := fmt.Sprintf("file %d of the count\n", i)
					if i%3 == 0 && i <= 3*marked {
						text += "PTCMARK\n"
					}
					files[fmt.Sprintf("f%02d.txt", i)] = text
				}
				writeFiles(t, ws, files)
				vars := map[string]string{"workspace": filepath.ToSlash(ws), "route": r.ID}
				h := startSDK(t, bin, nil, []string{"--layer", writeLayer(t, expand(leg.layer, vars))})
				session := h.createIn(t, &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}, ws, "workspace-write")
				h.keepExport(t, session)
				evs := h.runPrompt(t, session, prompt, 20*time.Minute)

				nested := ofType(evs, "tool/nested-call", "tool/nested-result", "tool/endpoint-call")
				if !leg.mounted {
					if len(nested) > 0 {
						t.Fatalf("unmounted, the turn made %d nested-call events; want none (no token)", len(nested))
					}
					return
				}
				var shell *toolOutcome
				for _, o := range toolOutcomes(t, evs) {
					if (o.Name == "bash" || o.Name == "pwsh") && bytes.Contains(o.Args, []byte("dsh tool call")) {
						if shell != nil {
							t.Fatalf("two shell calls use dsh tool call: %s and %s", shell.ID, o.ID)
						}
						shell = o
					}
				}
				if shell == nil {
					t.Fatal(`no shell call uses "dsh tool call"`)
				}
				assertNestedPaired(t, ofType(evs, "tool/nested-call", "tool/nested-result"), shell)
				answer := lastAssistantText(t, evs)
				if n, ok := countAnswer(answer); !ok || n != marked {
					t.Fatalf("the final answer %q does not give the count %d", answer, marked)
				}
				t.Logf("evidence: final answer %q", answer)
			})
		}
	})
}

// countAnswer is the count the final answer text gives, and false unless
// exactly one of its tokens holds a digit and that token is the count written
// as plain digits. A token keeps any sign, decimal point or letters around its
// digits, so "-13", "+13", "13.5" and "f13.txt" are not the count 13; an answer
// that also names a file number or a total is ambiguous, and the prompt asks
// for the count as digits. Only spaces and markup separate tokens, and a
// sentence's closing "." or "," is dropped.
func countAnswer(text string) (int, bool) {
	tokens := strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("*_`\"'()[]{}:;!?", r)
	})
	var answer string
	found := 0
	for _, tok := range tokens {
		if strings.ContainsFunc(tok, unicode.IsDigit) {
			found++
			answer = strings.TrimRight(tok, ".,")
		}
	}
	if found != 1 || answer == "" || strings.ContainsFunc(answer, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, false
	}
	n, err := strconv.Atoi(answer)
	return n, err == nil
}

// selfCheckCountOracle runs countAnswer on known answers, so a broken oracle
// fails before any model call.
func selfCheckCountOracle(t *testing.T) {
	t.Helper()
	for text, want := range map[string]int{"13": 13, "13\n": 13, "The count is 13.": 13, "**13**": 13, "013": 13, "130": 130, "`13`": 13} {
		if n, ok := countAnswer(text); !ok || n != want {
			t.Fatalf("self-check: countAnswer(%q) = %d, %v; want %d", text, n, ok, want)
		}
	}
	for _, text := range []string{"", "thirteen", "1 3", "13 or 14", "13 of the 40 files",
		"I read f13.txt", "f01.txt to f40.txt", "13a", "-13", "-013", "The count is -13.", "+13", "\u221213", "\u201313",
		"13.5", "13.0", "1,3", "#13", "13-14", "13/40"} {
		if n, ok := countAnswer(text); ok {
			t.Fatalf("self-check: countAnswer(%q) = %d; want no count", text, n)
		}
	}
}

// assertNestedPaired checks that the nested calls are under the shell call,
// each started once and settled once after it, inside the shell call.
func assertNestedPaired(t *testing.T, evs []protocol.Event, shell *toolOutcome) {
	t.Helper()
	calls, results := map[string]int64{}, map[string]int64{}
	for _, e := range evs {
		var p struct {
			CallID string `json:"call_id"`
			Parent string `json:"parent"`
		}
		decode(t, e, &p)
		if p.Parent != shell.ID || e.Seq < shell.Call || e.Seq > shell.Result {
			t.Fatalf("%s %d (call %s, parent %s) is not inside shell call %s %d..%d", e.Type, e.Seq, p.CallID, p.Parent, shell.ID, shell.Call, shell.Result)
		}
		into := calls
		if e.Type == "tool/nested-result" {
			into = results
			if _, ok := calls[p.CallID]; !ok {
				t.Fatalf("tool/nested-result %d before its tool/nested-call %s", e.Seq, p.CallID)
			}
		}
		if _, dup := into[p.CallID]; dup {
			t.Fatalf("call %s has two %s", p.CallID, e.Type)
		}
		into[p.CallID] = e.Seq
	}
	if len(calls) == 0 || len(calls) != len(results) {
		t.Fatalf("%d nested calls, %d results; want at least one, each settled", len(calls), len(results))
	}
	ids := make([]string, 0, len(calls))
	for id := range calls {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	t.Logf("evidence: shell call %s made %d nested calls: %s", shell.ID, len(ids), strings.Join(ids, ", "))
}
