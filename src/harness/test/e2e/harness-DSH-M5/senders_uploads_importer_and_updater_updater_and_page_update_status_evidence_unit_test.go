//go:build e2e

package e2e

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// The good texts here are written from the plan's words, from before Stage 22.10 had a pull
// request; the Dispatches table is Stage 22.8's (#993), and the gate check and upsMergedRuns are Stage 22.10's (#1020).

var (
	upsFixD = strings.Repeat("d", 40)
	upsFixW = strings.Repeat("a", 40)
	upsFixO = strings.Repeat("e", 40) // an earlier head
)

func TestUpsEvidenceRun(t *testing.T) {
	line := fmt.Sprintf("Workflow file at dispatch (P-201 (7)): run 52000000003, head %s, main %s, blob %s\n", upsFixD, upsFixW, upsFixO)
	stands := "### Runs on D (P-252)\nD " + upsFixD + "\n"
	rows := "### Dispatches\n| W | Before | Run id | Result |\n|---|---|---|---|\n| " + upsFixW + " | none | 52000000001 | success, replaced |\n" +
		"| " + upsFixW + " | 52000000001 | 52000000002 | not counted: run not identified |\n| " + upsFixW + " | 52000000001 52000000002 | 52000000003 | success |\n"
	c, err := upsCountedRun(rows + line + stands)
	wctVerdict(t, "one line", err, true)
	if c.run != 52000000003 || c.d != upsFixD || c.w != upsFixW || c.blob != upsFixO {
		t.Errorf("the counted run is %+v", c)
	}
	same := strings.Replace(line, "0003", "0002", 1) // another run on D
	old := strings.NewReplacer("0003, head "+upsFixD, "0001, head "+upsFixO).Replace(line)
	for name, k := range map[string]struct {
		text string
		ok   bool
	}{
		"one line twice":                       {rows + line + line + stands, false},
		"no line":                              {rows + "run 52000000003\n" + stands, false},
		"no block names the standing D":        {rows + line, false},
		"no Dispatches table":                  {line + stands, false},
		"the line of a replaced D stays":       {rows + old + line + stands + "It replaced " + upsFixO + ".\n", true},
		"only the replaced D has a line":       {rows + old + stands + "It replaced " + upsFixO + ".\n", false},
		"two D's, neither said to be replaced": {strings.Replace(rows, "success, replaced", "success", 1) + old + line + stands + upsFixO + "\n", false},
		"two runs on D, one not counted":       {rows + same + line + stands, true},
		"the same, in the other order":         {rows + line + same + stands, true},
		"the same, and the block names it":     {rows + same + line + stands + "Run 52000000003.\n", true},
		"the block names the other run on D":   {rows + same + line + stands + "Run 52000000002.\n", false},
		"two runs on D, both a success":        {strings.Replace(rows, "not counted: run not identified", "success", 1) + same + line + stands, false},
		"two runs on D, neither counted":       {strings.Replace(rows, "| success |", "| not counted: the branch moved (check iv) |", 1) + same + line + stands, false},
		"two runs on D, one set aside below":   {strings.Replace(rows, "not counted: run not identified", "success", 1) + same + line + stands + "Run 52000000002: not counted: run not identified\n", true},
		"two runs on D, one without a row":     {strings.Replace(rows, "| 52000000002 | not counted: run not identified |", "| | none |", 1) + same + line + stands, true},
		"the only run on D is not counted":     {rows + same + stands, false},
		"its row has another W":                {strings.Replace(rows, upsFixW+" | 52000000001 52000000002", upsFixO+" | 52000000001 52000000002", 1) + line + stands, false},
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

func TestUpsEvidenceOwnRecord(t *testing.T) {
	const own, old = "testsign-win-ddddddd-x.txt", "testsign-win-eeeeeee-x.txt"
	type files = map[string]string
	for name, k := range map[string]struct {
		uploaded, committed files
		ok                  bool
	}{
		"its record alone":                    {files{own: "new"}, nil, true},
		"its record and a committed one":      {files{own: "new", old: "old"}, files{old: "old"}, true},
		"the committed one has other bytes":   {files{own: "new", old: "old\r\n"}, files{old: "old\n"}, false},
		"the other one is not committed":      {files{own: "new", old: "old"}, nil, false},
		"only the committed one":              {files{old: "old"}, files{old: "old"}, false},
		"only the committed one, and changed": {files{old: "new"}, files{old: "old"}, false},
		"another kind of file":                {files{"win-ddddddd-x.txt": "new"}, nil, false},
		"no file":                             {nil, files{old: "old"}, false},
	} {
		got, err := upsOwnRecord(k.uploaded, k.committed)
		wctVerdict(t, name, err, k.ok)
		if k.ok && got != own {
			t.Errorf("%s: the run's record is %q", name, got)
		}
	}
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
	const (
		blocked = "TestInstalledPluginRunsInTheShippedProfile"
		other   = "TestSafeLaunchRefusesAttachAsSafeMode" // in the same package
		harness = upsRoot + "src/harness/internal/"
		boot    = "GOWORK=off go -C src/harness test -count=1 ./internal/boot/"
		keyRun  = "GOWORK=off go -C src/harness test -count=1 -v -run '^" + upsKeyTest + "$' ./internal/boot/builtin/"
		bytes   = "0 lines; the run's part has 10936 bytes, limit 4194304"
		checked = "checked by the test, nothing dropped"
		unmade  = "  For the failed runs the check of the child's environment stays unmade.\n"
	)
	onD := " on " + upsFixD[:7]
	n := 0
	run := func(cmd, where string, exit int, evidence ...string) string {
		return fmt.Sprintf("- `%s`%s: exit code %d\n%s", cmd, where, exit, strings.Join(evidence, ""))
	}
	fails := func(tests ...string) string {
		return "  ```\n  --- FAIL: " + strings.Join(tests, " (1.0s)\n  --- FAIL: ") + " (1.0s)\n  FAIL\n  ```\n"
	}
	event := func(test string) string { // of a new temporary directory
		n++
		return fmt.Sprintf("  - event 1116 for `C:\\Temp\\%s12%d\\001\\dsh.exe`, `contains a virus or potentially unwanted software`\n", test, n)
	}
	key := func(said string) string { // of a new output file
		n++
		return fmt.Sprintf("  - `release_keychain_test.go:183: %s: open C:\\x: not found`\n  - output `out-%d.txt`, SHA-256 %064d\n  - %s%s\n", upsKeySays, n, n, upsKeyLine, said)
	}
	times := func(n int, one func() string) (out string) {
		for range n {
			out += one()
		}
		return out
	}
	head, second := "D "+upsFixD+"\n\n", run(upsTestsB, "", 0)
	passes := func(test string) string { return "  `--- PASS: " + test + " (2s)`\n" }
	skips := func(test string) string { return "  `--- SKIP: " + test + " (0s)`\n" }
	whole := func() string { return run(upsTestsA, "", 1, fails(blocked), event(blocked)) }
	alone := func() string { return run(boot, onD, 1, fails(blocked), event(blocked)) }
	const okBoot = "  ok  \t" + harness + "boot\t9.1s\n"
	bootOK := run(boot, onD, 0, okBoot)
	bootV := strings.Replace(boot, "=1", "=1 -v", 1)
	wsl := run(bootV, " in WSL"+onD, 0, passes(blocked))
	item := "\n- `" + blocked + "`, owner Stage 22.10\n"
	stuck := item + "  `blocked on Windows`\n"
	keyItem := "\n- `" + upsKeyTest + "`, owner Stage 22.9\n" + unmade
	keyFail := func() string { return run(keyRun, onD, 1, fails(upsKeyTest), key(bytes)) }
	keyPass := run(keyRun, onD, 0, passes(upsKeyTest))

	clean := head + "| `" + upsTestsA + "` | exit 0 |\n| `" + upsTestsB + "` | exit 0 |\n"
	allowed := head + whole() + run(upsTestsA, "", 0) + second + item
	stays := head + times(3, whole) + second + times(3, alone) + wsl + stuck
	first := run(upsTestsA, "", 1, fails(upsKeyTest), key(bytes))
	keychain := head + first + second + keyPass + keyItem
	twice := head + first + second + keyFail() + keyPass + keyItem
	mixed := head + run(upsTestsA, "", 1, fails(blocked, upsKeyTest), event(blocked), key(bytes)) + run(upsTestsA, "", 1, fails(other), event(other)) +
		run(upsTestsA, "", 0) + second + keyPass + item + "- `" + other + "`, owner Stage 22.10" + keyItem
	reused := func(good, what string) string { // the last failed run of the keychain test has what the first has
		all := regexp.MustCompile(what).FindAllString(good, -1)
		return strings.Replace(good, all[len(all)-1], all[0], 1)
	}
	below := func(lines int) string {
		return "  FAIL\n" + strings.Repeat("          scrubbed\n", lines) + "  ```\n  - `release"
	}
	const end = "  FAIL\n  ```\n  - `release"
	const bullet = "  - scrubbed output\n"
	const nested = "#### The first run\n"
	const loose = "scrubbed output\n"
	const resume = "TestReleaseResumeDoesNotRestoreAnAttachedPlugin" // in the keychain test's package
	keyPkg := "GOWORK=off go -C src/harness test -count=1 ./internal/boot/builtin/"
	okPkg := run(keyPkg, onD, 0, "  ok  \t"+harness+"boot/builtin\t9.1s\n")
	both := func(alone int) string { // the package runs again for its Defender test, and the keychain test by itself
		return head + times(3, func() string { return run(upsTestsA, "", 1, fails(resume, upsKeyTest), event(resume), key(bytes)) }) + second +
			run(keyPkg, onD, 1, fails(resume), event(resume)) + okPkg + times(alone-1, keyFail) + keyPass + "\n- `" + resume + "`, owner Stage 22.10" + keyItem
	}
	retry := func(where string, evidence ...string) upsCase { // in place of the whole run that passed
		return upsCase{run(upsTestsA, "", 0), run(upsTestsA, where, 0, evidence...), false}
	}
	self := strings.Replace(keychain, bytes, checked, 1)
	passedAt := func(where string) upsCase { // the keychain test's one pass, somewhere else
		return upsCase{keyPass, strings.Replace(keyPass, onD, where, 1), false}
	}
	wslAt := func(where string, ok bool) upsCase {
		return upsCase{wsl, strings.Replace(wsl, " in WSL"+onD, where, 1), ok}
	}
	bare := func(block string) string { // each package argument without the slash at its end
		return regexp.MustCompile("(\\./internal/[\\w/]+)/`").ReplaceAllString(block, "$1`")
	}
	retried := head + times(3, whole) + second + alone() + bootOK + item
	const okKey, failKey = "  ok  \t" + harness + "boot/builtin\t9.1s\n", "  FAIL\t" + harness + "boot/builtin\t9.1s\n"
	byItself := head + first + second + strings.Replace(keyFail(), "  FAIL\n", "  FAIL\n"+failKey, 1) + keyPass + okKey + keyItem
	const cliFails = "FAIL\t" + harness + "cli\t3.1s\n"
	const subtest = "      --- PASS: " + other + "/web_page (0.5s)\n"
	subtests := "  === RUN   " + other + "/web_page\n  --- PASS: " + other + " (1.0s)\n" + subtest
	for name, k := range map[string]struct {
		good string
		upsCase
	}{
		"both exit 0":                       {clean, upsCase{ok: true}},
		"a fenced command, exit below":      {clean, upsCase{"| `" + upsTestsA + "` | exit 0 |", "```\n$ " + upsTestsA + "\nok x\nexit: 0\n```", true}},
		"another commit":                    {clean, upsCase{upsFixD, upsFixO, false}},
		"the second fails":                  {clean, upsCase{upsTestsB + "` | exit 0", upsTestsB + "` | exit 1", false}},
		"the second does not run":           {allowed, upsCase{second, "", false}},
		"the first is another command":      {clean, upsCase{"./tools/catalog/", "", false}},
		"no exit code":                      {clean, upsCase{upsTestsB + "` | exit 0", upsTestsB + "` | passed", false}},
		"an argument appended":              {clean, upsCase{"./tools/catalog/`", "./tools/catalog/ -run TestX`", false}},
		"an argument appended in a fence":   {clean, upsCase{"| `" + upsTestsA + "` | exit 0 |", "```\n$ " + upsTestsA + " -short\nexit: 0\n```", false}},
		"two exit codes":                    {clean, upsCase{upsTestsA + "` | exit 0", upsTestsA + "` | exit 0, then exit 1", false}},
		"another code in its output":        {clean, upsCase{"| `" + upsTestsA + "` | exit 0 |", "`" + upsTestsA + "`: exit 0\n```\nexit: 1\n```", false}},
		"a failure in the output of exit 0": {clean, upsCase{"| `" + upsTestsB + "` | exit 0 |", "`" + upsTestsB + "`: exit 0\n```\nFAIL\tx\t1s\n```", false}},
		"the code of a later sentence":      {clean, upsCase{"| `" + upsTestsB + "` | exit 0 |", "`" + upsTestsB + "` ran.\n\nThe build before it: exit 0", false}},
		"a failure that no test explains":   {clean, upsCase{upsTestsA + "` | exit 0", upsTestsA + "` | exit 1", false}},
		"four whole runs":                   {allowed, upsCase{second, run(upsTestsA, "", 0) + run(upsTestsA, "", 0) + second, false}},

		"Defender, then an allowed pass":    {allowed, upsCase{ok: true}},
		"a build error beside it":           {allowed, upsCase{"  FAIL\n", "  FAIL x [build failed]\n", false}},
		"a timeout beside it":               {allowed, upsCase{"  FAIL\n", "  panic: test timed out after 10m0s\n", false}},
		"no Defender event":                 {allowed, upsCase{"event 1116", "an event", false}},
		"an event for another folder":       {allowed, upsCase{"Temp\\" + blocked, "Temp\\Other", false}},
		"another failure text":              {allowed, upsCase{"contains a virus or", "is", false}},
		"no later pass":                     {allowed, upsCase{run(upsTestsA, "", 0), "", false}},
		"the pass came before":              {head + run(upsTestsA, "", 0) + whole() + second + item, upsCase{}},
		"no item":                           {allowed, upsCase{item, "", false}},
		"two items":                         {allowed + item, upsCase{}},
		"an item of a test that passed":     {allowed + "- `" + other + "`\n", upsCase{}},
		"two failed tests, one event":       {allowed, upsCase{fails(blocked), fails(blocked, other), false}},
		"a failed test without a rule":      {allowed, upsCase{fails(blocked), fails(blocked, "TestOther"), false}},
		"one test fails twice in a run":     {allowed, upsCase{fails(blocked), fails(blocked, blocked), false}},
		"a failure outside every run":       {allowed + "  --- FAIL: " + blocked + " (1.0s)\n", upsCase{}},
		"an event outside every run":        {allowed + event(blocked), upsCase{}},
		"the event in the run that passed":  {head + run(upsTestsA, "", 1, fails(blocked)) + run(upsTestsA, "", 0, event(blocked)) + second + item, upsCase{}},
		"two events in one run":             {head + run(upsTestsA, "", 1, fails(blocked), event(blocked), event(blocked)) + run(upsTestsA, "", 0) + second + item, upsCase{}},
		"mixed tests, each in its run":      {mixed, upsCase{ok: true}},
		"mixed, one event in the other run": {mixed, upsCase{fails(other), fails(other) + event(blocked), false}},
		"mixed, one failure without a run":  {mixed, upsCase{fails(other), fails(blocked), false}},

		"still blocked, passed in WSL":       {stays, upsCase{ok: true}},
		"Defender, passed alone":             {head + times(3, whole) + second + alone() + bootOK + item, upsCase{ok: true}},
		"alone, no ok line":                  {head + times(3, whole) + second + run(boot, onD, 0) + item, upsCase{}},
		"alone, another package":             {head + times(3, whole) + second + strings.Replace(alone(), "boot/`", "cli/`", 1) + bootOK + item, upsCase{}},
		"alone, its pass is cached":          {head + times(3, whole) + second + alone() + strings.Replace(bootOK, "9.1s", "(cached)", 1) + item, upsCase{}},
		"alone, in another module":           {head + times(3, whole) + second + alone() + strings.Replace(bootOK, harness, "example.com/src/harness/internal/", 1) + item, upsCase{}},
		"alone, a package below it passes":   {head + times(3, whole) + second + alone() + strings.Replace(bootOK, "boot\t", "boot/plugins\t", 1) + item, upsCase{}},
		"alone, no slash at its end":         {bare(retried), upsCase{ok: true}},
		"no slash, another module":           {bare(retried), upsCase{okBoot, strings.Replace(okBoot, harness, "example.com/src/harness/internal/", 1), false}},
		"no slash, the repository's other":   {bare(retried), upsCase{okBoot, strings.Replace(okBoot, "src/harness", "tools/harness-gate", 1), false}},
		"no slash, a package below it":       {bare(retried), upsCase{okBoot, okBoot + okKey, false}},
		"no slash, a package above it":       {bare(retried), upsCase{okBoot, okBoot + strings.Replace(okBoot, "/boot", "", 1), false}},
		"no slash, a longer name":            {bare(retried), upsCase{okBoot, okBoot + strings.Replace(okBoot, "boot", "bootstrap", 1), false}},
		"no slash, still blocked":            {bare(stays), upsCase{ok: true}},
		"alone, only that test":              {head + times(3, whole) + second + run(strings.Replace(boot, "=1", "=1 -run '"+blocked+"'", 1), onD, 0, okBoot) + item, upsCase{}},
		"alone after one whole run":          {head + whole() + second + alone() + bootOK + item, upsCase{}},
		"a fourth run alone":                 {head + times(3, whole) + second + times(3, alone) + bootOK + item, upsCase{}},
		"passed on another head":             {head + times(3, whole) + second + strings.Replace(bootOK, onD, " on "+upsFixO[:7], 1) + item, upsCase{}},
		"passed, no head":                    {head + times(3, whole) + second + strings.Replace(bootOK, onD, "", 1) + item, upsCase{}},
		"one event in two runs":              {reused(stays, blocked+`12\d+`), upsCase{}},
		"WSL at once":                        {head + whole() + second + wsl + stuck, upsCase{}},
		"WSL without the runs alone":         {head + times(3, whole) + second + wsl + stuck, upsCase{}},
		"five whole runs and one alone":      {head + times(5, whole) + second + alone() + wsl + stuck, upsCase{}},
		"still blocked, passed there too":    {stays, upsCase{wsl, bootOK + wsl, false}},
		"still blocked, not said so":         {stays, upsCase{"`blocked on Windows`", "", false}},
		"still blocked, WSL on another head": {stays, upsCase{"WSL" + onD, "WSL on " + upsFixO[:7], false}},
		"still blocked, no WSL run":          {stays, upsCase{wsl, "", false}},
		"still blocked, WSL shows no pass":   {stays, upsCase{passes(blocked), okBoot, false}},
		"still blocked, but called passed":   {stays, upsCase{"`blocked on Windows`", "`blocked on Windows`, passed on Windows", false}},

		"skipped in the later whole run":     {allowed, upsCase{run(upsTestsA, "", 0), run(upsTestsA, "", 0, skips(blocked)), false}},
		"skipped, then an allowed pass":      {allowed, upsCase{run(upsTestsA, "", 0), run(upsTestsA, "", 0, skips(blocked)) + run(upsTestsA, "", 0), true}},
		"skipped alone, with an ok line":     {head + times(3, whole) + second + run(boot, onD, 0, skips(blocked), okBoot) + item, upsCase{}},
		"skipped alone, then passed alone":   {head + times(3, whole) + second + run(boot, onD, 0, skips(blocked), okBoot) + bootOK + item, upsCase{ok: true}},
		"skipped in one of the six":          {head + times(3, whole) + second + alone() + run(boot, onD, 0, skips(blocked), okBoot) + alone() + wsl + stuck, upsCase{}},
		"still blocked, skipped in WSL":      {stays, upsCase{passes(blocked), skips(blocked), false}},
		"skipped and passed in one run":      {stays, upsCase{passes(blocked), passes(blocked) + skips(blocked), false}},
		"a test of P-201 (3) skipped":        {allowed, upsCase{run(upsTestsA, "", 0), run(upsTestsA, "", 0, skips("TestEgressCensus")), false}},
		"skipped, beside the exit code":      {allowed, upsCase{run(upsTestsA, "", 0), strings.TrimSpace(run(upsTestsA, "", 0)) + ", --- SKIP: " + blocked + " (0s)\n", false}},
		"skipped, before the exit code":      {allowed, retry(" --- SKIP: " + blocked + " (0s)")},
		"skipped, said in words":             {allowed, retry("", "  "+blocked+" was skipped\n")},
		"skipped, said beside the command":   {allowed, retry(", " + blocked + " skipped")},
		"skipped, on the line of the code":   {allowed, retry("", "  exit code 0, SKIP "+blocked+"\n")},
		"skipped, after another's pass":      {allowed, retry("", "  --- PASS: "+other+" (1s) --- SKIP: "+blocked+" (0s)\n")},
		"skipped, before another's pass":     {allowed, retry("", "  --- SKIP: "+blocked+" (0s) --- PASS: "+other+" (1s)\n")},
		"skipped, in a table":                {allowed, retry("", "  | --- SKIP: "+blocked+" | 0s |\n")},
		"skipped, a subtest of it":           {allowed, retry("", "  --- PASS: "+blocked+" (1s)\n      --- SKIP: "+blocked+"/web (0s)\n")},
		"passed, each on its line":           {allowed, upsCase{run(upsTestsA, "", 0), run(upsTestsA, "", 0, passes(other), passes(blocked), "      --- PASS: "+blocked+"/web (0s)\n"), true}},
		"failed, after another's pass":       {allowed, retry("", "  --- PASS: "+other+" (1s) --- FAIL: "+blocked+" (1s)\n")},
		"failed, in small letters":           {allowed, retry("", "  --- fail: "+blocked+" (1s)\n")},
		"failed, only a subtest":             {allowed, retry("", "  - --- FAIL: "+blocked+"/web (1s)\n")},
		"skipped alone, beside the command":  {head + times(3, whole) + second + run(boot, onD+" --- SKIP: "+blocked, 0, okBoot) + item, upsCase{}},
		"WSL, the pass beside the command":   {stays, upsCase{wsl, run(bootV, " in WSL"+onD+" --- PASS: "+blocked, 0), false}},
		"WSL, a pass and a skip on one line": {stays, upsCase{passes(blocked), "  --- PASS: " + blocked + " (2s) --- SKIP: " + blocked + " (0s)\n", false}},
		"a result below a heading":           {allowed, upsCase{second, second + nested + passes(blocked), false}},
		"an event below a heading":           {allowed, upsCase{second, second + nested + event(blocked), false}},
		"an exit code below a heading":       {allowed, upsCase{second, second + nested + "exit code 0\n", false}},
		"a heading above the items":          {allowed, upsCase{item, "\n#### Settled tests\n" + item, true}},
		"WSL in small letters":               {stays, wslAt(" in wsl"+onD, true)},
		"WSL with its distribution":          {stays, wslAt(" in WSL2 (`Ubuntu-24.04`)"+onD, true)},
		"WSL, its distribution first":        {stays, wslAt(" on Ubuntu-24.04 (WSL)"+onD, true)},
		"WSL, its distribution below":        {stays, upsCase{wsl, wsl + "  It ran in Ubuntu-24.04.\n", true}},
		"WSL in a heading, Linux beside it":  {stays, upsCase{wsl, "#### In WSL\n" + strings.Replace(wsl, "in WSL", "on Linux", 1), true}},
		"on Linux":                           {stays, wslAt(" on Linux"+onD, false)},
		"on linux, in small letters":         {stays, wslAt(" on linux"+onD, false)},
		"on Ubuntu":                          {stays, wslAt(" in Ubuntu-24.04"+onD, false)},
		"on Debian":                          {stays, wslAt(" on Debian"+onD, false)},
		"on Linux, after WSL":                {stays, wslAt(" on Linux after WSL"+onD, false)},
		"on Linux and in WSL":                {stays, wslAt(" on Linux and in WSL"+onD, false)},
		"on Linux, by the heading":           {stays, upsCase{wsl, "#### On Linux\n" + strings.Replace(wsl, " in WSL", "", 1), false}},
		"on Linux, WSL only below":           {stays, upsCase{wsl, strings.Replace(wsl, "in WSL", "on Linux", 1) + "  It ran in WSL.\n", false}},
		"WSL, a pass without -v":             {stays, upsCase{wsl, strings.Replace(wsl, " -v", "", 1), false}},
		"WSL, the whole command":             {stays, upsCase{wsl, run(upsTestsA, " in WSL"+onD, 0, passes(blocked)), false}},
		"a retry on Linux":                   {allowed, retry(" on Linux" + onD)},
		"a retry with a cached package":      {allowed, retry("", strings.Replace(okBoot, "9.1s", "(cached)", 1))},
		"a retry said to be cached":          {allowed, retry("", "  (cached)\n")},
		"a cached package below a heading":   {allowed, upsCase{second, second + nested + "(cached)\n", false}},
		"a retry with its package":           {allowed, upsCase{run(upsTestsA, "", 0), run(upsTestsA, "", 0, okBoot), true}},
		"a package of another module":        {allowed, retry("", strings.Replace(okBoot, harness, "example.com/src/harness/internal/", 1))},
		"a package it does not name":         {allowed, retry("", strings.Replace(okBoot, "boot", "host", 1))},
		"a package with a longer name":       {allowed, retry("", strings.Replace(okBoot, "boot", "bootstrap", 1))},
		"WSL said by the heading":            {stays, upsCase{wsl, "#### In WSL\n" + strings.Replace(wsl, " in WSL", "", 1), true}},
		"WSL, and what stays blocked":        {stays, upsCase{wsl, wsl + "  It stays blocked on Windows.\n", true}},
		"WSL under a heading for Windows":    {stays, upsCase{wsl, "#### On Windows\n" + wsl, false}},
		"WSL, not said":                      {stays, wslAt(onD, false)},
		"WSL and Windows":                    {stays, wslAt(" in WSL and on Windows"+onD, false)},
		"WSL, a line below names Windows":    {stays, upsCase{wsl, wsl + "  It ran on Windows.\n", false}},
		"the retry ran in wsl":               {allowed, retry(" in wsl" + onD)},
		"the retry ran at another commit":    {allowed, retry(" at " + upsFixO[:7])},
		"the retry ran On another commit":    {allowed, retry(" On " + strings.ToUpper(upsFixO[:9]))},
		"a retry in a container":             {allowed, upsCase{second, "#### In a container\n" + second, false}},
		"the retry ran on macOS":             {allowed, retry("", "  It ran on macOS.\n")},
		"another commit in the heading":      {allowed, upsCase{run(upsTestsA, "", 0), "#### On " + upsFixO[:7] + "\n" + run(upsTestsA, "", 0), false}},
		"another commit in a line below":     {allowed, retry("", "  It ran on "+upsFixO[:7]+".\n")},
		"a package fails below a heading":    {allowed, upsCase{second, second + nested + cliFails, false}},
		"the same, fenced":                   {allowed, upsCase{second, second + nested + "```\n" + cliFails + "```\n", false}},
		"the same, listed":                   {allowed, upsCase{second, second + nested + "- `" + strings.TrimSpace(cliFails) + "`\n", false}},
		"a bare FAIL below a heading":        {allowed, upsCase{second, second + nested + "FAIL\n", false}},
		"exit status 1 below a heading":      {allowed, upsCase{second, second + nested + "exit status 1\n", false}},
		"a package passes below a heading":   {allowed, upsCase{second, second + nested + "ok  \t" + upsRoot + "tools/harness-gate/closure\t1.0s\n", false}},
		"a listed package failure":           {allowed, retry("", "  - `"+strings.TrimSpace(cliFails)+"`\n")},
		"a package failure in a table":       {allowed, retry("", "  | FAIL | internal/cli |\n")},
		"a package that FAILED":              {allowed, retry("", "  internal/cli: FAILED\n")},
		"exit status 1 below exit 0":         {allowed, retry("", "  exit status 1\n")},
		"a failure said in words":            {allowed, retry("", "  "+blocked+" failed again\n")},
		"a package failure outside the runs": {allowed + cliFails, upsCase{}},
		"the package line of the failure":    {allowed, upsCase{"  FAIL\n", "  FAIL\n  FAIL\t" + harness + "boot\t9.1s\n", true}},
		"a failure of another package":       {allowed, upsCase{"  FAIL\n", "  FAIL\n  " + cliFails, false}},
		"the failed test's package is ok":    {allowed, upsCase{"  FAIL\n", "  FAIL\n" + okBoot, false}},
		"WSL before every run":               {head + wsl + times(3, whole) + second + times(3, alone) + stuck, upsCase{}},
		"WSL before the runs alone":          {head + times(3, whole) + second + wsl + times(3, alone) + stuck, upsCase{}},
		"WSL before the last run alone":      {head + times(3, whole) + second + times(2, alone) + wsl + alone() + stuck, upsCase{}},
		"WSL before and after":               {head + wsl + times(3, whole) + second + times(3, alone) + wsl + stuck, upsCase{ok: true}},
		"an allowed pass, no owner":          {allowed, upsCase{", owner Stage 22.10", "", false}},
		"an allowed pass, an owner unnamed":  {allowed, upsCase{"owner Stage 22.10", "owner not known; Stage 22.10 ran it", false}},
		"still blocked, no owner":            {stays, upsCase{", owner Stage 22.10", "", false}},
		"mixed, one of the items ownerless":  {mixed, upsCase{"- `" + other + "`, owner Stage 22.10", "- `" + other + "`", false}},
		"mixed, output in a Defender item":   {mixed, upsCase{item, item + bullet, false}},
		"mixed, output appended to an event": {mixed, upsCase{"unwanted software`", "unwanted software`, scrubbed output", false}},

		"the keychain test":                   {keychain, upsCase{ok: true}},
		"D has no self-check":                 {self, upsCase{}},
		"the key is in the output":            {keychain, upsCase{"0 lines;", "1 lines;", false}},
		"the output reached its limit":        {keychain, upsCase{"10936", "4194304", false}},
		"no key line":                         {keychain, upsCase{"provider key in", "the key in", false}},
		"an empty key line":                   {keychain, upsCase{bytes, "", false}},
		"no hash of the output":               {keychain, upsCase{"SHA-256 0", "SHA-256 ", false}},
		"no name of the output file":          {keychain, upsCase{".txt", "", false}},
		"a second error":                      {keychain, upsCase{"  FAIL\n", "      release_keychain_test.go:12: vendor calls 0\n  FAIL\n", false}},
		"an incomplete output":                {keychain, upsCase{"  FAIL\n", "  the run's stdout is incomplete: 5 bytes dropped\n  FAIL\n", false}},
		"a leak":                              {keychain, upsCase{"  FAIL\n", "  the run's output shows the key\n  FAIL\n", false}},
		"another owner":                       {keychain, upsCase{"Stage 22.9", "Stage 22.8", false}},
		"no passing run of the keychain test": {keychain, upsCase{keyPass, "", false}},
		"it was skipped alone":                {keychain, upsCase{"--- PASS", "--- SKIP", false}},
		"it passed on another head":           {keychain, upsCase{onD, " on " + upsFixO[:7], false}},
		"it passed only in a whole run":       {keychain, upsCase{keyPass, run(upsTestsA, "", 0, passes(upsKeyTest)), false}},
		"the unmade check is not named":       {keychain, upsCase{unmade, "", false}},
		"two failed runs, each with its file": {twice, upsCase{ok: true}},
		"two failed runs, one file name":      {reused(twice, `out-\d+\.txt`), upsCase{}},
		"two failed runs, one hash":           {reused(twice, `\d{64}`), upsCase{}},
		"two failed runs, one with evidence":  {keychain, upsCase{keyPass, run(keyRun, onD, 1, fails(upsKeyTest)) + keyPass, false}},
		"the evidence of both in one run":     {keychain, upsCase{keyPass, run(keyRun, onD, 1, fails(upsKeyTest), key(bytes), key(bytes)) + keyPass, false}},
		"its evidence in the run that passed": {keychain, upsCase{passes(upsKeyTest), passes(upsKeyTest) + key(bytes), false}},
		"its evidence in the item":            {keychain + key(bytes), upsCase{}},
		"ten runs alone":                      {keychain, upsCase{keyPass, times(9, keyFail) + keyPass, true}},
		"eleven runs alone":                   {keychain, upsCase{keyPass, times(10, keyFail) + keyPass, false}},
		"eleven, one more passing":            {keychain, upsCase{keyPass, times(9, keyFail) + keyPass + keyPass, false}},
		"three whole runs and ten alone":      {head + first + times(2, func() string { return run(upsTestsA, "", 1, fails(upsKeyTest), key(bytes)) }) + second + times(9, keyFail) + keyPass + keyItem, upsCase{ok: true}},
		"a line below the first failure line": {keychain, upsCase{end, below(1), false}},
		"the same outside the fence":          {keychain, upsCase{"  - output", "          {\"type\":\"x\"}\n  - output", false}},
		"a listed line of its output":         {keychain, upsCase{"  - output", bullet + "  - output", false}},
		"the same, not indented":              {keychain, upsCase{"  - output", bullet[2:] + "  - output", false}},
		"a listed line above the failure":     {keychain, upsCase{"  ```\n  --- FAIL", bullet + "  ```\n  --- FAIL", false}},
		"output beside the command":           {keychain, upsCase{"`: exit code 1", "`: exit code 1, scrubbed output", false}},
		"output on the line of the exit code": {keychain, upsCase{"  FAIL\n", "  FAIL\n  exit code 1 scrubbed output\n", false}},
		"output on the error line":            {keychain, upsCase{": not found`", ": not found` scrubbed output", false}},
		"output on the key line":              {keychain, upsCase{bytes, bytes + "; scrubbed output", false}},
		"output on the line of its file":      {keychain, upsCase{", SHA-256", ", scrubbed output, SHA-256", false}},
		"output on the line of a fence":       {keychain, upsCase{"  ```\n  --- FAIL", "  ``` scrubbed output\n  --- FAIL", false}},
		"a listed line in the item":           {keychain + bullet, upsCase{}},
		"a listed line after the item":        {keychain + bullet[2:], upsCase{}},
		"a listed line above the runs":        {keychain, upsCase{head, head + bullet, false}},
		"another owner beside the right one":  {keychain, upsCase{"owner Stage 22.9", "owner Stage 22.8, by Stage 22.9", false}},
		"output under a heading":              {keychain, upsCase{second, nested + loose + second, false}},
		"listed output under a heading":       {keychain, upsCase{second, nested + bullet[2:] + second, false}},
		"fenced output under a heading":       {keychain, upsCase{second, nested + "```\n" + loose + "```\n" + second, false}},
		"output under a second heading":       {keychain, upsCase{second, nested + "\n##### Its command\n" + loose + second, false}},
		"output in a heading":                 {keychain, upsCase{second, "#### scrubbed output\n" + second, false}},
		"output under a later run":            {keychain, upsCase{second, second + loose, false}},
		"output under the run that passed":    {keychain, upsCase{keyPass, keyPass + bullet, false}},
		"output below a heading at the end":   {keychain, upsCase{keyItem, "\n" + nested + loose + keyItem, false}},
		"plain headings between the runs":     {keychain, upsCase{second, nested + second + "\n#### Settled tests\n", true}},
		"prose above the runs":                {keychain, upsCase{head, head + "The agent of Stage 22.10 ran both commands; its logs stay on the machine.\n\n", true}},
		"listed output above the runs":        {keychain, upsCase{head, head + bullet[2:], false}},
		"it passed in a run of its package":   {keychain, upsCase{keyPass, run(strings.Replace(keyRun, " -run '^"+upsKeyTest+"$'", "", 1), onD, 0, passes(upsKeyTest)), false}},
		"it passed, its name not anchored":    {keychain, upsCase{keyPass, strings.Replace(keyPass, "$' ", "' ", 1), false}},
		"it passed among others":              {keychain, upsCase{keyPass, strings.Replace(keyPass, "'^", "'^"+resume+"$|^", 1), false}},
		"it passed under a second selector":   {keychain, upsCase{keyPass, strings.Replace(keyPass, " -run ", " -run '^TestX$' -run ", 1), false}},
		"it passed in WSL":                    {keychain, upsCase{keyPass, strings.Replace(keyPass, onD, " in WSL"+onD, 1), false}},
		"it passed below a heading for both":  {keychain, upsCase{keyPass, "#### On Windows and in WSL\n" + keyPass, false}},
		"the same, its host said":             {keychain, upsCase{keyPass, "#### On Windows and in WSL\n" + strings.Replace(keyPass, onD, " on Windows"+onD, 1), true}},
		"by itself, with its package":         {byItself, upsCase{ok: true}},
		"the same, no slash at its end":       {bare(byItself), upsCase{ok: true}},
		"no slash, the package above it":      {bare(byItself), upsCase{okKey, okKey + okBoot, false}},
		"no slash, builtin of another module": {bare(byItself), upsCase{okKey, strings.Replace(okKey, harness, "example.com/src/harness/internal/", 1), false}},
		"no slash, a name that starts so":     {bare(byItself), upsCase{okKey, strings.Replace(okKey, "builtin", "builtins", 1), false}},
		"no slash beside package runs":        {bare(both(10)), upsCase{ok: true}},
		"it passed without -v":                {keychain, upsCase{keyPass, strings.Replace(keyPass, " -v", "", 1), false}},
		"it passed in wsl":                    {keychain, passedAt(" in wsl" + onD)},
		"it passed in Wsl":                    {keychain, passedAt(" in Wsl" + onD)},
		"it passed in Linux":                  {keychain, passedAt(" in linux" + onD)},
		"it passed on both":                   {keychain, passedAt(" on Windows and in wsl" + onD)},
		"it passed, not on Windows":           {keychain, passedAt(" not on Windows" + onD)},
		"it passed on Windows":                {keychain, upsCase{keyPass, strings.Replace(keyPass, onD, " on windows"+onD, 1), true}},
		"it passed below a heading for WSL":   {keychain, upsCase{keyPass, "#### In wsl\n" + keyPass, false}},
		"the same, a heading between":         {keychain, upsCase{keyPass, "### In WSL\n#### The second run\n" + keyPass, false}},
		"it passed after the runs in WSL":     {keychain, upsCase{keyPass, "#### In WSL\n#### On Windows\n" + keyPass, true}},
		"WSL beside its exit code":            {keychain, upsCase{keyPass, strings.Replace(keyPass, ": exit code 0\n", "\n  exit code 0 in wsl\n", 1), false}},
		"subtests beside its failure":         {keychain, upsCase{"  FAIL\n", subtests + "  FAIL\n", true}},
		"subtests in a run that passed":       {keychain, upsCase{second, second + run(upsTestsA, "", 0, subtests), true}},
		"a subtest that it does not have":     {keychain, upsCase{"  FAIL\n", "      --- PASS: " + upsKeyTest + "/scrubbed (0s)\n  FAIL\n", false}},
		"output as the name of a subtest":     {keychain, upsCase{"  FAIL\n", "      --- PASS: " + other + "/{\"type\":\"x\"} (0s)\n  FAIL\n", false}},
		"output beside a subtest":             {keychain, upsCase{"  FAIL\n", strings.TrimSpace(subtest) + " scrubbed output\n  FAIL\n", false}},
		"output on a fence above the runs":    {keychain, upsCase{head, head + "``` scrubbed output\n```\n", false}},
		"ten by itself beside package runs":   {both(10), upsCase{ok: true}},
		"eleven by itself beside them":        {both(11), upsCase{}},
		"package runs in place of its pass":   {both(1), upsCase{keyPass, "", false}},
		"output in the item":                  {keychain + "  ```\n  {}\n  ```\n", upsCase{}},
		"the block has the test's key":        {keychain + "  " + upsKeyWord + "-x\n", upsCase{}},
		"the block has a credential's value":  {keychain + "  EXAMPLE_TOKEN=not-a-real-value\n", upsCase{}},
	} {
		wctVerdict(t, name, upsRunsOnD(k.of(t, k.good), upsFixD, false), k.ok)
	}

	// Text of the evidence in a refusal's message would reach the suite's log.
	const canary = "Canary7f3a"
	quiet := func(name string, err error) {
		wctVerdict(t, name, err, false)
		if err != nil && strings.Contains(err.Error(), canary) {
			t.Errorf("%s: the message repeats the evidence: %v", name, err)
		}
	}
	for name, k := range map[string]struct {
		good string
		upsCase
	}{
		"the error":             {keychain, upsCase{old: upsKeySays, new: canary}},
		"a second error":        {keychain, upsCase{old: "  FAIL\n", new: "  release_keychain_test.go:12: " + canary + "\n"}},
		"the key line":          {keychain, upsCase{old: bytes, new: canary}},
		"the key line's end":    {keychain, upsCase{old: bytes, new: bytes + canary}},
		"a listed line":         {keychain, upsCase{old: "  - output", new: "  - " + canary + "\n  - output"}},
		"the item":              {keychain, upsCase{old: unmade, new: unmade + "  " + canary + "\n"}},
		"the output file":       {strings.ReplaceAll(reused(twice, `out-\d+\.txt`), "out-", canary+"-"), upsCase{}},
		"an event":              {allowed, upsCase{old: "Temp\\" + blocked, new: "Temp\\" + canary}},
		"a failed test":         {allowed, upsCase{old: fails(blocked), new: fails(blocked, "Test"+canary)}},
		"two results":           {allowed, upsCase{old: "  FAIL\n", new: "  --- PASS: Test" + canary + "\n  --- PASS: Test" + canary + "\n"}},
		"a command":             {clean, upsCase{old: "./tools/catalog/", new: canary}},
		"beside a command":      {allowed, retry(" " + canary)},
		"beside a result":       {allowed, retry("", "  --- SKIP: Test"+canary+" "+canary+"\n")},
		"a subtest":             {allowed, retry("", "  - --- FAIL: Test"+canary+"/"+canary+"\n")},
		"below a heading":       {keychain, upsCase{old: second, new: nested + canary + "\n" + second}},
		"a heading":             {keychain, upsCase{old: second, new: "#### " + canary + "\n" + second}},
		"another host below":    {allowed, retry("", "  in WSL "+canary+"\n")},
		"a failure in words":    {allowed, retry("", "  Test"+canary+" failed\n")},
		"a package":             {allowed, upsCase{old: "  FAIL\n", new: "  FAIL\t" + canary + "/cli\t1s\n"}},
		"evidence below one":    {allowed, upsCase{old: second, new: second + nested + "--- FAIL: Test" + canary + "\n"}},
		"a line with a command": {clean, upsCase{old: "| `" + upsTestsB + "`", new: canary + " " + upsTestsB}},
		"another head":          {keychain, upsCase{old: onD, new: " on " + upsFixO[:7] + " " + canary}},
		"two exit codes":        {clean, upsCase{old: "exit 0", new: "exit 0, exit 1 " + canary}},
		"evidence in no run":    {allowed + "  - event 1116 " + canary + "\n", upsCase{}},
		"an item of no failure": {allowed + "- Test" + canary + "\n", upsCase{}},
		"beside a leak":         {keychain, upsCase{old: "  FAIL\n", new: "  the run's output shows the key " + canary + "\n"}},
		"a credential":          {keychain + "  EXAMPLE_TOKEN=" + canary + "\n", upsCase{}},
	} {
		block := k.of(t, k.good)
		if !strings.Contains(block, canary) {
			t.Fatalf("%s: the block has no %s", name, canary)
		}
		quiet("quiet on "+name, upsRunsOnD(block, upsFixD, false))
	}
	for name, table := range map[string]string{
		"a column":    "| W | Before | Run id | " + canary + " |\n",
		"a short row": "| W | Before | Run id | Result |\n|---|---|---|---|\n| " + canary + " |\n",
		"two runs":    "| W | Before | Run id | Result |\n|---|---|---|---|\n| w | none | 52000000001 52000000002 | " + canary + " |\n",
	} {
		_, _, err := upsDispatchRows("### Dispatches\n\n" + table)
		quiet("quiet on "+name, err)
	}
	quiet("quiet on a result", upsQualifies([]upsRow{{"52000000003", upsFixW, canary}}, nil, "52000000003", upsFixW))
	quiet("quiet on a line set aside", upsQualifies([]upsRow{{"52000000003", upsFixW, "success"}}, []string{"52000000003 is superseded " + canary}, "52000000003", upsFixW))

	for name, k := range map[string]upsCase{
		"the keychain test at D checks itself": {ok: true},
		"the PR counts by hand":                {checked, bytes, false},
		"two failures with one declaration":    {keyPass, run(keyRun, onD, 1, fails(upsKeyTest)) + keyPass, false},
		"two failures, each declared":          {keyPass, run(keyRun, onD, 1, fails(upsKeyTest), key(checked)) + keyPass, true},
		"twenty lines of its output":           {end, below(20), true},
		"twenty-one lines of its output":       {end, below(21), false},
		"twenty listed lines of its output":    {"  - output", strings.Repeat(bullet, 20) + "  - output", true},
		"twenty-one listed lines":              {"  - output", strings.Repeat(bullet, 21) + "  - output", false},
		"twenty in the fence, one listed":      {end, strings.Replace(below(20), "  - `release", bullet+"  - `release", 1), false},
		"a variable scrubbed to its name":      {end, "  FAIL\n  EXAMPLE_TOKEN=<EXAMPLE_TOKEN>\n  ```\n  - `release", true},
		"twenty lines beside subtests":         {end, strings.Replace(below(20), "  FAIL\n", subtests+"  FAIL\n", 1), true},
		"twenty-one lines beside subtests":     {end, strings.Replace(below(21), "  FAIL\n", subtests+"  FAIL\n", 1), false},
		"twenty lines under a heading":         {second, nested + strings.Repeat(loose, 20) + second, true},
		"twenty-one lines under a heading":     {second, nested + strings.Repeat(loose, 21) + second, false},
		"twenty in the run, one under it":      {second, strings.Repeat(bullet, 20) + nested + loose + second, false},
		"one line under a run without failure": {second, second + loose, false},
		"text after the declaration":           {checked, checked + ", scrubbed output", false},
	} {
		wctVerdict(t, "checked by itself: "+name, upsRunsOnD(k.of(t, self), upsFixD, true), k.ok)
	}
	const checks = "h.Stdout.Dropped() h.Stderr.Dropped() the run's output shows the key\n"
	for src, want := range map[string]bool{checks + upsKeySays: true, upsKeySays + checks: false, "h.Stdout.Dropped()" + upsKeySays: false, checks: false} {
		if got := upsSelfChecks(src); got != want {
			t.Errorf("%q checks itself: %v", src, got)
		}
	}
	for _, test := range []string{"TestReferenceIsCurrent", "TestEveryReasonHasAStatus", "TestCataloguesEqualCommittedFiles", "TestRunWritesTheCataloguesIntoOut", "TestEgressCensus"} {
		wctVerdict(t, test+" set aside", upsRunsOnD(strings.ReplaceAll(allowed, blocked, test), upsFixD, false), false)
	}

	for _, k := range []struct {
		module, arg, pkg string
		names            bool
	}{
		{"src/harness", "./internal/boot", "src/harness/internal/boot", true},
		{"src/harness", "./internal/boot/", "src/harness/internal/boot", true},
		{"src/harness", "./internal/boot/...", "src/harness/internal/boot", true},
		{"src/harness", "./internal/boot/...", "src/harness/internal/boot/builtin", true},
		{"src/harness", "./internal/boot/...", "src/harness/internal/bootstrap", false},
		{"src/harness", "./internal/boot/...", "src/harness/internal", false},
		{"src/harness", "./internal/boot", "src/harness/internal/boot/builtin", false},
		{"src/harness", "./internal/boot", "src/harness/internal/bootstrap", false},
		{"src/harness", "internal/boot", "src/harness/internal/boot", false}, // go test reads it as a package of the standard library
		{"tools/harness-gate", "./...", "tools/harness-gate", true},
		{"tools/harness-gate", "./...", "tools/harness-gate/closure", true},
		{"tools/harness-gate", "./...", "tools/harness-gate-old", false},
		{"tools/harness-gate", "./...", "src/harness/internal/boot", false},
	} {
		if got := upsNames("GOWORK=off go -C "+k.module+" test -count=1 "+k.arg, upsRoot+k.pkg); got != k.names {
			t.Errorf("%s in %s names %s: %v", k.arg, k.module, k.pkg, got)
		}
	}

	r := mcrRun{line: "go test", out: "ok  \t" + harness + "ui/msg\t1.0s\nok  \t" + harness + "ui/settings\t1.0s\n"}
	wctVerdict(t, "a command on D", upsCommand(r, "internal/ui/msg", "internal/ui/settings"), true)
	for what, old := range map[string]string{"a package of another module": harness, "a cached package": "1.0s"} {
		other := mcrRun{line: r.line, out: strings.Replace(r.out, old, map[string]string{harness: "example.com/src/harness/internal/", "1.0s": "(cached)"}[old], 1)}
		wctVerdict(t, what, upsCommand(other, "internal/ui/msg", "internal/ui/settings"), false)
	}
	wctVerdict(t, "a package that did not run", upsCommand(r, "internal/x/sessionshare"), false)
	r.code = 1
	wctVerdict(t, "a command that fails", upsCommand(r), false)
}

// upsMergedRuns is the block of #1020 as it merged.
const upsMergedRuns = `### Runs on D (P-252)

P-201 (4)'s two test commands, run by Stage 22.10's agent on windows/amd64 (go1.27.5) in a clean detached worktree of D = ` + "`c38824892d50da4a72dad203f9e3a7bf4b72d494`" + `, 2026-12-29 07:03 to 07:09 UTC, one after the other:

| Command | Exit code | Whole output (kept outside the repository), SHA-256 |
| --- | --- | --- |
| ` + "`GOWORK=off go -C src/harness test -count=1 ./internal/boot/... ./internal/cli/... ./internal/update/... ./internal/ui/product/ ./internal/ui/msg/ ./internal/archtest/... ./tools/catalog/` | 0 | `1-d-tests.txt`, `836f6e8f19cb01c0d9b8adc80758d49b27f65ab7b215dfc9353acfabc9da8b3a`" + ` |
| ` + "`GOWORK=off go -C tools/harness-gate test -count=1 ./closure/ ./acceptance/` | 0 | `2-d-gate-packages.txt`, `9aa84a0d0ec47876c582806cb626c268eb47e552d676b2144bca315561ebeb25`" + ` |

No test failed, so none was repeated, blocked on Windows or set aside.

`

func TestUpsEvidenceRunsInATable(t *testing.T) {
	const (
		d     = "c38824892d50da4a72dad203f9e3a7bf4b72d494"
		fileA = "`1-d-tests.txt`, `836f6e8f19cb01c0d9b8adc80758d49b27f65ab7b215dfc9353acfabc9da8b3a`"
		cellA = "| 0 | " + fileA
		rule  = "| --- | --- | --- |\n"
		codes = "| Command | Exit code |"
	)
	for name, k := range map[string]upsCase{
		"as #1020 has it":                {ok: true},
		"the code in bold":               {cellA, "| **0** | " + fileA, true},
		"the code in a span":             {cellA, "| `0` | " + fileA, true},
		"the word beside the code":       {cellA, "| exit 0 | " + fileA, true},
		"where it ran, beside the code":  {cellA, "| 0 (on Windows) | " + fileA, true},
		"the file and its hash apart":    {fileA, strings.Replace(fileA, ", ", " | ", 1), true},
		"the first fails, unexplained":   {cellA, "| **1** | " + fileA, false},
		"the second fails":               {"| 0 | `2-d", "| **1** | `2-d", false},
		"no code":                        {cellA, "| | " + fileA, false},
		"two codes":                      {cellA, "| 0, then 1 | " + fileA, false},
		"another code beside it":         {cellA, "| 0 (exit 1) | " + fileA, false},
		"another code in the next cell":  {fileA, "exit 1", false},
		"another code below":             {"\nNo test failed", "\nexit code 1\nNo test failed", false},
		"a test's result beside it":      {cellA, "| 0 (one test skipped) | " + fileA, false},
		"output beside the file":         {fileA, fileA + " scrubbed output", false},
		"the number under another head":  {codes, "| Command | Failures |", false},
		"the heads in another order":     {codes, "| Exit code | Command |", false},
		"no heads":                       {codes + " Whole output (kept outside the repository), SHA-256 |\n" + rule, "", false},
		"no rule below the heads":        {rule, "", false},
		"the row outside the table":      {rule, rule + "\n", false},
		"a failure below the table":      {"\nNo test failed", "\nFAIL\nNo test failed", false},
		"another commit":                 {d, upsFixO, false},
		"the table only shown, in fence": {codes, "```\n" + codes, false},
	} {
		wctVerdict(t, name, upsRunsOnD(k.of(t, upsMergedRuns), d, true), k.ok)
	}

	// The row's file is the one that a failed run of the keychain test has to name.
	failed := "D " + d + "\n\n" + codes + " Output |\n" + rule + "| `" + upsTestsA + "` | 1 | " + fileA + " |\n\n```\n--- FAIL: " + upsKeyTest + " (1.0s)\nFAIL\n```\n" +
		"- `release_keychain_test.go:183: " + upsKeySays + "`\n- " + upsKeyLine + "checked by the test, nothing dropped\n" +
		"- `" + upsTestsB + "`: exit code 0\n- `GOWORK=off go -C src/harness test -count=1 -v -run '^" + upsKeyTest + "$' ./internal/boot/builtin/` on " + d[:7] + ": exit code 0\n" +
		"  `--- PASS: " + upsKeyTest + " (1.0s)`\n\n- `" + upsKeyTest + "`, owner Stage 22.9\n  For the failed run the check of the child's environment stays unmade.\n"
	for name, k := range map[string]upsCase{
		"the keychain test failed":    {ok: true},
		"the same, no file":           {fileA, "", false},
		"the same, a second file":     {"- `release_keychain", "- output `x.txt`, SHA-256 " + strings.Repeat("0", 64) + "\n- `release_keychain", false},
		"the same, output in the row": {fileA, fileA + " | scrubbed output", false},
	} {
		wctVerdict(t, name, upsRunsOnD(k.of(t, failed), d, true), k.ok)
	}

	piped := codes + " Output |\n" + rule + "| `" + strings.ReplaceAll(upsGateB, "|", `\|`) + "` | **1** | " + fileA + " |\n"
	tries, _, err := upsQuotedRuns(piped)
	wctVerdict(t, "a command with pipes", err, true)
	if err == nil && (len(tries) != 1 || tries[0].cmd != upsGateB || tries[0].exit != 1 || tries[0].kept != fileA) {
		t.Errorf("a command with pipes is read as %+v", tries)
	}
}

func TestUpsEvidenceGateCheck(t *testing.T) {
	const (
		ackRow  = "| `TestAckProbeJoinsTheSender` | 4.41 s, 4.91 s, 3.11 s | `ok`, 12.709 s | 0 | `TestAckProbeJoinsTheSender.txt`, `26c33fa8395c3c08134ba18aa50b40bcc9e2751258f12d02cfdc08c6b9a45f72` |\n"
		laneRow = "| `TestLaneQueueLapsesUnclaimedWindows` | 14.65 s, 14.07 s, 15.29 s | `ok`, 44.239 s | 0 | `TestLaneQueueLapsesUnclaimedWindows.txt`, `ba7da10313ede2baa988d73d5f9d38f011ccac18fdd832008d082c75847d5239` |\n"
		lane    = "--- FAIL: TestLaneQueueLapsesUnclaimedWindows (29.90s)\n"
		pkg     = "FAIL\t" + upsRoot + "tools/harness-gate\t729.876s\n"
		settled = "`The second command exited 1. Its two failed tests are outside #906's diff and pass 3 of 3 alone on <s>; settled by P-264.`\n"
	)
	rowB := "| `" + strings.ReplaceAll(upsGateB, "|", `\|`) + "` | **1** | `4-s-test-gate.txt`, `37219dfd6e71ffd9596a2da9bab158825f36feef251831e1e2f1346999a29a06` |\n"
	// The layout and the lines are #1020's.
	good := "### Gate check after the merge (P-252)\n\n" + settled +
		"\nStage 22.10's agent ran Forge's two gate commands on `<s>` = `" + upsSquash + "`, the code of T = `" + upsC + "`. The runs are this stage's agent's own and not Forge's gate.\n\n" +
		"| Command | Exit code | Whole output (kept outside the repository), SHA-256 |\n| --- | --- | --- |\n" +
		"| `" + upsGateA + "` | 0 (gofmt, vet and staticcheck pass) | `3-s-build-gate.txt`, `e65981a548c2c300f75ac54a4f756402bd095b3ff0d61d8e2f3a6310641f7ed0` |\n" + rowB +
		"\nThe second command without the table's escapes:\n\n```\n" + upsGateB + "\n```\n\nThe second command's failures:\n\n```\n" +
		"--- FAIL: TestAckProbeJoinsTheSender (11.58s)\n    --- FAIL: TestAckProbeJoinsTheSender/sends_and_exits (3.42s)\n" +
		"        ackprobe_test.go:157: got \"\", no acknowledgment holding \"tok-1\" arrived at 127.0.0.1:54987\n" + lane +
		"    lanequeue_test.go:613: C after A's window: exit 0, want 124:\n" + pkg + "```\n\n" +
		"- `tools/harness-gate` therefore has no `ok` line to quote.\n" +
		"- The exit code stays 1: P-264 (1) settles this run, and it does not count as a pass of the test gate on `<s>`.\n" +
		"- `second gate log: not kept`\n\n" +
		"Each failed test alone: `GOWORK=off go -C tools/harness-gate test -count=3 -v -timeout 30m -p=8 -run '^<Test>$' .`\n\n" +
		"| Test | Its three top-level passes | Package line | Exit | Log, SHA-256 |\n| --- | --- | --- | --- | --- |\n" + ackRow + laneRow +
		"\n### Other\n"
	for name, k := range map[string]upsCase{
		"as #1020 has it":               {ok: true},
		"the first fails":               {"| 0 (gofmt", "| 1 (gofmt", false},
		"the second passes":             {"| **1** |", "| 0 |", false},
		"the second exits 2":            {"| **1** |", "| 2 |", false},
		"the second exits 1, plain":     {"| **1** |", "| 1 |", true},
		"no exit code":                  {"| **1** |", "| |", false},
		"no row of the second":          {rowB, "", false},
		"two rows of the second":        {rowB, rowB + rowB, false},
		"another skip list":             {"^(TestBudget", "^(TestLanediag", false},
		"another log":                   {"37219dfd", "37219dfe", false},
		"a third failed test":           {lane, lane + "--- FAIL: TestLanediag (1.00s)\n", false},
		"a third one's subtest":         {lane, lane + "    --- FAIL: TestLanediag/x (1.00s)\n", false},
		"one of the two is missing":     {lane, "", false},
		"one of the two is there twice": {lane, lane + lane, false},
		"no FAIL line of the package":   {pkg, "", false},
		"an ok line of the package":     {pkg, "ok  \t" + upsRoot + "tools/harness-gate\t729.876s\n", false},
		"both lines of the package":     {pkg, pkg + "ok  \t" + upsRoot + "tools/harness-gate\t729.876s\n", false},
		"a second failed package":       {pkg, pkg + "FAIL\t" + upsRoot + "tools/harness-gate/closure\t1.0s\n", false},
		"the package of a fork":         {pkg, strings.Replace(pkg, "smartpcr", "other", 1), false},
		"a build error":                 {pkg, pkg + "FAIL\t" + upsRoot + "tools/harness-gate/closure [build failed]\n", false},
		"a panic":                       {pkg, "panic: x\n" + pkg, false},
		"the command's last lines":      {pkg, "FAIL\n" + pkg + "FAIL\nexit status 1\n", true},
		"an ok line of another":         {pkg, pkg + "ok  \t" + upsRoot + "tools/harness-gate/closure\t1.0s\n", true},
		"a cached one of another":       {pkg, pkg + "ok  \t" + upsRoot + "tools/harness-gate/closure\t(cached)\n", false},
		"an ok line of another module":  {pkg, pkg + "ok  \texample.com/closure\t1.0s\n", false},
		"a failure below a heading":     {"\n### Other", "\n#### Output\n--- FAIL: TestLanediag (1.00s)\n### Other", false},
		"no result alone of one":        {laneRow, "", false},
		"one failed alone":              {"`ok`, 12.709 s | 0 |", "`FAIL`, 12.709 s | 1 |", false},
		"another log of one alone":      {"26c33fa8", "26c33fa9", false},
		"P-264 is not named":            {"; settled by P-264", "", false},
		"the merged commit in full":     {"alone on <s>", "alone on " + upsSquash, true},
		"settled on another commit":     {"alone on <s>", "alone on " + upsFixO, false},
		"called passed":                 {"\n### Other", "\nThe test gate passed on `<s>`.\n### Other", false},
		"a run on another commit":       {upsSquash, upsFixO, false},
		"T is not named":                {upsC, upsFixO, false},
		"presented as Forge's gate":     {" and not Forge's gate", "", false},
		"the lost log is not named":     {"second gate log: not kept", "", false},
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
		"- Compared paths, from `git diff --name-only s D -- tools/harness-gate/lanes/win.ps1`:\n  - `.github/a.yml` (3af59bafc): holds\n- Outcome: approved\n" +
		"superseded: review 11111111 on " + upsFixO + ", not approved, item (5); replaced by review 22222222 on " + d + "\n"
	for name, k := range map[string]upsCase{
		"the block":                    {ok: true},
		"no link":                      {now.URL, "22222222", false},
		"not approved":                 {"Outcome: approved", "Outcome: not approved", false},
		"no outcome":                   {"Outcome: approved", "", false},
		"no id for the first review":   {upsReview1 + " of ", "", false},
		"another id for it":            {upsReview1, "33333333", false},
		"a path is not listed":         {"  - `.github/a.yml` (3af59bafc): holds\n", "", false},
		"one path too many":            {"  - `.github/a.yml`", "  - `src/b.go`\n  - `.github/a.yml`", false},
		"a path in later prose":        {"Outcome: approved\n", "Outcome: approved\n- Observation: `src/b.go:72` prints the address\n", true},
		"a path in later prose alone":  {"  - `.github/a.yml` (3af59bafc): holds\n", "- Observation: `.github/a.yml` differs\n", false},
		"no list of compared paths":    {"- Compared paths", "- Paths", false},
		"two lists of compared paths":  {"- Outcome", "- Compared paths: `.github/a.yml`\n- Outcome", false},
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
		"the words of #1020's":   {"Made by an independent reviewer agent, which wrote none of the files.", "An independent reviewer agent made this review. It wrote none of the files under review and changed none.", true},
		"#1020's words, denied":  {"Made by an independent reviewer agent, which wrote none of the files.", "It is not true that an independent reviewer agent made this review. It wrote none of the files under review and changed none.", false},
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
