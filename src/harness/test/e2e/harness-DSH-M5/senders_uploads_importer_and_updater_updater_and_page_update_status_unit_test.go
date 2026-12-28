//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// upsCase is a good text with one part replaced, and whether the judge must take it.
type upsCase struct {
	old, new string
	ok       bool
}

func (c upsCase) of(t *testing.T, good string) string {
	t.Helper()
	if c.old != "" && !strings.Contains(good, c.old) {
		t.Fatalf("the good text has no %q", c.old)
	}
	return strings.Replace(good, c.old, c.new, 1)
}

func TestUpsHistory(t *testing.T) {
	const good = `{"total_count":2,"workflow_runs":[{"id":1,"head_sha":"a","status":"completed","event":"workflow_dispatch","run_attempt":1}]}
{"total_count":2,"workflow_runs":[{"id":2,"head_sha":"b","status":"completed","event":"workflow_dispatch","run_attempt":1}]}`
	for name, c := range map[string]upsCase{
		"two pages":          {ok: true},
		"a run is missing":   {`:2,`, `:3,`, false},
		"a run twice":        {`"id":2`, `"id":1`, false},
		"a second attempt":   {`"run_attempt":1`, `"run_attempt":2`, false},
		"still running":      {`"completed"`, `"in_progress"`, false},
		"not dispatched":     {`"workflow_dispatch"`, `"push"`, false},
		"a page that is cut": {`]}`, ``, false},
	} {
		_, err := upsHistory(c.of(t, good))
		wctVerdict(t, name, err, c.ok)
	}
	_, err := upsHistory("")
	wctVerdict(t, "no page", err, false)

	const jobs = `{"headSha":"a","jobs":[{"name":"signed swap (windows-latest)","steps":[{"name":"` + upsCheckout + `","conclusion":"success"},{"name":"` + upsSwap + `","conclusion":"failure"}]}]}`
	for name, c := range map[string]upsCase{
		"both steps":     {ok: true},
		"another head":   {`"headSha":"a"`, `"headSha":"b"`, false},
		"another runner": {`windows-latest`, `ubuntu-latest`, false},
		"no signed swap": {upsSwap, "Set up job", false},
	} {
		r := upsDispatch{ID: 1, Head: "a"}
		wctVerdict(t, name, r.steps(c.of(t, jobs)), c.ok)
		if c.ok && (r.checkout != "success" || r.swap != "failure") {
			t.Errorf("the conclusions are %+v", r)
		}
	}
}

func TestUpsAttempts(t *testing.T) {
	d, old, bad := strings.Repeat("d", 40), strings.Repeat("a", 40), strings.Repeat("b", 40)
	runs := []upsDispatch{{ID: 1, Head: d, checkout: "success", swap: "success"}, {ID: 2, Head: old, checkout: "success", swap: "success"},
		{ID: 3, Head: bad, checkout: "success", swap: "failure"}}
	qualify := map[int64]string{1: d}
	good := "On `" + d + "`: run 1, attempt 1, passed. `" + upsCheckout + "`: `success`. `" + upsSwap + "`: `success`.\n" +
		"| 2 | J `" + old + "`, on `" + bad + "` | `success` | `success` | x |\n\n#### Failed attempts\n\n| 3 | `" + bad + "` | success | failure | y |\n"
	for name, c := range map[string]upsCase{
		"every run":                 {ok: true},
		"an omitted passing run":    {"| 2 |", "| - |", false},
		"an omitted failure":        {"| 3 |", "| - |", false},
		"a failure called a pass":   {"| success | failure |", "| success | success |", false},
		"a failure among the rest":  {"\n#### Failed attempts\n", "\n#### Failed attempts\n| 2 | `" + old + "` | success | success |\n", false},
		"another head":              {"J `" + old, "J `" + d, false},
		"a run GitHub has not":      {"| 3 |", "| 4 | `" + bad + "` | success | failure | y |\n| 3 |", false},
		"the qualifying run failed": {"`" + upsSwap + "`: `success`", "`" + upsSwap + "`: `failure`", false},
	} {
		wctVerdict(t, name, upsAttempts(c.of(t, good), runs, qualify), c.ok)
	}
	wctVerdict(t, "a qualifying run is not in the history", upsAttempts(good, runs[1:], qualify), false)

	wctVerdict(t, "the qualifying run cited", upsNotCited([]string{"run 1 on " + d}, runs, qualify), true)
	wctVerdict(t, "a failed run cited", upsNotCited([]string{"see run 3"}, runs, qualify), false)
	wctVerdict(t, "a superseded commit cited", upsNotCited([]string{"| " + old[:8] + " | manual |"}, runs, qualify), false)

	line := fmt.Sprintf("- Workflow file at dispatch (P-201 (7)): run 1, head %s, main %s, blob %s\n", d, old, bad)
	w, blob, err := upsAtDispatch(line, 1, d)
	wctVerdict(t, "the dispatch line", err, true)
	if w != old || blob != bad {
		t.Errorf("W is %s and the blob %s", w, blob)
	}
	_, _, err = upsAtDispatch(line, 1, old)
	wctVerdict(t, "the dispatch line of another commit", err, false)
}

