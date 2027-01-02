package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
)

// With no service provided, batch 50.9 starts nothing: DH-E-STORE-4 is open by the
// credential policy, not dropped, and each other ID is dropped naming its service. A
// set input starts its scenario, which preflights the service itself.
func TestGuardedBatch509Provided(t *testing.T) {
	b := guarded.Batches["50.9"]
	for _, tc := range []struct {
		name string
		set  []string
		run  []string
		log  []string
		rows map[string]string
	}{
		{"unset", nil, nil, []string{
			"service:tls-proxy: " + guarded.TLSProxyInput + " is unset",
			"service:vendor-upload-endpoint: " + guarded.VendorUploadInput + " is unset",
			"service:published-release: " + guarded.UpdateFeedInput + " is unset",
			"service:second-machine-browser: " + guarded.SecondBrowserInput + " is unset",
			"DH-E-VIEW-4 is dropped: not provided: tls-proxy, vendor-upload-endpoint",
			"DH-E-WEBAPP-3 is dropped: not provided: published-release, second-machine-browser",
		}, map[string]string{
			"DH-E-STORE-3":  "dropped (environment unavailable: upstream-sessions)",
			"DH-E-STORE-4":  "open (credential policy)",
			"DH-E-VIEW-4":   "dropped (environment unavailable: tls-proxy)",
			"DH-E-WEBAPP-3": "dropped (environment unavailable: published-release)",
		}},
		{"sessions and half of the others", []string{guarded.UpstreamSessionsInput, guarded.TLSProxyInput, guarded.UpdateFeedInput}, []string{"DH-E-STORE-3"}, []string{
			"service:upstream-sessions: " + guarded.UpstreamSessionsInput + " is set; DH-E-STORE-3 preflight it",
			"service:tls-proxy: " + guarded.TLSProxyInput + " is set; no scenario that needs it starts",
			"DH-E-VIEW-4 is dropped: not provided: vendor-upload-endpoint",
			"DH-E-WEBAPP-3 is dropped: not provided: second-machine-browser",
		}, map[string]string{
			"DH-E-STORE-4":  "open (credential policy)",
			"DH-E-VIEW-4":   "dropped (environment unavailable: vendor-upload-endpoint)",
			"DH-E-WEBAPP-3": "dropped (environment unavailable: second-machine-browser)",
		}},
	} {
		g := &guardedRun{story: closure.M5Story, stage: "DH-S-50", lane: guarded.WSL, batch: &b, commit: "0123456789", record: "r.txt", kind: closure.RunKindRehearsal}
		var w bytes.Buffer
		run, err := g.startable(t.Context(), b.IDs, func(n string) (string, bool) {
			return strings.Repeat("secret-value", strings.Count(strings.Join(tc.set, " "), n)), true
		}, &w)
		if err != nil || !slices.Equal(run, tc.run) || strings.Contains(w.String(), "secret-value") {
			t.Errorf("%s: runs %v (%v), want %v\n%s", tc.name, run, err, tc.run, w.String())
		}
		for _, l := range tc.log {
			if !strings.Contains(w.String(), "preflight: "+l) {
				t.Errorf("%s: the log lacks %q:\n%s", tc.name, l, w.String())
			}
		}
		for _, n := range []string{guarded.UpstreamSessionsInput, guarded.VendorUploadInput, guarded.TLSProxyInput, guarded.SecondBrowserInput, guarded.UpdateFeedInput} {
			if set := strings.Contains(w.String(), n+" is set"); set != slices.Contains(tc.set, n) {
				t.Errorf("%s: the log says %s is set: %v\n%s", tc.name, n, set, w.String())
			}
		}
		w.Reset()
		g.rows(&w, nil, nil)
		for id, result := range tc.rows {
			artifacts := "r.txt"
			if strings.HasPrefix(result, "dropped") {
				artifacts = "[preflight record](r.txt#preflight)"
			}
			if want := "row: | " + id + " | 50.9 | " + guarded.WSL.Variant() + " | guarded | " + b.Environment + " | 0123456 | " + result + " | " + artifacts + " |  | none | wsl | rehearsal | r.txt |\n"; !strings.Contains(w.String(), want) {
				t.Errorf("%s: rows:\n%s\nwant %s", tc.name, w.String(), want)
			}
		}
	}
	// 50.9u's rows are of step 50.9, its macOS row on the macos lane.
	u := guarded.Batches["50.9u"]
	var w bytes.Buffer
	(&guardedRun{story: closure.M5Story, stage: "DH-S-50", lane: guarded.Windows, batch: &u, commit: "0123456", record: "r.txt", kind: closure.RunKindCounted}).rows(&w, nil, nil)
	if want := "row: | DH-E-ELECTRONUPDATER-2 | 50.9 | macOS | guarded |  |  | not run (macos-return-stage) | r.txt |  | none | macos | counted | r.txt |\n"; w.String() != want {
		t.Errorf("50.9u rows:\n%s\nwant %s", w.String(), want)
	}
	// A failed scenario's row uses the M5 outcome vocabulary and a class the lint takes.
	w.Reset()
	g := &guardedRun{story: closure.M5Story, stage: "DH-S-50", lane: guarded.Windows, batch: &u, commit: "0123456", record: "r.txt", kind: closure.RunKindRehearsal}
	g.plan.Scenarios = []acceptance.Scenario{{ID: "DH-E-ELECTRONUPDATER-2", Test: "TestIt"}}
	g.rows(&w, map[string]string{"DH-E-ELECTRONUPDATER-2": "failed"}, []string{"TestIt: versions: N 0.5.0"})
	if want := "| 0123456 | fail | r.txt | N 0.5.0 | none (keyless) | windows | rehearsal | r.txt |\n"; !strings.Contains(w.String(), want) {
		t.Errorf("a failed updater row:\n%s\nwant %s", w.String(), want)
	}
}

