package guarded

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

var stage16 = []string{"DH-E-STORE-1", "DH-E-STORE-2", "DH-E-STORE-6", "DH-E-FS-3"}

func TestSelectDropsLinuxOnlyOnWindows(t *testing.T) {
	run, out := Select(WSL, stage16)
	if !slices.Equal(run, stage16) || len(out) != 0 {
		t.Errorf("wsl: run %v, out %v; want all four, none out", run, out)
	}
	run, out = Select(Windows, stage16)
	if want := []string{"DH-E-STORE-1", "DH-E-STORE-6", "DH-E-FS-3"}; !slices.Equal(run, want) {
		t.Errorf("windows: run %v, want %v", run, want)
	}
	if len(out) != 1 || out[0].ID != "DH-E-STORE-2" || out[0].Result() != "out of scope (impl.md 16.8 Linux only; TC-19s2)" {
		t.Fatalf("windows: out %v, want DH-E-STORE-2 out of scope by impl.md 16.8", out)
	}
	// The row the Windows lane records must be one the stage close accepts.
	ok := slices.ContainsFunc(closure.ScopeDecisions, func(d closure.ScopeDecision) bool {
		return d.ID == out[0].Decision && d.Applies(out[0].ID, Windows.Variant())
	})
	if !ok {
		t.Errorf("decision %q is not a closure scope decision covering %s %s", out[0].Decision, out[0].ID, Windows.Variant())
	}
}

