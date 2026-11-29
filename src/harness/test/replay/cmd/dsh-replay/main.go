//go:build replay

// Command dsh-replay is the front of the replay layer (DH-D-UTIL-7, K7 of
// harness:DSH-M2-GAPS): it records a scenario directory over the signed-in
// Claude Code route, replays a recorded one keyless against its oracles, or
// refreshes those oracles from a keyless replay.
//
//	dsh-replay record  --bin B --scenario S --home H --workspace W [--route R] [--model M] [--program P]
//	dsh-replay replay  --bin B --scenario S --home H --workspace W
//	dsh-replay refresh --bin B --scenario S --home H --workspace W
//
// The scenario runner's canonical templates are pinned here and in
// TestTemplatesRunTheFront:
//
//	DSH_SCENARIO_TOOLCHAIN1_RECORD = dsh-replay record --bin {bin} --scenario {scenario} --home {home} --workspace {workspace} --route {route} --model {model}
//	DSH_SCENARIO_TOOLCHAIN1_REPLAY = dsh-replay replay --bin {bin} --scenario {scenario} --home {home} --workspace {workspace}
//
// record copies the scenario to a temporary sibling directory and its
// workspace/ to W, runs `B --home H --layer L headless --json <input>` in W,
// where L inserts the release llm.claude-code item ({program: P, models: [M]};
// an empty P runs `claude` from PATH) and selects route R and model M (the
// manifest's when unset), and exports and normalises the session into
// session.jsonl. It then replays that recording keyless to write
// log.expected.jsonl and requests.expected/. When the scenario has
// workspace.expected/, the live and the replayed workspaces must equal it. Only
// after every comparison passes does the copy replace S; a failure leaves S as
// it was.
//
// replay runs the recording keyless (every model key blanked) through `B
// headless --replay S` and compares the log, the requests and the workspace with
// the oracles; refresh rewrites the oracles and the recording from such a run.
// Such a run fails closed: it exits non-zero, and nothing is written, when
// llm.replay does not serve the manifest's route (no input reaches a live
// route), when recorded replies are left unplayed (replay/unconsumed) or when
// the workspace differs from workspace.expected/. Each run of B is bounded with
// its whole process tree (world/subprocess).
//
// A run prints `<name> executed`, or `<name> skipped (<reason>)` for a scenario
// whose os excludes the host, and exits 0; a failed scenario exits 1 and a usage
// error 2.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	llmreplay "github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fixture"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Exit statuses.
const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

// providerCredentials are blanked in a keyless run even when the host does not
// set them (as test/replay's keylessEnv does).
var providerCredentials = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	"OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN",
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// opts are the verb and flags of one run.
type opts struct {
	verb                                                  string
	bin, scenario, home, workspace, route, model, program string
}

// parse reads the verb and flags of args.
func parse(args []string, stderr io.Writer) (opts, error) {
	var o opts
	if len(args) == 0 || !slices.Contains([]string{"record", "replay", "refresh"}, args[0]) {
		return o, errors.New("usage: dsh-replay record|replay|refresh --bin B --scenario S --home H --workspace W [--route R] [--model M] [--program P]")
	}
	o.verb = args[0]
	fs := flag.NewFlagSet("dsh-replay "+o.verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.bin, "bin", "", "the dsh binary")
	fs.StringVar(&o.scenario, "scenario", "", "the scenario directory")
	fs.StringVar(&o.home, "home", "", "the dsh home of the run")
	fs.StringVar(&o.workspace, "workspace", "", "the workspace the run edits (absent or empty)")
	fs.StringVar(&o.route, "route", "", "record: the route (default: the manifest's)")
	fs.StringVar(&o.model, "model", "", "record: the model (default: the manifest's)")
	fs.StringVar(&o.program, "program", "", "record: the Claude Code client (default: claude from PATH)")
	if err := fs.Parse(args[1:]); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	for _, f := range []struct{ name, v string }{{"--bin", o.bin}, {"--scenario", o.scenario}, {"--home", o.home}, {"--workspace", o.workspace}} {
		if f.v == "" {
			return o, fmt.Errorf("%s is required", f.name)
		}
	}
	if o.verb != "record" && (o.route != "" || o.model != "" || o.program != "") {
		return o, errors.New("--route, --model and --program are record flags")
	}
	for _, p := range []*string{&o.bin, &o.scenario, &o.home, &o.workspace} {
		abs, err := filepath.Abs(*p)
		if err != nil {
			return o, err
		}
		*p = abs
	}
	return o, nil
}

