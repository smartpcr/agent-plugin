package closure

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The DH-S-39 ClosureRecord (harness:DSH-M4 implementation-plan Stage 7.5; tech-spec
// M4-DOD-3, M4-C-12; architecture.md ClosureRecord). The record
// docs/stories/harness-DSH-M4/evidence/DH-S-39.md holds it under the same heading and
// columns as DH-S-32's:
//
//	## ClosureRecord
//	| Scenario | Step | OS | Credential | Run id | Commit | Result |
//
// one row per acceptance.S39Rows row (a Linux half on the WSL lane, a Windows half on
// the Windows lane), plus one macOS row per scenario acceptance.S39Scenarios gives a
// macOS half or runs on macOS only, which reads only ResultMacOSReturnStage and is
// excluded (D-2, M4-C-3). DH-S-39 is closed only when every required row reads pass
// from a real run; a failed, preflight-failed or unrun required row keeps it open
// (M4-DOD-3). Once closed, a later commit that changes the Python client (37.3,
// 37.4), the wheel tool (37.5) or the binary lookup (37.6) reopens step 39.20
// (M4-C-12; S39Reopens).

// S39ClosureHeading is the heading of the DH-S-39 ClosureRecord table.
const S39ClosureHeading = S32ClosureHeading

// S39ClosureColumns are the columns the DH-S-39 ClosureRecord table needs.
var S39ClosureColumns = S32ClosureColumns

// s39OS is the OS a DH-S-39 row runs on: Windows for the Windows lane, Linux for
// the WSL lane.
func s39OS(r acceptance.AcceptanceRow) string { return s32OS(r) }

// S39Ready returns every blocker of the DH-S-39 ClosureRecord in rec: none exactly
// when each required row (acceptance.S39Rows) has one row that passed on a real run,
// with its run id and commit, and every macOS row reads ResultMacOSReturnStage. It
// never reads the status line.
func S39Ready(rec *Record) []string {
	return scenarioClosureReady(rec, acceptance.S39Stage, "acceptance.S39Scenarios", acceptance.S39Scenarios)
}

// scenarioClosureReady returns every blocker of the ClosureRecord of stage in rec,
// whose rows are the halves of scenarios (named catalogue in a blocker): none
// exactly when each required half has one row that passed on a real run, with its
// run id and commit, and every macOS row of a scenario with a macOS half reads
// ResultMacOSReturnStage. DH-S-39 and DH-S-48 close on it.
func scenarioClosureReady(rec *Record, stage, catalogue string, scenarios []acceptance.S39Scenario) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	t := rec.Extra[S39ClosureHeading]
	if t == nil || !t.Present {
		required := 0
		for _, s := range scenarios {
			required += len(s.Rows())
		}
		return []string{fmt.Sprintf("no %q section: %s closes only on its ClosureRecord of the %d required rows (M4-DOD-3)", S39ClosureHeading, stage, required)}
	}
	for _, c := range S39ClosureColumns {
		if !t.Has(c) {
			add("%s has no %q column", S39ClosureHeading, c)
		}
	}
	scenarioOf := func(id string) (acceptance.S39Scenario, bool) {
		i := slices.IndexFunc(scenarios, func(s acceptance.S39Scenario) bool { return s.ID == id })
		if i < 0 {
			return acceptance.S39Scenario{}, false
		}
		return scenarios[i], true
	}
	type key struct{ id, os string }
	seen := map[key]int{}
	for _, r := range t.Rows {
		id, os, result := r.Get("scenario"), normalOS(r.Get("os")), r.Get("result")
		name := fmt.Sprintf("%s [%s] (line %d)", id, r.Get("os"), r.Line)
		s, known := scenarioOf(id)
		if !known {
			add("%s: not a %s row (%s)", name, stage, catalogue)
			continue
		}
		k := key{id, os}
		if seen[k]++; seen[k] == 2 {
			add("%s: %s on %s has a second row; each required row has one result", name, id, os)
		}
		out = append(out, stepBlockers(name, s, r)...)
		if os == "macos" {
			if !s.MacOS {
				add("%s: %s has no macOS row in %s", name, id, stage)
			} else if !strings.EqualFold(result, ResultMacOSReturnStage) {
				add("%s: a macOS row reads %q; it is recorded %q, never pass or skip (D-2, INV-15)", name, result, ResultMacOSReturnStage)
			}
			continue
		}
		half, ok := s39Half(s, os)
		if !ok {
			add("%s: %s has no %q half in %s (its halves: %s)", name, id, r.Get("os"), stage, s39Halves(s))
			continue
		}
		out = append(out, closureRowBlockers(stage, name, half, r)...)
	}
	for _, s := range scenarios {
		for _, half := range s.Rows() {
			if seen[key{s.ID, s39OS(half)}] == 0 {
				add("%s [%s]: no ClosureRecord row; a required row with no run keeps %s open (M4-DOD-3)", s.ID, s39OS(half), stage)
			}
		}
		if s.MacOS && seen[key{s.ID, "macos"}] == 0 {
			add("%s [macos]: no ClosureRecord row; its macOS row is recorded %q (D-2)", s.ID, ResultMacOSReturnStage)
		}
	}
	return out
}

