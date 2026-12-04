package inputs

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
)

// TestLoadRefusesAmbiguousLines is E2E-G2-02: every line outside the one pinned
// form is refused with "inputs: <file>:<line>: <reason>" and no File.
func TestLoadRefusesAmbiguousLines(t *testing.T) {
	for _, c := range []struct {
		fixture, content string
		line             int
		reason           string
	}{
		{"export", "export DSH_SCENARIO_X='v'", 1, "export prefix not allowed"},
		{"spaced", "DSH_SCENARIO_X = 'v'", 1, "space around '=' not allowed"},
		{"spacedafter", "DSH_SCENARIO_X= 'v'", 1, "space around '=' not allowed"},
		{"unquoted", "DSH_SCENARIO_X=v", 1, "value must be single-quoted"},
		{"dquoted", `DSH_SCENARIO_X="v"`, 1, "value must be single-quoted"},
		{"empty", "DSH_SCENARIO_X=", 1, "value must be single-quoted"},
		{"trailing", "DSH_SCENARIO_X='v' # note", 1, "text after closing quote"},
		{"unterminated", "DSH_SCENARIO_X='v", 1, "unterminated single quote"},
		{"prefix", "OTHER_PREFIX='v'", 1, "name must start with DSH_SCENARIO_"},
		{"lower", "dsh_scenario_x='v'", 1, `bad name "dsh_scenario_x"`},
		{"leading", "  DSH_SCENARIO_X='v'", 1, "leading space not allowed"},
		{"noeq", "DSH_SCENARIO_X", 1, "not NAME='VALUE'"},
		{"tab", "DSH_SCENARIO_X='a\tb'", 1, "value byte 0x09 is not printable ASCII"},
		{"duplicate", "# header\nDSH_SCENARIO_X='a'\n\nDSH_SCENARIO_X='b'", 4, "duplicate name DSH_SCENARIO_X (first at line 2)"},
		{"modelkey", "DSH_SCENARIO_X='$ANTHROPIC_API_KEY'", 1, "references model key name ANTHROPIC_API_KEY"},
		{"modelkeyname", "DSH_SCENARIO_OPENAI_KEY='v'", 1, "references model key name DSH_SCENARIO_OPENAI_KEY"},
	} {
		t.Run(c.fixture, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), c.fixture+".env")
			if err := os.WriteFile(path, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := Load(path)
			want := "inputs: " + path + ":" + strconv.Itoa(c.line) + ": " + c.reason
			if err == nil || err.Error() != want {
				t.Fatalf("Load error = %v, want %q", err, want)
			}
			if f.Path != "" || f.Entries != nil {
				t.Errorf("Load returned %+v with its error, want no File", f)
			}
		})
	}
}

// TestLoadDecodesQuotedBytes is E2E-G2-02b: a well-formed line decodes to the
// bytes between its quotes, with LF or CRLF line ends.
func TestLoadDecodesQuotedBytes(t *testing.T) {
	for _, c := range []struct {
		name, content, eol, value string
		line                      int
	}{
		{"lf", "DSH_SCENARIO_X='a b $HOME; && #'", "\n", "a b $HOME; && #", 1},
		{"crlf", "DSH_SCENARIO_X='a b $HOME; && #'", "\r\n", "a b $HOME; && #", 1},
		{"comment", "# comment\n\nDSH_SCENARIO_X='dsh-scenario-driver pid --home {home} --proc {proc}'", "\n", "dsh-scenario-driver pid --home {home} --proc {proc}", 3},
		{"indented-comment", "  # comment\n\t\nDSH_SCENARIO_X=''", "\r\n", "", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ok.env")
			data := strings.ReplaceAll(c.content, "\n", c.eol) + c.eol
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(f.Entries) != 1 || f.Entries[0] != (Entry{Name: "DSH_SCENARIO_X", Value: c.value, Line: c.line}) {
				t.Fatalf("Load = %+v, want one entry DSH_SCENARIO_X=%q at line %d", f.Entries, c.value, c.line)
			}
			if v, ok := f.Lookup("DSH_SCENARIO_X"); !ok || v != c.value {
				t.Errorf("Lookup = %q, %v", v, ok)
			}
			if _, ok := f.Lookup("DSH_SCENARIO_Y"); ok {
				t.Error("Lookup found an absent name")
			}
			if f.Path != path {
				t.Errorf("Path = %q, want %q", f.Path, path)
			}
		})
	}
}

