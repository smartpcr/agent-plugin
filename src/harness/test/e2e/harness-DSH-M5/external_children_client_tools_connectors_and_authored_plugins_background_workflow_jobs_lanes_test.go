//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// The repo-files scenario of the Stage 5.8 suite, "Integrated notes pass the
// inventory on both lanes", on its path P-185. Stage 5.8 merged as cf710b3c
// (#709) without main's persisted.notes lines and without a two-lane proof.
// Stage 5.11 "Background Workflow Jobs Lane Proof" was to give that proof
// (P-59), but its lanes ended (P-185) and its merged PR refers to Stage 17.1
// "Cloud Provider Lane Proof on Main". So the scenario reads Stage 17.1's merged
// PR, its final evidence commit E 3, persisted.notes at E and the qualifying
// record of each lane. E and the records are read at the PR's head: Forge
// squash-merges, so main's history never holds E. Both PR descriptions are read
// as P-87 (3) says, with their evidence comments in place of the pointer lines.

const (
	bwfjRepo          = "smartpcr/agent-plugin"
	bwfjModule        = "github.com/smartpcr/agent-plugin/"
	bwfjEndedBranch   = "ws/harness-DSH-M5/phase-external-children-client-tools-connectors-and-authored-plugins-stage-background-workflow-jobs-lane-proof"
	bwfjProofBranch   = "ws/harness-DSH-M5/phase-cloud-provider-lane-proof-recovery-stage-cloud-provider-lane-proof-on-main"
	bwfjReferral      = "The two-lane proof of Stage 5.8's integrated code is Stage 17.1's qualifying records on its E (P-185 (2))."
	bwfjEvidenceFile  = "docs/stories/harness-DSH-M5/evidence/DH-S-51.md"
	bwfjEvidenceLine  = "(Stage 17.1 E 3)."
	bwfjNotesPath     = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	bwfjRuns          = "docs/stories/harness-DSH-M1/evidence/runs"
	bwfjLaneBlock     = "Cloud provider lane proof (P-163)"
	bwfjProofBlock    = "Integrated proof of Stage 5.8 (P-185)"
	bwfjFailuresBlock = "Other failures seen (P-194)"
	bwfjAllevents     = "src/harness/internal/session/store/allevents"
	bwfjPendingBudget = "TestBudgetDirSourceFirstMatches"
)

// bwfjMainNotes are main's five lines P-56 keeps after schedule/seen 0->1, by
// their type, version and hash prefix; bwfjRunStart is Stage 5.8's own line.
var bwfjMainNotes = []string{
	"subagent/started 1->1 sha256:4c62226a",
	"subagent/started 1->1 sha256:362eb8eb",
	"approval/asked 2->2 sha256:c4742aca",
	"grant/created 1->1 sha256:567af466",
	"browser/state 0->1 sha256:9304a1a9",
}

const bwfjRunStart = "workflow/run-start 1->1 sha256:32cb1c65"

// bwfjLanes are the two P-1 lanes.
var bwfjLanes = []string{"win", "wsl"}

type bwfjProof struct {
	pr, head, body string            // Stage 17.1's merged PR
	evidence       string            // its final evidence commit, E
	notes          []string          // persisted.notes at evidence
	records        map[string]string // record name -> its bytes
	qualifying     map[string]string // lane -> name of its qualifying record
}

// bwfjExec runs name in dir within two minutes and returns its combined output.
func bwfjExec(dir, name string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var b bytes.Buffer
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &b, &b
	err := cmd.Run()
	out := strings.ReplaceAll(b.String(), "\r\n", "\n")
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out, ee.ExitCode(), nil
	}
	return out, 0, err
}

// bwfjGit runs git in this checkout (the test's working directory).
func bwfjGit(args ...string) (string, error) {
	out, code, err := bwfjExec("", "git", args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(out))
	}
	return out, err
}

// bwfjBlob is a file at rev byte for byte, so its seal or hash can be checked.
func bwfjBlob(rev, file string) (string, error) {
	b, err := exec.Command("git", "cat-file", "blob", rev+":"+file).Output()
	if err != nil {
		return "", fmt.Errorf("git cat-file blob %s:%s: %w", rev, file, err)
	}
	return string(b), nil
}

type bwfjPR struct {
	Number      int
	HeadRefOid  string
	Body        string
	MergeCommit struct{ Oid string }
}

// bwfjMerged finds the one merged PR of a stage by its branch, rebuilds its
// description and checks that its squash is on origin/main.
func bwfjMerged(title, branch string) (bwfjPR, error) {
	if out, code, err := bwfjExec("", "gh", "auth", "status"); err != nil || code != 0 {
		return bwfjPR{}, fmt.Errorf("fail (preflight: gh): gh is not signed in: %v %s", err, out)
	}
	out, code, err := bwfjExec("", "gh", "pr", "list", "--repo", bwfjRepo, "--state", "merged", "--head", branch,
		"--json", "number,headRefOid,body,mergeCommit")
	if err != nil || code != 0 {
		return bwfjPR{}, fmt.Errorf("gh pr list --head %s: %v %s", branch, err, out)
	}
	var prs []bwfjPR
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return bwfjPR{}, err
	}
	if len(prs) != 1 {
		return bwfjPR{}, fmt.Errorf("%q has %d merged PRs from %s, want 1", title, len(prs), branch)
	}
	pr := prs[0]
	if pr.Body, err = bwfjDescription(pr.Number, pr.Body, bwfjComment); err != nil {
		return bwfjPR{}, err
	}
	if _, err := bwfjGit("fetch", "-q", "origin", "main"); err != nil {
		return bwfjPR{}, err
	}
	if _, err := bwfjGit("merge-base", "--is-ancestor", pr.MergeCommit.Oid, "origin/main"); err != nil {
		return bwfjPR{}, fmt.Errorf("PR #%d's squash %s is not on origin/main: %w", pr.Number, pr.MergeCommit.Oid, err)
	}
	return pr, nil
}

// bwfjPointer is the line a PR body holds in place of a block that was moved to
// an evidence comment.
var bwfjPointer = regexp.MustCompile(`^Evidence comment (\d+): (.+)$`)

type bwfjEvidence struct {
	IssueURL string `json:"issue_url"`
	Body     string `json:"body"`
}

func bwfjComment(id string) (bwfjEvidence, error) {
	var c bwfjEvidence
	out, code, err := bwfjExec("", "gh", "api", "repos/"+bwfjRepo+"/issues/comments/"+id)
	if err != nil || code != 0 {
		return c, fmt.Errorf("gh api issues/comments/%s: %v %s", id, err, out)
	}
	return c, json.Unmarshal([]byte(out), &c)
}

// bwfjDescription is PR pr's description as P-87 (3) reads it: body with each
// pointer line replaced by its evidence comment, which must be a comment of that
// PR and begin with the pointer's heading.
func bwfjDescription(pr int, body string, comment func(id string) (bwfjEvidence, error)) (string, error) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range lines {
		m := bwfjPointer.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		c, err := comment(m[1])
		if err != nil {
			return "", fmt.Errorf("PR #%d's evidence comment %s: %w", pr, m[1], err)
		}
		if !strings.HasSuffix(c.IssueURL, fmt.Sprintf("/issues/%d", pr)) {
			return "", fmt.Errorf("evidence comment %s is on %s, not on PR #%d", m[1], c.IssueURL, pr)
		}
		text := strings.ReplaceAll(c.Body, "\r\n", "\n")
		if !strings.HasPrefix(text, m[2]) {
			return "", fmt.Errorf("PR #%d's evidence comment %s does not begin with %q", pr, m[1], m[2])
		}
		lines[i] = text
	}
	return strings.Join(lines, "\n"), nil
}

