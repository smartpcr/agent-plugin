package closure

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dhs39EnablingGolden holds the ProfilesFeature rows regenerated from a DH-S-39
// record whose DH-E-BUNDLE-5 rows pass on Linux and Windows.
var dhs39EnablingGolden = filepath.Join("testdata", "dhs39_enabling", "profiles_pass.golden")

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(src), "\r\n", "\n")
}

func s39Record(t *testing.T, src string) *Record {
	t.Helper()
	rec, err := ParseRecord("DH-S-39.md", strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// profileLines are the ProfilesFeature rows of an enabling table.
func profileLines(doc string) string {
	var out []string
	for _, l := range strings.Split(doc, "\n") {
		if strings.HasPrefix(l, "| "+ProfilesFeature+" |") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n") + "\n"
}

// bundle5Pass rewrites the two DH-E-BUNDLE-5 rows of the committed record to a
// pass on the owner's run-time key at commit sha with run record art.
func bundle5Pass(t *testing.T, src string, rows map[string]string) string {
	t.Helper()
	for variant, row := range rows {
		prefix := "| DH-E-BUNDLE-5 | " + variant + " |"
		var n int
		lines := strings.Split(src, "\n")
		for i, l := range lines {
			if strings.HasPrefix(l, prefix) {
				lines[i], n = row, n+1
			}
		}
		if n != 1 {
			t.Fatalf("committed DH-S-39 record has %d %q rows, want 1", n, prefix)
		}
		src = strings.Join(lines, "\n")
	}
	return src
}

var passRows = map[string]string{
	"Linux (WSL)": "| DH-E-BUNDLE-5 | Linux (WSL) | acceptance | required | E6; owner-runtime-key | 0123abc | pass | runs/DH-S-39-r39-wsl.txt |",
	"Windows":     "| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | 0123abc | pass | runs/DH-S-39-r39-win.txt |",
}

// Scenario: Profiles enabled only after BUNDLE-5 passes. Given DH-E-BUNDLE-5
// recorded pass on Linux and Windows, when the enabling table is regenerated, acp
// and sdk-minimal are enabled on those platforms and disabled on macOS; nothing
// else in the table changes.
func TestS39ProfilesEnabledAfterBundle5Passes(t *testing.T) {
	table := readRepoFile(t, EnablingTablePath)
	rec := s39Record(t, bundle5Pass(t, readRepoFile(t, RecordPath("harness:DSH-M4", "DH-S-39")), passRows))
	states, err := S39ProfileStates(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range states {
		if want := s.Platform != "macOS"; s.Enabled() != want {
			t.Errorf("%s: %q, want enabled=%v", s.Platform, s.State, want)
		}
	}
	got, err := RegenerateProfiles(table, states)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(got, profileLines(got), "") != strings.ReplaceAll(table, profileLines(table), "") {
		t.Error("regenerating the profile rows changed another line of the enabling table")
	}
	if *updateDHS32 {
		if err := os.MkdirAll(filepath.Dir(dhs39EnablingGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dhs39EnablingGolden, []byte(profileLines(got)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(dhs39EnablingGolden)
	if err != nil {
		t.Fatal(err)
	}
	if g, w := profileLines(got), strings.ReplaceAll(string(want), "\r\n", "\n"); g != w {
		t.Errorf("regenerated profile rows differ from %s (go test -run TestS39Profiles -update)\n got:\n%s\nwant:\n%s", dhs39EnablingGolden, g, w)
	}
}

// A row that is not a real pass leaves its platform disabled, naming why; the
// other platform's pass still enables it.
func TestS39ProfilesNeedARealPass(t *testing.T) {
	committed := readRepoFile(t, RecordPath("harness:DSH-M4", "DH-S-39"))
	for name, tc := range map[string]struct {
		windows string
		why     string
	}{
		"replay":       {"| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; none | 0123abc | pass | |", "M4-C-20"},
		"no commit":    {"| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | | pass | |", "without a commit SHA"},
		"preflight":    {"| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | 0123abc | fail (preflight: tls-proxy) | |", "fail (preflight: tls-proxy)"},
		"not run":      {"| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | | not run (entry refused) | |", "not run (entry refused)"},
		"skip":         {"| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | 0123abc | skip | |", "DH-E-BUNDLE-5: skip"},
		"no win row":   {"", "not run (no row)"},
		"no artifacts": {"| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | 0123abc | pass | |", "records no artifacts"},
	} {
		t.Run(name, func(t *testing.T) {
			src := bundle5Pass(t, committed, map[string]string{"Linux (WSL)": passRows["Linux (WSL)"], "Windows": tc.windows})
			states, err := S39ProfileStates(s39Record(t, src))
			if err != nil {
				t.Fatal(err)
			}
			if !states[0].Enabled() || states[1].Enabled() || states[2].Enabled() {
				t.Fatalf("states = %+v, want only Linux enabled", states)
			}
			if !strings.Contains(states[1].State, tc.why) {
				t.Errorf("Windows state %q does not name %q", states[1].State, tc.why)
			}
		})
	}
}

// Two rows for one platform are refused, and a table missing a platform's row
// cannot be regenerated.
func TestS39ProfilesRefuseAmbiguity(t *testing.T) {
	committed := readRepoFile(t, RecordPath("harness:DSH-M4", "DH-S-39"))
	dup := strings.Replace(committed, "| DH-E-BUNDLE-5 | Windows |", passRows["Windows"]+"\n| DH-E-BUNDLE-5 | Windows |", 1)
	if _, err := S39ProfileStates(s39Record(t, dup)); err == nil || !strings.Contains(err.Error(), "second") {
		t.Errorf("a duplicated Windows row: err = %v, want a second-row error", err)
	}
	table := readRepoFile(t, EnablingTablePath)
	states, err := S39ProfileStates(s39Record(t, committed))
	if err != nil {
		t.Fatal(err)
	}
	var cut []string
	for _, l := range strings.Split(table, "\n") {
		if !strings.HasPrefix(l, "| "+ProfilesFeature+" | DH-S-39 | DH-E-BUNDLE-5 (39.14) | Windows |") {
			cut = append(cut, l)
		}
	}
	if _, err := RegenerateProfiles(strings.Join(cut, "\n"), states); err == nil || !strings.Contains(err.Error(), "Windows") {
		t.Errorf("a table without the Windows row: err = %v, want an error naming Windows", err)
	}
}

// The committed enabling table's profile rows are the ones the committed DH-S-39
// record regenerates: only a recorded pass changes them.
func TestS39CommittedProfileRows(t *testing.T) {
	table := readRepoFile(t, EnablingTablePath)
	states, err := S39ProfileStates(s39Record(t, readRepoFile(t, RecordPath("harness:DSH-M4", "DH-S-39"))))
	if err != nil {
		t.Fatal(err)
	}
	got, err := RegenerateProfiles(table, states)
	if err != nil {
		t.Fatal(err)
	}
	if got != table {
		t.Errorf("%s profile rows are not regenerated from the DH-S-39 record\n got:\n%s\nwant:\n%s", EnablingTablePath, profileLines(table), profileLines(got))
	}
}
