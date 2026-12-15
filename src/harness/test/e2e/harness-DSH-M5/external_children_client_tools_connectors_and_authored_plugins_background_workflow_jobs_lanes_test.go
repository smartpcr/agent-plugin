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
)

// The repo-files scenario of the Stage 5.8 suite, "Integrated notes pass the
// inventory on both lanes" (P-59): Stage 5.8 merged as cf710b3c (#709)
// without main's persisted.notes lines and without a two-lane proof, so the
// scenario reads Stage 5.11 "Background Workflow Jobs Lane Proof": its merged
// PR, the final evidence commit its "Stage 5.8 lane proof (P-59)" block names,
// persisted.notes at that commit and the P-1 lane records committed on main.
// Until Stage 5.11 merges, the first step fails with fail (preflight: ...).

const (
	bwjRepo        = "smartpcr/agent-plugin"
	bwjProofBranch = "ws/harness-DSH-M5/phase-external-children-client-tools-connectors-and-authored-plugins-stage-background-workflow-jobs-lane-proof"
	bwjNotesPath   = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	bwjRuns        = "docs/stories/harness-DSH-M1/evidence/runs"
	bwjProofBlock  = "Stage 5.8 lane proof (P-59)"
	// bwjAllevents ends the package's path in both forms a record prints it.
	bwjAllevents = "internal/session/store/allevents"
)

// bwjMainNotes are main's five lines P-56 keeps after schedule/seen 0->1, by
// their type, version and hash prefix; bwjRunStart is Stage 5.8's own line.
var bwjMainNotes = []string{
	"subagent/started 1->1 sha256:4c62226a",
	"subagent/started 1->1 sha256:362eb8eb",
	"approval/asked 2->2 sha256:c4742aca",
	"grant/created 1->1 sha256:567af466",
	"browser/state 0->1 sha256:9304a1a9",
}

const bwjRunStart = "workflow/run-start 1->1 sha256:32cb1c65"

// bwjSha is a commit id as a PR description writes it.
var bwjSha = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)

type bwjProof struct {
	pr, squash, body, block string
	evidence                string
	notes                   []string
	records                 map[string]string // record name -> its bytes
	latest                  map[string]string // lane -> name of its latest complete run
}

// bwjExec runs name in dir within two minutes and returns its combined output.
func bwjExec(dir, name string, args ...string) (string, int, error) {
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

// bwjGit runs git in this checkout (the test's working directory).
func bwjGit(args ...string) (string, error) {
	out, code, err := bwjExec("", "git", args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(out))
	}
	return out, err
}

// proofPR finds Stage 5.11's merged PR by its branch, its squash on
// origin/main and the final evidence commit its P-59 block names.
func (p *bwjProof) proofPR(title string) error {
	if out, code, err := bwjExec("", "gh", "auth", "status"); err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: gh): gh is not signed in: %v %s", err, out)
	}
	out, code, err := bwjExec("", "gh", "pr", "list", "--repo", bwjRepo, "--head", bwjProofBranch, "--state", "all",
		"--json", "number,state,body,mergeCommit")
	if err != nil || code != 0 {
		return fmt.Errorf("gh pr list --head %s: %v %s", bwjProofBranch, err, out)
	}
	var prs []struct {
		Number      int
		State, Body string
		MergeCommit *struct{ Oid string }
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return err
	}
	var seen []string
	for _, pr := range prs {
		seen = append(seen, fmt.Sprintf("#%d %s", pr.Number, pr.State))
		if pr.State == "MERGED" && pr.MergeCommit != nil {
			p.pr, p.squash, p.body = fmt.Sprint(pr.Number), pr.MergeCommit.Oid, strings.ReplaceAll(pr.Body, "\r\n", "\n")
		}
	}
	if p.pr == "" {
		return fmt.Errorf("fail (preflight: Stage 5.11 PR): %q (P-59) has no merged PR from %s (PRs: %v); this scenario reads that PR's final evidence commit and lane records, so it waits until Stage 5.11 merges",
			title, bwjProofBranch, seen)
	}
	if _, err := bwjGit("fetch", "-q", "origin", "main", "pull/"+p.pr+"/head"); err != nil {
		return err
	}
	if _, err := bwjGit("merge-base", "--is-ancestor", p.squash, "origin/main"); err != nil {
		return fmt.Errorf("PR #%s's squash %s is not on origin/main: %w", p.pr, p.squash, err)
	}
	p.block = bwjBlock(p.body, bwjProofBlock)
	if p.block == "" {
		return fmt.Errorf("PR #%s's description has no %q block", p.pr, bwjProofBlock)
	}
	for _, l := range m5cnLines(p.block) {
		sha := bwjEvidenceSha(l)
		if sha == "" {
			continue
		}
		full, err := bwjGit("rev-parse", "--verify", sha+"^{commit}")
		if err != nil {
			return fmt.Errorf("the final evidence commit %s of PR #%s: %w", sha, p.pr, err)
		}
		p.evidence = strings.TrimSpace(full)
		fmt.Printf("    | Stage 5.11 PR #%s, squash %s, final evidence commit %s\n", p.pr, p.squash[:8], p.evidence[:8])
		return nil
	}
	return fmt.Errorf("PR #%s's %q block names no final evidence commit:\n%s", p.pr, bwjProofBlock, p.block)
}

