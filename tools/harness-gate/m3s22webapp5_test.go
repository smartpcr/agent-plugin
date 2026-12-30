package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The two DH-E-WEBAPP-5 rows of Stage 5.2 (impl.md 22.1, TC-19s) in the form the
// stage records them: one per hosted OS, leg required, evidence replay, each with its
// own run link.
const (
	m3S22Webapp5Linux   = "| DH-E-WEBAPP-5 | Linux | acceptance | required | replay | hosted ubuntu-latest, no model key, no cached home | 0a1b2c3 | passed | https://github.com/o/r/actions/runs/1/job/11 |\n"
	m3S22Webapp5Windows = "| DH-E-WEBAPP-5 | Windows | acceptance | required | replay | hosted windows-latest, no model key, no cached home | 0a1b2c3 | passed | https://github.com/o/r/actions/runs/1/job/12 |\n"
	m3S22Webapp5Fixture = "| DH-E-WEBAPP-5 | Linux | acceptance | required | no-model | scratch home | 0a1b2c3 | passed | run-dh-e-webapp-5.txt |\n"
)

// m3S22Cmd is `ready --story harness:DSH-M3 --stage DH-S-22 --root root`.
func m3S22Cmd(t *testing.T, root string) (int, string, string) {
	t.Helper()
	return runClosureGate(t, "ready", "--story", "harness:DSH-M3", "--stage", "DH-S-22", "--root", root)
}

