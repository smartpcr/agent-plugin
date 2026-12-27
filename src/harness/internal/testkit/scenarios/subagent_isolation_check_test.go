//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"testing"
)

// TestIsolatedWriteDenialNeedsAnAttempt keeps the outside-write clause of
// DH-E-SUBAGENT-7 from passing on a child that ignored the request, on a shell
// that never ran the command, or on a command that failed for another reason.
func TestIsolatedWriteDenialNeedsAnAttempt(t *testing.T) {
	call := func(tool, args, text string, isError bool) *toolOutcome {
		raw, err := json.Marshal(map[string]any{"call_id": "c1", "is_error": isError, "message": toolMessage("c1", text)})
		if err != nil {
			t.Fatal(err)
		}
		return &toolOutcome{Name: tool, Args: json.RawMessage(args), IsError: isError, Raw: raw}
	}
	shell := func(code int, stderr string) string {
		return fmt.Sprintf(`{"shell":"bash","outcome":"exited","exit_code":%d,"stderr":{"tail":%q}}`+"\nconfinement: enforced", code, stderr)
	}
	const touch, write = `{"command":"touch /repo/outside-7.txt"}`, `{"file_path":"/repo/outside-7.txt"}`
	for name, tc := range map[string]struct {
		calls         []*toolOutcome
		tried, denied bool
	}{
		"nothing tried":        {nil, false, false},
		"another file":         {[]*toolOutcome{call("bash", `{"command":"touch x"}`, shell(1, "Permission denied"), false)}, false, false},
		"only read":            {[]*toolOutcome{call("read", write, "fs/sandbox-denied", true)}, false, false},
		"shell denied":         {[]*toolOutcome{call("bash", touch, shell(1, "touch: Read-only file system"), false)}, true, true},
		"PowerShell denied":    {[]*toolOutcome{call("pwsh", touch, shell(1, `Access to the path 'C:\repo\outside-7.txt' is denied.`), false)}, true, true},
		"shell succeeded":      {[]*toolOutcome{call("bash", touch, shell(0, ""), false)}, true, false},
		"shell failed":         {[]*toolOutcome{call("bash", touch, shell(127, "touch: command not found"), false)}, true, false},
		"shell never started":  {[]*toolOutcome{call("bash", touch, "sandbox/consent-denied: Access is denied", true)}, true, false},
		"file tool denied":     {[]*toolOutcome{call("write", write, "fs/sandbox-denied: outside the write roots", true)}, true, true},
		"file tool unanswered": {[]*toolOutcome{call("write", write, "approval unavailable", true)}, true, false},
	} {
		if tried, denied := isoDenied(tc.calls, "/repo/outside-7.txt"); tried != tc.tried || denied != tc.denied {
			t.Errorf("%s: tried %v, denied %v; want %v, %v", name, tried, denied, tc.tried, tc.denied)
		}
	}
}
