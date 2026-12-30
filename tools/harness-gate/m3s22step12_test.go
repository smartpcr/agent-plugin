package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// m3S22Step12IDs are the rows step 22.12 (TC-25m) owes a [firefox] and a [safari] leg
// of: DH-E-UIKIT-5, DH-E-UICONV-1 (M3-DEC-4) and the engine-sensitive scenarios of
// 22.4 and 22.6 (M3-DEC-3), in the order the DH-E-UIKIT-5 feature records them
// (s22Step12Rows, src/harness/test/e2e/harness-DSH-M3/s22_steps_test.go).
var m3S22Step12IDs = []string{"DH-E-UIKIT-5", "DH-E-UICONV-1", "DH-E-API-1", "DH-E-GOUISTACK-1", "DH-E-GOUISTACK-2", "DH-E-UICORE-2", "DH-E-UICORE-3"}

// m3S22Step12Safari is the Safari result of every 22.12 row: no macOS machine.
const m3S22Step12Safari = "not run (macos-return-stage)"

// m3S22Step12SafariOpen is ready's blocker for the [safari] leg of id: DH-S-22 is an
// M3 stage, so decision D-2 does not exclude the row and it counts as not run, open
// (M2-C-2; closure.rowInvariants, TestM4MacOSLabelScope).
func m3S22Step12SafariOpen(id string) string {
	return fmt.Sprintf("%s [safari]: result %q excludes only a macOS or Safari row of an M4 stage (DH-S-23..DH-S-48; D-2); here it counts as not run (M2-C-2)", id, m3S22Step12Safari)
}

// m3S22Step12Row is one 22.12 leg as s22Record prints it: venue acceptance, leg
// required, the live index's evidence kind (no-model for DH-E-UIKIT-5, replay for
// the repeats) and a run file per leg.
func m3S22Step12Row(id, variant, result string) string {
	evidence := "replay"
	if id == "DH-E-UIKIT-5" {
		evidence = "no-model"
	}
	return fmt.Sprintf("| %s | %s | acceptance | required | %s | windows/amd64 | 0a1b2c3 | %s | evidence/runs/DH-S-22-%s-%s-0a1b2c3.txt |\n",
		id, variant, evidence, result, id, variant)
}

// m3S22Step12Rows are the fourteen 22.12 legs, the Firefox result of each row given
// by firefox and every Safari leg reading m3S22Step12Safari unless safari is set.
func m3S22Step12Rows(firefox func(id string) string, safari string) string {
	if safari == "" {
		safari = m3S22Step12Safari
	}
	var b strings.Builder
	for _, id := range m3S22Step12IDs {
		b.WriteString(m3S22Step12Row(id, "firefox", firefox(id)))
	}
	for _, id := range m3S22Step12IDs {
		b.WriteString(m3S22Step12Row(id, "safari", safari))
	}
	return b.String()
}

func m3S22Step12Walk(id string) string {
	return "manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ)"
}

