//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.10 (P-252, P-264): the e2e suite of the evidence that #906 left open
// when it merged. It holds the merged PR's blocks, record, rows and review to
// git and to GitHub. No message prints a line of the run's log: it could hold a
// thumbprint.

const (
	upeName    = "evidence_record_repair_recovery_updater_post_merge_evidence_on_main"
	upeFeature = upeName + ".feature"
	upeBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-updater-post-merge-evidence-on-main"

	// The PR is merged, so its head is fixed. Every scenario holds it to gh's.
	upePR   = 1020
	upeHead = "39ac2a9023bb7d1fdbd4192960f6cd4a31692a0f"
	upeS    = "9e943710e462739281055c6a18c7656d78b0c138"
	upeT    = "e71b16154ed4ee6d9358efe5f15320113488b5cd"

	upeEvidence = "docs/stories/harness-DSH-M5/evidence/"
	upeRowsFile = upeEvidence + "DH-S-50.md"

	upeCommits    = "### Commits (P-252)"
	upeDispatches = "### Dispatches"
	upeRunsOnD    = "### Runs on D (P-252)"
	upeGateCheck  = "### Gate check after the merge (P-252)"
	upeSecurity   = "### Security review after the merge (P-250)"

	upeOwnQuote  = "\n## Filtered e2e command (P-195)\n"
	upeFirstLine = "P-250 review of " + upeS
	upeReplaced  = "effb26b5"
)

// P-201 (4)'s two commands, and P-252 (6)'s two.
var (
	upeDCommands = []string{
		"GOWORK=off go -C src/harness test -count=1 ./internal/boot/... ./internal/cli/... ./internal/update/... ./internal/ui/product/ ./internal/ui/msg/ ./internal/archtest/... ./tools/catalog/",
		"GOWORK=off go -C tools/harness-gate test -count=1 ./closure/ ./acceptance/",
	}
	upeGateCommands = []string{
		"GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck",
		"GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...",
	}
)

// What P-264 *Facts* gives for the failed gate run and for each test alone.
const upeGateLog = "`4-s-test-gate.txt`, `37219dfd6e71ffd9596a2da9bab158825f36feef251831e1e2f1346999a29a06`"

var upeAlone = [][]string{
	{"`TestAckProbeJoinsTheSender`", "4.41 s, 4.91 s, 3.11 s", "`ok`, 12.709 s", "0", "`TestAckProbeJoinsTheSender.txt`, `26c33fa8395c3c08134ba18aa50b40bcc9e2751258f12d02cfdc08c6b9a45f72`"},
	{"`TestLaneQueueLapsesUnclaimedWindows`", "14.65 s, 14.07 s, 15.29 s", "`ok`, 44.239 s", "0", "`TestLaneQueueLapsesUnclaimedWindows.txt`, `ba7da10313ede2baa988d73d5f9d38f011ccac18fdd832008d082c75847d5239`"},
}

// upeReviewed is P-252 (4)'s files: P-250 (3)'s list and the six it adds.
var upeReviewed = []string{
	"src/harness/internal/update", ":(exclude)src/harness/internal/update/*_test.go",
	"src/harness/internal/cli/cli.go", "src/harness/internal/cli/update.go", "src/harness/internal/cli/tree.go",
	"src/harness/internal/cli/update_process_test.go", "src/harness/internal/cli/update_process_linux_test.go",
	"src/harness/internal/cli/update_process_terminal_test.go",
	"src/harness/internal/ui/product/component.go", "src/harness/internal/ui/product/page.go",
	"src/harness/internal/boot/profile/bundles/web.yml", "src/harness/internal/archtest/testdata/egress/census.golden",
	"src/harness/internal/testkit/authsign", "src/harness/internal/testkit/updatefeed",
	"src/harness/internal/testkit/scenarios/updater_check_scenario_test.go", "tools/harness-gate/lanes/win.ps1",
	"src/harness/internal/testkit/web/redact.go", "src/harness/internal/testkit/web/web.go",
	"src/harness/internal/testkit/web/web_test.go", "src/harness/internal/testkit/web/lane_test.go",
	"src/harness/internal/testkit/web/lane_update_status_test.go", ttmWorkflow,
}

// upeCells is the cells of a table line; an escaped bar stays in its cell.
func upeCells(line string) []string {
	const bar = "\x00"
	cells := strings.Split(strings.Trim(strings.ReplaceAll(strings.TrimSpace(line), `\|`, bar), "|"), "|")
	for i, c := range cells {
		cells[i] = strings.ReplaceAll(strings.TrimSpace(c), bar, "|")
	}
	return cells
}

func upeSorted(ls []string) []string {
	ls = slices.Clone(ls)
	slices.Sort(ls)
	return ls
}

// ---- scenario 1: the dispatches ----

type upeRow struct {
	head, main, run, result string
	before                  []string
}

