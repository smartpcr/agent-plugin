//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

// The good texts here are written from the plan's words, as Stage 22.10 has no pull request
// yet; the Dispatches table is Stage 22.8's (#993).

var (
	upsFixD = strings.Repeat("d", 40)
	upsFixW = strings.Repeat("a", 40)
	upsFixO = strings.Repeat("e", 40) // an earlier head
)

func TestUpsEvidenceRun(t *testing.T) {
	line := fmt.Sprintf("Workflow file at dispatch (P-201 (7)): run 52000000003, head %s, main %s, blob %s\n", upsFixD, upsFixW, upsFixO)
	c, err := upsCountedRun("text\n" + line)
	wctVerdict(t, "one line", err, true)
	if c.run != 52000000003 || c.d != upsFixD || c.w != upsFixW || c.blob != upsFixO {
		t.Errorf("the counted run is %+v", c)
	}
	_, err = upsCountedRun(line + line)
	wctVerdict(t, "two lines", err, false)
	_, err = upsCountedRun("run 52000000003")
	wctVerdict(t, "no line", err, false)

	good := `{"databaseId":52000000003,"headSha":"` + upsFixD + `","headBranch":"` + upsAfter + `","event":"workflow_dispatch","status":"completed","conclusion":"success","attempt":1}`
	for name, k := range map[string]upsCase{
		"the run":            {ok: true},
		"another id":         {"0003", "0002", false},
		"another head":       {upsFixD, upsFixO, false},
		"another branch":     {upsAfter, "main", false},
		"a push":             {"workflow_dispatch", "push", false},
		"a second attempt":   {`"attempt":1`, `"attempt":2`, false},
		"a failure":          {`"success"`, `"failure"`, false},
		"a run not finished": {`"completed"`, `"in_progress"`, false},
	} {
		wctVerdict(t, name, upsIdentity(k.of(t, good), c), k.ok)
	}

	const file = upsRunsM5 + "testsign-win-ddddddd-x.txt"
	wctVerdict(t, "the artifact", upsSameRecord(file, "a\r\n", "testsign-win-ddddddd-x.txt", "a\r\n"), true)
	wctVerdict(t, "other line ends", upsSameRecord(file, "a\n", "testsign-win-ddddddd-x.txt", "a\r\n"), false)
	wctVerdict(t, "another file name", upsSameRecord(file, "a", "testsign-win-ddddddd-y.txt", "a"), false)
}

func TestUpsEvidenceDispatches(t *testing.T) {
	c := upsCounted{run: 52000000003, d: upsFixD, w: upsFixW}
	runs := []upsDispatch{
		{ID: 52000000001, Head: upsFixO, checkout: "success", swap: "failure"},
		{ID: 52000000002, Head: upsFixD, checkout: "success", swap: "success"}, // on D too
		{ID: 52000000003, Head: upsFixD, checkout: "success", swap: "success"},
	}
	good := `### Dispatches

| # | Time (UTC) | Head checked | W | Run ids before the dispatch | Run id | Result |
|---|---|---|---|---|---|---|
| 1 | 01:00Z | ` + upsFixO + ` | ` + upsFixW + ` | none | [52000000001](https://github.com/x/actions/runs/52000000001) | failure, on ` + upsFixO + ` |
| 2 | 02:00Z | ` + upsFixO + ` | ` + upsFixW + ` | 52000000001 | 52000000002 | not counted: the branch moved (check iv); on ` + upsFixD + ` |
| 3 | 03:00Z | ` + upsFixD + ` | ` + upsFixW + ` | 52000000001, 52000000002 | 52000000003 | success |

### Next
`
	for name, k := range map[string]upsCase{
		"three dispatches, two on D":         {ok: true},
		"the run was there before":           {"| 52000000001, 52000000002 |", "| 52000000001, 52000000003 |", false},
		"an earlier row lists it":            {"| 52000000001 | 52000000002 |", "| 52000000003 | 52000000002 |", false},
		"two rows with one run":              {"| 52000000002 | not", "| 52000000003 | not", false},
		"no row has the run":                 {"| 52000000003 |", "| |", false},
		"a row with two runs":                {"| 52000000003 |", "| 52000000002 52000000003 |", false},
		"a run that GitHub has not":          {"| 52000000002 | not", "| 52000000009 | not", false},
		"another W in the row":               {upsFixD + " | " + upsFixW, upsFixD + " | " + upsFixO, false},
		"no cause for the other run on D":    {"not counted: the branch moved (check iv)", "success", false},
		"a cause that names no failed check": {"moved (check iv)", "moved ()", false},
		"no head for the failed run":         {"failure, on " + upsFixO, "failure", true}, // its row has the head checked
		"no result for the failed run":       {"failure, on", "on", false},
		"no column for W":                    {"| W |", "| main |", false},
		"no table":                           {"### Dispatches", "### Runs", false},
	} {
		wctVerdict(t, name, upsDispatchTable(k.of(t, good), c, runs), k.ok)
	}
	wctVerdict(t, "a run that is not listed", upsDispatchTable(good, c, append(runs, upsDispatch{ID: 52000000004, Head: upsFixO})), false)
	wctVerdict(t, "the counted run is not of the branch", upsDispatchTable(good, c, runs[:2]), false)
}

