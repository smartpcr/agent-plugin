package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/candidate"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// "harness-gate acceptance --stage DH-S-32 --lane wsl|win --route claude-code|copilot
// [--scenario IDs] [--log file]... --evidence file" is the DH-S-32 runner
// (implementation-plan Stage 5.1). Its record is one evidence record
// (Config.RunEvidence) of three gates that stop at the first failure:
//
//   - entry: the scored DH-S-32 entry (closure.CheckStageEntryAt, M4-C-1, D-1) and
//     the closure commit of each closed prerequisite. A refusal starts nothing.
//   - preflight: acceptance.PreflightRows over the selected rows: linux-wsl or
//     windows-host, one tiny completion on the route, chromium for 32.6 and 32.10,
//     the logging proxy and the WinINET system proxy for UTIL-4, and the D-3 owner
//     key with its account class, read from the tester's shell alone. Each row's
//     line is recorded with its credential kind and account class; a row whose
//     preflight failed is "fail (preflight: <service>)", and UTIL-4's macOS half
//     is "not run (macos-return-stage)".
//   - scenarios: the rows that passed their preflight, under DSH_REQUIRE_SCENARIOS
//     (PreflightWith, runPlan). A row that failed its preflight never runs and fails
//     the run, so the stage stays open.
//
// After the gates, whatever they found, the secret scan (acceptance.CheckSecrets)
// reads the record so far and every --log: a known key, session token or call token
// value, or a token-shaped string, fails the run naming file and line (M4-C-4,
// SP-11). Its verdict is in the record, before the exit line and the checksum.
//
// "--stage DH-S-39" runs the DH-S-39 rows the same way (implementation-plan Stage
// 7.1): acceptance.SelectS39 refuses a macOS-only row, the entry is DH-S-39's, and
// each row's preflight adds the TEC-3 services of acceptance.HostS39Probe (SSH
// scratch account, LibreOffice, MCP servers, OS keychain, ACP client, CPython,
// clean VM, TLS proxy, OTLP collector, two pinned Chrome instances).
//
// "--stage DH-S-48 --step 48.<n>" runs the DH-S-48 rows of one impl.md step
// (implementation-plan Stage 10.4; --step filters any stage's rows):
// acceptance.SelectS48 picks them, the entry is DH-S-48's, and each row's
// preflight adds the pinned Chrome of DSH_BROWSER, the installed release candidate
// (DSH_BIN must print the version of DSH_RELEASE_TAG), LibreOffice for UISIDE-2
// and, for the speed budgets of 48.15, the reference runner; the record keeps the
// candidate's version line, the pinned Chrome's path and version, and the
// reference runner's CPU model and governor.

// s32Stage is the stage the acceptance runner runs.
const s32Stage = "DH-S-32"

// s32Deps are what the runner reads from the host; tests replace them.
type s32Deps struct {
	// stage is the acceptance stage of the run: s32Stage when empty,
	// acceptance.S39Stage or acceptance.S48Stage.
	stage  string
	lookup acceptance.EnvLookup
	probe  acceptance.ServiceProbe
	// identify, when set, is the preflight of every service in place of probe:
	// one check that also returns what the record keeps of the service ("" for
	// nothing), so the identity recorded is the one that check passed on (the
	// DH-S-48 candidate, reference runner and Chromium).
	identify func(ctx context.Context, s acceptance.Service) (string, error)
	run      func(ctx context.Context, c *Config, w io.Writer, route acceptance.Route, ids []string) error
}

// s32Host is the runner on this host: the tester's shell, the real service probes,
// and the scenario tests of the ready rows.
var s32Host = s32Deps{lookup: os.LookupEnv, probe: hostServiceProbe, run: s32Scenarios(signInProbe)}

// s39Host is the DH-S-39 runner on this host (implementation-plan Stage 7.1): the
// DH-S-32 probes under the TEC-3 preflights of acceptance.HostS39Probe.
var s39Host = s32Deps{stage: acceptance.S39Stage, lookup: os.LookupEnv, probe: acceptance.HostS39Probe(hostServiceProbe).Check, run: s32ScenariosFor(acceptance.S39Stage, signInProbe)}

// s48Probe is the DH-S-48 probe on this host: the DH-S-39 one under the
// candidate, Firefox, clean VM and reference-runner preflights, whose Chromium
// check also names the pinned Chrome's path and version for the record.
var s48Probe = func() acceptance.S48Probe {
	p := acceptance.HostS39Probe(hostServiceProbe)
	p.BaseIdentify = hostServiceIdentify
	return acceptance.S48Probe{S39Probe: p}
}()