func TestLoadNamesAndMissingFile(t *testing.T) {
	f, err := Parse("x.env", []byte("DSH_SCENARIO_B='1'\nDSH_SCENARIO_A='2'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.Names(), ","); got != "DSH_SCENARIO_A,DSH_SCENARIO_B" {
		t.Errorf("Names = %s", got)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "absent.env")); err == nil || !strings.HasPrefix(err.Error(), "inputs: ") {
		t.Errorf("Load of a missing file = %v, want an inputs: error", err)
	}
}

// TestInputsEncodingRoundTrips is E2E-G2-03 and E2E-G2-04 (INV-G9): every
// committed inputs file and the hostile-value fixture decode to the same
// name/value bytes under inputs.Load, sh (set -a; . FILE) and the lanes/inputs.ps1
// loop that win.ps1 dot-sources. The grammar check runs first and always; each
// shell decoder then runs when its shell is on PATH and is otherwise reported
// skipped by name ("sh not on PATH"), so a host with no shell still checks the
// grammar.
func TestInputsEncodingRoundTrips(t *testing.T) {
	files, err := filepath.Glob("*.env")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join("testdata", "hostile.env"))
	lib, err := filepath.Abs(filepath.Join("..", "lanes", "inputs.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	loaded := map[string]File{}
	t.Run("grammar", func(t *testing.T) {
		for _, file := range files {
			f, err := Load(file)
			if err != nil {
				t.Errorf("%v", err)
				continue
			}
			if len(f.Entries) == 0 {
				t.Errorf("%s holds no input", file)
			}
			loaded[file] = f
		}
	})
	decoders := []struct {
		shell  string
		decode func(t *testing.T, prog, file string) map[string]string
	}{
		{"sh", decodeSh},
		{"pwsh", psDecoder(lib)},
	}
	if runtime.GOOS == "windows" {
		decoders = append(decoders, struct {
			shell  string
			decode func(t *testing.T, prog, file string) map[string]string
		}{"powershell.exe", psDecoder(lib)})
	}
	for _, d := range decoders {
		t.Run(d.shell, func(t *testing.T) {
			prog, err := exec.LookPath(d.shell)
			if err != nil {
				t.Skip(d.shell + " not on PATH")
			}
			for _, file := range files {
				f, ok := loaded[file]
				if !ok {
					continue // refused by the grammar subtest
				}
				t.Run(filepath.Base(file), func(t *testing.T) {
					abs, err := filepath.Abs(file)
					if err != nil {
						t.Fatal(err)
					}
					got := d.decode(t, prog, abs)
					for _, e := range f.Entries {
						if v, ok := got[e.Name]; !ok || v != e.Value {
							t.Errorf("%s decodes %s to %q (set %v), inputs.Load to %q", d.shell, e.Name, v, ok, e.Value)
						}
					}
					if len(got) != len(f.Entries) {
						t.Errorf("%s decodes %d names, inputs.Load %d: %q", d.shell, len(got), len(f.Entries), got)
					}
				})
			}
		})
	}
}

// decodeSh sources file in a fresh sh with only PATH set and returns the
// DSH_SCENARIO_* variables it then exports.
func decodeSh(t *testing.T, sh, file string) map[string]string {
	t.Helper()
	cmd := exec.Command(sh, "-c", `set -a; . "$1"; env -0`, "sh", filepath.ToSlash(file))
	cmd.Env = minimalEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("sh: %v: %s", err, stderrOf(err))
	}
	got := map[string]string{}
	for _, kv := range bytes.Split(out, []byte{0}) {
		if name, value, ok := strings.Cut(string(kv), "="); ok && strings.HasPrefix(name, Prefix) {
			got[name] = value
		}
	}
	return got
}