func TestParseLane(t *testing.T) {
	for in, want := range map[string]Lane{"wsl": WSL, " Windows ": Windows} {
		if got, err := ParseLane(in); err != nil || got != want {
			t.Errorf("ParseLane(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseLane("macos"); err == nil {
		t.Error("ParseLane(macos) passed; macOS has no lane (platforms-windows-wsl)")
	}
}

func TestRequiresBuiltAllowsOnlyTheExecutingStage(t *testing.T) {
	x := &acceptance.Index{BuiltThrough: "DH-S-11", Stages: []acceptance.Stage{{ID: "DH-S-16", Scenarios: []acceptance.Entry{
		{ID: "DH-E-FS-3", Requires: []string{"DH-S-16"}},
		{ID: "DH-E-STORE-1"},
		{ID: "DH-E-X-1", Requires: []string{"DH-S-11", "DH-S-14"}},
	}}}}
	if err := RequiresBuilt(x, "DH-S-16", []string{"DH-E-FS-3", "DH-E-STORE-1"}); err != nil {
		t.Errorf("the executing stage as a requirement: %v", err)
	}
	err := RequiresBuilt(x, "DH-S-16", []string{"DH-E-X-1"})
	if err == nil || !strings.Contains(err.Error(), "DH-E-X-1 requires DH-S-14, not built") || strings.Contains(err.Error(), "DH-S-11,") {
		t.Errorf("an unbuilt earlier stage: %v; want DH-E-X-1 naming DH-S-14 only", err)
	}
	if err := RequiresBuilt(x, "DH-S-17", []string{"DH-E-FS-3"}); err == nil {
		t.Error("DH-S-16 unbuilt passed for a run of DH-S-17")
	}
}

// TestInputsOfTheStageScenarios reads the four step 16.8 scenario files: the
// preflight must name what the scenarios themselves read.
func TestInputsOfTheStageScenarios(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "src", "harness", "internal", "testkit", "scenarios")
	for _, tc := range []struct {
		file, test string
		want       []string
	}{
		{"store_two_process_scenario_test.go", "TestTwoProcessesShareOneHomeWithOneWriter", []string{
			"DSH_SCENARIO_STORE1_BEGIN", "DSH_SCENARIO_STORE1_CREATE", "DSH_SCENARIO_STORE1_KILL",
			"DSH_SCENARIO_STORE1_PID", "DSH_SCENARIO_STORE1_RESUME", "DSH_SCENARIO_STORE1_START"}},
		{"store_crash_recovery_scenario_test.go", "TestKilledHostRecoversHonestly", []string{
			"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_STORE2_DELETE", "DSH_SCENARIO_STORE2_KILL", "DSH_SCENARIO_STORE2_PROMPT",
			"DSH_SCENARIO_STORE2_REQUEST", "DSH_SCENARIO_STORE2_RESUME", "DSH_SCENARIO_STORE2_START"}},
		{"fs_two_process_scenario_test.go", "TestTwoProcessesAndAnEditorChangeOneFile", []string{
			"DSH_SCENARIO_FS3_EDITOR", "DSH_SCENARIO_FS3_LAYER", "DSH_SCENARIO_FS3_LOCK_TIMEOUT",
			"DSH_SCENARIO_FS3_MODEL", "DSH_SCENARIO_FS3_ROUTE"}},
		{"jobs_delivery_scenario_test.go", "TestScheduleSurvivesTheDeathOfItsDeliverer", []string{
			"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_JOBS2_LAYER"}},
	} {
		src, err := os.ReadFile(filepath.Join(dir, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		got, err := Inputs(tc.file, src, tc.test)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: inputs %v, %v; want %v", tc.test, got, err, tc.want)
		}
	}
	if _, err := Inputs("x_test.go", []byte("package x\n"), "TestMissing"); err == nil {
		t.Error("a missing test function passed")
	}
}

func TestMissing(t *testing.T) {
	env := map[string]string{"A": "a", "B": "  "}
	got := Missing([]string{"A", "B", "C"}, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if !slices.Equal(got, []string{"B", "C"}) {
		t.Errorf("Missing = %v, want [B C]: blank counts as unset", got)
	}
}

// DH-E-JOBS-2 counts only the signed-in route's reply: a layer file input that
// selects the replay provider is refused before the scenario runs, by its text,
// while a signed-in layer and a plain value are not.
func TestReplaysReadsALayerFile(t *testing.T) {
	if _, ok := NoReplay["DH-E-JOBS-2"]; !ok {
		t.Fatal("NoReplay does not name DH-E-JOBS-2, so the gate would record a replay run")
	}
	dir := t.TempDir()
	replay := filepath.Join(dir, "replay.yml")
	signed := filepath.Join(dir, "signed.yml")
	if err := os.WriteFile(replay, []byte("items:\n  - llm.replay\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(signed, []byte("items:\n  - llm.client\nroute: {route}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"REPLAY_LAYER": replay, "SIGNED_LAYER": signed, "MODEL": "opus", "FLAG": "dsh --replay x"}
	got := Replays([]string{"FLAG", "MODEL", "REPLAY_LAYER", "SIGNED_LAYER"}, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if !slices.Equal(got, []string{"FLAG", "REPLAY_LAYER"}) {
		t.Errorf("Replays = %v, want [FLAG REPLAY_LAYER]", got)
	}
}

// The two DH-S-27 batches run what the plan names on the lanes it names, and every
// ID they run is one the committed index lists under DH-S-27.
func TestBatchesOfDHS27(t *testing.T) {
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-27")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		step  string
		ids   []string
		lanes []Lane
		macOS bool
	}{
		{"27.8", []string{"DH-E-FS-4", "DH-E-CLI-1", "DH-E-CLI-2", "DH-E-VIEW-2"}, []Lane{WSL, Windows}, true},
		{"27.9", []string{"DH-E-SANDBOX-4"}, []Lane{Windows}, false},
	} {
		b, err := ParseBatch(" " + tc.step + " ")
		if err != nil {
			t.Fatal(err)
		}
		run, err := b.Select(ids)
		if err != nil || !slices.Equal(run, tc.ids) || !slices.Equal(b.Lanes, tc.lanes) || b.MacOS != tc.macOS || b.Stage != "DH-S-27" || b.Story != M4Story {
			t.Errorf("batch %s: run %v, %v, lanes %v, macOS %v; want %v on %v, macOS %v", tc.step, run, err, b.Lanes, b.MacOS, tc.ids, tc.lanes, tc.macOS)
		}
	}
	if _, err := Batches["27.8"].Select([]string{"DH-E-CLI-1", "DH-E-CLI-2"}); err == nil || !strings.Contains(err.Error(), "DH-E-FS-4, DH-E-VIEW-2") {
		t.Errorf("a stage not indexing FS-4 and VIEW-2: %v; want both named", err)
	}
	ids28, err := x.Required("DH-S-28")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBatch("28.3")
	if err != nil {
		t.Fatal(err)
	}
	if run, err := b.Select(ids28); err != nil || !slices.Equal(run, []string{"DH-E-SANDBOX-6", "DH-E-FS-5", "DH-E-STORAGE-4"}) || !slices.Equal(b.Lanes, []Lane{WSL}) || b.SSHHostInput != "DSH_SSH_HOST_ALIAS" {
		t.Errorf("batch 28.3: run %v, %v, lanes %v, input %q", run, err, b.Lanes, b.SSHHostInput)
	}
}

func TestBatchSSHAlias(t *testing.T) {
	b := Batches["28.3"]
	if got, err := b.SSHAlias("e3-scratch"); err != nil || got != "e3-scratch" {
		t.Errorf("SSHAlias(e3-scratch) = %q, %v", got, err)
	}
	for _, v := range []string{"", "-oProxyCommand=x", "a b", "a\nb"} {
		if _, err := b.SSHAlias(v); err == nil {
			t.Errorf("SSHAlias(%q) passed; want refused", v)
		}
	}
}

// Batch 35.7 runs DH-E-STORE-5, DH-E-HUMAN-3 and DH-E-LLM-6, indexed under
// DH-S-35, and DH-E-STORE-1 again in its feedback form (M4-I-7), indexed once
// under DH-S-16 and borrowed from it, on WSL and Windows with macOS rows, the
// keychain probe and the secret scan. A borrowed ID its owner does not index,
// or one the batch does not run, is refused.
func TestBatchOfDHS35(t *testing.T) {
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-35")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBatch("35.7")
	if err != nil {
		t.Fatal(err)
	}
	run, err := b.Select(ids)
	want := []string{"DH-E-STORE-5", "DH-E-HUMAN-3", "DH-E-LLM-6", "DH-E-STORE-1"}
	if err != nil || !slices.Equal(run, want) || !slices.Equal(b.Lanes, []Lane{WSL, Windows}) || !b.MacOS ||
		!b.Keychain || !b.SecretScan || b.Stage != "DH-S-35" || b.Story != M4Story {
		t.Errorf("batch 35.7 = %+v: run %v, %v; want %v of DH-S-35 on WSL and Windows", b, run, err, want)
	}
	if err := b.Lend(x.Required); err != nil {
		t.Errorf("Lend: %v", err)
	}
	if _, err := b.Select(slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == "DH-E-HUMAN-3" })); err == nil || !strings.Contains(err.Error(), "DH-E-HUMAN-3") {
		t.Errorf("Select without DH-E-HUMAN-3 indexed: %v", err)
	}
	wrong := b
	wrong.Borrowed = map[string]string{"DH-E-STORE-1": "DH-S-35", "DH-E-FS-4": "DH-S-27"}
	if err := wrong.Lend(x.Required); err == nil || !strings.Contains(err.Error(), "borrows DH-E-STORE-1 from DH-S-35, which does not index it") ||
		!strings.Contains(err.Error(), "borrows DH-E-FS-4, which it does not run") {
		t.Errorf("Lend of a wrong borrow: %v", err)
	}
}

// Batch 42.8 runs DH-E-UISIDE-1 and DH-E-UIKIT-4, indexed under DH-S-42, on
// the Windows lane with the operator's pinned Chrome.
func TestBatchOfDHS42(t *testing.T) {
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-42")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBatch("42.8")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"DH-E-UISIDE-1", "DH-E-UIKIT-4"}
	if run, err := b.Select(ids); err != nil || !slices.Equal(run, want) || !slices.Equal(b.Lanes, []Lane{Windows}) || b.Stage != "DH-S-42" || b.Story != M4Story {
		t.Errorf("batch 42.8 = %+v: run %v, %v; want %v of DH-S-42 on Windows", b, run, err, want)
	}
	if _, err := b.Select([]string{"DH-E-UIKIT-4"}); err == nil || !strings.Contains(err.Error(), "DH-E-UISIDE-1") {
		t.Errorf("Select without DH-E-UISIDE-1 indexed: %v", err)
	}
}

// Batch 43.9 runs the four settings scenarios indexed under DH-S-43, in the
// order impl.md names them, on both lanes, except DH-E-UISET-4, which only the
// WSL lane starts and requires (its plugin never starts on Windows); a run
// missing any of them is refused, and so is a lane-bound ID the batch lacks.
func TestBatchOfDHS43(t *testing.T) {
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-43")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBatch("43.9")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"DH-E-UISET-1", "DH-E-STORAGE-5", "DH-E-UISET-4", "DH-E-UISET-3"}
	run, err := b.Select(ids)
	if err != nil || !slices.Equal(run, want) || !slices.Equal(b.Lanes, []Lane{WSL, Windows}) || b.Stage != "DH-S-43" || b.Story != M4Story {
		t.Errorf("batch 43.9 = %+v: run %v, %v; want %v of DH-S-43 on WSL and Windows", b, run, err, want)
	}
	if got := b.On(WSL, run); !slices.Equal(got, want) {
		t.Errorf("the WSL lane runs %v, want %v", got, want)
	}
	if got := b.On(Windows, run); !slices.Equal(got, []string{"DH-E-UISET-1", "DH-E-STORAGE-5", "DH-E-UISET-3"}) {
		t.Errorf("the Windows lane runs %v, want all but DH-E-UISET-4", got)
	}
	if !slices.Equal(run, want) {
		t.Errorf("On changed the selection it was given: %v", run)
	}
	bad := b
	bad.OnlyOn = map[string]Lane{"DH-E-UISET-9": WSL}
	if _, err := bad.Select(ids); err == nil || !strings.Contains(err.Error(), "DH-E-UISET-9") {
		t.Errorf("Select with a lane-bound ID the batch does not run: %v", err)
	}
	if _, err := b.Select([]string{"DH-E-UISET-1", "DH-E-STORAGE-5", "DH-E-UISET-3"}); err == nil || !strings.Contains(err.Error(), "DH-E-UISET-4") {
		t.Errorf("Select without DH-E-UISET-4 indexed: %v", err)
	}
}

// Batch 30.8 runs DH-E-JOBS-2, indexed under DH-S-30, on the WSL lane alone.
func TestBatchOfDHS30(t *testing.T) {
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-30")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBatch("30.8")
	if err != nil {
		t.Fatal(err)
	}
	run, err := b.Select(ids)
	if err != nil || !slices.Equal(run, []string{"DH-E-JOBS-2"}) || !slices.Equal(b.Lanes, []Lane{WSL}) ||
		b.RunsOn(Windows) || b.MacOS || b.Stage != "DH-S-30" || b.Story != M4Story {
		t.Errorf("batch 30.8 = %+v: run %v, %v; want DH-E-JOBS-2 of DH-S-30 on WSL only", b, run, err)
	}
	if RoutePreflight["DH-E-JOBS-2"] != "claude-code" {
		t.Error("DH-E-JOBS-2 answers on the signed-in Claude route; its batch must run the route preflight first")
	}
}

// Batch 34.9 runs DH-E-BOOT-3, indexed under DH-S-34, on the WSL lane only.
func TestBatchOfDHS34(t *testing.T) {
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-34")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBatch("34.9")
	if err != nil {
		t.Fatal(err)
	}
	run, err := b.Select(ids)
	if err != nil || !slices.Equal(run, []string{"DH-E-BOOT-3"}) || !slices.Equal(b.Lanes, []Lane{WSL}) || b.MacOS || b.Stage != "DH-S-34" || b.Story != M4Story {
		t.Errorf("batch 34.9: run %v, %v, lanes %v, macOS %v", run, err, b.Lanes, b.MacOS)
	}
	// e2e-scenarios.md: 34.9 runs the model-route-claude-code preflight, where a
	// real model runs, so the sign-in probe and the route preflight gate it and a
	// replay input fails it closed.
	if SignIn["DH-E-BOOT-3"] != acceptance.CredentialClaude || RoutePreflight["DH-E-BOOT-3"] != "claude-code" || NoReplay["DH-E-BOOT-3"] == "" {
		t.Errorf("DH-E-BOOT-3: sign-in %q, route preflight %q, no-replay %q", SignIn["DH-E-BOOT-3"], RoutePreflight["DH-E-BOOT-3"], NoReplay["DH-E-BOOT-3"])
	}
	file := filepath.Join("..", "..", "..", "src", "harness", "internal", "testkit", "scenarios", "boot_plugin_lifecycle_scenario_test.go")
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if in, err := Inputs(file, src, "TestPluginDirectoryLifecycle"); err != nil || !slices.Contains(in, "DSH_SCENARIO_CLAUDE_CODE_MODEL") {
		t.Errorf("DH-E-BOOT-3 inputs %v, %v: want the signed-in Claude Code route's model", in, err)
	}
}

// Batch 46.7 runs DH-E-ELECTRONBUILDER-2, indexed under DH-S-46, on the
// Windows lane alone, as a non-elevated standard user on a clean machine; its
// scenario reads the two release tags, the pinned thumbprint and the seed.
func TestBatchOfDHS46(t *testing.T) {
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required("DH-S-46")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseBatch("46.7")
	if err != nil {
		t.Fatal(err)
	}
	run, err := b.Select(ids)
	if err != nil || !slices.Equal(run, []string{"DH-E-ELECTRONBUILDER-2"}) || !slices.Equal(b.Lanes, []Lane{Windows}) ||
		!b.NonElevated || !b.StandardUser || !b.CleanMachine || b.MacOS || b.Stage != "DH-S-46" || b.Story != M4Story {
		t.Errorf("batch 46.7 = %+v: run %v, %v", b, run, err)
	}
	file := filepath.Join("..", "..", "..", "src", "harness", "internal", "testkit", "scenarios", "release_lifecycle_scenario_test.go")
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	in, err := Inputs(file, src, "TestSignedBinaryLifecycleKeepsTheHome")
	for _, want := range []string{"DSH_RELEASE_TAG", "DSH_UPGRADE_FROM_TAG", "DSH_RELEASE_THUMBPRINT", "DSH_SCENARIO_ELECTRONBUILDER2_SEED"} {
		if err != nil || !slices.Contains(in, want) {
			t.Errorf("DH-E-ELECTRONBUILDER-2 inputs %v, %v: want %s", in, err, want)
		}
	}
}

func TestCleanMachine(t *testing.T) {
	sep := string(os.PathListSeparator)
	local := filepath.Join("C:", "Users", "u", "AppData", "Local")
	present := map[string]bool{}
	exists := func(p string) bool { return present[p] }
	if err := CleanMachine("a"+sep+sep+"b", local, exists); err != nil {
		t.Errorf("a clean machine: %v", err)
	}
	present[filepath.Join("b", "dsh.exe")] = true
	present[InstallDir(local)] = true
	err := CleanMachine("a"+sep+"b", local, exists)
	if err == nil || !strings.Contains(err.Error(), filepath.Join("b", "dsh.exe")) || !strings.Contains(err.Error(), filepath.Join(local, "Programs", "dsh")+" exists") {
		t.Errorf("dsh on PATH and installed: %v", err)
	}
	if err := CleanMachine("", "", exists); err == nil || !strings.Contains(err.Error(), "LOCALAPPDATA is unset") {
		t.Errorf("no LOCALAPPDATA: %v", err)
	}
}

func TestAdministrator(t *testing.T) {
	user := "BUILTIN\\Users Alias S-1-5-32-545 Mandatory group\r\nMandatory Label\\Medium Mandatory Level Label S-1-16-8192\r\n"
	if Administrator(user) {
		t.Error("a standard user read as an administrator")
	}
	if !Administrator(user + "BUILTIN\\Administrators Alias S-1-5-32-544 Group used for deny only\r\n") {
		t.Error("a filtered administrator read as a standard user")
	}
	if Administrator("S-1-5-32-5440 x") {
		t.Error("a SID merely starting with S-1-5-32-544 read as BUILTIN\\Administrators")
	}
}

// ACLRoots reads DSH_SCENARIO_SANDBOX4_ROOTS exactly as DH-E-SANDBOX-4 does
// (raw filepath.SplitList, two entries), so the preflight admits only a value
// the scenario accepts: the scratch account's two user directories, none empty,
// space-padded or named twice.
func TestBatchACLRoots(t *testing.T) {
	b := Batches["27.9"]
	sep := string(os.PathListSeparator)
	if got, err := b.ACLRoots("a" + sep + "b"); err != nil || !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("ACLRoots = %v, %v; want [a b]", got, err)
	}
	for _, tc := range []struct{ value, want string }{
		{"", "names 0 directories"},
		{"a", "names 1 directories"},
		{"a" + sep + "b" + sep + "c", "names 3 directories"},
		{" a" + sep + sep + "b ", "names 3 directories"},
		{"a" + sep, `entry 2 ("") is empty or space-padded`},
		{" a" + sep + "b", `entry 1 (" a") is empty or space-padded`},
		{"a" + sep + "b ", `entry 2 ("b ") is empty or space-padded`},
		{"a" + sep + "a", "names a twice"},
		{"a" + sep + "a" + string(filepath.Separator), "twice"},
	} {
		if got, err := b.ACLRoots(tc.value); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ACLRoots(%q) = %v, %v; want an error naming %q", tc.value, got, err, tc.want)
		}
	}
}

