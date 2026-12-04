//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestPtc2PolicyChangeLayerServesPermissionPresets(t *testing.T) {
	for _, narrow := range []bool{false, true} {
		path, err := writePtc2Layer(filepath.Join(t.TempDir(), "home"), "p2", narrow)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(raw), ptc2PresetsLayer); got != narrow {
			t.Errorf("narrow=%v: the layer opts wire.sdk into permission presets = %v", narrow, got)
		}
	}
}

// jobs1Result is a user message carrying one tool_result for id.
func jobs1Result(id, text string) json.RawMessage {
	raw, _ := json.Marshal([]any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": text}})
	return raw
}

func TestJobs1ModelStopsWhenTheShellStartsNoJob(t *testing.T) {
	m := &jobs1Model{command: "fixture"}
	prompt, _ := json.Marshal(Jobs1PromptKill)
	if id, name, in, _ := m.next(prompt); id != jobs1ShellKill || name != Tools3Shell() || in["background"] != true {
		t.Fatalf("first reply %q %q %v, want the background shell call", id, name, in)
	}
	if id, _, _, text := m.next(jobs1Result(jobs1ShellKill, `{"outcome":"timed-out"}`)); id != "" || !strings.Contains(text, "no background job") {
		t.Fatalf("after a result naming no job: tool %q, text %q; want text saying no job was started", id, text)
	}
}

func TestJobs1ModelReadsThenKillsTheJobTheResultNames(t *testing.T) {
	m := &jobs1Model{command: "fixture"}
	_, name, in, _ := m.next(jobs1Result(jobs1ShellKill, `{"job_id":"shell-0a1b"}`))
	if name != "job_output" || in["job_id"] != "shell-0a1b" {
		t.Fatalf("after the job's result: %q %v, want job_output of shell-0a1b", name, in)
	}
	if _, name, in, _ = m.next(jobs1Result(jobs1Output, "out")); name != "job_kill" || in["job_id"] != "shell-0a1b" {
		t.Fatalf("after job_output: %q %v, want job_kill of shell-0a1b", name, in)
	}
}

func TestJobs1ModelAnswersTheResumeAndHostKillPrompts(t *testing.T) {
	m := &jobs1Model{command: "fixture"}
	resume, _ := json.Marshal([]any{map[string]any{"type": "text", "text": Jobs1PromptResume}})
	if id, _, _, text := m.next(resume); id != "" || text == "" {
		t.Fatalf("resume: tool %q, text %q; want text only", id, text)
	}
	hostKill, _ := json.Marshal(Jobs1PromptHostKill)
	if id, _, _, _ := m.next(hostKill); id != jobs1ShellHostKill {
		t.Fatalf("host-kill prompt: tool %q, want %s", id, jobs1ShellHostKill)
	}
}
