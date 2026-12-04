package acceptance

import (
	"context"
	"errors"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var updateS39 = flag.Bool("update", false, "rewrite testdata/dhs39_preflight.golden from the committed index and S39Scenarios")

// s39IndexNone are the rows whose Phase 11 credential is claude-session while the
// index, authored for their DH-S-15 replay, reads none (open question
// s39-host-7-9-credential): the row keeps the Phase 11 column.
var s39IndexNone = []string{"DH-E-HOST-7", "DH-E-HOST-9"}

// The DH-S-39 scenarios are the 44 IDs of the committed index entry; each one's
// step, credential column and macOS status is its row of the e2e-scenarios.md
// Phase 11 examples table, and an owner-runtime-key row reads none in the index.
func TestS39RowsMatchIndexAndScenarios(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	x, err := ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required(S39Stage)
	if err != nil {
		t.Fatal(err)
	}
	var mine []string
	required, macOS := 0, 0
	for _, s := range S39Scenarios {
		mine = append(mine, s.ID)
		if _, ok := S32Row(s.ID); ok {
			t.Errorf("%s is both a DH-S-32 and a DH-S-39 row; AcceptanceRow.Services keys its extras on the ID", s.ID)
		}
		if s.MacOSOnly() {
			macOS++
			continue
		}
		required++
		e, _ := x.Entry(s.ID)
		want := s.Credential
		if want == CredentialOwnerKey {
			want = CredentialNone
		}
		if e.Credential != want && !(slices.Contains(s39IndexNone, s.ID) && e.Credential == CredentialNone) {
			t.Errorf("%s: index credential %s, row %s (an owner-runtime-key row reads none)", s.ID, e.Credential, s.Credential)
		}
	}
	slices.Sort(ids)
	slices.Sort(mine)
	if len(S39Scenarios) != 44 || required != 40 || macOS != 4 || !slices.Equal(ids, mine) {
		t.Errorf("S39Scenarios %v (%d required, %d macOS-only), want the 44 IDs of the index's DH-S-39 entry %v, 40 required and 4 macOS-only", mine, required, macOS, ids)
	}

	src, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M4", "e2e-scenarios.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, phase, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), "# Phase 11:")
	phase, _, _ = strings.Cut(phase, "\n# Phase 12")
	row := regexp.MustCompile(`(?m)^\s*\|\s*(39\.\d+)\s*\|\s*(DH-E-[A-Z0-9]+-\d+)\s*\|\s*([^|]*)\|\s*([^|]*)\|\s*([^|]*)\|`)
	seen := 0
	for _, m := range row.FindAllStringSubmatch(phase, -1) {
		seen++
		s, ok := S39ScenarioOf(m[2])
		if !ok {
			t.Errorf("Phase 11 row %s has no S39Scenario", m[2])
			continue
		}
		platforms, cred := strings.TrimSpace(m[4]), strings.Fields(m[5])
		if s.Step != m[1] {
			t.Errorf("%s: step %s, Phase 11 gives %s", s.ID, s.Step, m[1])
		}
		if got := platforms == "macOS"; got != s.MacOSOnly() {
			t.Errorf("%s: macOS-only %v, Phase 11 platforms %q", s.ID, s.MacOSOnly(), platforms)
		}
		if !s.MacOSOnly() && string(s.Credential) != cred[0] {
			t.Errorf("%s: credential %s, Phase 11 gives %s", s.ID, s.Credential, cred[0])
		}
		if s.MacOS != strings.Contains(strings.ReplaceAll(platforms, "non-macOS", ""), "macOS") {
			t.Errorf("%s: macOS half %v, Phase 11 platforms %q", s.ID, s.MacOS, platforms)
		}
		if strings.Contains(platforms, "Linux") || strings.Contains(platforms, "Windows") {
			if s.Linux != strings.Contains(platforms, "Linux") || s.Windows != strings.Contains(platforms, "Windows") {
				t.Errorf("%s: Linux %v, Windows %v, Phase 11 platforms %q", s.ID, s.Linux, s.Windows, platforms)
			}
		} else if !s.MacOSOnly() && (!s.Linux || !s.Windows) {
			t.Errorf("%s: %q is every backend, want both halves", s.ID, platforms)
		}
	}
	if seen != 44 {
		t.Errorf("Phase 11 examples table has %d rows, want 44", seen)
	}
}

