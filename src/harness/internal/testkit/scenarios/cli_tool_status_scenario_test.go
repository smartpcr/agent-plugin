//go:build scenario

package scenarios

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestScriptsSeeDocumentedToolStatuses: real shell scripts see the documented
// statuses from `dsh tool` (areas/app-cli.md DH-E-CLI-3; DH-D-CLI-6, DH-D-CLI-3).
// Executed in DH-S-39 (step 39.7) on every non-macOS backend with the user's
// signed-in model (claude-session); authored in DH-S-39.
//
// Given the machines and model of DH-E-CLI-2 and script calling enabled, when the
// model is prompted to run a script (bash on Linux, PowerShell on Windows) that
// calls a file-reading tool with --arg and picks one field with --pick, calls a
// tool policy denies and calls an unknown tool, printing each status, and
// separately a person runs `dsh tool call` and `dsh tool list` in an ordinary
// shell, then the script prints statuses 0, 3 and 5 in that order and the picked
// field as raw text; the log holds one nested call per `call`, the denied one with
// its denial; the person's shell gets status 4 from both and no connection is
// attempted.
//
// Inputs: DSH_SCENARIO_CLI3_RUN over {home} and {work} runs the prompted turn and
// prints "session=<id>", "shell=<shell call id>", one "status=<n>" per call in
// order and "picked=<field>"; DSH_SCENARIO_CLI3_PICK is the field's expected raw
// text; DSH_SCENARIO_CLI3_LOG prints {session}'s log; DSH_SCENARIO_CLI3_PERSON over
// {home} runs both commands in a plain shell and prints "call=<status>",
// "list=<status>" and "connections=<count of connection attempts observed>".
//
//dsh:scenario DH-E-CLI-3
func TestScriptsSeeDocumentedToolStatuses(t *testing.T) {
	runT := need(t, "DSH_SCENARIO_CLI3_RUN", "command running the prompted script turn")
	pick := need(t, "DSH_SCENARIO_CLI3_PICK", "the picked field's expected raw text")
	logT := need(t, "DSH_SCENARIO_CLI3_LOG", "command printing {session}'s log as JSON lines")
	personT := need(t, "DSH_SCENARIO_CLI3_PERSON", "command running dsh tool call and list in a plain shell")
	dir := t.TempDir()
	vars := map[string]string{"home": filepath.Join(dir, "home"), "work": t.TempDir()}

	id, out := s39Session(t, "the prompted script turn", expand(runT, vars))
	var statuses []string
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), "status="); ok {
			statuses = append(statuses, s)
		}
	}
	if strings.Join(statuses, ",") != "0,3,5" {
		t.Errorf("the script printed statuses %v, want 0, 3 and 5 in that order", statuses)
	}
	if got := s39Field(out, "picked"); got != pick {
		t.Errorf("the picked field is %q, want the raw text %q", got, pick)
	}
	vars["session"] = id
	recs := tools3Log(t, expand(logT, vars))
	if n := len(nestedPairs(t, "script", recs, s39Field(out, "shell"))); n != 3 {
		t.Errorf("%d nested calls logged, want one per `dsh tool call` (3)", n)
	}
	denials := 0
	for _, r := range s39Of(recs, "tool/nested-result") {
		if strings.Contains(r.Payload, "denied") {
			denials++
		}
	}
	if denials != 1 {
		t.Errorf("%d nested results carry a denial, want the denied call's one", denials)
	}

	person := s39Step(t, "the person's shell", expand(personT, vars))
	for _, k := range []string{"call", "list"} {
		if s := s39Field(person, k); s != "4" {
			t.Errorf("dsh tool %s outside a shell call exited %q, want 4", k, s)
		}
	}
	if c := s39Field(person, "connections"); c != "0" {
		t.Errorf("dsh tool outside a shell call attempted %q connections, want 0", c)
	}
}