// s48Host is the DH-S-48 runner on this host (implementation-plan Stages 10.3
// and 10.4). Every row's preflight binds DSH_BIN to the release candidate
// (acceptance.ServiceReleaseCandidate), so no scenario runs another dsh.
var s48Host = s32Deps{stage: acceptance.S48Stage, lookup: os.LookupEnv, probe: s48Probe.Check, identify: s48Probe.CheckIdentify, run: s32ScenariosFor(acceptance.S48Stage, signInProbe)}

// stageName is the acceptance stage d runs.
func (d s32Deps) stageName() string {
	if d.stage == "" {
		return s32Stage
	}
	return d.stage
}

// acceptanceRunners are the stages "harness-gate acceptance" runs, with their row
// selection and host.
var acceptanceRunners = map[string]struct {
	selectRows func(lane string, ids []string) ([]acceptance.AcceptanceRow, error)
	host       s32Deps
}{
	s32Stage:            {acceptance.SelectS32, s32Host},
	acceptance.S39Stage: {acceptance.SelectS39, s39Host},
	acceptance.S48Stage: {acceptance.SelectS48, s48Host},
}

// acceptanceStages names the stages of acceptanceRunners for usage and errors.
var acceptanceStages = s32Stage + ", " + acceptance.S39Stage + " or " + acceptance.S48Stage

// selectStep keeps the rows of step ("" keeps every row). An explicit scenario
// of another step is refused, as is a step with no row on lane: a request is run
// whole or refused, never cut down.
func selectStep(rows []acceptance.AcceptanceRow, stage, lane, step string, explicit bool) ([]acceptance.AcceptanceRow, error) {
	if step = strings.TrimSpace(step); step == "" {
		return rows, nil
	}
	var out []acceptance.AcceptanceRow
	var bad []string
	for _, r := range rows {
		switch {
		case r.Step == step:
			out = append(out, r)
		case explicit:
			bad = append(bad, fmt.Sprintf("%s is step %s, not %s", r.ID, r.Step, step))
		}
	}
	switch {
	case len(bad) > 0:
		return nil, fmt.Errorf("--step %s: %s", step, strings.Join(bad, "; "))
	case len(out) == 0:
		return nil, fmt.Errorf("--step %s: no %s row runs on lane %s", step, stage, lane)
	}
	return out, nil
}

// s32SecretEnv are the variables whose values are the run's known secrets, by kind:
// the owner key (D-3), the model keys and session tokens the signed-in routes
// remove (probeScrubbed), and the call token of a script (DSH_TOOL_TOKEN).
var s32SecretEnv = map[string]string{
	acceptance.OwnerKeyEnv:    string(acceptance.CredentialOwnerKey),
	"ANTHROPIC_API_KEY":       "api-key",
	"OPENAI_API_KEY":          "api-key",
	"ANTHROPIC_AUTH_TOKEN":    "session-token",
	"CLAUDE_CODE_OAUTH_TOKEN": "session-token",
	"COPILOT_GITHUB_TOKEN":    "session-token",
	"GH_TOKEN":                "session-token",
	"GITHUB_TOKEN":            "session-token",
	"DSH_TOOL_TOKEN":          "call-token",
}

// s32Secrets are the values of s32SecretEnv set in lookup, in name order.
func s32Secrets(lookup acceptance.EnvLookup) []acceptance.Secret {
	names := make([]string, 0, len(s32SecretEnv))
	for n := range s32SecretEnv {
		names = append(names, n)
	}
	slices.Sort(names)
	var out []acceptance.Secret
	for _, n := range names {
		if v, ok := lookup(n); ok && strings.TrimSpace(v) != "" {
			out = append(out, acceptance.Secret{Kind: s32SecretEnv[n], Value: v})
		}
	}
	return out
}