func upeRows(table string) (rows []upeRow, err error) {
	for _, l := range strings.Split(table, "\n") {
		if !ttmRowRE.MatchString(l) {
			continue
		}
		c, n := upeCells(l), len(rows)+1
		if len(c) != 7 {
			return nil, fmt.Errorf("row %d of the Dispatches table has %d cells, want 7", n, len(c))
		}
		r := upeRow{head: strings.Trim(c[2], "`"), main: strings.Trim(c[3], "`"), before: ttmIDRE.FindAllString(c[4], -1), result: c[6]}
		if len(r.before) == 0 && c[4] != "none" {
			return nil, fmt.Errorf("row %d gives %q as the run ids before its dispatch, want ids or none", n, c[4])
		}
		if m := ttmRunRE.FindStringSubmatch(c[5]); m != nil && m[1] == m[2] {
			r.run = m[1] + m[3]
		} else if c[5] != "none" {
			return nil, fmt.Errorf("row %d has the run %q, want one run id with a link to it, or none", n, c[5])
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// upeMade: one row made the run id, on head and with that main, and neither it
// nor an earlier row had seen the id. No run has two rows.
func upeMade(rows []upeRow, id, head, main string) error {
	made, seen := 0, map[string]bool{}
	for i, r := range rows {
		if r.run != "" && seen[r.run] {
			return fmt.Errorf("two rows have the run %s", r.run)
		}
		seen[r.run] = true
		if made == 0 && slices.Contains(r.before, id) {
			return fmt.Errorf("row %d lists run %s from before its dispatch", i+1, id)
		}
		if r.run == id {
			made++
			if err := sabSame("the head checked and W of the run's row", []string{r.head, r.main}, head, main); err != nil {
				return err
			}
		}
	}
	if made != 1 {
		return fmt.Errorf("%d of %d rows have the run %s, want one", made, len(rows), id)
	}
	return nil
}

type upeHosted struct{ id, event, sha string }

var upeCauseRE = regexp.MustCompile("not counted: the branch moved \\([^)]+\\)|not counted: run not identified|\\bfail(?:ed|ure)\\b.*[:,;] *\\S|\\bD\\b.*\\breplaced\\b")

// upeOthers: the rows' runs are the branch's dispatches; each one but id has its
// headSha and its cause, and none of cited holds its id.
func upeOthers(rows []upeRow, hosted []upeHosted, id string, cited ...string) error {
	var listed, ran []string
	for _, r := range rows {
		if r.run != "" {
			listed = append(listed, r.run)
		}
	}
	for _, h := range hosted {
		if h.event != "workflow_dispatch" {
			return fmt.Errorf("run %s of the workflow is a %s, want a workflow_dispatch", h.id, h.event)
		}
		ran = append(ran, h.id)
		if h.id == id {
			continue
		}
		for _, r := range rows {
			if r.run == h.id && (!strings.Contains(r.result, h.sha) || !upeCauseRE.MatchString(r.result)) {
				return fmt.Errorf("the row of run %s has the result %q, want its headSha %s and its cause", h.id, r.result, h.sha)
			}
		}
		for _, c := range cited {
			if strings.Contains(c, h.id) {
				return fmt.Errorf("run %s is not the one that counts and is cited in:\n%s", h.id, c)
			}
		}
	}
	return sabSame("the runs of the Dispatches table", upeSorted(listed), upeSorted(ran)...)
}

// ---- scenario 2: the record and the rows ----

func upeRecordPath(paths, d string) (string, error) {
	got := strings.Fields(paths)
	want := regexp.MustCompile("^" + regexp.QuoteMeta(upeEvidence+"runs/testsign-win-"+d[:7]+"-") + `[0-9]{8}T[0-9]{4}Z\.txt$`)
	if len(got) != 2 || got[0] != upeRowsFile || !want.MatchString(got[1]) {
		return "", fmt.Errorf("the PR changes:\n%s\nwant %s and one record of %s", paths, upeRowsFile, d[:7])
	}
	return got[1], nil
}

func upeRecord(text, d string) error {
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(dtsLF(text)), "\n") {
		if k, _, ok := strings.Cut(l, ": "); ok && slices.Contains([]string{"commit", "tree", "exit", "--- FAIL", "--- SKIP"}, k) {
			got = append(got, l)
		}
	}
	return sabSame("the record's stated results", got, "commit: "+d, "tree: clean", "exit: 0")
}

func upeRows507(text string) (rows []string) {
	for _, l := range strings.Split(dtsLF(text), "\n") {
		if strings.HasPrefix(l, "| 50.7 |") {
			rows = append(rows, l)
		}
	}
	return rows
}

func upeCommitOf(row string) string { c := upeCells(row); return c[max(0, len(c)-2)] }

// upeCites: one signed Windows row and one WSL row are on D, and no row is on
// the commit they replace.
func upeCites(atX []string, d, run, record string) error {
	var win, wsl int
	for _, r := range atX {
		if strings.Contains(r, upeReplaced) {
			return fmt.Errorf("a 50.7 row cites %s:\n%s", upeReplaced, r)
		}
		if upeCommitOf(r) != d[:8] {
			continue
		}
		what := upeCells(r)[1]
		switch {
		case !strings.Contains(r, d):
			return fmt.Errorf("a row of %s does not name it in full:\n%s", d[:8], r)
		case strings.HasPrefix(what, "Signed repeat on Windows"):
			if win++; !slices.Contains(ttmIDRE.FindAllString(r, -1), run) || !strings.Contains(r, path.Base(record)) {
				return fmt.Errorf("the signed Windows row does not cite run %s and its record:\n%s", run, r)
			}
		case strings.Contains(what, "(WSL)"):
			wsl++
		default:
			return fmt.Errorf("a row of %s is neither the signed Windows nor the WSL one:\n%s", d[:8], r)
		}
	}
	if win != 1 || wsl != 1 {
		return fmt.Errorf("D has %d signed Windows rows and %d WSL rows, want one of each", win, wsl)
	}
	return nil
}

// upeKept: all rows but the replaced ones stand as they were at <s>.
func upeKept(atX, atS []string, d string) error {
	was := slices.DeleteFunc(slices.Clone(atS), func(r string) bool { return upeCommitOf(r) == upeReplaced })
	for _, c := range []string{"fed0beb7", "0328a3d9"} {
		if n := len(slices.DeleteFunc(slices.Clone(was), func(r string) bool { return upeCommitOf(r) != c })); n != 1 {
			return fmt.Errorf("<s> has %d 50.7 rows of %s, want one", n, c)
		}
	}
	is := slices.DeleteFunc(slices.Clone(atX), func(r string) bool { return upeCommitOf(r) == d[:8] })
	return sabSame("the 50.7 rows that this PR leaves", is, was...)
}

// ---- scenario 3: the quoted runs ----

var upeExitRE = regexp.MustCompile(`^\**([0-9]+)\**(?: \(.*\))?$`)

type upeQuote struct {
	cmd, log string
	exit     int
}

// upeQuotes is the rows of the block's table of commands.
func upeQuotes(block string) (qs []upeQuote, err error) {
	for _, l := range strings.Split(block, "\n") {
		if c := upeCells(l); strings.HasPrefix(l, "| `") && len(c) == 3 {
			m := upeExitRE.FindStringSubmatch(c[1])
			if m == nil {
				return nil, fmt.Errorf("the block gives %q as an exit code", c[1])
			}
			n, err := strconv.Atoi(m[1])
			if err != nil {
				return nil, err
			}
			qs = append(qs, upeQuote{cmd: strings.Trim(c[0], "`"), log: c[2], exit: n})
		}
	}
	return qs, nil
}

// upeGateQuoted: the block quotes P-252 (6)'s commands, the first with exit code
// 0 and the second with exit code 1 and P-264's log.
func upeGateQuoted(block string) error {
	qs, err := upeQuotes(block)
	if err != nil {
		return err
	}
	if want := []int{0, 1}; len(qs) != 2 || qs[0].exit != want[0] || qs[1].exit != want[1] {
		return fmt.Errorf("the block quotes %+v, want two commands with exit codes %v", qs, want)
	}
	return errors.Join(sabSame("the quoted commands", []string{qs[0].cmd, qs[1].cmd}, upeGateCommands...),
		sabSame("the second command's log", []string{qs[1].log}, upeGateLog))
}

// upeDExits is the exit codes of the first command's runs on D, three at most
// (P-252 (8)). The second command has one run, with exit code 0.
func upeDExits(block, d string) (first []int, err error) {
	if !strings.Contains(block, "D = `"+d+"`") {
		return nil, fmt.Errorf("the block does not name D %s", d)
	}
	qs, err := upeQuotes(block)
	if err != nil {
		return nil, err
	}
	var second []int
	for _, q := range qs {
		switch q.cmd {
		case upeDCommands[0]:
			first = append(first, q.exit)
		case upeDCommands[1]:
			second = append(second, q.exit)
		default:
			return nil, fmt.Errorf("the block quotes %q, which is none of P-201 (4)'s commands", q.cmd)
		}
	}
	if !slices.Equal(second, []int{0}) || len(first) == 0 || len(first) > 3 {
		return nil, fmt.Errorf("the first command has the exit codes %v and the second %v, want one to three runs and one 0", first, second)
	}
	if i := slices.Index(first, 0); i >= 0 && i != len(first)-1 {
		return nil, fmt.Errorf("the first command ran again after exit code 0: %v", first)
	}
	return first, nil
}

const upeNoFailure = "No test failed, so none was repeated, blocked on Windows or set aside."

var upeSettleRE = regexp.MustCompile(`(?i)--- FAIL|(?m:^FAIL\b)|panic:|blocked on windows|set aside|provider key in this run|\bfailed\b`)

// upeClean: both commands exited 0, so P-252 (8) and (9) have nothing to settle.
func upeClean(block string) error {
	if !strings.Contains(block, upeNoFailure) {
		return fmt.Errorf("the block does not say %q", upeNoFailure)
	}
	if m := upeSettleRE.FindString(strings.Replace(block, upeNoFailure, "", 1)); m != "" {
		return fmt.Errorf("both commands exit 0 and the block still speaks of %q", m)
	}
	return nil
}

// What may fail in the first command on D and still be settled: the six tests of
// P-252 (8), whose program Defender blocks, and the keychain test of (9).
var upeDefender = []string{
	"TestManagerFirstInstallJoinsTheBasePluginGroup", "TestAttachOnAFreshHomeLeavesTheProfileUnchanged",
	"TestModelAuthoredOffRefusesAttachBeforeConsent", "TestInstalledPluginRunsInTheShippedProfile",
	"TestSafeLaunchRefusesAttachAsSafeMode", "TestReleaseResumeDoesNotRestoreAnAttachedPlugin",
}

const (
	upeKeychain     = "TestReleaseKeychainKeyNeverReachesAShellChild"
	upeKeychainFile = "src/harness/internal/boot/builtin/release_keychain_test.go"
	upeNoDump       = "the shell child wrote no environment dump"
	upeVirus        = "contains a virus or potentially unwanted software"
	upeLimit        = 4194304
)

var (
	upeEntryRE   = regexp.MustCompile("^- `(Test\\w+)`")
	upeAnyFailRE = regexp.MustCompile(`(?m)^\s*--- FAIL: (\w+)`)
	upeBrokenRE  = regexp.MustCompile(`\[(?:build|setup) failed\]|panic:|test timed out`)
	// upeValueRE is a value that the test's scrub helper replaces.
	upeValueRE = regexp.MustCompile(`(?i)\w*(?:KEY|TOKEN|SECRET|PASSW|CREDENTIAL|AUTH)\w*(?:=|"\s*:\s*")[^<\s"][^\s"]{7,}`)
)

// upeDSettled: the first command exited 0, or each test that failed in it has one
// entry, "- `Test...`" with what is indented below it, that settles it. P-252 (3)
// says what an entry holds, not how it is laid out. checked is whether D holds
// Stage 22.9's change.
func upeDSettled(block, d string, first []int, checked bool) error {
	if first[0] == 0 {
		return upeClean(block)
	}
	if m := upeBrokenRE.FindString(block); m != "" || slices.Max(first) > 1 {
		return fmt.Errorf("the first command has the exit codes %v and the output %q, which no failed test explains", first, m)
	}
	if strings.Contains(block, kstKey) || upeValueRE.MatchString(block) {
		return errors.New("the block shows the provider key or the value of a secret variable")
	}
	entries, cur, fence := map[string]string{}, "", false
	for _, l := range strings.Split(block, "\n") {
		if m := upeEntryRE.FindStringSubmatch(l); m != nil && !fence {
			if cur = m[1]; entries[cur] != "" {
				return fmt.Errorf("the block has two entries for %s", cur)
			}
		} else if !fence && l != "" && l[0] != ' ' && l[0] != '`' {
			cur = ""
		}
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
		}
		if cur != "" {
			entries[cur] += l + "\n"
		}
	}
	if len(entries) == 0 {
		return fmt.Errorf("the first command has the exit codes %v and the block settles no test", first)
	}
	for _, m := range upeAnyFailRE.FindAllStringSubmatch(block, -1) {
		if entries[m[1]] == "" {
			return fmt.Errorf("%s failed on D and has no entry", m[1])
		}
	}
	var errs []error
	for name, e := range entries {
		var err error
		switch {
		case slices.Contains(upeDefender, name):
			err = upeBlocked(name, e, d, first[len(first)-1] == 0)
		case name == upeKeychain:
			err = upeSetAside(e, d, checked)
		default:
			err = errors.New("P-252 settles no failure of this test")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

var (
	upeNotPassRE = regexp.MustCompile(`(?i)\b(?:not|never|no)(?: a| as)? pass(?:es|ed)?\b`)
	upeAPassRE   = regexp.MustCompile(`(?i)\bpass(?:es|ed)?\b`)
	upeOnDRE     = regexp.MustCompile(`\bon D\b`)
	upeOnWinRE   = regexp.MustCompile(`(?i)\bpass(?:es|ed)?\b[^.;]*\bon Windows\b`)
)

// upePasses is whether the entry gives a pass on D in WSL and on Windows, and
// whether any of its lines, on D or not, speaks of a pass on Windows.
func upePasses(entry, d string) (wsl, win, said bool) {
	for _, l := range strings.Split(entry, "\n") {
		l = upeNotPassRE.ReplaceAllString(l, "")
		if !upeAPassRE.MatchString(l) {
			continue
		}
		onD, inWSL := strings.Contains(l, d[:8]) || upeOnDRE.MatchString(l), strings.Contains(l, "WSL")
		wsl, win = wsl || onD && inWSL, win || onD && !inWSL
		said = said || !inWSL || upeOnWinRE.MatchString(l)
	}
	return wsl, win, said
}

// upeRunsOf is n of the entry's "<n> runs <what>", or 0.
func upeRunsOf(entry, what string) int {
	n := 0
	if m := regexp.MustCompile(`\b([0-9]+) runs? ` + what + `\b`).FindStringSubmatch(entry); m != nil {
		n, _ = strconv.Atoi(m[1])
	}
	return n
}

// upeBlocked: Defender blocked the test, and it passed in a later run on D, or it
// stays blocked after all runs that P-252 (8) allows and passed in WSL.
func upeBlocked(name, entry, d string, lastGreen bool) error {
	event := regexp.MustCompile(`\b111[67]\b.*\b` + name + `[0-9]+[\\/]\S*\.exe\b`)
	if !event.MatchString(entry) || !strings.Contains(entry, upeVirus) {
		return fmt.Errorf("the entry has no event 1116 or 1117 on a program in the test's own directory, or no failure %q", upeVirus)
	}
	wsl, win, said := upePasses(entry, d)
	whole, alone := upeRunsOf(entry, "of the command"), upeRunsOf(entry, "alone")
	switch stays := strings.Contains(entry, "blocked on Windows"); {
	case !strings.Contains(entry, "Owner: "):
		return errors.New("the entry names no owner")
	case whole < 1 || whole > 3 || alone > 3:
		return fmt.Errorf("the entry has %d runs of the command and %d alone, want three of each at most", whole, alone)
	case stays && (said || lastGreen):
		return errors.New("the test is blocked on Windows and given as passed there")
	case stays && (whole != 3 || alone != 3):
		return fmt.Errorf("the test is given as blocked after %d runs of the command and %d alone, want three of each", whole, alone)
	case stays && !wsl:
		return errors.New("the blocked test has no pass in WSL on D")
	case stays && !strings.Contains(entry, "Stage 3.8"):
		return errors.New("the blocked test's Windows result is not left to Stage 3.8's lane")
	case !stays && (!win || whole+alone < 2):
		return errors.New("the test is not listed as blocked on Windows and has no later pass there on D")
	}
	return nil
}

var (
	upeFailedRunRE = regexp.MustCompile(`(?i)^failed run [0-9]+\b`)
	upeKeyLineRE   = regexp.MustCompile("(?m)provider key in this run's output: (.*?)[`.]*$")
	upePartRE      = regexp.MustCompile(`^0 lines; the run's part has ([0-9]+) bytes, limit 4194304$`)
	upeOutputRE    = regexp.MustCompile("`[^`\\s]+`, `[0-9a-f]{64}`")
	upeErrorRE     = regexp.MustCompile(`release_keychain_test\.go:[0-9]+: (.*)`)
	upeUnmadeRE    = regexp.MustCompile(`(?i)child's environment\b[^.\n]*\b(?:not made|unmade|not checked)\b`)
)

// upeSetAside: P-252 (9) lets the PR set the keychain test's failed runs aside.
func upeSetAside(entry, d string, checked bool) error {
	runs := 0
	for _, p := range strings.Split(entry, "\n  - ")[1:] {
		if !upeFailedRunRE.MatchString(p) {
			continue
		}
		runs++
		if err := upeKeptSafe(p, checked); err != nil {
			return fmt.Errorf("failed run %d: %w", runs, err)
		}
	}
	_, win, _ := upePasses(entry, d)
	alone := upeRunsOf(entry, "alone")
	switch {
	case runs == 0 || !strings.Contains(entry, "set aside"):
		return errors.New("the entry sets no failed run aside")
	case !win || alone < 1 || alone > 10:
		return fmt.Errorf("the entry has %d runs alone and names a pass on D: %t; want a pass in ten runs at most", alone, win)
	case !strings.Contains(entry, "Owner: Stage 22.9"):
		return errors.New("the entry's owner is not Stage 22.9")
	}
	return nil
}

// upeKeptSafe: one failed run has the missing dump as its only error, its output
// was whole and without the key, and the PR quotes no more of it than it may.
func upeKeptSafe(run string, checked bool) error {
	key := upeKeyLineRE.FindAllStringSubmatch(run, -1)
	if len(key) != 1 {
		return fmt.Errorf("it has %d lines on the provider key, want one", len(key))
	}
	if m := upePartRE.FindStringSubmatch(key[0][1]); checked {
		if key[0][1] != "checked by the test, nothing dropped" {
			return fmt.Errorf("D holds Stage 22.9's checks and the line says %q", key[0][1])
		}
	} else if m == nil {
		return fmt.Errorf("the line on the provider key says %q, want 0 lines and the part's size", key[0][1])
	} else if b, err := strconv.Atoi(m[1]); err != nil || b < 1 || b >= upeLimit {
		return fmt.Errorf("the run's part has %s bytes, so it is not shown to be whole", m[1])
	}
	if errs := upeErrorRE.FindAllStringSubmatch(run, -1); len(errs) != 1 || !strings.HasPrefix(errs[0][1], upeNoDump) {
		return fmt.Errorf("its error lines are %q, want one, %q", errs, upeNoDump)
	}
	quoted, most, fence := 0, 0, false
	if checked {
		most = 20
	}
	for _, l := range strings.Split(run, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
		} else if (fence || strings.HasPrefix(l, "        ")) && !upeErrorRE.MatchString(l) && !upeAnyFailRE.MatchString(l) {
			quoted++
		}
	}
	switch {
	case quoted > most:
		return fmt.Errorf("the PR quotes %d lines below the error, want %d at most", quoted, most)
	case !upeOutputRE.MatchString(run):
		return errors.New("it has no output file with its SHA-256")
	case !upeUnmadeRE.MatchString(run):
		return errors.New("the PR does not say that the check of the child's environment was not made")
	}
	return nil
}

var upeFailRE = regexp.MustCompile(`(?m)^(--- FAIL: \w+|FAIL\t\S+)`)

func upeFailures(block string) error {
	return sabSame("the block's top-level FAIL lines", upeFailRE.FindAllString(block, -1), "--- FAIL: TestAckProbeJoinsTheSender",
		"--- FAIL: TestLaneQueueLapsesUnclaimedWindows", "FAIL\tgithub.com/smartpcr/agent-plugin/tools/harness-gate")
}

func upeAloneResults(block string) error {
	var got, want []string
	for _, l := range strings.Split(block, "\n") {
		if strings.HasPrefix(l, "| `Test") {
			got = append(got, strings.Join(upeCells(l), " | "))
		}
	}
	for _, w := range upeAlone {
		want = append(want, strings.Join(w, " | "))
	}
	return sabSame("the results of each test alone", got, want...)
}

// upeAllowed is every place of the block that may speak of a pass: gate 1, the
// tests alone, another commit's gate, and the denial for this run.
var (
	upeAllowed = strings.NewReplacer(
		"(gofmt, vet and staticcheck pass)", "",
		"pass 3 of 3 alone on <s>", "",
		"it does not count as a pass of the test gate on `<s>`", "",
		"A green Forge gate on a commit of this PR is a separate result, for that commit, and does not replace the failed run on `<s>`.", "",
		"Its three top-level passes", "",
	)
	upeFenceRE = regexp.MustCompile("(?ms)^```.*?^```$")
	upePassRE  = regexp.MustCompile(`(?i)\b(?:pass(?:es|ed|ing)?|green|succe(?:ss|eded|eds)|exit(?:ed|s)? 0)\b`)
)

func upeSettled(block string) error {
	for _, s := range []string{
		"The second command exited 1. Its two failed tests are outside #906's diff and pass 3 of 3 alone on <s>; settled by P-264.",
		"The runs are this stage's agent's own and not Forge's gate.",
	} {
		if !strings.Contains(block, s) {
			return fmt.Errorf("the block does not say %q", s)
		}
	}
	// Fences hold commands and the failed tests' own output, not what the PR says.
	prose := upeFenceRE.ReplaceAllString(block, "")
	if m := upePassRE.FindString(upeAllowed.Replace(prose)); m != "" {
		return fmt.Errorf("the block speaks of %q outside the places that may", m)
	}
	return nil
}

// ---- scenario 4: the review ----

type upeReview struct {
	ID        int64
	State     string
	Commit    string `json:"commit_id"`
	Submitted string `json:"submitted_at"`
	URL       string `json:"html_url"`
	Body      string
}

// upeCurrent is the one review of <s> made at D, and the superseded others.
func upeCurrent(all []upeReview, d string) (cur upeReview, old []upeReview, err error) {
	n := 0
	for _, r := range all {
		r.Body = dtsLF(r.Body)
		if first, _, _ := strings.Cut(r.Body, "\n"); first != upeFirstLine {
			continue
		}
		if r.Commit == d {
			cur, n = r, n+1
		} else {
			old = append(old, r)
		}
	}
	if n != 1 {
		return cur, nil, fmt.Errorf("%d reviews of <s> have commit_id %s, want one", n, d)
	}
	if cur.State != "COMMENTED" || !strings.Contains(cur.Body, "An independent reviewer agent made this review.") {
		return cur, nil, fmt.Errorf("review %d has state %s, or does not say that an independent reviewer agent made it", cur.ID, cur.State)
	}
	return cur, old, nil
}

type upeEvent struct{ name, at string }

// upeDrafted: the PR was a draft at the time at. Its first change of that state
// tells how it was opened. Times are RFC 3339 in UTC, so they sort as text.
func upeDrafted(events []upeEvent, created, at string) error {
	i := slices.IndexFunc(events, func(e upeEvent) bool { return e.name == "ready_for_review" || e.name == "convert_to_draft" })
	draft := i >= 0 && events[i].name == "ready_for_review"
	for _, e := range events {
		if e.at <= at && (e.name == "ready_for_review" || e.name == "convert_to_draft") {
			draft = e.name == "convert_to_draft"
		}
		if e.at <= at && (e.name == "merged" || e.name == "closed") {
			return fmt.Errorf("the review of %s came after the PR was %s at %s", at, e.name, e.at)
		}
	}
	if !draft || at < created {
		return fmt.Errorf("the PR, opened %s, was no draft at %s: %v", created, at, events)
	}
	return nil
}

var (
	upeItemRE = regexp.MustCompile(`(?m)^P-250 item .*$`)
	upeAtDRE  = regexp.MustCompile(`(?m)^P-252 at D: .*$`)
	upeBadRE  = regexp.MustCompile(`(?im)\bfails item\b|^\W*fail\b|: fail\b|not approved`)
	upePathRE = regexp.MustCompile("(?m)^  - .*$")
)

func upeItems(body string) error {
	if m := upeBadRE.FindString(body); m != "" {
		return fmt.Errorf("the review says %q", m)
	}
	var want []string
	for k := 1; k <= 6; k++ {
		want = append(want, fmt.Sprintf("P-250 item (%d): pass", k))
	}
	return sabSame("the review's item lines", upeSorted(upeItemRE.FindAllString(body, -1)), want...)
}

func upeHolds(body string, paths []string) error {
	var want []string
	for _, p := range paths {
		want = append(want, "P-252 at D: "+p+": holds")
	}
	if !slices.Contains(paths, ttmWorkflow) {
		return fmt.Errorf("%s does not differ between <s> and D:\n%s", ttmWorkflow, strings.Join(paths, "\n"))
	}
	return sabSame("the review's lines at D", upeSorted(upeAtDRE.FindAllString(body, -1)), upeSorted(want)...)
}

var upeBlockPathRE = regexp.MustCompile("^  - `([^`]+)` \\([0-9a-f, ]+\\): holds$")

func upeLinked(block string, cur upeReview, paths []string) error {
	link := regexp.MustCompile(`(?m)^- Current review: ` + regexp.QuoteMeta(cur.URL) + `(?:[,.\s]|$)`)
	outcomes := regexp.MustCompile(`(?m)^- Outcome: \*\*(.+?)\*\*`).FindAllStringSubmatch(block, -1)
	if !link.MatchString(block) || strings.Count(block, "- Current review: ") != 1 {
		return fmt.Errorf("the block's one current review is not %s", cur.URL)
	}
	if len(outcomes) != 1 || outcomes[0][1] != "approved" {
		return fmt.Errorf("the block has the outcomes %q, want one, approved", outcomes)
	}
	var got []string
	for _, l := range upePathRE.FindAllString(block, -1) {
		m := upeBlockPathRE.FindStringSubmatch(l)
		if m == nil {
			return fmt.Errorf("the block's path line %q does not hold", l)
		}
		got = append(got, m[1])
	}
	return sabSame("the block's paths", upeSorted(got), upeSorted(paths)...)
}

var (
	upeOldRE = regexp.MustCompile("(?m)superseded: review ([0-9]+) on `?(" + ttmHash + ")`?, (approved|not approved), (.+); replaced by review ([0-9]+) on `?(" + ttmHash + ")`?\\.?$")
	upeNoRE  = regexp.MustCompile(`(?m)^(?:P-250 item (\([1-6]\)): fail\b|P-252 at D: .*: fails item (\([1-6]\)))`)
)

// upeSuperseded: each old review is of a D that a later one replaced, and its one
// superseded: line (P-252 (4)) names that review, its replacement and its finding.
func upeSuperseded(block string, cur upeReview, old []upeReview, commits []string, rows []upeRow) error {
	lines := upeOldRE.FindAllStringSubmatch(block, -1)
	if n := strings.Count(block, "superseded: "); n != len(old) || len(lines) != n {
		return fmt.Errorf("the block has %d superseded: lines, %d in their form, for %d older reviews", n, len(lines), len(old))
	}
	if len(old) == 0 {
		if !strings.Contains(block, "- Superseded reviews: none.") {
			return errors.New("no review is superseded and the block does not say so")
		}
		return nil
	}
	chain := append(slices.Clone(old), cur)
	slices.SortStableFunc(chain, func(a, b upeReview) int { return strings.Compare(a.Submitted, b.Submitted) })
	if last := chain[len(chain)-1]; last.ID != cur.ID {
		return fmt.Errorf("review %d of %s came after the current review %d", last.ID, last.Commit, cur.ID)
	}
	for i, r := range chain[:len(old)] {
		at := slices.IndexFunc(lines, func(m []string) bool { return m[1] == strconv.FormatInt(r.ID, 10) })
		if at < 0 || lines[at][2] != r.Commit {
			return fmt.Errorf("review %d of %s has no superseded: line", r.ID, r.Commit)
		}
		m := lines[at]
		was := slices.Index(commits, r.Commit)
		passed := slices.ContainsFunc(rows, func(w upeRow) bool { return w.head == r.Commit && strings.Contains(w.result, "`success`") })
		if was < 0 || was >= slices.Index(commits, cur.Commit) || !passed {
			return fmt.Errorf("review %d is of %s, which is no earlier commit of the PR with a passing run, so no replaced D", r.ID, r.Commit)
		}
		// The next review replaced it, and so in the end did the current one.
		if !slices.ContainsFunc([]upeReview{chain[i+1], cur}, func(n upeReview) bool { return m[5] == strconv.FormatInt(n.ID, 10) && m[6] == n.Commit }) {
			return fmt.Errorf("review %d is given as replaced by review %s on %s, want review %d on %s", r.ID, m[5], m[6], chain[i+1].ID, chain[i+1].Commit)
		}
		no := upeNoRE.FindAllStringSubmatch(r.Body, -1)
		if approved := len(no) == 0; approved != (m[3] == "approved") || approved != (m[4] == "none") {
			return fmt.Errorf("review %d has %d failed lines and is recorded as %s, %s", r.ID, len(no), m[3], m[4])
		}
		for _, f := range no {
			if !strings.Contains(m[4], f[1]+f[2]) {
				return fmt.Errorf("the finding recorded for review %d does not name item %s: %s", r.ID, f[1]+f[2], m[4])
			}
		}
	}
	return nil
}

var (
	upeNoPersonRE = regexp.MustCompile(`(?i)\b(?:not|no) (?:made )?(?:by )?(?:a )?(?:person|human)(?:['’]s)?\b`)
	upePersonRE   = regexp.MustCompile(`(?i)\b(?:person|people|human|humans|operator)\b`)
)

func upeNoPerson(texts ...string) error {
	for _, t := range texts {
		for _, l := range strings.Split(t, "\n") {
			if m := upePersonRE.FindString(upeNoPersonRE.ReplaceAllString(l, "")); m != "" && strings.Contains(strings.ToLower(l), "review") {
				return fmt.Errorf("a text on the review speaks of a %s:\n%s", m, l)
			}
		}
	}
	return nil
}

// ---- the steps ----

type upeWorld struct {
	*mcrSuite
	desc, created        string
	commits              []string
	s, m, o, d           string
	id, w, blob          string
	ancestry, laterReads []mcrRun
	tree, blobs          string
	headSha, conclusion  string
	log                  string
	hosted               []upeHosted
	paths, record, bytes string
	atX, atS             []string
	records              mcrRun
	runsOnD, gate        string
	firstOnD             []int
	checked              bool // D holds Stage 22.9's change
	gateDiff             string
	reviews              []upeReview
	current              upeReview
	old                  []upeReview
	differ               []string
	security             string
}

// gh is mcrSuite.gh without stderr in the result: gh writes hints there, which
// are no part of what it was asked for.
func (w *upeWorld) gh(args ...string) (string, error) {
	ctx := context.Background()
	if d, ok := w.t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d.Add(-mcrMargin))
		defer cancel()
	}
	line := "gh " + strings.Join(args, " ")
	fmt.Printf("    $ %s\n", line)
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir, cmd.WaitDelay = w.root, 10*time.Second
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %s: %w\n%s", mcrGH, line, err, stderr.String())
	}
	return string(out), nil
}