// bwjEvidenceSha is the commit a line names as the final evidence commit: the
// first sha after the phrase, else the last one before it, so the #709 and #706
// commits the line may also name are not taken for it.
func bwjEvidenceSha(line string) string {
	const phrase = "final evidence commit"
	i := strings.Index(strings.ToLower(line), phrase)
	if i < 0 {
		return ""
	}
	if sha := bwjSha.FindString(line[i+len(phrase):]); sha != "" {
		return sha
	}
	before := bwjSha.FindAllString(line[:i], -1)
	if len(before) == 0 {
		return ""
	}
	return before[len(before)-1]
}

// bwjBlock is the body's section whose heading starts with title.
func bwjBlock(body, title string) string {
	var b []string
	in := false
	for _, l := range m5cnLines(body) {
		if strings.HasPrefix(l, "#") {
			in = strings.Contains(l, title)
		}
		if in {
			b = append(b, l)
		}
	}
	return strings.Join(b, "\n")
}

func (p *bwjProof) holds(a, b string) error {
	for _, c := range []string{a, b} {
		if _, err := bwjGit("merge-base", "--is-ancestor", c, p.evidence); err != nil {
			return fmt.Errorf("the final evidence commit %s does not hold %s", p.evidence[:8], c)
		}
	}
	return nil
}

// laneRecords reads, at the squash on main, the gate and rehearsal records of
// the final evidence commit.
func (p *bwjProof) laneRecords() error {
	var err error
	if p.records, err = bwjRecordsAt(p.squash, p.evidence); err != nil {
		return err
	}
	if len(p.records) == 0 {
		return fmt.Errorf("main at %s holds no lane record of %s under %s", p.squash[:8], p.evidence[:8], bwjRuns)
	}
	return nil
}

// bwjRecordsAt reads, at rev, the gate and rehearsal records of commit directly
// under the runs directory (runs/interrupted/ holds no run that counts), byte for
// byte so their seals can be checked. --full-tree reads the path from the
// repository root, not from the test's package directory.
func bwjRecordsAt(rev, commit string) (map[string]string, error) {
	out, err := bwjGit("ls-tree", "--full-tree", "--name-only", rev, bwjRuns+"/")
	if err != nil {
		return nil, err
	}
	recs := map[string]string{}
	for _, path := range m5cnLines(out) {
		name := path[strings.LastIndex(path, "/")+1:]
		m := bwjFileName.FindStringSubmatch(name)
		if m == nil || !strings.HasPrefix(commit, m[2]) {
			continue
		}
		cmd := exec.Command("git", "cat-file", "blob", rev+":"+path)
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git cat-file blob %s:%s: %w", rev, path, err)
		}
		recs[name] = string(b)
	}
	return recs, nil
}

