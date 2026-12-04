//go:build testhook && e2e

package scenariodriver

import (
	"encoding/json"
	"testing"
)

func cli3Event(t *testing.T, text string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"message": map[string]any{"blocks": []any{
		map[string]any{"tool_result": map[string]any{"parts": []any{map[string]any{"text": map[string]any{"text": text}}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCli3OutputIsTheShellOutcomesOutput(t *testing.T) {
	got, err := cli3Output(cli3Event(t, `{"outcome":"ok","exitCode":0,"output":"status=0\npicked=x"}`))
	if err != nil || got != "status=0\npicked=x" {
		t.Fatalf("cli3Output = %q, %v", got, err)
	}
}

func TestCli3OutputRefusesAResultThatIsNotAShellOutcome(t *testing.T) {
	if got, err := cli3Output(cli3Event(t, "tools/denied: no")); err == nil {
		t.Fatalf("cli3Output = %q, want a refusal", got)
	}
}

func TestCli3OutputRefusesAnOutcomeWithoutOutput(t *testing.T) {
	if got, err := cli3Output(cli3Event(t, `{"outcome":"timed-out"}`)); err == nil {
		t.Fatalf("cli3Output = %q, want a refusal", got)
	}
}

func TestCli3OutputRefusesAResultWithNoText(t *testing.T) {
	if got, err := cli3Output([]byte(`{"message":{"blocks":[]}}`)); err == nil {
		t.Fatalf("cli3Output = %q, want a refusal", got)
	}
}