// upeJudged is the description without the quote of this suite's own run, which
// stands last and proves nothing about the stage.
func upeJudged(desc string) string {
	desc, _, _ = strings.Cut(desc, upeOwnQuote)
	return desc
}

func (w *upeWorld) live() error {
	if _, err := w.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.gh("pr", "list", "--repo", mcrSlug, "--head", upeBranch, "--state", "all", "--json", "number,headRefOid", "-q", `.[] | "\(.number) \(.headRefOid)"`)
	if err != nil {
		return err
	}
	if err := sabSame("the PRs of this stage's branch", strings.Fields(out), strconv.Itoa(upePR), upeHead); err != nil {
		return err
	}
	r, err := w.run(w.root, nil, "git", "cat-file", "-e", upeHead+"^{commit}")
	if err == nil && r.code != 0 {
		_, err = w.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", upePR))
	}
	if err != nil {
		return err
	}
	w.pr, w.head = upePR, upeHead
	if err := (&mcrRepair{s: w.mcrSuite}).fetched(); err != nil {
		return err
	}
	desc, err := w.description()
	w.desc = upeJudged(desc)
	return err
}

var upeWorkflowLineRE = regexp.MustCompile(`(?m)^Workflow file at dispatch \(P-201 \(7\)\): run ([0-9]+), head (` + ttmHash + `), main (` + ttmHash + `), blob (` + ttmHash + `)$`)

