package acceptance

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The DH-S-48 rows (implementation-plan Stage 10.2: steps 48.1..48.5; Stage 10.3:
// steps 48.6..48.10 and DH-E-JOBS-6 of 48.1, in dhs48chat.go; Stage 10.4: steps
// 48.11..48.15; e2e-scenarios.md Phase 16). Every row runs against the
// release candidate rc-preflight installed (ServiceReleaseCandidate), Chromium
// rows in the Chrome for Testing BrowserEnv pins; the zone-rule rows of 48.1 run
// on the clean Windows VM. The Chromium rows of 48.2..48.5 are also walked as a
// manual Firefox checklist (S48Checklist), and every macOS or Safari row reads
// NotRunMacOS (D-2, M4-C-3).

// The DH-S-48 row services beyond the host, credential and Chromium.
const (
	// ServiceReleaseCandidate is the installed release candidate every DH-S-48 row
	// runs: BinEnv names it, its SHA-256 is the one rc-preflight recorded in the
	// CandidateManifest beside it, and its --version names ReleaseTagEnv's version.
	ServiceReleaseCandidate Service = "release-candidate"
	// ServiceReferenceRunner is the machine of the speed budgets (step 48.15):
	// ReferenceRunnerEnv labels it (a trusted label, not verified), and its CPU
	// model and governor are recorded.
	ServiceReferenceRunner Service = "reference-runner"
)

// The variables the DH-S-48 row preflights read.
const (
	// BinEnv is the dsh the scenario tests run.
	BinEnv = "DSH_BIN"
	// ReleaseTagEnv is the draft release of the candidate (e2e-scenarios.md
	// Phase 16, pre-test bootstrap step 3); its version is the tag without "v".
	ReleaseTagEnv = "DSH_RELEASE_TAG"
	// ReferenceRunnerEnv labels this machine as the reference runner; the label is
	// trusted, not checked against the machine.
	ReferenceRunnerEnv = "DSH_REFERENCE_RUNNER"
)

// S48Scenario is one DH-S-48 scenario, in the shape of a DH-S-39 one. A row
// whose MacOS is set beside a Linux or Windows half has a Safari half, recorded
// NotRunMacOS and never run (D-2, M4-C-3).
type S48Scenario = S39Scenario

// S48Scenarios are the DH-S-48 scenarios the runner knows, in step order: those
// of implementation-plan Stage 10.2 (s48ShellScenarios: 48.1..48.5), Stage 10.3
// (s48ChatScenarios: DH-E-JOBS-6 of 48.1, then 48.6..48.10) and Stage 10.4
// (s48WorkViewScenarios: 48.11..48.15). The order is stable within a step, so
// 48.1 reads as impl.md lists it: Stage 10.2's ELECTRONBUILDER-1, BUNDLE-4 and
// UTIL-3, then Stage 10.3's JOBS-6.
var S48Scenarios = s48InStepOrder(s48ShellScenarios, s48ChatScenarios, s48WorkViewScenarios)

// s48InStepOrder joins the stages' rows and orders them by impl.md step, keeping
// the order of rows within one step.
func s48InStepOrder(stages ...[]S48Scenario) []S48Scenario {
	out := slices.Concat(stages...)
	slices.SortStableFunc(out, func(a, b S48Scenario) int { return cmp.Compare(s48StepNumber(a.Step), s48StepNumber(b.Step)) })
	return out
}

// s48StepNumber is n of impl.md step "48.n".
func s48StepNumber(step string) int {
	_, n, _ := strings.Cut(step, ".")
	i, _ := strconv.Atoi(n)
	return i
}

// s48ShellScenarios are the DH-S-48 scenarios of steps 48.1..48.5
// (implementation-plan Stage 10.2), the shell and page-policy rows.
// ELECTRONBUILDER-1 is macOS-only (recorded NotRunMacOS, never run); UTIL-3
// checks zone rules on the clean Windows VM, the machine with no zone database,
// so it has no Linux half. DH-E-JOBS-6, which impl.md also lists under 48.1, is
// Stage 10.3's row (s48ChatScenarios). A credential follows the index.
var s48ShellScenarios = []S48Scenario{
	{ID: "DH-E-ELECTRONBUILDER-1", Step: "48.1", Env: "-", MacOS: true},
	{ID: "DH-E-BUNDLE-4", Step: "48.1", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UTIL-3", Step: "48.1", Env: "E7", Windows: true, Credential: CredentialNone, Extra: []Service{ServiceReleaseCandidate, ServiceCleanVM}},
	{ID: "DH-E-WEBAPP-1", Step: "48.2", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-WEBAPP-2", Step: "48.2", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-WEBAPP-4", Step: "48.3", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-GOUISTACK-4", Step: "48.3", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UICONV-2", Step: "48.4", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-GOUISTACK-3", Step: "48.4", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UICORE-4", Step: "48.5", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
	{ID: "DH-E-UIKIT-3", Step: "48.5", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true, Extra: []Service{ServiceReleaseCandidate}},
}

// s48WorkViewScenarios are the DH-S-48 scenarios of steps 48.11..48.15
// (implementation-plan Stage 10.4; e2e-scenarios.md Phase 16 examples table).
// Every row drives Chromium against the installed candidate on Windows (lane win)
// and Linux (lane wsl), except the speed budgets of 48.15: they run on the
// reference runner alone, the Windows lab machine whose power scheme is recorded
// (a WSL2 guest has no CPU governor of its own). A credential follows the index
// and the Phase 16 row, which agree.
var s48WorkViewScenarios = []S48Scenario{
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

// S48ScenarioOf returns the DH-S-48 scenario id.
func S48ScenarioOf(id string) (S48Scenario, bool) {
	i := slices.IndexFunc(S48Scenarios, func(s S48Scenario) bool { return s.ID == id })
	if i < 0 {
		return S48Scenario{}, false
	}
	return S48Scenarios[i], true
}

// S48Rows are the rows of S48Scenarios that run, in step order.
func S48Rows() []AcceptanceRow { return stageRows(S48Scenarios) }

// SelectS48 is SelectS39 over S48Scenarios.
func SelectS48(lane string, ids []string) ([]AcceptanceRow, error) {
	return selectStageRows(S48Stage, S48Scenarios, lane, ids)
}

// s48Extra are the services of the DH-S-48 rows, read by AcceptanceRow.Services.
// No DH-S-48 scenario shares an ID with a DH-S-32 or DH-S-39 row
// (TestS48ScenariosAreUniqueAndIndexed).
var s48Extra = extras(S48Scenarios)

// The browsers and platforms of a DH-S-48 checklist row.
const (
	BrowserFirefox  = "Firefox"
	BrowserSafari   = "Safari"
	PlatformLinux   = "linux"
	PlatformWindows = "windows"
	PlatformMacOS   = "macos"
)

// S48ChecklistRow is one row of the DH-S-48 browser checklist: a Chromium row's
// scenario walked by hand in Firefox on a platform it runs on, or its Safari row,
// which reads only NotRunMacOS until the macOS return stage (D-2).
type S48ChecklistRow struct {
	Step, ID, Browser, Platform string
}

// s48ChecklistSteps are the steps whose Chromium rows have a Firefox checklist:
// Stage 10.2's browser steps. The Stage 10.4 rows of 48.11..48.15 have none.
var s48ChecklistSteps = []string{"48.2", "48.3", "48.4", "48.5"}

// S48Checklist are the checklist rows of the browser scenarios of 48.2..48.5 in
// S48Scenarios order: a Firefox row per Linux and Windows half, then a Safari row.
func S48Checklist() []S48ChecklistRow {
	var out []S48ChecklistRow
	for _, s := range S48Scenarios {
		if !s.Browser || !slices.Contains(s48ChecklistSteps, s.Step) {
			continue
		}
		if s.Linux {
			out = append(out, S48ChecklistRow{s.Step, s.ID, BrowserFirefox, PlatformLinux})
		}
		if s.Windows {
			out = append(out, S48ChecklistRow{s.Step, s.ID, BrowserFirefox, PlatformWindows})
		}
		out = append(out, S48ChecklistRow{s.Step, s.ID, BrowserSafari, PlatformMacOS})
	}
	return out
}

// CandidateManifest is the file "harness-gate rc-preflight" writes beside the dsh
// it installed, once the archive matched the release's checksum file and the
// installed --version printed the release's version. It ties that dsh's own
// SHA-256 to the verified archive, so a DH-S-48 preflight can tell the installed
// candidate from a tree build stamped with the same version.
const CandidateManifest = "dsh-rc.manifest"

// CandidateRecord is the content of a CandidateManifest: the verified archive's
// base name and SHA-256 (rc-preflight's "<archive> sha256=<hex>"), the version
// the installed dsh printed, and the SHA-256 of the installed dsh itself.
type CandidateRecord struct {
	Archive, ArchiveSHA256, Version, ExeSHA256 string
}

// String is the manifest's content, one "key=value" line per field.
func (r CandidateRecord) String() string {
	return fmt.Sprintf("archive=%s\narchive-sha256=%s\nversion=%s\nexe-sha256=%s\n", r.Archive, r.ArchiveSHA256, r.Version, r.ExeSHA256)
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ParseCandidateRecord reads a CandidateManifest; every field is required once,
// and both digests are lowercase SHA-256 hex.
func ParseCandidateRecord(b []byte) (CandidateRecord, error) {
	var r CandidateRecord
	fields := map[string]*string{"archive": &r.Archive, "archive-sha256": &r.ArchiveSHA256, "version": &r.Version, "exe-sha256": &r.ExeSHA256}
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		dst, known := fields[k]
		if !ok || !known || seen[k] || strings.TrimSpace(v) == "" {
			return CandidateRecord{}, fmt.Errorf("line %q is not one of archive=, archive-sha256=, version=, exe-sha256=", l)
		}
		seen[k], *dst = true, strings.TrimSpace(v)
	}
	switch {
	case len(seen) != len(fields):
		return CandidateRecord{}, fmt.Errorf("it names %d of the 4 fields archive, archive-sha256, version and exe-sha256", len(seen))
	case !sha256Hex.MatchString(r.ArchiveSHA256) || !sha256Hex.MatchString(r.ExeSHA256):
		return CandidateRecord{}, fmt.Errorf("archive-sha256 %q or exe-sha256 %q is not a lowercase SHA-256", r.ArchiveSHA256, r.ExeSHA256)
	}
	return r, nil
}

// FileSHA256 is the lowercase hex SHA-256 of the file at path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// releaseCandidate checks that BinEnv is the candidate of ReleaseTagEnv that
// rc-preflight installed: both are set; the resolved file's SHA-256 equals the
// exe-sha256 of the CandidateManifest beside it, whose version is the tag's (a
// build of the tree stamped with the same version has another digest and no
// manifest of its own); and only then that same file's --version prints
// "dsh <version> (", the line installRC checks. It returns the binary, its
// SHA-256, the archive it came from with that archive's SHA-256 (rc-preflight's
// install line) and the version line.
func (p S48Probe) releaseCandidate(ctx context.Context) (string, error) {
	bin, tag := strings.TrimSpace(p.Getenv(BinEnv)), strings.TrimSpace(p.Getenv(ReleaseTagEnv))
	switch {
	case bin == "":
		return "", fmt.Errorf("%s is not set: a DH-S-48 row runs the installed release candidate, never a build of the tree", BinEnv)
	case tag == "":
		return "", fmt.Errorf("%s is not set, so %s cannot be checked against the draft release", ReleaseTagEnv, bin)
	}
	version := strings.TrimPrefix(tag, "v")
	path, err := p.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("%s=%s does not resolve to a program: %v", BinEnv, bin, err)
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", err
	}
	sum, err := FileSHA256(path)
	if err != nil {
		return "", fmt.Errorf("%s=%s: hashing %s: %v", BinEnv, bin, path, err)
	}
	manifest := filepath.Join(filepath.Dir(path), CandidateManifest)
	data, err := os.ReadFile(manifest)
	if err != nil {
		return "", fmt.Errorf("%s=%s (sha256=%s) has no install manifest of rc-preflight: %v; a DH-S-48 row runs the installed release candidate, never a build of the tree", BinEnv, bin, sum, err)
	}
	rec, err := ParseCandidateRecord(data)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %v", manifest, err)
	case rec.Version != version:
		return "", fmt.Errorf("%s records version %s, not %s of %s", manifest, rec.Version, version, tag)
	case rec.ExeSHA256 != sum:
		return "", fmt.Errorf("%s=%s has sha256=%s, not the exe-sha256=%s of the candidate %s that %s records: it is not the installed release candidate", BinEnv, bin, sum, rec.ExeSHA256, rec.Archive, manifest)
	}
	want := "dsh " + version + " ("
	var line string
	err = p.program(ctx, path, nil, "dsh --version", func(out string) bool {
		line, _, _ = strings.Cut(out, "\n")
		return strings.HasPrefix(line, want)
	}, "--version")
	if err != nil {
		return "", fmt.Errorf("%w (want a line starting %q, the candidate of %s)", err, want, tag)
	}
	return fmt.Sprintf("%s=%s sha256=%s archive=%s archive-sha256=%s: %s", BinEnv, bin, sum, rec.Archive, rec.ArchiveSHA256, strings.TrimSpace(line)), nil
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

// referenceRunner checks that ReferenceRunnerEnv holds a one-line label and
// returns what the record keeps of the machine: that label, its CPU model and its
// governor (the active power scheme on Windows). The label is trusted, not
// verified: nothing binds it to a machine identity yet, so any machine with the
// variable set passes, and the CPU model and governor are only recorded, never
// compared, so a reviewer can see from the record which machine produced the
// timings. A value it cannot read fails the preflight, since a budget measured on
// an unknown machine proves nothing.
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
// it, from that same check: the candidate's SHA-256, archive and version line, the
// reference runner's CPU model and governor, or the pinned Chrome's path and
// version (from BaseIdentify, so every row's record names the Chrome for Testing
// build behind its result); "" for any other service. The identity is never read
// by a second probe, so it cannot go missing after the check passed.
func (p S48Probe) CheckIdentify(ctx context.Context, s Service) (string, error) {
	var v string
	var err error
	switch s {
	case ServiceReleaseCandidate, ServiceReferenceRunner:
		v, err = p.describe(ctx, s)
	case ServiceChromium:
		if err = p.pinnedChromium(); err != nil {
			return "", err
		}
		if p.BaseIdentify == nil {
			return "", fmt.Errorf("no %s preflight that names the browser is configured, so the record could not show which Chrome ran", s)
		}
		v, err = p.BaseIdentify(ctx, s)
	default:
		return "", p.Check(ctx, s)
	}
	if err == nil && strings.TrimSpace(v) == "" {
		err = fmt.Errorf("%s passed but named nothing to record", s)
	}
	return v, err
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
