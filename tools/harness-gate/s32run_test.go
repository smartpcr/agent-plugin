package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// s32Fixture is a committed closure fixture tree of the DH-S-32 entry.
func s32Fixture(name string) string {
	return filepath.Join("closure", "testdata", "dhs32_entry", name)
}

// s32Fake is a host whose shell holds env, whose services are all there, and whose
// scenario run records the IDs it was asked to run and writes out to the record.
type s32Fake struct {
	env    map[string]string
	out    string
	probed []acceptance.Service
	ran    [][]string
}

func (f *s32Fake) deps() s32Deps {
	return s32Deps{
		lookup: func(n string) (string, bool) { v, ok := f.env[n]; return v, ok },
		probe: func(_ context.Context, s acceptance.Service) error {
			f.probed = append(f.probed, s)
			return nil
		},
		run: func(_ context.Context, _ *Config, w io.Writer, ids []string) error {
			f.ran = append(f.ran, ids)
			_, err := io.WriteString(w, f.out)
			return err
		},
	}
}

func s32Select(t *testing.T, lane string, ids ...string) []acceptance.AcceptanceRow {
	t.Helper()
	rows, err := acceptance.SelectS32(lane, ids)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// Scenario: Missing key fails the preflight. With no key in the tester's shell,
// DH-E-LLM-4 records "fail (preflight: owner-runtime-key)" and never runs; the row
// that passed its preflight runs, and the run fails so DH-S-32 stays open.
func TestS32RunnerMissingOwnerKeyFailsTheRow(t *testing.T) {
	f := &s32Fake{}
	c := &Config{Root: s32Fixture("closed")}
	var out bytes.Buffer
	res := Run(context.Background(), &out, c.S32Gates("wsl", acceptance.RouteClaudeCode, s32Select(t, "wsl", "DH-E-LLM-4", "DH-E-VIEW-3"), f.deps()))
	if ExitCode(res) != 1 || len(res) != 3 {
		t.Fatalf("exit %d after %d gates, want 1 at the scenarios gate:\n%s", ExitCode(res), len(res), out.String())
	}
	if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-VIEW-3"}) {
		t.Errorf("ran %q, want only DH-E-VIEW-3 (DH-E-LLM-4 failed its preflight)", f.ran)
	}
	for _, want := range []string{
		"entry: DH-S-22 closed at 22c9d07",
		"DH-E-LLM-4 (step 32.1, lane wsl, credential owner-runtime-key): preflight linux-wsl, owner-runtime-key: fail (preflight: owner-runtime-key)",
		"row: DH-E-LLM-4: fail (preflight: owner-runtime-key)",
		"DH-S-32 stays open",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}
	if slices.Contains(f.probed, acceptance.ServiceOwnerKey) {
		t.Error("the owner key was probed; it is read from the shell alone")
	}
}

// Scenario: Entry refuses a run before S22 closes. Over the committed acceptance
// index, the runner stops at the entry naming step 22.12: no preflight probe and no
// scenario runs.
func TestS32RunnerEntryRefusesBeforeAnyScenario(t *testing.T) {
	root := t.TempDir()
	src := s32Fixture("s22_open")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		data, err := os.ReadFile(p)
		if err == nil {
			writeFile(t, filepath.Join(root, rel), string(data))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)), string(index))
	f := &s32Fake{env: map[string]string{acceptance.OwnerKeyEnv: "owner-key-0123456789"}}
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: root}).S32Gates("wsl", acceptance.RouteClaudeCode, s32Select(t, "wsl"), f.deps()))
	if ExitCode(res) != 1 || len(res) != 1 || res[0].Name != "entry" {
		t.Fatalf("results %+v, want the entry gate alone, failed:\n%s", res, out.String())
	}
	if !strings.Contains(out.String(), "step 22.12") {
		t.Errorf("refusal does not name step 22.12:\n%s", out.String())
	}
	if len(f.probed) != 0 || len(f.ran) != 0 {
		t.Errorf("probed %q, ran %q before the entry admitted the run", f.probed, f.ran)
	}
}

// The secret scan runs on the written record whatever its exit: a run whose output
// holds the owner key fails naming the record and line, never the value; a clean
// run passes.
func TestS32RunnerSecretScanFailsALeakedKey(t *testing.T) {
	const key = "owner-key-0123456789"
	for _, tc := range []struct {
		name, out string
		want      int
	}{
		{"leaked", "model said " + key + "\n", 1},
		{"clean", "scenarios: DH-E-UICONV-5 passed\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &s32Fake{env: map[string]string{acceptance.OwnerKeyEnv: key}, out: tc.out}
			c := &Config{Root: s32Fixture("closed"), Go: "go", Environ: os.Environ()}
			rec := filepath.Join(t.TempDir(), "s32.txt")
			var stdout bytes.Buffer
			code := c.runS32(context.Background(), rec, "abc1234", []string{"acceptance"}, "wsl", acceptance.RouteClaudeCode,
				s32Select(t, "wsl", "DH-E-UICONV-5"), nil, f.deps(), &stdout, io.Discard)
			if code != tc.want {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.want, stdout.String())
			}
			s := stdout.String()
			line := s[max(strings.Index(s, "harness-gate acceptance: secret scan"), 0):]
			if tc.want == 1 && (!strings.Contains(line, "s32.txt:") || !strings.Contains(line, "owner-runtime-key") || strings.Contains(line, key)) {
				t.Errorf("scan line %q, want the record, line and kind, never the value", line)
			}
			if tc.want == 0 && !strings.Contains(line, "secret scan passed") {
				t.Errorf("scan line %q, want passed", line)
			}
		})
	}
}