func (w *upeWorld) named() error {
	b, err := ttmSection(w.desc, upeCommits)
	if err != nil {
		return err
	}
	for _, f := range []struct {
		to   *string
		name string
	}{
		{&w.s, "`<s>`, #906's squash commit"},
		{&w.m, "`<m>`, Stage 22.8's squash commit (#993)"},
		{&w.o, "`<o>`, this stage's opening commit"},
		{&w.d, "D, the `headSha` of the first run below that passed and counts"},
	} {
		if *f.to, err = ttmField(b, f.name, ttmHash); err != nil {
			return err
		}
	}
	n := 0
	for _, m := range upeWorkflowLineRE.FindAllStringSubmatch(w.desc, -1) {
		if m[2] == w.d {
			w.id, w.w, w.blob, n = m[1], m[3], m[4], n+1
		}
	}
	if n != 1 {
		return fmt.Errorf("the PR has %d workflow file lines for D %s, want one", n, w.d)
	}
	fmt.Printf("    | D %s, W %s, run %s\n", w.d, w.w, w.id)
	return sabSame("<s> and <m>", []string{w.s, w.m}, upeS, ttmSquash)
}

func (w *upeWorld) readCommits() error {
	out, err := w.gh("pr", "view", strconv.Itoa(upePR), "--repo", mcrSlug, "--json", "commits,createdAt", "-q", `.createdAt, .commits[].oid`)
	if err != nil {
		return err
	}
	f := strings.Fields(out)
	if len(f) < 2 {
		return fmt.Errorf("gh pr view gives no commits: %q", out)
	}
	w.created, w.commits = f[0], f[1:]
	return nil
}

