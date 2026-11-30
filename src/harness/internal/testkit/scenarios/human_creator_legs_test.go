//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// TestHuman2BodyMarkMayTrailTheDecision: the body is entered only after its
// approval/decided is durable, so leg 1 waits for the call's mark on its own,
// within the bound, rather than reading it with the decision; an append in
// progress is not yet a mark.
func TestHuman2BodyMarkMayTrailTheDecision(t *testing.T) {
	h := &human2{marks: filepath.Join(t.TempDir(), "marks"), bound: 10 * time.Second}
	if got := h.ran(t); len(got) != 0 {
		t.Fatalf("no marks file = %v, want none", got)
	}
	if err := os.WriteFile(h.marks, []byte("c0\nc1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := h.ran(t); len(got) != 1 || got[0] != "c0" {
		t.Fatalf("marks with an append in progress = %v, want [c0]", got)
	}
	later := time.AfterFunc(500*time.Millisecond, func() { _ = os.WriteFile(h.marks, []byte("c0\nc1\n"), 0o600) })
	t.Cleanup(func() { later.Stop() })
	start := time.Now()
	h.awaitRan(t, "c1")
	if time.Since(start) < 400*time.Millisecond {
		t.Fatalf("awaitRan returned before the mark was written")
	}
	h.neverRan(t, "c2", "after the delayed mark")
}

// TestHuman2AnswerIsTheWebInputsLastLine: the refusal is read from the web
// input's structured line, so a 403 without the interaction code is not taken
// for the creator rule's refusal.
func TestHuman2AnswerIsTheWebInputsLastLine(t *testing.T) {
	a, err := parseHuman2Answer("chromium noise\n{\"status\":403,\"code\":\"interaction/not-yours\",\"detail\":\"x\"}\n")
	if err != nil || a.Status != 403 || a.Code != human2NotYours {
		t.Fatalf("answer = %+v, %v", a, err)
	}
	if a, err := parseHuman2Answer("{\"status\":403}\n"); err != nil || a.Code == human2NotYours {
		t.Fatalf("a bare 403 = %+v, %v; want no not-yours code", a, err)
	}
	if _, err := parseHuman2Answer("error: page did not load\n"); err == nil {
		t.Fatal("an error line was read as an answer")
	}
}

// TestHuman2SecondFirstTurnAskIsNotTurnTwo: a model that asks twice in turn 1
// gets its second request refused at once (an unexpected event), and leg 2's
// wait reports it instead of taking that request for turn 2's.
func TestHuman2SecondFirstTurnAskIsNotTurnTwo(t *testing.T) {
	ask1 := human2Event{Event: "asked", Turn: 1, Call: "c1"}
	ask1again := human2Event{Event: "asked", Turn: 1, Call: "c1b"}
	extra := human2Event{Event: "unexpected", Turn: 1, Call: "c1b"}
	ask2 := human2Event{Event: "asked", Turn: 2, Call: "c2"}
	if _, ok, err := human2AskedIn([]human2Event{ask1, ask1again}, 2); ok || err != nil {
		t.Fatalf("turn 2 found in turn 1's two requests (ok %v, err %v)", ok, err)
	}
	if e, ok, err := human2AskedIn([]human2Event{ask1, ask1again, extra}, 2); ok || err == nil || !strings.Contains(err.Error(), "c1b") {
		t.Fatalf("an unexpected turn-1 request = %+v, %v, %v; want an error naming c1b", e, ok, err)
	}
	if e, ok, err := human2AskedIn([]human2Event{ask1, ask2}, 2); !ok || err != nil || e.Call != "c2" {
		t.Fatalf("turn 2's request = %+v, %v, %v; want c2", e, ok, err)
	}
	if e, ok, err := human2AskedIn([]human2Event{ask1, ask2}, 1); !ok || err != nil || e.Call != "c1" {
		t.Fatalf("turn 1's request = %+v, %v, %v; want c1", e, ok, err)
	}
}