// m3S22Step12Tree is manual_row entered over m2_closed with its 22.12 legs (the
// fourteen [firefox] and [safari] rows that close its table) replaced by rows.
func m3S22Step12Tree(t *testing.T, rows string) string {
	t.Helper()
	root := m3EnteredTree(t, "manual_row")
	rec := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md")
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	i := strings.Index(src, "| DH-E-UIKIT-5 | firefox |")
	if i < 0 {
		t.Fatalf("%s holds no DH-E-UIKIT-5 [firefox] row", rec)
	}
	tail := strings.Split(strings.TrimSuffix(src[i:], "\n"), "\n")
	for _, l := range tail {
		if !strings.Contains(l, " | firefox | ") && !strings.Contains(l, " | safari | ") {
			t.Fatalf("%s: the rows after DH-E-UIKIT-5 [firefox] are not all 22.12 legs: %q", rec, l)
		}
	}
	if len(tail) != 2*len(m3S22Step12IDs) {
		t.Fatalf("%s closes with %d 22.12 legs, want %d", rec, len(tail), 2*len(m3S22Step12IDs))
	}
	if err := os.WriteFile(rec, []byte(src[:i]+rows), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// Scenario "22.12 stays open" (Stage 5.11; M3-C-7) over a record whose other rows all
// pass: with every [firefox] leg manual and every [safari] leg not run, ready DH-S-22
// exits 1 naming exactly the fourteen 22.12 legs, and the milestone is refused. The
// same rows reading passed make ready exit 0, so the legs are the owed rows (variant,
// venue acceptance, leg required) and it is their results alone that keep 22.12 open;
// the leg "manual" the binding printed before Stage 5.11 meets no obligation.
func TestM3S22Step12StaysOpen(t *testing.T) {
	t.Parallel()
	var want []string
	for _, id := range m3S22Step12IDs {
		want = append(want, fmt.Sprintf("%s [firefox]: result %q: a manual run is recorded, never passed; it leaves its step open (M3-C-7)", id, m3S22Step12Walk(id)))
	}
	for _, id := range m3S22Step12IDs {
		want = append(want, m3S22Step12SafariOpen(id))
	}

	root := m3S22Step12Tree(t, m3S22Step12Rows(m3S22Step12Walk, ""))
	code, stdout, stderr := m3S22Cmd(t, root)
	if got := conditionLines(stdout); code != 1 || stderr != "" || !slices.Equal(got, want) {
		t.Errorf("ready DH-S-22: exit %d, want 1 naming exactly the 22.12 legs\ngot:\n%s\nwant:\n%s\nstderr:\n%s", code, strings.Join(got, "\n"), strings.Join(want, "\n"), stderr)
	}
	code, stdout, _ = runClosureGate(t, "milestone", "--story", "harness:DSH-M3", "--root", root)
	if code != 1 || !m3Contains(stdout, []string{"M3: REFUSED", "DH-S-22 is not closed", "DH-E-UIKIT-5 [firefox]"}) {
		t.Errorf("milestone: exit %d, want 1 refusing on the open 22.12 legs\n%s", code, stdout)
	}

	t.Run("not run without Firefox", func(t *testing.T) {
		absent := func(string) string { return "not run (firefox absent: DSH_FIREFOX is unset)" }
		var want []string
		for _, id := range m3S22Step12IDs {
			want = append(want, fmt.Sprintf("%s [firefox]: result %q: not run counts as open (M2-C-2)", id, absent(id)))
		}
		for _, id := range m3S22Step12IDs {
			want = append(want, m3S22Step12SafariOpen(id))
		}
		root := m3S22Step12Tree(t, m3S22Step12Rows(absent, ""))
		code, stdout, _ := m3S22Cmd(t, root)
		if code != 1 || !slices.Equal(conditionLines(stdout), want) {
			t.Errorf("ready DH-S-22: exit %d, want 1 with every 22.12 leg not run\n%s", code, stdout)
		}
	})
	t.Run("legs as owed", func(t *testing.T) {
		passed := func(string) string { return "passed" }
		root := m3S22Step12Tree(t, m3S22Step12Rows(passed, "passed"))
		if code, stdout, stderr := m3S22Cmd(t, root); code != 0 {
			t.Errorf("ready DH-S-22 with every 22.12 leg passed: exit %d, want 0\n%s%s", code, stdout, stderr)
		}
	})
	t.Run("leg manual meets no obligation", func(t *testing.T) {
		rows := strings.ReplaceAll(m3S22Step12Rows(m3S22Step12Walk, ""), "| acceptance | required |", "| acceptance | manual |")
		root := m3S22Step12Tree(t, rows)
		code, stdout, _ := m3S22Cmd(t, root)
		if code != 1 || !m3Contains(stdout, []string{`DH-E-UIKIT-5 [firefox]: leg "manual" is neither required nor recorded`, "DH-E-UIKIT-5 [firefox] (venue acceptance, leg required) has no row"}) {
			t.Errorf("ready DH-S-22: exit %d, want 1 refusing leg manual and naming the owed row\n%s", code, stdout)
		}
	})
}

// m3S22Step12Problems lists how the 22.12 legs of a DH-S-22 record break Stage 5.11
// (M3-C-7): a [firefox] leg reads manual or not run, never passed; every [safari] leg
// reads m3S22Step12Safari; each leg is venue acceptance, leg required, recorded once.
// A leg not yet recorded is no problem: the record is state-relative.
func m3S22Step12Problems(src string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range m3Table(src, "## Scenarios") {
		id, v := r["scenario"], r["variant"]
		if !slices.Contains(m3S22Step12IDs, id) || (v != "firefox" && v != "safari") {
			continue
		}
		name := id + " [" + v + "]"
		if seen[name] {
			out = append(out, name+" recorded twice")
		}
		seen[name] = true
		for _, c := range [][2]string{{"venue", "acceptance"}, {"leg", "required"}} {
			if !strings.EqualFold(r[c[0]], c[1]) {
				out = append(out, fmt.Sprintf("%s: %s %q, want %q", name, c[0], r[c[0]], c[1]))
			}
		}
		result := strings.ToLower(r["result"])
		switch {
		case v == "safari" && r["result"] != m3S22Step12Safari:
			out = append(out, fmt.Sprintf("%s: result %q, want %q (no macOS machine)", name, r["result"], m3S22Step12Safari))
		case v == "firefox" && !strings.HasPrefix(result, "manual (") && !strings.HasPrefix(result, "not run ("):
			out = append(out, fmt.Sprintf("%s: result %q, want manual (<version; items>) or not run (<reason>); 22.12 stays open (M3-C-7)", name, r["result"]))
		}
	}
	return out
}

// The 22.12 leg oracle over the Stage 5.11 rows and damaged copies of them, so it is
// not vacuous while the repository holds no DH-S-22 record.
func TestM3S22Step12RowOracle(t *testing.T) {
	const head = "## Scenarios\n\n| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"
	good := head + m3S22Step12Rows(m3S22Step12Walk, "")
	api1 := m3S22Step12Row("DH-E-API-1", "firefox", m3S22Step12Walk("DH-E-API-1"))
	damage := func(old, new string) string {
		if strings.Count(good, old) != 1 {
			t.Fatalf("%q occurs %d times in the good record, want 1", old, strings.Count(good, old))
		}
		return strings.Replace(good, old, new, 1)
	}
	for _, tc := range []struct {
		name, src, want string
	}{
		{"stage 5.11 rows", good, ""},
		{"not yet recorded", head + m3S22Step12Row("DH-E-UIKIT-5", "firefox", m3S22Step12Walk("")), ""},
		{"firefox absent", damage(api1, m3S22Step12Row("DH-E-API-1", "firefox", "not run (firefox absent: DSH_FIREFOX is unset)")), ""},
		{"firefox passed", damage(api1, m3S22Step12Row("DH-E-API-1", "firefox", "passed")), `DH-E-API-1 [firefox]: result "passed"`},
		{"safari passed", damage(m3S22Step12Row("DH-E-UICORE-3", "safari", m3S22Step12Safari), m3S22Step12Row("DH-E-UICORE-3", "safari", "passed")), `DH-E-UICORE-3 [safari]: result "passed"`},
		{"safari other reason", damage(m3S22Step12Row("DH-E-UICONV-1", "safari", m3S22Step12Safari), m3S22Step12Row("DH-E-UICONV-1", "safari", "not run (no time)")), `DH-E-UICONV-1 [safari]: result "not run (no time)"`},
		{"leg manual", damage(api1, strings.Replace(api1, "| required |", "| manual |", 1)), `DH-E-API-1 [firefox]: leg "manual", want "required"`},
		{"twice", good + api1, "DH-E-API-1 [firefox] recorded twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := m3S22Step12Problems(tc.src)
			switch {
			case tc.want == "" && len(got) != 0:
				t.Errorf("want no problems, got %q", got)
			case tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)):
				t.Errorf("want one problem with %q, got %q", tc.want, got)
			}
		})
	}
}