func (w *upeWorld) ancestor(a, b string) (mcrRun, error) {
	return w.run(w.root, nil, "git", "merge-base", "--is-ancestor", a, b)
}

func (w *upeWorld) readGit() error {
	if err := w.readCommits(); err != nil {
		return err
	}
	for _, p := range [][2]string{{w.s, w.d}, {w.m, w.d}, {w.o, w.d}, {w.d, upeHead}} {
		r, err := w.ancestor(p[0], p[1])
		if err != nil {
			return err
		}
		w.ancestry = append(w.ancestry, r)
	}
	var err error
	if w.tree, err = w.git("ls-tree", "-r", w.d); err != nil {
		return err
	}
	if w.blobs, err = w.git("rev-parse", w.w+":"+ttmWorkflow, w.d+":"+ttmWorkflow); err != nil {
		return err
	}
	base, err := w.git("merge-base", "origin/main", w.d)
	if err != nil {
		return err
	}
	for _, p := range [][2]string{{w.w, "origin/main"}, {strings.TrimSpace(base), w.w}} {
		r, err := w.ancestor(p[0], p[1])
		if err != nil {
			return err
		}
		w.laterReads = append(w.laterReads, r)
	}
	return nil
}

func (w *upeWorld) readRun() error {
	out, err := w.gh("run", "view", w.id, "--repo", mcrSlug, "--json", "headSha,conclusion", "-q", `"\(.headSha) \(.conclusion)"`)
	if err != nil {
		return err
	}
	w.headSha, w.conclusion, _ = strings.Cut(strings.TrimSpace(out), " ")
	// Not w.gh: its error would quote what was read of the log.
	l, err := w.run(w.root, nil, "gh", "run", "view", w.id, "--repo", mcrSlug, "--log")
	if err != nil || l.code != 0 {
		return fmt.Errorf("%s: %s gives no whole log (exit %d); GitHub deletes a log when its retention ends", mcrGH, l.line, l.code)
	}
	w.log = l.out
	fmt.Printf("    | headSha %s, conclusion %s, %d lines of log\n", w.headSha, w.conclusion, strings.Count(w.log, "\n"))
	out, err = w.gh("api", "--paginate", "repos/"+mcrSlug+"/actions/workflows/harness-testsign.yml/runs?branch="+upeBranch, "-q", `.workflow_runs[] | "\(.id) \(.event) \(.head_sha)"`)
	if err != nil {
		return err
	}
	for _, l := range dtsNonEmpty(out) {
		f := strings.Fields(l)
		if len(f) != 3 {
			return fmt.Errorf("the branch's run list has the line %q", l)
		}
		w.hosted = append(w.hosted, upeHosted{f[0], f[1], f[2]})
	}
	return nil
}

func (w *upeWorld) dispatchRows() ([]upeRow, error) {
	t, err := ttmSection(w.desc, upeDispatches)
	if err != nil {
		return nil, err
	}
	return upeRows(t)
}

func (w *upeWorld) othersListed() error {
	rows, err := w.dispatchRows()
	if err != nil {
		return err
	}
	if err := errors.Join(w.readRecord(), w.read507(), w.readReviews()); err != nil {
		return err
	}
	cur, _, err := upeCurrent(w.reviews, w.d)
	if err != nil {
		return err
	}
	return upeOthers(rows, w.hosted, w.id, append(slices.Clone(w.atX), w.bytes, cur.Body)...)
}

func (w *upeWorld) succeeded() error {
	out, err := w.gh("run", "view", w.id, "--repo", mcrSlug, "--json", "event,headBranch,attempt,workflowName", "-q", `"\(.event) \(.headBranch) \(.attempt) \(.workflowName)"`)
	if err != nil {
		return err
	}
	return sabSame("the run's headSha, conclusion, event, branch, attempt and workflow", append([]string{w.headSha, w.conclusion}, strings.Fields(out)...),
		w.d, "success", "workflow_dispatch", upeBranch, "1", "harness-testsign")
}

func (w *upeWorld) readRecord() error {
	b, err := w.git("merge-base", "origin/main", upeHead)
	if err != nil {
		return err
	}
	if w.paths, err = w.git("diff", "--name-only", strings.TrimSpace(b), upeHead, "--", ".", ":(exclude,glob)src/harness/test/e2e/harness-DSH-M5/"+upeName+"*"); err != nil {
		return err
	}
	if w.record, err = upeRecordPath(w.paths, w.d); err != nil {
		return err
	}
	w.bytes, err = w.git("show", upeHead+":"+w.record)
	return err
}

func (w *upeWorld) read507() error {
	for _, q := range []struct {
		to *[]string
		at string
	}{{&w.atX, upeHead}, {&w.atS, w.s}} {
		out, err := w.git("show", q.at+":"+upeRowsFile)
		if err != nil {
			return err
		}
		*q.to = upeRows507(out)
	}
	return nil
}

func (w *upeWorld) runRecords() error {
	dir, err := w.checkout(upeHead)
	if err != nil {
		return err
	}
	w.records, err = w.goRun(dir, mcrRecords)
	return err
}

func (w *upeWorld) sameAsArtifact() error {
	dir := w.t.TempDir()
	if _, err := w.gh("run", "download", w.id, "--repo", mcrSlug, "--name", "testsign-win", "--dir", dir); err != nil {
		return fmt.Errorf("%w (GitHub deletes an artifact when its retention ends)", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, path.Base(w.record)))
	if err != nil {
		return err
	}
	if string(b) != w.bytes {
		return fmt.Errorf("%s has %d bytes at X and %d other ones in the artifact of run %s", w.record, len(w.bytes), len(b), w.id)
	}
	return nil
}

func (w *upeWorld) readBlocks() (err error) {
	if w.runsOnD, err = ttmSection(w.desc, upeRunsOnD); err != nil {
		return err
	}
	if w.gate, err = ttmSection(w.desc, upeGateCheck); err != nil {
		return err
	}
	src, err := w.git("show", w.d+":"+upeKeychainFile)
	w.checked = strings.Contains(src, "h.Stdout.Dropped()") && strings.Contains(src, "h.Stderr.Dropped()")
	return err
}

func (w *upeWorld) quotesD() (err error) {
	w.firstOnD, err = upeDExits(w.runsOnD, w.d)
	fmt.Printf("    | the first command's exit codes on D: %v; D holds Stage 22.9's change: %t\n", w.firstOnD, w.checked)
	return err
}

func (w *upeWorld) quotesGate() error {
	for _, s := range []string{"`<s>` = `" + upeS + "`", "T = `" + upeT + "`"} {
		if !strings.Contains(w.gate, s) {
			return fmt.Errorf("the block does not name %s", s)
		}
	}
	return upeGateQuoted(w.gate)
}

func (w *upeWorld) readReviews() error {
	out, err := w.gh("api", "--paginate", fmt.Sprintf("repos/%s/pulls/%d/reviews", mcrSlug, upePR), "-q", ".[] | {id, state, commit_id, submitted_at, html_url, body}")
	if err != nil {
		return err
	}
	for dec := json.NewDecoder(strings.NewReader(out)); ; {
		var r upeReview
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("the PR's reviews: %w", err)
		}
		w.reviews = append(w.reviews, r)
	}
}

func (w *upeWorld) readReviewed() error {
	if err := errors.Join(w.readReviews(), w.readCommits()); err != nil {
		return err
	}
	out, err := w.git(append([]string{"diff", "--name-only", w.s, w.d, "--"}, upeReviewed...)...)
	if err != nil {
		return err
	}
	w.differ = dtsNonEmpty(out)
	fmt.Printf("    | %d reviews, %d paths differ\n", len(w.reviews), len(w.differ))
	w.security, err = ttmSection(w.desc, upeSecurity)
	return err
}

