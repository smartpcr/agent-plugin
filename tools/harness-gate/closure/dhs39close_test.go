package closure

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// dhs39ClosureFixture is the committed golden DH-S-39 record with every required row pass.
var dhs39ClosureFixture = filepath.Join("testdata", "dhs39_closure", "closed", "DH-S-39.md")

func parseS39(t *testing.T, path, src string) *Record {
	t.Helper()
	rec, err := ParseDocument(path, strings.NewReader(src), S39ClosureHeading)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func readS39Fixture(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile(dhs39ClosureFixture)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(src), "\r\n", "\n")
}

// stubS39ChangedSince replaces S39ChangedSince for the test with one returning
// changed, and records the commit it was asked about.
func stubS39ChangedSince(t *testing.T, changed ...string) *string {
	t.Helper()
	var asked string
	prev := S39ChangedSince
	S39ChangedSince = func(_, commit string) ([]string, error) {
		asked = commit
		return changed, nil
	}
	t.Cleanup(func() { S39ChangedSince = prev })
	return &asked
}

// s39States is ReadStageStates over a scratch repository whose DH-S-39 record is src.
func s39States(t *testing.T, src string) StageState {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(RecordPath("harness:DSH-M4", acceptance.S39Stage)))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := ReadStageStates(root, &acceptance.Index{}, []string{acceptance.S39Stage})
	if err != nil {
		t.Fatal(err)
	}
	return st[acceptance.S39Stage]
}