func TestUpsRecordsAndRows(t *testing.T) {
	d := strings.Repeat("d", 40)
	record := "commit: " + d + "\ntree: clean\n--- PASS: " + upsSigned + " (27.57s)\nexit: 0\n"
	for name, c := range map[string]upsCase{
		"passed":         {ok: true},
		"another commit": {d, strings.Repeat("e", 40), false},
		"a dirty tree":   {"clean", "dirty", false},
		"exit 1":         {"exit: 0", "exit: 1", false},
		"skipped":        {"PASS", "SKIP", false},
		"cut short":      {"exit: 0\n", "", false},
	} {
		wctVerdict(t, name, upsRecord(c.of(t, record), d), c.ok)
	}
	rows := "| 50.7 | Signed repeat on Windows | run 77 | me | dddddddd | manual |\n| 50.7 | Repeat on Linux (WSL) at C | x | me | dddddddd | manual |"
	for name, c := range map[string]upsCase{
		"both rows":        {ok: true},
		"another run":      {"77", "78", false},
		"another commit":   {"| dddddddd | manual |\n", "| effb26b5 | manual |\n", false},
		"no WSL row":       {"Repeat on Linux (WSL)", "Repeat on macOS", false},
		"no manual record": {"manual |\n", "pending |\n", false},
	} {
		wctVerdict(t, name, upsCite(ups507(c.of(t, rows)), d, 77), c.ok)
	}
	wctVerdict(t, "the golden's line", upsOneAdded("--- a/f\n+++ b/f\n@@ -1,0 +2 @@\n+x\n", "x"), true)
	wctVerdict(t, "a removed line too", upsOneAdded("--- a/f\n+++ b/f\n-y\n+x\n", "x"), false)
	wctVerdict(t, "no change", upsOneAdded("", "x"), false)
}