func TestElevated(t *testing.T) {
	medium := "Mandatory Label\\Medium Mandatory Level Label            S-1-16-8192\r\n"
	if sid, ok := Elevated("BUILTIN\\Users Alias S-1-5-32-545\r\n" + medium); ok {
		t.Errorf("a medium token read elevated (%s)", sid)
	}
	for _, sid := range []string{"S-1-16-12288", "S-1-16-16384"} {
		if got, ok := Elevated("Mandatory Label\\High Mandatory Level Label  " + sid + "\r\n"); !ok || got != sid {
			t.Errorf("label %s: %q, %v; want elevated", sid, got, ok)
		}
	}
	if _, ok := Elevated("S-1-16-122880 x"); ok {
		t.Error("a SID merely starting with S-1-16-12288 read elevated")
	}
}

func TestACLDiff(t *testing.T) {
	before := map[string]string{
		`C:\u\a`: "C:\\u\\a NT AUTHORITY\\SYSTEM:(OI)(CI)(F)\n        BUILTIN\\Users:(RX)\n\nSuccessfully processed 1 files\n",
		`C:\u\b`: "C:\\u\\b BUILTIN\\Users:(RX)\n",
	}
	same := map[string]string{`C:\u\a`: strings.ReplaceAll(before[`C:\u\a`], "        ", "   "), `C:\u\b`: before[`C:\u\b`]}
	if d := ACLDiff(before, same); len(d) != 0 {
		t.Errorf("equal listings (padding aside): %q", d)
	}
	after := map[string]string{`C:\u\a`: before[`C:\u\a`] + "        S-1-5-21-1-2-3-1001:(OI)(CI)(M)\n"}
	d := ACLDiff(before, after)
	if len(d) != 2 || !strings.Contains(d[0], `S-1-5-21-1-2-3-1001:(OI)(CI)(M)`) || !strings.Contains(d[1], `C:\u\b: no listing after`) {
		t.Errorf("ACLDiff = %q; want the added entry on a and b missing", d)
	}
}