func (w *upeWorld) postedOnDraft() error {
	out, err := w.gh("api", "--paginate", fmt.Sprintf("repos/%s/issues/%d/events", mcrSlug, upePR), "-q", `.[] | "\(.event) \(.created_at)"`)
	if err != nil {
		return err
	}
	var events []upeEvent
	for _, l := range dtsNonEmpty(out) {
		name, at, _ := strings.Cut(strings.TrimSpace(l), " ")
		events = append(events, upeEvent{name, at})
	}
	return upeDrafted(events, w.created, w.current.Submitted)
}

var upe *mcrSuite

func InitializeScenario_evidence_record_repair_recovery_updater_post_merge_evidence_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, upe.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &upeWorld{mcrSuite: upe}

	step("this stage's PR, read live, whose head is X, with origin/main fetched", w.live)
	step("the D, <s>, <m> and <o> of its Commits (P-252) block, and the run id, W and blob of its workflow file line for D", w.named)

	step(`the PR's commits, the four ancestor checks, "git ls-tree -r <D>" and P-201 (7)'s four later-reading commands are read`, w.readGit)
	step(`"gh run view <run id> --json headSha,conclusion", "gh run view <run id> --log" and the branch's paginated harness-testsign.yml runs are read`, w.readRun)
	step("D and <o> are commits of the PR", func() error {
		if !slices.Contains(w.commits, w.d) || w.commits[0] != w.o {
			return fmt.Errorf("the PR's commits are %q, want D %s among them and <o> %s first", w.commits, w.d, w.o)
		}
		return nil
	})
	step("<s>, <m> and <o> are ancestors of D, and D is an ancestor of X", func() error { return ptsZero(w.ancestry...) })
	step(`no line of D's tree starts with "160000"`, func() error {
		if w.tree == "" || strings.Contains("\n"+w.tree, "\n160000") {
			return fmt.Errorf("the tree of D is empty (%d bytes) or holds a submodule", len(w.tree))
		}
		return nil
	})
	step("the workflow file has the recorded blob at W and at D, and both ancestor checks of W exit 0", func() error {
		return errors.Join(sabSame("the workflow's blobs at W and at D", strings.Fields(w.blobs), w.blob, w.blob), ptsZero(w.laterReads...))
	})
	step("exactly one row of the Dispatches table has the run, no two rows have the same run, and neither that row nor an earlier one lists it from before its dispatch", func() error {
		rows, err := w.dispatchRows()
		if err != nil {
			return err
		}
		return upeMade(rows, w.id, w.d, w.w)
	})
	step("the run's headSha is D and its conclusion success, of the first attempt of a dispatch on this stage's branch", w.succeeded)
	step(`the log holds "`+ttmEnv+`***" and never that name followed by 40 hexadecimal digits`, func() error { return errors.Join(ttmStars(w.log), ttmHidden(w.log)) })
	step("every other testsign dispatch of the branch is listed with its run id, headSha and cause, and no 50.7 row, no record and not the current review cites one", w.othersListed)

	step(`"git diff --name-only $(git merge-base origin/main <X>) <X>" runs, leaving out this stage's e2e files, and the testsign-win- file it lists is read`, w.readRecord)
	step(`the "| 50.7 |" rows of DH-S-50.md are read at X and at <s>`, w.read507)
	step(`"GOWORK=off `+mcrRecords+`" runs in a clean checkout of X`, w.runRecords)
	step("the paths are DH-S-50.md and that one record under evidence/runs/", func() error { return sabSame("the PR's paths", strings.Fields(w.paths), upeRowsFile, w.record) })
	step(`the record names D with "tree: clean" and "exit: 0"`, func() error { return upeRecord(w.bytes, w.d) })
	step("the record is byte-identical to the file of its name in the run's artifact", w.sameAsArtifact)
	step("the signed Windows row cites D and the run, the WSL row cites D, and no 50.7 row cites effb26b5", func() error { return upeCites(w.atX, w.d, w.id, w.record) })
	step("the fed0beb7 and 0328a3d9 rows are byte-identical at both commits", func() error { return upeKept(w.atX, w.atS, w.d) })
	step("the records command exits 0", func() error { return mcrShapeHolds(w.records) })

	step("its Runs on D (P-252) and Gate check after the merge (P-252) blocks are read", w.readBlocks)
	step(`"git diff --name-only <s>~1 <s> -- tools/harness-gate" runs`, func() (err error) {
		w.gateDiff, err = w.git("diff", "--name-only", w.s+"~1", w.s, "--", "tools/harness-gate")
		return err
	})
	step("the Runs on D block names D and quotes P-201 (4)'s two commands with their exit codes, the second with 0", w.quotesD)
	step("the first exits 0 and the block has no failure, or P-252 (8) or (9) settles each test that failed in it", func() error { return upeDSettled(w.runsOnD, w.d, w.firstOnD, w.checked) })
	step("the Gate check block names T and <s> and quotes P-252 (6)'s two commands, the first with exit code 0 and the second with exit code 1 and P-264's log name and SHA-256", w.quotesGate)
	step(`it quotes exactly two top-level "--- FAIL:" lines, TestAckProbeJoinsTheSender and TestLaneQueueLapsesUnclaimedWindows, and the "FAIL" line of tools/harness-gate`, func() error { return upeFailures(w.gate) })
	step("it gives P-264's alone result for each of the two tests, with that log's SHA-256", func() error { return upeAloneResults(w.gate) })
	step("it says that P-264 settles the run, never calls it passed, and calls the two gate runs this stage's agent's own", func() error { return upeSettled(w.gate) })
	step(`the git diff prints only "tools/harness-gate/lanes/win.ps1"`, func() error {
		return sabSame("the gate module's paths in #906", strings.Fields(w.gateDiff), "tools/harness-gate/lanes/win.ps1")
	})

	step(`the PR's paginated reviews and "git diff --name-only <s> <D>" over P-252 (4)'s files are read`, w.readReviewed)
	step(`exactly one review with the first line "`+upeFirstLine+`" is of D, has state COMMENTED and says that an independent reviewer agent made it`, func() (err error) {
		w.current, w.old, err = upeCurrent(w.reviews, w.d)
		return err
	})
	step("it was posted while the PR was a draft", w.postedOnDraft)
	step(`it has one line "P-250 item (k): pass" for each k of 1 to 6, and no "fail" or "fails item" line`, func() error { return upeItems(w.current.Body) })
	step(`it has one line "P-252 at D: <path>: holds" for each listed path, the testsign workflow among them`, func() error { return upeHolds(w.current.Body, w.differ) })
	step("the Security review after the merge (P-250) block links it with outcome approved and lists the same paths", func() error { return upeLinked(w.security, w.current, w.differ) })
	step(`every other review with that first line is of a replaced D, and the block has its "superseded:" line with its finding and the review that replaced it`, func() error {
		rows, err := w.dispatchRows()
		if err != nil {
			return err
		}
		return upeSuperseded(w.security, w.current, w.old, w.commits, rows)
	})
	step("neither the review nor the PR description calls the review a person's", func() error { return upeNoPerson(w.current.Body, w.desc) })
}

