package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRunDecodesLayersAndReportsFailures(t *testing.T) {
	in := `[{"name":"ok","text":"[{insert: [{id: r, name: \"llm.x\"}]}]"},` +
		`{"name":"path","text":"tools/harness-gate/inputs/s17/sdk1-layer.yml"},` +
		`{"name":"empty","text":""}]`
	var stdout, stderr bytes.Buffer
	if code := run(strings.NewReader(in), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got []result
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Ops != 1 || got[0].Error != "" {
		t.Fatalf("a one-operation layer: %+v", got)
	}
	if got[1].Error == "" {
		t.Errorf("a path decoded as a layer: %+v", got[1])
	}
	if got[2].Ops != 0 || got[2].Error != "" {
		t.Errorf("an empty layer: %+v", got[2])
	}
	if code := run(strings.NewReader("not json"), &stdout, &stderr); code != 2 {
		t.Errorf("unreadable input exits %d, want 2", code)
	}
}
