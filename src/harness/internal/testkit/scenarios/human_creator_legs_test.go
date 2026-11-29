//go:build scenario

package scenarios

import (
	"strings"
	"testing"
)

// TestHuman2LegsCountOnlyCompletedBodies: DH-D-HUMAN-1 is finished only by a
// run in which all four HUMAN-2 legs passed, so a leg that failed, skipped or
// was filtered out by -run (t.Run reports true without running it) names
// itself and every later leg as not run, and no later leg runs.
func TestHuman2LegsCountOnlyCompletedBodies(t *testing.T) {
	pass := func(*testing.T) {}
	all := []func(*testing.T){pass, pass, pass, pass}
	if got := human2RunLegs(func(_ string, f func(*testing.T)) bool { f(t); return true }, all); got != "" {
		t.Fatalf("four completed legs = %q, want passed", got)
	}
	filtered := func(name string, f func(*testing.T)) bool {
		if name != "leg_3_unavailable" {
			f(t)
		}
		return true
	}
	if got, want := human2RunLegs(filtered, all), "not run (leg 3 unavailable, leg 4 cli deny: leg 3 unavailable not run)"; got != want {
		t.Errorf("leg 3 filtered out = %q, want %q", got, want)
	}
	ran := 0
	count := func(*testing.T) { ran++ }
	skipped := []func(*testing.T){count, func(t *testing.T) { t.Skip("no terminal") }, count, count}
	if got, want := human2RunLegs(t.Run, skipped), "not run (leg 2 cancelled, leg 3 unavailable, leg 4 cli deny: leg 2 cancelled not run)"; got != want || ran != 1 {
		t.Errorf("leg 2 skipped = %q after %d legs ran, want %q after 1", got, ran, want)
	}
	failed := func(_ string, f func(*testing.T)) bool { return false }
	if got := human2RunLegs(failed, all); !strings.HasSuffix(got, ": leg 1 sdk allow failed)") || !strings.HasPrefix(got, "not run (leg 1 sdk allow, leg 2") {
		t.Errorf("leg 1 failed = %q, want every leg not run and leg 1 failed", got)
	}
}

// TestHuman2SetupFailureNamesEveryLegNotRun: an unset input (a blank one
// included) records all four legs as not run with the input named, the reason
// the guarded report turns into a not-run row; set inputs record nothing.
func TestHuman2SetupFailureNamesEveryLegNotRun(t *testing.T) {
	env := map[string]string{"DSH_SCENARIO_HUMAN2_SDK": "sdk", "DSH_SCENARIO_HUMAN2_WEB": "  "}
	names := []string{"DSH_SCENARIO_HUMAN2_SDK", "DSH_SCENARIO_HUMAN2_WEB", "DSH_SCENARIO_HUMAN2_LOG"}
	why := human2Missing(func(n string) string { return env[n] }, names)
	want := "not run (leg 1 sdk allow, leg 2 cancelled, leg 3 unavailable, leg 4 cli deny: setup: DSH_SCENARIO_HUMAN2_WEB is not set)"
	if got := human2NotRunReason(why); got != want {
		t.Errorf("setup reason = %q, want %q", got, want)
	}
	if why := human2Missing(func(string) string { return "x" }, names); why != "" {
		t.Errorf("all inputs set = %q, want none", why)
	}
}

// TestHuman2EventsFileIsReadStrictly: the events file's only tolerated gaps are
// a file not yet written (handled by read) and an unterminated last line; a
// malformed or eventless complete line is an error naming the line.
func TestHuman2EventsFileIsReadStrictly(t *testing.T) {
	got, err := parseHuman2Events([]byte(`{"event":"session","session":"s1"}` + "\n" + `{"event":"asked","ca`))
	if err != nil || len(got) != 1 || got[0].Session != "s1" {
		t.Fatalf("a whole line and a partial append = %+v, %v; want the one session event", got, err)
	}
	for _, bad := range []string{"not json\n", `{"session":"s1"}` + "\n", `{"event":"session"}` + "\n\n"} {
		if _, err := parseHuman2Events([]byte(bad)); err == nil || !strings.Contains(err.Error(), "line ") {
			t.Errorf("%q = %v, want an error naming the line", bad, err)
		}
	}
}