func TestUpsMergesAndLaterCommits(t *testing.T) {
	forge := upsCommit{email: "forge-merger@local", parents: []string{"a", "b"}, tree: "t", remade: "t"}
	by := func(f func(*upsCommit)) upsCommit { c := forge; f(&c); return c }
	lane := func(changes ...string) upsCommit { return upsCommit{parents: []string{"a"}, changes: changes} }
	file := upsRunsM1 + "win-" + upsH[:7] + "-20261227T1132Z.txt"
	for name, c := range map[string]struct {
		c  upsCommit
		ok bool
	}{
		"a clean Forge merge":     {forge, true},
		"an agent's merge":        {by(func(c *upsCommit) { c.email = "forge-engineer@local" }), false},
		"resolved by hand":        {by(func(c *upsCommit) { c.remade = "u" }), false},
		"a merge with a conflict": {by(func(c *upsCommit) { c.remade = "" }), false},
		"a lane file":             {lane("A\t"+file, "A\t"+upsRunsM5+"testsign-win-b9096dc-x.txt"), true},
		"an edited lane file":     {lane("M\t" + file), false},
		"another commit's file":   {lane("A\t" + upsRunsM1 + "win-0000000-x.txt"), false},
		"a file in a subfolder":   {lane("A\t" + upsRunsM1 + "win-b9096dc-a/b.txt"), false},
		"code with it":            {lane("A\t"+file, "M\tsrc/harness/main.go"), false},
	} {
		wctVerdict(t, name, upsAllowed(c.c, upsH), c.ok)
	}

	const main = "\tsets := [][]catalog.Item{Boot(), UI()}\n"
	wctVerdict(t, "Update() at the end", upsSets(main, "\tsets := [][]catalog.Item{Boot(), UI(), Update()}\n"), true)
	wctVerdict(t, "one of main's sets is gone", upsSets(main, "\tsets := [][]catalog.Item{Boot(), Update()}\n"), false)
	wctVerdict(t, "an init", upsSets(main, "\tsets := [][]catalog.Item{Boot(), UI(), Update()}\nfunc init() {\n"), false)

	const table = "| Step | Check | Seen | Operator | Commit | Label |\n| --- |\n| 50.3 | a |\n"
	wctVerdict(t, "main's rows and 50.7", upsManualRows(table, table+"| 50.7 | b |\n"), true)
	wctVerdict(t, "a row of main twice", upsManualRows(table, table+"| 50.3 | a |\n| 50.7 | b |\n"), false)
	wctVerdict(t, "50.7 in a second table", upsManualRows(table, table+"\n| 50.7 | b |\n"), false)
	wctVerdict(t, "each report key once", upsReportKeys("\t\"report/a\": X,\n\t\"report/b\": X,\n"), true)
	wctVerdict(t, "a report key twice", upsReportKeys("\t\"report/a\": X,\n\t\"report/a\": X,\n"), false)

	const tests = "func TestA(t *testing.T) {\n\tt.Fatal(1)\n"
	for name, c := range map[string]struct {
		main, now string
		ok        bool
	}{
		"kept":               {"", tests + "\tt.Error(2)\n", true},
		"main's skip":        {"\tt.Skip()\n", tests + "\tt.Skip()\n", true},
		"a new skip":         {"", tests + "\tt.Skip()\n", false},
		"a test is gone":     {"", "func TestB(t *testing.T) {\n\tt.Fatal(1)\n", false},
		"an assertion fewer": {"", "func TestA(t *testing.T) {\n", false},
		"main's hides it":    {"\tt.Error(2)\n", "func TestA(t *testing.T) {\n\tt.Error(2)\n", false},
	} {
		wctVerdict(t, name, upsLoosened("", tests, c.main, c.now), c.ok)
	}
}

func TestUpsFailures(t *testing.T) {
	const cov = "internal/x: 80% < 85% of statements (8 of 10 covered)"
	record := "commit: E\n" + upsModule + "x: 80% < 85% of statements (8 of 10 covered)\n--- FAIL: TestBudgetA (1s)\n--- FAIL: TestSelf (1s)\n" +
		"harness-gate: --keep-going: ran 14 of 14 gates, failed 3: coverage budget self\n"
	section := "- Line 2, `" + cov + "`.\n`TestBudgetA`, lines 3 to 3: `pending (P-153 (2))`\n- `TestSelf`, lines 4 and 4: x\n"
	pass := "--- PASS: TestSelf (1s)\n"
	alone := "run: self TestSelf\ncommit: E\ntree: clean\n" + pass + pass + pass + "exit: 0\n"
	for name, c := range map[string]struct {
		rec, sec, alone upsCase
		changed         string
		ok              bool
	}{
		"every line listed":         {ok: true},
		"an unlisted coverage line": {sec: upsCase{old: "Line 2", new: "Line 9"}},
		"a changed package":         {changed: "x"},
		"a budget with no proof":    {sec: upsCase{old: "pending", new: "passed"}},
		"an unlisted test":          {rec: upsCase{old: "TestSelf", new: "TestOther"}},
		"another gate failed":       {rec: upsCase{old: "failed 3: ", new: "failed 4: test "}},
		"a record of another":       {rec: upsCase{old: "commit: E", new: "commit: F"}},
		"no alone run":              {alone: upsCase{old: "TestSelf", new: "TestOther"}},
		"two passes alone":          {alone: upsCase{old: pass, new: ""}},
		"alone on another commit":   {alone: upsCase{old: "commit: E", new: "commit: F"}},
	} {
		err := upsFailures(c.rec.of(t, record), c.sec.of(t, section), c.alone.of(t, alone), "E", map[string]upsPkg{c.changed: {}})
		wctVerdict(t, name, err, c.ok)
	}
}

