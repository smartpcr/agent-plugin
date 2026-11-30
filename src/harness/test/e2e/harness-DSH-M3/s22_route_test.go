//go:build e2e

package e2e

// Routing of a 22.x row to its package (operator decision webapp5-package):
// DH-E-WEBAPP-5 bridges the keyless lane's TestLane* of internal/testkit/web,
// every other automated row the scenario package, and a run of several tests
// passes only when each of them passed exactly once.

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestS22Route(t *testing.T) {
	cases := []struct {
		id, named, want, err string
	}{
		{"DH-E-WEBAPP-5", "internal/testkit/web", brgWeb, ""},
		{"DH-E-HOST-1", "", brgScenarios, ""},
		{"DH-E-WEBAPP-5", "", "", "runs its tests in ./internal/testkit/web, not ./internal/testkit/scenarios"},
		{"DH-E-HOST-1", "internal/testkit/web", "", "runs its tests in ./internal/testkit/scenarios, not ./internal/testkit/web"},
	}
	for _, c := range cases {
		got, err := brgRoute(c.id, c.named)
		switch {
		case c.err == "" && (err != nil || got != c.want):
			t.Errorf("brgRoute(%s, %q) = %q, %v; want %q", c.id, c.named, got, err, c.want)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("brgRoute(%s, %q) error %v, want one containing %q", c.id, c.named, err, c.err)
		}
	}
}

func TestS22BridgeArgsSelectExactlyTheTargets(t *testing.T) {
	one := brgArgs(brgScenarios, []string{"TestA"})
	if want := []string{"test", "-tags", "scenario", "-count=1", "-json", "-run", "^TestA$", brgScenarios}; !slices.Equal(one, want) {
		t.Fatalf("brgArgs one = %q, want %q", one, want)
	}
	several := brgArgs(brgWeb, []string{"TestLaneNetworkCut", "TestLaneHostileOutputIsInert"})
	if several[len(several)-1] != brgWeb {
		t.Fatalf("brgArgs runs %s, want %s", several[len(several)-1], brgWeb)
	}
	run := regexp.MustCompile(several[len(several)-2])
	for name, want := range map[string]bool{
		"TestLaneNetworkCut": true, "TestLaneHostileOutputIsInert": true,
		"TestLaneNetworkCutAgain": false, "XTestLaneNetworkCut": false, "TestLaneReset": false,
	} {
		if run.MatchString(name) != want {
			t.Errorf("-run %s matches %s = %v, want %v", run, name, !want, want)
		}
	}
}

// TestS22WebappFiveBridgesEveryLaneTest pins the WEBAPP-5 feature to
// internal/testkit/web and to every TestLane* the bridge's -tags scenario
// builds there, so a lane test added or renamed later cannot drop out silently.
func TestS22WebappFiveBridgesEveryLaneTest(t *testing.T) {
	data, err := os.ReadFile("dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_webapp_5.feature")
	if err != nil {
		t.Fatal(err)
	}
	_, scenarios := s22ParseFeature(string(data))
	var named []string
	for _, steps := range scenarios {
		for _, s := range steps {
			m := s22Bridge.FindStringSubmatch(s22StepLine.FindStringSubmatch(s)[2])
			if m == nil {
				continue
			}
			if pkg, err := brgRoute(m[3], m[2]); err != nil || pkg != brgWeb || m[3] != "DH-E-WEBAPP-5" {
				t.Fatalf("the WEBAPP-5 bridge step routes %s to %q (%v), want %s", m[3], m[2], err, brgWeb)
			}
			named = append(named, strings.Split(m[1], ", ")...)
		}
	}
	root, err := brgRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	decls, err := s22Declared(filepath.Join(root, "src", "harness", filepath.FromSlash(brgWeb)), false)
	if err != nil {
		t.Fatal(err)
	}
	var lane []string
	for test := range decls {
		if strings.HasPrefix(test, "TestLane") {
			lane = append(lane, test)
		}
	}
	slices.Sort(lane)
	slices.Sort(named)
	if len(lane) == 0 || !slices.Equal(named, lane) {
		t.Fatalf("WEBAPP-5 bridges %q, want the lane's tests %q", named, lane)
	}
	if state, err := s22Resolve("DH-E-WEBAPP-5", strings.Join(named, ","), decls, s22Owed); err != nil || state != "authored" {
		t.Fatalf("s22Resolve(DH-E-WEBAPP-5) = %q, %v; want authored", state, err)
	}
}

// TestS22BridgeRecordsAbsentE5AsNotRun runs the DH-E-API-2 scenario through the
// bridge with no E5 environment (Stage 5.3, TC-22s): its row reads not run,
// naming the absent second machine and proxy, and the step fails -- never a pass.
func TestS22BridgeRecordsAbsentE5AsNotRun(t *testing.T) {
	repo, err := brgRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(brgIndex)))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, filepath.FromSlash(brgIndex))), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(brgIndex)), index, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"DSH_SCENARIO_HOST2_BROWSER", "DSH_SCENARIO_HOST2_PROXY", "DSH_REQUIRE_SCENARIOS"} {
		t.Setenv(k, "")
	}
	var out bytes.Buffer
	b := &brgBridge{harness: filepath.Join(repo, "src", "harness"), pkg: brgScenarios, root: root, out: &out}
	r, err := b.run(t, "DH-E-API-2", "TestSecondMachineAdmittedOnlyAfterApproval")
	if r == nil {
		t.Fatalf("the bridge did not run DH-E-API-2: %v", err)
	}
	if err == nil || !strings.HasPrefix(r.Result, "not run (skipped: ") ||
		!strings.Contains(r.Result, "E5 absent") || !strings.Contains(r.Result, "DSH_SCENARIO_HOST2_BROWSER is not set") {
		t.Fatalf("bridged DH-E-API-2 without E5 = %q (err %v), want a failed step whose row is not run naming E5 absent", r.Result, err)
	}
	if !strings.Contains(out.String(), "| "+r.Result+" |") {
		t.Errorf("the bridge printed %q, want its row to read %q", out.String(), r.Result)
	}
}

// TestS22BridgeRunsSeveralTestsOfAnotherPackage runs the bridge with the real
// toolchain over the probe package (not the scenario package) with several
// targets: passed only when each passed once.
func TestS22BridgeRunsSeveralTestsOfAnotherPackage(t *testing.T) {
	repo, err := brgRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	index := filepath.Join(root, filepath.FromSlash(brgIndex))
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte(bafIndex), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		tests []string
		want  string
	}{
		{[]string{"TestPass", "TestPassToo"}, "passed"},
		{[]string{"TestPass", "TestMissing"}, "not run (no test TestMissing in " + bafProbe + ")"},
		{[]string{"TestPass", "TestFail"}, "failed"},
	}
	for _, c := range cases {
		var out bytes.Buffer
		b := &brgBridge{harness: filepath.Join(repo, "src", "harness"), pkg: bafProbe, root: root, out: &out}
		r, err := b.run(t, "DH-E-PROBE-1", c.tests...)
		if r == nil {
			t.Fatalf("the bridge did not run %v: %v", c.tests, err)
		}
		if r.Result != c.want || (err == nil) != (c.want == "passed") {
			t.Errorf("bridge %v = %q (err %v, passes %v), want %q", c.tests, r.Result, err, r.Passes, c.want)
		}
		if !strings.Contains(out.String(), "| "+c.want+" |") {
			t.Errorf("bridge %v printed %q, want its row to read %q", c.tests, out.String(), c.want)
		}
	}
}
