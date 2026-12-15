//go:build scenario

package scenarios

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestMedia5ShotOf: the caption and image parts are read from the tool result
// blocks only, whatever other strings the event holds and in whatever order.
func TestMedia5ShotOf(t *testing.T) {
	// The call id, the role and a text block come before the tool result, and
	// the call id even reads like a caption: only the tool result's first text
	// part is.
	raw := json.RawMessage(`{"call_id":"Screenshot of window 9 of 9 (1x1)","name":"computer_screenshot","is_error":false,
		"message":{"id":"m","role":"tool","blocks":[{"kind":"text","text":{"text":"Screenshot of window 8 of 8 (2x2)"}},
		{"kind":"tool_result","tool_result":{"call_id":"c1","parts":[
			{"text":{"text":"Screenshot of window 3 of 2 (800x600); it may show secrets."}},
			{"image":{"media_type":"image/png","ref":"att-1"}}]}}]}}`)
	s, err := media5ShotOf(raw)
	if err != nil || s.Win != "3" || s.App != "2" || s.W != 800 || s.H != 600 || s.Images != 1 {
		t.Fatalf("media5ShotOf: %+v %v, want window 3 of 2, 800x600, one image", s, err)
	}
	// An image outside the parts is not counted, and a caption elsewhere is
	// no caption.
	s, err = media5ShotOf(json.RawMessage(`{"call_id":"c2","message":{"role":"tool","blocks":[{"kind":"image","image":{"media_type":"image/png","ref":"att-2"}},
		{"kind":"tool_result","tool_result":{"call_id":"c2","parts":[{"text":{"text":"done"}}]}}]},"note":"Screenshot of window 1 of 1 (5x5)"}`))
	if err != nil || s.Images != 0 || s.Win != "" || s.Caption != "done" {
		t.Fatalf("media5ShotOf without a screenshot part: %+v %v", s, err)
	}
}

// TestMedia5Results: the tool results are read from the newest request that
// offers tools, string and block content alike.
func TestMedia5Results(t *testing.T) {
	bodies := []string{
		`{"tools":[{}],"messages":[{"role":"user","content":"go"}]}`,
		`{"tools":[{}],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"1: Probe (com.x.probe)"}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":[{"type":"text","text":"w1: \"Main\""},{"type":"text","text":"w2: \"Other\""}]}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"z","content":"a title request"}]}]}`,
	}
	got := media5Results(bodies)
	if len(got) != 2 || media5ListedID(got[0], "(com.x.probe)") != "1" || media5ListedID(got[1], `"`) != "w1" || !strings.Contains(got[1], "w2") {
		t.Fatalf("media5Results: %q", got)
	}
}
