package main

import (
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata goldens")

// repoConfig points at the checkout these tests run in. They read the committed
// ledgers and pages under docs/harness, and the harness-trace job of
// .github/workflows/ci.yml runs them on every push and pull request.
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

// committedSet is the set built from the committed ledger and register; a
// problem in building it fails the test.
func committedSet(t *testing.T) PublicationSet {
	t.Helper()
	set, problems, err := loadPublicationSet(repoConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("publication set problems:\n%s", strings.Join(problems, "\n"))
	}
	return set
}

// The committed ledger yields the S47 publication set: 177 DH-S-47 rows (44
// platform limits after DH-ADR-41, 133 scope boundaries), Q3's found row among
// them, and the 2 D-7 rows.
func TestPublicationSetEqualsLedger(t *testing.T) {
	set := committedSet(t)
	if problems := set.check(s47Want); len(problems) > 0 {
		t.Fatalf("publication set problems:\n%s", strings.Join(problems, "\n"))
	}
	stage, platform, scope, steps := set.counts()
	if stage != 177 || platform != 44 || scope != 133 || steps[d7Step] != 2 {
		t.Fatalf("counts = %d (%d + %d) + %d D-7, want 177 (44 + 133) + 2", stage, platform, scope, steps[d7Step])
	}
	for i, want := range []int{6, 3, 5, 5, 8, 20, 14, 8, 26, 13, 30, 19, 3, 15, 2} {
		a := limitAreas[i]
		if steps[a.Step] != want {
			t.Errorf("%s %s: %d rows, want %d", a.Step, a.Title, steps[a.Step], want)
		}
	}
	q3, ok := set.row("UP-DEBT-found.Q3.1")
	if !ok || q3.Step != "47.7" || q3.Fragment != "Q3" {
		t.Errorf("UP-DEBT-found.Q3.1 = %+v, %v; want a 47.7 row from Q3", q3, ok)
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

// The D-7 rows are members of the set exactly once, keep their ledger stage and
// class, and carry the vendor-gap descriptions onto their page.
func TestD7RowsArePublishedOnce(t *testing.T) {
	set := committedSet(t)
	words := map[string]string{d7Units[0]: "reasoning effort levels in the vendor's model listing", d7Units[1]: "vendor business failure is shown with its numeric code"}
	d7 := limitAreas[len(limitAreas)-1]
	page := renderLimitPage(d7, set)
	for _, id := range d7Units {
		var hits []LimitRow
		for _, r := range set.Rows {
			if r.Unit == id {
				hits = append(hits, r)
			}
		}
		if len(hits) != 1 {
			t.Fatalf("%s appears %d times in the set", id, len(hits))
		}
		if r := hits[0]; r.Step != d7Step || r.Stage != "DH-S-35" || r.Class != "unresolved" {
			t.Errorf("%s: step %s, stage %s, class %s", id, r.Step, r.Stage, r.Class)
		}
		if !strings.Contains(page, `<a id="`+id+`">`) || !strings.Contains(page, words[id]) || !strings.Contains(page, d7Seen[id]) {
			t.Errorf("the D-7 page lacks the anchor or the description of %s:\n%s", id, page)
		}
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
	if !strings.Contains(set.listing(), "47.7\tUP-DEBT-found.Q3.1\tscope-boundary\tany\tDH-S-47\n") {
		t.Fatalf("listing lacks the Q3 row:\n%s", set.listing())
	}

	k1Only, _ := buildPublicationSet(k1, plats)
	got := strings.Join(k1Only.check(want), "\n")
	if !strings.Contains(got, "DH-S-47: 2 rows, want 3 (1 short)") {
		t.Fatalf("K1-only check = %q, want it one DH-S-47 row short", got)
	}
}

// A D-7 list naming one id twice is a problem, not one row too many.
func TestD7UnitListedTwiceIsAProblem(t *testing.T) {
	saved := d7Units
	t.Cleanup(func() { d7Units = saved })
	d7Units = []string{saved[0], saved[1], saved[0]}
	_, problems := buildPublicationSet([]Row{
		{Unit: saved[0], Disposition: "unresolved", Stage: "DH-S-35", Agent: "K1"},
		{Unit: saved[1], Disposition: "unresolved", Stage: "DH-S-35", Agent: "K1"},
	}, nil)
	if len(problems) != 1 || !strings.Contains(problems[0], saved[0]+" is listed twice") {
		t.Fatalf("problems = %q", problems)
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
		"| **Windows named pipes** | x | `L:shell.tool-pwsh.1` | y | z |",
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

// An unknown -groups entry, or the group of a hand-written page, fails before
// any page is written, so a typo cannot pass as success.
func TestRunLimitsRefusesAnUnknownGroup(t *testing.T) {
	docs := t.TempDir()
	c := config{docs: docs, trace: filepath.Join(docs, "trace")}
	for groups, want := range map[string]string{
		"47.16":     "unknown group",
		"47,14":     "unknown group",
		"47.9, D7":  "unknown group",
		"47.9,47.3": "written by hand",
	} {
		if _, err := runLimits(c, groups, "", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("-groups %q: want an error with %q, got %v", groups, want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(docs, "limits")); !os.IsNotExist(err) {
		t.Errorf("limits directory was created for a refused group: %v", err)
	}
}

// Rows of a P2 feature are marked planned on their page, the feature is P2 in
// the row's area specification, and its package is in fact absent from the
// product. Once the package lands, or the specification raises the
// deliverable, this fails and the mark must go.
func TestPlannedFeaturesAreNotShipped(t *testing.T) {
	c := repoConfig(t)
	set := committedSet(t)
	for _, p := range limitPlanned {
		if _, err := os.Stat(filepath.Join(c.repo, filepath.FromSlash(p.Dir))); err == nil {
			t.Errorf("%s ships; drop its planned mark for %s", p.Dir, p.Unit)
		}
		var spec string
		for _, r := range set.Rows {
			if q, ok := planned(r.Unit); ok && q == p {
				spec = strings.SplitN(r.Spec, "#", 2)[0]
			}
		}
		if spec == "" {
			t.Errorf("planned mark %s matches no row of the set", p.Unit)
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.docs, filepath.FromSlash(spec)))
		if err != nil {
			t.Fatal(err)
		}
		_, sec, ok := strings.Cut(string(b), `<a id="`+p.Design+`"></a>`)
		if !ok {
			t.Errorf("%s has no deliverable %s", spec, p.Design)
			continue
		}
		sec, _, _ = strings.Cut(sec, "<a id=")
		if !strings.Contains(sec, "**Priority.** P2") {
			t.Errorf("%s#%s is no longer P2; drop its planned mark for %s", spec, p.Design, p.Unit)
		}
		if !strings.Contains(sec, path.Base(p.Dir)+"`") {
			t.Errorf("%s#%s does not name the package %s", spec, p.Design, p.Dir)
		}
	}
	// The planned rows per page: 47.9 the external subagent providers; 47.12
	// connectors, language servers and model-backed search; 47.13 browser and
	// computer use; 47.15 open-in-app and product event reporting. No planned
	// row is in a hand-written page.
	want := map[string]int{"47.9": 16, "47.12": 6, "47.13": 2, "47.15": 2}
	for _, a := range limitAreas {
		page := strings.Split(renderLimitPage(a, set), "\n")
		n := 0
		for _, r := range set.Rows {
			if r.Step != a.Step {
				continue
			}
			line := ""
			for _, l := range page {
				if strings.Contains(l, `<a id="`+r.Unit+`">`) {
					line = l
				}
			}
			_, isPlanned := planned(r.Unit)
			if got := strings.Contains(line, "**Planned (P2), not in this release**"); got != isPlanned {
				t.Errorf("%s: planned mark on page = %v, want %v", r.Unit, got, isPlanned)
			}
			if isPlanned {
				n++
			}
		}
		if n != want[a.Step] {
			t.Errorf("%s: %d planned rows, want %d", a.Step, n, want[a.Step])
		}
		if n > 0 && !a.Generated {
			t.Errorf("%s: a hand-written page cannot carry a planned mark", a.Step)
		}
	}
	if _, ok := planned("UP-DEBT-limit.packages.subagent.subagent.30"); ok {
		t.Error("an exact planned id must not match a longer id")
	}
}

// Every committed page agrees with the set. A generated page equals the page
// the builder renders. A hand-written Stage 9.3 page carries no generated mark
// and lists each row of its step once, with its class and platform, and no
// other unit.
func TestLimitPagesMatchTheSet(t *testing.T) {
	c := repoConfig(t)
	set := committedSet(t)
	for _, a := range limitAreas {
		b, err := os.ReadFile(filepath.Join(c.docs, "limits", a.Page))
		if err != nil {
			t.Errorf("%s: %v", a.Step, err)
			continue
		}
		page := strings.ReplaceAll(string(b), "\r\n", "\n")
		if a.Generated {
			if page != renderLimitPage(a, set) {
				t.Errorf("docs/harness/limits/%s is stale; run `harness-trace limits -groups %s`", a.Page, a.Step)
			}
			continue
		}
		for _, p := range handPageProblems(a, page, set) {
			t.Errorf("docs/harness/limits/%s: %s", a.Page, p)
		}
	}
}

// handPageProblems compares the unit table of a hand-written page, the table
// whose first column is "Unit", with the rows of its step. A unit cell names the
// ledger id without its "UP-DEBT-limit.packages." prefix.
func handPageProblems(a limitArea, page string, set PublicationSet) []string {
	var problems []string
	if strings.HasPrefix(page, "<!-- Generated") {
		problems = append(problems, "a hand-written page carries the generated mark")
	}
	type entry struct{ class, platform string }
	seen := map[string][]entry{}
	inUnits := false
	for _, line := range strings.Split(page, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			inUnits = false
			continue
		}
		cells := tableCells(line)
		if len(cells) > 0 && cells[0] == "Unit" {
			inUnits = true
			continue
		}
		if !inUnits || len(cells) < 3 || !strings.HasPrefix(cells[0], "`") {
			continue
		}
		unit := strings.Trim(cells[0], "`")
		if !strings.HasPrefix(unit, "UP-DEBT-") {
			unit = "UP-DEBT-limit.packages." + unit
		}
		seen[unit] = append(seen[unit], entry{cells[1], strings.Trim(cells[2], "`")})
	}
	for _, r := range set.Rows {
		if r.Step != a.Step {
			continue
		}
		got := seen[r.Unit]
		delete(seen, r.Unit)
		switch {
		case len(got) != 1:
			problems = append(problems, fmt.Sprintf("%s is listed %d times, want once", r.Unit, len(got)))
		case got[0].class != r.Class || got[0].platform != r.Platform:
			problems = append(problems, fmt.Sprintf("%s: %s on %s, the set says %s on %s", r.Unit, got[0].class, got[0].platform, r.Class, r.Platform))
		}
	}
	for _, u := range sortedKeys(seen) {
		problems = append(problems, fmt.Sprintf("%s is not a %s row of the set", u, a.Step))
	}
	return problems
}

// A hand-written page that drops a row, adds a foreign one or misstates a
// platform is named.
func TestHandPageProblemsNameEachDifference(t *testing.T) {
	a := limitAreas[6] // 47.7
	set := PublicationSet{Rows: []LimitRow{
		{Unit: "UP-DEBT-found.Q3.1", Step: a.Step, Class: "scope-boundary", Platform: platAny},
		{Unit: "UP-DEBT-limit.packages.ssh.sandbox-ssh.1", Step: a.Step, Class: "platform-limit", Platform: platLinuxWindows},
		{Unit: "UP-DEBT-limit.packages.sandbox.sandbox.1", Step: a.Step, Class: "scope-boundary", Platform: platAny},
	}}
	page := strings.Join([]string{
		"| Unit | Class | Platform | The limit |",
		"|---|---|---|---|",
		"| `UP-DEBT-found.Q3.1` | scope-boundary | `any` | x |",
		"| `ssh.sandbox-ssh.1` | platform-limit | `linux` | x |",
		"| `ssh.ssh.9` | scope-boundary | `any` | x |",
		"",
		"| Exposure | Status |",
		"|---|---|",
		"| `network` | exposed |",
	}, "\n")
	got := handPageProblems(a, page, set)
	want := []string{
		"UP-DEBT-limit.packages.ssh.sandbox-ssh.1: platform-limit on linux, the set says platform-limit on linux+windows",
		"UP-DEBT-limit.packages.sandbox.sandbox.1 is listed 0 times, want once",
		"UP-DEBT-limit.packages.ssh.ssh.9 is not a 47.7 row of the set",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("problems =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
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