// upsProofText is a small block of P-249: cli pinned and below its pin, update without a
// pin, bundles without statements, and one failure of cli that passed alone and again.
func upsProofText(h, base string) string {
	b := upsWSLProof + "\n- H: `" + h + "`\n- Merge base with `origin/main`: `" + base + "`\n### Changed packages\n| Package | Pin |\n| `cli` | 79 |\n| `update` | none |\n| `bundles` | no statements |\n"
	for _, host := range []string{"Windows", "WSL"} {
		own := map[string]string{"Windows": "TestWindowsRefusesTwoUnsignedBuilds", "WSL": "TestARunningHostKeepsItsImageUntilRestarted"}[host]
		b += "### " + host + "\n| *Tests*, run 1 | s | e | 0 | first run | `failing tests: none` |\n" +
			"| *Coverage*, run 1 | s | e | 0 | first run | `failing tests: other: TestX` |\n" +
			"| " + host + " | *Pins*: `cli`, run 1 | s | e | 1 | `failing tests: cli: TestFlaky` |\n" +
			"| " + host + " | *Pins*: `cli`, run 2 | s | e | 0 | `failing tests: none` |\n" +
			"| " + host + " | *Pins*: `cli` on the merge base, run 1 | s | e | 0 | `failing tests: none` |\n" +
			"| `cli` | 77 / 100 | 79 | 76 / 100 |\n\n" +
			"*Pins*: `cli`, run 1, " + host + ":\n\n```text\n1: --- FAIL: TestFlaky (1s)\n2:     flaky_test.go:3: late\n```\n" +
			"The alone run of that test on H, `go test -run \"^TestFlaky$\" ./internal/cli`, exit 0:\n```text\n" + strings.Repeat("1: --- PASS: TestFlaky (1s)\n", 3) + "```\n" +
			"*Tests*, run 1, " + host + ":\n```text\n1: ok  \t" + upsModule + "cli\t1s\n2: ok  \t" + upsModule + "update\t1s\n"
		for _, name := range []string{own, "TestTheBuiltProgramRefusesAnUnverifiedRelease", "TestInstallSwapsOneFile", "TestInstallReadsEachPlatformsArchive",
			"TestChangeTimeIsNotTheSettableTimestamp", "TestArchiveIsZipOnWindowsAndTarGzElsewhere"} {
			b += "3: --- PASS: " + name + " (1s)\n"
		}
		b += "```\n*Coverage*, run 1, " + host + ":\n```text\n1: changed-coverage: " + upsModule + "update >= 91.4% floor 85 partial (1 of 9 test binaries)\n" +
			"2: changed-coverage: " + upsModule + "cli not judged (test binary " + upsModule + "other.test failed)\n```\n"
	}
	return b
}

func TestUpsProof(t *testing.T) {
	h, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	pkgs := map[string]upsPkg{"cli": {pin: 79, tests: true, code: true}, "update": {tests: true, code: true}, "bundles": {}}
	file := "src/harness/internal/cli/flaky_test.go"
	d := upsDiff{h: h, base: base, files: []string{"src/harness/internal/cli/update.go"}, pkgs: map[string]map[string]upsPkg{"Windows": pkgs, "WSL": pkgs},
		file: func(string, string) string { return file }}
	judge := func(text string, d upsDiff) error {
		p, err := upsReadProof(text)
		if err != nil {
			return err
		}
		return errors.Join(upsListedPackages(p, pkgs), d.judge(p))
	}
	good := upsProofText(h, base)
	for name, c := range map[string]upsCase{
		"the whole block":             {ok: true},
		"another commit":              {h, base, false},
		"another merge base":          {base, h, false},
		"a package is not listed":     {"| `update` | none |\n", "", false},
		"another pin is listed":       {"| `cli` | 79 |", "| `cli` | 70 |", false},
		"no host":                     {"### WSL", "### Linux", false},
		"a run is left out":           {"*Pins*: `cli`, run 2", "*Pins*: `cli`, run 3", false},
		"the last Tests run failed":   {"e | 0 | first run | `failing tests: none`", "e | 1 | first run | `failing tests: cli: TestFlaky`", false},
		"no ok line":                  {"ok  \t" + upsModule + "update", "FAIL\t" + upsModule + "update", false},
		"a required test is missing":  {"PASS: TestInstallSwapsOneFile", "SKIP: TestInstallSwapsOneFile", false},
		"the host's own test":         {"PASS: TestARunningHostKeepsItsImageUntilRestarted", "FAIL: TestARunningHostKeepsItsImageUntilRestarted", false},
		"coverage below the floor":    {">= 91.4%", ">= 84.9%", false},
		"no coverage of a package":    {"changed-coverage: " + upsModule + "update >=", "changed-coverage: " + upsModule + "other >=", false},
		"a changed package's binary":  {"other.test failed", "cli.test failed", false},
		"coverage failed":             {"1: changed-coverage", "1: changed-coverage: FAILED: 1 of 3 changed packages\n2: changed-coverage", false},
		"below the merge base":        {"77 / 100", "75 / 100", false},
		"at the pin, no base needed":  {"77 / 100 | 79 | 76 / 100", "79 / 100 | 79 | not needed", true},
		"below the pin with no base":  {"76 / 100", "not needed", false},
		"two passes alone":            {"```text\n1: --- PASS: TestFlaky (1s)\n", "```text\n", false},
		"the output names the change": {"flaky_test.go:3", "update.go:3", false},
		"a failure outside Coverage":  {"cli: TestFlaky", "other: TestX", false},
	} {
		wctVerdict(t, name, judge(c.of(t, good), d), c.ok)
	}
	d.files = append(d.files, file)
	wctVerdict(t, "the failing test is in the diff", judge(good, d), false)

	got := upsPackages([]string{"src/harness/internal/ui/msg/catalogue/en.json", "src/harness/internal/archtest/testdata/egress/census.golden", "src/harness/internal/cli/cli.go", "docs/a.md"})
	for _, p := range []string{"ui/msg", "archtest", "cli"} {
		if _, ok := got[p]; !ok || len(got) != 3 {
			t.Errorf("the changed packages are %v, want %s among three", got, p)
		}
	}
	pins := `"` + upsModule + `cli": 79,` + "\n" + `"` + upsModule + `cli@windows": 70,`
	if a, b, c := upsPin(pins, "cli", "windows"), upsPin(pins, "cli", "linux"), upsPin(pins, "update", "linux"); a != 70 || b != 79 || c != 0 {
		t.Errorf("the pins are %d, %d and %d", a, b, c)
	}
	body, err := upsLastComment(`{"body":"`+upsWSLProof+` old"}{"body":"`+upsWSLProof+` new"}{"body":"else"}`, upsWSLProof)
	if wctVerdict(t, "two blocks", err, true); !strings.HasSuffix(body, "new") {
		t.Errorf("the block read is %q", body)
	}
}

