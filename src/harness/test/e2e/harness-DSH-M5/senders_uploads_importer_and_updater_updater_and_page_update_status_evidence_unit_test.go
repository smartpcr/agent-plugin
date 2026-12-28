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
	stands := "### Runs on D (P-252)\nD " + upsFixD + "\n"
	c, err := upsCountedRun(line + stands)
	wctVerdict(t, "one line", err, true)
	if c.run != 52000000003 || c.d != upsFixD || c.w != upsFixW || c.blob != upsFixO {
		t.Errorf("the counted run is %+v", c)
	}
	old := strings.NewReplacer("0003, head "+upsFixD, "0001, head "+upsFixO).Replace(line)
	for name, k := range map[string]struct {
		text string
		ok   bool
	}{
		"two lines on the standing D":          {line + line + stands, false},
		"no line":                              {"run 52000000003\n" + stands, false},
		"no block names the standing D":        {line, false},
		"the line of a replaced D stays":       {old + line + stands + "It replaced " + upsFixO + ".\n", true},
		"only the replaced D has a line":       {old + stands + "It replaced " + upsFixO + ".\n", false},
		"two D's, neither said to be replaced": {old + line + stands + upsFixO + "\n", false},
	} {
		got, err := upsCountedRun(k.text)
		wctVerdict(t, name, err, k.ok)
		if k.ok && got != c {
			t.Errorf("%s: the counted run is %+v", name, got)
		}
	}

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
		"two rows with one run":              {"| 52000000002 | not counted: the branch moved (check iv);", "| 52000000003 | success,", false},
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
		"no column for the result":           {"| Result |", "| Note |", false},
		"the counted row is not counted":     {"| success |", "| success; not counted: the branch moved (check iv) |", false},
		"the counted row was replaced":       {"| success |", "| success, replaced by a later D |", false},
		"the counted row has no result":      {"| success |", "| |", false},
		"the counted run is set aside below": {"### Next\n", "### Next\nRun [52000000003](https://x/52000000003) is superseded.\n", false},
		"it replaced another run":            {"### Next\n", "### Next\nRun 52000000003, which replaced run 52000000002.\n", true},
	} {
		wctVerdict(t, name, upsDispatchTable(k.of(t, good), c, runs), k.ok)
	}
	wctVerdict(t, "a run that is not listed", upsDispatchTable(good, c, append(runs, upsDispatch{ID: 52000000004, Head: upsFixO})), false)
	wctVerdict(t, "the counted run is not of the branch", upsDispatchTable(good, c, runs[:2]), false)
}

