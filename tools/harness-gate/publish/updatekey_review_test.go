package publish

// The P-16 review tests (harness:DSH-M5 Stage 3.20, P-131 (2)): items (3) and (4) of the
// update-signing security review, read from the repository two directories above this
// module (../../..). Neither test skips: a missing file or tool fails it.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// reviewRoot is the repository root, found from this package's directory.
func reviewRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".github", "workflows", "release.yml")); err != nil {
		t.Fatalf("%s is not the repository root: %v", root, err)
	}
	return root
}

// workflowLine is one line of a workflow file with its indentation.
type workflowLine struct {
	n       int // 1-based
	indent  int
	text    string // trimmed of surrounding blanks
	script  bool   // part of a run: script
	comment bool
}

func readWorkflow(t *testing.T, path string) []workflowLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []workflowLine
	runIndent := -1 // the run: key's indentation while its block script lasts
	for i, raw := range strings.Split(string(data), "\n") {
		raw = strings.TrimRight(raw, "\r")
		text := strings.TrimSpace(raw)
		l := workflowLine{n: i + 1, indent: len(raw) - len(strings.TrimLeft(raw, " ")), text: text}
		if runIndent >= 0 {
			if text == "" || l.indent > runIndent {
				l.script = true
			} else {
				runIndent = -1
			}
		}
		l.comment = strings.HasPrefix(text, "#")
		if !l.script {
			key, keyIndent := text, l.indent
			if rest, ok := strings.CutPrefix(key, "- "); ok {
				key, keyIndent = strings.TrimSpace(rest), keyIndent+2
			}
			if value, ok := strings.CutPrefix(key, "run:"); ok {
				l.script = true
				if v := strings.TrimSpace(value); v == "" || strings.ContainsAny(v[:1], "|>") {
					runIndent = keyIndent
				}
			}
		}
		lines = append(lines, l)
	}
	return lines
}

// parentOf is the index of the nearest line before i, comments and blanks skipped, with
// less indentation than lines[i]; -1 when there is none.
func parentOf(lines []workflowLine, i int) int {
	for j := i - 1; j >= 0; j-- {
		if lines[j].text != "" && !lines[j].comment && lines[j].indent < lines[i].indent {
			return j
		}
	}
	return -1
}