// The DH-S-52 batch runs the plan's IDs on the WSL lane alone, its hosted IDs
// start nothing until their service is named, and each ID names the listings its
// run must log.
func TestBatchOfDHS52(t *testing.T) {
	b := Batches["52.14"]
	if want := closure.M5GuardedBatches["52.14"].Scenarios; !slices.Equal(b.IDs, want) {
		t.Errorf("52.14 runs %v, the closure gate asks for %v", b.IDs, want)
	}
	if !b.RunsOn(WSL) || b.RunsOn(Windows) || !b.SecretScan {
		t.Errorf("52.14 lanes %v, secret scan %v; want WSL with the scan", b.Lanes, b.SecretScan)
	}
	for _, tc := range []struct {
		name, url string
		start     []string
		dropped   []string
	}{
		{"unset", "", []string{"DH-E-BOOT-5", "DH-E-EXT-3"}, []string{"DH-E-CONNECT-3", "DH-E-UISET-5"}},
		{"blank", "  ", []string{"DH-E-BOOT-5", "DH-E-EXT-3"}, []string{"DH-E-CONNECT-3", "DH-E-UISET-5"}},
		{"provided", "https://mcp.example", b.IDs, nil},
	} {
		start, dropped := b.Unprovided(b.IDs, func(n string) (string, bool) { return tc.url, n == HostedMCPInput })
		if !slices.Equal(start, tc.start) || !slices.Equal(dropped["hosted-oauth-mcp"], tc.dropped) {
			t.Errorf("%s: starts %v and drops %v, want %v and %v", tc.name, start, dropped, tc.start, tc.dropped)
		}
	}
	for _, id := range b.IDs {
		var lines []string
		for _, l := range b.Listings[id] {
			lines = append(lines, "TestIt: "+l+": []")
		}
		if len(lines) == 0 || len(b.MissingListings(id, "TestIt", lines)) != 0 {
			t.Errorf("%s: listings %v read as missing from %v", id, b.Listings[id], lines)
		}
		if got := b.MissingListings(id, "TestIt", append(lines[1:], "TestOther: "+b.Listings[id][0]+": []")); !slices.Equal(got, b.Listings[id][:1]) {
			t.Errorf("%s: missing %v, want %v", id, got, b.Listings[id][:1])
		}
	}
}