// Every DH-S-39 row has a preflight: the table over the index's DH-S-39 entry maps
// each of the 44 scenarios to its preflights (or none beyond host and credential)
// and each macOS row to the excluded label, and equals the committed golden.
func TestS39PreflightTableGolden(t *testing.T) {
	x, err := ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := x.Required(S39Stage)
	if err != nil {
		t.Fatal(err)
	}
	got := S39PreflightTable(ids, RouteClaudeCode)
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")[1:]
	if len(lines) != 44 {
		t.Fatalf("preflight table has %d rows, want 44", len(lines))
	}
	for _, l := range lines {
		cells := strings.Split(l, " | ")
		id, halves, extra := cells[0], cells[4], cells[5]
		s, _ := S39ScenarioOf(id)
		switch {
		case halves == "no preflight":
			t.Errorf("%s: no preflight", id)
		case s.MacOSOnly() && (halves != "macOS: "+NotRunMacOS || extra != NotRunMacOS):
			t.Errorf("%s is macOS-only and reads %q / %q, want the excluded label", id, halves, extra)
		case !s.MacOSOnly() && extra == "":
			t.Errorf("%s maps to no preflight and not to none", id)
		}
	}
	golden := filepath.Join("testdata", "dhs39_preflight.golden")
	if *updateS39 {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		t.Errorf("preflight table\n%s\nwant (%s)\n%s", got, golden, want)
	}
}

// fakeHost is a lane host for S39Probe: a PATH of programs and their outputs.
type fakeHost struct {
	path map[string]string
	out  map[string]string
	env  map[string]string
}

func (h fakeHost) probe(base ServiceProbe) S39Probe {
	run := func(_ context.Context, argv []string, _ []byte) ([]byte, int, error) {
		if _, ok := h.out[filepath.Base(argv[0])]; !ok {
			return nil, 0, errors.New("not found")
		}
		return []byte(h.out[filepath.Base(argv[0])]), 0, nil
	}
	return S39Probe{
		GOOS:   "linux",
		Getenv: func(n string) string { return h.env[n] },
		LookPath: func(n string) (string, error) {
			if p, ok := h.path[n]; ok {
				return p, nil
			}
			return "", errors.New("executable file not found in $PATH")
		},
		Exchange: run,
		Run: func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
			return run(ctx, append([]string{name}, args...), nil)
		},
		Base: base,
	}
}