func TestUpsReview(t *testing.T) {
	d, old := strings.Repeat("d", 40), strings.Repeat("e", 40)
	review := func(commit, item5 string) string {
		b := `P-250 review of ` + upsSquash
		for k := 1; k <= 6; k++ {
			v := "pass"
			if k == 5 {
				v = item5
			}
			b += fmt.Sprintf(`\nP-250 item (%d): %s: read`, k, v)
		}
		return `{"state":"COMMENTED","commit_id":"` + commit + `","body":"` + b + `\nP-252 at D: a.yml: holds"}`
	}
	for name, c := range map[string]struct {
		out string
		ok  bool
	}{
		"the review on D":           {review(d, "pass"), true},
		"after a superseded one":    {review(old, "fail") + review(d, "pass"), true},
		"a superseded one only":     {review(old, "pass"), false},
		"a failed item":             {review(d, "fail"), false},
		"two reviews on D":          {review(d, "pass") + review(d, "pass"), false},
		"a file that fails an item": {strings.Replace(review(d, "pass"), "holds", "fails item (5)", 1), false},
		"an approval":               {strings.Replace(review(d, "pass"), "COMMENTED", "APPROVED", 1), false},
	} {
		wctVerdict(t, name, upsReview(c.out, d, []string{"a.yml"}), c.ok)
	}
	wctVerdict(t, "a changed file with no line", upsReview(review(d, "pass"), d, []string{"a.yml", "b.go"}), false)
}

func TestUpsBlockAndOwnedWorktree(t *testing.T) {
	const doc = "### A\none\n#### A1\ntwo\n### B\nthree\n"
	if got, err := upsBlock(doc, "### A"); err != nil || got != "### A\none\n#### A1\ntwo\n" {
		t.Errorf("the block is %q, %v", got, err)
	}
	_, err := upsBlock(doc, "### C")
	wctVerdict(t, "no such block", err, false)

	const list = "worktree C:/repo\nHEAD a\n\nworktree C:/cache/wt\nHEAD b\ndetached\n"
	for dir, want := range map[string]bool{"C:/cache/wt": true, "C:/cache/wt2": false, "C:/cache": false} {
		if got := upsOwned(list, dir); got != want {
			t.Errorf("%s is owned: %v, want %v", dir, got, want)
		}
	}
}