// The rows of a run whose services nobody provided, copied as printed into a counted
// record, complete step 50.9: each dropped row links its preflight, and each updater
// row names its lane's runner record.
func TestGuardedDroppedRowsCloseTheBatch(t *testing.T) {
	var table strings.Builder
	table.WriteString("# DH-S-50\n\nClosure status: open\nRun kind: counted\n\n" + closure.ScenariosHeading + "\n\n" +
		"| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class | Lane | Run kind | Record |\n|" + strings.Repeat(" --- |", 13) + "\n")
	for _, r := range []struct {
		batch, file string
		lane        guarded.Lane
	}{{"50.9", "DH-S-50-guarded-wsl-0123456.txt", guarded.WSL}, {"50.9u", "DH-S-50-guarded-50.9u-wsl-0123456.txt", guarded.WSL}, {"50.9u", "DH-S-50-guarded-50.9u-windows-0123456.txt", guarded.Windows}} {
		b := guarded.Batches[r.batch]
		g := &guardedRun{story: closure.M5Story, stage: "DH-S-50", lane: r.lane, batch: &b, commit: "0123456789", record: closure.M5RunsDir + "/" + r.file, kind: closure.RunKindCounted}
		if run, err := g.startable(t.Context(), b.IDs, func(string) (string, bool) { return "", false }, io.Discard); err != nil || len(run) > 0 {
			t.Fatalf("%s starts %v (%v)", r.batch, run, err)
		}
		var w bytes.Buffer
		g.rows(&w, nil, nil)
		if link := "[preflight record](runs/" + r.file + "#preflight)"; !strings.Contains(w.String(), link) {
			t.Errorf("%s rows lack %s:\n%s", r.batch, link, w.String())
		}
		table.WriteString(strings.ReplaceAll(w.String(), "row: ", ""))
	}
	judge := func(text string) (closure.BatchState, []string) {
		rec, err := closure.ParseRecord("DH-S-50.md", strings.NewReader(text))
		if err != nil {
			t.Fatal(err)
		}
		return closure.GuardedBatchState(closure.M5GuardedBatches["50.9"], rec, true)
	}
	if st, why := judge(table.String()); st != closure.BatchComplete {
		t.Errorf("the printed rows: %s %q\n%s", st, why, table.String())
	}
	if st, _ := judge(strings.ReplaceAll(table.String(), "#preflight", "")); st != closure.BatchIncomplete {
		t.Errorf("rows without their preflight link: %s, want incomplete", st)
	}
}