// Scenario: Closure needs every required row. The committed golden record with every
// non-macOS row pass is closed; a copy in t.TempDir() with one row
// fail (preflight: ssh-scratch-account) is open, naming that row.
func TestDHS39ClosureNeedsEveryRequiredRow(t *testing.T) {
	src := readS39Fixture(t)
	rec := parseS39(t, dhs39ClosureFixture, src)
	if b := S39Ready(rec); len(b) != 0 || S39State(rec) != "closed" {
		t.Fatalf("golden record: state %s, blockers %q; want closed with none", S39State(rec), b)
	}
	if table := rec.Extra[S39ClosureHeading]; len(table.Rows) != len(acceptance.S39Rows())+5 {
		t.Fatalf("golden record: %d rows, want the %d required rows and 5 macOS rows", len(table.Rows), len(acceptance.S39Rows()))
	}
	asked := stubS39ChangedSince(t)
	if st := s39States(t, src); !st.Closed || st.ClosedAt != "0123abcd" || *asked != "0123abcd" {
		t.Errorf("golden record: state %+v (changes read since %q), want closed at 0123abcd", st, *asked)
	}

	failed := s32Mutate(t, src,
		"| DH-E-EXEC-8 | 39.3 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | pass |",
		"| DH-E-EXEC-8 | 39.3 | Linux (WSL) | none | `s39-wsl-0123abcd` | 0123abcd | fail (preflight: ssh-scratch-account) |")
	mutated := filepath.Join(t.TempDir(), "DH-S-39.md")
	if err := os.WriteFile(mutated, []byte(failed), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(mutated)
	if err != nil {
		t.Fatal(err)
	}
	rec = parseS39(t, mutated, string(data))
	refusal, b := S39Close(rec)
	if S39State(rec) != "open" || refusal != ClosedButNotReady || len(b) != 1 || !containsAll(b[0], "DH-E-EXEC-8", "Linux", "ssh-scratch-account", "M4-DOD-3") {
		t.Errorf("one row fail (preflight: ssh-scratch-account): state %s, refusal %q, blockers %q; want open naming DH-E-EXEC-8", S39State(rec), refusal, b)
	}
	if st := s39States(t, string(data)); st.Closed {
		t.Errorf("one row failed: state %+v, want not closed", st)
	}

	for _, tc := range []struct{ name, old, new, want string }{
		{"unrun row",
			"| DH-E-PYSDK-3 | 39.20 | Windows | none | `s39-win-0123abcd` | 0123abcd | pass |",
			"| DH-E-PYSDK-3 | 39.20 | Windows | none | -- | -- | not run (entry refused) |",
			"DH-E-PYSDK-3"},
		{"missing row",
			"| DH-E-HOST-9 | 39.4 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |\n", "",
			"no ClosureRecord row"},
		{"macOS row pass",
			"| DH-E-MEDIA-2 | 39.18 | macOS | -- | -- | -- | not run (macos-return-stage) |",
			"| DH-E-MEDIA-2 | 39.18 | macOS | none | `s39-mac` | 0123abcd | pass |",
			"D-2"},
		{"real-model row on replay",
			"| DH-E-CLI-3 | 39.7 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |",
			"| DH-E-CLI-3 | 39.7 | Windows | claude-session | `llm/replay-1` | 0123abcd | pass |",
			"M4-C-20"},
	} {
		b := S39Ready(parseS39(t, tc.name, s32Mutate(t, src, tc.old, tc.new)))
		if len(b) != 1 || !strings.Contains(b[0], tc.want) {
			t.Errorf("%s: blockers %q, want one naming %q", tc.name, b, tc.want)
		}
	}
	// A macOS row is excluded: removing a required half is not, and a half the
	// scenario does not run on is refused.
	wrongHalf := s32Mutate(t, src,
		"| DH-E-HOST-7 | 39.4 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |",
		"| DH-E-HOST-7 | 39.4 | Linux (WSL) | claude-session | `s39-wsl-0123abcd` | 0123abcd | pass |\n| DH-E-HOST-7 | 39.4 | Windows | claude-session | `s39-win-0123abcd` | 0123abcd | pass |")
	if b := S39Ready(parseS39(t, "wrong half", wrongHalf)); len(b) != 1 || !containsAll(b[0], "DH-E-HOST-7", "no \"Windows\" half") {
		t.Errorf("HOST-7 Windows row: blockers %q, want one refusing the half", b)
	}
	if got := S39State(parseS39(t, "open", s32Mutate(t, src, "Closure status: closed at 0123abcd", "Closure status: open"))); got != "open" {
		t.Errorf("status line open: state %s, want open", got)
	}
}

// Scenario: Python client change reopens 39.20. A diff touching src/sdk/python (or
// any other 37.3..37.6 path) reopens step 39.20 of a closed DH-S-39; a diff touching
// only the Windows signature (46.6) or the Go binary does not (M4-C-12).
func TestDHS39PythonChangeReopens3920(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changed []string
		want    map[string]string
	}{
		{"python client", []string{"src/sdk/python/dsh_sdk/client.py"}, map[string]string{"src/sdk/python/dsh_sdk/client.py": "37.4"}},
		{"generated wire and generator", []string{"src/sdk/python/dsh_sdk/wire.py", `src\harness\internal\wire\protoschema\pygen.go`},
			map[string]string{"src/sdk/python/dsh_sdk/wire.py": "37.3", "src/harness/internal/wire/protoschema/pygen.go": "37.3"}},
		{"wheel tool", []string{"./src/harness/internal/release/pywheel/wheel.go", ".github/workflows/dsh-acceptance-wheel.yml"},
			map[string]string{"src/harness/internal/release/pywheel/wheel.go": "37.5", ".github/workflows/dsh-acceptance-wheel.yml": "37.5"}},
		{"binary lookup beside a signature change", []string{"tools/goreleaser/windows-sign.ps1", "src/sdk/python/dsh_sdk/runtime.py"},
			map[string]string{"src/sdk/python/dsh_sdk/runtime.py": "37.6"}},
		{"windows signature only", []string{"tools/goreleaser/windows-sign.ps1", ".github/workflows/release.yml", "src/harness/cmd/dsh/main.go"}, nil},
		{"lookalike paths", []string{"src/sdk/pythonista/x.py", "src/harness/internal/release/pywheelx/a.go", "docs/sdk/python.md"}, nil},
		{"no change", nil, nil},
	} {
		got := S39Reopens(tc.changed)
		if tc.want == nil {
			if len(got) != 0 {
				t.Errorf("%s: reopens %v, want none", tc.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Step != "39.20" || len(got[0].By) != len(tc.want) {
			t.Errorf("%s: reopens %+v, want step 39.20 by %v", tc.name, got, tc.want)
			continue
		}
		for p, step := range tc.want {
			if got[0].By[p] != step {
				t.Errorf("%s: %s reopens through %q, want %s", tc.name, p, got[0].By[p], step)
			}
		}
		if s := got[0].String(); !containsAll(s, "39.20 reopened", "DH-E-PYSDK-1..3", "M4-C-12") {
			t.Errorf("%s: %q does not say what reopened and how it closes", tc.name, s)
		}
	}

	// ReadStageStates: a closed DH-S-39 whose later commits touch src/sdk/python
	// is not closed, lists 39.20 open, and does not admit DH-S-46.
	src := readS39Fixture(t)
	stubS39ChangedSince(t, "src/sdk/python/dsh_sdk/session.py")
	st := s39States(t, src)
	if st.Closed || len(st.OpenSteps) != 1 || !containsAll(st.OpenSteps[0], "39.20 reopened", "src/sdk/python/dsh_sdk/session.py (37.4)") {
		t.Errorf("python change after closure: state %+v, want open with 39.20 reopened", st)
	}
	if b, _ := CheckStageEntry("DH-S-46", map[string]StageState{"DH-S-45": {Built: true}, "DH-S-39": st}, false, ""); len(b) != 1 || !containsAll(b[0], "DH-S-39 closed", "39.20 reopened") {
		t.Errorf("DH-S-46 entry after the reopen: %q, want refused naming 39.20", b)
	}
	stubS39ChangedSince(t, "tools/goreleaser/windows-sign.ps1")
	if st := s39States(t, src); !st.Closed || len(st.OpenSteps) != 0 {
		t.Errorf("windows signature change after closure: state %+v, want closed", st)
	}
	// A closed status line with no commit cannot be compared: 39.20 reopens.
	stubS39ChangedSince(t)
	if st := s39States(t, strings.Replace(src, "closed at 0123abcd", "closed", 1)); st.Closed || len(st.OpenSteps) != 1 || !strings.Contains(st.OpenSteps[0], "no closure commit") {
		t.Errorf("closed without a commit: state %+v, want 39.20 reopened", st)
	}
}

// The default S39ChangedSince reads git: nothing changed between HEAD and itself.
func TestS39ChangedSinceReadsGit(t *testing.T) {
	changed, err := S39ChangedSince(filepath.Join("..", "..", ".."), "HEAD")
	if err != nil || len(changed) != 0 {
		t.Errorf("S39ChangedSince(HEAD) = %q, %v; want none", changed, err)
	}
	if _, err := S39ChangedSince(t.TempDir(), "HEAD"); err == nil {
		t.Errorf("S39ChangedSince outside a repository: no error; a closure that cannot read its changes fails")
	}
}

// The committed DH-S-39 record holds the ClosureRecord of all 75 rows (70 required
// plus 5 macOS), reads closed exactly when it holds, and the acceptance index's
// stage-status of DH-S-39 agrees.
func TestDHS39CommittedClosureRecord(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	path := filepath.Join(root, filepath.FromSlash(RecordPath("harness:DSH-M4", acceptance.S39Stage)))
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := parseS39(t, path, string(src))
	table := rec.Extra[S39ClosureHeading]
	if table == nil || !table.Present || len(table.Rows) != len(acceptance.S39Rows())+5 {
		t.Fatalf("%s: want a %q table of %d rows", path, S39ClosureHeading, len(acceptance.S39Rows())+5)
	}
	b := S39Ready(rec)
	closed := rec.Status == StatusClosed
	if closed != (len(b) == 0) {
		t.Errorf("%s reads %s, but its ClosureRecord has %d blockers: %q", path, rec.Status, len(b), b)
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	want := acceptance.StageStatusOpen
	if closed {
		want = acceptance.StageStatusClosed
	}
	if st, _ := x.Stage(acceptance.S39Stage); st.Status != want {
		t.Errorf("acceptance index stage-status %s = %q, want %q as its record reads", acceptance.S39Stage, st.Status, want)
	}
	if n := len(acceptance.S39Rows()); n != 70 {
		t.Errorf("acceptance.S39Rows has %d rows; the record is written for 70", n)
	}
}

// stubS39ChangedSinceBy replaces S39ChangedSince with one returning byCommit[commit]
// and failing on a commit it does not list.
func stubS39ChangedSinceBy(t *testing.T, byCommit map[string][]string) {
	t.Helper()
	prev := S39ChangedSince
	S39ChangedSince = func(_, commit string) ([]string, error) {
		changed, ok := byCommit[commit]
		if !ok {
			return nil, fmt.Errorf("unexpected commit %q", commit)
		}
		return changed, nil
	}
	t.Cleanup(func() { S39ChangedSince = prev })
}

// rerunWheelRows records the step-39.20 rows of src on the lanes in lanes (the
// OS cell prefix) as rerun at commit sha.
func rerunWheelRows(src, sha string, lanes ...string) string {
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "| DH-E-PYSDK-") {
			continue
		}
		for _, lane := range lanes {
			if strings.Contains(l, "| 39.20 | "+lane) {
				lines[i] = strings.ReplaceAll(l, "0123abcd", sha)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// Freshness is measured from the 39.20 runs' commits: moving only the status line
// past a Python change does not clear the reopen; rerunning PYSDK-1..3 on both lanes
// at the later commit does, and a rerun on one lane only does not (M4-C-12).
func TestDHS39ReopenNeedsFreshWheelRuns(t *testing.T) {
	src := readS39Fixture(t)
	python := []string{"src/sdk/python/dsh_sdk/session.py"}
	stubS39ChangedSinceBy(t, map[string][]string{"0123abcd": python, "fedcba98": nil})

	moved := strings.Replace(src, "closed at 0123abcd", "closed at fedcba98", 1)
	if st := s39States(t, moved); st.Closed || len(st.OpenSteps) != 1 || !containsAll(st.OpenSteps[0], "39.20 reopened", "session.py (37.4)") {
		t.Errorf("status line moved past the python change, runs unchanged: state %+v, want 39.20 reopened", st)
	}
	if st := s39States(t, rerunWheelRows(moved, "fedcba98", "Linux")); st.Closed {
		t.Errorf("39.20 rerun on Linux only: state %+v, want the Windows half to keep 39.20 reopened", st)
	}
	if st := s39States(t, rerunWheelRows(moved, "fedcba98", "Linux", "Windows")); !st.Closed || len(st.OpenSteps) != 0 {
		t.Errorf("39.20 rerun on both lanes at fedcba98: state %+v, want closed", st)
	}
	if got := S39WheelCommits(parseS39(t, "DH-S-39.md", src)); len(got) != 1 || got[0] != "0123abcd" {
		t.Errorf("S39WheelCommits = %q, want [0123abcd]", got)
	}
	// No 39.20 run commit to measure from: 39.20 reopens.
	if got, err := s39Reopened(".", "0123abcd", &Record{}); err != nil || len(got) != 1 || !strings.Contains(got[0], "no run commit") {
		t.Errorf("s39Reopened with no 39.20 rows = %q, %v; want 39.20 reopened", got, err)
	}
}

// A Python-client change followed by its revert leaves no endpoint diff, but each
// commit is read on its own, so the reverted change still reopens 39.20 (M4-C-12).
func TestS39ChangedSinceSeesRevertedChange(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("src/sdk/python/dsh_sdk/session.py", "x = 1\n")
	write("README.md", "base\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")
	write("src/sdk/python/dsh_sdk/session.py", "x = 2\n")
	git("commit", "-q", "-am", "change the python client")
	git("revert", "--no-edit", "HEAD")
	write("README.md", "later\n")
	git("commit", "-q", "-am", "unrelated")

	if d := git("diff", "--name-only", base, "HEAD", "--", "src/sdk/python"); d != "" {
		t.Fatalf("endpoint diff of the python client = %q, want empty (the change was reverted)", d)
	}
	changed, err := S39ChangedSince(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if r := S39Reopens(changed); len(r) != 1 || r[0].By["src/sdk/python/dsh_sdk/session.py"] != "37.4" {
		t.Errorf("S39ChangedSince(%s) = %q: reopens %+v, want 39.20 by session.py (37.4)", base, changed, r)
	}
	if n := strings.Count(strings.Join(changed, "\n"), "session.py"); n != 1 {
		t.Errorf("S39ChangedSince lists session.py %d times, want once", n)
	}
}
