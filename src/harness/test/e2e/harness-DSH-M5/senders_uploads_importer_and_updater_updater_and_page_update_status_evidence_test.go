//go:build e2e

package e2e

// The judges of what Stage 22.10's merged pull request holds for this stage (P-252). Each
// takes text, as in the proof file, and TestUpsEvidence* hands it wrong ones.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/yamlx"
)

const (
	upsMask    = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-test-signing-thumbprint-mask-on-main" // Stage 22.8
	upsAfterE  = "src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_updater_post_merge_evidence_on_main"
	upsReadme  = "src/harness/test/e2e/harness-DSH-M5/README.md"
	upsTestsA  = "GOWORK=off go -C src/harness test -count=1 ./internal/boot/... ./internal/cli/... ./internal/update/... ./internal/ui/product/ ./internal/ui/msg/ ./internal/archtest/... ./tools/catalog/"
	upsTestsB  = "GOWORK=off go -C tools/harness-gate test -count=1 ./closure/ ./acceptance/"
	upsGateA   = "GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck"
	upsGateB   = "GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./..."
	upsKeyTest = "TestReleaseKeychainKeyNeverReachesAShellChild"
	upsKeySays = "the shell child wrote no environment dump"
	upsKeyFile = "src/harness/internal/boot/builtin/release_keychain_test.go"
	upsReview1 = "6523334302" // the review of e6493d31 on #906
)

// upsBlocked are the tests that Defender can block (P-252 (8)).
var upsBlocked = []string{"TestManagerFirstInstallJoinsTheBasePluginGroup", "TestAttachOnAFreshHomeLeavesTheProfileUnchanged",
	"TestModelAuthoredOffRefusesAttachBeforeConsent", "TestInstalledPluginRunsInTheShippedProfile", "TestSafeLaunchRefusesAttachAsSafeMode",
	"TestReleaseResumeDoesNotRestoreAnAttachedPlugin"}

// upsReviewed are the files of P-250 (3) and P-252 (4).
var upsReviewed = []string{"src/harness/internal/update", ":(exclude)src/harness/internal/update/*_test.go",
	"src/harness/internal/cli/cli.go", "src/harness/internal/cli/update.go", "src/harness/internal/cli/tree.go", "src/harness/internal/cli/update_process_test.go",
	"src/harness/internal/cli/update_process_linux_test.go", "src/harness/internal/cli/update_process_terminal_test.go",
	"src/harness/internal/ui/product/component.go", "src/harness/internal/ui/product/page.go", "src/harness/internal/boot/profile/bundles/web.yml",
	"src/harness/internal/archtest/testdata/egress/census.golden", "src/harness/internal/testkit/authsign", "src/harness/internal/testkit/updatefeed",
	"src/harness/internal/testkit/scenarios/updater_check_scenario_test.go", "tools/harness-gate/lanes/win.ps1", upsWorkflow,
	"src/harness/internal/testkit/web/redact.go", "src/harness/internal/testkit/web/web.go", "src/harness/internal/testkit/web/web_test.go",
	"src/harness/internal/testkit/web/lane_test.go", "src/harness/internal/testkit/web/lane_update_status_test.go"}

// upsTitled is the block under the one heading that starts with title, at any level.
func upsTitled(text, title string) (string, error) {
	h := regexp.MustCompile(`(?m)^#+ `+regexp.QuoteMeta(title)+`.*$`).FindAllString(strings.ReplaceAll(text, "\r\n", "\n"), -1)
	if len(h) != 1 {
		return "", fmt.Errorf("%d headings %q, want 1", len(h), title)
	}
	return upsBlock(text, h[0])
}

// ---- which run made the record (P-252 (2), (3)) ----

type upsCounted struct {
	run        int64
	d, w, blob string
}

// upsCountedRun is the run of the "Workflow file at dispatch" line whose head is the standing
// D, the one that the block of its runs names. The lines of a D that was replaced may stay. Two
// runs can have one commit, so a run is never looked up by its head.
func upsCountedRun(text string) (upsCounted, error) {
	block, err := upsTitled(text, "Runs on D (P-252)")
	if err != nil {
		return upsCounted{}, err
	}
	stands := strings.Join(slices.DeleteFunc(upsLines(block), regexp.MustCompile(`(?i)\b(replace[sd]?|superseded)\b`).MatchString), "\n")
	m := regexp.MustCompile(`(?m)^(?:- )?Workflow file at dispatch \(P-201 \(7\)\): run (\d+), head ([0-9a-f]{40}), main ([0-9a-f]{40}), blob ([0-9a-f]{40})\r?$`).FindAllStringSubmatch(text, -1)
	all := len(m)
	m = slices.DeleteFunc(m, func(l []string) bool { return !strings.Contains(stands, l[2]) })
	if len(m) != 1 {
		return upsCounted{}, fmt.Errorf(`%d of %d "Workflow file at dispatch" lines have the D of the runs on D, want 1`, len(m), all)
	}
	id, err := strconv.ParseInt(m[0][1], 10, 64)
	return upsCounted{id, m[0][2], m[0][3], m[0][4]}, err
}

