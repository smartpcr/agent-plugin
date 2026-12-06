package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The acceptance command takes --stage DH-S-39: a macOS-only row is refused before
// anything starts, and a stage it has no runner for is a usage error.
func TestS39AcceptanceCommandSelectsRows(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--stage", "DH-S-39", "--lane", "wsl", "--scenario", "DH-E-EXEC-5", "--run", "r1"}, "DH-E-EXEC-5 is macOS-only: " + acceptance.NotRunMacOS},
		{[]string{"--stage", "DH-S-39", "--lane", "wsl", "--scenario", "DH-E-LLM-4", "--run", "r1"}, "DH-E-LLM-4 is not a DH-S-39 scenario"},
		{[]string{"--stage", "DH-S-40", "--lane", "wsl", "--run", "r1"}, "runs harness:DSH-M4 DH-S-32, DH-S-39 or DH-S-48 only"},
	} {
		var stderr bytes.Buffer
		if code := runAcceptance(context.Background(), append([]string{"--root", t.TempDir()}, tc.args...), io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("acceptance %q: exit %d, stderr %q; want 2 naming %q", tc.args, code, stderr.String(), tc.want)
		}
	}
	if h := acceptanceRunners[acceptance.S39Stage].host; h.stageName() != acceptance.S39Stage || h.probe == nil || h.run == nil {
		t.Errorf("the DH-S-39 runner is not wired to its stage, probe and scenarios: %+v", h)
	}
}

// Missing program fails, never skips, through the runner: on a lane without
// soffice the DH-S-39 preflight gate records DH-E-MEDIA-1 as
// "fail (preflight: libreoffice)" through acceptance.S39Probe, only the row that
// passed runs, and the run fails so DH-S-39 stays open.
func TestS39RunnerRecordsPreflightFailure(t *testing.T) {
	rows, err := acceptance.SelectS39("wsl", []string{"DH-E-SANDBOX-2", "DH-E-MEDIA-1"})
	if err != nil {
		t.Fatal(err)
	}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S39Stage
	d.probe = acceptance.S39Probe{
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Base:     func(context.Context, acceptance.Service) error { return nil },
	}.Check
	gates := (&Config{Root: t.TempDir()}).S32Gates("wsl", acceptance.RouteClaudeCode, rows, d)
	var out bytes.Buffer
	res := Run(context.Background(), &out, gates[1:])
	if ExitCode(res) != 1 || len(res) != 2 || res[0].Err != nil {
		t.Fatalf("results %+v, want the preflight gate passed and the scenarios gate failed:\n%s", res, out.String())
	}
	if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-SANDBOX-2"}) {
		t.Errorf("ran %q, want only DH-E-SANDBOX-2", f.ran)
	}
	for _, want := range []string{"DH-E-MEDIA-1 (step 39.18", "row: DH-E-MEDIA-1: fail (preflight: libreoffice)", "DH-S-39 stays open"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}

	// The entry gate comes first: over a tree that holds no DH-S-39 entry
	// evidence it refuses, and nothing is probed or run.
	root := t.TempDir()
	index, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)), string(index))
	g := &s32Fake{}
	gd := g.deps()
	gd.stage = acceptance.S39Stage
	res = Run(context.Background(), io.Discard, (&Config{Root: root}).S32Gates("wsl", acceptance.RouteClaudeCode, rows, gd))
	if ExitCode(res) != 1 || len(res) != 1 || res[0].Name != "entry" {
		t.Errorf("results %+v, want the entry gate alone, failed", res)
	}
	if len(g.probed) != 0 || len(g.ran) != 0 {
		t.Errorf("probed %q, ran %q before the entry admitted the run", g.probed, g.ran)
	}
}

