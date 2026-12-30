package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m3EntryTree is testdata/entry/m3/<name> copied into a temporary root.
func m3EntryTree(t *testing.T, name string) string {
	t.Helper()
	return closureTree(t, filepath.Join("testdata", "entry", "m3", name))
}

// assertGolden compares got with testdata/entry/m3/<name>.golden, rewriting it under
// -update (refused under CI).
func assertGolden(t *testing.T, name, got string) {
	t.Helper()
	golden := filepath.Join("testdata", "entry", "m3", name+".golden")
	if *updateGolden {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI: regenerate the golden locally and review the diff")
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update locally to create it): %v", err)
	}
	if norm := strings.ReplaceAll(string(want), "\r\n", "\n"); norm != got {
		t.Errorf("output differs from %s\n--- got\n%s--- want\n%s", golden, got, norm)
	}
}

// Scenario "Closed status lines do not satisfy entry" (implementation-plan Stage 1.3):
// seven M2 records reading closed, a complete M2 closure table and built-through
// DH-S-18 still refuse entry, naming the open M1 record, the M2 milestone refusal for
// DH-E-STORE-1 [Linux (WSL)] and the declaration, and no M2 status-line condition.
func TestM3EntryStatusOnlyGolden(t *testing.T) {
	code, stdout, stderr := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", m3EntryTree(t, "m2_status_only"))
	if code != 1 || stderr != "" {
		t.Errorf("exit %d, want 1; stderr:\n%s", code, stderr)
	}
	assertGolden(t, "m2_status_only", stdout)
	lines := conditionLines(stdout)
	for _, want := range []string{"harness:DSH-M2 entry: DH-S-4: ", "M2 refused: guarded scenarios of DH-S-16: DH-E-STORE-1 [Linux (WSL)]", `reads "M2 reached: no"`} {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, want) }) {
			t.Errorf("no condition names %q:\n%s", want, stdout)
		}
	}
	if len(lines) != 3 || slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "DH-S-1") }) {
		t.Errorf("want exactly the three conditions and no M2 status line:\n%s", stdout)
	}
}