// upsIdentity: GitHub gives that run the recorded id and head, on Stage 22.10's branch.
func upsIdentity(out string, c upsCounted) error {
	type run struct {
		DatabaseID                                     int64 `json:"databaseId"`
		HeadSha, HeadBranch, Event, Status, Conclusion string
		Attempt                                        int
	}
	var got run
	if err := wctJSON(out, &got); err != nil {
		return err
	}
	if want := (run{c.run, c.d, upsAfter, "workflow_dispatch", "completed", "success", 1}); got != want {
		return fmt.Errorf("the run is %+v, want %+v", got, want)
	}
	return nil
}

func upsSameRecord(file, filed, name, artifact string) error {
	if path.Base(file) != name || filed != artifact {
		return fmt.Errorf("the filed record %s (%d bytes) is not the run's artifact %s (%d bytes)", file, len(filed), name, len(artifact))
	}
	return nil
}

var upsRunID = regexp.MustCompile(`\b\d{8,}\b`)

// upsSetAside: a line of prose says of the run id that it is no evidence.
func upsSetAside(line, id string) bool {
	return slices.ContainsFunc(strings.Split(line, id)[1:], func(rest string) bool {
		if end := regexp.MustCompile(`;|\. |\b\d{8,}\b`).FindStringIndex(rest); end != nil {
			rest = rest[:end[0]]
		}
		return regexp.MustCompile(`(?i)not counted|(\bis|\bwas|[:,(])\s*(replaced|superseded)\b`).MatchString(rest)
	})
}

// upsDispatchTable: the counted run is the run of one row whose result is a success that
// nothing takes back, was not there before that dispatch, and every other run of the branch is
// listed with its head and why it is no evidence.
func upsDispatchTable(text string, c upsCounted, runs []upsDispatch) error {
	block, err := upsTitled(text, "Dispatches")
	if err != nil {
		return err
	}
	known := map[string]upsDispatch{}
	for _, r := range runs {
		known[strconv.FormatInt(r.ID, 10)] = r
	}
	id := strconv.FormatInt(c.run, 10)
	if r := known[id]; r.Head != c.d || r.checkout != "success" || r.swap != "success" {
		return fmt.Errorf("the branch's history has the counted run as %+v", r)
	}
	var col map[string]int
	before, ran := map[string]bool{}, map[string]string{} // ran: a run and the W of its row
	said := upsLines(strings.Replace(strings.ReplaceAll(text, "\r\n", "\n"), block, "", 1))
	for _, l := range upsLines(block) {
		if !strings.HasPrefix(l, "|") {
			said = append(said, l)
			continue
		}
		cells := upsCells(l)
		if col == nil {
			col = map[string]int{}
			for name, re := range map[string]string{"w": `\bW\b`, "before": `(?i)\bbefore\b`, "run": `(?i)^run id$`, "result": `(?i)^result$`} {
				col[name] = slices.IndexFunc(cells, regexp.MustCompile(re).MatchString)
				if col[name] < 0 {
					return fmt.Errorf("the Dispatches table has no column %q: %s", name, l)
				}
			}
			continue
		}
		if strings.Trim(l, "|-: ") == "" {
			continue
		}
		if len(cells) <= max(col["w"], col["before"], col["run"], col["result"]) {
			return fmt.Errorf("a short row: %s", l)
		}
		for _, b := range upsRunID.FindAllString(cells[col["before"]], -1) {
			before[b] = true
		}
		said = append(said, strings.Join(slices.Delete(slices.Clone(cells), col["before"], col["before"]+1), " "))
		made := slices.Compact(upsRunID.FindAllString(cells[col["run"]], -1)) // a link has it twice
		switch {
		case len(made) == 0:
			continue
		case len(made) > 1 || before[made[0]] || known[made[0]].ID == 0:
			return fmt.Errorf("the row's run is not one new run of the branch: %s", l)
		}
		if _, twice := ran[made[0]]; twice {
			return fmt.Errorf("two rows have the run %s", made[0])
		}
		ran[made[0]] = upsHash.FindString(cells[col["w"]])
		if res := cells[col["result"]]; made[0] == id && (!regexp.MustCompile(`\bsuccess\b`).MatchString(res) || regexp.MustCompile(`(?i)not counted|\bfail|\breplaced\b|\bsuperseded\b`).MatchString(res)) {
			return fmt.Errorf("the counted run's result is %q", res)
		}
	}
	if i := slices.IndexFunc(said, func(l string) bool { return upsSetAside(l, id) }); i >= 0 {
		return fmt.Errorf("the counted run is set aside: %s", said[i])
	}
	if w, ok := ran[id]; !ok || w != c.w {
		return fmt.Errorf("the counted run %s has a row %v with main at %q, want %s", id, ok, w, c.w)
	}
	for other, r := range known {
		cause := `not counted: (the branch moved \(.+\)|run not identified)|\breplaced\b`
		if r.checkout != "success" || r.swap != "success" {
			cause += `|(?i)\bfail`
		}
		if other != id && !slices.ContainsFunc(said, func(l string) bool {
			return strings.Contains(l, other) && strings.Contains(l, r.Head[:8]) && regexp.MustCompile(cause).MatchString(l)
		}) {
			return fmt.Errorf("run %s on %s is not listed with its cause", other, r.Head)
		}
	}
	return nil
}