// runAcceptance is the acceptance subcommand: 2 on a usage or setup error, 1 when
// the entry, a preflight, a scenario or the secret scan fails, 0 otherwise.
func runAcceptance(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var story, stage, step, lane, route, ids, runID, evidence string
	var logs multiFlag
	root, ok := subcommandFlags("acceptance", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&story, "story", m4Story, "the story; only "+m4Story)
		f.StringVar(&stage, "stage", s32Stage, "the acceptance stage: "+acceptanceStages)
		f.StringVar(&step, "step", "", "run only the rows of this impl.md step, e.g. 48.11 (default: every step)")
		f.StringVar(&lane, "lane", "", "the lane whose rows run: "+strings.Join(acceptance.Lanes, " or "))
		f.StringVar(&route, "route", "claude-code", "the signed-in model route: claude-code or copilot")
		f.StringVar(&ids, "scenario", "", "comma-separated rows of the stage (default: every row of the lane)")
		f.Var(&logs, "log", "a log of the run the secret scan also reads (repeatable)")
		f.StringVar(&runID, "run", "", "the acceptance run ID; names the record artifacts/harness/<stage>-<run>.txt when --evidence is not given")
		f.StringVar(&evidence, "evidence", "", "the evidence record to write")
	})
	if !ok {
		return 2
	}
	r, err := acceptance.ParseRoute(route)
	stage = strings.TrimSpace(stage)
	runner, known := acceptanceRunners[stage]
	if err == nil && (strings.TrimSpace(story) != m4Story || !known) {
		err = fmt.Errorf("--story %q --stage %q: the acceptance runner runs %s %s only", story, stage, m4Story, acceptanceStages)
	}
	var rows []acceptance.AcceptanceRow
	if err == nil {
		selected := acceptance.SplitRequired(ids)
		rows, err = runner.selectRows(lane, selected)
		if err == nil {
			rows, err = selectStep(rows, stage, lane, step, len(selected) > 0)
		}
	}
	if err == nil && evidence == "" {
		if runID = strings.TrimSpace(runID); runID == "" || strings.ContainsAny(runID, `/\`) {
			err = errors.New("--evidence or --run (a plain ID) is required: an acceptance run is recorded")
		} else {
			evidence = filepath.Join(root, "artifacts", "harness", stage+"-"+runID+".txt")
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate acceptance: %v\n", err)
		return 2
	}
	abs, err := filepath.Abs(root)
	if err == nil {
		evidence, err = filepath.Abs(evidence)
	}
	if err == nil {
		err = os.MkdirAll(filepath.Dir(evidence), 0o755)
	}
	var commit string
	if err == nil {
		commit, err = CleanCommit(ctx, abs)
	}
	var cfg *Config
	if err == nil {
		cfg, err = NewConfig(abs)
	}
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate acceptance: %v\n", err)
		return 2
	}
	record := append([]string{"acceptance"}, args...)
	host := stageHost(runner.host, stage, runID, evidence, candidate.Ledger)
	return cfg.runS32(ctx, evidence, commit, record, lane, r, rows, logs, host, stdout, stderr)
}

// stageHost is host as the run of stage uses it. A DH-S-39 run, and only a DH-S-39
// run, runs its scenarios inside an acceptance-candidate run (withCandidate):
// DH-E-BUNDLE-5 launches the gated profiles as candidates of this run (impl.md
// 39.14). Without --run the evidence record's base name is the run's ID.
func stageHost(host s32Deps, stage, runID, evidence string, ledger func() (string, error)) s32Deps {
	if stage != acceptance.S39Stage {
		return host
	}
	if runID = strings.TrimSpace(runID); runID == "" {
		runID = strings.TrimSuffix(filepath.Base(evidence), filepath.Ext(evidence))
	}
	host.run = withCandidate(host.run, ledger, stage, runID)
	return host
}

// withCandidate runs next inside an open acceptance-candidate run of stage named
// run: the scenarios see DSH_ACCEPTANCE_RUN, and the run's ledger line and scratch
// home are removed after them. A run that cannot be opened starts no scenario. The
// run is reported closed only when its close succeeded; otherwise the leftover
// ledger and scratch home are named so the operator can remove them before the
// same run ID is used again.
func withCandidate(next func(context.Context, *Config, io.Writer, acceptance.Route, []string) error, ledger func() (string, error), stage, run string) func(context.Context, *Config, io.Writer, acceptance.Route, []string) error {
	return func(ctx context.Context, c *Config, w io.Writer, route acceptance.Route, ids []string) error {
		path, err := ledger()
		if err != nil {
			return fmt.Errorf("no scenario is started: %w", err)
		}
		r, err := candidate.Open(path, stage, run)
		if err != nil {
			return fmt.Errorf("no scenario is started: %w", err)
		}
		fmt.Fprintf(w, "scenarios: acceptance-candidate run %s of %s on scratch home %s (ledger %s)\n", r.Run, stage, r.Home, path)
		rc := *c
		rc.Environ = setEnv(c.Environ, candidate.RunEnv+"="+r.Run)
		err = next(ctx, &rc, w, route, ids)
		if cerr := r.Close(); cerr != nil {
			fmt.Fprintf(w, "scenarios: acceptance-candidate run %s NOT closed: remove its line from ledger %s and its scratch home %s before reusing the run ID: %v\n", r.Run, path, r.Home, cerr)
			return errors.Join(err, fmt.Errorf("closing acceptance run %s: %w", r.Run, cerr))
		}
		fmt.Fprintf(w, "scenarios: acceptance-candidate run %s closed\n", r.Run)
		return err
	}
}

// runS32 writes the evidence record of the run. After the gates, whatever they
// found, the secret scan reads the record written so far and every log; its
// verdict is written into the record before its exit line and checksum, and a hit
// makes the record's exit 1.
func (c *Config) runS32(ctx context.Context, evidence, commit string, record []string, lane string, route acceptance.Route, rows []acceptance.AcceptanceRow, logs []string, d s32Deps, stdout, stderr io.Writer) int {
	gates := func(c *Config) []Gate { return c.S32Gates(lane, route, rows, d) }
	paths := slices.Concat([]string{evidence}, logs)
	scan := func(w io.Writer) error {
		if err := acceptance.CheckSecrets(paths, s32Secrets(d.lookup)); err != nil {
			fmt.Fprintf(w, "secrets: FAILED (M4-C-4, SP-11): %v\n", err)
			return err
		}
		fmt.Fprintf(w, "secrets: passed: no key, session token or call token in %s\n", strings.Join(paths, ", "))
		return nil
	}
	return c.runEvidence(ctx, evidence, commit, record, gates, scan, stdout, stderr)
}

// S32Gates are the entry, preflight and scenarios gates of a run of rows of
// d's stage (DH-S-32, DH-S-39 or DH-S-48).
func (c *Config) S32Gates(lane string, route acceptance.Route, rows []acceptance.AcceptanceRow, d s32Deps) []Gate {
	stage := d.stageName()
	var ready []string
	var failed []acceptance.RowPreflight
	return []Gate{
		{Name: "entry", Title: "the impl.md entry line of " + stage + " for a scored run, closure commits cited (D-1, M4-C-1)", Run: func(ctx context.Context, w io.Writer) error {
			if err := scoredEntry(c.Root, stage, w); err != nil {
				return err
			}
			x, err := acceptance.ReadIndex(c.Root)
			if err != nil {
				return err
			}
			states, err := closure.ReadStageStates(c.Root, x, closure.StageEntryNeeds(stage, ""))
			if err != nil {
				return err
			}
			for _, cite := range closure.ClosureCitations(stage, states) {
				fmt.Fprintf(w, "entry: %s\n", cite)
			}
			return nil
		}},
		{Name: "preflight", Title: "the services and credential of every selected row, before any scenario (lane " + lane + ", route " + string(route) + ")", Run: func(ctx context.Context, w io.Writer) error {
			probe, identities := d.probe, map[acceptance.Service]string{}
			if d.identify != nil {
				probe = func(ctx context.Context, s acceptance.Service) error {
					v, err := d.identify(ctx, s)
					if err == nil && v != "" {
						identities[s] = v
					}
					return err
				}
			}
			res, err := acceptance.PreflightRows(ctx, lane, route, rows, d.lookup, probe)
			if err != nil {
				return err
			}
			for _, p := range res {
				fmt.Fprintf(w, "preflight: %s\n", p)
				if p.Ready() {
					ready = append(ready, p.Row.ID)
				} else {
					failed = append(failed, p)
				}
				if p.Row.MacOSHalf {
					fmt.Fprintf(w, "row: %s [macOS]: %s (D-2, M4-C-3; not a required row)\n", p.Row.ID, closure.ResultMacOSReturnStage)
				}
			}
			if len(ready) == 0 {
				return fmt.Errorf("no row passed its preflight; no scenario is started and %s stays open", stage)
			}
			var seen []acceptance.Service
			for _, p := range res {
				for _, s := range p.Row.Services(route) {
					v, ok := identities[s]
					if !p.Ready() || !ok || slices.Contains(seen, s) {
						continue
					}
					seen = append(seen, s)
					fmt.Fprintf(w, "preflight: %s: %s\n", s, v)
				}
			}
			return nil
		}},
		{Name: "scenarios", Title: "the scenario tests of the rows that passed their preflight, under " + acceptance.RequireEnv, Run: func(ctx context.Context, w io.Writer) error {
			fmt.Fprintf(w, "scenarios: %s=%s\n", acceptance.RequireEnv, strings.Join(ready, ","))
			var errs []error
			if err := d.run(ctx, c, w, route, ready); err != nil {
				errs = append(errs, err)
			}
			for _, p := range failed {
				fmt.Fprintf(w, "row: %s: %s\n", p.Row.ID, p.Result())
				errs = append(errs, fmt.Errorf("%s: %s", p.Row.ID, p.Result()))
			}
			if len(failed) > 0 {
				errs = append(errs, fmt.Errorf("%d rows failed their preflight and did not run; %s stays open", len(failed), stage))
			}
			return errors.Join(errs...)
		}},
	}
}

// routeLeg is the forEachRoute leg (DSH_SCENARIO_ROUTES) of each --route: the run
// selects that leg alone, and it decides the row.
var routeLeg = map[acceptance.Route]string{
	acceptance.RouteClaudeCode: requiredLeg,
	acceptance.RouteCopilot:    recordedLeg,
}

// s32Scenarios runs the scenario tests of ids on route: PreflightWith checks the
// index, the authored tests, the built stages and the sign-in of the route's
// credential (each session row's index credential read on route,
// Index.OnRoute), then runPlan runs them with the route's leg alone
// (Config.RequiredLeg), so a copilot run never needs or runs a claude-code leg.
func s32Scenarios(base acceptance.SignInProbe) func(ctx context.Context, c *Config, w io.Writer, route acceptance.Route, ids []string) error {
	return s32ScenariosFor(s32Stage, base)
}

// s32ScenariosFor is s32Scenarios for the rows of stage. It runs only behind
// stage's entry gate, so a row indexed under stage that requires stage itself is
// admitted below built-through (acceptance.PreflightAt): the stage closes on the
// rows this run records.
func s32ScenariosFor(stage string, base acceptance.SignInProbe) func(ctx context.Context, c *Config, w io.Writer, route acceptance.Route, ids []string) error {
	return func(ctx context.Context, c *Config, w io.Writer, route acceptance.Route, ids []string) error {
		x, scenarios, err := c.acceptance()
		if err != nil {
			return err
		}
		env := map[string]string{acceptance.RequireEnv: strings.Join(ids, ",")}
		plan, err := acceptance.PreflightAt(ctx, env, x.OnRoute(route), scenarios, s32SignIn(route, base), stage)
		for _, s := range plan.SignIns {
			fmt.Fprintf(w, "scenarios: %s\n", s)
		}
		if err != nil {
			return fmt.Errorf("no scenario is started:\n%w", err)
		}
		for _, a := range plan.Admitted {
			fmt.Fprintf(w, "scenarios: %s\n", a)
		}
		rc := *c
		rc.RequiredLeg = routeLeg[route]
		fmt.Fprintf(w, "scenarios: route %s: %s=%s alone\n", route, routesEnv, rc.RequiredLeg)
		return rc.runPlan(ctx, w, stage, plan)
	}
}

// s32SignIn is base, except for copilot-session on the copilot route: the Copilot
// CLI has no status command (StatusProbe fails it closed), and only rows whose
// service:model-route-copilot preflight passed (one tiny completion, the sign-in
// in use) reach the scenarios, so that completion is its sign-in check.
func s32SignIn(route acceptance.Route, base acceptance.SignInProbe) acceptance.SignInProbe {
	return func(ctx context.Context, c acceptance.Credential) (acceptance.SignInStatus, error) {
		if c == acceptance.CredentialCopilot && route == acceptance.RouteCopilot {
			cmd := routeCompletion[acceptance.ServiceRouteCopilot]
			return acceptance.SignInStatus{SignedIn: true, Command: cmd[0] + " " + cmd[1] + " <tiny prompt>", Detail: "the service:model-route-copilot preflight's one tiny completion passed"}, nil
		}
		if base == nil {
			return acceptance.SignInStatus{}, fmt.Errorf("credential %s has no sign-in probe", c)
		}
		return base(ctx, c)
	}
}

// tinyPrompt is the one tiny completion of a model-route preflight.
const tinyPrompt = "Reply with the single word: ok"

// routeCompletion is the command of each route's tiny completion: the signed-in
// client in print mode (docs/harness/libs/claude-code-cli.md, github-copilot-cli.md).
var routeCompletion = map[acceptance.Service][]string{
	acceptance.ServiceRouteClaude:  {"claude", "-p", tinyPrompt, "--no-session-persistence"},
	acceptance.ServiceRouteCopilot: {"copilot", "-p", tinyPrompt},
}

// chromeNames are the names Chrome for Testing or an installed Chrome goes by on PATH
// (src/harness/internal/testkit/browser runnerNames); DSH_BROWSER names it first.
var chromeNames = []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser", "chrome"}

// chromeMinMajor is the browser preflight's version floor, browser.MinMajor of
// src/harness/internal/testkit/browser (TestS32ChromeFloorIsTheBrowserFloor binds
// them): the internal package cannot be imported from this module, so the S32
// chromium check repeats its version and headless-start checks.
const chromeMinMajor = 150

// chromeStartTimeout bounds the headless start, as browser.StartTimeout does.
const chromeStartTimeout = 10 * time.Second

// proxyTimeout bounds the logging proxy's answer to one CONNECT.
const proxyTimeout = 5 * time.Second

// chromeVersion finds a dotted version in --version output or a file name.
var chromeVersion = regexp.MustCompile(`\b(\d+)(?:\.\d+){1,3}\b`)

// s32Probe checks the services of DH-S-32 rows on a host: its system, files,
// environment, PATH, commands and network. Nothing it prints holds a completion's
// text, a page or a credential.
type s32Probe struct {
	goos     string
	readFile func(string) ([]byte, error)
	readDir  func(string) ([]os.DirEntry, error)
	getenv   func(string) string
	lookPath func(string) (string, error)
	run      acceptance.CommandRunner
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
}

// hostServiceProbe is s32Probe on this host: the route completions and the browser
// run with the credential variables removed, so they use the signed-in session
// (probeEnv).
func hostServiceProbe(ctx context.Context, s acceptance.Service) error {
	return hostS32Probe().check(ctx, s)
}

// hostServiceIdentify is hostServiceProbe that also returns what the check found:
// the Chrome's path and version for chromium, "" for any other service.
func hostServiceIdentify(ctx context.Context, s acceptance.Service) (string, error) {
	return hostS32Probe().identify(ctx, s)
}

// hostS32Probe is s32Probe on this host.
func hostS32Probe() s32Probe {
	var d net.Dialer
	return s32Probe{
		goos: runtime.GOOS, readFile: os.ReadFile, readDir: os.ReadDir, getenv: os.Getenv,
		lookPath: exec.LookPath, run: execRunner(probeEnv(os.Environ())), dial: d.DialContext,
	}
}

// identify is check of service s that also returns what it found: the Chrome's
// path and version for chromium, "" for any other service.
func (h s32Probe) identify(ctx context.Context, s acceptance.Service) (string, error) {
	if s == acceptance.ServiceChromium {
		return h.chromiumIdentity(ctx)
	}
	return "", h.check(ctx, s)
}

// check is the preflight of service s.
func (h s32Probe) check(ctx context.Context, s acceptance.Service) error {
	switch s {
	case acceptance.ServiceLinuxWSL:
		if h.goos != "linux" {
			return fmt.Errorf("this host is %s, not Linux under WSL", h.goos)
		}
		v, _ := h.readFile("/proc/version")
		if h.getenv("WSL_DISTRO_NAME") == "" && !strings.Contains(strings.ToLower(string(v)), "microsoft") {
			return errors.New("this Linux host is not WSL (no WSL_DISTRO_NAME, /proc/version names no Microsoft kernel)")
		}
		return nil
	case acceptance.ServiceWindowsHost:
		if h.goos != "windows" {
			return fmt.Errorf("this host is %s, not Windows", h.goos)
		}
		return nil
	case acceptance.ServiceRouteClaude, acceptance.ServiceRouteCopilot:
		cmd := routeCompletion[s]
		out, code, err := h.run(ctx, cmd[0], cmd[1:]...)
		switch {
		case err != nil:
			return fmt.Errorf("%s -p (one tiny completion): %v", cmd[0], err)
		case code != 0:
			return fmt.Errorf("%s -p (one tiny completion) exited %d", cmd[0], code)
		case strings.TrimSpace(string(out)) == "":
			return fmt.Errorf("%s -p (one tiny completion) returned no text", cmd[0])
		}
		return nil
	case acceptance.ServiceChromium:
		return h.chromium(ctx)
	case acceptance.ServiceLoggingProxy:
		return h.loggingProxy(ctx)
	case acceptance.ServiceSystemProxy:
		return h.systemProxy(ctx)
	}
	return fmt.Errorf("no %s preflight is defined", s)
}

// chromium is the E5 browser preflight, as browser.Preflight does it: the binary
// (DSH_BROWSER, else a Chrome on PATH), its major version at least chromeMinMajor,
// and a headless start on a throwaway profile that loads about:blank within
// chromeStartTimeout. Any executable that is not such a browser fails.
func (h s32Probe) chromium(ctx context.Context) error {
	_, err := h.chromiumIdentity(ctx)
	return err
}

// chromiumIdentity is the chromium preflight that also returns the browser it
// passed on, "<path> (version <version>)", for the record.
func (h s32Probe) chromiumIdentity(ctx context.Context) (string, error) {
	names := chromeNames
	if v := strings.TrimSpace(h.getenv("DSH_BROWSER")); v != "" {
		names = []string{v}
	}
	path := ""
	for _, n := range names {
		if p, err := h.lookPath(n); err == nil {
			path = p
			break
		}
	}
	if path == "" {
		return "", fmt.Errorf("no Chrome (E5): DSH_BROWSER is unset or not found, and none of %s is on PATH", strings.Join(names, ", "))
	}
	version := ""
	if out, code, err := h.run(ctx, path, "--version"); err == nil && code == 0 {
		version = chromeVersion.FindString(string(out))
	}
	if version == "" && h.goos == "windows" {
		// chrome.exe prints no --version; its version names a directory or manifest beside it.
		entries, _ := h.readDir(filepath.Dir(path))
		for _, e := range entries {
			if v := chromeVersion.FindString(e.Name()); v != "" && strings.Count(v, ".") == 3 {
				version = v
			}
		}
	}
	if version == "" {
		return "", fmt.Errorf("%s: no browser version (--version printed none); it is not Chrome", path)
	}
	major, _ := strconv.Atoi(strings.SplitN(version, ".", 2)[0])
	if major < chromeMinMajor {
		return "", fmt.Errorf("%s is version %s; the floor is major %d", path, version, chromeMinMajor)
	}
	profile, err := os.MkdirTemp("", "dsh-s32-chrome-")
	if err != nil {
		return "", fmt.Errorf("the headless start's profile: %w", err)
	}
	defer os.RemoveAll(profile)
	sctx, cancel := context.WithTimeout(ctx, chromeStartTimeout)
	defer cancel()
	out, code, err := h.run(sctx, path, "--headless=new", "--no-first-run", "--disable-gpu", "--user-data-dir="+profile, "--dump-dom", "about:blank")
	switch {
	case sctx.Err() != nil:
		return "", fmt.Errorf("%s (version %s) did not start headless within %s", path, version, chromeStartTimeout)
	case err != nil:
		return "", fmt.Errorf("%s (version %s) did not start headless: %v", path, version, err)
	case code != 0:
		return "", fmt.Errorf("%s (version %s) did not start headless: exit %d", path, version, code)
	case !strings.Contains(strings.ToLower(string(out)), "<html"):
		return "", fmt.Errorf("%s (version %s) started but loaded no page (--dump-dom about:blank printed no <html>)", path, version)
	}
	return fmt.Sprintf("%s (version %s)", path, version), nil
}

// loggingProxy is the UTIL-4 preflight of the logging proxy named by
// DSH_TLS_PROXY_URL (e2e-scenarios.md Phase 8, pre-test bootstrap step 4): the URL
// is an http or https proxy URL, the proxy answers one CONNECT with an HTTP status
// line within proxyTimeout, and DSH_EXTRA_CA_CERTS, when set, holds a certificate.
func (h s32Probe) loggingProxy(ctx context.Context) error {
	u, addr, err := loggingProxyAddr(h.getenv("DSH_TLS_PROXY_URL"))
	if err != nil {
		return err
	}
	roots, err := proxyRoots(h.getenv("DSH_EXTRA_CA_CERTS"), h.readFile)
	if err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(ctx, proxyTimeout)
	defer cancel()
	conn, err := h.dial(dctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("the logging proxy %s does not accept a connection: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(proxyTimeout))
	if u.Scheme == "https" {
		tc := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), RootCAs: roots, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(dctx); err != nil {
			return fmt.Errorf("the logging proxy %s failed its verified TLS handshake: %v", addr, err)
		}
		conn = tc
	}
	if _, err := io.WriteString(conn, "CONNECT 127.0.0.1:9 HTTP/1.1\r\nHost: 127.0.0.1:9\r\n\r\n"); err != nil {
		return fmt.Errorf("the logging proxy %s: %v", addr, err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if !strings.HasPrefix(line, "HTTP/1.") {
		return fmt.Errorf("the logging proxy %s answered no HTTP status line to CONNECT (%v)", addr, err)
	}
	return nil
}

// loggingProxyAddr is the proxy URL DSH_TLS_PROXY_URL holds (raw) and its host:port;
// its errors never repeat the URL, which may hold credentials.
func loggingProxyAddr(raw string) (*url.URL, string, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, "", errors.New("DSH_TLS_PROXY_URL is unset: no logging proxy is named")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, "", errors.New("DSH_TLS_PROXY_URL is not an http(s)://host[:port] proxy URL")
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u, net.JoinHostPort(u.Hostname(), port), nil
}

// winINETKey is the per-user WinINET settings key: the proxy of the Windows
// network settings (docs/harness DH-D-UTIL-9, implementation-plan step 23.15).
const winINETKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// proxyEnvNames are the proxy and bypass variables a launch reads before or with
// the system settings (src/harness/internal/util/egress resolve: NO_PROXY=* sends
// every request direct); DH-E-UTIL-4's first leg needs every one unset.
var proxyEnvNames = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"}

// systemProxy is the DH-E-UTIL-4 Windows precondition (e2e-scenarios.md Phase 8):
// the proxy is set only in the system settings, as egress.ParseWinINET reads them.
// It reads WinINET with reg query: ProxyEnable is 1, no PAC address
// (AutoConfigURL) is set, the https address of ProxyServer (winINETServer) is the
// logging proxy that DSH_TLS_PROXY_URL names, and ProxyOverride bypasses loopback
// and <local> alone (winINETBypassSafe), so no model host can go direct; and no
// proxy or bypass variable is in the environment.
func (h s32Probe) systemProxy(ctx context.Context) error {
	if h.goos != "windows" {
		return fmt.Errorf("this host is %s: the system-settings proxy is read from WinINET on Windows", h.goos)
	}
	var set []string
	for _, n := range proxyEnvNames {
		if strings.TrimSpace(h.getenv(n)) != "" && !slices.Contains(set, strings.ToUpper(n)) {
			set = append(set, strings.ToUpper(n))
		}
	}
	if len(set) > 0 {
		return fmt.Errorf("%s set in the environment: the proxy must be set only in the system settings", strings.Join(set, ", "))
	}
	_, want, err := loggingProxyAddr(h.getenv("DSH_TLS_PROXY_URL"))
	if err != nil {
		return err
	}
	out, code, err := h.run(ctx, "reg", "query", winINETKey)
	switch {
	case err != nil:
		return fmt.Errorf("reg query %s: %v", winINETKey, err)
	case code != 0:
		return fmt.Errorf("reg query %s exited %d", winINETKey, code)
	}
	v := regValues(string(out))
	if enable := v["proxyenable"]; enable != "0x1" {
		return fmt.Errorf("WinINET ProxyEnable is %q, not 0x1: no proxy is set in the system settings", enable)
	}
	if v["autoconfigurl"] != "" {
		return errors.New("WinINET AutoConfigURL (a PAC address) is set: the first leg needs the proxy as ProxyServer alone")
	}
	server, err := winINETServer(v["proxyserver"])
	if err != nil {
		return err
	}
	if !strings.EqualFold(server, want) {
		return fmt.Errorf("WinINET ProxyServer %s is not the logging proxy %s that DSH_TLS_PROXY_URL names", server, want)
	}
	for _, b := range strings.Split(v["proxyoverride"], ";") {
		if b = strings.TrimSpace(b); b != "" && !winINETBypassSafe(b) {
			return fmt.Errorf("WinINET ProxyOverride bypasses %q: only loopback and <local> may go direct, or a model request can miss the logging proxy", b)
		}
	}
	return nil
}

// winINETBypassSafe reports whether a ProxyOverride entry can only match loopback
// or dotless names (<local>, which egress does not translate and so proxies),
// never a model API host.
func winINETBypassSafe(b string) bool {
	switch strings.ToLower(b) {
	case "<local>", "localhost", "127.0.0.1", "::1", "[::1]", "127.*", "127.*.*.*":
		return true
	}
	return false
}

// regValues are the values of reg query output ("    Name    REG_TYPE    data"),
// by lower-case name.
func regValues(out string) map[string]string {
	v := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && strings.HasPrefix(f[1], "REG_") {
			v[strings.ToLower(f[0])] = strings.Join(f[2:], " ")
		}
	}
	return v
}

// winINETServer is the address an https request uses under ProxyServer, as
// egress.ParseWinINET reads it: the plain value, or the https= entry of a
// per-protocol list, without a scheme prefix. In a per-protocol list a scheme
// without an entry goes direct, so a list with no (or an empty) https= entry
// sends the model's https request past the proxy and fails; it never falls back
// to the http= entry (egress ReasonSystemProxyHTTPOnly). The result is host:port
// like loggingProxyAddr's: a portless address takes its scheme's default port,
// 80 without a scheme (egress reads a bare value as http://).
func winINETServer(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("WinINET ProxyServer is empty: no proxy address is set in the system settings")
	}
	if strings.Contains(value, "=") {
		entries := map[string]string{}
		for _, e := range strings.Split(value, ";") {
			if k, a, ok := strings.Cut(strings.TrimSpace(e), "="); ok {
				entries[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(a)
			}
		}
		if value = entries["https"]; value == "" {
			return "", errors.New("WinINET ProxyServer has no https= entry: https goes direct, past the logging proxy (the product does not send https through an http-only system proxy)")
		}
	}
	port := "80"
	for scheme, def := range map[string]string{"http://": "80", "https://": "443"} {
		if len(value) >= len(scheme) && strings.EqualFold(value[:len(scheme)], scheme) {
			value, port = value[len(scheme):], def
			break
		}
	}
	value = strings.TrimSuffix(value, "/")
	if host, p, err := net.SplitHostPort(value); err == nil {
		return net.JoinHostPort(host, p), nil
	}
	return net.JoinHostPort(strings.TrimSuffix(strings.TrimPrefix(value, "["), "]"), port), nil
}

// proxyRoots is the trust of an https logging proxy: the system roots plus the
// certificates of DSH_EXTRA_CA_CERTS, the CA the proxy's certificate chains to.
// A CA file holding no parsable certificate fails; verification is never disabled.
func proxyRoots(ca string, readFile func(string) ([]byte, error)) (*x509.CertPool, error) {
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	if ca = strings.TrimSpace(ca); ca != "" {
		data, err := readFile(ca)
		extra := x509.NewCertPool()
		if err != nil || !extra.AppendCertsFromPEM(data) {
			return nil, fmt.Errorf("DSH_EXTRA_CA_CERTS %s holds no PEM certificate", ca)
		}
		roots.AppendCertsFromPEM(data)
	}
	return roots, nil
}