// stepBlockers names row r of scenario s when it is recorded at a step other than
// the one s runs at: a row is evidence of its scenario's step only.
func stepBlockers(name string, s acceptance.S39Scenario, r Row) []string {
	if step := r.Get("step"); step != s.Step {
		return []string{fmt.Sprintf("%s: step %q, but %s runs at step %s", name, step, s.ID, s.Step)}
	}
	return nil
}

// s39Half is the row of s that runs on os (linux or windows).
func s39Half(s acceptance.S39Scenario, os string) (acceptance.AcceptanceRow, bool) {
	for _, r := range s.Rows() {
		if s39OS(r) == os {
			return r, true
		}
	}
	return acceptance.AcceptanceRow{}, false
}

func s39Halves(s acceptance.S39Scenario) string {
	var names []string
	for _, r := range s.Rows() {
		names = append(names, s39OS(r))
	}
	if s.MacOS {
		names = append(names, "macos (excluded)")
	}
	return strings.Join(names, ", ")
}

// S39Close is Close over the DH-S-39 ClosureRecord: "" when the record reads closed
// and S39Ready has no blocker, otherwise the refusal and its blockers.
func S39Close(rec *Record) (string, []string) {
	return closeOn(rec, S39Ready(rec))
}

// S39State is "closed" when S39Close admits rec, otherwise "open".
func S39State(rec *Record) string {
	if refusal, _ := S39Close(rec); refusal == "" {
		return "closed"
	}
	return "open"
}

// S39WheelStep is the DH-S-39 step that proves the acceptance wheel (M4-C-12).
const S39WheelStep = "39.20"

// s39WheelOwners are the repository paths of the DH-S-37 steps whose change reopens
// step 39.20 (tech-spec M4-C-12; evidence/DH-S-37.md step table): the Python client
// and its generator (37.3, 37.4), the wheel writer and the workflow that uploads the
// acceptance wheel (37.5), and the binary lookup (37.6). A prefix ending in "/" is a
// directory; any other matches the path or a file name that starts with it. The
// first match names the step. Nothing else reopens 39.20: a change confined to the
// embedded Go binary, the 46.6 Windows signature for example, does not.
var s39WheelOwners = []struct{ step, prefix string }{
	{"37.3", "src/sdk/python/dsh_sdk/wire.py"},
	{"37.3", "src/harness/internal/wire/protoschema/pygen"},
	{"37.3", "src/harness/internal/wire/protoschema/testdata/pysdk/"},
	{"37.6", "src/sdk/python/dsh_sdk/runtime.py"},
	{"37.6", "src/sdk/python/dsh_sdk/launcher.py"},
	{"37.4", "src/sdk/python/"},
	{"37.5", "src/harness/internal/release/pywheel/"},
	{"37.5", ".github/workflows/dsh-acceptance-wheel.yml"},
}

// S39Reopen is a step of a closed DH-S-39 that a later change reopens (M4-C-12).
type S39Reopen struct {
	Step string
	// By maps each changed path that reopens Step to the DH-S-37 step owning it.
	By map[string]string
}

// String names the step, the paths that reopen it and what closes it again.
func (r S39Reopen) String() string {
	var by []string
	for _, p := range slices.Sorted(maps.Keys(r.By)) {
		by = append(by, fmt.Sprintf("%s (%s)", p, r.By[p]))
	}
	return fmt.Sprintf("%s reopened by a commit after its %s runs that changes %s; rerun DH-E-PYSDK-1..3 against a fresh acceptance wheel and record their commit (M4-C-12)",
		r.Step, acceptance.S39Stage, strings.Join(by, ", "))
}

// S39Reopens returns the DH-S-39 steps reopened by changed, the repository paths the
// commits after the step-39.20 runs touch: step 39.20 when any of them belongs to
// 37.3..37.6 (s39WheelOwners), nothing otherwise.
func S39Reopens(changed []string) []S39Reopen {
	by := map[string]string{}
	for _, p := range changed {
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "./"))
		for _, o := range s39WheelOwners {
			if clean == strings.TrimSuffix(o.prefix, "/") || strings.HasPrefix(clean, o.prefix) {
				by[clean] = o.step
				break
			}
		}
	}
	if len(by) == 0 {
		return nil
	}
	return []S39Reopen{{Step: S39WheelStep, By: by}}
}

