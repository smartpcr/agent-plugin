package crashtest_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// These tests are untagged, so the default gates run them: they build the testhook
// dsh themselves and drive the HOST-4 legs (E2E-G4-02, E2E-G4-03), and check the
// release build leaves the component out (E2E-G4-05, INV-G3).

func TestMain(m *testing.M) { dshbin.Main(m) }

const crashtestPkg = "github.com/smartpcr/agent-plugin/src/harness/internal/host/diag/crashtest"

// layer is the DSH_SCENARIO_HOST4_LAYER form for failure.
func layer(failure string) string {
	return `- insert: [{id: crash, name: diag.crashtest, config: {failure: "` + failure + `"}}]` + "\n"
}

// crashHome is a created temp home whose headless profile inserts the crash
// component with failure.
func crashHome(t *testing.T, failure string) string {
	t.Helper()
	root := temphome.New(t).Root()
	temphome.Layer(t, root, profile.Headless, layer(failure))
	return root
}

// run starts the testhook dsh headless on root and returns its exit code and
// standard error.
func run(t *testing.T, root string) (int, string) {
	t.Helper()
	cmd := exec.Command(dshbin.Path(t, "testhook"), "--home", root, "headless", "crash")
	var stderr bytes.Buffer
	cmd.Stdout = &stderr
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stderr.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), stderr.String()
	default:
		t.Fatalf("dsh: %v\n%s", err, stderr.String())
		return 0, ""
	}
}

func reports(t *testing.T, root string) []string {
	t.Helper()
	names, err := diag.Reports(home.New(root).Reports())
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// TestEachCrashLegExitsWithAnOwnerOnlyReport is E2E-G4-02: each failure ends the
// launch non-zero, with one new owner-only report named on standard error.
func TestEachCrashLegExitsWithAnOwnerOnlyReport(t *testing.T) {
	for _, failure := range []string{"load", "panic", "fault"} {
		t.Run(failure, func(t *testing.T) {
			root := crashHome(t, failure)
			before := reports(t, root)
			code, stderr := run(t, root)
			if code == 0 {
				t.Fatalf("exit 0, want non-zero\n%s", stderr)
			}
			after := reports(t, root)
			if len(after) != len(before)+1 {
				t.Fatalf("reports %v -> %v, want one new\n%s", before, after, stderr)
			}
			var added string
			for _, n := range after {
				if !slices.Contains(before, n) {
					added = n
				}
			}
			path := filepath.Join(home.New(root).Reports(), added)
			if err := home.CheckPrivate(path); err != nil {
				t.Errorf("report not owner-only: %v", err)
			}
			if !strings.Contains(stderr, "(report: "+path+")") {
				t.Errorf("stderr does not name %s:\n%s", path, stderr)
			}
			text, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"source:  diag.crashtest", "== goroutines", "goroutine "} {
				if !bytes.Contains(text, []byte(want)) {
					t.Errorf("report lacks %q:\n%s", want, text)
				}
			}
			if failure != "load" && !bytes.Contains(text, []byte("diag.Go")) {
				t.Errorf("report lacks the diag.Go goroutine stack:\n%s", text)
			}
			if failure == "fault" && !bytes.Contains(text, []byte("runtime error:")) {
				t.Errorf("fault report lacks the runtime error:\n%s", text)
			}
		})
	}
}

// TestTwelveLoadFailuresKeepTenReports is E2E-G4-03.
func TestTwelveLoadFailuresKeepTenReports(t *testing.T) {
	root := crashHome(t, "load")
	var first []string
	for i := range 12 {
		if code, stderr := run(t, root); code == 0 {
			t.Fatalf("run %d: exit 0\n%s", i+1, stderr)
		}
		if i < 2 {
			first = reports(t, root)
		}
	}
	got := reports(t, root)
	if len(got) != diag.MaxReports {
		t.Fatalf("%d reports, want %d: %v", len(got), diag.MaxReports, got)
	}
	if len(first) != 2 {
		t.Fatalf("after two runs: %v, want two reports", first)
	}
	for _, old := range first {
		if slices.Contains(got, old) {
			t.Errorf("oldest report %s kept", old)
		}
	}
}

// TestUnknownFailureIsRefused is E2E-G4-04 on the built binary: the entry is not
// active, and the refusal names the allowed values.
func TestUnknownFailureIsRefused(t *testing.T) {
	root := crashHome(t, "explode")
	_, stderr := run(t, root)
	if !strings.Contains(stderr, `failure "explode" is not one of load, panic, fault`) {
		t.Errorf("stderr lacks the refusal:\n%s", stderr)
	}
	if n := reports(t, root); len(n) != 0 {
		t.Errorf("a refused config wrote reports %v", n)
	}
}

// TestReleaseBuildLacksTheCrashComponent is E2E-G4-05 (INV-G3): dsh built with no
// tags does not depend on the package, and the release catalogue has no row.
func TestReleaseBuildLacksTheCrashComponent(t *testing.T) {
	dir, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the go tool is required: %v", err)
	}
	cmd := exec.Command(tool, "list", "-tags=", "-deps", "./cmd/dsh")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, "github.com/smartpcr/agent-plugin/src/harness/internal/host/diag") {
		t.Fatalf("go list output does not look like dsh's deps:\n%s", out)
	}
	if slices.Contains(deps, crashtestPkg) {
		t.Errorf("release dsh depends on %s", crashtestPkg)
	}
	golden, err := os.ReadFile(filepath.Join(dir, "internal", "boot", "catalog", "testdata", "catalog.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(golden, []byte("diag.crashtest")) {
		t.Error("the release catalogue golden lists diag.crashtest")
	}
}