// ---- the quoted runs (P-252 (3), (6), (8), (9)) ----

var (
	upsCode   = regexp.MustCompile("(?i)\\bexit(?:s| code)?:? `?(\\d+)\\b")
	upsResult = regexp.MustCompile("(?i)^\\W*exit(?:s| code)?:? `?\\d+\\b")
	upsRed    = regexp.MustCompile(`^\s*(--- )?FAIL\b`)
	upsStarts = regexp.MustCompile(`^(#|\||[-*] )`) // a heading, a table row or a list entry
)

// upsExits are the exit codes given for a command, one for each entry that quotes it. An
// entry quotes the whole command and no more, in a code span or on a line of its own, and gives
// its code on that line, or on a line that starts with it in the output directly below.
func upsExits(block, cmd string) (codes []int, err error) {
	lines, fenced := upsLines(block), false
	fence := func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "```") }
	for i, l := range lines {
		if fence(l) {
			fenced = !fenced
			continue
		}
		l = strings.ReplaceAll(l, `\|`, "|") // as a table row has to write it
		if !strings.Contains(l, cmd) {
			continue
		}
		before, after, span := strings.Cut(l, "`"+cmd+"`")
		if !span && strings.TrimPrefix(strings.TrimSpace(l), "$ ") != cmd {
			return nil, fmt.Errorf("this is not the command %s: %s", cmd, l)
		}
		said := ""
		if span {
			said = before + " " + after
		}
		in, closed, red := fenced, false, false
		for _, next := range lines[i+1:] {
			if fence(next) {
				if closed {
					break
				}
				in, closed = !in, in
				continue
			}
			result := upsResult.MatchString(next)
			if strings.Contains(next, "GOWORK=off ") || !in && (upsStarts.MatchString(next) || !result && strings.TrimSpace(next) != "") {
				break
			}
			if result {
				said += "\n" + next
			}
			red = red || upsRed.MatchString(next)
		}
		given := map[string]bool{}
		for _, m := range upsCode.FindAllStringSubmatch(said, -1) {
			given[m[1]] = true
		}
		if len(given) != 1 || red && given["0"] {
			return nil, fmt.Errorf("the exit codes %v are given for %s, a failure below it: %v", given, cmd, red)
		}
		for c := range given {
			n, _ := strconv.Atoi(c)
			codes = append(codes, n)
		}
	}
	if len(codes) == 0 {
		return nil, fmt.Errorf("the block does not quote %s", cmd)
	}
	return codes, nil
}

var (
	upsFailLine = regexp.MustCompile(`--- FAIL: (Test\w+)`)
	upsItemHead = regexp.MustCompile(`^(?:[-*] |\|).*?\b(Test\w+)`)
)

// upsRunsOnD: the second command exits 0, and the first does or each test that fails in it
// has one item, a list entry or a table row, that settles it. The block quotes one
// "--- FAIL:" line for each failed run. selfChecks: D holds Stage 22.9's change.
func upsRunsOnD(block, d string, selfChecks bool) error {
	first, err := upsExits(block, upsTestsA)
	second, err2 := upsExits(block, upsTestsB)
	if err := errors.Join(err, err2); err != nil {
		return err
	}
	if !strings.Contains(block, d) || !slices.Equal(second, []int{0}) || len(first) > 3 {
		return fmt.Errorf("the block names D: %v; the first command exits %v, the second %v", strings.Contains(block, d), first, second)
	}
	if m := regexp.MustCompile(`\[(build|setup) failed\]|(?m)^\s*panic: |test timed out after|is incomplete|shows the key|holds the (provider|plaintext) key`).FindString(block); m != "" {
		return fmt.Errorf("the block has %q, which nothing settles", m)
	}
	items, open := map[string]string{}, ""
	for _, l := range upsLines(block) {
		if strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "* ") || strings.HasPrefix(l, "|") || strings.HasPrefix(l, "#") {
			open = ""
			if m := upsItemHead.FindStringSubmatch(l); m != nil {
				open = m[1]
				if items[open] != "" {
					return fmt.Errorf("%s has two items", open)
				}
			}
		}
		if open != "" {
			items[open] += l + "\n"
		}
	}
	failed := map[string]int{}
	fails := upsFailLine.FindAllStringSubmatch(block, -1)
	for _, m := range fails {
		failed[m[1]]++
	}
	red := 0
	for _, c := range first {
		red += c
	}
	if (red > 0) != (len(fails) > 0) || red > len(fails) || len(items) != len(failed) || slices.Max(first) > 1 {
		return fmt.Errorf("the first command exits %v, with the failed tests %v and %d items", first, failed, len(items))
	}
	for test, n := range failed {
		if test == upsKeyTest {
			err = upsKeychain(block, items[test], d, n, len(first), selfChecks)
		} else {
			err = upsDefender(test, items[test], d, n, len(first))
		}
		if err != nil {
			return fmt.Errorf("%s is not settled: %w", test, err)
		}
	}
	return nil
}