// run is the command on args, returning its exit status.
func run(args []string, stdout, stderr io.Writer) int {
	o, err := parse(args, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "dsh-replay:", err)
		return exitUsage
	}
	m, err := llmreplay.ReadScenario(o.scenario)
	if err != nil {
		fmt.Fprintln(stderr, "dsh-replay:", err)
		return exitUsage
	}
	name := filepath.Base(o.scenario)
	if !m.RunsOn(runtime.GOOS) {
		fmt.Fprintf(stdout, "%s skipped (the scenario does not run on %s)\n", name, runtime.GOOS)
		return exitOK
	}
	switch o.verb {
	case "record":
		err = record(o, m)
	case "replay":
		err = check(o, m)
	case "refresh":
		err = refresh(o, m)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s failed: %v\n", name, err)
		return exitFailed
	}
	fmt.Fprintf(stdout, "%s executed\n", name)
	return exitOK
}

// outcome is one keyless replay's normalised log and requests and its workspace.
type outcome struct {
	log       []byte
	requests  map[string][]byte
	workspace string
}

// record is the record verb.
func record(o opts, m llmreplay.Scenario) error {
	if o.route == "" {
		o.route = m.Route
	}
	if o.model == "" {
		o.model = m.Model
	}
	stage, err := os.MkdirTemp(filepath.Dir(o.scenario), "."+filepath.Base(o.scenario)+"-record-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := llmreplay.CopyTree(o.scenario, stage); err != nil {
		return err
	}
	if o.route != m.Route || o.model != m.Model {
		m.Route, m.Model = o.route, o.model
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(stage, "scenario.json"), append(b, '\n'), 0o600); err != nil {
			return err
		}
	}
	if err := freshWorkspace(o.scenario, o.workspace); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "dsh-replay-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	entry := map[string]any{"models": []string{o.model}}
	if o.program != "" {
		entry["program"] = o.program
	}
	layer, err := writeLayer(scratch, []any{
		map[string]any{"insert": []any{
			map[string]any{"id": "claude", "name": "llm.claude-code", "config": entry},
			map[string]any{"id": "human.secrets", "name": "human.secrets"},
		}},
		map[string]any{"id": "cli.headless", "name": "cli.headless", "merge": map[string]any{"route": o.route, "model": o.model}},
	})
	if err != nil {
		return err
	}
	if err := home.Ensure(home.New(o.home)); err != nil {
		return err
	}
	session, err := headless(o.bin, o.workspace, os.Environ(), "--home", o.home, "--layer", layer, "headless", "--json", m.Input)
	if err != nil {
		return fmt.Errorf("recording: %w", err)
	}
	log, err := export(o.home, session)
	if err != nil {
		return err
	}
	n := &fixture.Normalizer{Paths: map[string]string{o.home: "home", o.workspace: "workspace", o.scenario: "scenario", scratch: "layer"}}
	if err := os.WriteFile(filepath.Join(stage, "session.jsonl"), n.Normalize(log), 0o600); err != nil {
		return err
	}
	if err := compareExpected(o.scenario, o.workspace); err != nil {
		return fmt.Errorf("recorded workspace: %w", err)
	}
	out, err := play(o.bin, stage, filepath.Join(scratch, "home"), filepath.Join(scratch, "workspace"), "replay", m)
	if err != nil {
		return fmt.Errorf("replaying the recording: %w", err)
	}
	if err := compareExpected(o.scenario, out.workspace); err != nil {
		return fmt.Errorf("replayed workspace: %w", err)
	}
	if err := writeOracles(stage, out, false); err != nil {
		return err
	}
	return publish(stage, o.scenario)
}