// Scenario "S22 entry needs DH-S-21 built with 21.13 passed" (Stage 1.3): with M2
// closed, --stage DH-S-22 is refused while the 21.13 rows read not run; m2_closed
// enters the story.
func TestM3StageEntryGolden(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--stage", "DH-S-22", "--root", m3EntryTree(t, "m2_closed_s21_open"))
	if code != 1 || stderr != "" {
		t.Errorf("m2_closed_s21_open --stage DH-S-22: exit %d, want 1; stderr:\n%s", code, stderr)
	}
	assertGolden(t, "m2_closed_s21_open", stdout)
	for _, id := range []string{"DH-E-HUMAN-2", "DH-E-BOOT-2"} {
		if !strings.Contains(stdout, id) {
			t.Errorf("the stage entry does not name %s:\n%s", id, stdout)
		}
	}
	if code, stdout, stderr := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", m3EntryTree(t, "m2_closed_s21_open")); code != 0 {
		t.Errorf("m2_closed_s21_open without --stage: exit %d, want 0\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", m3EntryTree(t, "m2_closed"))
	if code != 0 || !strings.Contains(stdout, "harness:DSH-M2 is closed") {
		t.Errorf("m2_closed: exit %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// Scenario "Records refused while entry is unmet" (Stage 1.3): m2_open plus one M3
// record refuses ready, close and records for harness:DSH-M3, naming the evidence
// file and every unmet entry condition. The M2 commands are unchanged (their goldens).
func TestM3RecordsRefusedBeforeEntry(t *testing.T) {
	t.Parallel()
	root := m3EntryTree(t, "m2_open")
	s19 := filepath.Join("testdata", "closure", "m3", "ready_open", "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-19.md")
	src, err := os.ReadFile(s19)
	if err != nil {
		t.Fatal(err)
	}
	ev := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence")
	if err := os.MkdirAll(ev, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ev, "DH-S-19.md"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, cmd := range [][]string{
		{"entry", "--story", "harness:DSH-M3"},
		{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
		{"close", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
		{"records", "--story", "harness:DSH-M3"},
	} {
		code, stdout, stderr := runClosureGate(t, append(cmd, "--root", root)...)
		if code != 1 || stderr != "" {
			t.Errorf("%s: exit %d, want 1; stderr:\n%s", strings.Join(cmd, " "), code, stderr)
		}
		if cmd[0] != "entry" && (!strings.Contains(stdout, "records may not precede entry (M3-DEC-1): docs/stories/harness-DSH-M3/evidence/DH-S-19.md") || !strings.Contains(stdout, "entry: DH-S-17: ")) {
			t.Errorf("%s does not refuse the record naming the unmet entry:\n%s", strings.Join(cmd, " "), stdout)
		}
		b.WriteString("$ harness-gate " + strings.Join(cmd, " ") + "\n" + stdout)
	}
	assertGolden(t, "m2_open", b.String())
}

func TestM3EntryUsage(t *testing.T) {
	root := m3EntryTree(t, "m2_closed")
	for _, args := range [][]string{
		{"--story", "harness:DSH-M3", "--stage", "DH-S-19"},
		{"--story", "harness:DSH-M2", "--stage", "DH-S-22"},
	} {
		if code, _, stderr := runClosureGate(t, append(append([]string{"entry"}, args...), "--root", root)...); code != 2 || !strings.Contains(stderr, "--stage") {
			t.Errorf("entry %v: exit %d, want 2 naming --stage; stderr:\n%s", args, code, stderr)
		}
	}
}

// Scenario "Live entry result agrees with live records" (Stage 1.3): whatever the
// state of the committed M1 and M2 records, closure records and index, the M3 entry
// passes if and only if the M2 entry passes, the seven M2 records read closed, the M2
// closure record lists every M2 deliverable, the M2 milestone holds with "M2 reached:
// yes" and built-through is at least DH-S-18; otherwise it names exactly those unmet.
func TestM3EntryLiveAgreesWithRecords(t *testing.T) {
	t.Parallel()
	code, stdout := assertM3EntryAgrees(t, filepath.Join("..", ".."))
	t.Logf("live M3 entry (exit %d):\n%s", code, stdout)
}

func TestM3EntryOracleOverFixtures(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"m2_open", "m2_status_only", "m2_closed", "m2_closed_s21_open"} {
		t.Run(tree, func(t *testing.T) { assertM3EntryAgrees(t, m3EntryTree(t, tree)) })
	}
}

// assertM3EntryAgrees runs the M3 entry on root and checks each group of conditions
// against what the files under root say, read without the closure package: the M2
// entry's own output (itself checked by entryOracle), the M2 status lines, the M2
// closure table, the milestone's records and guarded rows, the declaration line and
// built-through.
func assertM3EntryAgrees(t *testing.T, root string) (int, string) {
	t.Helper()
	m2Code, m2Out := assertEntryAgrees(t, root)
	code, stdout, stderr := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", root)
	if code == 2 {
		t.Fatalf("entry exits 2: %s", stderr)
	}
	e := closure.Entries["harness:DSH-M3"]
	ev := filepath.Join(root, "docs", "stories", "harness-DSH-M2", "evidence")
	closurePath := closure.ClosureRecordPath(e.Prior)
	var required, stages, closureLines, refused []string
	var declared, closureMissing, low bool
	for _, l := range conditionLines(stdout) {
		switch {
		case strings.HasPrefix(l, "harness:DSH-M2 entry: "):
			required = append(required, strings.TrimPrefix(l, "harness:DSH-M2 entry: "))
		case strings.HasPrefix(l, "DH-S-"):
			stages = append(stages, l[:strings.Index(l, ":")])
		case strings.HasPrefix(l, "no "+e.Prior+" closure record "):
			closureMissing = true
		case strings.HasPrefix(l, closurePath+": "):
			closureLines = append(closureLines, l)
		case strings.HasPrefix(l, "M2 refused: "):
			refused = append(refused, l)
		case strings.HasPrefix(l, closurePath+":"):
			declared = true
		case strings.HasPrefix(l, "built-through in "), strings.HasPrefix(l, "no acceptance index "):
			low = true
		default:
			t.Errorf("unexpected condition %q", l)
		}
	}
	if want := conditionLines(m2Out); (m2Code == 0) != (len(required) == 0) || strings.Join(required, "\n") != strings.Join(want, "\n") {
		t.Errorf("M2 entry conditions %q; the M2 entry itself names %q", required, want)
	}
	var notClosed []string
	for _, s := range e.PriorStages {
		if !liveStatusClosed(t, filepath.Join(ev, s+".md")) {
			notClosed = append(notClosed, s)
		}
	}
	if strings.Join(stages, ",") != strings.Join(notClosed, ",") {
		t.Errorf("M2 records named %v, the oracle finds not closed %v", stages, notClosed)
	}
	src, err := os.ReadFile(filepath.Join(ev, "closure.md"))
	if closureMissing != (err != nil) {
		t.Errorf("closure-missing named %v; the record exists %v", closureMissing, err == nil)
	}
	issues := oracleClosureIssues(string(src), e.Deliverables)
	if err == nil && len(closureLines) != len(issues) {
		t.Errorf("%d closure-table conditions, the oracle finds %d %v", len(closureLines), len(issues), issues)
	}
	// The milestone: each of DH-S-17 and DH-S-18 closed in its mode (the status line,
	// and the stage's own close command, which judges its owed rows and evidence), and
	// every owed step 16.8 guarded row passed with its evidence. Each failing part has
	// a token; the "M2 refused:" lines must name each token and nothing else.
	var milestoneOpen []string
	for _, s := range []string{"DH-S-17", "DH-S-18"} {
		if !liveStatusClosed(t, filepath.Join(ev, s+".md")) {
			milestoneOpen = append(milestoneOpen, s+" ")
			continue
		}
		if c, _, _ := runClosureGate(t, "close", "--story", e.Prior, "--stage", s, "--root", root); c != 0 {
			milestoneOpen = append(milestoneOpen, s+" ")
		}
	}
	milestoneOpen = append(milestoneOpen, oracleGuardedNotPassed(filepath.Join(ev, "DH-S-16.md"))...)
	for _, tok := range milestoneOpen {
		if !slices.ContainsFunc(refused, func(l string) bool { return strings.Contains(l, tok) }) {
			t.Errorf("no M2 milestone condition names %q:\n%s", tok, strings.Join(refused, "\n"))
		}
	}
	for _, l := range refused {
		if !slices.ContainsFunc(milestoneOpen, func(tok string) bool { return strings.Contains(l, tok) }) {
			t.Errorf("M2 milestone condition %q names nothing the oracle finds open %q", l, milestoneOpen)
		}
	}
	reached := oracleDeclaration(string(src))
	// A yes line is judged only once the milestone holds (its problems would repeat
	// the milestone conditions), so only those two cases are fixed here.
	if err == nil && ((reached != "yes" && !declared) || (reached == "yes" && len(refused) > 0 && declared)) {
		t.Errorf("declaration %q, declaration condition named %v", reached, declared)
	}
	bt := oracleBuiltThrough(t, root)
	if low != (bt < 18) {
		t.Errorf("built-through DH-S-%d, built-through condition named %v", bt, low)
	}
	met := m2Code == 0 && len(notClosed) == 0 && err == nil && len(issues) == 0 && len(milestoneOpen) == 0 && reached == "yes" && bt >= 18
	if (code == 0) != met {
		t.Errorf("M3 entry exits %d but the oracle finds the conditions met=%v\n%s", code, met, stdout)
	}
	return code, stdout
}

// oracleOwedGuarded are the step 16.8 guarded rows DH-S-16 owes (impl.md 16.8; M2
// tech-spec): each scenario on Linux (WSL), Windows and macOS, DH-E-STORE-2 on Linux
// (WSL) only.
var oracleOwedGuarded = []string{
	"DH-E-STORE-1 [Linux (WSL)]", "DH-E-STORE-1 [Windows]", "DH-E-STORE-1 [macOS]",
	"DH-E-STORE-2 [Linux (WSL)]",
	"DH-E-STORE-6 [Linux (WSL)]", "DH-E-STORE-6 [Windows]", "DH-E-STORE-6 [macOS]",
	"DH-E-FS-3 [Linux (WSL)]", "DH-E-FS-3 [Windows]", "DH-E-FS-3 [macOS]",
}

var oracleSHA = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// oracleGuardedNotPassed returns "<id> [<variant>]" for each owed guarded row of the
// DH-S-16 record's "## Scenarios" table that has no row, more than one, or a row that
// is not passed with an environment, a commit SHA and artifacts; a macOS row may read
// "out of scope (platforms-windows-wsl)" (owner decision M1 OWNER-1). A missing record
// owes all of them, named "DH-S-16".
func oracleGuardedNotPassed(path string) []string {
	src, err := os.ReadFile(path)
	if err != nil {
		return []string{"DH-S-16"}
	}
	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "## Scenarios" })
	rows := map[string][]map[string]string{}
	if start >= 0 {
		var header []string
		for _, l := range lines[start+1:] {
			tl := strings.TrimSpace(l)
			if strings.HasPrefix(tl, "#") {
				break
			}
			if !strings.HasPrefix(tl, "|") || strings.HasPrefix(strings.ReplaceAll(tl, " ", ""), "|---") {
				continue
			}
			c := strings.Split(strings.Trim(tl, "|"), "|")
			for i := range c {
				c[i] = strings.TrimSpace(c[i])
			}
			if header == nil {
				header = c
				for i := range header {
					header[i] = strings.ToLower(header[i])
				}
				continue
			}
			r := map[string]string{}
			for i, h := range header {
				if i < len(c) {
					r[h] = strings.Trim(c[i], "`")
				}
			}
			if r["venue"] == "guarded" {
				k := r["scenario"] + " [" + r["variant"] + "]"
				rows[k] = append(rows[k], r)
			}
		}
	}
	var out []string
	for _, k := range oracleOwedGuarded {
		rs := rows[k]
		if len(rs) != 1 {
			out = append(out, k)
			continue
		}
		r := rs[0]
		switch {
		case strings.HasSuffix(k, "[macOS]") && r["result"] == "out of scope (platforms-windows-wsl)":
		case r["result"] == "passed" && r["environment"] != "" && oracleSHA.MatchString(r["commit"]) && r["artifacts"] != "":
		default:
			out = append(out, k)
		}
	}
	return out
}

// oracleDeclaration is the value of the closure record's "M2 reached:" line.
func oracleDeclaration(src string) string {
	for _, l := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "M2 reached:"); ok {
			return strings.TrimSuffix(strings.TrimSpace(v), ".")
		}
	}
	return ""
}

// oracleBuiltThrough is the stage number of the index's built-through line, -1 when
// there is no index.
func oracleBuiltThrough(t *testing.T, root string) int {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(root, "test", "harness", "acceptance-index.yaml"))
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n") {
		if v, ok := strings.CutPrefix(line, "built-through: DH-S-"); ok {
			n, err := strconv.Atoi(strings.Fields(v)[0])
			if err != nil {
				t.Fatalf("built-through %q: %v", line, err)
			}
			return n
		}
	}
	t.Fatal("no built-through line")
	return -1
}