// lanesEnded checks that Stage 5.11's merged PR says its lanes ended and refers
// to Stage 17.1's records, which puts this scenario on path P-185.
func (p *bwfjProof) lanesEnded(title, mark string) error {
	pr, err := bwfjMerged(title, bwfjEndedBranch)
	if err != nil {
		return err
	}
	for _, want := range []string{mark, bwfjReferral} {
		if !strings.Contains(pr.Body, want) {
			return fmt.Errorf("the description of PR #%d (%s) does not hold %q", pr.Number, title, want)
		}
	}
	return nil
}

// proofPR finds Stage 17.1's merged PR, fetches its head and reads E there.
func (p *bwfjProof) proofPR(title string) error {
	pr, err := bwfjMerged(title, bwfjProofBranch)
	if err != nil {
		return err
	}
	p.pr, p.head, p.body = strconv.Itoa(pr.Number), pr.HeadRefOid, pr.Body
	if _, err := bwfjGit("fetch", "-q", "origin", "refs/pull/"+p.pr+"/head"); err != nil {
		return err
	}
	fetched, err := bwfjGit("rev-parse", "FETCH_HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(fetched) != p.head {
		return fmt.Errorf("PR #%s's fetched head is %s, want %s", p.pr, strings.TrimSpace(fetched), p.head)
	}
	out, err := bwfjGit("log", "--format=%H", "-S", bwfjEvidenceLine, p.head, "--", ":(top)"+bwfjEvidenceFile)
	if err != nil {
		return err
	}
	commits := strings.Fields(out)
	if len(commits) != 1 {
		return fmt.Errorf("%d commits of PR #%s add or remove %q in %s, want 1: %v", len(commits), p.pr, bwfjEvidenceLine, bwfjEvidenceFile, commits)
	}
	p.evidence = commits[0]
	if _, err := bwfjGit("merge-base", "--is-ancestor", p.evidence, p.head); err != nil {
		return fmt.Errorf("the final evidence commit %s is not on PR #%s's head: %w", p.evidence, p.pr, err)
	}
	if !strings.Contains(bwfjBlock(p.body, bwfjLaneBlock), "Mode: **R**") {
		return fmt.Errorf("PR #%s's %q block does not record mode R, so its lanes prove nothing here (P-185 (4))", p.pr, bwfjLaneBlock)
	}
	fmt.Printf("    | Stage 17.1 PR #%s, head %s, final evidence commit %s\n", p.pr, p.head[:8], p.evidence[:8])
	return nil
}

// bwfjBlock is the body's section whose "## " or "### " heading holds title. A
// line starting "# " is no heading: the blocks quote scripts with comments.
func bwfjBlock(body, title string) string {
	var b []string
	in := false
	for _, l := range m5cnLines(body) {
		if strings.HasPrefix(l, "## ") || strings.HasPrefix(l, "### ") {
			in = strings.Contains(l, title)
		}
		if in {
			b = append(b, l)
		}
	}
	return strings.Join(b, "\n")
}

func (p *bwfjProof) holds(a, b string) error {
	for _, c := range []string{a, b} {
		if _, err := bwfjGit("merge-base", "--is-ancestor", c, p.evidence); err != nil {
			return fmt.Errorf("the final evidence commit %s does not hold %s", p.evidence[:8], c)
		}
	}
	return nil
}

// laneRecords reads, at the PR's head, the gate and rehearsal records of the
// final evidence commit.
func (p *bwfjProof) laneRecords() error {
	var err error
	if p.records, err = bwfjRecordsAt(p.head, p.evidence); err != nil {
		return err
	}
	if len(p.records) == 0 {
		return fmt.Errorf("PR #%s's head %s holds no lane record of %s under %s", p.pr, p.head[:8], p.evidence[:8], bwfjRuns)
	}
	return nil
}

// bwfjRecordsAt reads, at rev, the gate and rehearsal records of commit directly
// under the runs directory (runs/interrupted/ holds no run that counts).
// --full-tree reads the path from the repository root, not from the test's
// package directory.
func bwfjRecordsAt(rev, commit string) (map[string]string, error) {
	out, err := bwfjGit("ls-tree", "--full-tree", "--name-only", rev, bwfjRuns+"/")
	if err != nil {
		return nil, err
	}
	recs := map[string]string{}
	for _, file := range m5cnLines(out) {
		name := path.Base(file)
		m := bwfjFileName.FindStringSubmatch(name)
		if m == nil || !strings.HasPrefix(commit, m[2]) {
			continue
		}
		if recs[name], err = bwfjBlob(rev, file); err != nil {
			return nil, err
		}
	}
	return recs, nil
}