func TestUpsEvidenceRunsOnD(t *testing.T) {
	clean := "D " + upsFixD + "\n| `" + upsTestsA + "` | exit 0 |\n| `" + upsTestsB + "` | exit 0 |\n"
	block := func(name string) string {
		return "D " + upsFixD + "\n\n`" + upsTestsA + "`: exit code 1\n```\n--- FAIL: " + name + " (1.0s)\n```\n`" + upsTestsB + "`: exit code 0\n\n"
	}
	const defender = "TestInstalledPluginRunsInTheShippedProfile"
	event := "- `" + defender + "`: event 1116 for `C:\\Temp\\" + defender + "123\\001\\dsh.exe`, `contains a virus or potentially unwanted software`; "
	key := "- `" + upsKeyTest + "`, owner Stage 22.9: `release_keychain_test.go:9: " + upsKeySays + "`; file out-1.txt, SHA-256 " + strings.Repeat("0", 64) + "\n" +
		"  provider key in this run's output: 0 lines; the run's part has 10936 bytes, limit 4194304\n  on D: `--- PASS: " + upsKeyTest + " (3s)`\n"
	allowed := block(defender) + event + "second run: `--- PASS: " + defender + " (2s)`\n"
	stays := block(defender) + event + "`blocked on Windows`; WSL on " + upsFixD[:7] + ": `--- PASS: " + defender + " (2s)`\n"
	keychain := block(upsKeyTest) + key
	for name, k := range map[string]struct {
		good string
		upsCase
	}{
		"both exit 0":                         {clean, upsCase{ok: true}},
		"a fenced command, exit below":        {clean, upsCase{"| `" + upsTestsA + "` | exit 0 |", "```\n$ " + upsTestsA + "\nok x\nexit: 0\n```", true}},
		"another commit":                      {clean, upsCase{upsFixD, upsFixO, false}},
		"the second fails":                    {clean, upsCase{upsTestsB + "` | exit 0", upsTestsB + "` | exit 1", false}},
		"the first is another command":        {clean, upsCase{"./tools/catalog/", "", false}},
		"no exit code":                        {clean, upsCase{upsTestsB + "` | exit 0", upsTestsB + "` | passed", false}},
		"a failure that no test explains":     {clean, upsCase{upsTestsA + "` | exit 0", upsTestsA + "` | exit 1", false}},
		"exit 0 with a failed test":           {clean + "--- FAIL: " + defender + "\n", upsCase{}},
		"Defender, then an allowed pass":      {allowed, upsCase{ok: true}},
		"a build error beside it":             {allowed + "FAIL x [build failed]\n", upsCase{}},
		"a timeout beside it":                 {allowed + "panic: test timed out after 10m0s\n", upsCase{}},
		"no Defender event":                   {allowed, upsCase{"event 1116", "an event", false}},
		"an event for another folder":         {allowed, upsCase{defender + "123", "Other", false}},
		"another failure text":                {allowed, upsCase{"contains a virus or", "is", false}},
		"no later pass":                       {allowed, upsCase{"--- PASS", "--- SKIP", false}},
		"no item":                             {block(defender), upsCase{}},
		"two failed tests, one item":          {allowed + "--- FAIL: TestOther (1s)\n", upsCase{}},
		"two items":                           {allowed + "- " + defender + " again\n", upsCase{}},
		"still blocked, passed in WSL":        {stays, upsCase{ok: true}},
		"still blocked, not said so":          {stays, upsCase{"`blocked on Windows`; ", "", false}},
		"still blocked, WSL on another head":  {stays, upsCase{"WSL on " + upsFixD[:7], "WSL on " + upsFixO[:7], false}},
		"still blocked, no WSL run":           {stays, upsCase{"WSL on", "later on", false}},
		"still blocked, but called passed":    {stays, upsCase{"`blocked on Windows`", "`blocked on Windows`, passed on Windows", false}},
		"the keychain test":                   {keychain, upsCase{ok: true}},
		"the keychain test checks itself":     {keychain, upsCase{"0 lines; the run's part has 10936 bytes, limit 4194304", "checked by the test, nothing dropped", true}},
		"the key is in the output":            {keychain, upsCase{"0 lines", "1 lines", false}},
		"the output reached its limit":        {keychain, upsCase{"10936", "4194304", false}},
		"no key line":                         {keychain, upsCase{"  provider key", "  the key", false}},
		"no hash of the output":               {keychain, upsCase{strings.Repeat("0", 64), "none", false}},
		"two failed runs, one key line":       {keychain + "  --- FAIL: " + upsKeyTest + " (1s)\n  --- FAIL: " + upsKeyTest + " (1s)\n", upsCase{}},
		"a second error":                      {keychain + "  `release_keychain_test.go:12: vendor calls 0`\n", upsCase{}},
		"an incomplete output":                {keychain + "  the run's stdout is incomplete: 5 bytes dropped\n", upsCase{}},
		"another owner":                       {keychain, upsCase{"Stage 22.9", "Stage 22.8", false}},
		"no passing run of the keychain test": {keychain, upsCase{"--- PASS", "--- SKIP", false}},
	} {
		wctVerdict(t, name, upsRunsOnD(k.of(t, k.good), upsFixD), k.ok)
	}
	for _, test := range []string{"TestReferenceIsCurrent", "TestEveryReasonHasAStatus", "TestCataloguesEqualCommittedFiles", "TestRunWritesTheCataloguesIntoOut", "TestEgressCensus"} {
		wctVerdict(t, test+" set aside", upsRunsOnD(strings.ReplaceAll(allowed, defender, test), upsFixD), false)
	}

	run := mcrRun{line: "go test", out: "ok  \texample.com/internal/ui/msg\t1.0s\nok  \texample.com/internal/ui/settings\t1.0s\n"}
	wctVerdict(t, "a command on D", upsCommand(run, "internal/ui/msg", "internal/ui/settings"), true)
	wctVerdict(t, "a package that did not run", upsCommand(run, "internal/x/sessionshare"), false)
	run.code = 1
	wctVerdict(t, "a command that fails", upsCommand(run), false)
}