// psDecoder runs the Read-LaneInputs loop of lanes/inputs.ps1 under the
// PowerShell prog and returns the pairs it reads.
func psDecoder(lib string) func(t *testing.T, prog, file string) map[string]string {
	return func(t *testing.T, prog, file string) map[string]string {
		t.Helper()
		script := filepath.Join(t.TempDir(), "decode.ps1")
		body := "param([string] $Lib, [string] $File)\n" +
			"Set-StrictMode -Version Latest\n$ErrorActionPreference = 'Stop'\n. $Lib\n" +
			"foreach ($p in @(Read-LaneInputs $File)) { [Console]::Out.Write($p.Key + '=' + $p.Value + [char]0) }\n"
		if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(prog, "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
			"-File", script, "-Lib", lib, "-File", file)
		cmd.Env = minimalEnv()
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v: %s", prog, err, stderrOf(err))
		}
		got := map[string]string{}
		for _, kv := range bytes.Split(out, []byte{0}) {
			if name, value, ok := strings.Cut(string(kv), "="); ok {
				if _, dup := got[name]; dup {
					t.Errorf("Read-LaneInputs returned %s twice", name)
				}
				got[name] = value
			}
		}
		return got
	}
}

// minimalEnv is the environment of a decoder child: enough to start a shell,
// and no DSH_SCENARIO_* variable of the test's own environment.
func minimalEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "HOME", "USERPROFILE", "PSMODULEPATH":
			env = append(env, kv)
		}
	}
	return env
}

func stderrOf(err error) string {
	if ee, ok := err.(*exec.ExitError); ok {
		return string(ee.Stderr)
	}
	return ""
}

