package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata goldens")

func repoConfig(t *testing.T) config {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	c := config{repo: root, docs: filepath.Join(root, "docs", "harness")}
	c.trace = filepath.Join(c.docs, "trace")
	return c
}

// The committed ledger yields the S47 publication set: 177 DH-S-47 rows (44
// platform limits after DH-ADR-41, 133 scope boundaries), Q3's found row among
// them, and the 2 D-7 rows.
func TestPublicationSetEqualsLedger(t *testing.T) {
	set, problems, err := loadPublicationSet(repoConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	problems = append(problems, set.check(s47Want)...)
	if len(problems) > 0 {
		t.Fatalf("publication set problems:\n%s", strings.Join(problems, "\n"))
	}
	stage, platform, scope, steps := set.counts()
	if stage != 177 || platform != 44 || scope != 133 || steps[d7Step] != 2 {
		t.Fatalf("counts = %d (%d + %d) + %d D-7, want 177 (44 + 133) + 2", stage, platform, scope, steps[d7Step])
	}
	for i, want := range []int{6, 3, 5, 5, 8, 20, 14, 8} {
		a := limitAreas[i]
		if steps[a.Step] != want {
			t.Errorf("%s %s: %d rows, want %d", a.Step, a.Title, steps[a.Step], want)
		}
	}
	q3, ok := set.row("UP-DEBT-found.Q3.1")
	if !ok || q3.Step != "47.7" || q3.Fragment != "Q3" {
		t.Errorf("UP-DEBT-found.Q3.1 = %+v, %v; want a 47.7 row from Q3", q3, ok)
	}
	for _, id := range d7Units {
		if r, ok := set.row(id); !ok || r.Step != d7Step {
			t.Errorf("D-7 unit %s = %+v, %v", id, r, ok)
		}
	}

	golden := filepath.Join("testdata", "limits", "set.golden")
	if *update {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(set.listing()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	if got := set.listing(); got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("publication set differs from %s; run with -update and review the diff", golden)
	}
}

func s47Row(unit, spec, class, agent string) Row {
	return Row{Unit: unit, Disposition: "carried", Spec: spec, Stage: s47Stage, Class: class, Agent: agent}
}

// The builder reads the merged ledger: a DH-S-47 row from a fragment other
// than K1 is a member, and a ledger of K1 rows alone is one row short.
func TestBuilderReadsMergedLedger(t *testing.T) {
	k1 := []Row{
		s47Row("UP-DEBT-limit.packages.sandbox.sandbox.1", "areas/sandbox-ssh.md", "scope-boundary", "K1"),
		s47Row("UP-DEBT-limit.packages.sandbox.sandbox-local.3", "areas/sandbox-ssh.md", "platform-limit", "K1"),
		{Unit: d7Units[0], Disposition: "unresolved", Stage: "DH-S-35", Agent: "K1"},
		{Unit: d7Units[1], Disposition: "unresolved", Stage: "DH-S-35", Agent: "K1"},
	}
	q3 := s47Row("UP-DEBT-found.Q3.1", "areas/sandbox-ssh.md", "scope-boundary", "Q3")
	plats := map[string]string{"UP-DEBT-limit.packages.sandbox.sandbox-local.3": platLinux}
	want := setWant{Stage: 3, PlatformLimits: 1, ScopeBoundaries: 2, Areas: map[string]int{"47.7": 3, d7Step: 2}}

	set, problems := buildPublicationSet(append(append([]Row{}, k1...), q3), plats)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if got := set.check(want); len(got) > 0 {
		t.Fatalf("merged ledger: %v", got)
	}
	if r, ok := set.row(q3.Unit); !ok || r.Fragment != "Q3" || r.Platform != platAny {
		t.Fatalf("Q3 row = %+v, %v; want a member on platform any", r, ok)
	}

	k1Only, _ := buildPublicationSet(k1, plats)
	got := strings.Join(k1Only.check(want), "\n")
	if !strings.Contains(got, "DH-S-47: 2 rows, want 3 (1 short)") {
		t.Fatalf("K1-only check = %q, want it one DH-S-47 row short", got)
	}
}

// A platform limit takes its register platform; one the register does not
// list, or lists with an unknown platform, is a problem.
func TestRegisterPlatforms(t *testing.T) {
	md := strings.Join([]string{
		"## 6. Platform limits",
		"",
		"| Platform or third party | The limit | Units | What the user sees | Where |",
		"|---|---|---|---|---|",
		"| **PowerShell** | x | `L:shell.tool-pwsh.1` | y | z |",
		"| **Linux kernel** | x | `L:sandbox.sandbox-local.3` | y | z |",
		"| **Plan 9** | x | `L:odd.odd.1` | y | z |",
		"",
		"## 7. Next",
	}, "\n")
	plats, problems := parseRegisterPlatforms(md)
	if plats["UP-DEBT-limit.packages.shell.tool-pwsh.1"] != platWindows ||
		plats["UP-DEBT-limit.packages.sandbox.sandbox-local.3"] != platLinux {
		t.Errorf("platforms = %v", plats)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], `"Plan 9"`) {
		t.Errorf("problems = %v, want one naming the Plan 9 row", problems)
	}
	_, problems = buildPublicationSet([]Row{
		s47Row("UP-DEBT-limit.packages.ssh.ssh.9", "areas/sandbox-ssh.md", "platform-limit", "K1"),
	}, plats)
	if !strings.Contains(strings.Join(problems, "\n"), "UP-DEBT-limit.packages.ssh.ssh.9 is a platform limit missing from register section 6") {
		t.Errorf("problems = %v", problems)
	}
}

const (
	exitWin   = "UP-DEBT-limit.packages.shell.tool-pwsh.1"
	exitMac   = "UP-DEBT-limit.packages.subprocess.subprocess-local.2"
	exitAny   = "UP-DEBT-limit.packages.shell.bash-sandbox.1"
	exitBoth  = "UP-DEBT-limit.packages.ssh.sandbox-ssh.1"
	exitMacWn = "UP-DEBT-limit.packages.terminal.terminal-bash.2"
)

func exitRecord(winCell, macCell string) string {
	return strings.Join([]string{
		"# DH-S-47",
		"",
		"## Exit table",
		"",
		"| Unit | Step | Platform | Page | Surface | Test | Observation |",
		"|---|---|---|---|---|---|---|",
		"| `" + exitAny + "` | 47.6 | any | p | s | t | `wsl-1` |",
		"| `" + exitWin + "` | 47.6 | windows | p | s | t | " + winCell + " |",
		"| `" + exitMac + "` | 47.6 | macos | p | s | t | " + macCell + " |",
		"| `" + exitBoth + "` | 47.7 | linux+windows | p | s | t | `wsl-1`, `win-1` |",
		"| `" + exitMacWn + "` | 47.6 | macos+windows | p | s | t | `win-1`; " + macosNotRun + " |",
		"",
		"## Observations",
		"",
		"| Run id | Platform | Command | Observed |",
		"|---|---|---|---|",
		"| `wsl-1` | linux | dsh x | y |",
		"| `win-1` | windows | dsh x | y |",
	}, "\n")
}

// The closure check fails when a windows row cites only a WSL run and a macOS
// row cites a run, naming both; once each is observed as its platform allows
// it passes.
func TestExitTablePlatformMatchesRow(t *testing.T) {
	set := PublicationSet{Rows: []LimitRow{
		{Unit: exitAny, Step: "47.6", Platform: platAny},
		{Unit: exitWin, Step: "47.6", Platform: platWindows},
		{Unit: exitMac, Step: "47.6", Platform: platMacOS},
		{Unit: exitBoth, Step: "47.7", Platform: platLinuxWindows},
		{Unit: exitMacWn, Step: "47.6", Platform: platMacOSWindows},
	}}
	dir := t.TempDir()
	check := func(name, md string) []string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return checkExitTable(string(b), set)
	}

	bad := check("bad.md", exitRecord("`wsl-1`", "`wsl-1`"))
	if len(bad) != 2 || !strings.Contains(bad[0], exitWin) || !strings.Contains(bad[1], exitMac) {
		t.Fatalf("bad table problems = %q, want one naming %s and one naming %s", bad, exitWin, exitMac)
	}
	if got := check("good.md", exitRecord("`win-1`", macosNotRun)); len(got) > 0 {
		t.Fatalf("good table problems = %q", got)
	}

	missing := check("missing.md", strings.Replace(exitRecord("`win-1`", macosNotRun), "| `"+exitAny+"`", "| `other`", 1))
	if len(missing) != 1 || !strings.Contains(missing[0], exitAny+" is not in the exit table") {
		t.Fatalf("missing row problems = %q", missing)
	}
	unknown := check("unknown.md", exitRecord("`win-9`", macosNotRun))
	if len(unknown) == 0 || !strings.Contains(unknown[0], "run win-9 is not in the observations") {
		t.Fatalf("unknown run problems = %q", unknown)
	}
}