// bwfjFileName is a gate record's or a rehearsal record's name.
var bwfjFileName = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7,})-(\d{8}T\d{4}Z)(-rehearse)?\.txt$`)

// The trailers before a record's sha256: line (tools/harness-gate evidence.go
// and lanes/wsl.sh).
var (
	bwfjGateTail     = []string{"--- end of output ---", "ended: ", "exit: "}
	bwfjRehearseTail = []string{"exit: ", "ended: "}
)

// bwfjTrailer returns the exit of a sealed record: its last line is
// "sha256: <hex>", the SHA-256 of every byte before it, and the lines before
// that start with tail. Anything else is an interrupted record: -1 and why.
func bwfjTrailer(rec string, tail []string) (int, error) {
	i := strings.LastIndex(rec, "\nsha256: ") + 1
	if i == 0 || !strings.HasSuffix(rec, "\n") || strings.Count(rec[i:], "\n") != 1 {
		return -1, errors.New("it does not end with a sha256: line")
	}
	sum := sha256.Sum256([]byte(rec[:i]))
	if strings.TrimSpace(rec[i+len("sha256: "):]) != hex.EncodeToString(sum[:]) {
		return -1, errors.New("its sha256: line does not seal the bytes before it")
	}
	ls := strings.Split(strings.TrimSuffix(rec[:i], "\n"), "\n")
	if len(ls) < len(tail) {
		return -1, errors.New("it has no trailer")
	}
	exit := -1
	for k, l := range ls[len(ls)-len(tail):] {
		if !strings.HasPrefix(l, tail[k]) {
			return -1, fmt.Errorf("its trailer line %q does not start %q", l, tail[k])
		}
		if v, ok := strings.CutPrefix(l, "exit: "); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return -1, fmt.Errorf("its exit line %q: %w", l, err)
			}
			exit = n
		}
	}
	return exit, nil
}

// bwfjLatestRuns picks, per lane, the gate record of the latest complete run of
// commit, latest by the gate record's started: line (P-45 (3)), not by its
// file name. A run is complete (P-33's terms) when its gate record is sealed
// and, for wsl, so is the rehearsal record of the same stamp. Each run it
// passes over as interrupted is named in skipped with the reason.
func bwfjLatestRuns(recs map[string]string, commit string) (latest map[string]string, skipped []string) {
	latest = map[string]string{}
	at := map[string]time.Time{}
	for _, n := range slices.Sorted(maps.Keys(recs)) {
		m := bwfjFileName.FindStringSubmatch(n)
		if m == nil || m[4] != "" || !strings.HasPrefix(commit, m[2]) {
			continue
		}
		_, err := bwfjTrailer(recs[n], bwfjGateTail)
		if err == nil && m[1] == "wsl" {
			reh, ok := recs[strings.TrimSuffix(n, ".txt")+"-rehearse.txt"]
			if !ok {
				err = errors.New("its rehearsal record is missing")
			} else if _, rerr := bwfjTrailer(reh, bwfjRehearseTail); rerr != nil {
				err = fmt.Errorf("its rehearsal record: %w", rerr)
			}
		}
		var started time.Time
		if err == nil {
			started, err = bwfjStarted(recs[n])
		}
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s: interrupted: %v", n, err))
			continue
		}
		if prev, ok := at[m[1]]; !ok || !started.Before(prev) {
			latest[m[1]], at[m[1]] = n, started
		}
	}
	return latest, skipped
}

// bwfjStarted is the started: time of a record's header, before its output.
func bwfjStarted(rec string) (time.Time, error) {
	for _, l := range m5cnLines(rec) {
		if l == "--- output ---" {
			break
		}
		if v, ok := strings.CutPrefix(l, "started: "); ok {
			return time.Parse(time.RFC3339, v)
		}
	}
	return time.Time{}, errors.New("its header has no started: line")
}

// bwfjRehearsalOK checks a wsl run's rehearsal record: sealed, of commit, exit 0.
// A sealed rehearsal with another exit is complete but failed, so the run fails.
func bwfjRehearsalOK(recs map[string]string, name, commit string) error {
	reh := strings.TrimSuffix(name, ".txt") + "-rehearse.txt"
	n, err := bwfjTrailer(recs[reh], bwfjRehearseTail)
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", reh, err)
	case !slices.Contains(m5cnLines(recs[reh]), "commit: "+commit):
		return fmt.Errorf("%s does not name the final evidence commit %s", reh, commit)
	case n != 0:
		return fmt.Errorf("%s has exit %d, want 0", reh, n)
	}
	return nil
}

func (p *bwfjProof) readNotes() error {
	var err error
	p.notes, err = bwfjNotesAt(p.evidence)
	return err
}

func bwfjNotesAt(rev string) ([]string, error) {
	out, err := bwfjGit("show", rev+":"+bwfjNotesPath)
	return m5cnLines(out), err
}

// bwfjNamedRecord is a gate record's name as a PR block writes it.
var bwfjNamedRecord = regexp.MustCompile("`((win|wsl)-([0-9a-f]{7,})-\\d{8}T\\d{4}Z\\.txt)`")

// bwfjNamed lists the gate records of commit and lane that block names.
func bwfjNamed(block, lane, commit string) []string {
	var names []string
	for _, m := range bwfjNamedRecord.FindAllStringSubmatch(block, -1) {
		if m[2] == lane && strings.HasPrefix(commit, m[3]) && !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	return names
}

// qualifyingRuns picks each lane's qualifying record: the one record of the
// final evidence commit that both proof blocks name for the lane. It must also
// be the lane's latest complete run, so a later failed run cannot be passed over.
func (p *bwfjProof) qualifyingRuns() error {
	latest, skipped := bwfjLatestRuns(p.records, p.evidence)
	for _, s := range skipped {
		fmt.Printf("    | %s\n", s)
	}
	p.qualifying = map[string]string{}
	for _, lane := range bwfjLanes {
		named := bwfjNamed(bwfjBlock(p.body, bwfjProofBlock), lane, p.evidence)
		if len(named) != 1 {
			return fmt.Errorf("PR #%s's %q block names %d %s records of %s, want 1: %v", p.pr, bwfjProofBlock, len(named), lane, p.evidence[:8], named)
		}
		if !slices.Contains(bwfjNamed(bwfjBlock(p.body, bwfjLaneBlock), lane, p.evidence), named[0]) {
			return fmt.Errorf("PR #%s's %q block does not name %s", p.pr, bwfjLaneBlock, named[0])
		}
		if latest[lane] != named[0] {
			return fmt.Errorf("PR #%s names %s, but the latest complete %s run of %s is %q", p.pr, named[0], lane, p.evidence[:8], latest[lane])
		}
		p.qualifying[lane] = named[0]
	}
	return nil
}

// earlierNamed checks that the block title names every gate record of the
// final evidence commit that is not a qualifying one.
func (p *bwfjProof) earlierNamed(title string) error {
	block := bwfjBlock(p.body, title)
	if block == "" {
		return fmt.Errorf("PR #%s's description has no %q block", p.pr, title)
	}
	for _, n := range slices.Sorted(maps.Keys(p.records)) {
		m := bwfjFileName.FindStringSubmatch(n)
		if m[4] == "" && p.qualifying[m[1]] != n && !strings.Contains(block, n) {
			return fmt.Errorf("PR #%s's %q block does not name the earlier record %s", p.pr, title, n)
		}
	}
	return nil
}

// bwfjExit is a gate record's exit, -1 when the record is not sealed.
func bwfjExit(rec string) int {
	n, _ := bwfjTrailer(rec, bwfjGateTail)
	return n
}

// bwfjCheckNotes checks that after schedule/seen 0->1 the notes hold main's
// five lines in order, each as it reads in want (the file at 4894a60b), and
// then Stage 5.8's run-start line.
func bwfjCheckNotes(notes, want []string) error {
	at := slices.IndexFunc(notes, func(l string) bool { return strings.HasPrefix(l, "schedule/seen 0->1 ") })
	if at < 0 {
		return errors.New("persisted.notes has no schedule/seen 0->1 line")
	}
	for i, prefix := range append(slices.Clone(bwfjMainNotes), bwfjRunStart) {
		n := at + 1 + i
		if n >= len(notes) || !strings.HasPrefix(notes[n], prefix) {
			got := "the end of the file"
			if n < len(notes) {
				got = fmt.Sprintf("%.60q", notes[n])
			}
			return fmt.Errorf("line %d of persisted.notes is %s, want the line %s", n+1, got, prefix)
		}
		if i == len(bwfjMainNotes) {
			break
		}
		k := slices.IndexFunc(want, func(l string) bool { return strings.HasPrefix(l, prefix) })
		if k < 0 {
			return fmt.Errorf("the reference notes have no line %s", prefix)
		}
		if notes[n] != want[k] {
			return fmt.Errorf("line %d of persisted.notes differs from its text at the reference:\n got %q\nwant %q", n+1, notes[n], want[k])
		}
	}
	return nil
}

func (p *bwfjProof) notesHold(ref string) error {
	want, err := bwfjNotesAt(ref)
	if err != nil {
		return err
	}
	return bwfjCheckNotes(p.notes, want)
}

// recordsQualify checks each lane's qualifying record: it names the final
// evidence commit on a clean tree, a wsl run's rehearsal passed, and each of
// its gates passed or failed only by failures P-194 sets aside.
func (p *bwfjProof) recordsQualify(tree string) error {
	for _, lane := range bwfjLanes {
		name := p.qualifying[lane]
		rec := p.records[name]
		if !slices.Contains(m5cnLines(rec), "commit: "+p.evidence) {
			return fmt.Errorf("%s does not name the final evidence commit %s", name, p.evidence)
		}
		if !slices.ContainsFunc(m5cnLines(rec), func(l string) bool { return strings.HasPrefix(l, tree) }) {
			return fmt.Errorf("%s has no %q line", name, tree)
		}
		if lane == "wsl" {
			if err := bwfjRehearsalOK(p.records, name, p.evidence); err != nil {
				return fmt.Errorf("the rehearsal of %s: %w", name, err)
			}
		}
		failed, err := bwfjFailedGates(rec)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if len(failed) > 0 {
			r, err := p.reading(name)
			if err != nil {
				return err
			}
			if err := r.setAside(rec, failed); err != nil {
				return fmt.Errorf("%s does not qualify under P-194: %w", name, err)
			}
		}
		fmt.Printf("    | %s: exit %d, %s, set aside: %v\n", name, bwfjExit(rec), tree, failed)
	}
	return nil
}

// bwfjGates are the gate's 14 gates in the order it runs them.
var bwfjGates = []string{"gofmt", "vet", "staticcheck", "modules", "test", "coverage", "trace", "scenario-index", "policy-text", "budget", "harness-replay", "cross-compile", "vulncheck", "self"}

var bwfjGateEnd = regexp.MustCompile(`^harness-gate: (PASS|FAIL) (\S+) \(`)

// bwfjFailedGates lists the failed gates of a record whose run started all 14
// gates in order and brought each to a result, with closing lines and an exit
// that agree with those results. Any other record is refused.
func bwfjFailedGates(rec string) ([]string, error) {
	out := m5cnOutput(rec)
	var failed []string
	started, open := 0, ""
	for _, l := range out {
		if strings.HasPrefix(l, "harness-gate: gate ") {
			if open != "" || started == len(bwfjGates) ||
				!strings.HasPrefix(l, fmt.Sprintf("harness-gate: gate %d/%d %s ", started+1, len(bwfjGates), bwfjGates[started])) {
				return nil, fmt.Errorf("its gate line %q is out of order", l)
			}
			open = bwfjGates[started]
			started++
		} else if m := bwfjGateEnd.FindStringSubmatch(l); m != nil {
			if m[2] != open {
				return nil, fmt.Errorf("its result line %q is not of the gate %q that was running", l, open)
			}
			if m[1] == "FAIL" {
				failed = append(failed, open)
			}
			open = ""
		}
	}
	if open != "" || started != len(bwfjGates) {
		return nil, fmt.Errorf("it started %d of %d gates and left %q without a result", started, len(bwfjGates), open)
	}
	closing, passed := []string{fmt.Sprintf("harness-gate: PASSED all %d gates", len(bwfjGates))}, true
	if len(failed) > 0 {
		passed = false
		closing = []string{
			fmt.Sprintf("harness-gate: --keep-going: ran %[1]d of %[1]d gates, failed %d: %s", len(bwfjGates), len(failed), strings.Join(failed, " ")),
			"harness-gate: FAILED at gate " + failed[0],
		}
	}
	if got := out[len(out)-len(closing):]; !slices.Equal(got, closing) {
		return nil, fmt.Errorf("it ends %q, want %q", got, closing)
	}
	if exit := bwfjExit(rec); exit < 0 || (exit == 0) != passed {
		return nil, fmt.Errorf("its exit is %d with failed gates %v", exit, failed)
	}
	return failed, nil
}

// bwfjReading is what P-194 reads a record's failures against.
type bwfjReading struct {
	section  string   // the record's part of the "Other failures seen (P-194)" block
	alone    string   // the record's alone-run file
	commit   string   // E
	diff     []string // the files Stage 17.1 changes at E
	stage    []string // the files Stage 5.8 changed
	declares func(file, test string) error
}

// reading gathers the P-194 reading of gate record name.
func (p *bwfjProof) reading(name string) (bwfjReading, error) {
	r := bwfjReading{section: bwfjSection(bwfjBlock(p.body, bwfjFailuresBlock), name), commit: p.evidence}
	if r.section == "" {
		return r, fmt.Errorf("PR #%s's %q block has no entry for %s", p.pr, bwfjFailuresBlock, name)
	}
	var err error
	if r.alone, err = bwfjBlob(p.head, bwfjRuns+"/alone-"+name); err != nil {
		return r, err
	}
	base, err := bwfjGit("merge-base", "origin/main", p.evidence)
	if err != nil {
		return r, err
	}
	diff, err := bwfjGit("diff", "--name-only", strings.TrimSpace(base), p.evidence)
	if err != nil {
		return r, err
	}
	stage, err := bwfjGit("diff", "--name-only", "cf710b3c~1", "cf710b3c")
	if err != nil {
		return r, err
	}
	r.diff, r.stage = m5cnLines(diff), m5cnLines(stage)
	r.declares = func(file, test string) error {
		src, err := bwfjBlob(p.evidence, file)
		if err == nil && !strings.Contains(src, "\nfunc "+test+"(") {
			err = fmt.Errorf("%s does not declare %s at %s", file, test, p.evidence[:8])
		}
		return err
	}
	return r, nil
}

// bwfjSection is the part of the P-194 block about gate record name: from its
// "**Record `name`**" line to the next record's.
func bwfjSection(block, name string) string {
	var b []string
	in := false
	for _, l := range m5cnLines(block) {
		if strings.HasPrefix(l, "**Record `") {
			in = strings.HasPrefix(l, "**Record `"+name+"`**")
		}
		if in {
			b = append(b, l)
		}
	}
	return strings.Join(b, "\n")
}