// A scenario that ends in its preflight keeps that outcome from its report row to
// the stage record, with the preflight linked: a failed check names its service and
// leaves the batch open, an environment that was not there is an exclusion.
func TestGuardedPreflightOutcomeReachesTheRecord(t *testing.T) {
	const file = "DH-S-50-guarded-wsl-0123456.txt"
	link := "[preflight record](runs/" + file + "#preflight)"
	for _, tc := range []struct {
		name, result, reason string
		row, artifacts       string
		state                closure.BatchState
		why                  string
	}{
		{"failed check", "failed", "fail (preflight: upstream-sessions); preflight record: no header", "fail (preflight: upstream-sessions)", link, closure.BatchIncomplete, "upstream-sessions missing"},
		{"not obtained", "failed", "dropped (environment unavailable: upstream-sessions); preflight record: unset", "dropped (environment unavailable: upstream-sessions)", link, closure.BatchComplete, ""},
		{"a Then", "failed", "the dry run changed the home", "fail", closure.M5RunsDir + "/" + file, closure.BatchIncomplete, `result "fail"`},
		{"no preflight record", "failed", "dropped (environment unavailable: x) is what it logged", "fail", closure.M5RunsDir + "/" + file, closure.BatchIncomplete, `result "fail"`},
		{"passed", "passed", "fail (preflight: x); preflight record: y", "passed", closure.M5RunsDir + "/" + file, closure.BatchComplete, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "report.jsonl")
			if err := os.WriteFile(report, []byte(fmt.Sprintf(`{"kind":"scenario","id":"DH-E-STORE-3","result":%q,"reason":%q}`+"\n", tc.result, tc.reason)), 0o600); err != nil {
				t.Fatal(err)
			}
			b := guarded.Batches["50.9"]
			g := &guardedRun{story: closure.M5Story, stage: "DH-S-50", lane: guarded.WSL, batch: &b, commit: "0123456789", record: closure.M5RunsDir + "/" + file, kind: closure.RunKindCounted}
			g.plan.Scenarios = []acceptance.Scenario{{ID: "DH-E-STORE-3", Test: "TestIt"}}
			var w bytes.Buffer
			g.rows(&w, reportResults(report), []string{"TestIt: versions: dsh 1"})
			rec, err := closure.ParseRecord("DH-S-50.md", strings.NewReader("# DH-S-50\n\nClosure status: open\nRun kind: counted\n\n"+closure.ScenariosHeading+"\n\n"+
				"| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class | Lane | Run kind | Record |\n|"+strings.Repeat(" --- |", 13)+"\n"+strings.ReplaceAll(w.String(), "row: ", "")))
			if err != nil || len(rec.Scenarios.Rows) != 1 {
				t.Fatalf("the printed row does not parse (%v):\n%s", err, w.String())
			}
			if r := rec.Scenarios.Rows[0]; r.Get("result") != tc.row || r.Get("artifacts") != tc.artifacts {
				t.Errorf("result %q with %q, want %q with %q", r.Get("result"), r.Get("artifacts"), tc.row, tc.artifacts)
			}
			st, why := closure.GuardedBatchState(closure.GuardedBatch{Step: "50.9", Scenarios: []string{"DH-E-STORE-3"}}, rec, true)
			if st != tc.state || !strings.Contains(strings.Join(why, "\n"), tc.why) {
				t.Errorf("the batch is %s %q, want %s naming %q", st, why, tc.state, tc.why)
			}
		})
	}
}

// Each scenario of step 50.9 logs every listing its batch asks for under the
// batch's own label: its log calls, read from its source and printed as `go test`
// prints them, leave the runner no listing to miss.
func TestGuardedBatch509ScenariosLogTheirListings(t *testing.T) {
	for _, name := range []string{"50.9", "50.9u"} {
		b := guarded.Batches[name]
		for id := range b.Listings {
			s, out := scenarioLog(t, id)
			g := &guardedRun{batch: &b, plan: acceptance.Plan{Scenarios: []acceptance.Scenario{s}}}
			if err := g.listings(evidenceLines(out)); err != nil {
				t.Errorf("%v; it logs:\n%s", err, out)
			}
		}
	}
}

// scenarioLog finds scenario id and returns what its test's log calls print, read
// from its source, as `go test` prints it with a 1 in the place of each value.
func scenarioLog(t *testing.T, id string) (acceptance.Scenario, string) {
	t.Helper()
	root := filepath.Join("..", "..")
	scenarios, err := acceptance.ScanScenarios(root, []string{filepath.Join(root, "src", "harness", "internal", "testkit", "scenarios")})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(scenarios, func(s acceptance.Scenario) bool { return s.ID == id })
	if i < 0 {
		t.Fatalf("%s has no scenario test", id)
	}
	s := scenarios[i]
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, filepath.FromSlash(s.File)), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	verb := regexp.MustCompile(`%[+#]?[a-z]`)
	out := "=== RUN   " + s.Test + "\n"
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); !ok || fn.Name.Name != s.Test {
			continue
		}
		ast.Inspect(d, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			fun, ok := call.Fun.(*ast.SelectorExpr)
			format, lit := call.Args[0].(*ast.BasicLit)
			if !ok || !lit || fun.Sel.Name != "Logf" {
				return true
			}
			if text, err := strconv.Unquote(format.Value); err == nil {
				out += "    scenario_test.go:1: " + verb.ReplaceAllString(text, "1") + "\n"
			}
			return true
		})
	}
	return s, out
}

