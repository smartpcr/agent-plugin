package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The two DH-E-BOOT-1 rows of Stage 5.4 (impl.md 22.3, TC-23s) as the bridge prints
// them (runScenario, src/harness/test/e2e/harness-DSH-M3): one leg per acceptance
// machine, leg required, the index's no-model evidence, the recorded commit and a run
// file of the leg's own.
const (
	m3S22Boot1Win     = "| DH-E-BOOT-1 | Windows 11 | acceptance | required | no-model | windows/amd64 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-BOOT-1-Windows-11-0a1b2c3.txt |\n"
	m3S22Boot1Linux   = "| DH-E-BOOT-1 | Linux | acceptance | required | no-model | linux/amd64 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-BOOT-1-Linux-0a1b2c3.txt |\n"
	m3S22Boot1Fixture = "| DH-E-BOOT-1 | Linux | acceptance | required | no-model | scratch home | 0a1b2c3 | passed | run-dh-e-boot-1.txt |\n"
)

// Scenario "BOOT-1 needs both legs" (Stage 5.4), beyond the boot1_one_leg golden:
// over boot1_one_leg (whose only blocker is the missing Windows 11 row) the two
// bridge-printed legs make ready exit 0; either leg alone names the other as owed,
// and a leg whose service was absent (not run) or that failed keeps the row open.
func TestM3S22Boot1NeedsBothLegs(t *testing.T) {
	t.Parallel()
	notRun := strings.Replace(m3S22Boot1Win, "| 0a1b2c3 | passed |", "| 0a1b2c3 | not run (windows-host absent) |", 1)
	failed := strings.Replace(m3S22Boot1Linux, "| passed |", "| failed |", 1)
	for _, tc := range []struct {
		name string
		rows string
		code int
		want []string
	}{
		{"both legs", m3S22Boot1Win + m3S22Boot1Linux, 0, []string{": ready;"}},
		{"Linux only", m3S22Boot1Linux, 1, []string{"DH-E-BOOT-1 [Windows 11] (venue acceptance, leg required) has no row"}},
		{"Windows 11 only", m3S22Boot1Win, 1, []string{"DH-E-BOOT-1 [Linux] (venue acceptance, leg required) has no row"}},
		{"Windows 11 not run", notRun + m3S22Boot1Linux, 1, []string{"DH-E-BOOT-1 [Windows 11]", "not run counts as open"}},
		{"Linux failed", m3S22Boot1Win + failed, 1, []string{"DH-E-BOOT-1 [Linux]", `"failed"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3EnteredTree(t, "boot1_one_leg")
			m3Edit(t, root, "DH-S-22", m3S22Boot1Fixture, tc.rows)
			code, stdout, stderr := m3S22Cmd(t, root)
			if code != tc.code || !m3Contains(stdout, tc.want) {
				t.Errorf("ready DH-S-22: exit %d, want %d with %q\nstdout:\n%sstderr:\n%s", code, tc.code, tc.want, stdout, stderr)
			}
			if tc.code != 0 && strings.Count(stdout, "DH-E-BOOT-1") != 1 {
				t.Errorf("want one DH-E-BOOT-1 blocker:\n%s", stdout)
			}
		})
	}
}

// m3S22Boot1Legs are the Stage 1.2 obligations of DH-E-BOOT-1, each with the GOOS of
// the machine its leg runs on (windows-host, linux-scratch-home).
var m3S22Boot1Legs = map[string]string{"Windows 11": "windows", "Linux": "linux"}

var m3S22Commit = regexp.MustCompile(`^[0-9a-f]{7}$`)

// m3S22Boot1Problems lists how the DH-E-BOOT-1 rows of a DH-S-22 record miss the
// Stage 5.4 form; none when they match it: exactly a Windows 11 and a Linux row, each
// venue acceptance, leg required, evidence no-model, passed, taken on its own OS at a
// clean recorded commit, naming its own leg's run file at that commit.
func m3S22Boot1Problems(src string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range m3Table(src, "## Scenarios") {
		if r["scenario"] != "DH-E-BOOT-1" {
			continue
		}
		v := r["variant"]
		goos, ok := m3S22Boot1Legs[v]
		if !ok {
			out = append(out, fmt.Sprintf("DH-E-BOOT-1 row with variant %q; Stage 5.4 records Windows 11 and Linux only", v))
			continue
		}
		if seen[v] {
			out = append(out, fmt.Sprintf("DH-E-BOOT-1 [%s] recorded twice", v))
		}
		seen[v] = true
		for _, c := range [][2]string{{"venue", "acceptance"}, {"leg", "required"}, {"evidence", "no-model"}, {"result", "passed"}} {
			if !strings.EqualFold(r[c[0]], c[1]) {
				out = append(out, fmt.Sprintf("DH-E-BOOT-1 [%s]: %s %q, want %q", v, c[0], r[c[0]], c[1]))
			}
		}
		if !strings.HasPrefix(r["environment"], goos+"/") {
			out = append(out, fmt.Sprintf("DH-E-BOOT-1 [%s]: environment %q was not taken on %s", v, r["environment"], goos))
		}
		commit := r["commit"]
		if !m3S22Commit.MatchString(commit) {
			out = append(out, fmt.Sprintf("DH-E-BOOT-1 [%s]: commit %q is not a clean seven-character commit", v, commit))
		}
		if want := "evidence/runs/DH-S-22-DH-E-BOOT-1-" + strings.ReplaceAll(v, " ", "-") + "-" + commit + ".txt"; r["artifacts"] != want {
			out = append(out, fmt.Sprintf("DH-E-BOOT-1 [%s]: artifacts %q, want the leg's run file %q", v, r["artifacts"], want))
		}
	}
	for _, v := range []string{"Windows 11", "Linux"} {
		if !seen[v] {
			out = append(out, fmt.Sprintf("DH-E-BOOT-1 [%s] has no row", v))
		}
	}
	return out
}

// The row oracle over the two Stage 5.4 rows and damaged copies of them, so it is not
// vacuous while the repository holds no DH-S-22 record.
func TestM3S22Boot1RowOracle(t *testing.T) {
	const head = "## Scenarios\n\n| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"
	good := head + m3S22Boot1Win + m3S22Boot1Linux
	damage := func(old, new string) string {
		if strings.Count(good, old) != 1 {
			t.Fatalf("%q occurs %d times in the good record, want 1", old, strings.Count(good, old))
		}
		return strings.Replace(good, old, new, 1)
	}
	for _, tc := range []struct {
		name, src, want string
	}{
		{"both legs", good, ""},
		{"Windows 11 missing", head + m3S22Boot1Linux, "DH-E-BOOT-1 [Windows 11] has no row"},
		{"Linux twice", good + m3S22Boot1Linux, "DH-E-BOOT-1 [Linux] recorded twice"},
		{"browser variant", good + strings.Replace(m3S22Boot1Linux, "| Linux |", "| chromium |", 1), `variant "chromium"`},
		{"plain Windows", damage("| Windows 11 | acceptance", "| Windows | acceptance") + m3S22Boot1Win, `variant "Windows"`},
		{"replay evidence", damage("| no-model | linux/amd64", "| replay | linux/amd64"), `[Linux]: evidence "replay", want "no-model"`},
		{"recorded leg", damage("| Windows 11 | acceptance | required |", "| Windows 11 | acceptance | recorded |"), `[Windows 11]: leg "recorded", want "required"`},
		{"guarded venue", damage("| Linux | acceptance |", "| Linux | guarded |"), `[Linux]: venue "guarded", want "acceptance"`},
		{"not run", damage("| 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-BOOT-1-Windows-11", "| 0a1b2c3 | not run (windows-host absent) | evidence/runs/DH-S-22-DH-E-BOOT-1-Windows-11"), `[Windows 11]: result "not run (windows-host absent)", want "passed"`},
		{"Linux leg on Windows", damage("| no-model | linux/amd64 |", "| no-model | windows/amd64 |"), `[Linux]: environment "windows/amd64" was not taken on linux`},
		{"dirty tree", damage("| linux/amd64 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-BOOT-1-Linux-0a1b2c3.txt", "| linux/amd64 | 0a1b2c3+dirty | passed | evidence/runs/DH-S-22-DH-E-BOOT-1-Linux-0a1b2c3+dirty.txt"), `[Linux]: commit "0a1b2c3+dirty" is not a clean`},
		{"shared run file", damage("DH-S-22-DH-E-BOOT-1-Linux-0a1b2c3.txt", "DH-S-22-DH-E-BOOT-1-Windows-11-0a1b2c3.txt"), `[Linux]: artifacts "evidence/runs/DH-S-22-DH-E-BOOT-1-Windows-11-0a1b2c3.txt"`},
		{"run file of another commit", damage("Windows-11-0a1b2c3.txt", "Windows-11-1111111.txt"), `[Windows 11]: artifacts`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := m3S22Boot1Problems(tc.src)
			switch {
			case tc.want == "" && len(got) != 0:
				t.Errorf("want no problems, got %q", got)
			case tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)):
				t.Errorf("want one problem with %q, got %q", tc.want, got)
			}
		})
	}
}

// m3S22Runs is where the bridge writes run files, relative to the repository root
// (brgRuns, src/harness/test/e2e/harness-DSH-M3/bridge_test.go). A row's Artifacts
// cell names its file as evidence/runs/<name>, relative to the story directory
// docs/stories/harness-DSH-M3, not to the record's own evidence directory.
const m3S22Runs = "docs/stories/harness-DSH-M3/evidence/runs"

// m3S22Boot1RunProblems lists how the run files the DH-E-BOOT-1 rows of a DH-S-22
// record name (resolved under root's m3S22Runs) fail to carry those rows: each
// must exist, read "result: passed" and hold the row: line the bridge printed, equal
// to the record's row, so a row is only inserted as the run printed it.
func m3S22Boot1RunProblems(root, src string) []string {
	var out []string
	for _, line := range strings.Split(src, "\n") {
		row := strings.TrimSpace(line)
		if !strings.HasPrefix(row, "| DH-E-BOOT-1 |") {
			continue
		}
		cells := strings.Split(strings.Trim(row, "|"), "|")
		file := strings.TrimSpace(cells[len(cells)-1])
		name, ok := strings.CutPrefix(file, "evidence/runs/")
		if !ok || name == "" || strings.ContainsAny(name, `/\`) {
			out = append(out, fmt.Sprintf("%s is not a run file under evidence/runs/", file))
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(m3S22Runs), name))
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %v", file, err))
			continue
		}
		text := strings.ReplaceAll(string(b), "\r\n", "\n")
		if !strings.Contains(text, "\nresult: passed\n") {
			out = append(out, fmt.Sprintf("%s does not read result: passed", file))
		}
		if !strings.Contains(text, "\nrow: "+row+"\n") {
			out = append(out, fmt.Sprintf("%s does not carry the recorded row %q", file, row))
		}
	}
	return out
}

// The run-file check over a scratch repository laid out as the bridge writes it (run
// files under m3S22Runs, the record beside them in the evidence directory): a row
// copied from its run file passes; a missing file, a file only under the record's
// directory joined with the cell (evidence/evidence/runs), a failed run, a row edited
// after the run or a cell outside evidence/runs does not.
func TestM3S22Boot1RunFiles(t *testing.T) {
	win, linux := strings.TrimSuffix(m3S22Boot1Win, "\n"), strings.TrimSuffix(m3S22Boot1Linux, "\n")
	run := func(row, result string) string {
		return "DH-S-22 DH-E-BOOT-1 TestFailedLaunchFailsLoudlyAndServingOneServes\ncommit: 0a1b2c3 (tree clean)\nexit: 0\nresult: " + result + "\nrow: " + row + "\n\nevidence:\n"
	}
	const winName = "DH-S-22-DH-E-BOOT-1-Windows-11-0a1b2c3.txt"
	if bridge, err := os.ReadFile(filepath.Join("..", "..", "src", "harness", "test", "e2e", "harness-DSH-M3", "bridge_test.go")); err == nil {
		if !regexp.MustCompile(`\bbrgRuns\s*=\s*"` + regexp.QuoteMeta(m3S22Runs) + `"`).Match(bridge) {
			t.Fatalf("the bridge no longer writes run files under %s (brgRuns)", m3S22Runs)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, winRun, winDir, record, want string
	}{
		{"copied rows", run(win, "passed"), m3S22Runs, win + "\n" + linux + "\n", ""},
		{"failed run", run(win, "failed"), m3S22Runs, win + "\n" + linux + "\n", "does not read result: passed"},
		{"edited row", run(win, "passed"), m3S22Runs, strings.Replace(win, "windows/amd64", "windows/arm64", 1) + "\n" + linux + "\n", "does not carry the recorded row"},
		{"no run file", "", m3S22Runs, win + "\n" + linux + "\n", winName + ": "},
		{"doubled evidence directory", run(win, "passed"), "docs/stories/harness-DSH-M3/evidence/evidence/runs", win + "\n" + linux + "\n", winName + ": "},
		{"outside evidence/runs", run(win, "passed"), m3S22Runs, strings.Replace(win, "evidence/runs/"+winName, "runs/"+winName, 1) + "\n" + linux + "\n", "is not a run file under evidence/runs/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{filepath.Join(m3S22Runs, "DH-S-22-DH-E-BOOT-1-Linux-0a1b2c3.txt"): run(linux, "passed")}
			if tc.winRun != "" {
				files[filepath.Join(tc.winDir, winName)] = tc.winRun
			}
			for p, text := range files {
				p = filepath.Join(root, filepath.FromSlash(p))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got := m3S22Boot1RunProblems(root, tc.record)
			switch {
			case tc.want == "" && len(got) != 0:
				t.Errorf("want no problems, got %q", got)
			case tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)):
				t.Errorf("want one problem with %q, got %q", tc.want, got)
			}
		})
	}
}

// Scenarios "Windows 11 leg" and "Linux leg" (Stage 5.4), their record half over the
// live repository, state-relative as TestM3S22Webapp5LiveRows: the live index gives
// DH-E-BOOT-1 credential none and no-model evidence; once ready DH-S-22 exits 0 over
// evidence/DH-S-22.md, its DH-E-BOOT-1 rows are the two Stage 5.4 legs, each carried
// by its run file under evidence/runs. While the record does not exist, the M3 entry
// must still refuse (M3-DEC-1), so no leg may yet have run.
func TestM3S22Boot1LiveRows(t *testing.T) {
	root := filepath.Join("..", "..")
	live, err := os.ReadFile(filepath.Join(root, "test", "harness", "acceptance-index.yaml"))
	if err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	const entry = "    - id: DH-E-BOOT-1\n      authored: DH-S-6\n      credential: none\n      evidence: no-model\n"
	if !strings.Contains(strings.ReplaceAll(string(live), "\r\n", "\n"), entry) {
		t.Fatalf("the live index no longer gives DH-E-BOOT-1 credential none and no-model evidence:\nwant %q", entry)
	}
	b, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md"))
	if os.IsNotExist(err) {
		code, stdout, stderr := m3S22Entry(t, root)
		if code == 0 {
			t.Fatalf("the DH-S-22 entry holds but evidence/DH-S-22.md is missing; its DH-E-BOOT-1 legs are owed\n%s%s", stdout, stderr)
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
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, p := range append(m3S22Boot1Problems(src), m3S22Boot1RunProblems(root, src)...) {
		t.Errorf("ready exits 0 but the live DH-S-22 record misses the Stage 5.4 form: %s", p)
	}
}