var (
	bwfjFailingTests = regexp.MustCompile(`; failing tests: (Test.+)$`)
	bwfjTestFail     = regexp.MustCompile(`^--- FAIL: (Test\w+) \(`)
	// bwfjPkgFail is a failed package: go test's result line, or the coverage
	// gate's line for a test binary.
	bwfjPkgFail = regexp.MustCompile(`^FAIL(?:\t` + regexp.QuoteMeta(bwfjModule) + `(\S+)\t| (\S+): \S+\.test$)`)
	bwfjNoTest  = regexp.MustCompile(`^panic: |^FAIL\t\S+ \[(build|setup) failed\]`)
	bwfjEntry   = regexp.MustCompile("(?m)^- \\*\\*`(\\w+)`: `(Test\\w+)`\\*\\* \\(`([^`]+)`\\)(.*)$")
)

// setAside is nil when every failure of rec is one P-194 sets aside:
//   - only the test, coverage, self and budget gates failed, each by named tests
//     alone: no build or setup failure, panic or package timeout, and no line
//     asking to remove a CoverageDebt entry (P-194 (2), (4));
//   - the record's section holds an entry for each failing top-level test and gate,
//     whose file declares the test, is outside Stage 17.1's diff and is in no
//     package Stage 5.8 changed;
//   - each such test passed alone 3 of 3 on E (P-194 (8)), in the alone-run file
//     whose SHA-256 the section gives, or is P-153 (2)'s pending budget;
//   - each failed package is one of those tests' packages.
//
// P-194 lets a package timeout be set aside too; this reading refuses it.
func (r bwfjReading) setAside(rec string, failed []string) error {
	out := m5cnOutput(rec)
	if i := slices.IndexFunc(out, func(l string) bool { return strings.Contains(l, "remove its CoverageDebt entry") }); i >= 0 {
		return fmt.Errorf("it holds %q", out[i])
	}
	if sum := sha256.Sum256([]byte(r.alone)); !strings.Contains(r.section, hex.EncodeToString(sum[:])) {
		return fmt.Errorf("the block does not give the alone-run file's SHA-256 %x", sum)
	}
	for _, gate := range failed {
		if !slices.Contains([]string{"test", "coverage", "self", "budget"}, gate) {
			return fmt.Errorf("a failure of the %s gate is never set aside", gate)
		}
		lines := m5cnGate(out, gate)
		tests, err := bwfjTestsOf(out, gate)
		if err != nil {
			return err
		}
		var dirs []string
		for _, t := range tests {
			dir, err := r.testAside(gate, t, lines)
			if err != nil {
				return fmt.Errorf("%s: %s: %w", gate, t, err)
			}
			dirs = append(dirs, dir)
		}
		for _, l := range lines {
			if bwfjNoTest.MatchString(l) {
				return fmt.Errorf("%s: %q names no failing test", gate, l)
			}
			if m := bwfjTestFail.FindStringSubmatch(l); m != nil && !slices.Contains(tests, m[1]) {
				return fmt.Errorf("%s: %q is not in the gate's failing tests %v", gate, l, tests)
			}
			if m := bwfjPkgFail.FindStringSubmatch(l); m != nil && !slices.Contains(dirs, m[1]+m[2]) {
				return fmt.Errorf("%s: %q is a package of none of %v", gate, l, tests)
			}
		}
	}
	return nil
}

