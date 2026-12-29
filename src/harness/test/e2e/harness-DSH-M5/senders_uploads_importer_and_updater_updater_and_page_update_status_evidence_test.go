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
	upsKeyWord = "dshtest-keychain-provider-key" // the start of the test's own key
	upsKeyFile = "src/harness/internal/boot/builtin/release_keychain_test.go"
	upsReview1 = "6523334302" // the review of e6493d31 on #906
)

// upsPackage has the tests whose failure a rule can set aside, with their packages: the six
// that Defender can block (P-252 (8)), and the keychain test ((9)).
var upsPackage = map[string]string{"TestManagerFirstInstallJoinsTheBasePluginGroup": "internal/boot/plugins",
	"TestAttachOnAFreshHomeLeavesTheProfileUnchanged": "internal/boot/plugins/tool", "TestModelAuthoredOffRefusesAttachBeforeConsent": "internal/boot",
	"TestInstalledPluginRunsInTheShippedProfile": "internal/boot", "TestSafeLaunchRefusesAttachAsSafeMode": "internal/boot",
	"TestReleaseResumeDoesNotRestoreAnAttachedPlugin": "internal/boot/builtin", upsKeyTest: "internal/boot/builtin"}

// upsRequired are the tests that P-201 (3) and the scenarios on it name: no run may skip one.
var upsRequired = []string{"TestReferenceIsCurrent", "TestEveryReasonHasAStatus", "TestCataloguesEqualCommittedFiles", "TestRunWritesTheCataloguesIntoOut", "TestEgressCensus"}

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

// upsCountedRun is the run of the "Workflow file at dispatch" line that made the standing D,
// the one that the block of its runs names. The lines of a D that was replaced may stay, and so
// may the line of another run on the same D: the run's own row in Dispatches tells them apart.
func upsCountedRun(text string) (upsCounted, error) {
	block, err := upsTitled(text, "Runs on D (P-252)")
	rows, said, err2 := upsDispatchRows(text)
	if err := errors.Join(err, err2); err != nil {
		return upsCounted{}, err
	}
	stands := strings.Join(slices.DeleteFunc(upsLines(block), regexp.MustCompile(`(?i)\b(replace[sd]?|superseded)\b`).MatchString), "\n")
	var c []upsCounted
	var why []error
	for _, m := range regexp.MustCompile(`(?m)^(?:- )?Workflow file at dispatch \(P-201 \(7\)\): run (\d+), head ([0-9a-f]{40}), main ([0-9a-f]{40}), blob ([0-9a-f]{40})\r?$`).FindAllStringSubmatch(text, -1) {
		if !strings.Contains(stands, m[2]) {
			continue
		}
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err == nil {
			err = upsQualifies(rows, said, m[1], m[3])
		}
		if err != nil {
			why = append(why, err)
			continue
		}
		c = append(c, upsCounted{id, m[2], m[3], m[4]})
	}
	if len(c) != 1 {
		return upsCounted{}, errors.Join(append(why, fmt.Errorf(`%d "Workflow file at dispatch" lines have the D of the runs on D and a run that counts, want 1`, len(c)))...)
	}
	for _, l := range upsLines(stands) {
		for _, id := range upsRunID.FindAllString(l, -1) {
			if id != strconv.FormatInt(c[0].run, 10) && !upsSetAside(l, id) && slices.ContainsFunc(rows, func(r upsRow) bool { return r.run == id }) {
				return upsCounted{}, fmt.Errorf("the runs on D name the run %s, and %d is the one that counts", id, c[0].run)
			}
		}
	}
	return c[0], nil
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

type upsRow struct{ run, w, result string }

// upsDispatchRows are the rows of the Dispatches table that have a run, and every line of text
// that can say something of a run: all but the lists of ids that were there before.
func upsDispatchRows(text string) (rows []upsRow, said []string, err error) {
	block, err := upsTitled(text, "Dispatches")
	if err != nil {
		return nil, nil, err
	}
	var col map[string]int
	before := map[string]bool{}
	said = upsLines(strings.Replace(strings.ReplaceAll(text, "\r\n", "\n"), block, "", 1))
	for n, l := range upsLines(block) {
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
					return nil, nil, fmt.Errorf("the Dispatches table has no column %q", name)
				}
			}
			continue
		}
		if strings.Trim(l, "|-: ") == "" {
			continue
		}
		if len(cells) <= max(col["w"], col["before"], col["run"], col["result"]) {
			return nil, nil, fmt.Errorf("line %d of the Dispatches is a short row", n+1)
		}
		for _, b := range upsRunID.FindAllString(cells[col["before"]], -1) {
			before[b] = true
		}
		said = append(said, strings.Join(slices.Delete(slices.Clone(cells), col["before"], col["before"]+1), " "))
		made := slices.Compact(upsRunID.FindAllString(cells[col["run"]], -1)) // a link has it twice
		if len(made) == 0 {
			continue
		}
		if len(made) > 1 || before[made[0]] || slices.ContainsFunc(rows, func(r upsRow) bool { return r.run == made[0] }) {
			return nil, nil, fmt.Errorf("line %d of the Dispatches: the row's run is not one new run", n+1)
		}
		rows = append(rows, upsRow{made[0], upsHash.FindString(cells[col["w"]]), cells[col["result"]]})
	}
	return rows, said, nil
}

// upsQualifies: the run has a row with that W and a success as its result, and nothing takes
// it back.
func upsQualifies(rows []upsRow, said []string, id, w string) error {
	i := slices.IndexFunc(rows, func(r upsRow) bool { return r.run == id })
	if i < 0 || rows[i].w != w {
		return fmt.Errorf("the run %s has no row with main at %s", id, w)
	}
	if res := rows[i].result; !regexp.MustCompile(`\bsuccess\b`).MatchString(res) || regexp.MustCompile(`(?i)not counted|\bfail|\breplaced\b|\bsuperseded\b`).MatchString(res) {
		return fmt.Errorf("the result of run %s is no success that counts", id)
	}
	if slices.ContainsFunc(said, func(l string) bool { return upsSetAside(l, id) }) {
		return fmt.Errorf("a line of the description sets the run %s aside", id)
	}
	return nil
}