// S39ChangedSince lists every repository path that any commit after commit, up to
// HEAD, changes in the repository at root: each commit is read on its own (git log,
// not an endpoint diff), so a change a later commit reverts is still listed, and a
// merge lists what it brings in over its first parent. ReadStageStates reads it for a
// closed DH-S-39; tests replace it. A commit that the checkout does not have (a
// shallow clone, a squash-merged and deleted branch) or that HEAD does not descend
// from returns an error wrapping ErrS39CommitNotInHistory; only a failure to run git
// itself returns any other error.
var S39ChangedSince = func(root, commit string) ([]string, error) {
	if err := s39CommitInHistory(root, commit); err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", "-C", root, "log", "--format=", "--name-only", "--no-renames",
		"--diff-merges=first-parent", commit+"..HEAD", "--")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git log --name-only %s..HEAD: %v: %s", commit, err, strings.TrimSpace(stderr.String()))
	}
	seen := map[string]bool{}
	var out []string
	for _, l := range strings.Split(stdout.String(), "\n") {
		if l = strings.TrimSpace(l); l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out, nil
}

// ErrS39CommitNotInHistory marks a 39.20 run commit that is unknown to the checkout
// or is not an ancestor of HEAD, so the changes since it cannot be measured.
var ErrS39CommitNotInHistory = errors.New("not in HEAD's history")

// s39CommitInHistory reports, as ErrS39CommitNotInHistory, a commit that the
// repository at root lacks or that HEAD does not descend from.
func s39CommitInHistory(root, commit string) error {
	run := func(args ...string) (int, string, error) {
		var stderr bytes.Buffer
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Stderr = &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), strings.TrimSpace(stderr.String()), nil
		}
		return 0, "", err
	}
	// --verify --quiet exits 1 for a missing object, 128 when git itself fails.
	code, msg, err := run("rev-parse", "--verify", "--quiet", commit+"^{commit}")
	switch {
	case err != nil:
		return fmt.Errorf("git rev-parse --verify %s: %v", commit, err)
	case code == 1:
		return fmt.Errorf("commit %s is unknown to the checkout: %w", commit, ErrS39CommitNotInHistory)
	case code != 0:
		return fmt.Errorf("git rev-parse --verify %s: exit %d: %s", commit, code, msg)
	}
	code, msg, err = run("merge-base", "--is-ancestor", commit, "HEAD")
	switch {
	case err != nil:
		return fmt.Errorf("git merge-base --is-ancestor %s HEAD: %v", commit, err)
	case code == 1:
		return fmt.Errorf("commit %s is not an ancestor of HEAD: %w", commit, ErrS39CommitNotInHistory)
	case code != 0:
		return fmt.Errorf("git merge-base --is-ancestor %s HEAD: exit %d: %s", commit, code, msg)
	}
	return nil
}

// S39WheelCommits are the distinct commits of the step-39.20 rows (DH-E-PYSDK-1..3 on
// each lane) of rec's ClosureRecord: the commits whose acceptance wheel those runs
// proved. Freshness is measured from them, not from the status line, so only a rerun
// recorded at a later commit clears a reopened 39.20 (M4-C-12). The release step reads
// them too (publish.ReadProvenance).
func S39WheelCommits(rec *Record) []string {
	var out []string
	if t := rec.Extra[S39ClosureHeading]; t != nil {
		for _, r := range t.Rows {
			if r.Get("step") != S39WheelStep || normalOS(r.Get("os")) == "macos" {
				continue
			}
			if c := strings.Trim(r.Get("commit"), "` "); !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// s39Reopened is the steps of closed DH-S-39 record rec, whose status line cites
// closedAt, that the commits since its step-39.20 runs reopen (M4-C-12). A closure
// that cites no commit, or that has no 39.20 run commit to measure from, reopens 39.20.
func s39Reopened(root, closedAt string, rec *Record) ([]string, error) {
	if closedAt == "" {
		return []string{S39WheelStep + " reopened: the " + acceptance.S39Stage + " status line cites no closure commit to compare later changes with (M4-C-12)"}, nil
	}
	commits := S39WheelCommits(rec)
	if len(commits) == 0 || slices.ContainsFunc(commits, func(c string) bool { return !shaPattern.MatchString(c) }) {
		return []string{fmt.Sprintf("%s reopened: its ClosureRecord rows cite no run commit (%q) to measure later changes from (M4-C-12)", S39WheelStep, commits)}, nil
	}
	var changed []string
	for _, c := range commits {
		paths, err := S39ChangedSince(root, c)
		if errors.Is(err, ErrS39CommitNotInHistory) {
			return []string{fmt.Sprintf("%s reopened: run commit %s is not in HEAD's history (%v), so later changes cannot be measured from it (M4-C-12)", S39WheelStep, c, err)}, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: reading the changes since its %s run commit %s (M4-C-12): %w", acceptance.S39Stage, S39WheelStep, c, err)
		}
		changed = append(changed, paths...)
	}
	var out []string
	for _, r := range S39Reopens(changed) {
		out = append(out, r.String())
	}
	return out, nil
}