// check is the replay verb: a keyless run compared with the oracles.
func check(o opts, m llmreplay.Scenario) error {
	out, err := play(o.bin, o.scenario, o.home, o.workspace, "replay", m)
	if err != nil {
		return err
	}
	var errs []error
	want, err := os.ReadFile(filepath.Join(o.scenario, "log.expected.jsonl"))
	if err != nil {
		return err
	}
	if d := fixture.Diff("log.expected.jsonl", out.log, want); d != "" {
		errs = append(errs, errors.New(d))
	}
	wantReqs, err := fixture.Tree(filepath.Join(o.scenario, "requests.expected"))
	if err != nil {
		return err
	}
	for _, name := range union(out.requests, wantReqs) {
		if d := fixture.Diff("requests.expected/"+name, out.requests[name], wantReqs[name]); d != "" {
			errs = append(errs, errors.New(d))
		}
	}
	if err := compareExpected(o.scenario, out.workspace); err != nil {
		errs = append(errs, fmt.Errorf("workspace: %w", err))
	}
	return errors.Join(errs...)
}

// refresh is the refresh verb: the recording and oracles rewritten from a
// keyless run.
func refresh(o opts, m llmreplay.Scenario) error {
	out, err := play(o.bin, o.scenario, o.home, o.workspace, "refresh", m)
	if err != nil {
		return err
	}
	return writeOracles(o.scenario, out, true)
}

// play replays the recording at dir keyless with bin, the home at root and the
// workspace at ws, in llm.replay's mode, through `bin --home root headless
// --json --replay dir --replay-mode mode --replay-requests R --replay-workspace
// ws`: the run fails closed unless llm.replay serves the manifest's route, so no
// input reaches a live route, and fails with replay/unconsumed when it leaves
// recorded replies unplayed (INV-G4); either failure exits non-zero and play
// returns it before anything is written.
func play(bin, dir, root, ws, mode string, m llmreplay.Scenario) (outcome, error) {
	if err := home.Ensure(home.New(root)); err != nil {
		return outcome{}, err
	}
	if entries, err := os.ReadDir(ws); err == nil && len(entries) > 0 {
		return outcome{}, fmt.Errorf("the workspace %s is not empty", ws)
	}
	if err := os.MkdirAll(ws, 0o700); err != nil {
		return outcome{}, err
	}
	scratch, err := os.MkdirTemp("", "dsh-replay-")
	if err != nil {
		return outcome{}, err
	}
	defer os.RemoveAll(scratch)
	reqs := filepath.Join(scratch, "requests")
	if err := os.Mkdir(reqs, 0o700); err != nil {
		return outcome{}, err
	}
	env := append(os.Environ(), keylessEnv(os.Environ())...)
	session, err := headless(bin, ws, env, "--home", root, "headless", "--json",
		"--replay", dir, "--replay-mode", mode, "--replay-requests", reqs, "--replay-workspace", ws)
	if err != nil {
		return outcome{}, err
	}
	log, err := export(root, session)
	if err != nil {
		return outcome{}, err
	}
	n := &fixture.Normalizer{Paths: map[string]string{root: "home", ws: "workspace", dir: "scenario", reqs: "requests", scratch: "layer"}}
	o := outcome{log: n.Normalize(log), requests: map[string][]byte{}, workspace: ws}
	files, err := fixture.Tree(reqs)
	if err != nil {
		return outcome{}, err
	}
	// Identity tokens are assigned in first-seen order, so the requests are
	// normalised in NNN.json order.
	for _, name := range union(files, nil) {
		o.requests[name] = n.Normalize(files[name])
	}
	return o, nil
}

// runWithin bounds one run of the binary.
var runWithin = 5 * time.Minute