// bwfjTestsOf lists the top-level tests the failed gate names in the lines
// after its FAIL line. A line there that names no test is a failure P-194 (2)
// does not cover.
func bwfjTestsOf(out []string, gate string) ([]string, error) {
	i := slices.IndexFunc(out, func(l string) bool { return strings.HasPrefix(l, "harness-gate: FAIL "+gate+" (") })
	var tests []string
	for _, l := range out[i+1:] {
		if strings.HasPrefix(l, "harness-gate: ") {
			break
		}
		m := bwfjFailingTests.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("%s: %q names no failing test", gate, l)
		}
		for _, t := range strings.Split(m[1], ", ") {
			if t, _, _ = strings.Cut(t, "/"); !slices.Contains(tests, t) {
				tests = append(tests, t)
			}
		}
	}
	if len(tests) == 0 {
		return nil, fmt.Errorf("%s: it names no failing test", gate)
	}
	return tests, nil
}

// testAside checks the entry of one failing test and returns the directory of
// the test's package.
func (r bwfjReading) testAside(gate, test string, lines []string) (string, error) {
	var file, reason string
	for _, m := range bwfjEntry.FindAllStringSubmatch(r.section, -1) {
		if m[1] == gate && m[2] == test {
			file, reason = m[3], m[4]
		}
	}
	if file == "" {
		return "", errors.New("the block has no entry for it")
	}
	dir := path.Dir(file)
	if slices.Contains(r.diff, file) {
		return "", fmt.Errorf("Stage 17.1 changes %s, so the failure is its own", file)
	}
	if i := slices.IndexFunc(r.stage, func(f string) bool {
		return path.Dir(f) == dir || strings.HasPrefix(f, dir+"/testdata/")
	}); i >= 0 {
		return "", fmt.Errorf("its package holds %s, which Stage 5.8 changed", r.stage[i])
	}
	if err := r.declares(file, test); err != nil {
		return "", err
	}
	switch {
	case strings.HasPrefix(reason, ". Set aside: passed alone 3 of 3."):
		return dir, r.passedAlone(gate, test, dir)
	case gate == "budget" && test == bwfjPendingBudget && strings.HasPrefix(reason, ": `pending (P-153 (2))`"):
		return dir, r.budgetPending(lines)
	}
	return "", fmt.Errorf("its entry says %q, neither passed alone nor pending", reason)
}

var bwfjAloneRun = regexp.MustCompile(`^run: \w+ Test\w+$`)

// passedAlone reads the test's section of the alone-run file: three passes of
// the test on a clean tree of E, the package's ok line (a coverage binary, run
// directly, prints only PASS), exit 0 and no failure, skip or panic.
func (r bwfjReading) passedAlone(gate, test, dir string) error {
	var run []string
	in := false
	for _, l := range m5cnLines(r.alone) {
		if bwfjAloneRun.MatchString(l) {
			in = l == "run: "+gate+" "+test
			if in && run != nil {
				return errors.New("the alone-run file has two sections for it")
			}
		}
		if in && l != "" {
			run = append(run, l)
		}
	}
	if len(run) == 0 {
		return errors.New("the alone-run file has no section for it")
	}
	passes, result := 0, false
	for _, l := range run {
		switch {
		case strings.HasPrefix(l, "--- PASS: "+test+" ("):
			passes++
		case gate == "coverage" && l == "PASS", gate != "coverage" && bwfjIsOK(l, dir):
			result = true
		case strings.HasPrefix(l, "FAIL"), strings.HasPrefix(l, "--- FAIL"), strings.HasPrefix(l, "--- SKIP"), strings.HasPrefix(l, "panic:"):
			return fmt.Errorf("its alone run holds %q", l)
		}
	}
	if passes != 3 || !result || run[len(run)-1] != "exit: 0" {
		return fmt.Errorf("its alone run has %d passes, package result %v and ends %q; want 3, true and \"exit: 0\"", passes, result, run[len(run)-1])
	}
	for _, want := range []string{"commit: " + r.commit, "tree: clean"} {
		if !slices.Contains(run, want) {
			return fmt.Errorf("its alone run has no %q line", want)
		}
	}
	return nil
}

var (
	bwfjBudgetLine = regexp.MustCompile(`^\s+(corpus_test\.go:\d+: tree\b|budget_test\.go:\d+: (n=\d|p95 = |ns/op |Linux baseline )|--- (FAIL|PASS): ` + bwfjPendingBudget + `/)`)
	bwfjOverBudget = regexp.MustCompile(`^budget_test\.go:\d+: p95 = \S+ over \d+ searches, over the budget of 3s$`)
)

// budgetPending checks P-153 (2)'s pending budget: the test's output has a p95
// line over the 3s budget, which the block quotes, and no other error line.
func (r bwfjReading) budgetPending(lines []string) error {
	over, in := 0, false
	for _, l := range lines {
		if strings.HasPrefix(l, "--- FAIL: "+bwfjPendingBudget+" (") {
			in = true
			continue
		}
		in = in && strings.HasPrefix(l, " ")
		if !in {
			continue
		}
		if !bwfjBudgetLine.MatchString(l) {
			return fmt.Errorf("its output holds %q", l)
		}
		if t := strings.TrimSpace(l); bwfjOverBudget.MatchString(t) {
			if !strings.Contains(r.section, t) {
				return fmt.Errorf("the block does not quote %q", t)
			}
			over++
		}
	}
	if over == 0 {
		return errors.New("its output has no p95 line over the budget")
	}
	return nil
}

// bwfjIsOK says whether l is go test's ok line of the package in dir.
func bwfjIsOK(l, dir string) bool {
	return strings.HasPrefix(l, "ok  \t"+bwfjModule+dir+"\t")
}

// packagesOK checks that the gate of both lanes ran each package of the table ok.
func (p *bwfjProof) packagesOK(gate string, packages *godog.Table) error {
	for _, lane := range bwfjLanes {
		lines := m5cnGate(m5cnOutput(p.records[p.qualifying[lane]]), gate)
		for _, row := range packages.Rows {
			dir := row.Cells[0].Value
			if !slices.ContainsFunc(lines, func(l string) bool { return bwfjIsOK(l, dir) }) {
				return fmt.Errorf("%s's %s gate has no ok line for %s", p.qualifying[lane], gate, dir)
			}
		}
	}
	return nil
}

// inventoryPassed checks that each lane's gate ran TestInventory's package ok
// and reports no failure of the test.
func (p *bwfjProof) inventoryPassed(gate string) error {
	for _, lane := range bwfjLanes {
		name := p.qualifying[lane]
		ok := false
		for _, l := range m5cnGate(m5cnOutput(p.records[name]), gate) {
			if strings.Contains(l, "FAIL: TestInventory") {
				return fmt.Errorf("%s's %s gate holds %q", name, gate, l)
			}
			ok = ok || bwfjIsOK(l, bwfjAllevents)
		}
		if !ok {
			return fmt.Errorf("%s's %s gate has no ok line for %s", name, gate, bwfjAllevents)
		}
	}
	return nil
}