// The DH-S-54 batch runs the plan's IDs on both lanes and records the macOS rows
// as not run; DH-E-XFORGE-3 starts only when both test repositories and the
// recording proxy are named, and is dropped once, for the first that is not;
// DH-E-SUBAGENT-7 starts only when a Codex executable is named.
func TestBatchOfDHS54(t *testing.T) {
	b := Batches["54.7"]
	if want := closure.M5GuardedBatches["54.7"].Scenarios; !slices.Equal(b.IDs, want) {
		t.Errorf("54.7 runs %v, the closure gate asks for %v", b.IDs, want)
	}
	if !b.RunsOn(WSL) || !b.RunsOn(Windows) || !b.MacOS || !b.SecretScan {
		t.Errorf("54.7 lanes %v, macOS %v, secret scan %v; want both lanes, the macOS rows and the scan", b.Lanes, b.MacOS, b.SecretScan)
	}
	if start, dropped := b.Unprovided(b.IDs, func(string) (string, bool) { return "", false }); slices.Contains(start, "DH-E-SUBAGENT-7") || !slices.Equal(dropped["codex"], []string{"DH-E-SUBAGENT-7"}) {
		t.Errorf("no Codex named: starts %v and drops %v", start, dropped)
	}
	for _, tc := range []struct{ github, gitlab, proxy, dropped string }{
		{"", "", "", "github-test-repo"},
		{"", "a/b", "http://p:1", "github-test-repo"},
		{"a/b", "", "http://p:1", "gitlab-test-repo"},
		{"a/b", "a/b", "", "tls-proxy"},
		{"a/b", "a/b", "http://p:1", ""},
	} {
		in := map[string]string{GitHubRepoInput: tc.github, GitLabRepoInput: tc.gitlab, TLSProxyInput: tc.proxy, CodexInput: "/opt/codex"}
		start, dropped := b.Unprovided(b.IDs, func(n string) (string, bool) { v, ok := in[n]; return v, ok })
		if slices.Contains(start, "DH-E-XFORGE-3") != (tc.dropped == "") || tc.dropped != "" && (len(dropped) != 1 || !slices.Equal(dropped[tc.dropped], []string{"DH-E-XFORGE-3"})) {
			t.Errorf("%+v: starts %v and drops %v", tc, start, dropped)
		}
	}
	for _, id := range b.IDs {
		if len(b.Listings[id]) == 0 {
			t.Errorf("%s names no listing", id)
		}
	}
}