func TestE2E_evidence_record_repair_recovery_updater_post_merge_evidence_on_main(t *testing.T) {
	kw, err := mcrKeywords(upeFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	upe = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                upeName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_updater_post_merge_evidence_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{upeFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the feature has a scenario that did not pass")
	}
}

// ---- what the judges refuse ----

var (
	upeDraftD = strings.Repeat("d", 40)
	upeDraftW = strings.Repeat("a", 40)
)

func TestUpeARunThatIsNotTheBranchsOwnIsRefused(t *testing.T) {
	old := strings.Repeat("e", 40)
	row := func(n int, before, run, result string) string {
		return fmt.Sprintf("| %d | time | `%s` | `%s` | %s | %s | %s |\n", n, upeDraftD, upeDraftW, before, run, result)
	}
	moved := "`success`, `" + old + "`, not counted: the branch moved (ancestor check of W)"
	hosted := []upeHosted{{"22", "workflow_dispatch", upeDraftD}, {"11", "workflow_dispatch", old}}
	judge := func(table string, runs []upeHosted, cited ...string) error {
		rows, err := upeRows(table)
		if err != nil {
			return err
		}
		return errors.Join(upeMade(rows, "22", upeDraftD, upeDraftW), upeOthers(rows, runs, "22", cited...))
	}
	two := row(1, "none", "11", moved) + row(2, "11", "22", "counts")
	ttmRefused(t, []ttmCase{
		{"the true table", judge(two, hosted, "cites 22")},
		{"no row of the run", judge(row(1, "none", "11", moved), hosted)},
		{"two rows of one run", judge(two+row(3, "11", "11", moved), hosted)},
		{"seen before an earlier dispatch", judge(sabSwap(two, "none", "22"), hosted)},
		{"no list from before", judge(sabSwap(two, "none", ""), hosted)},
		{"a link to another run", judge(sabSwap(two, "| 22 |", "| [22](https://github.com/"+mcrSlug+"/actions/runs/11) |"), hosted)},
		{"another W", judge(strings.ReplaceAll(two, upeDraftW, old), hosted)},
		{"an unlisted run", judge(two, append(slices.Clone(hosted), upeHosted{"33", "workflow_dispatch", old}))},
		{"a listed run that GitHub does not have", judge(two, hosted[:1])},
		{"a run without its cause", judge(sabSwap(two, "not counted: the branch moved (ancestor check of W)", ""), hosted)},
		{"a moved branch without the failed check", judge(sabSwap(two, " (ancestor check of W)", ""), hosted)},
		{"a run without its headSha", judge(sabSwap(two, old, "x"), hosted)},
		{"a cited run that does not count", judge(two, hosted, "cites run 11")},
		{"a pushed run", judge(two, []upeHosted{hosted[0], {"11", "push", old}})},
	})
}

func TestUpeAnotherRecordOrRowIsRefused(t *testing.T) {
	rec := upeEvidence + "runs/testsign-win-ddddddd-20261229T0659Z.txt"
	paths := func(s string) error { _, err := upeRecordPath(s, upeDraftD); return err }
	text := "commit: " + upeDraftD + "\ntree: clean\n--- PASS: TestX (1.00s)\nexit: 0\n"
	row := func(what, note, commit string) string {
		return "| 50.7 | " + what + " | " + note + " | agent | " + commit + " | manual |"
	}
	kept := []string{"| 50.7 | DH-D-CLI-8 |  |  |", row("first", "a", "fed0beb7"), row("second", "b", "0328a3d9")}
	atS := append(slices.Clone(kept), row("Signed repeat on Windows", "c", upeReplaced), row("Repeat on Linux (WSL)", "d", upeReplaced))
	win := row("Signed repeat on Windows", upeDraftD+", run 22, "+path.Base(rec), "dddddddd")
	wsl := row("Repeat on Linux (WSL)", upeDraftD, "dddddddd")
	rows := func(atX ...string) error {
		return errors.Join(upeCites(atX, upeDraftD, "22", rec), upeKept(atX, atS, upeDraftD))
	}
	ttmRefused(t, []ttmCase{
		{"the true evidence", errors.Join(paths(upeRowsFile+"\n"+rec+"\n"), upeRecord(text, upeDraftD), rows(append(slices.Clone(kept), win, wsl)...))},
		{"a third path", paths(upeRowsFile + "\n" + rec + "\nsrc/x.go\n")},
		{"a record of another commit", paths(upeRowsFile + "\n" + strings.Replace(rec, "ddddddd", "eeeeeee", 1))},
		{"a dirty tree", upeRecord(sabSwap(text, "clean", "dirty"), upeDraftD)},
		{"a failed run", upeRecord(sabSwap(text, "exit: 0", "exit: 1"), upeDraftD)},
		{"a skipped test", upeRecord(sabSwap(text, "--- PASS", "--- SKIP"), upeDraftD)},
		{"another commit's record", upeRecord(text, upeDraftW)},
		{"no WSL row", rows(append(slices.Clone(kept), win)...)},
		{"a Windows row without the run", rows(append(slices.Clone(kept), sabSwap(win, "run 22", "a run"), wsl)...)},
		{"a row that still cites the replaced commit", rows(append(slices.Clone(kept), win, wsl, atS[4])...)},
		{"an edited older row", rows(kept[0], sabSwap(kept[1], "| a |", "| a. |"), kept[2], win, wsl)},
		{"a lost older row", rows(kept[0], kept[1], win, wsl)},
	})
}

func TestUpeAFailedRunGivenAsPassedIsRefused(t *testing.T) {
	table := func(cmds []string, exits ...string) (s string) {
		for i, c := range cmds {
			s += "| `" + strings.ReplaceAll(c, "|", `\|`) + "` | " + exits[i] + " | " + upeGateLog + " |\n"
		}
		return s
	}
	onD := "D = `" + upeDraftD + "`\n\n" + table(upeDCommands, "0", "0") + "\n" + upeNoFailure + "\n"
	clean := func(pairs ...string) error { return upeJudgeD(sabSwap(onD, pairs...), true) }
	gate := "`The second command exited 1. Its two failed tests are outside #906's diff and pass 3 of 3 alone on <s>; settled by P-264.`\n\n" +
		"The runs are this stage's agent's own and not Forge's gate.\n\n" + table(upeGateCommands, "0 (gofmt, vet and staticcheck pass)", "**1**") +
		"\n```\n--- FAIL: TestAckProbeJoinsTheSender (11.58s)\n    --- FAIL: TestAckProbeJoinsTheSender/sends_and_exits (3.42s)\n" +
		"--- FAIL: TestLaneQueueLapsesUnclaimedWindows (29.90s)\n    x_test.go:6: exit 0, want 124:\nFAIL\tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t729.876s\n```\n\nEnd.\n"
	for _, a := range upeAlone {
		gate += "| " + strings.Join(a, " | ") + " |\n"
	}
	judge := func(pairs ...string) error {
		b := sabSwap(gate, pairs...)
		return errors.Join(upeGateQuoted(b), upeFailures(b), upeAloneResults(b), upeSettled(b))
	}
	ttmRefused(t, []ttmCase{
		{"the true blocks", errors.Join(clean(), judge())},
		{"a failed command on D", clean("| 0 |", "| 1 |")},
		{"another command on D", clean("./internal/update/... ", "")},
		{"a failure beside exit 0", clean(upeNoFailure, upeNoFailure+"\n--- FAIL: TestX (1s)")},
		{"a blocked test beside exit 0", clean(upeNoFailure, upeNoFailure+" TestX is blocked on Windows.")},
		{"the failed gate at exit 0", judge("**1**", "0")},
		{"another skip list", judge("TestBudget", "Test")},
		{"a third failed test", judge("FAIL\tgithub", "--- FAIL: TestX (1s)\nFAIL\tgithub")},
		{"one failure left out", judge("--- FAIL: TestLaneQueueLapsesUnclaimedWindows (29.90s)\n", "")},
		{"no package line", judge("FAIL\tgithub", "ok\tgithub")},
		{"another alone log", judge("26c33fa8", "00000000")},
		{"an alone run that failed", judge("12.709 s | 0", "12.709 s | 1")},
		{"not settled", judge("settled by P-264", "to be settled")},
		{"the run called passed", judge("End.", "The second command passed.")},
		{"the gate called green", judge("End.", "The gate on `<s>` is green.")},
		{"given as Forge's gate", judge("this stage's agent's own and not Forge's gate", "Forge's gate")},
	})
}

func TestUpeTheSuitesOwnQuoteIsNoEvidence(t *testing.T) {
	desc := upeRunsOnD + "\n\nD\n"
	quote := upeOwnQuote + "\nno text calls the review a person's\n\n" + upeGateCheck + "\n\nexit 1\n"
	if upeNoPerson(quote) == nil {
		t.Error("the quote holds nothing that a judge would refuse")
	}
	if _, err := ttmSection(upeJudged(desc+quote), upeGateCheck); err == nil || upeJudged(desc+quote) != desc {
		t.Errorf("the quote is read as evidence: %q", upeJudged(desc+quote))
	}
}

func upeJudgeD(block string, checked bool) error {
	first, err := upeDExits(block, upeDraftD)
	if err != nil {
		return err
	}
	return upeDSettled(block, upeDraftD, first, checked)
}

func TestUpeAFailureOnDThatIsNotSettledIsRefused(t *testing.T) {
	const stays, later = "TestSafeLaunchRefusesAttachAsSafeMode", "TestInstalledPluginRunsInTheShippedProfile"
	row := func(i int, exit string) string { return "| `" + upeDCommands[i] + "` | " + exit + " | log |\n" }
	red, sum := row(0, "1"), strings.Repeat("0f", 32)
	event := func(name string) string {
		return "  - Event 1116 names `C:\\T\\" + name + "123\\001\\stub-plugin.exe`; the first failure says `it " + upeVirus + "`.\n"
	}
	const (
		whole  = "checked by the test, nothing dropped"
		small  = "0 lines; the run's part has 10936 bytes, limit 4194304"
		wsl    = "  - WSL, on D: passed. A result of WSL only, not a pass on Windows.\n"
		again  = "  - 3 runs of the command, each blocked, then 1 run alone, which passed on D.\n"
		noDump = "        release_keychain_test.go:250: " + upeNoDump + ": open x\n"
		below  = "        toolu_1 key=<key>\n"
		alone  = "  - It passed in 2 runs alone on D.\n"
	)
	head := "D = `" + upeDraftD + "`\n\n" + red + red + red + row(1, "0") + "\n"
	block := head + "- `" + stays + "`: `blocked on Windows`.\n" + event(stays) + "  - 3 runs of the command and 3 runs alone, each blocked.\n" + wsl + "  - Owner: Stage 3.8's Windows lane.\n" +
		"- `" + later + "`: blocked by Defender at first.\n" + event(later) + again + "  - Owner: Stage 22.10.\n" +
		"- `" + upeKeychain + "`: set aside.\n  - Failed run 1, `d-1.txt`, `" + sum + "`. The check of the child's environment was not made.\n    ```\n    --- FAIL: " + upeKeychain + " (9.00s)\n" +
		noDump + below + "    ```\n    `provider key in this run's output: " + whole + "`\n" + alone + "  - Owner: Stage 22.9.\n"
	judge := func(pairs ...string) error { return upeJudgeD(sabSwap(block, pairs...), true) }
	before := func(pairs ...string) error {
		return upeJudgeD(sabSwap(sabSwap(block, below, "", whole, small), pairs...), false)
	}
	other := "- `TestX`: set aside.\n  - Owner: Stage 1.\n"
	ttmRefused(t, []ttmCase{
		{"the settled blocks, with and without Stage 22.9's change", errors.Join(judge(), before())},
		{"a failed second command", judge(row(1, "0"), row(1, "1"))},
		{"a fourth run", judge(red, red+red)},
		{"a run after exit 0", judge(red, row(0, "0"))},
		{"an exit code of no test", judge("| 1 |", "| 2 |")},
		{"nothing settled", upeJudgeD(head, true)},
		{"another test settled", judge("- `"+stays, other+"- `"+stays)},
		{"the egress census set aside", judge("- `"+stays, strings.Replace(other, "TestX", "TestEgressCensus", 1)+"- `"+stays)},
		{"a failure without an entry", judge("- `"+stays, "    --- FAIL: TestX (1.00s)\n- `"+stays)},
		{"a build error", judge("- `"+stays, "FAIL\tx [build failed]\n- `"+stays)},
		{"a timeout", judge("- `"+stays, "panic: test timed out after 10m0s\n- `"+stays)},
		{"no Defender event", judge("Event 1116", "Something")},
		{"an event in another directory", judge(stays+"123", "TestOther123")},
		{"another first failure", judge(upeVirus, "is missing")},
		{"no WSL pass", judge(wsl, "")},
		{"a WSL pass on another commit", judge("WSL, on D", "WSL, on X")},
		{"a blocked test given as passed", judge(wsl, wsl+"  - A later run passed.\n")},
		{"a blocked test given as passed beside WSL", judge("WSL only, not a pass on Windows", "WSL, and it passed on Windows")},
		{"blocked before the runs are used up", judge("3 runs alone, each", "1 run alone, each")},
		{"blocked with the last run green", judge(red+red+red, red+red+row(0, "0"))},
		{"a blocked test without its owner", judge("Stage 3.8's Windows lane", "nobody")},
		{"no later pass and not listed as blocked", judge(", which passed on D", "")},
		{"no pass of the keychain test on D", judge(alone, "  - It passed in 2 runs alone.\n")},
		{"an eleventh run alone", judge("2 runs alone", "11 runs alone")},
		{"a keychain test of no owner", judge("Stage 22.9.", "nobody.")},
		{"a leak as a second error", judge(noDump, "        release_keychain_test.go:190: the run's output shows the key:\n"+noDump)},
		{"an incomplete output", judge(noDump, "        release_keychain_test.go:196: the run's stdout is incomplete: 9 bytes dropped\n"+noDump)},
		{"another error", judge(upeNoDump, "exit 78")},
		{"the key in the quote", judge("key=<key>", "said "+kstKey)},
		{"a secret's value in the quote", judge("key=<key>", "GH_TOKEN=abcdefgh12")},
		{"21 quoted lines", judge(below, strings.Repeat(below, 21))},
		{"no line on the key", judge("provider key in this run's output: ", "")},
		{"no word on the check that was not made", judge("was not made", "was made")},
		{"no output file", judge(sum, "")},
		{"the size where the test checks itself", judge(whole, small)},
		{"the test's check where it makes none", before(small, whole)},
		{"the key found", before("0 lines", "1 lines")},
		{"a part that reached the limit", before("10936", "4194304")},
		{"a line below the error before Stage 22.9", before(noDump, noDump+below)},
	})
}

func TestUpeAReviewThatDoesNotStandIsRefused(t *testing.T) {
	paths := []string{ttmWorkflow, "src/x.go"}
	body := upeFirstLine + "\n\nAn independent reviewer agent made this review.\n"
	for k := 1; k <= 6; k++ {
		body += fmt.Sprintf("P-250 item (%d): pass\n- A failed rename is undone.\n", k)
	}
	body += "P-252 at D: " + paths[0] + ": holds\nP-252 at D: " + paths[1] + ": holds\n"
	block := "- Current review: https://x/1#r-7, a COMMENT review.\n  - `" + paths[0] + "` (3af59bafc): holds\n  - `" + paths[1] + "` (1c7db67ba, c7ed00bc3): holds\n" +
		"- Outcome: **approved**.\n- Superseded reviews: none.\n"
	judge := func(r upeReview, block string, more ...upeReview) error {
		cur, before, err := upeCurrent(append(more, r), upeDraftD)
		if err != nil {
			return err
		}
		return errors.Join(upeItems(cur.Body), upeHolds(cur.Body, paths), upeLinked(block, cur, paths),
			upeSuperseded(block, cur, before, []string{upeDraftD}, nil), upeNoPerson(cur.Body, block))
	}
	is := func(state, commit string, pairs ...string) upeReview {
		return upeReview{ID: 7, State: state, Commit: commit, URL: "https://x/1#r-7", Body: sabSwap(body, pairs...)}
	}
	says := func(pairs ...string) error { return judge(is("COMMENTED", upeDraftD, pairs...), block) }
	has := func(pairs ...string) error { return judge(is("COMMENTED", upeDraftD), sabSwap(block, pairs...)) }
	ttmRefused(t, []ttmCase{
		{"the true review", errors.Join(says(), has("a COMMENT review", "not a person's review"))},
		{"an approval", judge(is("APPROVED", upeDraftD), block)},
		{"a review of another commit", judge(is("COMMENTED", upeDraftW), block)},
		{"two reviews of D", judge(is("COMMENTED", upeDraftD), block, is("COMMENTED", upeDraftD))},
		{"no reviewer agent", says("An independent reviewer agent", "The author")},
		{"a failed item", says("item (5): pass", "item (5): fail")},
		{"a missing item", says("P-250 item (6): pass\n", "")},
		{"a path that fails an item", says("src/x.go: holds", "src/x.go: fails item (6)")},
		{"a path left out", says("P-252 at D: src/x.go: holds\n", "")},
		{"a person's review", says("An independent reviewer agent made this review.", "An independent reviewer agent made this review. A person approved this review.")},
		{"a link to another review", has("#r-7", "#r-70")},
		{"a block that is not approved", has("**approved**", "**not approved**")},
		{"a block without a path", has("  - `src/x.go` (1c7db67ba, c7ed00bc3): holds\n", "")},
		{"an operator's review in the block", has("a COMMENT review", "the operator's review")},
		{"an older review without its line", judge(is("COMMENTED", upeDraftD), block, upeReview{ID: 5, Commit: upeDraftW, Body: upeFirstLine})},
	})
}

func TestUpeAWrongRecordOfAReplacedReviewIsRefused(t *testing.T) {
	c1, c2, d := strings.Repeat("1", 40), strings.Repeat("2", 40), upeDraftD
	r1 := upeReview{ID: 5, Commit: c1, Submitted: "2026-01-01T01:00:00Z", Body: "P-250 item (5): fail\nP-252 at D: src/x.go: fails item (6)\n"}
	r2 := upeReview{ID: 6, Commit: c2, Submitted: "2026-01-01T02:00:00Z", Body: "P-250 item (5): pass\n"}
	cur := upeReview{ID: 7, Commit: d, Submitted: "2026-01-01T03:00:00Z"}
	rows := []upeRow{{head: c1, result: "`success`"}, {head: c2, result: "`success`"}, {head: d, result: "`success`"}}
	block := "- superseded: review 5 on " + c1 + ", not approved, item (5) at line 100 and item (6); replaced by review 6 on " + c2 + "\n" +
		"- superseded: review 6 on " + c2 + ", approved, none; replaced by review 7 on " + d + "\n"
	judge := func(pairs ...string) error {
		return upeSuperseded(sabSwap(block, pairs...), cur, []upeReview{r2, r1}, []string{c1, c2, d}, rows)
	}
	late := r2
	late.Submitted = "2026-01-01T04:00:00Z"
	ttmRefused(t, []ttmCase{
		{"the true lines", errors.Join(judge(), judge("review 6 on "+c2+"\n", "review 7 on "+d+"\n"))},
		{"an unknown replacement", judge("by review 7", "by review 8")},
		{"a replacement on another commit", judge("review 7 on "+d, "review 7 on "+c2)},
		{"replaced by itself", judge("by review 6 on "+c2, "by review 5 on "+c1)},
		{"replaced by an older review", judge("by review 7 on "+d, "by review 5 on "+c1)},
		{"a line on another old D", judge("review 5 on "+c1, "review 5 on "+c2)},
		{"one line twice, the other missing", judge("superseded: review 6 on "+c2, "superseded: review 5 on "+c1)},
		{"a refusal recorded as approved", judge("not approved, item (5) at line 100 and item (6)", "approved, none")},
		{"an approval recorded as refused", judge(", approved, none", ", not approved, item (5)")},
		{"a finding left out", judge(" and item (6)", "")},
		{"another finding", judge("item (5) at", "item (4) at")},
		{"no finding", judge("item (5) at line 100 and item (6)", "none")},
		{"a review after the current one", upeSuperseded(block, cur, []upeReview{r1, late}, []string{c1, c2, d}, rows)},
		{"an old D that is no commit of the PR", upeSuperseded(block, cur, []upeReview{r1, r2}, []string{c2, d}, rows)},
		{"an old D without a passing run", upeSuperseded(block, cur, []upeReview{r1, r2}, []string{c1, c2, d}, rows[1:])},
	})
}

func TestUpeAReviewAfterTheDraftIsRefused(t *testing.T) {
	ev := []upeEvent{{"ready_for_review", "2026-01-01T03:00:00Z"}, {"convert_to_draft", "2026-01-01T05:00:00Z"}, {"ready_for_review", "2026-01-01T07:00:00Z"}, {"merged", "2026-01-01T08:00:00Z"}}
	at := func(h string, ev []upeEvent) error {
		return upeDrafted(ev, "2026-01-01T01:00:00Z", "2026-01-01T"+h+":00:00Z")
	}
	ttmRefused(t, []ttmCase{
		{"while a draft, first and again", errors.Join(at("02", ev), at("06", ev))},
		{"once ready", at("04", ev)},
		{"after the merge", at("09", ev)},
		{"a PR that never was a draft", at("02", ev[3:])},
		{"a PR opened ready", at("02", ev[1:])},
	})
}