// Scenario "22.12 stays open" (Stage 5.11) over the live repository, state-relative as
// TestM3S22Boot1LiveRows: while evidence/DH-S-22.md does not exist the M3 entry must
// still refuse (M3-DEC-1); once it exists, ready DH-S-22 never exits 0 (22.12 cannot
// pass in this story, M3-C-7), every 22.12 leg it holds has the Stage 5.11 form, and
// ready names each such leg as a blocker.
func TestM3S22Step12LiveRecord(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md"))
	if os.IsNotExist(err) {
		code, stdout, stderr := m3S22Entry(t, root)
		if code == 0 {
			t.Fatalf("the DH-S-22 entry holds but evidence/DH-S-22.md is missing; its 22.12 legs are owed\n%s%s", stdout, stderr)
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
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, p := range m3S22Step12Problems(src) {
		t.Errorf("the live DH-S-22 record misses the Stage 5.11 form: %s", p)
	}
	code, stdout, stderr := m3S22Cmd(t, root)
	t.Logf("live ready DH-S-22 (exit %d):\n%s%s", code, stdout, stderr)
	if code != 1 {
		t.Fatalf("ready DH-S-22 exits %d over the live record, want 1: step 22.12 stays open (M3-C-7)", code)
	}
	blockers := conditionLines(stdout)
	for _, r := range m3Table(src, "## Scenarios") {
		id, v := r["scenario"], r["variant"]
		if !slices.Contains(m3S22Step12IDs, id) || (v != "firefox" && v != "safari") {
			continue
		}
		if !slices.ContainsFunc(blockers, func(l string) bool { return strings.HasPrefix(l, id+" ["+v+"]") }) {
			t.Errorf("ready does not name %s [%s] (result %q) as open", id, v, r["result"])
		}
	}
}