// The scenario of step 56.10 has one log call for each listing of its batch, under the
// batch's own label; the one of an import home runs once for each. The values a real run logs are held together by the batch's golden.
func TestGuardedBatch5610ScenarioLogsItsListings(t *testing.T) {
	const id = "DH-E-XINSPECT-4"
	_, out := scenarioLog(t, id)
	for _, label := range guarded.Batches["56.10"].Listings[id] {
		if n := strings.Count(out, ": evidence: "+label+": "); n != 1 {
			t.Errorf("%s logs %q %d times, want once", id, label, n)
		}
	}
}

// Batch 56.10 ends "fail (preflight: model-route-claude-code)" when its route is signed
// out, cannot be asked, or does not answer a prompt (P-284 (7)): the record has the row,
// linked to its preflight, and the scenario, which starts every import host, never runs.
func TestGuardedBatch5610RouteFailsItsPreflight(t *testing.T) {
	const id = "DH-E-XINSPECT-4"
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := scenarioLog(t, id)
	b := guarded.Batches["56.10"]
	signedIn := acceptance.SignInStatus{SignedIn: true, Command: "claude auth status", Detail: "signed in"}
	for name, tc := range map[string]struct {
		status   acceptance.SignInStatus
		probeErr error
		out      string // what the route preflight prints
		fails    string // the gate that fails, "" for none
	}{
		"signed out":     {status: acceptance.SignInStatus{Command: "claude auth status", Detail: "not signed in"}, fails: "inputs"},
		"no client":      {probeErr: errors.New("claude is not installed"), fails: "inputs"},
		"no answer":      {status: signedIn, out: "--- FAIL: TestSignedInRoutePreflight (1.00s)\nFAIL\n", fails: "preflight"},
		"answer skipped": {status: signedIn, out: "--- SKIP: TestSignedInRoutePreflight (0.00s)\nPASS\n", fails: "preflight"},
		"answered":       {status: signedIn, out: "--- PASS: TestSignedInRoutePreflight (1.00s)\nPASS\n"},
	} {
		t.Run(name, func(t *testing.T) {
			c := &Config{Root: root, Modules: []string{filepath.Join(root, "src", "harness")}, Go: "go"}
			for _, n := range []string{guarded.VendorChatExportInput, "DSH_BROWSER", "DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_PREFLIGHT_PROMPT"} {
				c.Environ = append(c.Environ, n+"=set")
			}
			var ran []string
			g := &guardedRun{story: closure.M5Story, stage: b.Stage, batch: &b, lane: guarded.WSL, commit: "abcdef0123", scratch: t.TempDir(), bin: "/scratch/dsh",
				kind: "rehearsal", record: closure.M5RunsDir + "/r.txt", plan: acceptance.Plan{Scenarios: []acceptance.Scenario{s}},
				probe: func(context.Context, acceptance.Credential) (acceptance.SignInStatus, error) {
					return tc.status, tc.probeErr
				},
				goTest: func(_ context.Context, _ *Config, _ string, _, args []string, _ io.Writer) (string, error) {
					ran = append(ran, args[slices.Index(args, "-run")+1])
					if strings.Contains(tc.out, "FAIL") {
						return tc.out, errors.New("exit status 1")
					}
					return tc.out, nil
				}}
			var gates []Gate
			for _, gate := range g.gates(c) {
				if slices.Contains([]string{"inputs", "preflight", "scenarios"}, gate.Name) && (tc.fails != "" || gate.Name != "scenarios") {
					gates = append(gates, gate)
				}
			}
			var buf bytes.Buffer
			results := Run(context.Background(), &buf, gates)
			last := results[len(results)-1]
			if tc.fails == "" {
				if !last.Passed() || strings.Contains(buf.String(), "row: ") {
					t.Errorf("the route answered, and the run prints a row or fails:\n%s", buf.String())
				}
				return
			}
			if last.Passed() || last.Name != tc.fails || slices.ContainsFunc(ran, func(p string) bool { return p != "^"+guarded.PreflightTest+"$" }) {
				t.Errorf("the run ended at %s and ran %q, want the %s gate to fail and no scenario:\n%s", last.Name, ran, tc.fails, buf.String())
			}
			want := "row: | " + id + " | 56.10 | Linux (WSL) | guarded | " + b.Environment + " | abcdef0 | fail (preflight: model-route-claude-code) | [preflight record](runs/r.txt#preflight) |  | none | wsl | rehearsal | " + g.record + " |"
			if strings.Count(buf.String(), "row: ") != 1 || !strings.Contains(buf.String(), want) {
				t.Errorf("the run prints no single row\n%s\n%s", want, buf.String())
			}
		})
	}
}
