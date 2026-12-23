package publish

// The P-16 review tests (harness:DSH-M5 Stage 3.20, P-131 (2)): items (3) and (4) of the
// update-signing security review, read from the repository two directories above this
// module (../../..). Neither test skips: a missing file or tool fails it.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

// gatedUpdateKey is the one DSH_UPDATE_KEY value item (3) accepts: the secret only when
// update_metadata is 'true', and empty otherwise (P-131 (2a)).
const gatedUpdateKey = "${{ env.update_metadata == 'true' && secrets.DSH_UPDATE_KEY || '' }}"

// conditionalUpdateKey judges a DSH_UPDATE_KEY value: nil only when, with surrounding
// blanks trimmed and each inner run of blanks made one space, it is gatedUpdateKey.
func conditionalUpdateKey(value string) error {
	if strings.Join(strings.Fields(value), " ") != gatedUpdateKey {
		return fmt.Errorf("the %s value %q is not conditional on env.update_metadata == 'true': want exactly %s", UpdateKeyEnv, value, gatedUpdateKey)
	}
	return nil
}

// bulkSecrets matches the forms that hand a step or job every secret, DSH_UPDATE_KEY
// included, without naming it: toJSON(secrets), secrets: inherit on a reusable-workflow
// job, and a dynamic secrets[...] lookup. Expressions are case-insensitive in Actions.
var bulkSecrets = regexp.MustCompile(`(?i)\btojson\s*\(\s*secrets\s*\)|\bsecrets\s*:\s*inherit\b|\bsecrets\s*\[`)

// bulkSecretsAccess is the bulk-secrets form a workflow line holds, or "" when none.
func bulkSecretsAccess(text string) string {
	return bulkSecrets.FindString(text)
}

