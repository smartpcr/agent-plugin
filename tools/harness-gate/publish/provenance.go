package publish

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// Commit is one commit after the DH-S-39 closure commit and the paths it changes.
type Commit struct {
	SHA   string
	Paths []string
}

// Provenance is the M4-C-12 check of the release job: the wheels the release carries
// are built from the release commit, and they may publish only if no commit after the
// DH-S-39 closure commit changed a wheel input (the Python client 37.3/37.4, the wheel
// tool 37.5 or the binary lookup 37.6; closure.S39Reopens) unless step 39.20 was rerun
// at or after that commit against a fresh acceptance wheel.
type Provenance struct {
	ClosureCommit string   // the commit the DH-S-39 status line cites ("closed at <sha>")
	After         []Commit // every commit after the earliest of ClosureCommit and WheelRuns up to the release commit, oldest first
	WheelRuns     []string // the commits of the step-39.20 rows of the DH-S-39 ClosureRecord
	// Blockers are why the DH-S-39 ClosureRecord does not close (closure.S39Close): an
	// unrun, failed or incomplete 39.20 rerun among them.
	Blockers []string
}

// sameCommit compares two commit IDs, either of which may be abbreviated (7+ hex).
func sameCommit(a, b string) bool {
	if len(a) < 7 || len(b) < 7 {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// Check returns nil when the wheels may publish; otherwise an error naming step 39.20
// and each commit that reopened it.
func (p Provenance) Check() error {
	if len(p.Blockers) > 0 {
		return fmt.Errorf("step %s: the DH-S-39 ClosureRecord does not close, so the acceptance wheel is not proven current (M4-C-12): %s", closure.S39WheelStep, strings.Join(p.Blockers, "; "))
	}
	if p.ClosureCommit == "" {
		return fmt.Errorf("step %s: DH-S-39 cites no closure commit, so the acceptance wheel cannot be shown current; the release waits for DH-S-39 to close (M4-C-12)", closure.S39WheelStep)
	}
	if len(p.WheelRuns) == 0 {
		return fmt.Errorf("step %s: the DH-S-39 ClosureRecord records no %s run commit (M4-C-12)", closure.S39WheelStep, closure.S39WheelStep)
	}
	// oldest is the position in After of the earliest 39.20 run; -1 when a run is at or
	// before the closure commit. Every lane must have rerun, so the earliest counts.
	oldest := len(p.After)
	for _, r := range p.WheelRuns {
		i := slices.IndexFunc(p.After, func(c Commit) bool { return sameCommit(c.SHA, r) })
		oldest = min(oldest, i)
	}
	var errs []error
	for i, c := range p.After {
		reopen := closure.S39Reopens(c.Paths)
		if len(reopen) == 0 || i <= oldest {
			continue
		}
		var by []string
		for _, path := range slices.Sorted(maps.Keys(reopen[0].By)) {
			by = append(by, fmt.Sprintf("%s (%s)", path, reopen[0].By[path]))
		}
		errs = append(errs, fmt.Errorf("commit %s changes %s", c.SHA, strings.Join(by, ", ")))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("step %s must be rerun: after the DH-S-39 closure commit %s, and after its last 39.20 run, %w; rerun DH-E-PYSDK-1..3 on both lanes against a fresh acceptance wheel and record their commit before publishing (M4-C-12)",
			closure.S39WheelStep, p.ClosureCommit, err)
	}
	return nil
}

// ReadProvenance builds the Provenance of the release commit release from the
// repository at root: the DH-S-39 record as committed at release (ReadRecordAt; never
// the working tree, so an uncommitted edit or another checkout's record cannot admit
// the release; its ClosureRecord must close, closure.S39Close, so every 39.20 row
// passed on a real run), its closure commit and 39.20 run commits, and every commit
// from the earliest of them up to release, each with the paths it changes (a merge
// lists what it brings in over its first parent). A closure or run commit that
// release does not descend from is an error.
func ReadProvenance(root, release string) (Provenance, error) {
	rec, err := ReadRecordAt(root, release, acceptance.S39Stage, closure.S39ClosureHeading)
	if err != nil {
		return Provenance{}, fmt.Errorf("step %s: %w", closure.S39WheelStep, err)
	}
	var p Provenance
	if refusal, blockers := closure.S39Close(rec); refusal != "" {
		p.Blockers = append([]string{refusal}, blockers...)
		return p, nil
	}
	if at, ok := strings.CutPrefix(rec.StatusValue, "closed at "); ok {
		p.ClosureCommit = strings.TrimSpace(at)
	}
	if p.WheelRuns = closure.S39WheelCommits(rec); p.ClosureCommit == "" || len(p.WheelRuns) == 0 {
		return p, nil // Check refuses
	}
	p.After, err = commitsSince(root, release, append([]string{p.ClosureCommit}, p.WheelRuns...))
	return p, err
}

// Story is the story whose records the release reads.
const Story = "harness:DSH-M4"

// ReadRecordAt parses the stage record of Story as committed at commit in the
// repository at root (git show <commit>:<path>), with the extra headings.
func ReadRecordAt(root, commit, stage string, headings ...string) (*closure.Record, error) {
	rel := closure.RecordPath(Story, stage)
	text, err := git(root, "show", commit+":"+rel)
	if err != nil {
		return nil, fmt.Errorf("%s is not committed at %s: %w", rel, commit, err)
	}
	return closure.ParseDocument(rel, strings.NewReader(text), headings...)
}

func git(root string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// commitsSince lists, oldest first, every commit after the earliest of from up to
// release; each of from must be an ancestor of release.
func commitsSince(root, release string, from []string) ([]Commit, error) {
	for _, c := range from {
		if _, err := git(root, "merge-base", "--is-ancestor", c, release); err != nil {
			return nil, fmt.Errorf("step %s: commit %s is not in the history of the release commit %s, so the changes since it cannot be measured (M4-C-12): %w", closure.S39WheelStep, c, release, err)
		}
	}
	base, err := git(root, append([]string{"merge-base", "--octopus"}, from...)...)
	if err != nil {
		return nil, err
	}
	out, err := git(root, "log", "--reverse", "--format=%x00%H", "--name-only", "--no-renames",
		"--diff-merges=first-parent", strings.TrimSpace(base)+".."+release, "--")
	if err != nil {
		return nil, err
	}
	var commits []Commit
	for _, chunk := range strings.Split(out, "\x00")[1:] {
		var c Commit
		for _, l := range strings.Split(chunk, "\n") {
			if l = strings.TrimSpace(l); l == "" {
				continue
			} else if c.SHA == "" {
				c.SHA = l
			} else {
				c.Paths = append(c.Paths, l)
			}
		}
		commits = append(commits, c)
	}
	return commits, nil
}
