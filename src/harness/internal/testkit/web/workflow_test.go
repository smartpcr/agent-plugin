package web

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/yamlx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// laneControls are the three control builds of TC-19s (M3-DOD-3, DH-E-WEBAPP-5):
// lane builds that drop a stream event, log a script error from the page, and
// leave a recorded reply unused. Each must fail the lane.
var laneControls = []string{"lanecontrol_drop_event", "lanecontrol_script_error", "lanecontrol_unused_recording"}

// TestBrowserLaneWorkflowCarriesNoSecret is the TC-16s golden "The lane carries
// no secret" (gate): the committed harness-browser-lane.yml references no
// secret and no environment, reads the repository only, runs the lane's run
// contract on ubuntu-latest and windows-latest, expects each of the three
// control builds to fail, and its parsed job list equals browser-lane.golden.
func TestBrowserLaneWorkflowCarriesNoSecret(t *testing.T) {
	mod, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(mod, "..", "..", ".github", "workflows", "harness-browser-lane.yml")
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(text), "secrets.") {
		t.Error("the workflow references secrets.")
	}
	doc, err := yamlx.Parse(path, text)
	if err != nil {
		t.Fatal(err)
	}
	root := doc.Value()
	if perms, _ := root.Get("permissions"); fmt.Sprint(perms.Plain()) != "map[contents:read]" {
		t.Errorf("permissions %v, want contents: read only", perms.Plain())
	}
	jobs, ok := root.Get("jobs")
	if !ok || jobs.Kind != yamlx.Map {
		t.Fatal("the workflow has no jobs")
	}
	var list strings.Builder
	var runners []string
	for _, job := range jobs.Fields {
		if _, ok := job.Value.Get("environment"); ok {
			t.Errorf("job %s names an environment", job.Key)
		}
		on, _ := job.Value.Get("runs-on")
		runners = append(runners, on.Text)
		fmt.Fprintf(&list, "job %s runs-on %s\n", job.Key, on.Text)
		steps, _ := job.Value.Get("steps")
		lane, controls := false, false
		for _, step := range steps.Items {
			name, _ := step.Get("name")
			uses, _ := step.Get("uses")
			run, _ := step.Get("run")
			fmt.Fprintf(&list, "  step %s\n", strings.TrimSpace(name.Text+" "+uses.Text))
			if strings.Contains(run.Text, "go -C src/harness test -tags scenario -count=1 -json") &&
				strings.Contains(run.Text, "-run '^TestLane' ./internal/testkit/web/...") {
				lane = true
			}
			env, _ := step.Get("env")
			if c, ok := env.Get("LANE_CONTROLS"); ok {
				got := strings.Fields(c.Text)
				if !slices.Equal(got, laneControls) {
					t.Errorf("job %s runs the control builds %q, want %q", job.Key, got, laneControls)
				}
				// A control that passes exits 1; one that fails must fail a TestLane test.
				if !strings.Contains(run.Text, `if go -C src/harness test -tags "scenario,$control"`) || !strings.Contains(run.Text, "passed the lane") ||
					!strings.Contains(run.Text, "exit 1") || !strings.Contains(run.Text, "--- FAIL: TestLane") {
					t.Errorf("job %s does not expect every control build to fail a TestLane test:\n%s", job.Key, run.Text)
				}
				controls = true
				for _, c := range got {
					fmt.Fprintf(&list, "    control %s must fail\n", c)
				}
			}
		}
		if !lane || !controls {
			t.Errorf("job %s: runs the lane %v, runs the control builds %v; want both", job.Key, lane, controls)
		}
	}
	slices.Sort(runners)
	if !slices.Equal(runners, []string{"ubuntu-latest", "windows-latest"}) {
		t.Errorf("runners %q, want ubuntu-latest and windows-latest", runners)
	}
	golden.Assert(t, "browser-lane", list.String())
}