func TestUpsEvidenceGateCheck(t *testing.T) {
	good := "### Gate check after the merge (P-252)\nT " + upsC + ", squash " + upsSquash + ". These runs are Stage 22.10's agent's own, not Forge's gate.\n" +
		"| `" + upsGateA + "` | exit code 0 |\n| `" + strings.ReplaceAll(upsGateB, "|", `\|`) + "` | exit code 0 |\n```\nok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t600.1s\n```\n### Other\nsecond gate log: not kept\n"
	for name, k := range map[string]upsCase{
		"both exit 0":                {ok: true},
		"the first fails":            {"staticcheck` | exit code 0", "staticcheck` | exit code 1", false},
		"the second fails":           {"./...` | exit code 0", "./...` | exit code 1", false},
		"another skip list":          {"^(TestBudget", "^(TestLanediag", false},
		"a run on another commit":    {upsSquash, upsFixO, false},
		"T is not named":             {upsC, upsFixO, false},
		"no ok line of the module":   {"tools/harness-gate\t", "tools/harness-gate/closure\t", false},
		"presented as Forge's gate":  {", not Forge's gate", "", false},
		"the lost log is not named":  {"second gate log: not kept", "", false},
		"a failure quoted beside it": {"```\nok", "```\n--- FAIL: TestLanediag\nok", false},
	} {
		wctVerdict(t, name, upsGateCheck(k.of(t, good)), k.ok)
	}
}

