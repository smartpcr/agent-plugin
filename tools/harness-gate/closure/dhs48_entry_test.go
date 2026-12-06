package closure

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// dhs48Ready is the DH-S-48 entry fixture with every requirement met: DH-S-40..
// DH-S-47 built (so the guarded rows of 42.8, 43.9 and 46.7 passed), DH-S-39
// closed and DH-S-22 closed (step 22.12 done, D-1).
func dhs48Ready() map[string]StageState {
	states := map[string]StageState{
		"DH-S-39": {Built: true, Closed: true},
		"DH-S-22": {Built: true, Closed: true},
	}
	for n := 40; n <= 47; n++ {
		states[fmt.Sprintf("DH-S-%d", n)] = StageState{Built: true}
	}
	return states
}

// Scenario: Entry refuses an unbuilt stage (Stage 10.1). With DH-S-45 not built
// and every other requirement met, the DH-S-48 entry check fails naming DH-S-45,
// and only it.
func TestDHS48EntryRefusesUnbuiltStage(t *testing.T) {
	states := dhs48Ready()
	states["DH-S-45"] = StageState{}
	got, err := CheckStageEntry("DH-S-48", states, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"DH-S-48: entry needs DH-S-45 built; it is not"}; !slices.Equal(got, want) {
		t.Errorf("refusals %q, want %q", got, want)
	}
}

// Every DH-S-40..DH-S-47 is required: dropping any one refuses the entry naming it.
func TestDHS48EntryNeedsEachOfDHS40To47(t *testing.T) {
	for n := 40; n <= 47; n++ {
		s := fmt.Sprintf("DH-S-%d", n)
		states := dhs48Ready()
		states[s] = StageState{}
		got, err := CheckStageEntry("DH-S-48", states, true, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !strings.Contains(got[0], "entry needs "+s+" built") {
			t.Errorf("%s unbuilt: refusals %q, want one naming %s", s, got, s)
		}
	}
}

func TestDHS48Entry(t *testing.T) {
	cases := []struct {
		name   string
		change func(map[string]StageState)
		scored bool
		want   []string
	}{
		{"admitted", func(map[string]StageState) {}, true, nil},
		{"guarded 46.7 not passed", func(s map[string]StageState) { s["DH-S-46"] = StageState{} }, true,
			[]string{"DH-S-48: entry needs DH-S-46 built; it is not (the guarded rows of step 46.7 have not passed)"}},
		{"DH-S-39 built, not closed", func(s map[string]StageState) { s["DH-S-39"] = StageState{Built: true} }, true,
			[]string{"DH-S-48: entry needs DH-S-39 closed; it is built, not closed (no closed ClosureRecord)"}},
		{"step 22.12 open refuses a scored run (D-1)", func(s map[string]StageState) {
			s["DH-S-22"] = StageState{Built: true, OpenSteps: []string{"22.12"}}
		}, true, []string{"DH-S-48: a scored run is refused while DH-S-22 has no closed ClosureRecord (open: step 22.12) (D-1, M4-C-1, M4-I-1)"}},
		{"step 22.12 open admits an unscored run", func(s map[string]StageState) {
			s["DH-S-22"] = StageState{Built: true, OpenSteps: []string{"22.12"}}
		}, false, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			states := dhs48Ready()
			c.change(states)
			got, err := CheckStageEntry("DH-S-48", states, c.scored, "")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("refusals %q, want %q", got, c.want)
			}
		})
	}
}
