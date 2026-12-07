package closure

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// s48ChecklistRecord renders the full checklist with every Firefox row's result,
// tester and date cells reading firefox, then applies each edit
// ("<id>|<browser>|<platform>" -> replacement row, "" to drop the row) and appends
// extra rows.
func s48ChecklistRecord(t *testing.T, firefox string, edits map[string]string, extra ...string) *Record {
	t.Helper()
	var b strings.Builder
	b.WriteString("# DH-S-48\n\n" + S48ChecklistHeading + "\n\n| Step | Scenario | Browser | Platform | Result | Tester | Date |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, w := range acceptance.S48Checklist() {
		line := fmt.Sprintf("| %s | %s | %s | %s | %s |", w.Step, w.ID, w.Browser, w.Platform, firefox)
		if w.Browser == acceptance.BrowserSafari {
			line = fmt.Sprintf("| %s | %s | Safari | macos | %s | | |", w.Step, w.ID, ResultMacOSReturnStage)
		}
		if e, ok := edits[w.ID+"|"+w.Browser+"|"+w.Platform]; ok {
			line = e
		}
		if line != "" {
			b.WriteString(line + "\n")
		}
	}
	for _, e := range extra {
		b.WriteString(e + "\n")
	}
	rec, err := ParseDocument("DH-S-48.md", strings.NewReader(b.String()), S48ChecklistHeading)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestS48Checklist(t *testing.T) {
	problems, open := S48Checklist(s48ChecklistRecord(t, "not run (entry refused) | |", nil))
	if len(problems) > 0 || len(open) != 16 || open[0] != "DH-E-WEBAPP-1 [Firefox linux]: not run (entry refused)" {
		t.Errorf("unwalked checklist: problems %q, open %q; want none and 16 open", problems, open)
	}

	walked := map[string]string{"DH-E-UIKIT-3|Firefox|windows": "| 48.5 | DH-E-UIKIT-3 | Firefox | windows | fail (focus lost) | ana | 2026-03-02 |"}
	problems, open = S48Checklist(s48ChecklistRecord(t, "pass | ana | 2026-03-01", walked))
	if len(problems) > 0 || !slices.Equal(open, []string{"DH-E-UIKIT-3 [Firefox windows]: fail (focus lost)"}) {
		t.Errorf("walked checklist: problems %q, open %q; want only the failed row open", problems, open)
	}

	for _, tc := range []struct {
		name  string
		edits map[string]string
		extra []string
		want  string
	}{
		{"pass without tester", map[string]string{"DH-E-WEBAPP-1|Firefox|linux": "| 48.2 | DH-E-WEBAPP-1 | Firefox | linux | pass | - | 2026-03-01 |"}, nil, `DH-E-WEBAPP-1 [Firefox linux] (line 7): result "pass" names no tester`},
		{"bad date", map[string]string{"DH-E-WEBAPP-1|Firefox|linux": "| 48.2 | DH-E-WEBAPP-1 | Firefox | linux | pass | ana | 1 March |"}, nil, `date "1 March" is not YYYY-MM-DD`},
		{"safari pass", map[string]string{"DH-E-WEBAPP-1|Safari|macos": "| 48.2 | DH-E-WEBAPP-1 | Safari | macos | pass | ana | 2026-03-01 |"}, nil, `a Safari row reads "pass"`},
		{"safari missing", map[string]string{"DH-E-WEBAPP-1|Safari|macos": ""}, nil, "DH-E-WEBAPP-1 [Safari macos]: no checklist row"},
		{"macOS label on Firefox", map[string]string{"DH-E-WEBAPP-1|Firefox|linux": "| 48.2 | DH-E-WEBAPP-1 | Firefox | linux | " + ResultMacOSReturnStage + " | | |"}, nil, "excludes only a Safari row"},
		{"skip", map[string]string{"DH-E-WEBAPP-1|Firefox|linux": "| 48.2 | DH-E-WEBAPP-1 | Firefox | linux | skipped | | |"}, nil, `result "skipped": a Firefox row reads pass, fail`},
		{"wrong step", map[string]string{"DH-E-WEBAPP-1|Firefox|linux": "| 48.3 | DH-E-WEBAPP-1 | Firefox | linux | not run (entry refused) | | |"}, nil, `step "48.3", but DH-E-WEBAPP-1 runs at step 48.2`},
		{"unknown row", nil, []string{"| 48.1 | DH-E-BUNDLE-4 | Firefox | linux | pass | ana | 2026-03-01 |"}, "DH-E-BUNDLE-4 [Firefox linux] (line 31): not a row of the DH-S-48 checklist"},
		{"duplicate", nil, []string{"| 48.2 | DH-E-WEBAPP-1 | Firefox | linux | pass | ana | 2026-03-01 |"}, "DH-E-WEBAPP-1 [Firefox linux] (line 31): a second row"},
	} {
		problems, _ := S48Checklist(s48ChecklistRecord(t, "not run (entry refused) | |", tc.edits, tc.extra...))
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
			t.Errorf("%s: problems %q, want one naming %q", tc.name, problems, tc.want)
		}
	}

	if problems, _ := S48Checklist(&Record{}); len(problems) != 1 || !strings.Contains(problems[0], "no \""+S48ChecklistHeading+"\" section") {
		t.Errorf("record without the checklist: %q", problems)
	}
}