// A step selection that names no step of the set, or only some, is a problem:
// the closure check never passes on an empty selection, and a mixed selection
// keeps its valid rows and names the unknown step.
func TestStepSelectionRejectsUnknownAndEmpty(t *testing.T) {
	set := PublicationSet{Rows: []LimitRow{
		{Unit: exitAny, Step: "47.6", Platform: platAny},
		{Unit: exitBoth, Step: "47.7", Platform: platLinuxWindows},
	}}
	sel, bad := set.only("47.99")
	if len(sel.Rows) != 0 || len(bad) != 2 || !strings.Contains(bad[0], `"47.99" is not a step`) || !strings.Contains(bad[1], "selects no row") {
		t.Fatalf("unknown-only: rows %d, problems %q", len(sel.Rows), bad)
	}
	sel, bad = set.only("47.6, 47.99")
	if len(sel.Rows) != 1 || sel.Rows[0].Unit != exitAny || len(bad) != 1 || !strings.Contains(bad[0], `"47.99" is not a step`) {
		t.Fatalf("mixed: rows %+v, problems %q", sel.Rows, bad)
	}
	// A known step with no row in this set (47.1 here) still selects nothing.
	if sel, bad = set.only("47.1"); len(sel.Rows) != 0 || len(bad) != 1 || !strings.Contains(bad[0], "selects no row") {
		t.Fatalf("empty known step: rows %d, problems %q", len(sel.Rows), bad)
	}
	if sel, bad = set.only(""); len(sel.Rows) != 2 || len(bad) != 0 {
		t.Fatalf("no selection: rows %d, problems %q", len(sel.Rows), bad)
	}
	if _, bad = (PublicationSet{}).only(""); len(bad) != 1 {
		t.Fatalf("empty set: problems %q", bad)
	}
}
