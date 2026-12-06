package publish

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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
	After         []Commit // every commit after ClosureCommit up to the release commit, oldest first
	WheelRuns     []string // the commits of the step-39.20 rows of the DH-S-39 ClosureRecord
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
