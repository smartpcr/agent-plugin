//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/policy"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

func TestStorage3BudgetIsThePolicyDefault(t *testing.T) {
	if want := policy.DefaultMaxInlineTokens * meter.CharsPerToken; Storage3Budget != want {
		t.Fatalf("Storage3Budget = %d, the policy's default budget is %d bytes", Storage3Budget, want)
	}
}

func TestStorage3OutputHasTheMarkerOnlyOnItsLine(t *testing.T) {
	out := Storage3Output()
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(out) < 5<<20 || len(lines) < Storage3MarkerLine || strings.Count(string(out), Storage3Marker) != 1 ||
		!strings.Contains(lines[Storage3MarkerLine-1], Storage3Marker) {
		t.Fatalf("%d bytes, %d lines; the marker must be on line %d only", len(out), len(lines), Storage3MarkerLine)
	}
}

// storage3Ask posts one request whose last message is content and returns the
// streamed body.
func storage3Ask(t *testing.T, m storage3Model, content any) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"messages": []any{map[string]any{"role": "user", "content": content}}})
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body)))
	return rec.Body.String()
}

// storage3Input decodes the tool input the reply streams; nil when none.
func storage3Input(t *testing.T, reply string) map[string]string {
	t.Helper()
	for _, l := range strings.Split(reply, "\n") {
		var ev struct {
			Delta struct {
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		if d, ok := strings.CutPrefix(l, "data: "); ok && json.Unmarshal([]byte(d), &ev) == nil && ev.Delta.PartialJSON != "" {
			in := map[string]string{}
			if err := json.Unmarshal([]byte(ev.Delta.PartialJSON), &in); err != nil {
				t.Fatalf("tool input %q: %v", ev.Delta.PartialJSON, err)
			}
			return in
		}
	}
	return nil
}

func storage3Result(id, text string) []any {
	return []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": []any{map[string]any{"type": "text", "text": text}}}}
}

func TestStorage3ModelAsksTheShellFirst(t *testing.T) {
	if got := storage3Ask(t, storage3Model{}, "Run it."); !strings.Contains(got, `"id":"`+storage3Shell+`"`) {
		t.Fatalf("the first reply is not the shell call:\n%s", got)
	}
}

func TestStorage3ModelGrepsTheFileTheNoticeCites(t *testing.T) {
	saved := filepath.Join("spill", "ses", "out.txt")
	got := storage3Ask(t, storage3Model{}, storage3Result(storage3Shell, "tail\n(Omitted 1 of 2 bytes. Full result saved to "+saved+", kept until never. Use read.)"))
	if in := storage3Input(t, got); !strings.Contains(got, `"id":"`+storage3Grep+`"`) || in["pattern"] != Storage3Marker || in["path"] != saved {
		t.Fatalf("the reply to a cited file is not grep over it:\n%s", got)
	}
}

func TestStorage3ModelGrepsAShellStreamSpill(t *testing.T) {
	got := storage3Ask(t, storage3Model{spill: "S"}, storage3Result(storage3Shell, `{"stdout":{"tail":"x","spill":{"id":"ses/a.txt","bytes":9}}}`))
	if in := storage3Input(t, got); in["path"] != filepath.Join("S", "ses", "a.txt") {
		t.Fatalf("the reply to a stream spill does not grep its host path:\n%s", got)
	}
}

func TestStorage3ModelSaysNotSavedWhenNothingIsCited(t *testing.T) {
	got := storage3Ask(t, storage3Model{}, storage3Result(storage3Shell, `{"output":"tail","truncated":true}`))
	if strings.Contains(got, "tool_use") || !strings.Contains(got, "not saved") {
		t.Fatalf("an uncited result must end the turn saying the output was not saved:\n%s", got)
	}
}

func TestStorage3ModelReportsTheMarkerLineGrepFound(t *testing.T) {
	got := storage3Ask(t, storage3Model{}, storage3Result(storage3Grep, "out.txt:40000:line 00040000 "+Storage3Marker+"xx"))
	if !strings.Contains(got, "The marker line is: out.txt:40000:line 00040000 "+Storage3Marker) {
		t.Fatalf("the answer does not report the marker line:\n%s", got)
	}
}

func TestPtc2AnswererRejectsOnlyTheWriteTool(t *testing.T) {
	for tool, want := range map[string]string{"write": "rejected", "workflow": "allowed-once", "read": "allowed-once"} {
		if got := ptc2Answerer(context.Background(), protocol.ApprovalRequest{ToolName: tool}).Outcome; got != want {
			t.Errorf("%s answered %q, want %q", tool, got, want)
		}
	}
}

func TestPtc2NarrowScriptWaitsForTheMembersBeforeTheExclusiveWrite(t *testing.T) {
	for _, narrow := range []bool{false, true} {
		text := ptc2ScriptText(narrow)
		gate, write := strings.Index(text, ptc2GoName), strings.Index(text, "tool call write")
		if write < 0 || (gate >= 0) != narrow || (narrow && gate > write) {
			t.Errorf("narrow=%v: %s at %d, the nested write at %d", narrow, ptc2GoName, gate, write)
		}
	}
}