// The oracle over damaged copies of m2_closed whose status lines all still read
// closed: a passed guarded row without artifacts, one with a commit that is not a SHA,
// a deleted owed Windows row, and a DH-S-17 acceptance row deleted (S17 no longer
// closes in its mode). Each refuses the M3 entry naming that row or stage alone.
func TestM3EntryOracleOverDamagedMilestone(t *testing.T) {
	t.Parallel()
	const s16, s17 = "DH-S-16.md", "DH-S-17.md"
	for _, tc := range []struct {
		name, file, old, new, want string
	}{
		{"no artifacts", s16, "| DH-E-STORE-6 | Windows | guarded | required | scratch home | 0a1b2c3 | passed | run-dh-e-store-6.txt |", "| DH-E-STORE-6 | Windows | guarded | required | scratch home | 0a1b2c3 | passed |  |", "DH-E-STORE-6 [Windows]"},
		{"commit not a SHA", s16, "| DH-E-STORE-1 | Windows | guarded | required | scratch home | 0a1b2c3 |", "| DH-E-STORE-1 | Windows | guarded | required | scratch home | HEAD |", "DH-E-STORE-1 [Windows]"},
		{"owed row deleted", s16, "| DH-E-FS-3 | Windows | guarded | required | scratch home | 0a1b2c3 | passed | run-dh-e-fs-3.txt |\n", "", "DH-E-FS-3 [Windows]"},
		{"S17 row deleted", s17, "| DH-E-SESSION-1 | Linux (E1) | acceptance | required | E1 runner:s17-linux | 0a1b2c3 | passed | dsh sha256 5f2c0e9a; model claude-fixture; run run-dh-e-session-1 |\n", "", "DH-S-17 is not closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3EntryTree(t, "m2_closed")
			path := filepath.Join(root, "docs", "stories", "harness-DSH-M2", "evidence", tc.file)
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			doc := strings.ReplaceAll(string(src), "\r\n", "\n")
			if !strings.Contains(doc, tc.old) {
				t.Fatalf("%s: %q not found", tc.file, tc.old)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(doc, tc.old, tc.new, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			code, stdout := assertM3EntryAgrees(t, root)
			lines := conditionLines(stdout)
			if code != 1 || len(lines) == 0 || !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, tc.want) }) {
				t.Errorf("exit %d, want 1 naming %q:\n%s", code, tc.want, stdout)
			}
			for _, l := range lines {
				if !strings.HasPrefix(l, "M2 refused: ") {
					t.Errorf("condition %q is not the milestone's; only the damaged row is unmet", l)
				}
			}
		})
	}
}

