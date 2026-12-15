//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"regexp"
	"slices"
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

// bwjRecName is a lane record's name: lane, short commit, stamp.
var bwjRecName = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7,})-(\d{8}T\d{4}Z)\.txt$`)

type bwjProof struct {
	pr, squash, body, block string
	evidence                string
	notes                   []string
	records                 map[string]string // record name -> its text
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

// laneRecords reads, at the squash on main, every lane record of the final
// evidence commit; a rehearsal record is not a run.
func (p *bwjProof) laneRecords() error {
	out, err := bwjGit("ls-tree", "--name-only", p.squash, bwjRuns+"/")
	if err != nil {
		return err
	}
	p.records = map[string]string{}
	for _, path := range m5cnLines(out) {
		name := path[strings.LastIndex(path, "/")+1:]
		m := bwjRecName.FindStringSubmatch(name)
		if m == nil || !strings.HasPrefix(p.evidence, m[2]) {
			continue
		}
		text, err := bwjGit("show", p.squash+":"+path)
		if err != nil {
			return err
		}
		p.records[name] = text
	}
	if len(p.records) == 0 {
		return fmt.Errorf("main at %s holds no lane record of %s under %s", p.squash[:8], p.evidence[:8], bwjRuns)
	}
	return nil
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

// latestRuns picks each lane's latest complete run: the record with the
// latest stamp whose output ends with an exit line.
func (p *bwjProof) latestRuns() error {
	p.latest = map[string]string{}
	// One lane's names differ only in their stamps, so name order is run order.
	names := slices.Sorted(maps.Keys(p.records))
	for _, n := range names {
		if bwjExit(p.records[n]) >= 0 {
			p.latest[bwjRecName.FindStringSubmatch(n)[1]] = n
		}
	}
	for _, lane := range []string{"win", "wsl"} {
		if p.latest[lane] == "" {
			return fmt.Errorf("no complete %s run of %s is committed (records: %v)", lane, p.evidence[:8], names)
		}
	}
	return nil
}

// bwjExit is a record's gate exit, -1 when the run is not complete.
func bwjExit(rec string) int {
	ls := m5cnLines(rec)
	for i := len(ls) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(ls[i], "exit: "); ok {
			var n int
			if _, err := fmt.Sscan(v, &n); err == nil {
				return n
			}
		}
	}
	return -1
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
// commit and is clean with exit 0, or the P-59 block names it with P-33 or P-45.
func (p *bwjProof) runsPass(exit, tree string) error {
	for _, lane := range []string{"win", "wsl"} {
		name := p.latest[lane]
		rec := p.records[name]
		if !slices.Contains(m5cnLines(rec), "commit: "+p.evidence) {
			return fmt.Errorf("%s does not name the final evidence commit %s", name, p.evidence)
		}
		clean := slices.ContainsFunc(m5cnLines(rec), func(l string) bool { return strings.HasPrefix(l, tree) })
		if clean && fmt.Sprintf("exit: %d", bwjExit(rec)) == exit {
			fmt.Printf("    | %s: %s, %s\n", name, exit, tree)
			continue
		}
		accepted := slices.ContainsFunc(m5cnLines(p.block), func(l string) bool {
			return strings.Contains(l, name) && (strings.Contains(l, "P-33") || strings.Contains(l, "P-45"))
		})
		if !accepted {
			return fmt.Errorf("%s has exit %d (clean %v) and PR #%s's %q block does not accept it under P-33 or P-45", name, bwjExit(rec), clean, p.pr, bwjProofBlock)
		}
		fmt.Printf("    | %s: exit %d, accepted under P-33/P-45 by PR #%s\n", name, bwjExit(rec), p.pr)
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
