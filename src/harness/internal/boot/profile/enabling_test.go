package profile

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Scenario "Profiles gated until BUNDLE-5 passes": with no DH-E-BUNDLE-5 pass in
// the enabling table, acp and sdk-minimal are refused naming the scenario; a
// recorded pass on the platform enables them, and only on that platform.
func TestGatedProfilesRefusedUntilBundle5Passes(t *testing.T) {
	for _, name := range []string{ACP, SDKMinimal} {
		def, err := Lookup(name)
		if err != nil {
			t.Fatal(err)
		}
		if def.Gate != (Gate{Scenario: "DH-E-BUNDLE-5", Stage: "DH-S-39"}) {
			t.Fatalf("%s gate = %+v", name, def.Gate)
		}
		_, err = Admit(def, AdmitInput{Table: Recorded(), OS: "linux"})
		if herr.Kind(err) != ReasonDisabled || !strings.Contains(err.Error(), "DH-E-BUNDLE-5") {
			t.Fatalf("%s with no pass: %v, want %s naming DH-E-BUNDLE-5", name, err, ReasonDisabled)
		}
		table := EnablingTable{"DH-E-BUNDLE-5": {"linux"}}
		if a, err := Admit(def, AdmitInput{Table: table, OS: "linux"}); err != nil || a.Status != StatusEnabled {
			t.Fatalf("%s with a linux pass on linux: %+v, %v", name, a, err)
		}
		if _, err := Admit(def, AdmitInput{Table: table, OS: "darwin"}); herr.Kind(err) != ReasonDisabled {
			t.Fatalf("%s with a linux pass on darwin: %v, want refused", name, err)
		}
	}
	for _, name := range []string{Web, Headless, SDK} {
		def, _ := Lookup(name)
		if a, err := Admit(def, AdmitInput{Table: Recorded(), OS: "linux"}); err != nil || a.Status != StatusEnabled {
			t.Fatalf("ungated %s: %+v, %v", name, a, err)
		}
	}
}

// Scenario "Acceptance-candidate boot is scoped to the runner": only a ledger run
// of DH-S-39 launched on that run's scratch home boots, labelled
// acceptance-candidate, and the enabling table is unchanged in every case.
func TestAcceptanceCandidateIsScopedToTheRunner(t *testing.T) {
	def, err := Lookup(ACP)
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.FromSlash("/h/r39")
	ledger := RunLedger{{Run: "r38", Stage: "DH-S-38", Home: filepath.FromSlash("/h/r38")}, {Run: "r39", Stage: "DH-S-39", Home: scratch}}
	read := func() (RunLedger, error) { return ledger, nil }
	table := EnablingTable{"DH-E-OTHER-1": {"linux"}}
	before := EnablingTable{"DH-E-OTHER-1": {"linux"}}
	for _, tc := range []struct {
		name, run, home, want string
		ledger                func() (RunLedger, error)
	}{
		{"a no run", "", scratch, "no pass is recorded", read},
		{"b the run on its scratch home", "r39", scratch, "", read},
		{"c the run on the real home", "r39", filepath.FromSlash("/home/user/.dsh"), "not the run's scratch home", read},
		{"d an unknown run", "r99", scratch, "not a run of the acceptance runner's ledger", read},
		{"another stage's run", "r38", filepath.FromSlash("/h/r38"), "runs DH-S-38, not DH-S-39", read},
		{"an unreadable ledger", "r39", scratch, "unreadable", func() (RunLedger, error) { return nil, errors.New("boom") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := Admit(def, AdmitInput{Table: table, Ledger: tc.ledger, OS: "linux", Run: tc.run, Home: tc.home})
			if tc.want == "" {
				if err != nil || a.Status != StatusCandidate || a.Run != "r39" {
					t.Fatalf("admission = %+v, %v; want acceptance-candidate of r39", a, err)
				}
			} else if herr.Kind(err) != ReasonDisabled || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "DH-E-BUNDLE-5") {
				t.Fatalf("err = %v; want %s naming DH-E-BUNDLE-5 and %q", err, ReasonDisabled, tc.want)
			}
			if !reflect.DeepEqual(table, before) {
				t.Fatalf("the enabling table changed: %v", table)
			}
		})
	}
}

func TestParseLedger(t *testing.T) {
	l, err := ParseLedger("runs.jsonl", strings.NewReader(`{"run":"r39","stage":"DH-S-39","home":"/h/r39"}`+"\n\n"))
	if err != nil || len(l) != 1 || l[0] != (LedgerRun{Run: "r39", Stage: "DH-S-39", Home: "/h/r39"}) {
		t.Fatalf("ledger = %+v, %v", l, err)
	}
	if _, err := ParseLedger("runs.jsonl", strings.NewReader(`{"run":"r","pass":true}`)); err == nil || !strings.Contains(err.Error(), "runs.jsonl:1") {
		t.Fatalf("unknown field: %v, want an error naming runs.jsonl:1", err)
	}
	if l, err := ReadLedger(filepath.Join(t.TempDir(), "absent.jsonl")); err != nil || l != nil {
		t.Fatalf("missing ledger = %v, %v; want empty", l, err)
	}
}

// The compiled-in enabling table enables DH-E-BUNDLE-5's profiles on exactly the
// platforms whose acp and sdk-minimal rows of the story's enabling table read
// enabled (impl.md step 39.14): a recorded pass changes both, and only together.
func TestRecordedFollowsEnablingTable(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "..", "docs", "stories", "harness-DSH-M4", "evidence", "enabling-table.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	goos := map[string]string{"Linux": "linux", "Windows": "windows", "macOS": "darwin"}
	var want []string
	rows := 0
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if !strings.HasPrefix(line, "| Profiles `acp` and `sdk-minimal` |") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 6 {
			t.Fatalf("%s: %q has %d cells, want 6", path, line, len(cells))
		}
		rows++
		platform, state := strings.TrimSpace(cells[3]), strings.TrimSpace(cells[4])
		g, ok := goos[platform]
		if !ok {
			t.Fatalf("%s: unknown platform %q", path, platform)
		}
		if strings.HasPrefix(state, "enabled") {
			want = append(want, g)
		}
	}
	if rows != 3 {
		t.Fatalf("%s: %d acp and sdk-minimal rows, want Linux, Windows and macOS", path, rows)
	}
	got := slices.Clone(Recorded()[bundle5.Scenario])
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("Recorded()[%s] = %v, but %s enables the profiles on %v", bundle5.Scenario, got, path, want)
	}
}
