package closure

import (
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

var updateDHS32 = flag.Bool("update", false, "rewrite testdata/dhs32_entry/*.golden from the committed fixtures")

// dhs32Fixture is the committed fixture tree testdata/dhs32_entry/<name>.
func dhs32Fixture(name string) string { return filepath.Join("testdata", "dhs32_entry", name) }

// copyTree copies the fixture tree src into a fresh temporary directory.
func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return os.WriteFile(out, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func checkDHS32Golden(t *testing.T, name string, got []string) {
	t.Helper()
	path := dhs32Fixture(name + ".golden")
	text := strings.Join(got, "\n") + "\n"
	if *updateDHS32 {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI")
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != text {
		t.Errorf("%s: got\n%s\nwant\n%s", path, text, want)
	}
}

// Scenario: Entry refuses a run before S22 closes. Over the committed acceptance
// index and the s22_open fixture (every other prerequisite closed), a scored
// DH-S-32 run is refused naming DH-S-22 and step 22.12, and nothing else.
func TestDHS32EntryRefusedBeforeS22Closes(t *testing.T) {
	root := copyTree(t, dhs32Fixture("s22_open"))
	index, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, filepath.FromSlash(acceptance.IndexPath))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, index, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := CheckStageEntryAt(root, "DH-S-32", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !containsAll(got[0], "DH-S-32", "DH-S-22", "step 22.12", "D-1") {
		t.Errorf("refusals %q, want the one D-1 refusal naming DH-S-22 and step 22.12", got)
	}
	checkDHS32Golden(t, "s22_open", got)
}

// Scenario: Entry refuses built-but-not-closed prerequisites. DH-S-17 is built
// (built-through DH-S-17) with no ClosureRecord and DH-S-18 is closed: the run is
// refused naming DH-S-17 as built, not closed. With every prerequisite closed the
// run is admitted and each closure commit is cited.
func TestDHS32EntryRefusesBuiltNotClosed(t *testing.T) {
	got, err := CheckStageEntryAt(dhs32Fixture("s17_built"), "DH-S-32", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !containsAll(got[0], "entry needs DH-S-17 closed", "built, not closed") {
		t.Errorf("refusals %q, want one naming DH-S-17 as built, not closed", got)
	}
	checkDHS32Golden(t, "s17_built", got)

	root := dhs32Fixture("closed")
	if got, err := CheckStageEntryAt(root, "DH-S-32", true, ""); err != nil || len(got) != 0 {
		t.Fatalf("every prerequisite closed: refusals %q (%v), want the run admitted", got, err)
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	states, err := ReadStageStates(root, x, StageEntryNeeds("DH-S-32", ""))
	if err != nil {
		t.Fatal(err)
	}
	checkDHS32Golden(t, "closed", ClosureCitations("DH-S-32", states))
}

// A stage that is neither built nor closed still reads "it is not". A prerequisite
// closed without a cited commit refuses DH-S-32 (Stage 5.1, tech-spec sec. 3.1), and
// is cited as such.
func TestDHS32EntryNotBuiltAndUncited(t *testing.T) {
	st := map[string]StageState{"DH-S-17": {}, "DH-S-18": {Built: true, Closed: true}, "DH-S-22": {Built: true, Closed: true, ClosedAt: "22c9d07"}}
	for _, s := range []string{"DH-S-23", "DH-S-24", "DH-S-25", "DH-S-26", "DH-S-29", "DH-S-30", "DH-S-31"} {
		st[s] = StageState{Built: true}
	}
	got, _ := CheckStageEntry("DH-S-32", st, true, "")
	if len(got) != 2 || !strings.HasSuffix(got[0], "entry needs DH-S-17 closed; it is not") ||
		!containsAll(got[1], "DH-S-18's closure commit cited", "closed with no commit") {
		t.Errorf("refusals %q, want DH-S-17 not closed and DH-S-18 uncited", got)
	}
	cites := ClosureCitations("DH-S-32", st)
	want := []string{"DH-S-18 closed (its record cites no closure commit)", "DH-S-22 closed at 22c9d07"}
	if strings.Join(cites, "|") != strings.Join(want, "|") {
		t.Errorf("citations %q, want %q", cites, want)
	}
}

// Scenario: a DH-S-32 prerequisite whose ClosureRecord reads plain "closed", with no
// closure commit, refuses the run (tech-spec sec. 3.1); the plain status still
// admits a stage outside CitedClosureStages.
func TestDHS32EntryRefusesUncitedClosure(t *testing.T) {
	got, err := CheckStageEntryAt(dhs32Fixture("uncited"), "DH-S-32", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !containsAll(got[0], "DH-S-18's closure commit cited", "closed with no commit") {
		t.Errorf("refusals %q, want one naming DH-S-18's uncited closure", got)
	}
	if got, _ := CheckStageEntry("DH-S-47", map[string]StageState{"DH-S-46": {Built: true}, "DH-S-32": {Built: true, Closed: true}, "DH-S-39": {Built: true, Closed: true}}, false, ""); len(got) != 0 {
		t.Errorf("DH-S-47 refusals %q, want plain closed to admit", got)
	}
}