func TestUpsEvidenceRunsOnD(t *testing.T) {
	clean := "D " + upsFixD + "\n| `" + upsTestsA + "` | exit 0 |\n| `" + upsTestsB + "` | exit 0 |\n"
	block := func(name string, whole int) string { // the test fails in each whole run but a second
		out := "D " + upsFixD + "\n\n"
		for i := range whole {
			if i == 1 && whole == 2 {
				out += "`" + upsTestsA + "`: exit code 0\n"
				continue
			}
			out += "`" + upsTestsA + "`: exit code 1\n```\n--- FAIL: " + name + " (1.0s)\nFAIL\n```\n"
		}
		return out + "`" + upsTestsB + "`: exit code 0\n\n- `" + name + "`, owner Stage 22.9:\n"
	}
	const defender = "TestInstalledPluginRunsInTheShippedProfile"
	events := func(n int) (out string) {
		for i := range n {
			out += fmt.Sprintf("  - event 1116 for `C:\\Temp\\%s12%d\\001\\dsh.exe`, `contains a virus or potentially unwanted software`\n", defender, i)
		}
		return out
	}
	passed := func(test, where string) string {
		return "  - " + where + " on " + upsFixD[:7] + ": `--- PASS: " + test + " (2s)`\n"
	}
	alone := func(n int) string { return strings.Repeat("  - alone: `--- FAIL: "+defender+" (1s)`\n", n) }
	const bytes, unmade = "0 lines; the run's part has 10936 bytes, limit 4194304", "  For the failed run the check of the child's environment stays unmade.\n"
	try := func(said string) string {
		return "  - `release_keychain_test.go:183: " + upsKeySays + ": open C:\\x: not found`; file out-1.txt, SHA-256 " + strings.Repeat("0", 64) + "\n" +
			"    provider key in this run's output: " + said + "\n"
	}
	allowed := block(defender, 2) + events(1) + passed(defender, "second run")
	stays := block(defender, 3) + alone(3) + events(6) + "  `blocked on Windows`\n" + passed(defender, "WSL")
	keychain := block(upsKeyTest, 1) + try(bytes) + passed(upsKeyTest, "alone") + unmade
	keyFails := "  - alone: `--- FAIL: " + upsKeyTest + " (1s)`\n"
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
		"an argument appended":                {clean, upsCase{"./tools/catalog/`", "./tools/catalog/ -run TestX`", false}},
		"an argument appended in a fence":     {clean, upsCase{"| `" + upsTestsA + "` | exit 0 |", "```\n$ " + upsTestsA + " -short\nexit: 0\n```", false}},
		"two exit codes":                      {clean, upsCase{upsTestsA + "` | exit 0", upsTestsA + "` | exit 0, then exit 1", false}},
		"another code in its output":          {clean, upsCase{"| `" + upsTestsA + "` | exit 0 |", "`" + upsTestsA + "`: exit 0\n```\nexit: 1\n```", false}},
		"a failure in the output of exit 0":   {clean, upsCase{"| `" + upsTestsB + "` | exit 0 |", "`" + upsTestsB + "`: exit 0\n```\nFAIL\tx\t1s\n```", false}},
		"the code of a later sentence":        {clean, upsCase{"| `" + upsTestsB + "` | exit 0 |", "`" + upsTestsB + "` ran.\n\nThe build before it: exit 0", false}},
		"a failure that no test explains":     {clean, upsCase{upsTestsA + "` | exit 0", upsTestsA + "` | exit 1", false}},
		"exit 0 with a failed test":           {clean + "\n--- FAIL: " + defender + "\n", upsCase{}},
		"Defender, then an allowed pass":      {allowed, upsCase{ok: true}},
		"a build error beside it":             {allowed + "FAIL x [build failed]\n", upsCase{}},
		"a timeout beside it":                 {allowed + "panic: test timed out after 10m0s\n", upsCase{}},
		"no Defender event":                   {allowed, upsCase{"event 1116", "an event", false}},
		"an event for another folder":         {allowed, upsCase{defender + "120", "Other", false}},
		"another failure text":                {allowed, upsCase{"contains a virus or", "is", false}},
		"no later pass":                       {allowed, upsCase{"--- PASS", "--- SKIP", false}},
		"no item":                             {strings.Replace(block(defender, 2), "- `"+defender, "`"+defender, 1), upsCase{}},
		"two failed tests, one item":          {allowed + "--- FAIL: TestOther (1s)\n", upsCase{}},
		"two items":                           {allowed + "- " + defender + " again\n", upsCase{}},
		"still blocked, passed in WSL":        {stays, upsCase{ok: true}},
		"Defender, passed alone":              {block(defender, 3) + alone(1) + events(4) + passed(defender, "alone"), upsCase{ok: true}},
		"passed, but no second whole run":     {block(defender, 1) + events(1) + passed(defender, "alone"), upsCase{}},
		"passed on another head":              {allowed, upsCase{"on " + upsFixD[:7], "on " + upsFixO[:7], false}},
		"two failures, one event":             {allowed + alone(1), upsCase{}},
		"two failures, one event twice":       {allowed + alone(1) + events(1), upsCase{}},
		"WSL at once":                         {block(defender, 1) + events(1) + "  `blocked on Windows`\n" + passed(defender, "WSL"), upsCase{}},
		"WSL without the runs alone":          {block(defender, 3) + events(3) + "  `blocked on Windows`\n" + passed(defender, "WSL"), upsCase{}},
		"still blocked, passed there too":     {stays + passed(defender, "alone"), upsCase{}},
		"still blocked, not said so":          {stays, upsCase{"`blocked on Windows`", "", false}},
		"still blocked, WSL on another head":  {stays, upsCase{"WSL on " + upsFixD[:7], "WSL on " + upsFixO[:7], false}},
		"still blocked, no WSL run":           {stays, upsCase{passed(defender, "WSL"), "", false}},
		"still blocked, but called passed":    {stays, upsCase{"`blocked on Windows`", "`blocked on Windows`, passed on Windows", false}},
		"the keychain test":                   {keychain, upsCase{ok: true}},
		"two failed runs, each shown whole":   {keychain + keyFails + try(bytes), upsCase{ok: true}},
		"two failed runs, one shown whole":    {keychain + keyFails, upsCase{}},
		"one of them has an empty key line":   {keychain + keyFails + try(bytes), upsCase{try(bytes) + passed(upsKeyTest, "alone"), try("") + passed(upsKeyTest, "alone"), false}},
		"D has no self-check":                 {keychain, upsCase{bytes, "checked by the test, nothing dropped", false}},
		"the key is in the output":            {keychain, upsCase{"0 lines", "1 lines", false}},
		"the output reached its limit":        {keychain, upsCase{"10936", "4194304", false}},
		"no key line":                         {keychain, upsCase{"provider key in", "the key in", false}},
		"no hash of the output":               {keychain, upsCase{strings.Repeat("0", 64), "none", false}},
		"no name of the output file":          {keychain, upsCase{"out-1.txt", "it", false}},
		"a second error":                      {keychain + "  `release_keychain_test.go:12: vendor calls 0`\n", upsCase{}},
		"another error in the whole run":      {keychain, upsCase{"FAIL\n```", "    release_keychain_test.go:12: vendor calls 0\nFAIL\n```", false}},
		"an incomplete output":                {keychain + "  the run's stdout is incomplete: 5 bytes dropped\n", upsCase{}},
		"a leak in the whole run":             {keychain, upsCase{"FAIL\n```", "the run's output shows the key\nFAIL\n```", false}},
		"another owner":                       {keychain, upsCase{"Stage 22.9", "Stage 22.8", false}},
		"no passing run of the keychain test": {keychain, upsCase{"--- PASS", "--- SKIP", false}},
		"it passed on another head":           {keychain, upsCase{"on " + upsFixD[:7], "on " + upsFixO[:7], false}},
		"ten runs alone":                      {keychain + strings.Repeat(keyFails+try(bytes), 9), upsCase{ok: true}},
		"eleven runs alone":                   {keychain + strings.Repeat(keyFails+try(bytes), 10), upsCase{}},
		"the unmade check is not named":       {keychain, upsCase{unmade, "", false}},
	} {
		wctVerdict(t, name, upsRunsOnD(k.of(t, k.good), upsFixD, false), k.ok)
	}
	self := strings.Replace(keychain, bytes, "checked by the test, nothing dropped", 1)
	wctVerdict(t, "the keychain test at D checks itself", upsRunsOnD(self, upsFixD, true), true)
	wctVerdict(t, "it checks itself, and the PR counts by hand", upsRunsOnD(keychain, upsFixD, true), false)
	wctVerdict(t, "it checks itself, two failures with one declaration", upsRunsOnD(self+keyFails, upsFixD, true), false)
	const checks = "h.Stdout.Dropped() h.Stderr.Dropped() the run's output shows the key\n"
	for src, want := range map[string]bool{checks + upsKeySays: true, upsKeySays + checks: false, "h.Stdout.Dropped()" + upsKeySays: false, checks: false} {
		if got := upsSelfChecks(src); got != want {
			t.Errorf("%q checks itself: %v", src, got)
		}
	}
	for _, test := range []string{"TestReferenceIsCurrent", "TestEveryReasonHasAStatus", "TestCataloguesEqualCommittedFiles", "TestRunWritesTheCataloguesIntoOut", "TestEgressCensus"} {
		wctVerdict(t, test+" set aside", upsRunsOnD(strings.ReplaceAll(allowed, defender, test), upsFixD, false), false)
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
		"quoted keys":                {"on:\n  workflow_dispatch:", "\"on\":\n  'workflow_dispatch':", true},
		"flow style":                 {"permissions:\n  contents: read", "\"permissions\": {contents: 'read'}", true},
		"read again in one job":      {"    steps:", "    'permissions': {contents: read}\n    steps:", true},
		"write, the key quoted":      {"    steps:", "    \"permissions\":\n      contents: write\n    steps:", false},
		"write, in flow style":       {"    steps:", "    permissions: {\"contents\": write}\n    steps:", false},
		"write-all in one job":       {"    steps:", "    'permissions' : write-all\n    steps:", false},
		"a trigger in flow style":    {"on:\n  workflow_dispatch:\n    inputs:\n      job:\n        type: choice", "on: {workflow_dispatch: , push: }", false},
		"no YAML":                    {"jobs:", "jobs: [", false},
		"no jobs":                    {"jobs:", "tasks:", false},
		"secrets for a called file":  {"    steps:", "    \"secrets\": inherit\n    steps:", false},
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

	good := "### Security review after the merge (P-250)\nSquash " + upsSquash + ", D " + d + ", mask " + upsFixW + "\nReviews: " + upsReview1 + " of `e6493d31`, " + now.URL + "\n" +
		"Paths, from `git diff --name-only s D -- tools/harness-gate/lanes/win.ps1`:\n- `.github/a.yml`\nOutcome: approved\n" +
		"superseded: review 11111111 on " + upsFixO + ", not approved, item (5); replaced by review 22222222 on " + d + "\n"
	for name, k := range map[string]upsCase{
		"the block":                    {ok: true},
		"no link":                      {now.URL, "22222222", false},
		"not approved":                 {"Outcome: approved", "Outcome: not approved", false},
		"no outcome":                   {"Outcome: approved", "", false},
		"no id for the first review":   {upsReview1 + " of ", "", false},
		"another id for it":            {upsReview1, "33333333", false},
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
		"the words of #906's":    {"Made by an independent reviewer agent, which wrote none of the files.", "I am an independent reviewer agent, started by Stage 3.6's agent. I wrote none of the files reviewed here and changed none.", true},
		"it denies it":           {"Made by an", "Not made by an", false},
		"it denies it, short":    {"Made by an", "This isn't by an", false},
		"it denies the files":    {"which wrote none", "but it is not true that it wrote none", false},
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
