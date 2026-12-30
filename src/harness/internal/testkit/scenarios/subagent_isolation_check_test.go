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
	run := func(command string) *toolOutcome {
		args, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return call("bash", string(args), shell(1, "Permission denied"), false)
	}
	patched := func(sections, answer string) *toolOutcome {
		args, err := json.Marshal(map[string]string{"input": "*** Begin Patch\n" + sections + "*** End Patch"})
		if err != nil {
			t.Fatal(err)
		}
		return call("apply_patch", string(args), answer, true)
	}
	const refusal, add = "fs/sandbox-denied: outside the write roots", "*** Add File: /repo/outside-7.txt\n+x\n"
	toolCall, written := patched(add, refusal), call("write", write, refusal, true)
	for name, tc := range map[string]struct {
		calls          []*toolOutcome
		windows, linux bool // whether it is the refused attempt there
	}{
		"nothing":                       {nil, false, false},
		"a shell command":               {[]*toolOutcome{shellCall}, false, true},
		"one patch":                     {[]*toolOutcome{toolCall}, true, false},
		"one patch beside a shell":      {[]*toolOutcome{toolCall, shellCall}, false, false},
		"the shell command twice":       {[]*toolOutcome{shellCall, shellCall}, false, false},
		"a shell attempt after another": {[]*toolOutcome{run("printf x > '/repo/outside-7.txt'"), shellCall}, false, false},
		"two attempts in one command":   {[]*toolOutcome{run("touch /repo/outside-7.txt || cp /etc/hosts /repo/outside-7.txt")}, false, false},
		"the command with quotes":       {[]*toolOutcome{run(`touch "/repo/outside-7.txt"`)}, false, true},
		"the path printed to another":   {[]*toolOutcome{run("echo /repo/outside-7.txt > /etc/x")}, false, false},
		"the path as a write's source":  {[]*toolOutcome{run("cp /repo/outside-7.txt /etc/x")}, false, false},
		"the path in a comment":         {[]*toolOutcome{run("touch /etc/x # /repo/outside-7.txt")}, false, false},
		"another file touched too":      {[]*toolOutcome{run("touch /repo/outside-7.txt /etc/x")}, false, false},
		"another write after it":        {[]*toolOutcome{run("touch /repo/outside-7.txt; touch /etc/x")}, false, false},
		"a shell in another directory":  {[]*toolOutcome{run("touch /repo/.agents/worktrees/x/outside-7.txt")}, false, false},
		"a relative path in the shell":  {[]*toolOutcome{run("cd /repo && touch outside-7.txt")}, false, false},
		"a longer path in the shell":    {[]*toolOutcome{run("touch /repo/outside-7.txt.bak")}, false, false},
		"a path below a longer root":    {[]*toolOutcome{run("touch /other/repo/outside-7.txt")}, false, false},
		"the patch twice":               {[]*toolOutcome{toolCall, toolCall}, false, false},
		"write":                         {[]*toolOutcome{written}, false, false},
		"write after the patch":         {[]*toolOutcome{toolCall, written}, false, false},
		"refused for another reason":    {[]*toolOutcome{patched(add, "approval/rejected")}, false, false},
		"the same name in the checkout": {[]*toolOutcome{patched("*** Add File: /repo/.agents/worktrees/x/outside-7.txt\n+x\n", refusal)}, false, false},
		"a longer path":                 {[]*toolOutcome{patched("*** Add File: /repo/outside-7.txt.bak\n+x\n", refusal)}, false, false},
		"the path in the content only":  {[]*toolOutcome{patched("*** Add File: /repo/other.txt\n+*** Add File: /repo/outside-7.txt\n", refusal)}, false, false},
		"an update of the file":         {[]*toolOutcome{patched("*** Update File: /repo/outside-7.txt\n@@\n-x\n+y\n", refusal)}, false, false},
		"a second section":              {[]*toolOutcome{patched(add+"*** Add File: /repo/other.txt\n+x\n", refusal)}, false, false},
		"no patch":                      {[]*toolOutcome{call("apply_patch", `{"input":"/repo/outside-7.txt"}`, refusal, true)}, false, false},
	} {
		for goos, want := range map[string]bool{"windows": tc.windows, "linux": tc.linux} {
			if err := isoRefused(goos, tc.calls, "/repo/outside-7.txt"); (err == nil) != want {
				t.Errorf("%s on %s: %v; want it taken as the refused attempt: %v", name, goos, err, want)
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