// Missing program fails, never skips: on a lane without soffice, DH-E-MEDIA-1
// records "fail (preflight: libreoffice)" and DH-S-39 stays open with that row.
func TestS39MissingSofficeFailsMedia1(t *testing.T) {
	hostOK := func(context.Context, Service) error { return nil }
	rows, err := SelectS39(laneWSL, []string{"DH-E-MEDIA-1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		host fakeHost
		want string
	}{
		{"no soffice on PATH", fakeHost{}, "fail (preflight: libreoffice)"},
		{"soffice is not LibreOffice", fakeHost{path: map[string]string{"soffice": "/usr/bin/soffice"}, out: map[string]string{"soffice": "something else"}}, "fail (preflight: libreoffice)"},
		{"LibreOffice installed", fakeHost{path: map[string]string{"soffice": "/usr/bin/soffice"}, out: map[string]string{"soffice": "LibreOffice 24.8.4.2 480(Build:2)"}}, ""},
	} {
		got, err := PreflightRows(context.Background(), laneWSL, RouteClaudeCode, rows, nil, tc.host.probe(hostOK).Check)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Result() != tc.want {
			t.Fatalf("%s: preflight %v, want result %q", tc.name, got, tc.want)
		}
		out := S39Outstanding(func(r AcceptanceRow) string {
			if r == rows[0] {
				if !got[0].Ready() {
					return got[0].Result()
				}
				return "pass"
			}
			return "pass"
		})
		if want := []string{"DH-E-MEDIA-1 [wsl]: " + tc.want}; tc.want != "" && !slices.Equal(out, want) {
			t.Errorf("%s: outstanding %q, want %q (DH-S-39 stays open)", tc.name, out, want)
		} else if tc.want == "" && len(out) != 0 {
			t.Errorf("%s: outstanding %q, want none", tc.name, out)
		}
	}
	if _, err := SelectS39(laneWSL, []string{"DH-E-EXEC-5"}); err == nil || !strings.Contains(err.Error(), NotRunMacOS) {
		t.Errorf("selecting a macOS-only row: %v, want refused as %s", err, NotRunMacOS)
	}
}

// An explicit selection is run whole or refused: a scenario with no half on the
// lane fails it, while an empty selection is every row of the lane.
func TestSelectS39MixedLanes(t *testing.T) {
	if rows, err := SelectS39(laneWindows, []string{"DH-E-MEDIA-1", "DH-E-EXEC-3"}); err == nil || !strings.Contains(err.Error(), "DH-E-MEDIA-1 has no win half") || rows != nil {
		t.Errorf("SelectS39(win, MEDIA-1 + EXEC-3) = %v, %v; want refused for MEDIA-1", rows, err)
	}
	if _, err := SelectS39(laneWSL, []string{"DH-E-EXEC-3"}); err == nil || !strings.Contains(err.Error(), "DH-E-EXEC-3 has no wsl half") {
		t.Errorf("SelectS39(wsl, EXEC-3) = %v; want refused", err)
	}
	if rows, err := SelectS39(laneWindows, []string{"DH-E-EXEC-3", "DH-E-HOST-11"}); err != nil || len(rows) != 2 {
		t.Errorf("SelectS39(win, EXEC-3 + HOST-11) = %v, %v; want both win rows", rows, err)
	}
	for _, lane := range []string{laneWSL, laneWindows} {
		rows, err := SelectS39(lane, nil)
		var want []AcceptanceRow
		for _, r := range S39Rows() {
			if r.Lane == lane {
				want = append(want, r)
			}
		}
		if err != nil || !slices.Equal(rows, want) {
			t.Errorf("SelectS39(%s, none) = %d rows, %v; want the lane's %d rows", lane, len(rows), err, len(want))
		}
	}
}

// Each TEC-3 preflight fails, naming what is missing, when its program or
// variable is absent, and passes on a host that has it.
func TestS39ProbeServices(t *testing.T) {
	ctx := context.Background()
	base := func(context.Context, Service) error { return nil }
	full := fakeHost{
		path: map[string]string{"ssh": "/usr/bin/ssh", "python3": "/usr/bin/python3", "secret-tool": "/usr/bin/secret-tool"},
		out:  map[string]string{"ssh": "", "python3": "pip 25.0 from /usr/lib", "secret-tool": keychainProbe},
		env:  map[string]string{SSHHostAliasEnv: "scratch", BrowserEnv: "/opt/chrome"},
	}
	// The MCP and ACP preflights pass against real processes in
	// TestS39MCPProbeHelperServer and TestS39ACPProbeClientDrivesProbeAgent, the
	// clean VM against its SSH target in TestS39CleanVMProbeIsTheTarget.
	for _, s := range []Service{ServiceSSHScratch, ServicePythonRuntime, ServiceCleanVM, ServiceOSKeychain, ServiceMCPServers, ServiceACPClient, ServiceChromium} {
		if err := full.probe(base).Check(ctx, s); err != nil && s != ServiceMCPServers && s != ServiceACPClient && s != ServiceCleanVM {
			t.Errorf("%s on a full host: %v", s, err)
		}
		if err := (fakeHost{path: map[string]string{"go": "/usr/bin/go"}}).probe(base).Check(ctx, s); err == nil {
			t.Errorf("%s on an empty host with go on PATH: passed, want a failure", s)
		}
	}
	p := full.probe(base)
	var posted string
	p.Post = func(_ context.Context, target string, _ []byte) (int, error) { posted = target; return 200, nil }
	p.Fetch = func(context.Context, string, string, string) (int, bool, error) { return 200, false, nil }
	p.Getenv = func(n string) string {
		return map[string]string{OTLPCollectorEnv: "http://collector:4318", TLSProxyEnv: "http://proxy:8080", ExtraCAEnv: "/ca.pem"}[n]
	}
	if err := p.Check(ctx, ServiceOTLPCollector); err != nil || posted != "http://collector:4318/v1/logs" {
		t.Errorf("collector: %v, posted to %q", err, posted)
	}
	if err := p.Check(ctx, ServiceTLSProxy); err == nil || !strings.Contains(err.Error(), "did not intercept") {
		t.Errorf("a proxy that does not intercept: %v, want refused", err)
	}
	if err := (S39Probe{Getenv: func(string) string { return "" }}).Check(ctx, ServiceWindowsHost); err == nil {
		t.Error("windows-host with no base probe passed")
	}
}

// The clean-vm preflight reads the VM over SSH, never the controller's PATH: it
// passes for a VM with pip and no go (falling back from python3 to python), and
// fails for a VM with go, one without pip, an ssh failure, or no alias.
func TestS39CleanVMProbeIsTheTarget(t *testing.T) {
	type answer struct {
		code int
		out  string
	}
	pip := answer{0, "pip 24.0"}
	posixNoGo := map[string]answer{"python3": pip, "where.exe": {127, ""}, "command": {1, ""}}
	with := func(m map[string]answer, k string, a answer) map[string]answer {
		n := maps.Clone(m)
		n[k] = a
		return n
	}
	for _, tc := range []struct {
		name  string
		goos  string // the lane's system: "windows" is the win lane, else the wsl lane
		alias string
		vm    map[string]answer // remote program -> its answer; absent is 127
		want  string
	}{
		{name: "posix clean", alias: "vm", vm: posixNoGo},
		{name: "dash clean", alias: "vm", vm: with(posixNoGo, "command", answer{127, ""})},
		{name: "windows clean", goos: "windows", alias: "vm", vm: map[string]answer{"python": pip, "where.exe": {1, ""}}},
		{name: "windows VM on the wsl lane", alias: "vm", vm: map[string]answer{"python": pip, "where.exe": {1, ""}}, want: "the wsl lane needs its Linux clean VM (" + CleanVMWSLEnv + ")"},
		{name: "linux VM on the win lane", goos: "windows", alias: "vm", vm: posixNoGo, want: "the win lane needs its Windows clean VM (" + CleanVMWinEnv + ")"},
		{name: "python only", alias: "vm", vm: with(with(posixNoGo, "python3", answer{127, ""}), "python", pip)},
		// go installed but "go version" fails (a bad GOTOOLCHAIN, say): still on PATH.
		{name: "go installed, go version fails", alias: "vm", vm: with(with(posixNoGo, "command", answer{0, "/usr/local/go/bin/go"}), "go", answer{1, ""}), want: "has go on its PATH (/usr/local/go/bin/go)"},
		{name: "windows go present", goos: "windows", alias: "vm", vm: map[string]answer{"python": pip, "where.exe": {0, `C:\Program Files\Go\bin\go.exe`}, "go": {1, ""}}, want: `has go on its PATH (C:\Program Files\Go\bin\go.exe)`},
		{name: "where.exe errors", alias: "vm", vm: with(posixNoGo, "where.exe", answer{2, ""}), want: "`where.exe go` exited 2"},
		{name: "no search runs", alias: "vm", vm: with(posixNoGo, "command", answer{127, "sh: command: not found"}), want: "could search its PATH"},
		{name: "command -v errors", alias: "vm", vm: with(posixNoGo, "command", answer{2, ""}), want: "could search its PATH (last exit 2)"},
		{name: "ssh fails on the search", alias: "vm", vm: with(posixNoGo, "where.exe", answer{sshExitFailed, ""}), want: "ssh failed (exit 255)"},
		{name: "no pip", alias: "vm", vm: with(with(posixNoGo, "python3", answer{1, ""}), "python", answer{1, ""}), want: "neither python3 nor python"},
		{name: "ssh fails", alias: "vm", vm: map[string]answer{"python3": {sshExitFailed, ""}}, want: "ssh failed (exit 255)"},
		{name: "no alias", want: CleanVMWSLEnv + " is not set"},
		{name: "no alias on the win lane", goos: "windows", want: CleanVMWinEnv + " is not set"},
	} {
		p := S39Probe{
			GOOS:     tc.goos,
			Getenv:   func(n string) string { return map[string]string{CleanVMEnvFor(tc.goos): tc.alias}[n] },
			LookPath: func(n string) (string, error) { return "/usr/bin/" + n, nil }, // go included: the controller's
			Run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
				a, ok := tc.vm[args[5]]
				if !ok {
					return nil, 127, nil
				}
				return []byte(a.out), a.code, nil
			},
		}
		err := p.Check(context.Background(), ServiceCleanVM)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Check = %v, want %q", tc.name, err, tc.want)
		}
	}
}