// Every scratch repository and every route owes its own listings: one's never
// stand for another's, and an after listing that differs from before is no proof
// of a cleanup.
func TestMissingListingsPerRepository(t *testing.T) {
	b := Batches["54.7"]
	repo := func(by, name string) []string {
		return []string{
			by + ": worktrees before: " + name + `: "` + name + ` main"`, by + ": branches before: " + name + `: ["main 1"]`,
			by + ": worktrees after: " + name + `: "` + name + ` main"`, by + ": branches after: " + name + `: ["main 1"]`,
		}
	}
	cc, cp := "TestIt/claude-code", "TestIt/copilot-cli"
	const tree = `/r/a/.agents/worktrees/x`
	gone := func(files string) string {
		return `TestIt: checkout left behind: a: "` + tree + `" on "dsh-x" with ` + files
	}
	// one is repository a with after as its two after listings, and more lines.
	one := func(trees, branches string, more ...string) []string {
		return append([]string{`TestIt: worktrees before: a: "/r/a 1 [main]"`, `TestIt: branches before: a: ["main 1"]`,
			`TestIt: worktrees after: a: ` + trees, `TestIt: branches after: a: ` + branches, "TestIt: versions: git 2"}, more...)
	}
	leftTrees, leftBranches := `"/r/a 1 [main]\n`+tree+` 2 [dsh-x]"`, `["dsh-x 2" "main 1"]`
	differs := []string{"worktrees after: a (differs from before)", "branches after: a (differs from before)"}
	both := append(append(repo("TestIt", "a"), repo("TestIt", "b")...), "TestIt: versions: git 2")
	routes := append(append(repo(cc, "a"), repo(cp, "a")...), cc+": versions: git 2", cp+": versions: git 2")
	for _, tc := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"nothing", nil, worktreeListings},
		{"both repositories", both, nil},
		{"one repository's after listing is missing", slices.Delete(slices.Clone(both), 6, 7), []string{"worktrees after: b"}},
		{"one repository was never listed after", append(slices.Clone(both[:6]), both[8]), []string{"worktrees after: b", "branches after: b"}},
		{"the after listings are another repository's", append(append(slices.Clone(both[:2]), repo("TestIt", "c")[2:]...), both[8]),
			[]string{"worktrees after: a", "branches after: a", "worktrees before: c", "branches before: c"}},
		{"a branch is left", append(slices.Clone(both[:7]), `TestIt: branches after: b: ["dsh-x 2" "main 1"]`, both[8]), []string{"branches after: b (differs from before)"}},
		{"no listing names a repository", []string{"TestIt: worktrees before: x", "TestIt: branches before: : [\"main 1\"]", "TestIt: worktrees after: x", "TestIt: branches after: x", "TestIt: versions: git 2"},
			[]string{"worktrees before (malformed)", "worktrees after (malformed)", "branches before (malformed)", "branches after (malformed)"}},
		{"a listing lists nothing", one(`"/r/a 1 [main]"`, `[]`), []string{"branches after (malformed)", "branches after: a"}},
		{"a repository is listed twice, differently", append(slices.Clone(both), `TestIt: branches after: b: ["dsh-x 2"]`),
			[]string{"branches after: b (listed twice, differently)", "branches after: b (differs from before)"}},
		{"a repository is listed twice, alike", append(slices.Clone(both), both[7]), nil},
		{"a named dirty checkout is left with its branch", one(leftTrees, leftBranches, gone(`["?? draft.txt"]`)), nil},
		{"a checkout is left and not named", one(leftTrees, leftBranches), differs},
		{"a checkout with no file is left", one(leftTrees, leftBranches, gone(`[]`)), append([]string{"checkout left behind: a (names no file)"}, differs...)},
		{"another branch is left beside the named checkout", one(leftTrees, `["dsh-x 2" "dsh-y 2" "main 1"]`, gone(`["?? draft.txt"]`)), differs[1:]},
		{"the user's branch went with the named checkout left", one(leftTrees, `["dsh-x 2"]`, gone(`["?? draft.txt"]`)), differs[1:]},
		{"the named checkout is not there", one(`"/r/a 1 [main]"`, `["main 1"]`, gone(`["?? draft.txt"]`)), differs},
		{"both routes", routes, nil},
		{"one route's after listing is missing", slices.Delete(slices.Clone(routes), 7, 8), []string{"branches after of copilot-cli"}},
		{"one route names no version", routes[:9], []string{"versions of copilot-cli"}},
	} {
		if got := b.MissingListings("DH-E-XFORGE-2", "TestIt", tc.lines); !slices.Equal(got, tc.want) && len(got)+len(tc.want) > 0 {
			t.Errorf("%s: missing %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, id := range []string{"DH-E-XFORGE-1", "DH-E-XFORGE-4", "DH-E-SUBAGENT-7"} {
		if got := b.AccountClass(id); got != "signed-in-route" {
			t.Errorf("%s runs on account class %q, want the signed-in route", id, got)
		}
	}
	if got := b.AccountClass("DH-E-XFORGE-2"); got != "none (keyless)" {
		t.Errorf("DH-E-XFORGE-2 runs on account class %q, want a label the records gate accepts", got)
	}
}

// The runner's Codex floor and version pattern are the codex provider's own, so a
// version the provider refuses never passes the preflight.
func TestCodexFloorIsTheProviders(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "src", "harness", "internal", "delegate", "subagent", "codex", "codex.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("var Floor = clientroute.Version{Major: %d, Minor: %d, Patch: %d}", codexFloor[0], codexFloor[1], codexFloor[2]),
		"var versionLine = regexp.MustCompile(`" + codexVersion.String() + "`)",
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("the codex provider does not declare %s", want)
		}
	}
}