// The notes check accepts 4894a60b, which restored main's five lines before
// the run-start line, and refuses Stage 5.8's squash cf710b3c, which merged
// without them (P-59); both commits are on main.
func TestBWFJNotesCheckRefusesTheSquashWithoutMainsLines(t *testing.T) {
	want, err := bwfjNotesAt("4894a60b")
	if err != nil {
		t.Fatal(err)
	}
	if err := bwfjCheckNotes(want, want); err != nil {
		t.Fatalf("4894a60b: %v", err)
	}
	squash, err := bwfjNotesAt("cf710b3c")
	if err != nil {
		t.Fatal(err)
	}
	if err := bwfjCheckNotes(squash, want); err == nil {
		t.Fatal("cf710b3c, which lacks main's lines, passed the notes check")
	}
	reworded := slices.Clone(want)
	i := slices.IndexFunc(reworded, func(l string) bool { return strings.HasPrefix(l, bwfjMainNotes[2]) })
	reworded[i] += " (reworded)"
	if err := bwfjCheckNotes(reworded, want); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("a reworded approval/asked line: %v, want a difference from 4894a60b", err)
	}
}

// The records are read from the repository root though the test runs in its
// package directory: at main's 6b3145cc, f64afd2's three committed records (a
// win run and a wsl run with its rehearsal, both exit 1) are found, sealed and
// picked.
func TestBWFJRecordsAtReadsTheCommittedRuns(t *testing.T) {
	const commit = "f64afd2dd97280c76fcdb908e5e1d0219eb02250"
	recs, err := bwfjRecordsAt("6b3145cc", commit)
	if err != nil {
		t.Fatal(err)
	}
	win, wsl := "win-f64afd2-20261206T1318Z.txt", "wsl-f64afd2-20261206T1412Z.txt"
	if got, want := slices.Sorted(maps.Keys(recs)), []string{win, "wsl-f64afd2-20261206T1412Z-rehearse.txt", wsl}; !slices.Equal(got, want) {
		t.Fatalf("records %v, want %v", got, want)
	}
	latest, skipped := bwfjLatestRuns(recs, commit)
	if latest["win"] != win || latest["wsl"] != wsl || len(skipped) != 0 {
		t.Fatalf("latest %v, skipped %v", latest, skipped)
	}
	if bwfjExit(recs[win]) != 1 || bwfjExit(recs[wsl]) != 1 {
		t.Fatalf("exits %d and %d, want 1 and 1", bwfjExit(recs[win]), bwfjExit(recs[wsl]))
	}
}

// A block moved to an evidence comment is read in place of its pointer line, and
// a pointer to a missing comment, another PR's comment or another block fails.
func TestBWFJDescriptionReadsTheEvidenceComments(t *testing.T) {
	const url = "https://api.github.com/repos/" + bwfjRepo + "/issues/"
	body := "## [impl] x\r\nEvidence comment 7: ### " + bwfjLaneBlock + "\r\n### Next\r\nlast"
	moved := "### " + bwfjLaneBlock + "\r\n\r\n- Mode: **R**."
	for _, c := range []struct {
		name    string
		comment bwfjEvidence
		err     error
		want    string
	}{
		{"moved block", bwfjEvidence{url + "879", moved}, nil, ""},
		{"no such comment", bwfjEvidence{}, errors.New("HTTP 404"), "HTTP 404"},
		{"another PR's comment", bwfjEvidence{url + "1879", moved}, nil, "not on PR #879"},
		{"another block", bwfjEvidence{url + "879", "### Other\n" + moved}, nil, "does not begin with"},
	} {
		got, err := bwfjDescription(879, body, func(id string) (bwfjEvidence, error) {
			if id != "7" {
				t.Errorf("%s: comment %s was read, want 7", c.name, id)
			}
			return c.comment, c.err
		})
		bwfjWant(t, c.name, err, c.want)
		if want := "### " + bwfjLaneBlock + "\n\n- Mode: **R**."; c.want == "" && bwfjBlock(got, bwfjLaneBlock) != want {
			t.Errorf("%s: the block reads %q, want %q", c.name, bwfjBlock(got, bwfjLaneBlock), want)
		}
	}
}

const bwfjFixtureCommit = "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"

// bwfjSealed seals body as the gate and wsl.sh write their records.
func bwfjSealed(body string) string {
	sum := sha256.Sum256([]byte(body))
	return body + "sha256: " + hex.EncodeToString(sum[:]) + "\n"
}

// bwfjGateRecord is a sealed gate record of bwfjFixtureCommit started at 10:00.
func bwfjGateRecord(command string, exit int, output ...string) string {
	return bwfjGateRecordAt("2026-12-15T10:00:00Z", command, exit, output...)
}

// bwfjGateRecordAt is a sealed gate record of bwfjFixtureCommit with the given
// started: line, or none when started is empty.
func bwfjGateRecordAt(started, command string, exit int, output ...string) string {
	head := "harness-gate evidence record\ncommit: " + bwfjFixtureCommit +
		"\ntree: clean (git status --porcelain --untracked-files=all is empty)\ncommand: harness-gate --root ../.. " + command + "\n"
	if started != "" {
		head += "started: " + started + "\n"
	}
	return bwfjSealed(head + "--- output ---\n" + strings.Join(output, "\n") + "\n--- end of output ---\nended: 2026-12-15T20:00:00Z\n" +
		fmt.Sprintf("exit: %d\n", exit))
}

// bwfjRehearsal is a sealed wsl.sh rehearsal record of commit.
func bwfjRehearsal(commit string, exit int) string {
	return bwfjSealed(fmt.Sprintf("harness-gate rehearse record\ncommit: %s\nstarted: 2026-12-15T09:59:00Z\nrehearse: 6 binaries, nothing published\nexit: %d\nended: 2026-12-15T10:00:00Z\n", commit, exit))
}

// bwfjGatesRun is the whole output of a --keep-going run of the 14 gates. Each
// gate in fail failed with those lines, the last being the detail line the gate
// prints after its FAIL line.
func bwfjGatesRun(fail map[string][]string) []string {
	var out, failed []string
	for i, g := range bwfjGates {
		out = append(out, fmt.Sprintf("harness-gate: gate %d/%d %s -- the %s gate", i+1, len(bwfjGates), g, g))
		if ls := fail[g]; ls != nil {
			out = append(append(out, ls[:len(ls)-1]...), "FAIL", "harness-gate: FAIL "+g+" (1m0s)", ls[len(ls)-1])
			failed = append(failed, g)
			continue
		}
		out = append(out, "harness-gate: PASS "+g+" (1s)")
	}
	if len(failed) == 0 {
		return append(out, "harness-gate: PASSED all 14 gates")
	}
	return append(out, fmt.Sprintf("harness-gate: --keep-going: ran 14 of 14 gates, failed %d: %s", len(failed), strings.Join(failed, " ")),
		"harness-gate: FAILED at gate "+failed[0])
}

