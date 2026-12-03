package builtin

import (
	"encoding/json"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
)

// resolveConfig is the config c would receive for raw (nil: omitted), as a
// load resolves it, without loading c: the fiber waits on a service no tree
// provides.
func resolveConfig(t *testing.T, c *cordis.Component, raw string) (any, error) {
	t.Helper()
	root := cordis.New(cordis.WithExporters(), cordis.WithStrictConfig())
	t.Cleanup(root.Dispose)
	f, err := root.Use(c, nil, "builtin.test-hold")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Dispose()
	var candidate any
	if raw != "" {
		candidate = json.RawMessage(raw)
	}
	return f.ResolveConfig(candidate)
}

// 25.3/25.1: a field a layer omits keeps its default and a field it writes is
// kept, zero included: "auto": false turns pressure compaction off and
// "pruneChars": 0 turns pruning off, the rest staying compact.Default.
func TestContextConfigsKeepExplicitZeros(t *testing.T) {
	compactWant := func(edit func(*compact.Config)) CompactConfig {
		c := compact.Default()
		edit(&c)
		return CompactConfig{c}
	}
	for raw, want := range map[string]CompactConfig{
		"":                        compactWant(func(*compact.Config) {}),
		`{}`:                      compactWant(func(*compact.Config) {}),
		`{"auto": false}`:         compactWant(func(c *compact.Config) { c.Auto = false }),
		`{"pruneChars": 0}`:       compactWant(func(c *compact.Config) { c.PruneChars = 0 }),
		`{"thresholdRatio": 0.5}`: compactWant(func(c *compact.Config) { c.ThresholdRatio = 0.5 }),
	} {
		got, err := resolveConfig(t, compactBasic, raw)
		if err != nil || got != any(want) {
			t.Errorf("compact.basic %q = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	if _, err := resolveConfig(t, compactBasic, `{"thresholdRatio": 0}`); err == nil {
		t.Error("compact.basic accepted thresholdRatio 0")
	}
	zone := clock.Default()
	zone.TimeZone = "UTC"
	for raw, want := range map[string]ClockConfig{
		`{}`:                  {clock.Default()},
		`{"timeZone": "UTC"}`: {zone},
	} {
		got, err := resolveConfig(t, contextClock, raw)
		if err != nil || got != any(want) {
			t.Errorf("context.clock %q = %+v, %v; want %+v", raw, got, err, want)
		}
	}
}