// A missing acceptance index does not hide the entry (item: entry first): with an M3
// record present, ready, close and records exit 1 naming the record and the missing
// index among the entry conditions; entry --stage DH-S-22 names the index for both
// the story and the stage entry. For harness:DSH-M2 a missing index is still exit 2.
func TestM3EntryNamesAMissingIndex(t *testing.T) {
	t.Parallel()
	root := m3EntryTree(t, "m2_open")
	ev := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence")
	if err := os.MkdirAll(ev, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ev, "DH-S-19.md"), []byte("# DH-S-19 evidence\n\nClosure status: open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range [][]string{
		{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
		{"close", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
		{"records", "--story", "harness:DSH-M3"},
	} {
		code, stdout, stderr := runClosureGate(t, append(cmd, "--root", root)...)
		if code != 1 || stderr != "" || !strings.Contains(stdout, "records may not precede entry (M3-DEC-1): docs/stories/harness-DSH-M3/evidence/DH-S-19.md") ||
			!strings.Contains(stdout, "entry: DH-S-17: ") || !strings.Contains(stdout, "entry: no acceptance index test/harness/acceptance-index.yaml") {
			t.Errorf("%s: exit %d, want 1 naming the record, DH-S-17 and the missing index\nstdout:\n%s\nstderr:\n%s", cmd[0], code, stdout, stderr)
		}
	}
	if code, _, stderr := runClosureGate(t, "ready", "--stage", "DH-S-16", "--built", "--root", root); code != 2 || !strings.Contains(stderr, "acceptance-index.yaml") {
		t.Errorf("harness:DSH-M2 ready without an index: exit %d, want 2 as before; stderr:\n%s", code, stderr)
	}

	staged := m3EntryTree(t, "m2_closed_s21_open")
	if err := os.Remove(filepath.Join(staged, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--stage", "DH-S-22", "--root", staged)
	if code != 1 || stderr != "" {
		t.Fatalf("--stage DH-S-22 without an index: exit %d, want 1; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{"  - no acceptance index test/harness/acceptance-index.yaml", "  - DH-S-22 entry: DH-S-21 built (docs/stories/harness-DSH-M3/evidence/DH-S-21.md): no acceptance index"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("--stage DH-S-22 without an index does not name %q:\n%s", want, stdout)
		}
	}
}
