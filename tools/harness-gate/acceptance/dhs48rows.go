package acceptance

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// The DH-S-48 row services beyond the host, credential and Chromium.
const (
	// ServiceReleaseCandidate is the installed release candidate every DH-S-48 row
	// runs: BinEnv names it and its --version names ReleaseTagEnv's version.
	ServiceReleaseCandidate Service = "release-candidate"
	// ServiceReferenceRunner is the machine of the speed budgets (step 48.15):
	// ReferenceRunnerEnv names it, and its CPU model and governor are recorded.
	ServiceReferenceRunner Service = "reference-runner"
)

// The variables the DH-S-48 row preflights read.
const (
	// BinEnv is the dsh the scenario tests run.
	BinEnv = "DSH_BIN"
	// ReleaseTagEnv is the draft release of the candidate (e2e-scenarios.md
	// Phase 16, pre-test bootstrap step 3); its version is the tag without "v".
	ReleaseTagEnv = "DSH_RELEASE_TAG"
	// ReferenceRunnerEnv labels this machine as the reference runner.
	ReferenceRunnerEnv = "DSH_REFERENCE_RUNNER"
)

// S48Scenario is one DH-S-48 scenario, in the shape of a DH-S-39 one.
type S48Scenario = S39Scenario

// S48Scenarios are the DH-S-48 scenarios of steps 48.11..48.15
// (implementation-plan Stage 10.4; e2e-scenarios.md Phase 16 examples table).
// Every row drives Chromium against the installed candidate on Windows (lane win)
// and Linux (lane wsl), except the speed budgets of 48.15: they run on the
// reference runner alone, the Windows lab machine whose power scheme is recorded
// (a WSL2 guest has no CPU governor of its own). A credential follows the index;
// DH-E-API-5 reads none there (authored no-model in DH-S-16) where Phase 16 lists
// claude-session.
var S48Scenarios = []S48Scenario{
	{ID: "DH-E-UISIDE-2", Step: "48.11", Env: "E1, E2, E4, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate, ServiceLibreOffice}},
	{ID: "DH-E-UISIDE-5", Step: "48.11", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-API-4", Step: "48.11", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UISIDE-3", Step: "48.12", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-API-3", Step: "48.12", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-EXEC-9", Step: "48.12", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-API-5", Step: "48.12", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UISET-6", Step: "48.13", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-HOST-6", Step: "48.13", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UIWORK-1", Step: "48.14", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UIWORK-3", Step: "48.14", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UIWORK-4", Step: "48.14", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UIWORK-5", Step: "48.14", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-FS-6", Step: "48.14", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-WEBAPP-6", Step: "48.15", Env: "reference runner, E5", Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate, ServiceReferenceRunner}},
	{ID: "DH-E-UICONV-7", Step: "48.15", Env: "reference runner, E5", Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate, ServiceReferenceRunner}},
}

// S48Rows are the rows of S48Scenarios that run, in step order.
func S48Rows() []AcceptanceRow { return stageRows(S48Scenarios) }

// SelectS48 is SelectS39 over S48Scenarios.
func SelectS48(lane string, ids []string) ([]AcceptanceRow, error) {
	return selectStageRows(S48Stage, S48Scenarios, lane, ids)
}

// s48Extra are the services of the DH-S-48 rows, read by AcceptanceRow.Services.
var s48Extra = extras(S48Scenarios)

// releaseCandidate checks that BinEnv is the candidate of ReleaseTagEnv: both are
// set and "$DSH_BIN --version" prints "dsh <version> (", the line installRC checks.
// It returns that line.
func (p S48Probe) releaseCandidate(ctx context.Context) (string, error) {
	bin, tag := strings.TrimSpace(p.Getenv(BinEnv)), strings.TrimSpace(p.Getenv(ReleaseTagEnv))
	switch {
	case bin == "":
		return "", fmt.Errorf("%s is not set: a DH-S-48 row runs the installed release candidate, never a build of the tree", BinEnv)
	case tag == "":
		return "", fmt.Errorf("%s is not set, so %s cannot be checked against the draft release", ReleaseTagEnv, bin)
	}
	want := "dsh " + strings.TrimPrefix(tag, "v") + " ("
	var line string
	err := p.program(ctx, bin, nil, "dsh --version", func(out string) bool {
		line, _, _ = strings.Cut(out, "\n")
		return strings.HasPrefix(line, want)
	}, "--version")
	if err != nil {
		return "", fmt.Errorf("%w (want a line starting %q, the candidate of %s)", err, want, tag)
	}
	return fmt.Sprintf("%s=%s: %s", BinEnv, bin, strings.TrimSpace(line)), nil
}

// The commands that read the reference runner's CPU model and governor.
var (
	winCPUQuery   = []string{"reg", "query", `HKLM\HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "/v", "ProcessorNameString"}
	winPowerQuery = []string{"powercfg", "/getactivescheme"}
	linuxCPUInfo  = []string{"cat", "/proc/cpuinfo"}
	linuxGovernor = []string{"cat", "/sys/devices/system/cpu/cpu0/cpufreq/scaling_governor"}
	regSZ         = regexp.MustCompile(`ProcessorNameString\s+REG_SZ\s+(.+)`)
	powerScheme   = regexp.MustCompile(`\(([^()]+)\)\s*$`)
)

// referenceRunner checks that this machine is the labelled reference runner and
// returns what the record keeps of it: its label, CPU model and governor (the
// active power scheme on Windows). A value it cannot read fails the preflight,
// since a budget measured on an unknown machine proves nothing.
func (p S48Probe) referenceRunner(ctx context.Context) (string, error) {
	label := strings.TrimSpace(p.Getenv(ReferenceRunnerEnv))
	if label == "" || len(label) > 120 || strings.ContainsAny(label, "|\r\n") {
		return "", fmt.Errorf("%s is not a one-line label (at most 120 characters, no '|'): only the labelled reference runner runs the speed budgets of 48.15", ReferenceRunnerEnv)
	}
	read := func(argv []string, pick func(string) string) (string, error) {
		out, code, err := p.Run(ctx, argv[0], argv[1:]...)
		if err == nil && code != 0 {
			err = fmt.Errorf("exited %d", code)
		}
		if err != nil {
			return "", fmt.Errorf("`%s`: %v", strings.Join(argv, " "), err)
		}
		v := strings.TrimSpace(pick(strings.ReplaceAll(string(out), "\r\n", "\n")))
		if v == "" {
			return "", fmt.Errorf("`%s` printed no value", strings.Join(argv, " "))
		}
		return v, nil
	}
	cpuArgv, govArgv := linuxCPUInfo, linuxGovernor
	cpuPick := func(s string) string {
		for _, l := range strings.Split(s, "\n") {
			if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
				return v
			}
		}
		return ""
	}
	govPick := func(s string) string { return s }
	if p.GOOS == "windows" {
		cpuArgv, govArgv = winCPUQuery, winPowerQuery
		cpuPick = func(s string) string {
			if m := regSZ.FindStringSubmatch(s); m != nil {
				return m[1]
			}
			return ""
		}
		govPick = func(s string) string {
			if m := powerScheme.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
				return "power scheme " + m[1]
			}
			return ""
		}
	}
	cpu, err := read(cpuArgv, cpuPick)
	if err != nil {
		return "", fmt.Errorf("reference runner %s: CPU model: %v", label, err)
	}
	gov, err := read(govArgv, govPick)
	if err != nil {
		return "", fmt.Errorf("reference runner %s: governor: %v", label, err)
	}
	return fmt.Sprintf("%s: cpu %q, governor %q", label, cpu, gov), nil
}

// CheckIdentify is Check of service s that also returns what the record keeps of
// it, from that same check: the candidate's version line, or the reference
// runner's CPU model and governor; "" for any other service. The identity is
// never read by a second probe, so it cannot go missing after the check passed.
func (p S48Probe) CheckIdentify(ctx context.Context, s Service) (string, error) {
	switch s {
	case ServiceReleaseCandidate, ServiceReferenceRunner:
		v, err := p.describe(ctx, s)
		if err == nil && strings.TrimSpace(v) == "" {
			err = fmt.Errorf("%s passed but named nothing to record", s)
		}
		return v, err
	}
	return "", p.Check(ctx, s)
}

// describe checks the release candidate or the reference runner within
// s39ProbeTimeout and returns what CheckIdentify records of it.
func (p S48Probe) describe(ctx context.Context, s Service) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, s39ProbeTimeout)
	defer cancel()
	switch s {
	case ServiceReleaseCandidate:
		return p.releaseCandidate(ctx)
	case ServiceReferenceRunner:
		return p.referenceRunner(ctx)
	}
	return "", fmt.Errorf("%s has nothing to identify", s)
}