// upsDispatchTable: the counted run is a run of the branch whose row qualifies, and every other
// run of the branch is listed with its head and why it is no evidence.
func upsDispatchTable(text string, c upsCounted, runs []upsDispatch) error {
	rows, said, err := upsDispatchRows(text)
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
	for _, r := range rows {
		if known[r.run].ID == 0 {
			return fmt.Errorf("the row's run %s is not of the branch", r.run)
		}
	}
	if err := upsQualifies(rows, said, id, c.w); err != nil {
		return err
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

// What these judges read can hold a run's output, and so a key. Their messages give places,
// counts and names that this file has, never the text they refuse.

const upsGoes = "GOWORK=off go "

var (
	upsSpan      = regexp.MustCompile("`(" + upsGoes + "[^`]+)`")
	upsCode      = regexp.MustCompile("(?i)\\bexit(?:s| code)?:? `?(\\d+)\\b")
	upsResult    = regexp.MustCompile("(?i)^\\W*exit(?:s| code)?:? `?\\d+\\b")
	upsItem      = regexp.MustCompile(`^(?:[-*] |\|)\W*(Test\w+)`)
	upsMark      = regexp.MustCompile(`(?i:---\s*(?:PASS|FAIL|SKIP)\b)|\bFAIL(?:ED|URE)?\b|\b(?:PASS|SKIP):|(?i:\bskip(?:s|ped)?\b)|^\s*panic: |test timed out after`)
	upsEvent     = regexp.MustCompile(`\b111[67]\b`)
	upsKeyErr    = regexp.MustCompile("release_keychain_test\\.go:\\d+: ([^`]*)")
	upsKept      = regexp.MustCompile(`([\w.-]*[\w-]\.(?:txt|log))\b.*\b([0-9a-f]{64})\b`)
	upsExitCell  = regexp.MustCompile("^(?:\\*\\*\\d+\\*\\*|`\\d+`|\\d+)(?: \\(.*\\))?$") // under the heading "Exit code"
	upsKeptCell  = regexp.MustCompile("^(?:`?[\\w.-]+\\.(?:txt|log)`?(?:,? (?:SHA-256:? )?`?[0-9a-f]{64}`?)?|`?[0-9a-f]{64}`?)$")
	upsOwner     = regexp.MustCompile(`(?i)\bowner(?: is)?:? Stage \d+\.\d+\b`)
	upsFailsSaid = regexp.MustCompile(`(?:^|[^\\/\w])(Test\w+)\W+(?:\w+\s+)?(?i:fail(?:s|ed))\b`) // a name, and no path
	upsAloneCmd  = regexp.MustCompile(`^GOWORK=off go -C src/harness test((?: -count=1| -v| -timeout[ =]\w+| -run '[^']+')*) \./([\w/]+)$`)
)

const (
	upsRoot    = "github.com/smartpcr/agent-plugin/" // each module's path is this and its folder
	upsKeyLine = "provider key in this run's output: "
	upsVirus   = "contains a virus or potentially unwanted software"
)

// upsLine is what a line of a block is. Every judge of the runs reads a line through upsLineOf,
// so that no two of them take the same line for different things.
type upsLine struct {
	text                string
	kind                string // a kind of upsForms, "exit", "heading", "unclear" (it speaks of a result and is no whole one) or "text"
	how, test, sub, pkg string // of a "result" (PASS, FAIL or SKIP), a "package" (ok or FAIL) or a "verdict"
	whole               bool   // nothing on it can be output of the keychain test
	fenced              bool
}

// upsForms has the lines that go test prints itself, and the evidence that P-252 (3), (8) and
// (9) ask for, each whole.
var upsForms = func() (forms []struct {
	kind string
	re   *regexp.Regexp
}) {
	for _, f := range [][2]string{
		{"blank", ``}, {"fence", "```(?:text|console|powershell|pwsh|bash|sh|go)?"},
		{"result", "--- (?P<how>PASS|FAIL|SKIP): (?P<test>Test\\w+)(?P<sub>/[^\\s`]+)?(?: \\([\\d.]+s\\))?"},
		{"package", `(?P<how>ok|FAIL)\s+(?P<pkg>[\w./-]+)\s+(?:\(cached\)|[\d.]+s)`},
		{"verdict", `(?P<how>PASS|FAIL)`}, {"status", `exit status [1-9]\d*`},
		{"go", "=== (?:RUN|PAUSE|CONT|NAME)\\s+(?P<test>Test\\w+)(?P<sub>/[^\\s`]+)?"}, {"go", `\?\s+[\w./-]+\s+\[no test files\]`},
		{"error", "release_keychain_test\\.go:\\d+: [^`]*"}, {"key", upsKeyLine + "[^`]*"},
		{"file", "output(?: file)?:? `?[\\w.-]+\\.(?:txt|log)`?,? SHA-256:? `?[0-9a-f]{64}"},
		{"event", "(?:Defender )?event 111[67](?: at [\\d:.TZ -]+)?(?: for|:)? `[^`\\s]+\\.exe(?:`, `[\\w :/.\\\\~-]*" + upsVirus + ")?"},
		{"virus", `[\w :/.\\~-]+\.exe: [\w ]*` + upsVirus},
	} {
		forms = append(forms, struct {
			kind string
			re   *regexp.Regexp
		}{f[0], regexp.MustCompile("^\\s*(?:[-*] )?`?(?:" + f[1] + ")`?\\.?\\s*$")})
	}
	return forms
}()

func upsLineOf(text string) upsLine {
	l := upsLine{text: text, kind: "text"}
	for _, f := range upsForms {
		if m := f.re.FindStringSubmatch(text); m != nil {
			for i, name := range f.re.SubexpNames() {
				if to := map[string]*string{"how": &l.how, "test": &l.test, "sub": &l.sub, "pkg": &l.pkg}[name]; to != nil {
					*to = m[i]
				}
			}
			// The keychain test has no subtest, and a name can hold anything but a space.
			l.kind, l.whole = f.kind, l.sub == "" || l.test != upsKeyTest && !strings.ContainsAny(l.sub, "{}<>\"\\")
			return l
		}
	}
	switch {
	case upsMark.MatchString(text):
		l.kind = "unclear"
		if regexp.MustCompile(`(?i:---\s*FAIL)|\bFAIL(?:ED|URE)?\b|panic: |timed out`).MatchString(text) {
			l.how = "FAIL"
		}
	case upsResult.MatchString(text):
		l.kind, l.whole = "exit", upsPlain(text)
	case strings.Contains(text, upsKeyLine):
		l.kind = "key"
	case upsKeyErr.MatchString(text):
		l.kind = "error"
	case upsEvent.MatchString(text):
		l.kind = "event"
	case strings.HasPrefix(text, "#"):
		l.kind, l.whole = "heading", upsPlain(text)
	}
	return l
}

// red: the line shows a failure, of a test, a package or the whole command.
func (l upsLine) red() bool { return l.how == "FAIL" || l.kind == "status" }

// evidence: the line is evidence of a run, so it counts only in one.
func (l upsLine) evidence() bool {
	return !slices.Contains([]string{"text", "blank", "fence", "heading", "file"}, l.kind)
}

// of: it is go test's line of the package in that folder of the repository.
func (l upsLine) of(folder string) bool {
	return l.kind == "package" && l.pkg == upsRoot+folder
}

// upsNames: the go test command names that package, in the module that its -C gives. An argument
// names the same package with a slash at its end or without; only one that ends in /... names
// the packages below it too.
func upsNames(cmd, pkg string) bool {
	module := regexp.MustCompile(`^GOWORK=off go -C (\S+) test `).FindStringSubmatch(cmd)
	if module == nil {
		return false
	}
	return slices.ContainsFunc(strings.Fields(cmd), func(arg string) bool {
		if !strings.HasPrefix(arg, "./") {
			return false
		}
		folder, below := strings.CutSuffix(arg, "/...")
		named := path.Join(upsRoot, module[1], folder)
		return pkg == named || below && strings.HasPrefix(pkg, named+"/")
	})
}

var upsPlainWord = regexp.MustCompile(`(?i)^(\d+[\dhmstz]*|[0-9a-f]{7,40}|a|after|alone|and|at|attempts?|blocked|by|check|child|code|d|defender|each|environment|` +
	`commands?|events?|exit(s|ed)?|fail(s|ed)?|first|for|in|is|its|made|not?|of|on|owner|package|pass(ed|es)?|results?|runs?|s|second|settled|stage|stays|tests?|the|third|time|took|unmade|was|whole|windows|with|wsl2?|` + upsDistro + `)$`)

// upsPlain: the line has only words that say which run it was, how it ended and whose the test
// is, so it can hold no output.
func upsPlain(l string) bool {
	return !strings.ContainsAny(l, "{}<>=\"\\") && !slices.ContainsFunc(regexp.MustCompile(`[\pL\d_]+`).FindAllString(l, -1), func(w string) bool {
		return upsPackage[w] == "" && !upsPlainWord.MatchString(w)
	})
}

// upsWhere: the line says which run it was and how the command ended, and nothing of a test.
func upsWhere(l string) bool {
	return upsPlain(l) && !regexp.MustCompile(`(?i)test|pass|fail|block`).MatchString(l)
}

const (
	upsDistro  = `(?:Linux|Ubuntu|Debian|Fedora|Alpine)`  // in WSL or not
	upsNoLane  = `(?:macOS|Darwin|Unix|Docker|container)` // hosts that no run of D may be on
	upsAnyHost = `(?:WSL2?|` + upsDistro + `|` + upsNoLane + `|Windows)`
)

// upsWithWSL is a distribution named as a detail of WSL, before or after it.
var upsWithWSL = regexp.MustCompile("(?i)\\bWSL2?[\\s(:,`]+" + upsDistro + "\\b|\\b" + upsDistro + "[\\d.-]*[\\s(:,`]+(?:(?:in|on|under)\\s+)?WSL2?\\b")

// upsHostOf is the host that the text names: "WSL", "Windows", "Linux" (which may be WSL or not),
// "both" (Windows and another), "not" (none that a run of D may be on, or it denies one) or "".
func upsHostOf(text string) string {
	has := func(what, text string) bool { return regexp.MustCompile(`(?i)\b` + what + `\b`).MatchString(text) }
	wsl, windows, linux := has(`WSL2?`, text), has(`Windows`, text), has(upsDistro, upsWithWSL.ReplaceAllString(text, "WSL"))
	switch {
	case has(upsNoLane, text), (wsl || windows || linux) && has(`(?:not?|without|outside)`, text), wsl && linux:
		return "not"
	case windows && (wsl || linux):
		return "both"
	case wsl:
		return "WSL"
	case windows:
		return "Windows"
	case linux:
		return "Linux"
	}
	return ""
}

// upsSameHost joins what two texts say of the host of one run. Linux is no other host than WSL,
// but does not say that it is WSL.
func upsSameHost(a, b string) (string, bool) {
	switch {
	case a == "" || a == "Linux" && b == "WSL":
		return b, true
	case b == "" || a == b || a == "WSL" && b == "Linux":
		return a, true
	}
	return "", false
}

var (
	upsOnCommit = regexp.MustCompile(`(?i)\b(?:on|at|commit|head)\W+([0-9a-f]{7,40})\b`)
	upsOnHost   = regexp.MustCompile(`(?i)\b(?:on|in|under|inside|host)\W+(?:(?:the|an?)\s+)?` + upsAnyHost + `\b`)
)

// upsCommits are the short or full hashes that the text names. One without
// a digit or without a letter is one only after a word that introduces it.
func upsCommits(text string) (all []string) {
	for _, m := range upsOnCommit.FindAllStringSubmatch(text, -1) {
		all = append(all, strings.ToLower(m[1]))
	}
	for _, w := range regexp.MustCompile(`(?i)\b[0-9a-f]{7,40}\b`).FindAllString(text, -1) {
		if strings.ContainsAny(w, "0123456789") && strings.ContainsAny(w, "abcdefABCDEF") {
			all = append(all, strings.ToLower(w))
		}
	}
	return all
}

// upsName is a test's name when this file has it.
func upsName(test string) string {
	if upsPackage[test] != "" || slices.Contains(upsRequired, test) {
		return test
	}
	return "a test that no rule names"
}

// upsAttempt is one quoted run of a command: the line that quotes it, and what stands below up
// to the next command or the item of a test. Evidence is of the attempt it stands in, and has to
// stand above the first heading; the text after one is still held to be the attempt's.
type upsAttempt struct {
	cmd, head string   // head: the line without the command, and without kept
	kept      string   // the cells of its table row that name the file with its output and the SHA-256
	under     []string // the headings that the command stands under, the outermost first
	lines     []upsLine
	after     []upsLine // from the first heading on
	said      string    // the head and the lines of the exit code: where it ran, and how it ended
	exit      int

	where, pkg            string            // what upsRead finds: "whole", "package", "keychain" (that test by itself) or "WSL", and the package
	failed, pass, skipped []string          // tests
	folder                map[string]string // the temporary directory that Defender's event names, by test
	file, sum             string            // the output of a run in which the keychain test failed
}

func upsFence(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "```") }

// upsRowCells are the cells of a table row, where a pipe in a cell is written as \|.
func upsRowCells(row string) []string {
	cells := upsCells(strings.ReplaceAll(row, `\|`, "\x00"))
	for i := range cells {
		cells[i] = strings.ReplaceAll(cells[i], "\x00", "|")
	}
	return cells
}

// upsTableRow reads the last of the table lines, which has the command in the code span, by the
// table's headings. A number below "Exit code" gets that heading's words, so that it reads as an
// exit code beside a command does. A table without that heading has no such cells.
func upsTableRow(table []string, span string) (head, kept string, ok bool) {
	if len(table) < 3 || strings.Trim(table[1], "|-: ") != "" {
		return "", "", false
	}
	heads, cells := upsRowCells(table[0]), upsRowCells(table[len(table)-1])
	isExit := func(i int) bool { return i < len(heads) && strings.EqualFold(heads[i], "exit code") }
	var said, files []string
	for i, c := range cells {
		ok = ok || isExit(i)
		switch {
		case isExit(i) && upsExitCell.MatchString(c):
			said = append(said, "exit code "+strings.ReplaceAll(c, "**", ""))
		case upsKeptCell.MatchString(c):
			files = append(files, c)
		default:
			said = append(said, strings.Replace(c, span, "", 1))
		}
	}
	return strings.Join(said, " | "), strings.Join(files, ", "), ok
}

// upsQuotedRuns cuts a block into its attempts, and the lines outside them. A command stands whole
// in one code span or on a line of its own. Its one exit code stands on that line, in a table row
// below the heading "Exit code", or on a line below that starts with it. No failure may stand below
// a command that exits 0, under a heading or not. With -count=1 go test prints no cached result,
// and it prints a line only for a package that the command names, so neither is evidence that the
// command ran.
func upsQuotedRuns(block string) (tries []upsAttempt, rest []upsLine, err error) {
	fenced, open, headed := false, false, false
	var under, table []string // table: the lines of the table so far
	level := func(h string) int { return len(h) - len(strings.TrimLeft(h, "#")) }
	for _, text := range upsLines(block) {
		l := upsLineOf(text)
		cmd := strings.ReplaceAll(text, `\|`, "|") // as a table row has to write it
		if table = append(table, text); fenced || !strings.HasPrefix(strings.TrimSpace(text), "|") {
			table = nil
		}
		if upsFence(text) {
			fenced = !fenced
		} else if strings.Contains(cmd, upsGoes) {
			a := upsAttempt{cmd: strings.TrimPrefix(strings.TrimSpace(cmd), "$ "), under: slices.Clone(under)}
			if m := upsSpan.FindStringSubmatch(cmd); m != nil {
				a.cmd, a.head = m[1], strings.Replace(cmd, m[0], "", 1)
				if head, kept, ok := upsTableRow(table, m[0]); ok {
					a.head, a.kept = head, kept
				}
			}
			if !strings.HasPrefix(a.cmd, upsGoes) || strings.Contains(a.head, upsGoes) {
				return nil, nil, fmt.Errorf("a line after attempt %d has a command, and not one whole command", len(tries))
			}
			tries, open, headed = append(tries, a), true, false
			continue
		} else if l.fenced = fenced; !fenced && upsItem.MatchString(text) {
			open = false
		} else if !fenced && strings.HasPrefix(text, "#") {
			for headed = true; len(under) > 0 && level(under[len(under)-1]) >= level(text); {
				under = under[:len(under)-1]
			}
			under = append(under, text)
		}
		if open && headed {
			tries[len(tries)-1].after = append(tries[len(tries)-1].after, l)
		} else if open {
			tries[len(tries)-1].lines = append(tries[len(tries)-1].lines, l)
		} else {
			rest = append(rest, l)
		}
	}
	for i := range tries {
		a := &tries[i]
		a.said = a.head
		for _, l := range a.lines {
			if upsResult.MatchString(l.text) {
				a.said += "\n" + l.text
			}
		}
		given := map[string]bool{}
		for _, m := range upsCode.FindAllStringSubmatch(a.said, -1) {
			given[m[1]] = true
			a.exit, err = strconv.Atoi(m[1])
		}
		red := slices.ContainsFunc(slices.Concat(a.lines, a.after), upsLine.red)
		if err != nil || len(given) != 1 || red && a.exit == 0 {
			return nil, nil, fmt.Errorf("attempt %d has %d different exit codes, a failure below it: %v", i+1, len(given), red)
		}
		if !strings.Contains(a.cmd, " -count=1 ") {
			continue
		}
		for n, l := range slices.Concat([]upsLine{{text: a.said}}, a.lines, a.after) {
			if regexp.MustCompile(`(?i)\(cached\)`).MatchString(l.text) {
				return nil, nil, fmt.Errorf("attempt %d has a cached result %d lines below the command, which does not use the cache", i+1, n)
			}
			if l.kind == "package" && !upsNames(a.cmd, l.pkg) {
				return nil, nil, fmt.Errorf("the package %d lines below the command of attempt %d is none that it tests", n, i+1)
			}
		}
	}
	return tries, rest, nil
}

// ranOn finds the host of the attempt, and whether it names d. The command's own line, those of
// its exit code, the headings above it and the text below it may not contradict each other.
func (a *upsAttempt) ranOn(d string) (host string, onD bool, err error) {
	if host = upsHostOf(a.said); host == "both" || host == "not" {
		return "", false, errors.New("it does not say on which one host it ran")
	}
	either := false
	for _, h := range slices.Backward(a.under) { // up to the nearest heading that settles the host
		at := upsHostOf(h)
		if at == "both" {
			either = true
			continue
		}
		same, ok := upsSameHost(host, at)
		if at == "not" || !ok {
			return "", false, errors.New("a heading above it names another host")
		}
		if host = same; at == "Windows" || at == "WSL" {
			break
		}
	}
	switch {
	case host == "Linux":
		return "", false, errors.New("it ran on Linux, and nothing says that this is WSL")
	case host == "" && either:
		return "", false, errors.New("it does not say on which host of the heading above it ran")
	case host == "":
		host = "Windows" // P-252 (3)
	}
	commits := upsCommits(a.said + "\n" + strings.Join(a.under, "\n"))
	onD = len(commits) > 0
	for _, l := range slices.Concat(a.lines, a.after) {
		if l.kind == "heading" && upsHostOf(l.text) != "" {
			break // what follows is of the runs below that heading
		}
		if l.kind != "text" {
			continue
		}
		for _, m := range upsOnHost.FindAllString(strings.ReplaceAll(l.text, "blocked on Windows", ""), -1) {
			if _, ok := upsSameHost(host, upsHostOf(m)); !ok {
				return "", false, errors.New("a line below it names another host")
			}
		}
		for _, m := range upsOnCommit.FindAllStringSubmatch(l.text, -1) {
			commits = append(commits, strings.ToLower(m[1]))
		}
	}
	if slices.ContainsFunc(commits, func(c string) bool { return !strings.HasPrefix(d, c) }) {
		return "", false, errors.New("it ran on another commit")
	}
	return host, onD, nil
}

// upsRead finds which run on d the attempt is, and refuses evidence that belongs to another.
func (a *upsAttempt) upsRead(d string, selfChecks bool) error {
	alone := upsAloneCmd.FindStringSubmatch(a.cmd)
	host, onD, err := a.ranOn(d)
	if err != nil {
		return err
	}
	switch {
	case a.cmd == upsTestsA || a.cmd == upsTestsB:
		a.where = "whole"
	case alone == nil || !strings.Contains(alone[1], " -count=1") || strings.Count(alone[1], " -run ") > 1:
		return errors.New("it is no command of these runs")
	default:
		a.where, a.pkg = "package", path.Clean(alone[2])
		if strings.Contains(alone[1], " -run '^"+upsKeyTest+"$'") && a.pkg == upsPackage[upsKeyTest] {
			a.where = "keychain"
		} else if strings.Contains(alone[1], " -run ") && host != "WSL" {
			return errors.New("it runs a part of a package, and not the keychain test by itself")
		}
	}
	if host == "WSL" {
		a.where = "WSL"
	}
	if a.where != "whole" && !onD {
		return errors.New("it does not say that it ran on D")
	}
	if !upsWhere(a.head) {
		return errors.New("the line of its command says more than where it ran and how it ended")
	}
	var parts []upsLine
	for n, l := range a.lines {
		if l.kind == "unclear" || l.kind == "exit" && !upsWhere(l.text) {
			return fmt.Errorf("the line %d below the command has a result that is not alone on its line", n+1)
		}
		if l.kind != "result" {
			continue
		}
		if l.sub != "" {
			parts = append(parts, l)
			continue
		}
		if slices.Contains(slices.Concat(a.failed, a.pass, a.skipped), l.test) {
			return fmt.Errorf("it has two results of %s", upsName(l.test))
		}
		if a.pkg != "" && upsPackage[l.test] != "" && !a.ran(l.test) {
			return fmt.Errorf("%s does not run in it", upsName(l.test))
		}
		switch l.how {
		case "PASS":
			if (a.pkg != "" || host == "WSL") && !strings.Contains(a.cmd, " -v ") {
				return fmt.Errorf("it shows a pass of %s, which its command prints only with -v", upsName(l.test))
			}
			a.pass = append(a.pass, l.test)
		case "SKIP":
			if a.skipped = append(a.skipped, l.test); slices.Contains(upsRequired, l.test) {
				return fmt.Errorf("it skips %s", upsName(l.test))
			}
		default:
			if a.failed = append(a.failed, l.test); upsPackage[l.test] == "" {
				return fmt.Errorf("no rule sets the failure of %s aside", upsName(l.test))
			}
		}
	}
	for _, l := range parts {
		if l.how == "FAIL" && !slices.Contains(a.failed, l.test) || l.how == "SKIP" && upsName(l.test) == l.test {
			return fmt.Errorf("a subtest of %s failed without it, or was skipped", upsName(l.test))
		}
	}
	for n, l := range a.lines {
		if l.kind == "package" {
			fails := slices.ContainsFunc(a.failed, func(test string) bool { return l.of("src/harness/" + upsPackage[test]) })
			if fails != l.red() {
				return fmt.Errorf("the package line %d below the command does not fit its failed tests", n+1)
			}
		} else if m := upsFailsSaid.FindStringSubmatch(l.text); m != nil && !slices.Contains(a.failed, m[1]) {
			return fmt.Errorf("the line %d below the command says that %s failed, and no result does", n+1, upsName(m[1]))
		}
	}
	if a.exit > 1 || (a.exit == 1) != (len(a.failed) > 0) || a.exit == 1 && (a.where == "WSL" || a.cmd == upsTestsB) {
		return fmt.Errorf("it exits %d, with %d failed tests", a.exit, len(a.failed))
	}
	if err := a.events(); err != nil {
		return err
	}
	return a.keychain(selfChecks)
}

// ran: the command runs that test.
func (a *upsAttempt) ran(test string) bool {
	if a.pkg == "" {
		return a.cmd == upsTestsA
	}
	m := regexp.MustCompile(` -run '([^']+)'`).FindStringSubmatch(a.cmd)
	if m != nil {
		re, err := regexp.Compile(m[1])
		return a.pkg == upsPackage[test] && err == nil && re.MatchString(test)
	}
	return a.pkg == upsPackage[test]
}

// events: each test that Defender blocked in the attempt has an event that names a program in
// one temporary directory of its own, and a failure text for that directory.
func (a *upsAttempt) events() error {
	a.folder = map[string]string{}
	for n, l := range a.lines {
		if l.kind != "event" {
			continue
		}
		i := slices.IndexFunc(a.failed, func(test string) bool {
			m := regexp.MustCompile(`[\\/](` + test + `(?:_\w+)?\d+)[\\/].*\.exe`).FindStringSubmatch(l.text)
			if m == nil || test == upsKeyTest || a.folder[test] != "" && a.folder[test] != m[1] {
				return false
			}
			a.folder[test] = m[1]
			return true
		})
		if i < 0 {
			return fmt.Errorf("the event %d lines below the command is of no test that failed in it", n+1)
		}
	}
	for _, test := range a.failed {
		if test != upsKeyTest && (a.folder[test] == "" || !slices.ContainsFunc(a.lines, func(l upsLine) bool {
			return strings.Contains(l.text, a.folder[test]) && strings.Contains(l.text, upsVirus)
		})) {
			return fmt.Errorf("%s failed in it with no event of Defender and its failure text", test)
		}
	}
	return nil
}

// keychain: when the keychain test failed in the attempt, its one error, its one key line, and
// the file with the whole output stand there.
func (a *upsAttempt) keychain(selfChecks bool) error {
	var errs, keys, kept []string
	for _, l := range slices.Concat([]upsLine{{text: a.kept}}, a.lines) {
		if m := upsKeyErr.FindStringSubmatch(l.text); m != nil {
			errs = append(errs, strings.TrimSpace(m[1]))
		}
		if _, said, ok := strings.Cut(l.text, upsKeyLine); ok {
			keys = append(keys, strings.TrimRight(said, "`. "))
		}
		if m := upsKept.FindStringSubmatch(l.text); m != nil {
			kept = append(kept, l.text)
			a.file, a.sum = m[1], m[2]
		}
	}
	if !slices.Contains(a.failed, upsKeyTest) {
		if len(errs)+len(keys) > 0 {
			return errors.New("it has a failure of the keychain test, which did not fail in it")
		}
		return nil
	}
	if len(errs) != 1 || errs[0] != upsKeySays && !strings.HasPrefix(errs[0], upsKeySays+": ") {
		return fmt.Errorf("the keychain test has %d error lines, want one, which says that %s", len(errs), upsKeySays)
	}
	if len(keys) != 1 || len(kept) != 1 {
		return fmt.Errorf("it has %d key lines and %d output files with a SHA-256, want one of each", len(keys), len(kept))
	}
	if selfChecks {
		if keys[0] != "checked by the test, nothing dropped" {
			return errors.New("the test at D makes the checks itself, and the key line does not say just that")
		}
	} else if m := regexp.MustCompile(`^0 lines; the run's part has (\d+) bytes, limit 4194304$`).FindStringSubmatch(keys[0]); m == nil {
		return errors.New("the test at D makes no check itself, and the key line is not the one of P-252 (9)")
	} else if n, err := strconv.Atoi(m[1]); err != nil || n >= 4<<20 {
		return errors.New("the output reached its limit, so it is not shown to be whole")
	}
	return nil
}

// quoted counts the lines of an attempt that can be output of the keychain test: every line,
// listed or fenced or not, below a heading or not, that is not whole.
func (a *upsAttempt) quoted() (n int) {
	for _, l := range slices.Concat(a.lines, a.after) {
		if !l.whole {
			n++
		}
	}
	return n
}

// upsRunsOnD: the second command exits 0, and the first does or each test that fails in an
// attempt has one item, a list entry or a table row that starts with its name, and is settled.
// selfChecks: D holds Stage 22.9's change.
func upsRunsOnD(block, d string, selfChecks bool) error {
	if m := regexp.MustCompile(`\[(build|setup) failed\]|(?m)^\s*panic: |test timed out after|is incomplete|shows the key|holds the (provider|plaintext) key`).FindString(block); m != "" {
		return fmt.Errorf("the block has %q, which nothing settles", m)
	}
	if strings.Contains(block, upsKeyWord) || regexp.MustCompile(`(?i)\w*(KEY|TOKEN|SECRET|PASSW|CREDENTIAL|AUTH)\w*=[^<\s]\S{7}`).MatchString(block) {
		return errors.New("the block shows the test's key or the value of a credential variable") // never which
	}
	tries, rest, err := upsQuotedRuns(block)
	if err != nil {
		return err
	}
	runs, failed := map[string]int{}, map[string]bool{}
	for i := range tries {
		a := &tries[i]
		if err := a.upsRead(d, selfChecks); err != nil {
			return fmt.Errorf("attempt %d: %w", i+1, err)
		}
		if slices.ContainsFunc(a.after, upsLine.evidence) {
			return fmt.Errorf("attempt %d has evidence below a heading, where it counts for no run", i+1)
		}
		if a.where == "whole" {
			runs[a.cmd]++
		}
		for _, test := range a.failed {
			failed[test] = true
		}
	}
	if n := runs[upsTestsA]; !strings.Contains(block, d) || n < 1 || n > 3 || runs[upsTestsB] != 1 {
		return fmt.Errorf("the block names D: %v; it has %d runs of the first command and %d of the second", strings.Contains(block, d), n, runs[upsTestsB])
	}
	// Once the keychain test has failed, no run may quote more than P-252 (9) lets it.
	for i := range tries {
		limit := 0
		if selfChecks && slices.Contains(tries[i].failed, upsKeyTest) {
			limit = 20
		}
		if n := tries[i].quoted(); failed[upsKeyTest] && n > limit {
			return fmt.Errorf("attempt %d has %d lines that are no evidence and can be the keychain test's output, at most %d may be", i+1, n, limit)
		}
	}
	items, open := map[string]string{}, ""
	for n, l := range rest {
		if l.fenced || l.evidence() {
			return fmt.Errorf("line %d of those outside the attempts has evidence, which counts in none", n+1)
		} else if m := upsItem.FindStringSubmatch(l.text); m != nil {
			if open = m[1]; items[open] != "" || !failed[open] {
				return fmt.Errorf("%s has two items, or did not fail", upsName(open))
			}
		} else if regexp.MustCompile(`^([-*] |\||#)`).MatchString(l.text) {
			open = ""
		}
		if open != "" {
			items[open] += l.text + "\n"
		}
		// Above the first run prose is free; lines there that look like output are not.
		if failed[upsKeyTest] && !l.whole && (len(items) > 0 || regexp.MustCompile("^(\\s|[-*] |[{<\\[]|```)").MatchString(l.text)) && !upsPlain(l.text) {
			return fmt.Errorf("line %d of those outside the attempts can be output of the keychain test", n+1)
		}
	}
	for test := range failed {
		settle := upsDefender
		if test == upsKeyTest {
			settle = upsKeychain
		}
		if items[test] == "" {
			return fmt.Errorf("%s has no item", test)
		}
		if !upsOwner.MatchString(items[test]) {
			return fmt.Errorf("the item of %s names no stage as its owner", test)
		}
		if err := settle(test, items[test], tries); err != nil {
			return fmt.Errorf("%s is not settled: %w", test, err)
		}
	}
	return nil
}

// upsDefender (P-252 (8), P-245 (4)): the whole command runs three times at most, then the
// test's package alone three times at most. A pass has to follow the last blocked run; only
// after six blocked runs may a pass in WSL stand in. A run that skips the test shows nothing.
func upsDefender(test, item string, tries []upsAttempt) error {
	whole, alone, blocked, settled, wsl := 0, 0, 0, true, false
	folders := map[string]bool{}
	for i := range tries {
		a := &tries[i]
		fails, skips := slices.Contains(a.failed, test), slices.Contains(a.skipped, test)
		switch {
		case !a.ran(test):
			continue
		case a.where == "WSL":
			wsl = wsl || whole == 3 && alone == 3 && blocked == 6 && slices.Contains(a.pass, test)
			continue
		case a.where == "whole":
			whole++
			settled = settled || !fails && !skips
		case settled && !fails: // a run for another test
			continue
		case whole < 3:
			return fmt.Errorf("attempt %d: the package runs alone only after three whole runs", i+1)
		default:
			alone++
			settled = a.exit == 0 && !skips && slices.ContainsFunc(a.lines, func(l upsLine) bool { return l.of("src/harness/"+a.pkg) && l.how == "ok" })
		}
		if fails {
			if folders[a.folder[test]] {
				return fmt.Errorf("attempt %d has the event of an earlier one", i+1)
			}
			folders[a.folder[test]] = true
			blocked++
			settled = false
		}
	}
	if strings.Contains(item, "blocked on Windows") {
		if whole != 3 || alone != 3 || blocked != 6 || !wsl || regexp.MustCompile(`(?i)passed on Windows`).MatchString(item) {
			return fmt.Errorf("blocked on Windows after %d whole runs and %d alone, %d of them blocked, passed in WSL after them: %v; want 3, 3, 6 and true", whole, alone, blocked, wsl)
		}
		return nil
	}
	if !settled || alone > 3 {
		return fmt.Errorf("no pass on Windows follows its last blocked run, in %d whole runs and %d alone", whole, alone)
	}
	return nil
}

// upsKeychain (P-252 (9), Until then): each failed run has an output file of its own, and the
// test has passed on D in at most ten runs by itself. A run of its package is neither.
func upsKeychain(test, item string, tries []upsAttempt) error {
	alone, passed, seen := 0, false, map[string]bool{}
	for i := range tries {
		a := &tries[i]
		if slices.Contains(a.failed, test) {
			if seen[a.file] || seen[a.sum] {
				return fmt.Errorf("attempt %d has the output file of an earlier one, by name: %v, by SHA-256: %v", i+1, seen[a.file], seen[a.sum])
			}
			seen[a.file], seen[a.sum] = true, true
		}
		if a.where == "keychain" {
			alone++
			passed = passed || slices.Contains(a.pass, test)
		}
	}
	if !passed || alone > 10 {
		return fmt.Errorf("it passed on D by itself: %v, in %d such runs", passed, alone)
	}
	if !strings.HasSuffix(upsOwner.FindString(item), " 22.9") || !regexp.MustCompile(`(?i)\benvironment\b[^\n]*\b(unmade|not made)\b`).MatchString(item) {
		return errors.New("its owner, Stage 22.9, is not named, or that the failed run's check of the child's environment stays unmade")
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

// upsGateAlone are the only two tests that may have failed in upsGateB, each with the cells of
// its row for the runs alone on the merged code (P-264, Facts).
var upsGateAlone = map[string][]string{
	"TestAckProbeJoinsTheSender": {"4.41 s, 4.91 s, 3.11 s", "`ok`, 12.709 s", "0",
		"`TestAckProbeJoinsTheSender.txt`, `26c33fa8395c3c08134ba18aa50b40bcc9e2751258f12d02cfdc08c6b9a45f72`"},
	"TestLaneQueueLapsesUnclaimedWindows": {"14.65 s, 14.07 s, 15.29 s", "`ok`, 44.239 s", "0",
		"`TestLaneQueueLapsesUnclaimedWindows.txt`, `ba7da10313ede2baa988d73d5f9d38f011ccac18fdd832008d082c75847d5239`"},
}

const upsGateLog = "`4-s-test-gate.txt`, `37219dfd6e71ffd9596a2da9bab158825f36feef251831e1e2f1346999a29a06`" // of upsGateB

var (
	upsGateSettled = regexp.MustCompile("The second command exited 1\\. Its two failed tests are outside #906's diff and pass 3 of 3 alone on (?:<s>|`?" + upsSquash + "`?); settled by P-264\\.")
	upsGateClaimed = regexp.MustCompile(`(?i)\b(?:second command|test gate)\W+(?:(?:has|is|was)\s+)?(?:pass(?:ed|es)|green|exit(?:s|ed)? 0)\b`)
)

// upsGateRow has the cells after the first of the one table row whose first cell is that code.
func upsGateRow(block, code string) ([]string, error) {
	var rows [][]string
	for _, l := range upsLines(block) {
		if !strings.HasPrefix(l, "|") {
			continue
		}
		if cells := upsRowCells(l); cells[0] == "`"+code+"`" {
			rows = append(rows, cells[1:])
		}
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("%s has %d table rows, want 1", code, len(rows))
	}
	return rows[0], nil
}

// upsGateCheck: Stage 22.10's agent ran Forge's two gate commands on the merged code. The first
// exits 0. The second exits 1, and P-264 settles its two failed tests; it never counts as passed.
func upsGateCheck(text string) error {
	block, err := upsTitled(text, "Gate check after the merge (P-252)")
	if err != nil {
		return err
	}
	for cmd, exit := range map[string]string{upsGateA: "0", upsGateB: "1"} {
		row, err := upsGateRow(block, cmd)
		if err != nil {
			return err
		}
		if len(row) != 2 || !regexp.MustCompile(`^(?:\*\*`+exit+`\*\*|`+exit+`)(?: \(.*\))?$`).MatchString(row[0]) {
			return fmt.Errorf("the row of %s does not give the exit code %s and then the log", cmd, exit)
		}
		if cmd == upsGateB && row[1] != upsGateLog {
			return errors.New("the second command's row has not the log of P-264 with its SHA-256")
		}
	}
	for test, want := range upsGateAlone {
		if row, err := upsGateRow(block, test); err != nil {
			return err
		} else if !slices.Equal(row, want) {
			return fmt.Errorf("the row of %s is not its result alone in P-264", test)
		}
	}
	failed, packages := map[string]int{}, 0
	for n, text := range upsLines(block) {
		l := upsLineOf(text)
		switch {
		case l.kind == "result" && l.how == "FAIL" && upsGateAlone[l.test] != nil:
			if l.sub == "" {
				failed[l.test]++
			}
		case l.how == "FAIL" && l.of("tools/harness-gate"):
			packages++
		case l.kind == "verdict" && l.how == "FAIL", l.kind == "status": // of the whole command
		case l.red():
			return fmt.Errorf("line %d of the block shows a failure that P-264 does not settle", n+1)
		case l.kind == "package" && (l.of("tools/harness-gate") || !upsNames(upsGateB, l.pkg) || strings.Contains(text, "(cached)")):
			return fmt.Errorf("the ok line %d of the block is none that the second command printed", n+1)
		case upsGateClaimed.MatchString(text):
			return fmt.Errorf("line %d of the block says that the second command passed", n+1)
		}
	}
	for test := range upsGateAlone {
		if failed[test] != 1 {
			return fmt.Errorf("%s has %d failing lines of its own, want 1", test, failed[test])
		}
	}
	if packages != 1 {
		return fmt.Errorf("the block has %d FAIL lines of tools/harness-gate, want 1", packages)
	}
	if !upsGateSettled.MatchString(block) {
		return errors.New("the block does not say that P-264 settles the second command's two failed tests")
	}
	for _, re := range []string{upsC, upsSquash, `Stage 22\.10's agent`, `(?i)not Forge's gate`} {
		if !regexp.MustCompile(re).MatchString(block) {
			return fmt.Errorf("the block has no %s", re)
		}
	}
	if !strings.Contains(text, "second gate log: not kept") {
		return errors.New("the second gate log is not named as not kept")
	}
	return nil
}

// upsCommand: a command run here on D exits 0, with an ok line for each package.
func upsCommand(r mcrRun, pkgs ...string) error {
	for _, p := range pkgs {
		if !regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(upsRoot+"src/harness/"+p) + `\s+[\d.]+s`).MatchString(r.out) {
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

// upsCompared are the paths of the block's one "Compared paths" list: that bullet and what is
// indented under it. A path elsewhere in the block is a remark, not a compared file.
func upsCompared(block string) ([]string, error) {
	var paths []string
	lists, in := 0, false
	for _, l := range upsLines(block) {
		if regexp.MustCompile(`^[-*] (?:\*\*)?Compared paths\b`).MatchString(l) {
			lists, in = lists+1, true
		} else if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t") {
			in = false
		}
		if in && !strings.Contains(l, "git diff") {
			paths = append(paths, regexp.MustCompile(`(?:src|tools|\.github)/[\w./-]*\w\.\w+`).FindAllString(l, -1)...)
		}
	}
	if lists != 1 {
		return nil, fmt.Errorf(`the block has %d "Compared paths" lists, want 1`, lists)
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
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
	var outcome []string
	superseded := 0
	for _, l := range upsLines(block) {
		if strings.HasPrefix(strings.TrimPrefix(l, "- "), "superseded: ") {
			superseded++
			continue
		}
		if regexp.MustCompile(`(?i)\boutcome\b`).MatchString(l) {
			outcome = append(outcome, l)
		}
	}
	if len(outcome) != 1 || !regexp.MustCompile(`(?i)\boutcome\b\W*approved\b`).MatchString(outcome[0]) {
		return fmt.Errorf("the outcome is %q, want approved", outcome)
	}
	listed, err := upsCompared(block)
	if err != nil {
		return err
	}
	if want := slices.Sorted(slices.Values(paths)); !slices.Equal(listed, want) {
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
	for _, says := range []string{`\b((I am|by|is) an independent reviewer agent|an independent reviewer agent made this review)\b`, `\b(wrote|written) none of (the|these|those) (\w+ )?files\b`} {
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
	name, artifact := s.artifact(c.run, c.d)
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