// The host probes: WSL from the kernel, the route's one tiny completion, and Chrome.
func TestS32ServiceProbe(t *testing.T) {
	ctx := context.Background()
	var asked []string
	run := func(code int, out string) acceptance.CommandRunner {
		return func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			asked = append([]string{name}, args...)
			return []byte(out), code, nil
		}
	}
	read := func(v string) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return []byte(v), nil }
	}
	env := func(m map[string]string) func(string) string { return func(n string) string { return m[n] } }
	path := func(have ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			if slices.Contains(have, n) {
				return "/bin/" + n, nil
			}
			return "", errors.New("not found")
		}
	}
	none := env(nil)
	for _, tc := range []struct {
		name string
		p    acceptance.ServiceProbe
		s    acceptance.Service
		ok   bool
	}{
		{"wsl kernel", serviceProbe("linux", read("Linux 5.15-microsoft-standard-WSL2"), none, path(), nil), acceptance.ServiceLinuxWSL, true},
		{"plain linux", serviceProbe("linux", read("Linux 6.1"), none, path(), nil), acceptance.ServiceLinuxWSL, false},
		{"windows is not wsl", serviceProbe("windows", read(""), none, path(), nil), acceptance.ServiceLinuxWSL, false},
		{"claude completes", serviceProbe("linux", nil, none, path(), run(0, "ok\n")), acceptance.ServiceRouteClaude, true},
		{"copilot exits 1", serviceProbe("linux", nil, none, path(), run(1, "")), acceptance.ServiceRouteCopilot, false},
		{"empty completion", serviceProbe("linux", nil, none, path(), run(0, " \n")), acceptance.ServiceRouteClaude, false},
		{"chrome on path", serviceProbe("linux", nil, none, path("chromium"), nil), acceptance.ServiceChromium, true},
		{"DSH_BROWSER missing", serviceProbe("linux", nil, env(map[string]string{"DSH_BROWSER": "/x/chrome"}), path("chromium"), nil), acceptance.ServiceChromium, false},
		{"no chrome", serviceProbe("linux", nil, none, path(), nil), acceptance.ServiceChromium, false},
		{"logging proxy fails closed", serviceProbe("windows", nil, none, path(), nil), acceptance.ServiceLoggingProxy, false},
	} {
		if err := tc.p(ctx, tc.s); (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
	serviceProbe("linux", nil, none, path(), run(0, "ok"))(ctx, acceptance.ServiceRouteCopilot)
	if !slices.Equal(asked, []string{"copilot", "-p", tinyPrompt}) {
		t.Errorf("copilot completion ran %q", asked)
	}
}

// TestS32WorkflowRows binds the s32 job of harness-scenarios.yml to acceptance.S32Rows:
// one matrix row per DH-S-32 row with its step, lane and credential column; session
// and keyless rows run "harness-gate acceptance" under DSH_REQUIRE_SCENARIOS, and
// owner-runtime-key rows never run it from a runner job (D-3).
func TestS32WorkflowRows(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "harness-scenarios.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	job := workflowJob(t, text, "s32")
	var got []acceptance.AcceptanceRow
	for _, line := range strings.Split(job, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "- { scenario: ") {
			continue
		}
		f := map[string]string{}
		for _, kv := range strings.Split(strings.Trim(strings.TrimPrefix(line, "- "), "{} "), ", ") {
			k, v, _ := strings.Cut(kv, ": ")
			f[k] = strings.Trim(v, `"`)
		}
		got = append(got, acceptance.AcceptanceRow{ID: f["scenario"], Step: f["step"], Lane: f["lane"], Credential: acceptance.Credential(f["credential"])})
		owner := f["credential"] == string(acceptance.CredentialOwnerKey)
		if selfHosted := strings.Contains(f["runner"], "self-hosted"); selfHosted == owner {
			t.Errorf("s32 row %s (credential %s) runner = %s; session and keyless rows run on the lab runner, owner-runtime-key rows on none", f["scenario"], f["credential"], f["runner"])
		}
	}
	var want []acceptance.AcceptanceRow
	for _, r := range acceptance.S32Rows {
		want = append(want, acceptance.AcceptanceRow{ID: r.ID, Step: r.Step, Lane: r.Lane, Credential: r.Credential})
	}
	if !slices.Equal(got, want) {
		t.Errorf("s32 matrix rows =\n%v\nwant acceptance.S32Rows =\n%v", got, want)
	}
	for _, want := range []string{
		"if: github.event_name == 'workflow_dispatch' && inputs.stage == 'DH-S-32'",
		"DSH_REQUIRE_SCENARIOS: ${{ matrix.scenario }}",
		`run . acceptance --root ../.. --story harness:DSH-M4 --stage DH-S-32 --lane ${{ matrix.lane }} --route "$ROUTE" --scenario "$DSH_REQUIRE_SCENARIOS"`,
		"if: matrix.credential != 'owner-runtime-key'",
	} {
		if !strings.Contains(job, want) {
			t.Errorf("s32 job lacks %q", want)
		}
	}
	// Every step that invokes the runner is guarded off owner-runtime-key rows.
	for _, step := range strings.Split(job, "\n      - ")[1:] {
		if strings.Contains(step, "run . acceptance") && !strings.Contains(step, "if: matrix.credential != 'owner-runtime-key'") {
			t.Errorf("s32 step runs the acceptance runner on owner-runtime-key rows:\n%s", step)
		}
	}
	if pre := workflowJob(t, text, "preflight"); !strings.Contains(pre, "inputs.stage != 'DH-S-32'") {
		t.Error("the hosted preflight job still runs on a DH-S-32 dispatch")
	}
}