// bwjFileName is a gate record's or a rehearsal record's name.
var bwjFileName = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7,})-(\d{8}T\d{4}Z)(-rehearse)?\.txt$`)

// The trailers before a record's sha256: line (tools/harness-gate evidence.go
// and lanes/wsl.sh).
var (
	bwjGateTail     = []string{"--- end of output ---", "ended: ", "exit: "}
	bwjRehearseTail = []string{"exit: ", "ended: "}
)

// bwjTrailer returns the exit of a sealed record: its last line is
// "sha256: <hex>", the SHA-256 of every byte before it, and the lines before
// that start with tail. Anything else is an interrupted record: -1 and why.
func bwjTrailer(rec string, tail []string) (int, error) {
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

// bwjLatestRuns picks, per lane, the gate record of the latest complete run of
// commit (P-33's terms): its gate record is sealed and, for wsl, so is the
// rehearsal record of the same stamp. Each later run it passes over is named in
// skipped with the reason.
func bwjLatestRuns(recs map[string]string, commit string) (latest map[string]string, skipped []string) {
	latest = map[string]string{}
	// One lane's names differ only in their stamps, so name order is run order.
	for _, n := range slices.Sorted(maps.Keys(recs)) {
		m := bwjFileName.FindStringSubmatch(n)
		if m == nil || m[4] != "" || !strings.HasPrefix(commit, m[2]) {
			continue
		}
		_, err := bwjTrailer(recs[n], bwjGateTail)
		if err == nil && m[1] == "wsl" {
			reh, ok := recs[strings.TrimSuffix(n, ".txt")+"-rehearse.txt"]
			if !ok {
				err = errors.New("its rehearsal record is missing")
			} else if _, rerr := bwjTrailer(reh, bwjRehearseTail); rerr != nil {
				err = fmt.Errorf("its rehearsal record: %w", rerr)
			}
		}
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s: interrupted: %v", n, err))
			continue
		}
		latest[m[1]] = n
	}
	return latest, skipped
}

func (p *bwjProof) readNotes() error {
	var err error
	p.notes, err = bwjNotesAt(p.evidence)
	return err
}

func bwjNotesAt(rev string) ([]string, error) {
	out, err := bwjGit("show", rev+":"+bwjNotesPath)
	return m5cnLines(out), err
}

// latestRuns picks each lane's latest complete run of the final evidence commit.
func (p *bwjProof) latestRuns() error {
	var skipped []string
	p.latest, skipped = bwjLatestRuns(p.records, p.evidence)
	for _, s := range skipped {
		fmt.Printf("    | %s\n", s)
	}
	for _, lane := range []string{"win", "wsl"} {
		if p.latest[lane] == "" {
			return fmt.Errorf("no complete %s run of %s is committed (records: %v)", lane, p.evidence[:8], slices.Sorted(maps.Keys(p.records)))
		}
	}
	return nil
}

// bwjExit is a gate record's exit, -1 when the record is not sealed.
func bwjExit(rec string) int {
	n, _ := bwjTrailer(rec, bwjGateTail)
	return n
}

// bwjCheckNotes checks that after schedule/seen 0->1 the notes hold main's
// five lines in order, each as it reads in want (the file at 4894a60b), and
// then Stage 5.8's run-start line.
func bwjCheckNotes(notes, want []string) error {
	at := slices.IndexFunc(notes, func(l string) bool { return strings.HasPrefix(l, "schedule/seen 0->1 ") })
	if at < 0 {
		return errors.New("persisted.notes has no schedule/seen 0->1 line")
	}
	for i, prefix := range append(slices.Clone(bwjMainNotes), bwjRunStart) {
		n := at + 1 + i
		if n >= len(notes) || !strings.HasPrefix(notes[n], prefix) {
			got := "the end of the file"
			if n < len(notes) {
				got = fmt.Sprintf("%.60q", notes[n])
			}
			return fmt.Errorf("line %d of persisted.notes is %s, want the line %s", n+1, got, prefix)
		}
		if i == len(bwjMainNotes) {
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

func (p *bwjProof) notesHold(ref string) error {
	want, err := bwjNotesAt(ref)
	if err != nil {
		return err
	}
	return bwjCheckNotes(p.notes, want)
}

// runsPass checks each lane's latest complete run: it names the final evidence
// commit on a clean tree and exits 0, or the P-59 block accepts it under P-33 or
// P-45 and the record bears that out (bwjAccepted).
func (p *bwjProof) runsPass(exit, tree string) error {
	var diff []string
	for _, lane := range []string{"win", "wsl"} {
		name := p.latest[lane]
		rec := p.records[name]
		if !slices.Contains(m5cnLines(rec), "commit: "+p.evidence) {
			return fmt.Errorf("%s does not name the final evidence commit %s", name, p.evidence)
		}
		if !slices.ContainsFunc(m5cnLines(rec), func(l string) bool { return strings.HasPrefix(l, tree) }) {
			return fmt.Errorf("%s has no %q line", name, tree)
		}
		if fmt.Sprintf("exit: %d", bwjExit(rec)) == exit {
			fmt.Printf("    | %s: %s, %s\n", name, exit, tree)
			continue
		}
		if diff == nil {
			var err error
			if diff, err = p.stageDiff(); err != nil {
				return err
			}
		}
		if err := bwjAccepted(p.block, name, p.records, diff); err != nil {
			return fmt.Errorf("%s has exit %d and is not accepted by PR #%s: %w", name, bwjExit(rec), p.pr, err)
		}
		fmt.Printf("    | %s: exit %d, accepted by PR #%s's %q block\n", name, bwjExit(rec), p.pr, bwjProofBlock)
	}
	return nil
}

// stageDiff lists the files the final evidence commit changes against main as
// the PR merged into it: git diff --name-only $(git merge-base <squash>^1 <evidence>) <evidence>.
func (p *bwjProof) stageDiff() ([]string, error) {
	base, err := bwjGit("merge-base", p.squash+"^1", p.evidence)
	if err != nil {
		return nil, err
	}
	out, err := bwjGit("diff", "--name-only", strings.TrimSpace(base), p.evidence)
	if err != nil {
		return nil, err
	}
	return append([]string{}, m5cnLines(out)...), nil
}

var (
	bwjAcceptLine = regexp.MustCompile(`\baccepted under P-(33|45)\b`)
	bwjKeepGoing  = regexp.MustCompile(`^harness-gate: --keep-going: ran (\d+) of (\d+) gates, failed 1: test$`)
	bwjPkgFail    = regexp.MustCompile(`^FAIL\t(\S+)\t`)
	bwjBuildFail  = regexp.MustCompile(`^FAIL\t\S+ \[(build|setup) failed\]`)
)

// bwjAccepted is nil when the P-59 block accepts gate record name under P-33
// or P-45 and the record bears it out:
//   - a line of the block names the record and says "accepted under P-33" or
//     "accepted under P-45", and not "not accepted";
//   - only the test gate failed: the last output line is "harness-gate: FAILED at
//     gate test", and a --keep-going run ran every gate and failed only test
//     (P-33 (2) (i), P-45 (2) (a));
//   - the test gate has at least one failed package, no build or setup failure
//     and no package timeout (P-33 (2) (ii), P-45 (2) (c));
//   - no failed package's directory directly holds a file of diff, its .go files
//     or its testdata/ (P-33 (2) (iii));
//   - a wsl run's rehearsal record exited 0.
//
// The same-commit reruns P-33 asks for and P-45 (2) (d)'s three passes alone are
// not in the record; the block's acceptance line stands for them.
func bwjAccepted(block, name string, recs map[string]string, diff []string) error {
	if !slices.ContainsFunc(m5cnLines(block), func(l string) bool {
		return strings.Contains(l, name) && bwjAcceptLine.MatchString(l) && !strings.Contains(strings.ToLower(l), "not accepted")
	}) {
		return fmt.Errorf("no line of the %q block names %s as accepted under P-33 or P-45", bwjProofBlock, name)
	}
	rec := recs[name]
	out := m5cnOutput(rec)
	if len(out) == 0 || out[len(out)-1] != "harness-gate: FAILED at gate test" {
		return errors.New("its output does not end with \"harness-gate: FAILED at gate test\"; only a test gate failure can be accepted")
	}
	if slices.ContainsFunc(m5cnLines(rec), func(l string) bool { return strings.HasPrefix(l, "command: ") && strings.Contains(l, "--keep-going") }) {
		m := []string(nil)
		if len(out) > 1 {
			m = bwjKeepGoing.FindStringSubmatch(out[len(out)-2])
		}
		if m == nil || m[1] != m[2] {
			return errors.New("its --keep-going run did not run every gate with test the only failure")
		}
	}
	var failed []string
	for _, l := range m5cnGate(out, "test") {
		switch {
		case bwjBuildFail.MatchString(l):
			return fmt.Errorf("its test gate has a build or setup failure: %q", l)
		case strings.HasPrefix(l, "panic: test timed out"):
			return fmt.Errorf("its test gate has a package timeout: %q", l)
		}
		if m := bwjPkgFail.FindStringSubmatch(l); m != nil {
			failed = append(failed, strings.TrimPrefix(m[1], "github.com/smartpcr/agent-plugin/"))
		}
	}
	if len(failed) == 0 {
		return errors.New("its test gate has no failed package result")
	}
	for _, dir := range failed {
		if i := slices.IndexFunc(diff, func(f string) bool {
			return path.Dir(f) == dir || strings.HasPrefix(f, dir+"/testdata/")
		}); i >= 0 {
			return fmt.Errorf("failed package %s holds %s, which the stage changes", dir, diff[i])
		}
	}
	if strings.HasPrefix(name, "wsl-") {
		reh := recs[strings.TrimSuffix(name, ".txt")+"-rehearse.txt"]
		if n, err := bwjTrailer(reh, bwjRehearseTail); err != nil || n != 0 {
			return fmt.Errorf("its rehearsal record has exit %d (%v), want 0", n, err)
		}
	}
	return nil
}

// inventoryPassed checks that each lane's test gate ran the allevents package
// ok and reports no failure of it or of TestInventory.
func (p *bwjProof) inventoryPassed(gate string) error {
	for _, lane := range []string{"win", "wsl"} {
		name := p.latest[lane]
		lines := m5cnGate(m5cnOutput(p.records[name]), gate)
		if len(lines) == 0 {
			return fmt.Errorf("%s has no %s gate", name, gate)
		}
		ok := false
		for _, l := range lines {
			if strings.Contains(l, "FAIL: TestInventory") || (strings.HasPrefix(l, "FAIL") && strings.Contains(l, bwjAllevents)) {
				return fmt.Errorf("%s's %s gate holds %q", name, gate, l)
			}
			ok = ok || (strings.HasPrefix(l, "ok") && strings.Contains(l, bwjAllevents))
		}
		if !ok {
			return fmt.Errorf("%s's %s gate has no ok line for %s", name, gate, bwjAllevents)
		}
	}
	return nil
}

// The notes check accepts 4894a60b, which restored main's five lines before
// the run-start line, and refuses Stage 5.8's squash cf710b3c, which merged
// without them (P-59); both commits are on main.
func TestBWJNotesCheckRefusesTheSquashWithoutMainsLines(t *testing.T) {
	want, err := bwjNotesAt("4894a60b")
	if err != nil {
		t.Fatal(err)
	}
	if err := bwjCheckNotes(want, want); err != nil {
		t.Fatalf("4894a60b: %v", err)
	}
	squash, err := bwjNotesAt("cf710b3c")
	if err != nil {
		t.Fatal(err)
	}
	if err := bwjCheckNotes(squash, want); err == nil {
		t.Fatal("cf710b3c, which lacks main's lines, passed the notes check")
	}
	reworded := slices.Clone(want)
	i := slices.IndexFunc(reworded, func(l string) bool { return strings.HasPrefix(l, bwjMainNotes[2]) })
	reworded[i] += " (reworded)"
	if err := bwjCheckNotes(reworded, want); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("a reworded approval/asked line: %v, want a difference from 4894a60b", err)
	}
}

// The P-59 block names #709's cf710b3c and #706's 4894a60b too; the final
// evidence commit is the sha the phrase names, not the first on its line.
func TestBWJEvidenceShaIsTheOneThePhraseNames(t *testing.T) {
	for line, want := range map[string]string{
		"- #709 `cf710b3c` and #706 `4894a60b` are held by the final evidence commit `1a2b3c4d`": "1a2b3c4d",
		"- Final evidence commit: 1a2b3c4d5e6f (holds cf710b3c)":                                 "1a2b3c4d5e6f",
		"- `1a2b3c4d`, Forge's merge of main, is the final evidence commit":                      "1a2b3c4d",
		"- #709 merged as `cf710b3c`":                                                            "",
	} {
		if got := bwjEvidenceSha(line); got != want {
			t.Errorf("bwjEvidenceSha(%q) = %q, want %q", line, got, want)
		}
	}
}

// The records are read from the repository root though the test runs in its
// package directory: at main's 6b3145cc, f64afd2's three committed records (a
// win run and a wsl run with its rehearsal, both exit 1) are found, sealed and
// picked; the wsl run failed at coverage, so no block can accept it.
func TestBWJRecordsAtReadsTheCommittedRuns(t *testing.T) {
	const commit = "f64afd2dd97280c76fcdb908e5e1d0219eb02250"
	recs, err := bwjRecordsAt("6b3145cc", commit)
	if err != nil {
		t.Fatal(err)
	}
	win, wsl := "win-f64afd2-20261206T1318Z.txt", "wsl-f64afd2-20261206T1412Z.txt"
	if got, want := slices.Sorted(maps.Keys(recs)), []string{win, "wsl-f64afd2-20261206T1412Z-rehearse.txt", wsl}; !slices.Equal(got, want) {
		t.Fatalf("records %v, want %v", got, want)
	}
	latest, skipped := bwjLatestRuns(recs, commit)
	if latest["win"] != win || latest["wsl"] != wsl || len(skipped) != 0 {
		t.Fatalf("latest %v, skipped %v", latest, skipped)
	}
	if bwjExit(recs[win]) != 1 || bwjExit(recs[wsl]) != 1 {
		t.Fatalf("exits %d and %d, want 1 and 1", bwjExit(recs[win]), bwjExit(recs[wsl]))
	}
	block := "## Stage 5.8 lane proof (P-59)\n- `" + wsl + "`: exit 1, accepted under P-45"
	if err := bwjAccepted(block, wsl, recs, nil); err == nil || !strings.Contains(err.Error(), "only a test gate failure") {
		t.Fatalf("a run failed at coverage: %v, want a refusal", err)
	}
}

const bwjFixtureCommit = "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"

// bwjSealed seals body as the gate and wsl.sh write their records.
func bwjSealed(body string) string {
	sum := sha256.Sum256([]byte(body))
	return body + "sha256: " + hex.EncodeToString(sum[:]) + "\n"
}

// bwjGateRecord is a sealed gate record of bwjFixtureCommit.
func bwjGateRecord(command string, exit int, output ...string) string {
	return bwjSealed("harness-gate evidence record\ncommit: " + bwjFixtureCommit +
		"\ntree: clean (git status --porcelain --untracked-files=all is empty)\ncommand: harness-gate --root ../.. " + command +
		"\n--- output ---\n" + strings.Join(output, "\n") + "\n--- end of output ---\nended: 2026-12-15T00:00:00Z\n" +
		fmt.Sprintf("exit: %d\n", exit))
}

func bwjRehearsal(exit int) string {
	return bwjSealed(fmt.Sprintf("rehearse: 6 binaries, nothing published\nexit: %d\nended: 2026-12-15T00:00:00Z\n", exit))
}

// A run counts only when its records are sealed: an unsealed record, an exit
// line inside the output, a broken seal and a wsl run without its sealed
// rehearsal are interrupted, and the latest complete run is picked past them.
func TestBWJLatestRunIsTheLatestSealedRun(t *testing.T) {
	ok := bwjGateRecord("--evidence x", 0, "harness-gate: PASSED all 14 gates")
	unsealed := strings.TrimSuffix(ok, ok[strings.LastIndex(ok, "sha256: "):])
	embedded := bwjSealed("harness-gate evidence record\ncommit: " + bwjFixtureCommit + "\n--- output ---\nexit: 0\n")
	tampered := strings.Replace(ok, "PASSED all 14", "PASSED all 13", 1)
	for name, rec := range map[string]string{"unsealed": unsealed, "embedded exit": embedded, "tampered": tampered} {
		if n, err := bwjTrailer(rec, bwjGateTail); err == nil || n != -1 {
			t.Errorf("%s record: exit %d, %v; want an interrupted record", name, n, err)
		}
	}
	recs := map[string]string{
		"win-1a2b3c4-20261215T1000Z.txt":          bwjGateRecord("--evidence x", 1, "harness-gate: FAILED at gate test"),
		"win-1a2b3c4-20261215T1100Z.txt":          ok,
		"win-1a2b3c4-20261215T1200Z.txt":          unsealed,
		"win-1a2b3c4-20261215T1300Z.txt":          embedded,
		"win-1a2b3c4-20261215T1400Z.txt":          tampered,
		"win-9999999-20261215T1500Z.txt":          ok,
		"wsl-1a2b3c4-20261215T1000Z.txt":          ok,
		"wsl-1a2b3c4-20261215T1000Z-rehearse.txt": bwjRehearsal(0),
		"wsl-1a2b3c4-20261215T1100Z.txt":          ok,
		"wsl-1a2b3c4-20261215T1200Z.txt":          ok,
		"wsl-1a2b3c4-20261215T1200Z-rehearse.txt": strings.TrimSuffix(bwjRehearsal(0), "\n"),
	}
	latest, skipped := bwjLatestRuns(recs, bwjFixtureCommit)
	if latest["win"] != "win-1a2b3c4-20261215T1100Z.txt" || latest["wsl"] != "wsl-1a2b3c4-20261215T1000Z.txt" {
		t.Errorf("latest %v", latest)
	}
	if len(skipped) != 5 {
		t.Errorf("skipped %d runs, want 5 interrupted: %v", len(skipped), skipped)
	}
}

// Naming a record with P-33 or P-45 is not acceptance: the block must say it
// is accepted, and the record must show only a test gate failure outside the
// diff, with no build failure or timeout and, for wsl, a passing rehearsal.
func TestBWJAcceptanceNeedsTheRecordToBearItOut(t *testing.T) {
	const win, wsl = "win-1a2b3c4-20261215T1000Z.txt", "wsl-1a2b3c4-20261215T1000Z.txt"
	testGate := func(lines ...string) []string {
		return append(append([]string{"harness-gate: gate 5/14 test"}, lines...), "FAIL", "harness-gate: FAIL test (1m0s)")
	}
	failedTest := func(extra ...string) []string {
		out := testGate(append([]string{"--- FAIL: TestShowsTheFile (1.00s)", "FAIL", "FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/ui/preview\t5.1s"}, extra...)...)
		return append(out, "harness-gate: --keep-going: ran 14 of 14 gates, failed 1: test", "harness-gate: FAILED at gate test")
	}
	accepted := "## Stage 5.8 lane proof (P-59)\n- `" + win + "`: exit 1, accepted under P-45 (TestShowsTheFile passed 3 of 3 alone)\n- `" + wsl + "`: exit 1, accepted under P-33"
	good := bwjGateRecord("--keep-going --evidence x", 1, failedTest()...)
	for _, c := range []struct {
		name, block, rec, rehearsal string
		diff                        []string
		want                        string
	}{
		{"accepted", accepted, good, "", []string{"docs/stories/harness-DSH-M5/evidence/DH-S-52.md"}, ""},
		{"wsl accepted", accepted, good, bwjRehearsal(0), nil, ""},
		{"named with P-45, not accepted", "## Stage 5.8 lane proof (P-59)\n- `" + win + "`: exit 1, see P-45", good, "", nil, "names"},
		{"not accepted under P-33", "## Stage 5.8 lane proof (P-59)\n- `" + win + "`: exit 1, not accepted under P-33", good, "", nil, "names"},
		{"another record accepted", accepted, good, "", nil, "names"},
		{"failed at coverage", accepted, bwjGateRecord("--keep-going --evidence x", 1, "harness-gate: --keep-going: ran 14 of 14 gates, failed 1: coverage", "harness-gate: FAILED at gate coverage"), "", nil, "only a test gate"},
		{"two gates failed", accepted, bwjGateRecord("--keep-going --evidence x", 1, append(failedTest()[:len(failedTest())-2], "harness-gate: --keep-going: ran 14 of 14 gates, failed 2: test budget", "harness-gate: FAILED at gate test")...), "", nil, "every gate"},
		{"build failed", accepted, bwjGateRecord("--keep-going --evidence x", 1, failedTest("FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/x [build failed]")...), "", nil, "build or setup"},
		{"timeout", accepted, bwjGateRecord("--keep-going --evidence x", 1, failedTest("panic: test timed out after 30m0s")...), "", nil, "timeout"},
		{"failed package in the diff", accepted, good, "", []string{"src/harness/internal/ui/preview/preview.go"}, "which the stage changes"},
		{"failed package testdata in the diff", accepted, good, "", []string{"src/harness/internal/ui/preview/testdata/a.golden"}, "which the stage changes"},
		{"wsl rehearsal failed", accepted, good, bwjRehearsal(1), nil, "rehearsal"},
	} {
		name := win
		if c.rehearsal != "" {
			name = wsl
		}
		if c.name == "another record accepted" {
			name = "win-1a2b3c4-20261215T1100Z.txt"
		}
		recs := map[string]string{name: c.rec, strings.TrimSuffix(name, ".txt") + "-rehearse.txt": c.rehearsal}
		err := bwjAccepted(c.block, name, recs, c.diff)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