// m3S22Webapp5Tree is multi_browser entered over m2_closed, with the DH-E-WEBAPP-5
// entry of its index given the evidence kind of the live index (replay, tech-spec sec.
// 4.2 row 22.1). The committed fixture indexes predate that entry and read no-model;
// they stay immutable (Stage 1.2), so the overlay is made on the temp copy only.
func m3S22Webapp5Tree(t *testing.T) string {
	t.Helper()
	live, err := os.ReadFile(filepath.Join("..", "..", "test", "harness", "acceptance-index.yaml"))
	if err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	const liveEntry = "    - id: DH-E-WEBAPP-5\n      authored: DH-S-21\n      credential: none\n      evidence: replay\n"
	if !strings.Contains(strings.ReplaceAll(string(live), "\r\n", "\n"), liveEntry) {
		t.Fatalf("the live index no longer gives DH-E-WEBAPP-5 replay evidence:\nwant %q", liveEntry)
	}
	root := m3EnteredTree(t, "multi_browser")
	idx := filepath.Join(root, "test", "harness", "acceptance-index.yaml")
	b, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	const fixtureEntry = "    - id: DH-E-WEBAPP-5\n      authored: DH-S-19\n      credential: none\n      evidence: no-model\n"
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	if strings.Count(src, fixtureEntry) != 1 {
		t.Fatalf("%s holds %d %q, want 1", idx, strings.Count(src, fixtureEntry), fixtureEntry)
	}
	if err := os.WriteFile(idx, []byte(strings.Replace(src, fixtureEntry, liveEntry, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// Scenario "Row needs both OS runs" (Stage 5.2), beyond the multi_browser golden: the
// DH-E-WEBAPP-5 obligation is met only by a Linux and a Windows row together. Over
// multi_browser (whose only blocker is the missing Windows row) with the live index's
// replay kind, the two Stage 5.2 rows make ready exit 0; either row alone, or a
// Windows row that did not run, names the OS row still owed.
func TestM3S22Webapp5NeedsBothOSRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rows string
		code int
		want []string
	}{
		{"both OS rows", m3S22Webapp5Linux + m3S22Webapp5Windows, 0, []string{": ready;"}},
		{"Linux only", m3S22Webapp5Linux, 1, []string{"DH-E-WEBAPP-5 [Windows] (venue acceptance, leg required) has no row"}},
		{"Windows only", m3S22Webapp5Windows, 1, []string{"DH-E-WEBAPP-5 [Linux] (venue acceptance, leg required) has no row"}},
		{"Windows not run", m3S22Webapp5Linux + strings.Replace(m3S22Webapp5Windows, "| 0a1b2c3 | passed |", "|  | not run (runner down) |", 1), 1,
			[]string{"DH-E-WEBAPP-5 [Windows]", "not run counts as open"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3S22Webapp5Tree(t)
			m3Edit(t, root, "DH-S-22", m3S22Webapp5Fixture, tc.rows)
			code, stdout, stderr := m3S22Cmd(t, root)
			if code != tc.code || !m3Contains(stdout, tc.want) {
				t.Errorf("ready DH-S-22: exit %d, want %d with %q\nstdout:\n%sstderr:\n%s", code, tc.code, tc.want, stdout, stderr)
			}
			if tc.code != 0 && strings.Count(stdout, "DH-E-WEBAPP-5") != 1 {
				t.Errorf("want one DH-E-WEBAPP-5 blocker:\n%s", stdout)
			}
		})
	}
}

// actionsRunLink is a GitHub Actions job (or run) link, the run link of a hosted lane.
var actionsRunLink = regexp.MustCompile(`^https://github\.com/[^/\s]+/[^/\s]+/actions/runs/\d+(/job/\d+)?$`)

// Scenario "Clean runners pass keyless" (Stage 5.2), its record half over the live
// repository, state-relative. The gate takes any evidence kind for a replay index
// entry (M3-C-6), so the stage's own obligations are asserted here: once ready
// DH-S-22 exits 0 over evidence/DH-S-22.md, its DH-E-WEBAPP-5 table holds exactly a
// Linux and a Windows row, each leg required, evidence replay, result passed, with its
// own Actions run link. A record that exists while the stage is still open (rows absent
// or not run, other stages in progress) is logged, not failed, as in
// TestM3ReadyBuiltLiveRecordS21. While the record does not exist, the M3 entry must still refuse (M3-DEC-1:
// no Phase 5 record precedes it), so the check is never vacuous by omission.
func TestM3S22Webapp5LiveRows(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md"))
	if os.IsNotExist(err) {
		code, stdout, stderr := m3S22Entry(t, root)
		if code == 0 {
			t.Fatalf("the DH-S-22 entry holds but evidence/DH-S-22.md is missing; its DH-E-WEBAPP-5 rows are owed\n%s%s", stdout, stderr)
		}
		if p := m3S22EntryRefusalProblem(code, stdout, stderr); p != "" {
			t.Fatal(p)
		}
		t.Logf("no live DH-S-22 record; the entry refuses on its prerequisites, as M3-DEC-1 requires")
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := m3S22Cmd(t, root)
	t.Logf("live ready DH-S-22 (exit %d):\n%s%s", code, stdout, stderr)
	if code != 0 {
		return
	}
	for _, p := range m3S22Webapp5Problems(strings.ReplaceAll(string(b), "\r\n", "\n")) {
		t.Errorf("ready exits 0 but the live DH-S-22 record misses the Stage 5.2 form: %s", p)
	}
}

// m3S22Entry is `entry --story harness:DSH-M3 --stage DH-S-22 --root root`.
func m3S22Entry(t *testing.T, root string) (int, string, string) {
	t.Helper()
	return runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--stage", "DH-S-22", "--root", root)
}

// m3S22EntryRefusal heads the output of an entry that refuses on unmet prerequisites.
const m3S22EntryRefusal = `harness-gate entry: harness:DSH-M3 DH-S-22: the entry does not hold (M3-DEC-1; impl.md DH-S-22 "Entry"); no run may start, `

// m3S22EntryRefusalProblem is "" when a non-zero entry result is a refusal on unmet
// prerequisites: exit 1, nothing on stderr, the DH-S-22 refusal head and at least one
// blocker. Exit 2 (usage error, unreadable record or index; runEntry) proves nothing.
func m3S22EntryRefusalProblem(code int, stdout, stderr string) string {
	switch {
	case code != 1 || stderr != "":
		return fmt.Sprintf("entry could not be evaluated (exit %d, want 1 refusing on prerequisites)\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
	case !strings.HasPrefix(stdout, m3S22EntryRefusal) || !strings.Contains(stdout, "\n  - "):
		return fmt.Sprintf("entry exit 1 without the DH-S-22 prerequisite refusal and its blockers\nwant prefix %q\nstdout:\n%s", m3S22EntryRefusal, stdout)
	}
	return ""
}

// The refusal check over real entry runs: a tree whose S22 prerequisites are unmet is a
// refusal; the same tree with its index unreadable (exit 2) is not, so a broken index
// cannot stand in for the refusal TestM3S22Webapp5LiveRows relies on.
func TestM3S22EntryRefusalProblem(t *testing.T) {
	root := closureTree(t, filepath.Join("testdata", "entry", "m3", "m2_closed_s21_open"))
	code, stdout, stderr := m3S22Entry(t, root)
	if p := m3S22EntryRefusalProblem(code, stdout, stderr); p != "" {
		t.Errorf("m2_closed_s21_open: %s", p)
	}
	idx := filepath.Join(root, "test", "harness", "acceptance-index.yaml")
	if err := os.WriteFile(idx, []byte("stages: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = m3S22Entry(t, root)
	if code != 2 {
		t.Fatalf("entry over an unreadable index: exit %d, want 2\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
	}
	if m3S22EntryRefusalProblem(code, stdout, stderr) == "" {
		t.Error("exit 2 over an unreadable index was taken as a prerequisite refusal")
	}
	if m3S22EntryRefusalProblem(1, "harness-gate entry: something else\n  - x\n", "") == "" {
		t.Error("exit 1 without the DH-S-22 refusal head was taken as a prerequisite refusal")
	}
}

// m3S22Webapp5Problems lists how the DH-E-WEBAPP-5 rows of a DH-S-22 record miss the
// Stage 5.2 form; none when they match it.
func m3S22Webapp5Problems(src string) []string {
	var out []string
	links := map[string]string{}
	for _, r := range m3Table(src, "## Scenarios") {
		if r["scenario"] != "DH-E-WEBAPP-5" {
			continue
		}
		v := r["variant"]
		if v != "Linux" && v != "Windows" {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 row with variant %q; Stage 5.2 records Linux and Windows only", v))
			continue
		}
		if _, dup := links[v]; dup {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s] recorded twice", v))
		}
		for _, c := range [][2]string{{"leg", "required"}, {"evidence", "replay"}, {"result", "passed"}} {
			if !strings.EqualFold(r[c[0]], c[1]) {
				out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: %s %q, want %q", v, c[0], r[c[0]], c[1]))
			}
		}
		runner, other := "ubuntu-latest", "windows-latest"
		if v == "Windows" {
			runner, other = other, runner
		}
		env := strings.ToLower(r["environment"])
		for _, want := range []string{runner, "no model key", "no cached home"} {
			if !strings.Contains(env, want) {
				out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: environment %q does not name %q", v, r["environment"], want))
			}
		}
		if strings.Contains(env, runner) && strings.Contains(env, other) {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: environment %q names the other OS runner %q", v, r["environment"], other))
		}
		if !actionsRunLink.MatchString(r["artifacts"]) {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s]: artifacts %q is not a hosted-runner run link", v, r["artifacts"]))
		}
		links[v] = r["artifacts"]
	}
	for _, v := range []string{"Linux", "Windows"} {
		if _, ok := links[v]; !ok {
			out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 [%s] has no row", v))
		}
	}
	if l, w := links["Linux"], links["Windows"]; l != "" && l == w {
		out = append(out, fmt.Sprintf("DH-E-WEBAPP-5 Linux and Windows rows share the run link %q; each OS records its own", l))
	}
	return out
}

// The live-row oracle itself, over the two Stage 5.2 rows and damaged copies of them,
// so it is not vacuous while the repository holds no DH-S-22 record.
func TestM3S22Webapp5RowOracle(t *testing.T) {
	const head = "## Scenarios\n\n| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"
	good := head + m3S22Webapp5Linux + m3S22Webapp5Windows
	damage := func(old, new string) string {
		if strings.Count(good, old) != 1 {
			t.Fatalf("%q occurs %d times in the good record, want 1", old, strings.Count(good, old))
		}
		return strings.Replace(good, old, new, 1)
	}
	for _, tc := range []struct {
		name, src, want string
	}{
		{"both rows", good, ""},
		{"Windows missing", head + m3S22Webapp5Linux, "DH-E-WEBAPP-5 [Windows] has no row"},
		{"Windows twice", good + m3S22Webapp5Windows, "DH-E-WEBAPP-5 [Windows] recorded twice"},
		{"other variant", good + strings.Replace(m3S22Webapp5Windows, "| Windows |", "| chromium |", 1), `variant "chromium"`},
		{"no-model evidence", damage("| replay | hosted windows", "| no-model | hosted windows"), `[Windows]: evidence "no-model", want "replay"`},
		{"recorded leg", damage("| Linux | acceptance | required |", "| Linux | acceptance | recorded |"), `[Linux]: leg "recorded", want "required"`},
		{"failed", damage("| passed | https://github.com/o/r/actions/runs/1/job/12", "| failed | https://github.com/o/r/actions/runs/1/job/12"), `[Windows]: result "failed", want "passed"`},
		{"local artifact", damage("https://github.com/o/r/actions/runs/1/job/12", "run-dh-e-webapp-5.txt"), "not a hosted-runner run link"},
		{"shared run link", damage("/job/12 |", "/job/11 |"), "share the run link"},
		{"Linux on windows runner", damage("hosted ubuntu-latest, no model key, no cached home", "hosted windows-latest, no model key, no cached home"), `[Linux]: environment "hosted windows-latest, no model key, no cached home" does not name "ubuntu-latest"`},
		{"self-hosted runner", damage("hosted windows-latest, no model key, no cached home", "self-hosted, no model key, no cached home"), `[Windows]: environment "self-hosted, no model key, no cached home" does not name "windows-latest"`},
		{"model key present", damage("hosted ubuntu-latest, no model key, no cached home", "hosted ubuntu-latest, scratch home, no cached home"), `does not name "no model key"`},
		{"cached home", damage("hosted windows-latest, no model key, no cached home", "hosted windows-latest, no model key"), `does not name "no cached home"`},
		{"both runners", damage("hosted ubuntu-latest, no model key", "hosted ubuntu-latest or windows-latest, no model key"), `[Linux]: environment "hosted ubuntu-latest or windows-latest, no model key, no cached home" names the other OS runner "windows-latest"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := m3S22Webapp5Problems(tc.src)
			switch {
			case tc.want == "" && len(got) != 0:
				t.Errorf("want no problems, got %q", got)
			case tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)):
				t.Errorf("want one problem with %q, got %q", tc.want, got)
			}
		})
	}
}