func TestUpsEvidenceWorkflow(t *testing.T) {
	const good = `# No secret, no pull_request trigger, permissions: write is not asked for.
on:
  workflow_dispatch:
    inputs:
      job:
        type: choice

permissions:
  contents: read

jobs:
  testsign:
    runs-on: windows-latest
    steps:
      - run: |
          Write-Output "::add-mask::$($cert.Thumbprint)"
          [IO.File]::AppendAllText($env:GITHUB_ENV, "DSH_TEST_SIGN_THUMBPRINT=$($cert.Thumbprint)")
`
	for name, k := range map[string]upsCase{
		"by hand, read only":         {ok: true},
		"a second trigger":           {"on:\n", "on:\n  push:\n", false},
		"another trigger":            {"  workflow_dispatch:", "  schedule:", false},
		"a trigger on one line":      {"on:\n", "on: push\nx:\n", false},
		"no permissions":             {"permissions:\n  contents: read\n", "", false},
		"a second permission":        {"  contents: read", "  contents: read\n  id-token: write", false},
		"write":                      {"contents: read", "contents: write", false},
		"write in one job":           {"    steps:", "    permissions:\n      contents: write\n    steps:", false},
		"permissions on one line":    {"permissions:\n  contents: read\n", "permissions: write-all\n", false},
		"permissions in a job alone": {"permissions:\n  contents: read\n\njobs:\n  testsign:\n", "jobs:\n  testsign:\n    permissions:\n      contents: read\n", false},
		"a secret":                   {"- run: |", "- env: {K: '${{ secrets.K }}'}\n        run: |", false},
		"the job's token":            {"- run: |", "- env: {K: '${{ github.token }}'}\n        run: |", false},
	} {
		wctVerdict(t, name, upsHandStarted(k.of(t, good)), k.ok)
	}
	for name, k := range map[string]upsCase{
		"masked":               {ok: true},
		"no mask":              {"::add-mask::", "", false},
		"a line between":       {"\n          [IO", "\n          Write-Output x\n          [IO", false},
		"no thumbprint at all": {"DSH_TEST_SIGN_THUMBPRINT=", "", false},
	} {
		wctVerdict(t, "mask: "+name, upsMasked(k.of(t, good)), k.ok)
	}
}

func TestUpsEvidenceReview(t *testing.T) {
	review := func(id int, commit, item5 string) string {
		b := `P-250 review of ` + upsSquash + `\nMade by an independent reviewer agent, which wrote none of the files.`
		for k := 1; k <= 6; k++ {
			v := "pass"
			if k == 5 {
				v = item5
			}
			b += fmt.Sprintf(`\nP-250 item (%d): %s: read`, k, v)
		}
		return fmt.Sprintf(`{"id":%d,"html_url":"https://x/pull/9#pullrequestreview-%d","state":"COMMENTED","commit_id":"%s","body":"%s\nP-252 at D: .github/a.yml: holds"}`, id, id, commit, b)
	}
	paths := []string{".github/a.yml"}
	d := upsFixD
	for name, c := range map[string]struct {
		out string
		ok  bool
	}{
		"the review on D":           {review(2, d, "pass"), true},
		"after a superseded one":    {review(1, upsFixO, "fail") + review(2, d, "pass"), true},
		"a superseded one only":     {review(1, upsFixO, "pass"), false},
		"a failed item":             {review(2, d, "fail"), false},
		"two reviews on D":          {review(1, d, "pass") + review(2, d, "pass"), false},
		"a file that fails an item": {strings.Replace(review(2, d, "pass"), "holds", "fails item (5)", 1), false},
		"an approval":               {strings.Replace(review(2, d, "pass"), "COMMENTED", "APPROVED", 1), false},
	} {
		notes, err := upsNotes(c.out)
		if err == nil {
			_, err = upsReview(notes, d, paths)
		}
		wctVerdict(t, name, err, c.ok)
	}
	notes := hrdMust(upsNotes(review(11111111, upsFixO, "fail") + review(22222222, d, "pass") + `{"id":3,"body":"another review"}` + "\nhint: wait with gh event listen\n"))
	_, err := upsReview(notes, d, append(paths, "src/b.go"))
	wctVerdict(t, "a changed file with no line", err, false)
	now := hrdMust(upsReview(notes, d, paths))

	good := "### Security review after the merge (P-250)\nSquash " + upsSquash + ", D " + d + ", mask " + upsFixW + "\nReviews: 33333333 of `e6493d31`, " + now.URL + "\n" +
		"Paths, from `git diff --name-only s D -- tools/harness-gate/lanes/win.ps1`:\n- `.github/a.yml`\nOutcome: approved\n" +
		"superseded: review 11111111 on " + upsFixO + ", not approved, item (5); replaced by review 22222222 on " + d + "\n"
	for name, k := range map[string]upsCase{
		"the block":                    {ok: true},
		"no link":                      {now.URL, "22222222", false},
		"not approved":                 {"Outcome: approved", "Outcome: not approved", false},
		"no outcome":                   {"Outcome: approved", "", false},
		"no id for the first review":   {"33333333 of ", "", false},
		"a path is not listed":         {"- `.github/a.yml`\n", "", false},
		"one path too many":            {"- `.github/a.yml`", "- `.github/a.yml`\n- `src/b.go`", false},
		"the mask commit is not named": {upsFixW, "", false},
		"no superseded line":           {"superseded: review 11111111", "review 11111111", false},
		"superseded by another review": {"replaced by review 22222222", "replaced by review 44444444", false},
		"superseded, no finding":       {"approved, item (5);", "approved;", false},
		"an unknown superseded review": {"superseded:", "superseded: review 5 on x\nsuperseded:", false},
	} {
		wctVerdict(t, "block: "+name, upsReviewBlock(k.of(t, good), notes, now, upsFixW, paths), k.ok)
	}

	for name, k := range map[string]upsCase{
		"an independent agent":   {ok: true},
		"it does not say so":     {"an independent reviewer agent", "a reviewer", false},
		"it wrote a file":        {"wrote none of the files", "wrote one file", false},
		"a person's":             {"files.", "files. A person approved it.", false},
		"said to be no person's": {"files.", "files. It is not a person's review.", true},
	} {
		wctVerdict(t, "reviewer: "+name, upsIndependent(k.of(t, now.Body), good, nil), k.ok)
	}
	wctVerdict(t, "the block calls it a person's", upsIndependent(now.Body, good+"Reviewed by a human", nil), false)
	wctVerdict(t, "its stage changes a reviewed file", upsIndependent(now.Body, good, []string{upsWorkflow}), false)
}