// CodeHost asks the client about its sign-in, then about the repository, tells
// neither the repository nor more than how the client ended, and asks nothing of
// a name that is no repository.
func TestCodeHost(t *testing.T) {
	for _, tc := range []struct {
		client, repo, fails string
		asked               int
		err                 string
	}{
		{"gh", "owner/scratch", "", 2, ""},
		{"glab", "group/sub/scratch", "", 2, ""},
		{"gh", "owner/scratch", "auth", 1, "gh auth status: exit status 1"},
		{"glab", "owner/scratch", "repo", 2, "glab repo view: exit status 1"},
		{"gh", "scratch", "", 0, "not named <owner>/<name>"},
		{"gh", "--web/scratch", "", 0, "not named <owner>/<name>"},
		{"gh", "https://user:pw@github.com/owner/scratch", "", 0, "not named <owner>/<name>"},
		{"hub", "owner/scratch", "", 0, "no code host"},
	} {
		var asked []string
		err := CodeHost(t.Context(), tc.client, tc.repo, func(_ context.Context, name string, args ...string) error {
			asked = append(asked, name+" "+strings.Join(args, " "))
			if args[0] == tc.fails {
				return errors.New("exit status 1")
			}
			return nil
		})
		if len(asked) != tc.asked || (err != nil) != (tc.err != "") || err != nil && (!strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), "scratch")) {
			t.Errorf("%s %s failing %q: asked %q, %v; want %d questions and %q", tc.client, tc.repo, tc.fails, asked, err, tc.asked, tc.err)
		}
		if len(asked) == 2 && !strings.HasSuffix(asked[1], "/"+tc.repo) {
			t.Errorf("the repository asked about is %q, want %s", asked[1], tc.repo)
		}
	}
}