// headless runs bin with args in dir with env and returns the session of its
// final run/result line. The run's whole process tree is owned and bounded
// (world/subprocess): at runWithin, or once bin exits, every descendant is
// stopped, so one holding an output stream open cannot keep the call waiting.
func headless(bin, dir string, env []string, args ...string) (string, error) {
	res, err := subprocess.Run(context.Background(), subprocess.Spec{
		Argv:   append([]string{bin}, args...),
		Dir:    dir,
		Env:    subprocess.Env(env),
		Batch:  subprocess.AllowChecked,
		Launch: sandbox.Trusted("dsh-replay runs the dsh binary under test"),
	}, subprocess.RunOptions{Timeout: runWithin})
	stdout, stderr := string(res.Stdout.Bytes), string(res.Stderr.Bytes)
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit status %d", res.ExitCode)
	}
	if err != nil {
		return "", fmt.Errorf("%s headless: %w\nstdout:\n%s\nstderr:\n%s", filepath.Base(bin), err, stdout, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	var out struct{ Type, Session string }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &out); err != nil || out.Type != "run/result" || out.Session == "" {
		return "", fmt.Errorf("the last stdout line is not a run/result (%v):\n%s", err, stdout)
	}
	return out.Session, nil
}

// export is the session's log in the home at root.
func export(root, session string) ([]byte, error) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, home.New(root).DB())
	if err != nil {
		return nil, err
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, session, sqlite.ExportOptions{})
	return log.Bytes(), errors.Join(err, st.Close(ctx))
}

// writeLayer writes the layer entries into dir as JSON, which is YAML.
func writeLayer(dir string, entries []any) (string, error) {
	b, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "layer.yml")
	return p, os.WriteFile(p, b, 0o600)
}

// freshWorkspace copies the scenario's workspace/ to ws, which must be absent or
// empty.
func freshWorkspace(scenario, ws string) error {
	if entries, err := os.ReadDir(ws); err == nil && len(entries) > 0 {
		return fmt.Errorf("the workspace %s is not empty", ws)
	}
	return llmreplay.CopyTree(filepath.Join(scenario, "workspace"), ws)
}

// compareExpected compares ws with the scenario's workspace.expected/, when it
// has one.
func compareExpected(scenario, ws string) error {
	want := filepath.Join(scenario, "workspace.expected")
	if _, err := os.Stat(want); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return llmreplay.CompareTrees(ws, want)
}

// writeOracles writes log.expected.jsonl and requests.expected/ into dir, and
// session.jsonl too when withSession (refresh).
func writeOracles(dir string, o outcome, withSession bool) error {
	names := []string{"log.expected.jsonl"}
	if withSession {
		names = append(names, "session.jsonl")
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), o.log, 0o600); err != nil {
			return err
		}
	}
	reqs := filepath.Join(dir, "requests.expected")
	if err := os.RemoveAll(reqs); err != nil {
		return err
	}
	if err := os.MkdirAll(reqs, 0o700); err != nil {
		return err
	}
	for name, b := range o.requests {
		if err := os.WriteFile(filepath.Join(reqs, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// publish replaces dst with stage, restoring dst when the swap fails.
func publish(stage, dst string) error {
	old := stage + ".old"
	if err := os.Rename(dst, old); err != nil {
		return err
	}
	if err := os.Rename(stage, dst); err != nil {
		return errors.Join(err, os.Rename(old, dst))
	}
	return os.RemoveAll(old)
}

// keylessEnv blanks every provider credential and every credential-shaped host
// variable (subprocess.DefaultDeny); appended after host, its entries win.
func keylessEnv(host []string) []string {
	kept := subprocess.BuildEnv(host, subprocess.EnvOptions{})
	out := make([]string, 0, len(providerCredentials))
	for _, name := range providerCredentials {
		out = append(out, name+"=")
	}
	for _, kv := range host {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" || strings.HasPrefix(strings.ToUpper(name), subprocess.HarnessPrefix) || kept.Has(name) {
			continue
		}
		out = append(out, name+"=")
	}
	return out
}

// union is the sorted names of a and b.
func union(a, b map[string][]byte) []string {
	var out []string
	for _, m := range []map[string][]byte{a, b} {
		for k := range m {
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	slices.Sort(out)
	return out
}