func TestUpsEvidenceOnMain(t *testing.T) {
	const record = upsRunsM5 + "testsign-win-ddddddd-x.txt"
	paths := []string{record, upsRows, upsAfterE + ".feature", upsAfterE + "_test.go", upsReadme}
	wctVerdict(t, "the two files and the e2e files", upsSquashPaths(paths, record), true)
	wctVerdict(t, "the two files alone", upsSquashPaths(paths[:2], record), true)
	wctVerdict(t, "no record", upsSquashPaths(paths[1:], record), false)
	wctVerdict(t, "another record", upsSquashPaths(paths, upsRunsM5+"testsign-win-other.txt"), false)
	wctVerdict(t, "a product file", upsSquashPaths(append(paths, upsWorkflow), record), false)

	c := upsCounted{run: 52000000003, d: upsFixD}
	rec := "commit: " + upsFixD + "\ntree: clean\n--- PASS: " + upsSigned + " (27.57s)\nexit: 0\n"
	doc := "| 50.7 | Signed repeat on Windows, run 52000000003 | a | b | ddddddd | manual |\n| 50.7 | Repeat on Linux (WSL) | a | b | ddddddd | manual |\n"
	wctVerdict(t, "the same at X and r", upsCarried(rec, rec, doc, doc+"| 50.8 | later |\n", c), true)
	wctVerdict(t, "another record at r", upsCarried(rec, rec+"\n", doc, doc, c), false)
	wctVerdict(t, "another row at r", upsCarried(rec, rec, doc, doc+"| 50.7 | x |\n", c), false)
	wctVerdict(t, "a record of another commit", upsCarried(strings.ReplaceAll(rec, upsFixD, upsFixO), strings.ReplaceAll(rec, upsFixD, upsFixO), doc, doc, c), false)
	other := strings.ReplaceAll(doc, "52000000003", "52000000002")
	wctVerdict(t, "a row of another run on D", upsCarried(rec, rec, other, other, c), false)
	old := doc + "| 50.7 | Repeat on Linux (WSL) | a | b | " + upsJ3[:8] + " | manual |\n"
	wctVerdict(t, "a row that still cites J3", upsCarried(rec, rec, old, old, c), false)

	link := `{"body":"The evidence is in #1001."}` + "\n"
	wctVerdict(t, "one comment", upsLinked(link+`{"body":"see #10012 and other/repo#1001"}`+"\nhint: x\n", 1001), true)
	wctVerdict(t, "a full link", upsLinked(`{"body":"https://github.com/`+mcrSlug+`/pull/1001"}`, 1001), true)
	wctVerdict(t, "two comments", upsLinked(link+link, 1001), false)
	wctVerdict(t, "no comment", upsLinked(`{"body":"nothing"}`, 1001), false)
}