// TestReleaseWorkflowScopesUpdateKey is P-16 item (3): in release.yml DSH_UPDATE_KEY is
// set only in the env of the "Publish dsh" step, only when update_metadata is "true",
// apart from DSH_SIGN_PFX, and no script echoes it or writes it to a step output or env;
// no line reaches it unnamed through toJSON(secrets), secrets: inherit or secrets[...].
func TestReleaseWorkflowScopesUpdateKey(t *testing.T) {
	for _, c := range []struct {
		name, value string
		ok          bool
	}{
		{"accepted", "${{  env.update_metadata   ==  'true'  &&  secrets.DSH_UPDATE_KEY ||  ''  }}", true},
		{"unconditional", "${{ secrets.DSH_UPDATE_KEY }}", false},
		{"condition-in-comment", "${{ secrets.DSH_UPDATE_KEY }} # env.update_metadata == 'true'", false},
		{"condition-after-or", "${{ secrets.DSH_UPDATE_KEY || env.update_metadata == 'true' }}", false},
		{"negated-condition", "${{ env.update_metadata != 'true' && secrets.DSH_UPDATE_KEY || '' }}", false},
		{"key-as-fallback", "${{ env.update_metadata == 'true' && '' || secrets.DSH_UPDATE_KEY }}", false},
	} {
		t.Run("value/"+c.name, func(t *testing.T) {
			err := conditionalUpdateKey(c.value)
			switch {
			case c.ok && err != nil:
				t.Errorf("conditionalUpdateKey(%q) = %v, want nil", c.value, err)
			case !c.ok && err == nil:
				t.Errorf("conditionalUpdateKey(%q) = nil, want an error", c.value)
			case !c.ok && !strings.Contains(err.Error(), c.value):
				t.Errorf("conditionalUpdateKey(%q) = %v, want an error naming the value", c.value, err)
			}
		})
	}
	for _, c := range []struct {
		name, text string
		bulk       bool
	}{
		{"tojson-secrets-env", "ALL: ${{ toJSON(secrets) }}", true},
		{"tojson-secrets-script", `echo '${{ tojson( secrets ) }}' > all.json`, true},
		{"secrets-inherit", "secrets: inherit", true},
		{"secrets-inherit-spaced", "secrets :  INHERIT", true},
		{"dynamic-lookup", "KEY: ${{ secrets[format('DSH_{0}_KEY', 'UPDATE')] }}", true},
		{"dynamic-lookup-spaced", "KEY: ${{ secrets ['DSH_UPDATE_KEY'] }}", true},
		{"named-secret", "DSH_SIGN_PFX: ${{ secrets.DSH_SIGN_PFX }}", false},
		{"explicit-secrets-map", "secrets:", false},
	} {
		t.Run("value/"+c.name, func(t *testing.T) {
			if got := bulkSecretsAccess(c.text) != ""; got != c.bulk {
				t.Errorf("bulkSecretsAccess(%q) = %q, want bulk access %t", c.text, bulkSecretsAccess(c.text), c.bulk)
			}
		})
	}

	lines := readWorkflow(t, filepath.Join(reviewRoot(t), ".github", "workflows", "release.yml"))
	var named []int
	for i, l := range lines {
		if l.comment {
			continue
		}
		if bulk := bulkSecretsAccess(l.text); bulk != "" {
			t.Errorf("release.yml:%d: %q exposes every secret, %s included, without naming it: %s", l.n, bulk, UpdateKeyEnv, l.text)
		}
		if !strings.Contains(l.text, UpdateKeyEnv) {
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
	if err := conditionalUpdateKey(value); err != nil {
		t.Errorf("release.yml:%d: %v", l.n, err)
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

// keyFileName matches the key's file name as a whole word, however the path around it is
// spelled: "updatekey/test.key", filepath.Join("updatekey", "test.key") or
// filepath.Join(keyDir, "test.key").
var keyFileName = regexp.MustCompile(`\btest\.key\b`)

// goSourceKeyLeaks lists how a non-test Go file's source reaches the key without an
// embed: it holds the key's base64 text (keyText) or names test.key.
func goSourceKeyLeaks(data, keyText []byte) []string {
	var leaks []string
	if bytes.Contains(data, keyText) {
		leaks = append(leaks, "holds the committed test update key's base64 text")
	}
	if keyFileName.Match(data) {
		leaks = append(leaks, "names test.key")
	}
	return leaks
}

// goEmbedPatterns returns the patterns of every //go:embed directive in a Go file, with
// quoted patterns unquoted as the go command does.
func goEmbedPatterns(data []byte) ([]string, error) {
	var patterns []string
	for i, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "//go:embed")
		if !ok || (rest != "" && !strings.ContainsAny(rest[:1], " \t")) {
			continue
		}
		for rest = strings.TrimSpace(rest); rest != ""; rest = strings.TrimSpace(rest) {
			var pattern string
			switch rest[0] {
			case '`':
				end := strings.IndexByte(rest[1:], '`')
				if end < 0 {
					return nil, fmt.Errorf("line %d: unterminated `-quoted //go:embed pattern", i+1)
				}
				pattern, rest = rest[1:end+1], rest[end+2:]
			case '"':
				end := 1
				for end < len(rest) && rest[end] != '"' {
					if rest[end] == '\\' {
						end++
					}
					end++
				}
				if end >= len(rest) {
					return nil, fmt.Errorf("line %d: unterminated \"-quoted //go:embed pattern", i+1)
				}
				p, err := strconv.Unquote(rest[:end+1])
				if err != nil {
					return nil, fmt.Errorf("line %d: //go:embed pattern %s: %w", i+1, rest[:end+1], err)
				}
				pattern, rest = p, rest[end+1:]
			default:
				end := strings.IndexAny(rest, " \t")
				if end < 0 {
					end = len(rest)
				}
				pattern, rest = rest[:end], rest[end:]
			}
			patterns = append(patterns, pattern)
		}
	}
	return patterns, nil
}

// embedReach resolves an embed pattern against goFile's directory (slash-separated and
// relative to the repository root) and returns the first of targets that the pattern
// embeds: a pattern matching a target file or any directory above it embeds the file.
func embedReach(goFile, pattern string, targets []string) (string, bool, error) {
	resolved := path.Join(path.Dir(goFile), strings.TrimPrefix(pattern, "all:"))
	for _, target := range targets {
		for at := target; at != "." && at != "/"; at = path.Dir(at) {
			matched, err := path.Match(resolved, at)
			if err != nil {
				return "", false, fmt.Errorf("//go:embed pattern %q: %w", pattern, err)
			}
			if matched {
				return target, true, nil
			}
		}
	}
	return "", false, nil
}

// goEmbedKeyLeaks lists the //go:embed patterns of the non-test Go file goFile that embed
// one of targets, the files holding the key.
func goEmbedKeyLeaks(goFile string, data []byte, targets []string) ([]string, error) {
	patterns, err := goEmbedPatterns(data)
	if err != nil {
		return nil, err
	}
	var leaks []string
	for _, pattern := range patterns {
		target, ok, err := embedReach(goFile, pattern, targets)
		if err != nil {
			return nil, err
		}
		if ok {
			leaks = append(leaks, fmt.Sprintf("//go:embed %s embeds %s", pattern, target))
		}
	}
	return leaks, nil
}

// statListed stats a path git ls-files listed. It skips only a path that does not exist
// (one --cached lists but the worktree deleted) or is not a regular file (a submodule's
// directory); every other error is returned, so no listed file goes unscanned.
func statListed(stat func(string) (fs.FileInfo, error), path string) (info fs.FileInfo, skip bool, err error) {
	info, err = stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("listed path %s cannot be stat'ed: %w", path, err)
	}
	return info, !info.Mode().IsRegular(), nil
}

// stubInfo is a FileInfo of a given mode, for statListed's subtests.
type stubInfo fs.FileMode

func (m stubInfo) Name() string       { return "stub" }
func (m stubInfo) Size() int64        { return 0 }
func (m stubInfo) Mode() fs.FileMode  { return fs.FileMode(m) }
func (m stubInfo) ModTime() time.Time { return time.Time{} }
func (m stubInfo) IsDir() bool        { return fs.FileMode(m).IsDir() }
func (m stubInfo) Sys() any           { return nil }

// TestCommittedUpdateKeyIsTestOnly is P-16 item (4): the committed private test key is
// the key IsTestUpdateKey recognises; its base64 text appears, alone or inside other
// content, only under the key directory and P-14's updatefeed testdata; and no non-test
// Go file holds that text, names test.key or has a //go:embed pattern that embeds a file
// holding the key.
func TestCommittedUpdateKeyIsTestOnly(t *testing.T) {
	failing := func(err error) func(string) (fs.FileInfo, error) {
		return func(p string) (fs.FileInfo, error) { return nil, &fs.PathError{Op: "stat", Path: p, Err: err} }
	}
	const stubPath = "some/listed/file"
	t.Run("stat/not-exist-skipped", func(t *testing.T) {
		if _, skip, err := statListed(failing(fs.ErrNotExist), stubPath); !skip || err != nil {
			t.Errorf("statListed on a missing path: skip %t, err %v; want skip and no error", skip, err)
		}
	})
	t.Run("stat/permission-fails", func(t *testing.T) {
		_, skip, err := statListed(failing(fs.ErrPermission), stubPath)
		if skip || err == nil || !strings.Contains(err.Error(), stubPath) {
			t.Errorf("statListed on an unreadable path: skip %t, err %v; want no skip and an error naming %s", skip, err, stubPath)
		}
	})
	t.Run("stat/directory-skipped", func(t *testing.T) {
		dir := func(string) (fs.FileInfo, error) { return stubInfo(fs.ModeDir | 0o755), nil }
		if _, skip, err := statListed(dir, stubPath); !skip || err != nil {
			t.Errorf("statListed on a directory: skip %t, err %v; want skip and no error", skip, err)
		}
	})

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
	keyText := bytes.TrimSpace(key)
	seed, err := base64.StdEncoding.DecodeString(string(keyText))
	if err != nil || len(seed) != ed25519.SeedSize || !IsTestUpdateKey(ed25519.NewKeyFromSeed(seed)) {
		t.Errorf("%s is not the test update key IsTestUpdateKey recognises (decode error %v)", keyPath, err)
	}

	const goFile = "tools/harness-gate/publish/leak.go"
	for _, c := range []struct {
		name, src string
		leaks     bool
	}{
		{"source/seed-constant", "package publish\nconst seed = \"" + string(keyText) + "\"\n", true},
		{"source/seed-in-raw-string", "package publish\nvar seed = `x\n" + string(keyText) + "\ny`\n", true},
		{"source/joined-path", "package publish\nvar p = filepath.Join(keyDir, \"test.key\")\n", true},
		{"source/join-of-names", "package publish\nvar p = filepath.Join(\"updatekey\", \"test.key\")\n", true},
		{"source/slash-path", "package publish\nvar p = \"testdata/updatekey/test.key\"\n", true},
		{"source/other-name", "package publish\nvar id = \"test.keys\"\n", false},
		{"embed/key-dir", "package publish\n//go:embed testdata/updatekey\nvar f embed.FS\n", true},
		{"embed/parent-dir", "package publish\n//go:embed testdata\nvar f embed.FS\n", true},
		{"embed/all-prefix-quoted", "package publish\n//go:embed \"all:testdata\"\nvar f embed.FS\n", true},
		{"embed/glob-dir", "package publish\n//go:embed test*\nvar f embed.FS\n", true},
		{"embed/glob-file", "package publish\n//go:embed other.txt testdata/*/*.key\nvar f embed.FS\n", true},
		{"embed/backquoted-file", "package publish\n//go:embed `testdata/updatekey/test.key`\nvar b []byte\n", true},
		{"embed/public-half", "package publish\n//go:embed testdata/updatekey/test.pub\nvar b []byte\n", false},
		{"embed/sibling-dir", "package publish\n//go:embed testdata/other\nvar f embed.FS\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, leaks := listedKeyLeaks(goFile, []byte(c.src), keyText, allowed)
			embeds, err := goEmbedKeyLeaks(goFile, []byte(c.src), []string{keyPath})
			if err != nil {
				t.Fatal(err)
			}
			leaks = append(leaks, embeds...)
			if got := len(leaks) > 0; got != c.leaks {
				t.Errorf("a non-test Go file %s with source %q: leaks %v, want leaking %t", goFile, c.src, leaks, c.leaks)
			}
		})
	}
	t.Run("embed/other-package", func(t *testing.T) {
		src := []byte("package other\n//go:embed testdata\nvar f embed.FS\n")
		if leaks, err := goEmbedKeyLeaks("tools/harness-gate/other/x.go", src, []string{keyPath}); err != nil || len(leaks) > 0 {
			t.Errorf("another package's testdata embed: leaks %v, err %v; want none", leaks, err)
		}
	})
	t.Run("embed/copy-elsewhere", func(t *testing.T) {
		const copyPath = "src/harness/internal/testkit/updatefeed/testdata/feed.json"
		src := []byte("package updatefeed\n//go:embed testdata/*.json\nvar f embed.FS\n")
		leaks, err := goEmbedKeyLeaks("src/harness/internal/testkit/updatefeed/feed.go", src, []string{keyPath, copyPath})
		if err != nil || len(leaks) != 1 || !strings.Contains(leaks[0], copyPath) {
			t.Errorf("an embed of a fixture holding the key: leaks %v, err %v; want one naming %s", leaks, err, copyPath)
		}
	})
	t.Run("copy/inside-fixture", func(t *testing.T) {
		fixture := []byte("{\"key\": \"" + string(keyText) + "\"}\n")
		if holds, leaks := listedKeyLeaks("docs/fixture.json", fixture, keyText, allowed); !holds || len(leaks) != 1 {
			t.Errorf("a fixture outside %v holding the key inside other content: holds %t, leaks %v; want held with one leak", allowed, holds, leaks)
		}
		if holds, leaks := listedKeyLeaks(allowed[1]+"feed.json", fixture, keyText, allowed); !holds || len(leaks) != 0 {
			t.Errorf("a fixture under %s holding the key: holds %t, leaks %v; want held with no leak", allowed[1], holds, leaks)
		}
	})

	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	seen := map[string]bool{}
	var copies, goSources []string
	goData := map[string][]byte{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		full := filepath.Join(root, filepath.FromSlash(p))
		info, skip, err := statListed(os.Stat, full)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if skip {
			continue
		}
		goSource := isNonTestGo(p)
		if info.Size() < int64(len(keyText)) && !goSource {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		holds, leaks := listedKeyLeaks(p, data, keyText, allowed)
		if holds {
			copies = append(copies, p)
		}
		for _, leak := range leaks {
			t.Errorf("%s %s", p, leak)
		}
		if goSource {
			goSources = append(goSources, p)
			goData[p] = data
		}
	}
	if !slices.Contains(copies, keyPath) {
		t.Errorf("the scan found the key's text in %v, not in %s itself", copies, keyPath)
	}
	targets := append([]string{keyPath}, copies...)
	for _, p := range goSources {
		leaks, err := goEmbedKeyLeaks(p, goData[p], targets)
		if err != nil {
			t.Errorf("%s: %v", p, err)
		}
		for _, leak := range leaks {
			t.Errorf("%s is not a test file but its %s", p, leak)
		}
	}
}

func isNonTestGo(p string) bool {
	return strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go")
}

// listedKeyLeaks judges one listed file: holds reports whether it contains the key's
// base64 text, and leaks says what is wrong with it, a copy outside allowed or a non-test
// Go source that holds the text or names test.key.
func listedKeyLeaks(p string, data, keyText []byte, allowed []string) (holds bool, leaks []string) {
	holds = bytes.Contains(data, keyText)
	if holds && !hasAnyPrefix(p, allowed) {
		leaks = append(leaks, fmt.Sprintf("holds the committed test update key's base64 text outside %v", allowed))
	}
	if isNonTestGo(p) {
		for _, leak := range goSourceKeyLeaks(data, keyText) {
			leaks = append(leaks, "is not a test file but "+leak)
		}
	}
	return holds, leaks
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