// upsPasses counts the quoted passes of a test on d, on Windows and in WSL.
func upsPasses(test, item, d string) (windows, wsl int) {
	for _, l := range upsLines(item) {
		switch {
		case !regexp.MustCompile(`--- PASS: `+test+`\b`).MatchString(l) || !strings.Contains(l, d[:7]):
		case strings.Contains(l, "WSL"):
			wsl++
		default:
			windows++
		}
	}
	return windows, wsl
}

// upsDefender (P-252 (8)): each of the failed runs has a line with an event of its own. The
// whole command runs three times at most, then the package alone three times at most; only
// after all six may a pass in WSL stand in.
func upsDefender(test, item, d string, failed, whole int) error {
	if !slices.Contains(upsBlocked, test) {
		return errors.New("no rule sets its failure aside")
	}
	folders, lines := map[string]bool{}, 0
	for _, l := range upsLines(item) {
		m := regexp.MustCompile(`\b111[67]\b.*[\\/](` + test + `(?:_\w+)?\d+)[\\/].*\.exe`).FindStringSubmatch(l)
		if m != nil && strings.Contains(l, "contains a virus or potentially unwanted software") {
			folders[m[1]] = true
			lines++
		}
	}
	if len(folders) != failed || lines != failed {
		return fmt.Errorf("%d failed runs, and %d lines with a Defender event and its failure, for %d temporary directories", failed, lines, len(folders))
	}
	windows, wsl := upsPasses(test, item, d)
	if strings.Contains(item, "blocked on Windows") {
		if whole != 3 || failed != 6 || windows != 0 || wsl == 0 || regexp.MustCompile(`(?i)passed on Windows`).MatchString(item) {
			return fmt.Errorf("blocked on Windows after %d whole runs and %d failures, with %d passes there and %d in WSL on D; want 3, 6, 0 and 1", whole, failed, windows, wsl)
		}
		return nil
	}
	if windows == 0 || wsl != 0 || whole < 2 || failed >= whole && (whole < 3 || failed > 5) {
		return fmt.Errorf("%d passes on Windows and %d in WSL on D, after %d whole runs and %d failures", windows, wsl, whole, failed)
	}
	return nil
}

// upsKeychain (P-252 (9), Until then): each failed run has its own error line, output file
// and key line, and the test has passed on D in at most ten runs alone.
func upsKeychain(block, item, d string, failed, whole int, selfChecks bool) error {
	for _, m := range regexp.MustCompile("release_keychain_test\\.go:\\d+: ([^`\r\n]*)").FindAllStringSubmatch(block, -1) {
		if rest, ok := strings.CutPrefix(m[1], upsKeySays); !ok || strings.TrimSpace(rest) != "" && rest[0] != ':' {
			return fmt.Errorf("another error: %s", m[1])
		}
	}
	var tries []string // the text from one error line to the next
	for _, l := range upsLines(item) {
		if strings.Contains(l, upsKeySays) {
			tries = append(tries, l)
		} else if len(tries) > 0 {
			tries[len(tries)-1] += "\n" + l
		}
	}
	if len(tries) != failed {
		return fmt.Errorf("%d failed runs, and evidence for %d", failed, len(tries))
	}
	const kept = "provider key in this run's output: "
	for i, try := range tries {
		_, said, _ := strings.Cut(try, kept)
		if strings.Count(try, kept) != 1 || !regexp.MustCompile(`[\w-]\.(txt|log)\b.*\b[0-9a-f]{64}\b`).MatchString(try) {
			return fmt.Errorf("failed run %d has not one key line and an output file with its SHA-256", i+1)
		}
		if selfChecks {
			if !strings.HasPrefix(said, "checked by the test, nothing dropped") {
				return fmt.Errorf("the test at D makes the checks itself, and failed run %d does not say so", i+1)
			}
			continue
		}
		m := regexp.MustCompile(`^0 lines; the run's part has (\d+) bytes, limit 4194304\b`).FindStringSubmatch(said)
		if m == nil {
			return fmt.Errorf("failed run %d: the test at D makes no check itself, and the key line is %q", i+1, strings.SplitN(said, "\n", 2)[0])
		}
		if n, err := strconv.Atoi(m[1]); err != nil || n >= 4<<20 {
			return fmt.Errorf("failed run %d: the output of %s bytes is not shown to be whole", i+1, m[1])
		}
	}
	windows, _ := upsPasses(upsKeyTest, item, d)
	runs := len(regexp.MustCompile(`--- (PASS|FAIL): `+upsKeyTest+`\b`).FindAllString(block, -1))
	if windows == 0 || runs > whole+10 {
		return fmt.Errorf("%d passes on D, in %d runs of which %d are whole ones", windows, runs, whole)
	}
	if !strings.Contains(item, "Stage 22.9") || !regexp.MustCompile(`(?i)\benvironment\b[^\n]*\b(unmade|not made)\b`).MatchString(item) {
		return errors.New("its owner is not named, or that the failed run's check of the child's environment stays unmade")
	}
	return nil
}