// Nothing that glab inherits sends it to another host or turns its certificate check
// off; any other program keeps the runner's environment.
func TestClientEnv(t *testing.T) {
	want := map[string]string{"GITLAB_API_HOST": "gitlab.com", "GITLAB_SUBFOLDER": "", "GLAB_API_PROTOCOL": "https", "API_PROTOCOL": "https",
		"GLAB_SKIP_TLS_VERIFY": "false", "SKIP_TLS_VERIFY": "false", "GLAB_ENABLE_CI_AUTOLOGIN": "false", "GITLAB_TOKEN": "hostile"}
	for name := range want {
		t.Setenv(name, "hostile")
	}
	got := map[string]string{}
	for _, kv := range ClientEnv("glab") {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	for name, v := range want {
		if got[name] != v {
			t.Errorf("glab gets %s=%q, want %q", name, got[name], v)
		}
	}
	if !slices.Equal(ClientEnv("gh"), os.Environ()) {
		t.Error("gh gets another environment than the runner's")
	}
}

// answer is a transport whose every answer is 200 with body.
type answer struct{ body io.Reader }

func (a answer) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(a.body), Request: r}, nil
}

// Discover reads the protected-resource document of the server's own path, then
// of its origin, and refuses an address that is not https or holds a credential
// before it sends anything.
func TestDiscover(t *testing.T) {
	const doc = "/.well-known/oauth-protected-resource"
	served, body := doc, `{"authorization_servers": ["https://issuer.example"]}`
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.URL.Path != served {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	for _, path := range []string{doc + "/mcp", doc} {
		served = path
		if got, err := Discover(t.Context(), srv.Client(), srv.URL+"/mcp"); err != nil || got != srv.URL+path {
			t.Errorf("served at %s: %q %v", path, got, err)
		}
	}
	body = `{}`
	if _, err := Discover(t.Context(), srv.Client(), srv.URL); err == nil || !strings.Contains(err.Error(), "names no authorization server") || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("a document without an authorization server: %v", err)
	}
	// An answer that cannot be read: the error tells its kind, neither the addresses
	// of a lost connection nor what the server sent.
	lost := &net.OpError{Op: "read", Net: "tcp", Source: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 49320}, Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 443}, Err: errors.New("reset")}
	for name, tc := range map[string]struct {
		body io.Reader
		kind string
	}{
		"a lost connection": {io.MultiReader(strings.NewReader(`{"authorization_servers": [`), iotest.ErrReader(lost)), "*net.OpError"},
		"no JSON":           {strings.NewReader("\u2603"), "*json.SyntaxError"},
	} {
		client := &http.Client{Transport: answer{tc.body}}
		want := "the origin's discovery document: the answer did not read as JSON (" + tc.kind + ")"
		if _, err := Discover(t.Context(), client, "https://mcp.example"); err == nil || err.Error() != want || errors.Is(err, lost) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	asked = 0
	for raw, want := range map[string]string{
		"http://mcp.example/mcp": "not https",
		"mcp.example":            "not an absolute URL",
		strings.Replace(srv.URL, "http://", "http://user:pw@", 1): "holds a credential",
	} {
		if _, err := Discover(t.Context(), srv.Client(), raw); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "pw") {
			t.Errorf("%s: %v, want a refusal saying %q", raw, err, want)
		}
	}
	if asked != 0 {
		t.Errorf("a refused address was asked %d times", asked)
	}
}
