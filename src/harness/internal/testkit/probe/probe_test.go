package probe_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
)

// Each start of the probe component is counted per id and keeps its latest
// config, and the report prints one line per started probe in id order; a probe
// without an id fails to start and is not reported.
func TestComponentRecordsEachStartInTheReport(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	start := func(cfg probe.Config) error {
		t.Helper()
		f, err := root.Use(probe.Component, cfg)
		if err != nil {
			return err
		}
		return f.Wait()
	}
	for _, cfg := range []probe.Config{{ID: "unit-b", Value: "1"}, {ID: "unit-a", Left: "l"}, {ID: "unit-b", Value: "2", Right: "r"}} {
		if err := start(cfg); err != nil {
			t.Fatalf("start %+v: %v", cfg, err)
		}
	}
	if err := start(probe.Config{Value: "no id"}); err == nil || !strings.Contains(err.Error(), "config.id is empty") {
		t.Errorf("a probe without an id started: %v", err)
	}

	pid := os.Getpid()
	var ours []string
	for _, line := range strings.Split(probe.Report(), "\n") {
		if strings.HasPrefix(line, "unit-") {
			ours = append(ours, line)
		}
	}
	want := []string{
		fmt.Sprintf(`unit-a pid=%d starts=1 config={"id":"unit-a","left":"l"}`, pid),
		fmt.Sprintf(`unit-b pid=%d starts=2 config={"id":"unit-b","value":"2","right":"r"}`, pid),
	}
	if strings.Join(ours, "\n") != strings.Join(want, "\n") {
		t.Errorf("report lines\n%s\nwant\n%s", strings.Join(ours, "\n"), strings.Join(want, "\n"))
	}
}

// A hook edit "<id>.<field>=<value>" is the merge of {field: value} into entry
// id; an edit without the id, the field, the dot or the value is refused.
func TestParseEdit(t *testing.T) {
	op, err := probe.ParseEdit("probe1.value=a=b")
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != loader.OpMerge || op.ID != "probe1" || string(op.Patch) != `{"value":"a=b"}` {
		t.Errorf("ParseEdit = %+v (patch %s), want a merge of {\"value\":\"a=b\"} into probe1", op, op.Patch)
	}
	for _, edit := range []string{"probe1.value", "probe1=v", ".value=v", "probe1.=v", ""} {
		if _, err := probe.ParseEdit(edit); err == nil {
			t.Errorf("ParseEdit(%q) accepted", edit)
		}
	}
}