// upsSelfChecks: the keychain test searches its own output, and checks that all of it was
// kept, before a missing dump can end it (Stage 22.9's change).
func upsSelfChecks(src string) bool {
	end := strings.Index(src, upsKeySays)
	return !slices.ContainsFunc([]string{"the run's output shows the key", "h.Stdout.Dropped()", "h.Stderr.Dropped()"}, func(check string) bool {
		i := strings.Index(src, check)
		return i < 0 || i > end
	})
}

// upsGateCheck: Stage 22.10's agent ran Forge's two gate commands on the merged code.
func upsGateCheck(text string) error {
	block, err := upsTitled(text, "Gate check after the merge (P-252)")
	if err != nil {
		return err
	}
	for _, cmd := range []string{upsGateA, upsGateB} {
		if codes, err := upsExits(block, cmd); err != nil || !slices.Equal(codes, []int{0}) {
			return fmt.Errorf("%s exits %v: %w", cmd, codes, errors.Join(err, errors.New("want one exit code 0")))
		}
	}
	for _, re := range []string{upsC, upsSquash, `(?m)^.*\bok\s+\S*tools/harness-gate\s`, `Stage 22\.10's agent`, `(?i)not Forge's gate`} {
		if !regexp.MustCompile(re).MatchString(block) {
			return fmt.Errorf("the block has no %s", re)
		}
	}
	if !strings.Contains(text, "second gate log: not kept") || strings.Contains(block, "--- FAIL") {
		return errors.New("the second gate log is not named as not kept, or a failure is quoted")
	}
	return nil
}

// upsCommand: a command run here on D exits 0, with an ok line for each package.
func upsCommand(r mcrRun, pkgs ...string) error {
	for _, p := range pkgs {
		if !regexp.MustCompile(`(?m)^ok\s+\S*/` + regexp.QuoteMeta(p) + `\s`).MatchString(r.out) {
			return fmt.Errorf("%s has no ok line of %s:\n%s", r.line, p, r.out)
		}
	}
	if r.code != 0 {
		return fmt.Errorf("%s exits %d:\n%s", r.line, r.code, r.out)
	}
	return nil
}

// ---- the workflow (P-32 (i), P-39, P-250 (4) item (5)) ----

// upsHandStarted: workflow_dispatch is the one trigger, the file's permissions and those of
// each job that has its own are contents: read alone, and no key or value names a secret.
func upsHandStarted(src string) error {
	doc, err := yamlx.Parse(upsWorkflow, []byte(src))
	if err != nil {
		return err
	}
	file, _ := doc.Value().Plain().(map[string]any)
	on, _ := file["on"].(map[string]any)
	if _, ok := on["workflow_dispatch"]; !ok || len(on) != 1 {
		return fmt.Errorf("the triggers are %v", file["on"])
	}
	read := map[string]any{"contents": "read"}
	if !reflect.DeepEqual(file["permissions"], read) {
		return fmt.Errorf("the file's permissions are %v", file["permissions"])
	}
	jobs, _ := file["jobs"].(map[string]any)
	if len(jobs) == 0 {
		return errors.New("the file has no jobs")
	}
	for name, j := range jobs {
		job, _ := j.(map[string]any)
		if own, has := job["permissions"]; job == nil || has && !reflect.DeepEqual(own, read) {
			return fmt.Errorf("the job %s has the permissions %v", name, own)
		}
	}
	return upsNoSecret(file)
}