// stepName is the name: value of the step whose "- " item starts at lines[s].
func stepName(lines []workflowLine, s int) string {
	keyIndent := lines[s].indent + 2
	for j := s; j < len(lines); j++ {
		l := lines[j]
		if j > s && l.text != "" && !l.comment && l.indent <= lines[s].indent {
			break
		}
		text := l.text
		if j == s {
			text = strings.TrimSpace(strings.TrimPrefix(text, "-"))
		} else if l.indent != keyIndent {
			continue
		}
		if v, ok := strings.CutPrefix(text, "name:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// TestReleaseWorkflowScopesUpdateKey is P-16 item (3): in release.yml DSH_UPDATE_KEY is
// set only in the env of the "Publish dsh" step, only when update_metadata is "true",
// apart from DSH_SIGN_PFX, and no script echoes it or writes it to a step output or env.
func TestReleaseWorkflowScopesUpdateKey(t *testing.T) {
	lines := readWorkflow(t, filepath.Join(reviewRoot(t), ".github", "workflows", "release.yml"))
	var named []int
	for i, l := range lines {
		if l.comment || !strings.Contains(l.text, UpdateKeyEnv) {
			continue
		}
		named = append(named, i)
		if l.script {
			t.Errorf("release.yml:%d: a run: script line names %s: %s", l.n, UpdateKeyEnv, l.text)
		}
		for _, leak := range []string{"echo", "GITHUB_OUTPUT", "GITHUB_ENV"} {
			if strings.Contains(l.text, leak) {
				t.Errorf("release.yml:%d: a line naming %s holds %s: %s", l.n, UpdateKeyEnv, leak, l.text)
			}
		}
	}
	if len(named) != 1 {
		var at []int
		for _, i := range named {
			at = append(at, lines[i].n)
		}
		t.Fatalf("release.yml names %s outside comments on lines %v, want exactly one (the Publish dsh step's env entry)", UpdateKeyEnv, at)
	}
	i := named[0]
	l := lines[i]
	value, ok := strings.CutPrefix(l.text, UpdateKeyEnv+":")
	if !ok {
		t.Fatalf("release.yml:%d: %q is not an %s: entry", l.n, l.text, UpdateKeyEnv)
	}
	if !strings.Contains(value, "env.update_metadata == 'true'") {
		t.Errorf("release.yml:%d: the %s value %q is not conditional on env.update_metadata == 'true'", l.n, UpdateKeyEnv, strings.TrimSpace(value))
	}
	if strings.Contains(l.text, "DSH_SIGN_PFX") {
		t.Errorf("release.yml:%d: the %s entry names DSH_SIGN_PFX: %s", l.n, UpdateKeyEnv, l.text)
	}
	env := parentOf(lines, i)
	if env < 0 || lines[env].text != "env:" {
		t.Fatalf("release.yml:%d: the %s entry is not in an env: mapping", l.n, UpdateKeyEnv)
	}
	step := parentOf(lines, env)
	if step < 0 || !strings.HasPrefix(lines[step].text, "- ") || lines[step].indent+2 != lines[env].indent {
		t.Fatalf("release.yml:%d: the env: holding %s is not a step's env (a job or workflow env reaches every step)", lines[env].n, UpdateKeyEnv)
	}
	if steps := parentOf(lines, step); steps < 0 || lines[steps].text != "steps:" {
		t.Fatalf("release.yml:%d: the item holding %s's env: is not under steps:", lines[step].n, UpdateKeyEnv)
	}
	if name := stepName(lines, step); name != "Publish dsh" {
		t.Errorf("release.yml:%d: %s is set in the env of step %q, want \"Publish dsh\"", lines[step].n, UpdateKeyEnv, name)
	}
}

// keyNamedInJoin is filepath.Join's spelling of updatekey/test.key.
var keyNamedInJoin = regexp.MustCompile(`"updatekey"\s*,\s*"test\.key"`)

// TestCommittedUpdateKeyIsTestOnly is P-16 item (4): the committed private test key is
// the key IsTestUpdateKey recognises, its bytes appear only under the key directory and
// P-14's updatefeed testdata, and no non-test Go file names it.
func TestCommittedUpdateKeyIsTestOnly(t *testing.T) {
	root := reviewRoot(t)
	const keyPath = "tools/harness-gate/publish/testdata/updatekey/test.key"
	allowed := []string{"tools/harness-gate/publish/testdata/updatekey/", "src/harness/internal/testkit/updatefeed/testdata/"}
	key, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(keyPath)))
	if err != nil {
		t.Fatal(err)
	}
	if len(bytes.TrimSpace(key)) == 0 {
		t.Fatalf("%s is empty", keyPath)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(key)))
	if err != nil || len(seed) != ed25519.SeedSize || !IsTestUpdateKey(ed25519.NewKeyFromSeed(seed)) {
		t.Errorf("%s is not the test update key IsTestUpdateKey recognises (decode error %v)", keyPath, err)
	}

	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	seen := map[string]bool{}
	var copies []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		full := filepath.Join(root, filepath.FromSlash(p))
		info, err := os.Stat(full)
		if err != nil || !info.Mode().IsRegular() {
			continue // a deleted, unmerged or submodule entry has no bytes of its own
		}
		goSource := strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go")
		if info.Size() != int64(len(key)) && !goSource {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(data, key) {
			copies = append(copies, p)
			if !hasAnyPrefix(p, allowed) {
				t.Errorf("%s holds the committed test update key's bytes outside %v", p, allowed)
			}
		}
		if goSource && (bytes.Contains(data, []byte("updatekey/test.key")) || keyNamedInJoin.Match(data)) {
			t.Errorf("%s is not a test file but names updatekey/test.key", p)
		}
	}
	if !strings.Contains(strings.Join(copies, "\n"), keyPath) {
		t.Errorf("the scan found the key's bytes in %v, not in %s itself", copies, keyPath)
	}
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
