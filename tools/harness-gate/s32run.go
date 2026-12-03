package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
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
//     and the D-3 owner key, read from the tester's shell alone. Each row's line is
//     recorded; a row whose preflight failed is "fail (preflight: <service>)".
//   - scenarios: the rows that passed their preflight, under DSH_REQUIRE_SCENARIOS
//     (PreflightWith, runPlan). A row that failed its preflight never runs and fails
//     the run, so the stage stays open.
//
// After the record is written, whatever its exit, the secret scan
// (acceptance.CheckSecrets) reads it and every --log: a known key, session token or
// call token value, or a token-shaped string, fails the run naming file and line
// (M4-C-4, SP-11).

// s32Stage is the stage the acceptance runner runs.
const s32Stage = "DH-S-32"

// s32Deps are what the runner reads from the host; tests replace them.
type s32Deps struct {
	lookup acceptance.EnvLookup
	probe  acceptance.ServiceProbe
	run    func(ctx context.Context, c *Config, w io.Writer, ids []string) error
}

// s32Host is the runner on this host: the tester's shell, the real service probes,
// and the scenario tests of the ready rows.
var s32Host = s32Deps{lookup: os.LookupEnv, probe: hostServiceProbe, run: runS32Scenarios}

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
	var story, stage, lane, route, ids, runID, evidence string
	var logs multiFlag
	root, ok := subcommandFlags("acceptance", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&story, "story", m4Story, "the story; only "+m4Story)
		f.StringVar(&stage, "stage", s32Stage, "the acceptance stage; only "+s32Stage)
		f.StringVar(&lane, "lane", "", "the lane whose rows run: "+strings.Join(acceptance.Lanes, " or "))
		f.StringVar(&route, "route", "claude-code", "the signed-in model route: claude-code or copilot")
		f.StringVar(&ids, "scenario", "", "comma-separated DH-S-32 rows (default: every row of the lane)")
		f.Var(&logs, "log", "a log of the run the secret scan also reads (repeatable)")
		f.StringVar(&runID, "run", "", "the acceptance run ID; names the record artifacts/harness/DH-S-32-<run>.txt when --evidence is not given")
		f.StringVar(&evidence, "evidence", "", "the evidence record to write")
	})
	if !ok {
		return 2
	}
	r, err := acceptance.ParseRoute(route)
	if err == nil && (strings.TrimSpace(story) != m4Story || strings.TrimSpace(stage) != s32Stage) {
		err = fmt.Errorf("--story %q --stage %q: the acceptance runner runs %s %s only", story, stage, m4Story, s32Stage)
	}
	var rows []acceptance.AcceptanceRow
	if err == nil {
		rows, err = acceptance.SelectS32(lane, acceptance.SplitRequired(ids))
	}
	if err == nil && evidence == "" {
		if runID = strings.TrimSpace(runID); runID == "" || strings.ContainsAny(runID, `/\`) {
			err = errors.New("--evidence or --run (a plain ID) is required: an acceptance run is recorded")
		} else {
			evidence = filepath.Join(root, "artifacts", "harness", s32Stage+"-"+runID+".txt")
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
	return cfg.runS32(ctx, evidence, commit, record, lane, r, rows, logs, s32Host, stdout, stderr)
}

// runS32 writes the evidence record of the run and then scans it and logs for
// secrets, whatever the record's exit.
func (c *Config) runS32(ctx context.Context, evidence, commit string, record []string, lane string, route acceptance.Route, rows []acceptance.AcceptanceRow, logs []string, d s32Deps, stdout, stderr io.Writer) int {
	gates := func(c *Config) []Gate { return c.S32Gates(lane, route, rows, d) }
	code := c.RunEvidence(ctx, evidence, commit, record, gates, stdout, stderr)
	paths := slices.Concat([]string{evidence}, logs)
	if err := acceptance.CheckSecrets(paths, s32Secrets(d.lookup)); err != nil {
		fmt.Fprintf(stdout, "harness-gate acceptance: secret scan FAILED: %v\n", err)
		return max(code, 1)
	}
	fmt.Fprintf(stdout, "harness-gate acceptance: secret scan passed: %s\n", strings.Join(paths, ", "))
	return code
}

// S32Gates are the entry, preflight and scenarios gates of a DH-S-32 run of rows.
func (c *Config) S32Gates(lane string, route acceptance.Route, rows []acceptance.AcceptanceRow, d s32Deps) []Gate {
	var ready []string
	var failed []acceptance.RowPreflight
	return []Gate{
		{Name: "entry", Title: "the impl.md entry line of " + s32Stage + " for a scored run, closure commits cited (D-1, M4-C-1)", Run: func(ctx context.Context, w io.Writer) error {
			if err := scoredEntry(c.Root, s32Stage, w); err != nil {
				return err
			}
			x, err := acceptance.ReadIndex(c.Root)
			if err != nil {
				return err
			}
			states, err := closure.ReadStageStates(c.Root, x, closure.StageEntryNeeds(s32Stage, ""))
			if err != nil {
				return err
			}
			for _, cite := range closure.ClosureCitations(s32Stage, states) {
				fmt.Fprintf(w, "entry: %s\n", cite)
			}
			return nil
		}},
		{Name: "preflight", Title: "the services and credential of every selected row, before any scenario (lane " + lane + ", route " + string(route) + ")", Run: func(ctx context.Context, w io.Writer) error {
			res, err := acceptance.PreflightRows(ctx, lane, route, rows, d.lookup, d.probe)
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
			}
			if len(ready) == 0 {
				return fmt.Errorf("no row passed its preflight; no scenario is started and %s stays open", s32Stage)
			}
			return nil
		}},
		{Name: "scenarios", Title: "the scenario tests of the rows that passed their preflight, under " + acceptance.RequireEnv, Run: func(ctx context.Context, w io.Writer) error {
			fmt.Fprintf(w, "scenarios: %s=%s\n", acceptance.RequireEnv, strings.Join(ready, ","))
			var errs []error
			if err := d.run(ctx, c, w, ready); err != nil {
				errs = append(errs, err)
			}
			for _, p := range failed {
				fmt.Fprintf(w, "row: %s: %s\n", p.Row.ID, p.Result())
				errs = append(errs, fmt.Errorf("%s: %s", p.Row.ID, p.Result()))
			}
			if len(failed) > 0 {
				errs = append(errs, fmt.Errorf("%d rows failed their preflight and did not run; %s stays open", len(failed), s32Stage))
			}
			return errors.Join(errs...)
		}},
	}
}

// runS32Scenarios runs the scenario tests of ids: PreflightWith checks the index,
// the authored tests, the built stages and the sign-ins, then runPlan runs them.
func runS32Scenarios(ctx context.Context, c *Config, w io.Writer, ids []string) error {
	x, scenarios, err := c.acceptance()
	if err != nil {
		return err
	}
	env := map[string]string{acceptance.RequireEnv: strings.Join(ids, ",")}
	plan, err := acceptance.PreflightWith(ctx, env, x, scenarios, signInProbe)
	for _, s := range plan.SignIns {
		fmt.Fprintf(w, "scenarios: %s\n", s)
	}
	if err != nil {
		return fmt.Errorf("no scenario is started:\n%w", err)
	}
	return c.runPlan(ctx, w, s32Stage, plan)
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

// hostServiceProbe is serviceProbe on this host: the route completions run with the
// credential variables removed, so they use the signed-in session (probeEnv).
func hostServiceProbe(ctx context.Context, s acceptance.Service) error {
	return serviceProbe(runtime.GOOS, os.ReadFile, os.Getenv, exec.LookPath, execRunner(probeEnv(os.Environ())))(ctx, s)
}

// serviceProbe checks one service of a DH-S-32 row on a host: goos, its files, its
// environment, PATH and a command runner. Nothing it prints holds a completion's text.
func serviceProbe(goos string, readFile func(string) ([]byte, error), getenv func(string) string, lookPath func(string) (string, error), run acceptance.CommandRunner) acceptance.ServiceProbe {
	return func(ctx context.Context, s acceptance.Service) error {
		switch s {
		case acceptance.ServiceLinuxWSL:
			if goos != "linux" {
				return fmt.Errorf("this host is %s, not Linux under WSL", goos)
			}
			v, _ := readFile("/proc/version")
			if getenv("WSL_DISTRO_NAME") == "" && !strings.Contains(strings.ToLower(string(v)), "microsoft") {
				return errors.New("this Linux host is not WSL (no WSL_DISTRO_NAME, /proc/version names no Microsoft kernel)")
			}
			return nil
		case acceptance.ServiceWindowsHost:
			if goos != "windows" {
				return fmt.Errorf("this host is %s, not Windows", goos)
			}
			return nil
		case acceptance.ServiceRouteClaude, acceptance.ServiceRouteCopilot:
			cmd := routeCompletion[s]
			out, code, err := run(ctx, cmd[0], cmd[1:]...)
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
			names := chromeNames
			if v := strings.TrimSpace(getenv("DSH_BROWSER")); v != "" {
				names = []string{v}
			}
			for _, n := range names {
				if _, err := lookPath(n); err == nil {
					return nil
				}
			}
			return fmt.Errorf("no Chrome (E5): DSH_BROWSER is unset or not found, and none of %s is on PATH", strings.Join(names, ", "))
		}
		return fmt.Errorf("no %s preflight runs on this host: the row is the owner's interactive check (e2e-scenarios.md Phase 8)", s)
	}
}