func upsNoSecret(v any) error {
	switch v := v.(type) {
	case string:
		if m := regexp.MustCompile(`(?i)\bsecrets\b|github\.token|GITHUB_TOKEN`).FindString(v); m != "" {
			return fmt.Errorf("a secret is named: %s", m)
		}
	case []any:
		for _, e := range v {
			if err := upsNoSecret(e); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range v {
			if err := errors.Join(upsNoSecret(k), upsNoSecret(e)); err != nil {
				return err
			}
		}
	}
	return nil
}

// upsMasked: the thumbprint is masked directly before it goes to the job's environment.
func upsMasked(src string) error {
	lines := upsLines(src)
	for i, l := range lines {
		if strings.Contains(l, "GITHUB_ENV") && strings.Contains(l, "DSH_TEST_SIGN_THUMBPRINT=") {
			if i > 0 && strings.TrimSpace(lines[i-1]) == `Write-Output "::add-mask::$($cert.Thumbprint)"` {
				return nil
			}
			return fmt.Errorf("line %d writes the thumbprint with no mask before it", i+1)
		}
	}
	return errors.New("no line writes the thumbprint")
}

// ---- the review (P-250, P-252 (4), (5)) ----

type upsNote struct {
	ID          int64
	Body, State string
	Commit      string `json:"commit_id"`
	URL         string `json:"html_url"`
}

// upsNotes are the reviews of the squash commit, from `gh api --paginate --jq .[]`.
func upsNotes(out string) (notes []upsNote, err error) {
	for dec := json.NewDecoder(strings.NewReader(upsJSON(out))); ; {
		var n upsNote
		if err := dec.Decode(&n); errors.Is(err, io.EOF) {
			return notes, nil
		} else if err != nil {
			return nil, err
		}
		if upsLines(n.Body)[0] == "P-250 review of "+upsSquash {
			notes = append(notes, n)
		}
	}
}

// upsReview is the one review on d. It passes the six items and holds one line for each
// path. A review on another commit is superseded and proves nothing.
func upsReview(notes []upsNote, d string, paths []string) (upsNote, error) {
	current := slices.DeleteFunc(slices.Clone(notes), func(n upsNote) bool { return n.Commit != d })
	if len(current) != 1 || current[0].State != "COMMENTED" {
		return upsNote{}, fmt.Errorf("%d reviews of %s on %s, want 1 with the state COMMENTED", len(current), upsSquash, d)
	}
	items, at := map[string]int{}, map[string]int{}
	for _, l := range upsLines(current[0].Body) {
		if m := regexp.MustCompile(`^P-250 item \((\d+)\): (pass|fail)\b`).FindStringSubmatch(l); m != nil {
			items[m[1]+" "+m[2]]++
		} else if rest, ok := strings.CutPrefix(l, "P-252 at D: "); ok {
			at[rest]++
		}
	}
	for k := 1; k <= 6; k++ {
		if items[fmt.Sprintf("%d pass", k)] != 1 {
			return upsNote{}, fmt.Errorf("item (%d) has not one pass: %v", k, items)
		}
	}
	for _, p := range paths {
		if at[p+": holds"] != 1 {
			return upsNote{}, fmt.Errorf("%s has not one line that it holds: %v", p, at)
		}
	}
	if len(items) != 6 || len(at) != len(paths) {
		return upsNote{}, fmt.Errorf("the review has other lines: %v %v", items, at)
	}
	return current[0], nil
}

// upsReviewBlock: the description links that review, says approved, lists the same paths,
// and names each other review as superseded by it.
func upsReviewBlock(block string, notes []upsNote, now upsNote, m string, paths []string) error {
	for _, want := range []string{upsSquash, now.Commit, m, now.URL} {
		if want == "" || !strings.Contains(block, want) {
			return fmt.Errorf("the block does not name %q", want)
		}
	}
	if !slices.ContainsFunc(upsLines(block), func(l string) bool {
		return strings.Contains(l, "e6493d31") && slices.Contains(upsRunID.FindAllString(l, -1), upsReview1)
	}) {
		return fmt.Errorf("the block does not give %s as the review of e6493d31", upsReview1)
	}
	var listed, outcome []string
	superseded := 0
	for _, l := range upsLines(block) {
		if strings.HasPrefix(strings.TrimPrefix(l, "- "), "superseded: ") {
			superseded++
			continue
		}
		if regexp.MustCompile(`(?i)\boutcome\b`).MatchString(l) {
			outcome = append(outcome, l)
		}
		if !strings.Contains(l, "git diff") {
			listed = append(listed, regexp.MustCompile(`(?:src|tools|\.github)/[\w./-]*\w\.\w+`).FindAllString(l, -1)...)
		}
	}
	if len(outcome) != 1 || !regexp.MustCompile(`(?i)\boutcome\b\W*approved\b`).MatchString(outcome[0]) {
		return fmt.Errorf("the outcome is %q, want approved", outcome)
	}
	slices.Sort(listed)
	if want := slices.Sorted(slices.Values(paths)); !slices.Equal(slices.Compact(listed), want) {
		return fmt.Errorf("the block lists the paths %q, want %q", listed, want)
	}
	for _, n := range notes {
		if n.ID == now.ID {
			continue
		}
		re := fmt.Sprintf("(?m)^(?:- )?superseded: review %d on `?%s[0-9a-f]*`?, (?:not )?approved, .+; replaced by review %d on `?%s[0-9a-f]*`?\\.?\r?$", n.ID, n.Commit[:7], now.ID, now.Commit[:7])
		if n.Commit == now.Commit || len(regexp.MustCompile(re).FindAllString(block, -1)) != 1 {
			return fmt.Errorf("review %d on %s has not one superseded line", n.ID, n.Commit)
		}
		superseded--
	}
	if superseded != 0 {
		return fmt.Errorf("%d superseded lines name no review of this pull request", superseded)
	}
	return nil
}

// upsIndependent: the review says that an independent reviewer agent made it, which wrote
// none of the files; nothing calls it a person's; and its pull request changes none of them.
func upsIndependent(review, block string, changed []string) error {
	clauses := regexp.MustCompile(`[.,;\n]|\bbut\b`).Split(review, -1)
	for _, says := range []string{`\b(I am|by|is) an independent reviewer agent\b`, `\b(wrote|written) none of (the|these|those) (\w+ )?files\b`} {
		said := slices.DeleteFunc(slices.Clone(clauses), func(c string) bool { return !regexp.MustCompile(`(?i)` + says).MatchString(c) })
		if len(said) == 0 || slices.ContainsFunc(said, regexp.MustCompile(`(?i)\b(not|no|never|neither|nor|cannot|false|untrue)\b|n't\b`).MatchString) {
			return fmt.Errorf("the review does not affirm %s: %q", says, said)
		}
	}
	for _, s := range regexp.MustCompile(`[.\n]`).Split(review+"\n"+block, -1) {
		if regexp.MustCompile(`(?i)\b(person|human)\b`).MatchString(s) && !regexp.MustCompile(`(?i)\b(no|not|never)\b`).MatchString(s) {
			return fmt.Errorf("the review is called a person's: %s", s)
		}
	}
	if len(changed) != 0 {
		return fmt.Errorf("Stage 22.10 changes files that it has reviewed: %q", changed)
	}
	return nil
}

// ---- what reached main (P-252 (1)) ----

func upsSquashPaths(paths []string, record string) error {
	left := slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return p == upsReadme || strings.HasPrefix(p, upsAfterE) })
	slices.Sort(left)
	if want := slices.Sorted(slices.Values([]string{upsRows, record})); !slices.Equal(left, want) {
		return fmt.Errorf("the squash commit changes %q, want %q", left, want)
	}
	return nil
}

