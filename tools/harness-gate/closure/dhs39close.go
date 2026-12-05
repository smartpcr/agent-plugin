package closure

import (
	"bytes"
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
	stage := acceptance.S39Stage
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	t := rec.Extra[S39ClosureHeading]
	if t == nil || !t.Present {
		return []string{fmt.Sprintf("no %q section: %s closes only on its ClosureRecord of the %d required rows (M4-DOD-3)", S39ClosureHeading, stage, len(acceptance.S39Rows()))}
	}
	for _, c := range S39ClosureColumns {
		if !t.Has(c) {
			add("%s has no %q column", S39ClosureHeading, c)
		}
	}
	type key struct{ id, os string }
	seen := map[key]int{}
	for _, r := range t.Rows {
		id, os, result := r.Get("scenario"), normalOS(r.Get("os")), r.Get("result")
		name := fmt.Sprintf("%s [%s] (line %d)", id, r.Get("os"), r.Line)
		s, known := acceptance.S39ScenarioOf(id)
		if !known {
			add("%s: not a %s row (acceptance.S39Scenarios)", name, stage)
			continue
		}
		k := key{id, os}
		if seen[k]++; seen[k] == 2 {
			add("%s: %s on %s has a second row; each required row has one result", name, id, os)
		}
		if step := r.Get("step"); step != s.Step {
			add("%s: step %q, but %s runs at step %s", name, step, id, s.Step)
		}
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
	for _, s := range acceptance.S39Scenarios {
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
	return fmt.Sprintf("%s reopened by a change after the %s closure to %s; rerun DH-E-PYSDK-1..3 against a fresh acceptance wheel (M4-C-12)",
		r.Step, acceptance.S39Stage, strings.Join(by, ", "))
}

// S39Reopens returns the DH-S-39 steps reopened by changed, the repository paths a
// diff after the DH-S-39 closure commit touches: step 39.20 when any of them belongs
// to 37.3..37.6 (s39WheelOwners), nothing otherwise.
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

// S39ChangedSince lists the repository paths the commits after commit, up to HEAD,
// change in the repository at root. ReadStageStates reads it for a closed DH-S-39;
// tests replace it.
var S39ChangedSince = func(root, commit string) ([]string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", "-C", root, "diff", "--name-only", "--no-renames", commit, "HEAD", "--")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git diff --name-only %s HEAD: %v: %s", commit, err, strings.TrimSpace(stderr.String()))
	}
	return strings.Fields(stdout.String()), nil
}

// s39Reopened is the steps of a closed DH-S-39 whose closure commit is closedAt that
// the commits since reopen (M4-C-12). A closure that cites no commit cannot be
// compared, so it reopens 39.20.
func s39Reopened(root, closedAt string) ([]string, error) {
	if closedAt == "" {
		return []string{S39WheelStep + " reopened: the " + acceptance.S39Stage + " status line cites no closure commit to compare later changes with (M4-C-12)"}, nil
	}
	changed, err := S39ChangedSince(root, closedAt)
	if err != nil {
		return nil, fmt.Errorf("%s: reading the changes since its closure commit %s (M4-C-12): %w", acceptance.S39Stage, closedAt, err)
	}
	var out []string
	for _, r := range S39Reopens(changed) {
		out = append(out, r.String())
	}
	return out, nil
}