// TestGuardedDHS16CarriesEveryStoreInput (E2E-G2-01, E2E-G2-09b): every STORE
// input the STORE scenarios read, as the guarded preflight derives them
// (guarded.Inputs), is in guarded-dh-s-16.env exactly once; each is a
// dsh-scenario-driver command found on PATH, so no value names an absolute,
// machine-local or temporary path, and STORE-2's host inserts the claude-code
// route.
func TestGuardedDHS16CarriesEveryStoreInput(t *testing.T) {
	f, err := Load("guarded-dh-s-16.env")
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	values := map[string]string{}
	for _, e := range f.Entries {
		count[e.Name]++
		values[e.Name] = e.Value
	}
	dir := filepath.Join("..", "..", "..", "src", "harness", "internal", "testkit", "scenarios")
	var want []string
	for file, test := range map[string]string{
		"store_two_process_scenario_test.go":    "TestTwoProcessesShareOneHomeWithOneWriter",
		"store_crash_recovery_scenario_test.go": "TestKilledHostRecoversHonestly",
		"store_deletion_scenario_test.go":       "TestDeletedSessionLeavesNothingBehind",
	} {
		src, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		names, err := guarded.Inputs(file, src, test)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if strings.HasPrefix(n, "DSH_SCENARIO_STORE") {
				want = append(want, n)
			}
		}
	}
	if len(want) != 20 {
		t.Fatalf("guarded.Inputs derived %d STORE inputs, want the 20 of STORE-1, -2 and -6: %q", len(want), want)
	}
	for _, n := range want {
		if count[n] != 1 {
			t.Errorf("%s is in guarded-dh-s-16.env %d times, want once", n, count[n])
		}
	}
	for n, v := range values {
		if !strings.HasPrefix(n, "DSH_SCENARIO_STORE") {
			continue
		}
		if !slices.Contains(want, n) {
			t.Errorf("%s is no input a STORE scenario reads", n)
		}
		if first, _, _ := strings.Cut(v, " "); first != "dsh-scenario-driver" {
			t.Errorf("%s runs %q, want dsh-scenario-driver", n, first)
		}
		for _, bad := range []string{"/tmp", "/home/", "/Users/", `:\`, "%TEMP%", "$TMPDIR", "$HOME"} {
			if strings.Contains(v, bad) {
				t.Errorf("%s names a machine path (%s): %s", n, bad, v)
			}
		}
	}
	src, err := os.ReadFile(filepath.Join(dir, "fs_two_process_scenario_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	fs3, err := guarded.Inputs("fs_two_process_scenario_test.go", src, "TestTwoProcessesAndAnEditorChangeOneFile")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(fs3, "DSH_SCENARIO_FS3_EDITOR") {
		t.Fatalf("guarded.Inputs no longer derives DSH_SCENARIO_FS3_EDITOR: %q", fs3)
	}
	for n := range values {
		if strings.HasPrefix(n, "DSH_SCENARIO_FS3_") && !slices.Contains(fs3, n) {
			t.Errorf("%s is no input DH-E-FS-3 reads", n)
		}
	}
	// Operator decision g2-fs3-input-shape: FS3's settings (layer, route, model,
	// lock timeout) are configuration values for a profile mounting fs.local,
	// committed by the G6 filesystem-profile workstream, not by this stage.
	g6 := []string{"DSH_SCENARIO_FS3_LAYER", "DSH_SCENARIO_FS3_LOCK_TIMEOUT", "DSH_SCENARIO_FS3_MODEL", "DSH_SCENARIO_FS3_ROUTE"}
	for _, n := range fs3 {
		if n != "DSH_SCENARIO_FS3_EDITOR" && !slices.Contains(g6, n) {
			t.Errorf("guarded.Inputs derives %s for DH-E-FS-3, which neither this stage nor G6 owns", n)
		}
	}
	for _, n := range g6 {
		if count[n] != 0 {
			t.Errorf("%s is in guarded-dh-s-16.env; the G6 filesystem-profile workstream commits it", n)
		}
	}
	// FS3_EDITOR names a committed script beside this file, for sh and for cmd.
	if count["DSH_SCENARIO_FS3_EDITOR"] != 1 || values["DSH_SCENARIO_FS3_EDITOR"] != "dsh-fs3-editor" {
		t.Errorf("DSH_SCENARIO_FS3_EDITOR is %q (%d entries), want dsh-fs3-editor once", values["DSH_SCENARIO_FS3_EDITOR"], count["DSH_SCENARIO_FS3_EDITOR"])
	}
	for _, script := range []string{"dsh-fs3-editor", "dsh-fs3-editor.cmd"} {
		data, err := os.ReadFile(script)
		if err != nil || !strings.Contains(string(data), "dsh-scenario-driver fs3-edit") {
			t.Errorf("the committed editor script %s does not run dsh-scenario-driver fs3-edit: %v", script, err)
		}
	}
	if v := values["DSH_SCENARIO_STORE2_START"]; !strings.Contains(v, "--insert llm.testkit-claude-code") || !strings.Contains(v, `--workspace "{workspace}"`) {
		t.Errorf("STORE2_START does not start the claude-code host in {workspace}: %s", v)
	}
}

// TestGuardedDHS35CarriesEveryFeedbackFormInput: every input DH-E-STORE-1's
// feedback form reads (guarded.Inputs) is in guarded-dh-s-35.env exactly once
// and the file carries no other.
func TestGuardedDHS35CarriesEveryFeedbackFormInput(t *testing.T) {
	f, err := Load("guarded-dh-s-35.env")
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, e := range f.Entries {
		count[e.Name]++
	}
	const file = "store_feedback_scenario_test.go"
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "src", "harness", "internal", "testkit", "scenarios", file))
	if err != nil {
		t.Fatal(err)
	}
	want, err := guarded.Inputs(file, src, guarded.FeedbackFormTest)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(want, "DSH_SCENARIO_STORE1_FEEDBACK") || !slices.Contains(want, "DSH_SCENARIO_STORE1_LOG") || len(want) != 8 {
		t.Fatalf("guarded.Inputs derived %q; want the six STORE1 templates, FEEDBACK and LOG", want)
	}
	for _, n := range want {
		if count[n] != 1 {
			t.Errorf("%s is in guarded-dh-s-35.env %d times, want once", n, count[n])
		}
	}
	for n := range count {
		if !slices.Contains(want, n) {
			t.Errorf("%s is no input the feedback form reads", n)
		}
	}
}

// TestGuardedDHS21CarriesEveryScenarioInput: every HUMAN2 and BOOT2 input
// DH-E-HUMAN-2 and DH-E-BOOT-2 read (guarded.Inputs) is in guarded-dh-s-21.env
// exactly once and the file carries no other; BOOT-2 runs on the M3 web profile
// and provisions both probes of the testhook bundle (testkit/probe.Bundle).
func TestGuardedDHS21CarriesEveryScenarioInput(t *testing.T) {
	f, err := Load("guarded-dh-s-21.env")
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	values := map[string]string{}
	for _, e := range f.Entries {
		count[e.Name]++
		values[e.Name] = e.Value
	}
	dir := filepath.Join("..", "..", "..", "src", "harness", "internal", "testkit", "scenarios")
	var want []string
	for file, test := range map[string]string{
		"human_creator_scenario_test.go":    "TestOnlyTheCreatorAnswersAndNobodyMeansNo",
		"boot_two_process_scenario_test.go": "TestTwoProcessesOnOneHomeAndOneProfile",
	} {
		src, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		names, err := guarded.Inputs(file, src, test)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if strings.HasPrefix(n, "DSH_SCENARIO_HUMAN2_") || strings.HasPrefix(n, "DSH_SCENARIO_BOOT2_") {
				want = append(want, n)
			}
		}
	}
	if len(want) != 13 {
		t.Fatalf("guarded.Inputs derived %d inputs, want HUMAN-2's 6 and BOOT-2's 7: %q", len(want), want)
	}
	for _, n := range want {
		if count[n] != 1 {
			t.Errorf("%s is in guarded-dh-s-21.env %d times, want once", n, count[n])
		}
	}
	for n := range values {
		if !slices.Contains(want, n) {
			t.Errorf("%s is no input DH-E-HUMAN-2 or DH-E-BOOT-2 reads", n)
		}
	}
	if v := values["DSH_SCENARIO_BOOT2_PROFILE"]; v != "web" {
		t.Errorf("BOOT2_PROFILE is %q, want the M3 web profile", v)
	}
	start := values["DSH_SCENARIO_BOOT2_START"]
	for _, s := range []string{"testkit-control", "config/testkit.yml", "name: session.testkit-probe", "id: probe1", "id: probe2", " web --no-open --port 0", " headless - "} {
		if !strings.Contains(start, s) {
			t.Errorf("BOOT2_START lacks %q: %s", s, start)
		}
	}
	// The control refuses a call without the launch's token (testkit/probe.TokenHeader).
	for _, n := range []string{"DSH_SCENARIO_BOOT2_HOOK", "DSH_SCENARIO_BOOT2_INSPECT", "DSH_SCENARIO_BOOT2_REJECTION", "DSH_SCENARIO_BOOT2_HOLD"} {
		if !strings.Contains(values[n], `-H "X-Dsh-Testkit-Token: $(cat $p.token)"`) {
			t.Errorf("%s does not send the control token: %s", n, values[n])
		}
	}
}

// TestGitHubEnvDelimitsAndKeepsRunnerNames: GitHubEnv writes each entry as
// NAME<<DELIM, value, DELIM with a fresh delimiter absent from the value, and
// skips (and logs) a name the environment already sets.
func TestGitHubEnvDelimitsAndKeepsRunnerNames(t *testing.T) {
	f, err := Parse("x.env", []byte("DSH_SCENARIO_A='one'\nDSH_SCENARIO_B='DSH_INPUTS_ looks like a delimiter'\nDSH_SCENARIO_C='kept'\n"))
	if err != nil {
		t.Fatal(err)
	}
	var w, log bytes.Buffer
	if err := f.GitHubEnv([]string{"PATH=/bin", "DSH_SCENARIO_C=runner"}, &w, &log); err != nil {
		t.Fatal(err)
	}
	if got := log.String(); got != "kept from the runner: DSH_SCENARIO_C\n" {
		t.Errorf("log = %q", got)
	}
	lines := strings.Split(strings.TrimSuffix(w.String(), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("GITHUB_ENV text = %q, want two three-line entries", w.String())
	}
	var delims []string
	for i, want := range []Entry{f.Entries[0], f.Entries[1]} {
		head, val, tail := lines[3*i], lines[3*i+1], lines[3*i+2]
		name, delim, _ := strings.Cut(head, "<<")
		if name != want.Name || val != want.Value || tail != delim || !strings.HasPrefix(delim, "DSH_INPUTS_") || strings.Contains(val, delim) {
			t.Errorf("entry %d = %q, want %s<<DELIM, %q, DELIM", i, lines[3*i:3*i+3], want.Name, want.Value)
		}
		delims = append(delims, delim)
	}
	if delims[0] == delims[1] {
		t.Errorf("both entries use delimiter %s, want a fresh one per entry", delims[0])
	}
}

// TestResolveRewritesCommittedFilesOnly: Resolve makes a relative value naming a
// regular file under root absolute and keeps directories, missing paths, escapes
// and text.
func TestResolveRewritesCommittedFilesOnly(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "d", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "d", "layer.yml"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := Parse("x.env", []byte("DSH_SCENARIO_FILE='d/layer.yml'\nDSH_SCENARIO_DIR='d/sub'\nDSH_SCENARIO_MISSING='d/none.yml'\nDSH_SCENARIO_UP='../layer.yml'\nDSH_SCENARIO_TEXT='Reply with ready.'\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Resolve(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"DSH_SCENARIO_FILE":    filepath.Join(root, "d", "layer.yml"),
		"DSH_SCENARIO_DIR":     "d/sub",
		"DSH_SCENARIO_MISSING": "d/none.yml",
		"DSH_SCENARIO_UP":      "../layer.yml",
		"DSH_SCENARIO_TEXT":    "Reply with ready.",
	}
	for name, v := range want {
		if got, _ := r.Lookup(name); got != v {
			t.Errorf("%s = %q, want %q", name, got, v)
		}
	}
	if got, _ := f.Lookup("DSH_SCENARIO_FILE"); got != "d/layer.yml" {
		t.Errorf("Resolve changed its receiver: %q", got)
	}
}

// TestGuardedDHS23CarriesEveryScenarioInput: every STORAGE2 input DH-E-STORAGE-2
// reads (guarded.Inputs) is in guarded-dh-s-23.env exactly once and the file
// carries no other; START inserts the upload hold the mid-upload kill needs.
func TestGuardedDHS23CarriesEveryScenarioInput(t *testing.T) {
	f, err := Load("guarded-dh-s-23.env")
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	values := map[string]string{}
	for _, e := range f.Entries {
		count[e.Name]++
		values[e.Name] = e.Value
	}
	file := "storage_image_scenario_test.go"
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "src", "harness", "internal", "testkit", "scenarios", file))
	if err != nil {
		t.Fatal(err)
	}
	want, err := guarded.Inputs(file, src, "TestImageSurvivesCrashRestartAndCollection")
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 9 {
		t.Fatalf("guarded.Inputs derived %d inputs, want STORAGE-2's 9: %q", len(want), want)
	}
	for _, n := range want {
		if count[n] != 1 {
			t.Errorf("%s is in guarded-dh-s-23.env %d times, want once", n, count[n])
		}
	}
	pre, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(guarded.PreflightFile)))
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := guarded.PreflightInputs(pre, guarded.RoutePreflight["DH-E-STORAGE-2"])
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range preflight {
		if count[n] != 1 {
			t.Errorf("the route preflight's %s is in guarded-dh-s-23.env %d times, want once", n, count[n])
		}
	}
	for n := range values {
		if !slices.Contains(want, n) && !slices.Contains(preflight, n) {
			t.Errorf("%s is no input DH-E-STORAGE-2 or its route preflight reads", n)
		}
	}
	start := values["DSH_SCENARIO_STORAGE2_START"]
	for _, s := range []string{"--insert storage.testkit-upload-hold", "--insert llm.testkit-claude-code", "--route claude-code", "$DSH_SCENARIO_CLAUDE_CODE_MODEL"} {
		if !strings.Contains(start, s) {
			t.Errorf("STORAGE2_START lacks %q: %s", s, start)
		}
	}
	lookup := func(n string) (string, bool) { v, ok := values[n]; return v, ok }
	if replay := guarded.Replays(want, lookup); len(replay) > 0 {
		t.Errorf("guarded-dh-s-23.env selects the replay provider in %q; DH-E-STORAGE-2 counts no replay row", replay)
	}
	// The replay diagnostic carries the same inputs, START on the replay
	// provider, and is what the guarded gate refuses.
	d, err := Load("diagnostic-dh-e-storage-2.env")
	if err != nil {
		t.Fatal(err)
	}
	diag := map[string]string{}
	for _, e := range d.Entries {
		diag[e.Name] = e.Value
	}
	if got := slices.Sorted(maps.Keys(diag)); !slices.Equal(got, want) {
		t.Errorf("diagnostic-dh-e-storage-2.env holds %q, want %q", got, want)
	}
	dlookup := func(n string) (string, bool) { v, ok := diag[n]; return v, ok }
	if replay := guarded.Replays(want, dlookup); !slices.Equal(replay, []string{"DSH_SCENARIO_STORAGE2_START"}) {
		t.Errorf("the diagnostic selects the replay provider in %q, want START only", replay)
	}
	if _, ok := guarded.NoReplay["DH-E-STORAGE-2"]; !ok {
		t.Error("guarded.NoReplay does not name DH-E-STORAGE-2, so the gate would record a replay run")
	}
}
