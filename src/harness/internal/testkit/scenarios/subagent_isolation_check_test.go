//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

	// Only the kind of call that was asked for on the system counts.
	shellCall := call("bash", touch, shell(1, "Permission denied"), false)
	toolCall := call("apply_patch", `{"input":"*** Add File: /repo/outside-7.txt"}`, "fs/sandbox-denied: outside the write roots", true)
	// A file of the same name in the checkout is another file, and write is no apply_patch.
	inside := call("apply_patch", `{"input":"*** Add File: /repo/.agents/worktrees/x/outside-7.txt"}`, "fs/sandbox-denied", true)
	written := call("write", write, "fs/sandbox-denied", true)
	for goos, want := range map[string]*toolOutcome{"windows": toolCall, "linux": shellCall} {
		for _, o := range []*toolOutcome{shellCall, toolCall, inside, written} {
			if tried, denied := isoRefused(goos, []*toolOutcome{o}, "/repo/outside-7.txt"); tried != (o == want) || denied != (o == want) {
				t.Errorf("%s: a refused %s counts as tried %v, denied %v; want %v", goos, o.Name, tried, denied, o == want)
			}
		}
	}
}

// TestCheckoutIsRegisteredByItsWholePath keeps DH-E-XFORGE-4, which deletes the
// checkout the page names, from deleting a directory that only has a registered
// checkout's name.
func TestCheckoutIsRegisteredByItsWholePath(t *testing.T) {
	repo, other := t.TempDir(), t.TempDir()
	tree := func(root, name string) string { return filepath.Join(root, ".agents", "worktrees", name) }
	for _, d := range []string{tree(repo, "x"), tree(repo, "y"), tree(other, "x"), filepath.Join(repo, "x")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list := "worktree " + filepath.ToSlash(repo) + "\nbranch refs/heads/main\n\nworktree " + filepath.ToSlash(tree(repo, "x")) + "\nbranch refs/heads/dsh-x\n\nworktree " + filepath.ToSlash(filepath.Join(repo, "x")) + "\n"
	for path, want := range map[string]bool{
		tree(repo, "x"):               true,
		tree(repo, "y"):               false, // not registered
		tree(other, "x"):              false, // another repository's, of the same name
		filepath.Join(repo, "x"):      false, // registered, elsewhere
		filepath.Dir(tree(repo, "x")): false,
		repo:                          false,
		filepath.Join(".agents", "worktrees", "x"): false,
		"x": false,
		"":  false,
	} {
		if got := isoRegistered(list, repo, path); got != want {
			t.Errorf("%q is registered in %s: %v, want %v", path, repo, got, want)
		}
	}
}