// The clean VM is a target, not the controller: harness-gate needs go on its own
// PATH (NewConfig), and a PYSDK row's clean-vm preflight still passes there,
// because it checks the VM named by DSH_CLEAN_VM_WSL (the wsl lane) over SSH. A VM with go on its
// PATH, or no DSH_CLEAN_VM_WSL, records "fail (preflight: clean-vm)" and the row does
// not run.
func TestS39CleanVMTargetBesideControllerGo(t *testing.T) {
	controllerGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the controller runs harness-gate, so go must be on its PATH: %v", err)
	}
	rows, err := acceptance.SelectS39("wsl", []string{"DH-E-PYSDK-2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, vm string
		vmHasGo  bool
		want     string
	}{
		{name: "clean target", vm: "e7-clean"},
		{name: "target with go", vm: "e7-clean", vmHasGo: true, want: "DH-E-PYSDK-2 (step 39.20, lane wsl, credential none): preflight linux-wsl, clean-vm, python-runtime: fail (preflight: clean-vm)"},
		{name: "no target named", want: "DH-E-PYSDK-2 (step 39.20, lane wsl, credential none): preflight linux-wsl, clean-vm, python-runtime: fail (preflight: clean-vm)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var remote [][]string
			f := &s32Fake{}
			d := f.deps()
			d.stage = acceptance.S39Stage
			d.probe = acceptance.S39Probe{
				Getenv: func(n string) string { return map[string]string{acceptance.CleanVMWSLEnv: tc.vm}[n] },
				LookPath: func(n string) (string, error) {
					switch n {
					case "go":
						return controllerGo, nil
					case "ssh", "python3":
						return "/usr/bin/" + n, nil
					}
					return "", errors.New("not found")
				},
				Run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
					if name != "/usr/bin/ssh" {
						return []byte("pip 24.0 from /usr/lib"), 0, nil // the controller's python3
					}
					cmd := args[5:]
					remote = append(remote, args[4:])
					switch {
					case cmd[0] == "command" && tc.vmHasGo:
						return []byte("/usr/local/go/bin/go"), 0, nil
					case cmd[0] == "command":
						return nil, 1, nil
					case cmd[0] == "where.exe":
						return nil, 127, nil // a POSIX VM has no where.exe
					}
					return []byte("pip 24.0 from /usr/lib/python3"), 0, nil
				},
				Base: func(context.Context, acceptance.Service) error { return nil },
			}.Check
			var out bytes.Buffer
			res := Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("wsl", acceptance.RouteClaudeCode, rows, d)[1:])
			if tc.want == "" {
				if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-PYSDK-2"}) {
					t.Fatalf("ran %q, want DH-E-PYSDK-2 with go on the controller:\n%s", f.ran, out.String())
				}
				if want := [][]string{{"e7-clean", "python3", "-m", "pip", "--version"}, {"e7-clean", "where.exe", "go"}, {"e7-clean", "command", "-v", "go"}}; !slices.EqualFunc(remote, want, slices.Equal) {
					t.Errorf("ssh ran %q on the target, want %q", remote, want)
				}
				return
			}
			if ExitCode(res) != 1 || len(f.ran) != 0 || !strings.Contains(out.String(), tc.want) {
				t.Errorf("exit %d, ran %q; record lacks %q:\n%s", ExitCode(res), f.ran, tc.want, out.String())
			}
		})
	}
}

