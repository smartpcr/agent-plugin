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

// committedIndex is the anchor index of the committed docs/harness tree.
func committedIndex(t *testing.T) anchorIndex {
	t.Helper()
	ds, err := loadDocs(repoConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return newAnchorIndex(ds)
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
// class, and carry the vendor-gap descriptions and product surfaces onto their page.
func TestD7RowsArePublishedOnce(t *testing.T) {
	set := committedSet(t)
	words := map[string]string{d7Units[0]: "reasoning effort levels in the vendor's model listing", d7Units[1]: "vendor business failure is shown with its numeric code"}
	d7 := limitAreas[len(limitAreas)-1]
	page := renderLimitPage(d7, set, committedIndex(t))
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
		if !strings.Contains(page, `<a id="`+id+`">`) || !strings.Contains(page, words[id]) || !strings.Contains(page, limitSurfaces[id].Shows) {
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

// An unknown -groups entry fails before any page is written, so a typo cannot
// pass as success.
func TestRunLimitsRefusesAnUnknownGroup(t *testing.T) {
	docs := t.TempDir()
	c := config{docs: docs, trace: filepath.Join(docs, "trace")}
	for groups, want := range map[string]string{
		"47.16":     "unknown group",
		"47,14":     "unknown group",
		"47.9, D7":  "unknown group",
		"47.3,47.0": "unknown group",
	} {
		if _, err := runLimits(c, groups, "", "", false); err == nil || !strings.Contains(err.Error(), want) {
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
	// none (the language servers shipped with DH-S-52, model-backed search with
	// DH-D-CONNECT-11 and the connectors in M5); 47.13 none (browser use and the
	// computer-use seam ship, DH-D-MEDIA-5 and DH-D-MEDIA-6); 47.15 none
	// (product event reporting and "open in" shipped in M5).
	want := map[string]int{"47.9": 9, "47.12": 0, "47.13": 0, "47.15": 0}
	idx := committedIndex(t)

	// 47.9 has no planned row left: the Claude Code and Codex subagent
	// providers shipped with DH-S-52.
	want["47.9"] = 0
	for _, a := range limitAreas {
		page := strings.Split(renderLimitPage(a, set, idx), "\n")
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
	}
	if _, ok := planned("UP-DEBT-limit.packages.subagent.subagent.30"); ok {
		t.Error("an exact planned id must not match a longer id")
	}
}

// committedPages is the committed pages of docs/harness/limits.
func committedPages(t *testing.T) map[string]string {
	t.Helper()
	pages, err := readLimitPages(filepath.Join(repoConfig(t).docs, "limits"))
	if err != nil {
		t.Fatal(err)
	}
	return pages
}

// Every committed page holds the generated part the set renders, and its index
// lists every group: the link check passes, all 179 ids resolve to an anchor,
// and the hand-written text after the end mark is kept.
func TestLimitPagesMatchTheSet(t *testing.T) {
	set := committedSet(t)
	pages := committedPages(t)
	if problems := checkLimitPages(set, pages, committedIndex(t), 179); len(problems) > 0 {
		t.Fatalf("link check problems (run `harness-trace limits`):\n%s", strings.Join(problems, "\n"))
	}
	for page, heading := range map[string]string{
		"filesystem.md":  "## Where the built product differs from a row",
		"execution.md":   "## Jobs and terminals end with the host",
		"sandbox-ssh.md": "## What `dsh sandbox status` reports",
	} {
		if !strings.Contains(handTail(pages[page]), heading) {
			t.Errorf("%s lost its hand-written section %q", page, heading)
		}
	}
	for _, a := range limitAreas {
		if !strings.Contains(pages[limitIndexPage], fmt.Sprintf("| %s | [%s](%s) | %d |", a.Step, a.Title, a.Page, len(set.stepRows(a.Step)))) {
			t.Errorf("the index lacks the row of %s", a.Step)
		}
	}
}

// The link check names the id whose anchor is gone, a page that is stale or
// missing, and a recorded total the set does not reach.
func TestLinkCheckNamesTheMissingID(t *testing.T) {
	set := committedSet(t)
	idx := committedIndex(t)
	pages := committedPages(t)
	q3 := `<a id="UP-DEBT-found.Q3.1"></a>`
	broken := map[string]string{}
	for k, v := range pages {
		broken[k] = v
	}
	broken["sandbox-ssh.md"] = strings.Replace(pages["sandbox-ssh.md"], q3, "", 1)
	got := checkLimitPages(set, broken, idx, 179)
	want := []string{
		"47.7: docs/harness/limits/sandbox-ssh.md is not the page of the set: run harness-trace limits",
		"UP-DEBT-found.Q3.1 resolves to no anchor on docs/harness/limits/sandbox-ssh.md",
		"the record states a publication total of 179; the set has 179 ids and 178 resolve",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("problems =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	delete(broken, "vendor-contract-gaps.md")
	broken["sandbox-ssh.md"] = pages["sandbox-ssh.md"]
	got = checkLimitPages(set, broken, idx, 180)
	want = []string{
		"D-7: docs/harness/limits/vendor-contract-gaps.md is missing",
		"the record states a publication total of 180; the set has 179 ids and 177 resolve",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("problems =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A regenerated page keeps the text after its end mark and replaces the rest.
func TestHandTailSurvivesRegeneration(t *testing.T) {
	tail := "\n## Notes\n\nWritten by hand.\n"
	if got := handTail("old generated part\n" + limitEndMark + tail); got != tail {
		t.Fatalf("handTail = %q, want %q", got, tail)
	}
	if got := handTail("a page with no end mark\n"); got != "" {
		t.Fatalf("handTail of an unmarked page = %q, want none", got)
	}
}

// The committed exit table holds every id of the set once, on its group's page,
// with its surface and the asserting tests that exist in the repository. What
// is left open is only observation: rows that await the release candidate.
func TestCommittedExitTableIsComplete(t *testing.T) {
	c := repoConfig(t)
	set := committedSet(t)
	md, err := os.ReadFile(filepath.Join(c.repo, "docs", "stories", "harness-DSH-M4", "evidence", "DH-S-47.md"))
	if err != nil {
		t.Fatal(err)
	}
	if m := reRecordedTotal.FindSubmatch(md); m == nil || string(m[1]) != fmt.Sprint(len(set.Rows)) {
		t.Fatalf("recorded publication total = %q, want %d", m, len(set.Rows))
	}
	tests, err := repoTests(c.repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range checkExitTable(string(md), exitDir, set, tests) {
		if !strings.Contains(p, ": no observation run id (") {
			t.Error(p)
		}
	}
}

// A row with a product surface names the tests that assert it, and each exists;
// a row without one reads "page text only".
func TestExitTableSurfaceNamesAnExistingTest(t *testing.T) {
	const surfaced = "UP-DEBT-limit.packages.terminal.terminal.1"
	shows := limitSurfaces[surfaced].Shows
	tests := map[string]bool{"TestJobListSaysJobsEndWithTheHost": true}
	for _, tc := range []struct {
		unit, surface, test, want string
	}{
		{surfaced, shows, "`TestJobListSaysJobsEndWithTheHost`", ""},
		{surfaced, shows, "-", surfaced + ": the Test column does not name TestJobListSaysJobsEndWithTheHost, which asserts the surface"},
		{surfaced, shows, "`TestJobListSaysJobsEndWithTheHost`, `TestGone`", surfaced + ": test TestGone is not in the repository"},
		{surfaced, pageTextOnly, "-", surfaced + `: "page text only", but the product shows ` + shows},
		{surfaced, "", "`TestJobListSaysJobsEndWithTheHost`", surfaced + `: surface ""; want what the product shows, as the page states it: ` + fmt.Sprintf("%q", shows)},
		{surfaced, "-", "`TestJobListSaysJobsEndWithTheHost`", surfaced + `: surface "-"; want what the product shows, as the page states it: ` + fmt.Sprintf("%q", shows)},
		{surfaced, "jobs end", "-", surfaced + `: surface "jobs end"; want what the product shows, as the page states it: ` + fmt.Sprintf("%q", shows) + "\n" +
			surfaced + ": the Test column does not name TestJobListSaysJobsEndWithTheHost, which asserts the surface"},
		{exitWin, "a banner", "-", exitWin + `: surface "a banner", but the row has no product surface (want "page text only")`},
		{exitWin, pageTextOnly, "-", ""},
	} {
		if got := strings.Join(checkSurface(tc.unit, tc.surface, tc.test, tests), "\n"); got != tc.want {
			t.Errorf("%s %q %q: problems %q, want %q", tc.unit, tc.surface, tc.test, got, tc.want)
		}
	}
	repo, err := repoTests(repoConfig(t).repo)
	if err != nil {
		t.Fatal(err)
	}
	for unit, sf := range limitSurfaces {
		for _, name := range sf.Tests {
			if !repo[name] {
				t.Errorf("%s: surface test %s is not in the repository", unit, name)
			}
		}
	}
}

const (
	exitWin   = "UP-DEBT-limit.packages.shell.tool-pwsh.1"
	exitMac   = "UP-DEBT-limit.packages.subprocess.subprocess-local.2"
	exitAny   = "UP-DEBT-limit.packages.fs.fs.2"
	exitBoth  = "UP-DEBT-limit.packages.ssh.sandbox-ssh.1"
	exitMacWn = "UP-DEBT-limit.packages.terminal.terminal-bash.2"
)

// exitDir is the repository directory of the DH-S-47 record.
const exitDir = "docs/stories/harness-DSH-M4/evidence"

// exitPage6 is the Page, Surface and Test cells of a 47.6 row with no surface.
const exitPage6 = "[execution.md](../../../harness/limits/execution.md) | page text only | -"

func exitRecord(winCell, macCell string) string {
	return strings.Join([]string{
		"# DH-S-47",
		"",
		"## Exit table",
		"",
		"| Unit | Step | Platform | Page | Surface | Test | Observation |",
		"|---|---|---|---|---|---|---|",
		"| `" + exitAny + "` | 47.6 | any | " + exitPage6 + " | `wsl-1` |",
		"| `" + exitWin + "` | 47.6 | windows | " + exitPage6 + " | " + winCell + " |",
		"| `" + exitMac + "` | 47.6 | macos | " + exitPage6 + " | " + macCell + " |",
		"| `" + exitBoth + "` | 47.7 | linux+windows | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | `wsl-1`, `win-1` |",
		"| `" + exitMacWn + "` | 47.6 | macos+windows | " + exitPage6 + " | `win-1`; " + macosNotRun + " |",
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
		return checkExitTable(string(b), exitDir, set, nil)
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
	wrongPage := check("page.md", strings.Replace(exitRecord("`win-1`", macosNotRun), "limits/sandbox-ssh.md)", "limits/execution.md)", 1))
	if want := exitBoth + `: page link "../../../harness/limits/execution.md" resolves to docs/harness/limits/execution.md; want docs/harness/limits/sandbox-ssh.md`; len(wrongPage) != 1 || wrongPage[0] != want {
		t.Fatalf("wrong page problems = %q, want %q", wrongPage, want)
	}
	unknown := check("unknown.md", exitRecord("`win-9`", macosNotRun))
	if len(unknown) == 0 || !strings.Contains(unknown[0], "run win-9 is not in the observations") {
		t.Fatalf("unknown run problems = %q", unknown)
	}
}

// The Page cell is one relative link that resolves from the record to the
// group's page: text that only contains the page's path, a link that resolves
// elsewhere, an external URL, or an anchor of another row is a problem.
func TestExitTablePageLinkResolvesToTheGroupPage(t *testing.T) {
	const page = "sandbox-ssh.md"
	want := "docs/harness/limits/" + page
	for _, tc := range []struct{ cell, want string }{
		{"[sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md)", ""},
		{"[x](../../../harness/limits/sandbox-ssh.md#" + exitBoth + ")", ""},
		{"", exitBoth + `: page "" is not one Markdown link; want a link to ` + want},
		{"docs/harness/limits/sandbox-ssh.md", exitBoth + `: page "docs/harness/limits/sandbox-ssh.md" is not one Markdown link; want a link to ` + want},
		{"docs/harness/limits/sandbox-ssh.md.bak", exitBoth + `: page "docs/harness/limits/sandbox-ssh.md.bak" is not one Markdown link; want a link to ` + want},
		{"see [a](../../../harness/limits/sandbox-ssh.md)", exitBoth + `: page "see [a](../../../harness/limits/sandbox-ssh.md)" is not one Markdown link; want a link to ` + want},
		{"[a](../../../harness/limits/sandbox-ssh.md) [b](../../../harness/limits/sandbox-ssh.md)", exitBoth + `: page "[a](../../../harness/limits/sandbox-ssh.md) [b](../../../harness/limits/sandbox-ssh.md)" is not one Markdown link; want a link to ` + want},
		{"[a](../../../harness/limits/sandbox-ssh.md.bak)", exitBoth + `: page link "../../../harness/limits/sandbox-ssh.md.bak" resolves to docs/harness/limits/sandbox-ssh.md.bak; want ` + want},
		{"[a](../../harness/limits/sandbox-ssh.md)", exitBoth + `: page link "../../harness/limits/sandbox-ssh.md" resolves to docs/stories/harness/limits/sandbox-ssh.md; want ` + want},
		{"[a](https://example.com/docs/harness/limits/sandbox-ssh.md)", exitBoth + `: page link "https://example.com/docs/harness/limits/sandbox-ssh.md" is not a relative link in the repository; want ` + want},
		{"[a](/docs/harness/limits/sandbox-ssh.md)", exitBoth + `: page link "/docs/harness/limits/sandbox-ssh.md" is not a relative link in the repository; want ` + want},
		{"[a](../../../harness/limits/sandbox-ssh.md#" + exitWin + ")", exitBoth + `: page link "../../../harness/limits/sandbox-ssh.md#` + exitWin + `" names anchor "` + exitWin + `"; want none or ` + exitBoth},
	} {
		if got := strings.Join(checkPage(exitBoth, tc.cell, exitDir, page), "\n"); got != tc.want {
			t.Errorf("cell %q: problems %q, want %q", tc.cell, got, tc.want)
		}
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
