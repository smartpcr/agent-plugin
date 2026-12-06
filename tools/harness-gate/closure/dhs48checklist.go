package closure

import (
	"fmt"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The DH-S-48 browser checklist (implementation-plan Stage 10.2): the Chromium
// rows of steps 48.2..48.5 are walked by hand in Firefox on Linux and Windows and
// recorded with the tester and date; their Safari rows read only
// ResultMacOSReturnStage until the macOS return stage (D-2, INV-15). The record
// docs/stories/harness-DSH-M4/evidence/DH-S-48.md carries it under
// S48ChecklistHeading, one row per acceptance.S48Checklist row:
//
//	| Step | Scenario | Browser | Platform | Result | Tester | Date |
//
// It sits beside "## Scenarios", not in it: impl.md DH-S-48 counts no manual
// check toward the stage, so a checklist row never closes or opens a step there.

// S48ChecklistHeading is the heading of the DH-S-48 browser checklist table.
const S48ChecklistHeading = "## Browser checklist (Firefox and Safari)"

// S48ChecklistColumns are the columns the checklist table needs.
var S48ChecklistColumns = []string{"step", "scenario", "browser", "platform", "result", "tester", "date"}

// S48Checklist judges the checklist in rec. problems are rows that break a rule
// whatever was run (an unknown or repeated row, a wrong step, a Safari row not
// reading ResultMacOSReturnStage, that label on a Firefox row, a skip, a run
// without its tester or ISO date); open are the Firefox rows that do not yet read
// pass, as "<id> [Firefox <platform>]: <result>".
func S48Checklist(rec *Record) (problems, open []string) {
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	t := rec.Extra[S48ChecklistHeading]
	if t == nil || !t.Present {
		return []string{fmt.Sprintf("no %q section: the Firefox checklist of 48.2..48.5 and its Safari rows are recorded there", S48ChecklistHeading)}, nil
	}
	for _, c := range S48ChecklistColumns {
		if !t.Has(c) {
			add("%s has no %q column", S48ChecklistHeading, c)
		}
	}
	want := map[acceptance.S48ChecklistRow]bool{}
	for _, w := range acceptance.S48Checklist() {
		want[acceptance.S48ChecklistRow{ID: w.ID, Browser: w.Browser, Platform: w.Platform}] = true
	}
	got := map[acceptance.S48ChecklistRow]string{}
	for _, r := range t.Rows {
		k := acceptance.S48ChecklistRow{ID: r.Get("scenario"), Browser: r.Get("browser"), Platform: strings.ToLower(r.Get("platform"))}
		name := fmt.Sprintf("%s [%s %s] (line %d)", k.ID, k.Browser, k.Platform, r.Line)
		switch s, _ := acceptance.S48ScenarioOf(k.ID); {
		case !want[k]:
			add("%s: not a row of the DH-S-48 checklist (acceptance.S48Checklist)", name)
			continue
		case got[k] != "":
			add("%s: a second row; each checklist row has one result", name)
			continue
		case r.Get("step") != s.Step:
			add("%s: step %q, but %s runs at step %s", name, r.Get("step"), k.ID, s.Step)
		}
		result := r.Get("result")
		if got[k] = result; result == "" {
			got[k] = "not run"
		}
		if k.Browser == acceptance.BrowserSafari {
			if !strings.EqualFold(result, ResultMacOSReturnStage) {
				add("%s: a Safari row reads %q; it is recorded %q, never pass or skip (D-2, INV-15)", name, result, ResultMacOSReturnStage)
			}
			continue
		}
		if why := firefoxResult(r); why != "" {
			add("%s: %s", name, why)
		}
		if !strings.EqualFold(result, "pass") {
			open = append(open, fmt.Sprintf("%s [Firefox %s]: %s", k.ID, k.Platform, got[k]))
		}
	}
	for _, w := range acceptance.S48Checklist() {
		k := acceptance.S48ChecklistRow{ID: w.ID, Browser: w.Browser, Platform: w.Platform}
		if got[k] != "" {
			continue
		}
		if w.Browser == acceptance.BrowserSafari {
			add("%s [Safari macos]: no checklist row; it is recorded %q (D-2)", w.ID, ResultMacOSReturnStage)
		} else {
			open = append(open, fmt.Sprintf("%s [Firefox %s]: no checklist row", w.ID, w.Platform))
		}
	}
	return problems, open
}

// firefoxResult is why a Firefox row's result breaks the checklist, or "": it
// reads pass, fail or "fail (<what>)", or "not run (<reason>)", and a pass or fail
// names its tester and its ISO date.
func firefoxResult(r Row) string {
	result := r.Get("result")
	lower := strings.ToLower(result)
	switch {
	case lower == "":
		return ""
	case strings.EqualFold(result, ResultMacOSReturnStage):
		return fmt.Sprintf("result %q excludes only a Safari row (D-2); a Firefox row runs on its machine", result)
	case strings.HasPrefix(lower, "not run (") && strings.HasSuffix(lower, ")") && len(lower) > len("not run ()"):
		return ""
	case lower != "pass" && lower != "fail" && !strings.HasPrefix(lower, "fail ("):
		return fmt.Sprintf("result %q: a Firefox row reads pass, fail or \"not run (<reason>)\"", result)
	}
	if tester := r.Get("tester"); tester == "" || tester == "-" {
		return fmt.Sprintf("result %q names no tester", result)
	}
	if _, err := time.Parse(time.DateOnly, r.Get("date")); err != nil {
		return fmt.Sprintf("result %q: date %q is not YYYY-MM-DD", result, r.Get("date"))
	}
	return ""
}