// TestS39WorkflowRows binds the s39 job of harness-scenarios.yml to
// acceptance.S39Rows: one matrix row per Linux or Windows half with its step, lane
// and credential column, on its lane's lab runner unless owner-runtime-key (no
// runner job runs those, D-3); the run step passes every TEC-3 endpoint variable
// the S39 preflights read, and the hosted preflight job skips DH-S-39.
func TestS39WorkflowRows(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "harness-scenarios.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	job := workflowJob(t, text, "s39")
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
		f["runner"] = line[strings.Index(line, "runner: ")+len("runner: "):]
		got = append(got, acceptance.AcceptanceRow{ID: f["scenario"], Step: f["step"], Lane: f["lane"], Credential: acceptance.Credential(f["credential"])})
		owner := f["credential"] == string(acceptance.CredentialOwnerKey)
		lab := map[string]string{"wsl": `"linux", "wsl"`, "win": `"windows"`}[f["lane"]]
		if owner && strings.Contains(f["runner"], "self-hosted") || !owner && !strings.Contains(f["runner"], `"self-hosted", "forge-lab-hw", `+lab) {
			t.Errorf("s39 row %s [%s] (credential %s) runner = %s; want its lane's lab runner, none for owner-runtime-key", f["scenario"], f["lane"], f["credential"], f["runner"])
		}
	}
	var want []acceptance.AcceptanceRow
	for _, r := range acceptance.S39Rows() {
		want = append(want, acceptance.AcceptanceRow{ID: r.ID, Step: r.Step, Lane: r.Lane, Credential: r.Credential})
	}
	if !slices.Equal(got, want) {
		t.Errorf("s39 matrix rows =\n%v\nwant acceptance.S39Rows =\n%v", got, want)
	}
	musts := []string{
		"if: github.event_name == 'workflow_dispatch' && inputs.stage == 'DH-S-39'",
		"DSH_REQUIRE_SCENARIOS: ${{ matrix.scenario }}",
		`run . acceptance --root ../.. --story harness:DSH-M4 --stage DH-S-39 --lane ${{ matrix.lane }} --route "$ROUTE" --scenario "$DSH_REQUIRE_SCENARIOS"`,
		"if: matrix.credential != 'owner-runtime-key'",
	}
	for _, v := range []string{acceptance.SSHHostAliasEnv, acceptance.SofficeEnv, acceptance.MCPServersEnv, acceptance.BrowserEnv, acceptance.TLSProxyEnv, acceptance.ExtraCAEnv, acceptance.TLSProbeURLEnv, acceptance.OTLPCollectorEnv, acceptance.ACPClientEnv, acceptance.PythonEnv, acceptance.CleanVMWSLEnv, acceptance.CleanVMWinEnv} {
		musts = append(musts, v+": ${{ vars."+v+" }}")
	}
	for _, want := range musts {
		if !strings.Contains(job, want) {
			t.Errorf("s39 job lacks %q", want)
		}
	}
	if strings.Contains(job, "secrets.") {
		t.Error("the s39 job reads a secret; no runner job holds the D-3 key")
	}
	for _, step := range strings.Split(job, "\n      - ")[1:] {
		if strings.Contains(step, "run . acceptance") && !strings.Contains(step, "if: matrix.credential != 'owner-runtime-key'") {
			t.Errorf("s39 step runs the acceptance runner on owner-runtime-key rows:\n%s", step)
		}
	}
	if pre := workflowJob(t, text, "preflight"); !strings.Contains(pre, "inputs.stage != 'DH-S-39'") {
		t.Error("the hosted preflight job still runs on a DH-S-39 dispatch")
	}
}

// The DH-S-39 record has the EV-7 shape and one Scenarios row per Linux and
// Windows half of acceptance.S39Scenarios plus one per macOS row, each macOS row
// pre-filled with the excluded label; while the stage is open no row reads passed.
func TestS39RecordShapeAndRows(t *testing.T) {
	rec, err := closure.ReadRecord(filepath.Join("..", ".."), m4Story, acceptance.S39Stage)
	if err != nil {
		t.Fatal(err)
	}
	if p := closure.ShapeProblems(rec); len(p) > 0 {
		t.Errorf("record shape:\n%s", strings.Join(p, "\n"))
	}
	var want []string
	for _, s := range acceptance.S39Scenarios {
		for _, r := range s.Rows() {
			want = append(want, s.ID+" | "+map[string]string{"wsl": "Linux (WSL)", "win": "Windows"}[r.Lane])
		}
		if s.MacOS {
			want = append(want, s.ID+" | macOS")
		}
	}
	var got []string
	for _, r := range rec.Scenarios.Rows {
		got = append(got, r.Get("scenario")+" | "+r.Get("variant"))
		macOS := r.Get("variant") == "macOS"
		if res := r.Get("result"); macOS != (res == acceptance.NotRunMacOS) || res == "passed" {
			t.Errorf("%s [%s]: result %q", r.Get("scenario"), r.Get("variant"), res)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("Scenarios rows\n%q\nwant\n%q", got, want)
	}
}