// upsCarried compares the record and DH-S-50.md at X with those at r.
func upsCarried(recX, recR, docX, docR string, c upsCounted) error {
	rows := ups507(docR)
	if recX != recR || !slices.Equal(ups507(docX), rows) {
		return errors.New("the record or a 50.7 row differs between X and r")
	}
	return errors.Join(upsRecord(recR, c.d), upsOnD(rows, c))
}

func upsOnD(rows []string, c upsCounted) error {
	for _, r := range rows {
		if strings.Contains(r, upsJ3[:8]) {
			return fmt.Errorf("a row still cites %s: %s", upsJ3[:8], r)
		}
	}
	return upsCite(rows, c.d, c.run)
}

func upsLinked(out string, pr int) error {
	n, re := 0, regexp.MustCompile(fmt.Sprintf(`(?:%s/pull/|(?:^|[^\w/])#)%d\b`, regexp.QuoteMeta(mcrSlug), pr))
	for dec := json.NewDecoder(strings.NewReader(upsJSON(out))); ; {
		var c struct{ Body string }
		if err := dec.Decode(&c); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		if re.MatchString(c.Body) {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("%d comments on #906 link #%d, want 1", n, pr)
	}
	return nil
}

// ---- the live readers ----

func (s *upsState) counted() upsCounted { return upsCounted{run: s.run2210, d: s.d} }

func (s *upsState) readEvidence() {
	g := *s.repo()
	g.pr = s.after.Number
	s.evidence = hrdMust(g.description())
}

// readD reads the run that the evidence names, and holds the filed record to its artifact.
func (s *upsState) readD() {
	if s.d != "" {
		return
	}
	s.readEvidence()
	g, x := s.repo(), s.after.HeadRefOid
	c := hrdMust(upsCountedRun(s.evidence))
	s.d, s.run2210 = c.d, c.run
	s.must(upsIdentity(hrdMust(g.gh("run", "view", strconv.FormatInt(c.run, 10), "--repo", mcrSlug, "--json", "databaseId,headSha,headBranch,event,status,conclusion,attempt")), c))
	s.dispatches = s.dispatched("branch=" + upsAfter)
	s.must(upsDispatchTable(s.evidence, c, s.dispatches))

	own := strings.Fields(hrdMust(g.git("rev-list", "--first-parent", "--reverse", x, "^"+upsMain)))
	if len(own) == 0 {
		s.tb.Fatalf("the head %s of #%d has no commit that %s lacks, so there is no opening commit to read", x, s.after.Number, upsMain)
	}
	for _, a := range []string{upsSquash, s.masked(), own[0]} {
		if !strings.Contains(s.evidence, a) {
			s.tb.Errorf("#%d does not name %s", s.after.Number, a)
		}
		s.ancestor(a, c.d)
	}
	s.ancestor(c.d, x)
	s.dispatchedOn(c.d, c.w, c.blob)

	files := strings.Fields(hrdMust(g.git("diff", "--name-only", "--diff-filter=A", upsMain+"..."+x, "--", upsRunsM5+"testsign-win-*")))
	if len(files) != 1 {
		s.tb.Fatalf("#%d adds the testsign records %q, want one", s.after.Number, files)
	}
	s.file, s.record = files[0], s.show(x, files[0])
	name, artifact := s.artifact(c.run)
	s.must(upsSameRecord(s.file, s.record, name, artifact))
}

// masked is the squash commit of Stage 22.8.
func (s *upsState) masked() string {
	pr := hrdMust(upsMerged(hrdMust(s.repo().gh("pr", "list", "--repo", mcrSlug, "--head", upsMask, "--state", "all", "--json", "number,state,headRefOid,mergeCommit"))))
	return pr.MergeCommit.Oid
}

func (s *upsState) rowsOnD() {
	s.readD()
	x := s.after.HeadRefOid
	rows := ups507(s.show(x, upsRows))
	s.must(upsOnD(rows, s.counted()))
	s.must(upsNotCited(append(rows, s.record), s.dispatches, map[int64]string{s.run2210: s.d}))
	s.olderRows(x)
}

func (s *upsState) commandsOnD() {
	dir := s.at(s.d)
	for _, c := range []struct {
		line string
		pkgs []string
	}{
		{mcrRecords, nil},
		{"go -C src/harness test -count=1 ./internal/x/sessionshare/", []string{"internal/x/sessionshare"}},
		{"go -C src/harness test -count=1 ./internal/ui/msg/ ./internal/ui/settings/", []string{"internal/ui/msg", "internal/ui/settings"}},
	} {
		s.must(upsCommand(hrdMust(s.repo().goRun(dir, c.line)), c.pkgs...))
	}
}

func (s *upsState) readReviews() {
	s.readD()
	s.reviews = hrdMust(upsNotes(hrdMust(s.repo().gh("api", "--paginate", fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", mcrSlug, s.after.Number), "--jq", ".[]"))))
}

func (s *upsState) reviewed(args ...string) []string {
	return strings.Fields(hrdMust(s.repo().git(append(append([]string{"diff", "--name-only"}, args...), upsReviewed...)...)))
}

func (s *upsState) reviewOnD() {
	paths := s.reviewed(upsSquash, s.d, "--")
	if !slices.Contains(paths, upsWorkflow) {
		s.tb.Errorf("the workflow is not among the files changed after the merge: %q", paths)
	}
	now := hrdMust(upsReview(s.reviews, s.d, paths))
	s.must(upsReviewBlock(hrdMust(upsTitled(s.evidence, "Security review after the merge (P-250)")), s.reviews, now, s.masked(), paths))
	s.must(upsMasked(s.show(s.d, upsWorkflow)))
	s.must(upsNotCited([]string{now.Body}, s.dispatches, map[int64]string{s.run2210: s.d}))
}

func (s *upsState) independent() {
	now := slices.IndexFunc(s.reviews, func(n upsNote) bool { return n.Commit == s.d })
	if now < 0 {
		s.tb.Fatalf("#%d has no review on %s", s.after.Number, s.d)
	}
	block := hrdMust(upsTitled(s.evidence, "Security review after the merge (P-250)"))
	s.must(upsIndependent(s.reviews[now].Body, block, s.reviewed(upsMain+"..."+s.after.HeadRefOid, "--")))
}

func (s *upsState) readSquash() {
	s.readD()
	r := s.after.MergeCommit.Oid
	s.ancestor(r, upsMain)
	s.revs = strings.Fields(hrdMust(s.repo().git("diff", "--name-only", r+"~1", r)))
}

func (s *upsState) carried() {
	x, r := s.after.HeadRefOid, s.after.MergeCommit.Oid
	s.must(upsCarried(s.record, s.show(r, s.file), s.show(x, upsRows), s.show(r, upsRows), s.counted()))
}