// A run counts only when its records are sealed and its gate record says when
// it started: an unsealed record, an exit line inside the output, a broken
// seal, a record without started: and a wsl run without its sealed rehearsal
// are interrupted. The latest complete run is the one started last, whatever
// its file name says.
func TestBWFJLatestRunIsTheLatestStartedSealedRun(t *testing.T) {
	ok := bwfjGateRecordAt("2026-12-15T11:00:00Z", "--evidence x", 0, "harness-gate: PASSED all 14 gates")
	unsealed := strings.TrimSuffix(ok, ok[strings.LastIndex(ok, "sha256: "):])
	embedded := bwfjSealed("harness-gate evidence record\ncommit: " + bwfjFixtureCommit + "\n--- output ---\nexit: 0\n")
	tampered := strings.Replace(ok, "PASSED all 14", "PASSED all 13", 1)
	for name, rec := range map[string]string{"unsealed": unsealed, "embedded exit": embedded, "tampered": tampered} {
		if n, err := bwfjTrailer(rec, bwfjGateTail); err == nil || n != -1 {
			t.Errorf("%s record: exit %d, %v; want an interrupted record", name, n, err)
		}
	}
	rehearsal := bwfjRehearsal(bwfjFixtureCommit, 0)
	recs := map[string]string{
		// Named first but started last: the latest win run.
		"win-1a2b3c4-20261215T0800Z.txt": bwfjGateRecordAt("2026-12-15T16:00:00Z", "--evidence x", 1, "harness-gate: FAILED at gate test"),
		"win-1a2b3c4-20261215T1000Z.txt": bwfjGateRecordAt("2026-12-15T10:00:00Z", "--evidence x", 1, "harness-gate: FAILED at gate test"),
		"win-1a2b3c4-20261215T1100Z.txt": ok,
		"win-1a2b3c4-20261215T1200Z.txt": unsealed,
		"win-1a2b3c4-20261215T1300Z.txt": embedded,
		"win-1a2b3c4-20261215T1400Z.txt": tampered,
		"win-1a2b3c4-20261215T1600Z.txt": bwfjGateRecordAt("", "--evidence x", 0, "harness-gate: PASSED all 14 gates"),
		"win-9999999-20261215T1700Z.txt": bwfjGateRecordAt("2026-12-15T17:00:00Z", "--evidence x", 0),
		// Named last but started first: not the latest wsl run.
		"wsl-1a2b3c4-20261215T1000Z.txt":          bwfjGateRecordAt("2026-12-15T12:00:00Z", "--evidence x", 0),
		"wsl-1a2b3c4-20261215T1000Z-rehearse.txt": rehearsal,
		"wsl-1a2b3c4-20261215T1100Z.txt":          ok,
		"wsl-1a2b3c4-20261215T1200Z.txt":          ok,
		"wsl-1a2b3c4-20261215T1200Z-rehearse.txt": strings.TrimSuffix(rehearsal, "\n"),
		"wsl-1a2b3c4-20261215T1300Z.txt":          bwfjGateRecordAt("2026-12-15T09:00:00Z", "--evidence x", 0),
		"wsl-1a2b3c4-20261215T1300Z-rehearse.txt": rehearsal,
	}
	latest, skipped := bwfjLatestRuns(recs, bwfjFixtureCommit)
	if latest["win"] != "win-1a2b3c4-20261215T0800Z.txt" || latest["wsl"] != "wsl-1a2b3c4-20261215T1000Z.txt" {
		t.Errorf("latest %v", latest)
	}
	if len(skipped) != 6 || !slices.ContainsFunc(skipped, func(s string) bool {
		return strings.Contains(s, "T1600Z.txt: interrupted: its header has no started: line")
	}) {
		t.Errorf("skipped %d runs, want 6 interrupted, one without started: %v", len(skipped), skipped)
	}
}

// Only the record both proof blocks name, which is also the lane's latest
// complete run, is the qualifying one; a record of another commit is not
// counted, and any other record of E must be in the earlier-records block.
func TestBWFJQualifyingRunIsTheOneBothBlocksName(t *testing.T) {
	const win, late, wsl = "win-1a2b3c4-20261215T1000Z.txt", "win-1a2b3c4-20261215T1100Z.txt", "wsl-1a2b3c4-20261215T1000Z.txt"
	passed := bwfjGateRecord("--keep-going", 0, bwfjGatesRun(nil)...)
	body := func(lane, proof, earlier string) string {
		return "### " + bwfjLaneBlock + "\n`" + lane + "` `" + wsl + "`\n# a script comment\n### " + bwfjProofBlock +
			"\n- `" + proof + "`:\n- `" + wsl + "`:\n- `win-9999999-20261215T1000Z.txt`\n### Earlier records (P-163)\n" + earlier + "\n"
	}
	for _, c := range []struct{ name, body, want string }{
		{"latest named", body(late, late, win), ""},
		{"earlier run named", body(win, win, late), "latest complete win run"},
		{"not in the lane block", body(win, late, win), "does not name " + late},
		{"two named", body(late, late+"` `"+win, win), "names 2 win records"},
		{"earlier record not listed", body(late, late, "none"), "earlier record " + win},
	} {
		p := &bwfjProof{pr: "999", evidence: bwfjFixtureCommit, body: c.body, records: map[string]string{
			win:  passed,
			late: bwfjGateRecordAt("2026-12-15T11:00:00Z", "--keep-going", 0, bwfjGatesRun(nil)...),
			wsl:  passed,
			"wsl-1a2b3c4-20261215T1000Z-rehearse.txt": bwfjRehearsal(bwfjFixtureCommit, 0),
		}}
		err := p.qualifyingRuns()
		if err == nil {
			err = p.earlierNamed("Earlier records (P-163)")
		}
		bwfjWant(t, c.name, err, c.want)
	}
}

// bwfjWant fails the test unless err is nil for an empty want, or holds want.
func bwfjWant(t *testing.T, name string, err error, want string) {
	t.Helper()
	if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
		t.Errorf("%s: %v, want %q", name, err, want)
	}
}

// A record is read only when all 14 gates ran in order to a result and its
// closing lines and exit agree with those results.
func TestBWFJFailedGatesNeedsACompleteRun(t *testing.T) {
	fail := map[string][]string{"test": {"x"}, "self": {"x"}}
	for _, c := range []struct {
		name string
		exit int
		out  []string
		want string
	}{
		{"passed", 0, bwfjGatesRun(nil), ""},
		{"two failed", 1, bwfjGatesRun(fail), ""},
		{"stopped at the fifth gate", 1, bwfjGatesRun(fail)[:9], "without a result"},
		{"a gate left out", 1, slices.Delete(bwfjGatesRun(fail), 2, 4), "out of order"},
		{"a gate without a result", 1, slices.Delete(bwfjGatesRun(fail), 3, 4), "out of order"},
		{"closing lines of a pass", 1, append(bwfjGatesRun(fail), "harness-gate: PASSED all 14 gates"), "it ends"},
		{"exit 0 with failed gates", 0, bwfjGatesRun(fail), "its exit is 0"},
		{"exit 1 with none failed", 1, bwfjGatesRun(nil), "its exit is 1"},
	} {
		failed, err := bwfjFailedGates(bwfjGateRecord("--keep-going", c.exit, c.out...))
		bwfjWant(t, c.name, err, c.want)
		if c.name == "two failed" && !slices.Equal(failed, []string{"test", "self"}) {
			t.Errorf("%s: %v", c.name, failed)
		}
	}
}

// A failed gate is set aside only when each failure is a named test with an
// entry, outside both stages' files, that passed alone 3 of 3 on E, or the
// pending budget with nothing but its p95 lines.
func TestBWFJSetAsideNeedsTheProofOfEachFailure(t *testing.T) {
	const (
		preview = "src/harness/internal/ui/preview"
		search  = "src/harness/internal/util/search"
		p95     = "budget_test.go:117: p95 = 3.2s over 5 searches, over the budget of 3s"
	)
	entry := func(gate, test, file, reason string) string {
		return "- **`" + gate + "`: `" + test + "`** (`" + file + "`)" + reason + "\n"
	}
	aside := ". Set aside: passed alone 3 of 3."
	section := entry("test", "TestShows", preview+"/preview_test.go", aside) +
		entry("coverage", "TestShows", preview+"/preview_test.go", aside) +
		entry("budget", bwfjPendingBudget, search+"/budget_test.go", ": `pending (P-153 (2))`. No run.") + "  - `" + p95 + "`\n"
	run := func(gate, result string) string {
		pass := "--- PASS: TestShows (1.00s)\n"
		return "run: " + gate + " TestShows\ncommit: " + bwfjFixtureCommit + "\ntree: clean\n" + pass + pass + pass + "PASS\n" + result + "exit: 0\n"
	}
	alone := run("test", "ok  \t"+bwfjModule+preview+"\t3.1s\n") + "\n" + run("coverage", "")
	fails := func() map[string][]string {
		return map[string][]string{
			"test": {"--- FAIL: TestShows (1.00s)", "FAIL\t" + bwfjModule + preview + "\t5.1s", "src/harness: go test ./...: exit status 1; failing tests: TestShows, TestShows/sub"},
			"coverage": {"FAIL " + preview + ": " + bwfjModule + preview + ".test", "--- FAIL: TestShows (1.00s)",
				preview + ": " + bwfjModule + preview + ".test: exit status 1; failing tests: TestShows"},
			"budget": {"--- FAIL: " + bwfjPendingBudget + " (9.00s)", "    corpus_test.go:47: tree: 22247 files", "    --- FAIL: " + bwfjPendingBudget + "/a (9.00s)", "        " + p95,
				"FAIL\t" + bwfjModule + search + "\t9.1s", "src/harness: go test -run ^TestBudget: exit status 1; failing tests: " + bwfjPendingBudget},
		}
	}
	type fixture struct {
		fail           map[string][]string
		section, alone string
		diff, stage    []string
	}
	// add puts a line at the head of a failed gate's output.
	add := func(gate, l string) func(*fixture) {
		return func(f *fixture) { f.fail[gate] = append([]string{l}, f.fail[gate]...) }
	}
	inSection := func(old, new string) func(*fixture) {
		return func(f *fixture) { f.section = strings.Replace(f.section, old, new, 1) }
	}
	inAlone := func(old, new string) func(*fixture) {
		return func(f *fixture) { f.alone = strings.Replace(f.alone, old, new, 1) }
	}
	for _, c := range []struct {
		name string
		edit func(*fixture)
		want string
	}{
		{"all set aside", func(*fixture) {}, ""},
		{"another gate failed", func(f *fixture) { f.fail["vet"] = []string{"x"} }, "vet gate is never set aside"},
		{"a stale CoverageDebt entry", add("coverage", "x: 86.0%: remove its CoverageDebt entry"), "remove its CoverageDebt"},
		{"build failed", add("test", "FAIL\t"+bwfjModule+"src/harness/x [build failed]"), "names no failing test"},
		{"package timeout", add("test", "panic: test timed out after 30m0s"), "names no failing test"},
		{"a detail line without tests", func(f *fixture) { f.fail["test"][2] = "src/harness: go test ./...: exit status 1" }, "names no failing test"},
		{"a failure the gate does not list", add("test", "--- FAIL: TestOther (1.00s)"), "not in the gate's failing tests"},
		{"an unexplained failed package", add("test", "FAIL\t"+bwfjModule+"src/harness/x\t1.0s"), "a package of none"},
		{"no entry for the gate", inSection("`coverage`", "`self`"), "coverage: TestShows: the block has no entry"},
		{"failed alone", inSection(aside, ". Not set aside: failed alone."), "neither passed alone nor pending"},
		{"the stage's own file", func(f *fixture) { f.diff = []string{preview + "/preview_test.go"} }, "so the failure is its own"},
		{"another file of the package", func(f *fixture) { f.diff = []string{preview + "/preview.go"} }, ""},
		{"Stage 5.8's package", func(f *fixture) { f.stage = []string{preview + "/testdata/a.golden"} }, "which Stage 5.8 changed"},
		{"declared elsewhere", inSection("preview_test.go", "other_test.go"), "undeclared"},
		{"two passes alone", inAlone("--- PASS: TestShows (1.00s)\n", ""), "has 2 passes"},
		{"a skip alone", inAlone("PASS\n", "--- SKIP: TestShows (0.00s)\nPASS\n"), "alone run holds"},
		{"no ok line alone", inAlone("ok  \t", "??  \t"), "package result false"},
		{"alone on another commit", inAlone(bwfjFixtureCommit, "9999999"), "no \"commit: "},
		{"alone run cut off", inAlone("exit: 0\n", ""), "ends \"ok"},
		{"no alone run", inAlone("run: test TestShows", "run: self TestShows"), "no section"},
		{"budget error line", func(f *fixture) {
			f.fail["budget"] = slices.Insert(f.fail["budget"], 1, "    budget_test.go:90: search: access denied")
		}, "access denied"},
		{"budget without p95", func(f *fixture) { f.fail["budget"] = slices.Delete(f.fail["budget"], 3, 4) }, "no p95 line"},
		{"p95 line not quoted", inSection(p95, "p95"), "does not quote"},
	} {
		f := fixture{fail: fails(), section: section, alone: alone}
		c.edit(&f)
		rec := bwfjGateRecord("--keep-going", 1, bwfjGatesRun(f.fail)...)
		failed, err := bwfjFailedGates(rec)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		sum := sha256.Sum256([]byte(f.alone))
		r := bwfjReading{
			section: f.section + "SHA-256 `" + hex.EncodeToString(sum[:]) + "`", alone: f.alone, commit: bwfjFixtureCommit, diff: f.diff, stage: f.stage,
			declares: func(file, _ string) error {
				if path.Base(file) == "other_test.go" {
					return errors.New("undeclared")
				}
				return nil
			},
		}
		bwfjWant(t, c.name, r.setAside(rec, failed), c.want)
		if c.want == "" {
			r.section = f.section
			bwfjWant(t, c.name+", alone-run file not hashed", r.setAside(rec, failed), "SHA-256")
		}
	}
}

// A passed wsl run still needs its rehearsal: one that exited 1, one of another
// commit and an unsealed one each fail the step.
func TestBWFJRecordsQualifyNeedsTheRehearsalOfTheEvidenceCommit(t *testing.T) {
	const win, wsl, reh = "win-1a2b3c4-20261215T1000Z.txt", "wsl-1a2b3c4-20261215T1000Z.txt", "wsl-1a2b3c4-20261215T1000Z-rehearse.txt"
	passed := bwfjGateRecord("--keep-going", 0, bwfjGatesRun(nil)...)
	for _, c := range []struct{ name, win, rehearsal, want string }{
		{"passed", passed, bwfjRehearsal(bwfjFixtureCommit, 0), ""},
		{"rehearsal exit 1", passed, bwfjRehearsal(bwfjFixtureCommit, 1), "has exit 1, want 0"},
		{"rehearsal of another commit", passed, bwfjRehearsal("9999999999999999999999999999999999999999", 0), "does not name the final evidence commit"},
		{"rehearsal unsealed", passed, strings.TrimSuffix(bwfjRehearsal(bwfjFixtureCommit, 0), "\n"), "rehearse.txt"},
		{"dirty tree", strings.Replace(passed, "tree: clean", "tree: dirty", 1), bwfjRehearsal(bwfjFixtureCommit, 0), "has no \"tree: clean\" line"},
	} {
		p := &bwfjProof{
			pr: "999", evidence: bwfjFixtureCommit,
			records:    map[string]string{win: c.win, wsl: passed, reh: c.rehearsal},
			qualifying: map[string]string{"win": win, "wsl": wsl},
		}
		bwfjWant(t, c.name, p.recordsQualify("tree: clean"), c.want)
	}
}
