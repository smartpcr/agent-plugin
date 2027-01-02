package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
)

// "harness-gate guarded --lane wsl|windows --stage DH-S-16 [--story s] --evidence FILE" is the
// guarded mode of the lane scripts (harness:DSH-M2 step 16.8, implementation-plan
// Stage 6.12; M2-C-1, M2-EN-6): one evidence record (Config.RunEvidence) of the
// clean checkout whose gates stop at the first failure:
//
//   - entry: harness-gate entry --story (default closure.DefaultStory), the
//     mandatory first step (M2-DEC-1, risk M2-R-04): no scenario runs before the
//     prior story is closed;
//   - require: harness-gate require --stage, the lane's selection (guarded.Select:
//     the Windows lane records DH-E-STORE-2 out of scope by impl.md 16.8), the
//     index checked against the scenario tests and every requirement built but
//     the stage itself (guarded.RequiresBuilt);
//   - inputs: every run-time input the planned scenarios read is set, a program
//     input resolves (service:git-and-editor), a signed-in route is signed in;
//   - build: dsh built once from this checkout, its SHA-256 recorded (DSH_BIN),
//     and the STORE scenario driver (dsh-scenario-driver, -tags testhook,e2e)
//     into a bin directory, its SHA-256 recorded beside it, with the committed
//     DH-E-FS-3 editor script (inputs/dsh-fs3-editor) installed there too;
//   - preflight: the M2 signed-in route preflight (guarded.PreflightTest) on each
//     client route a planned scenario names in guarded.RoutePreflight, one real
//     prompt against the built dsh; a route that does not answer starts no
//     scenario (harness:DSH-M3 Stage 2.11);
//   - scenarios: go test -tags scenario -count=1 -p 1 -v of the plan in the
//     scenario package with TMPDIR, TMP and TEMP on a scratch directory and PATH
//     starting with the driver's bin directory, so every
//     scratch home and workspace (t.TempDir) is under it; the scratch tree listed
//     before and after (the cleanup evidence), a skip or a planned test that did
//     not pass fails, and one Scenarios-table row per required ID is printed.
//
// "--batch 27.8|27.9|28.3" runs one guarded step of harness:DSH-M4 (implementation-plan
// Stages 3.5-3.6; guarded.Batches) and implies its --story and --stage: entry is the
// stage's impl.md entry line with the step (closure.CheckStageEntryAt), require
// plans the batch's scenarios only, inputs also checks a non-elevated token and
// the user's directories whose ACLs the scenarios gate lists before and after
// (27.9; a difference fails the run), 28.3 reaches the ssh scratch account and
// lists its home before and after (a difference fails the run), and the rows add
// each 27.8 scenario's macOS row as "not run (macos-return-stage)" (D-2).

// guardedTimeout bounds the scenario go test run: STORE-2 waits on a real model
// and FS-3 runs 2,000 edits.
const guardedTimeout = "90m"

// A harness:DSH-M5 batch (52.14) enters under rule D-M5-1: while DH-S-48 is open
// the run is a rehearsal and says so. An ID whose outside service nobody provided
// is recorded dropped (guarded.Batch.Provided), and each scenario must log the
// listings its batch names (guarded.Batch.Listings).

// runGuarded is "harness-gate guarded". It returns 2 on a usage or setup error (a
// dirty tree included), 1 when a gate fails and 0 when every planned scenario
// passed.
func runGuarded(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var laneFlag, stage, evidence, story, batchFlag string
	root, ok := subcommandFlags("guarded", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&laneFlag, "lane", "", "the lane running it: wsl or windows")
		f.StringVar(&stage, "stage", "", "the build stage whose guarded scenarios run (default DH-S-16, or the batch's stage)")
		f.StringVar(&evidence, "evidence", "", "the evidence record to write (required)")
		f.StringVar(&story, "story", "", "the story whose entry condition is checked first (default "+closure.DefaultStory+", or the batch's story)")
		f.StringVar(&batchFlag, "batch", "", "harness:DSH-M4 and harness:DSH-M5: the guarded batch to run, one of "+guarded.Known())
	})
	if !ok {
		return 2
	}
	story, stage = strings.TrimSpace(story), strings.TrimSpace(stage)
	var batch *guarded.Batch
	if strings.TrimSpace(batchFlag) != "" {
		b, err := guarded.ParseBatch(batchFlag)
		if err != nil {
			fmt.Fprintf(stderr, "harness-gate guarded: --batch: %v\n", err)
			return 2
		}
		batch = &b
		story, stage = cmp.Or(story, b.Story), cmp.Or(stage, b.Stage)
	}
	story, stage = cmp.Or(story, closure.DefaultStory), cmp.Or(stage, "DH-S-16")
	lane, err := guarded.ParseLane(laneFlag)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate guarded: --lane: %v\n", err)
		return 2
	}
	if _, ok := acceptance.StageNumber(stage); !ok {
		fmt.Fprintf(stderr, "harness-gate guarded: --stage %q is not a stage ID (DH-S-n)\n", stage)
		return 2
	}
	if err := guardedScope(story, stage, lane, batch); err != nil {
		fmt.Fprintf(stderr, "harness-gate guarded: %v\n", err)
		return 2
	}
	if evidence == "" {
		fmt.Fprintln(stderr, "harness-gate guarded: --evidence is required: a guarded run is recorded (impl.md sec. 7.3)")
		return 2
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate guarded: %v\n", err)
		return 2
	}
	if evidence, err = filepath.Abs(evidence); err != nil {
		fmt.Fprintf(stderr, "harness-gate guarded: %v\n", err)
		return 2
	}
	if batch != nil {
		if err := batch.RecordName(abs, evidence, lane); err != nil {
			fmt.Fprintf(stderr, "harness-gate guarded: --evidence: %v\n", err)
			return 2
		}
	}
	commit, err := CleanCommit(ctx, abs)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate guarded: --evidence: %v\n", err)
		return 2
	}
	cfg, err := NewConfig(abs)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate guarded: %v\n", err)
		return 2
	}
	scratch, err := os.MkdirTemp("", "harness-gate-guarded-")
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate guarded: %v\n", err)
		return 2
	}
	record := append([]string{"guarded"}, args...)
	run := &guardedRun{story: story, lane: lane, stage: stage, batch: batch, commit: commit, scratch: scratch, probe: signInProbe,
		record: citeRecord(abs, evidence)}
	var scan func(io.Writer) error
	if batch != nil && batch.SecretScan {
		scan = guardedSecretScan(evidence, os.LookupEnv)
	}
	code := cfg.runEvidence(ctx, evidence, commit, record, run.gates, scan, stdout, stderr)
	// A failed run keeps the scratch tree (TMPDIR, the homes a failing scenario
	// left and the built dsh) for inspection; only a passing run removes it.
	if code == 0 {
		if err := os.RemoveAll(scratch); err != nil {
			fmt.Fprintf(stderr, "harness-gate guarded: removing scratch %s: %v\n", scratch, err)
		}
		return code
	}
	fmt.Fprintf(stderr, "harness-gate guarded: scratch kept: %s\n", scratch)
	return code
}

// guardedSecretScan is a batch's final step when it handles real credentials:
// whatever the gates found, the record written so far is scanned for the known
// key and token values of lookup and for token-shaped strings (M4-C-4, SP-11),
// as the DH-S-32 runner scans its record.
func guardedSecretScan(evidence string, lookup acceptance.EnvLookup) func(io.Writer) error {
	return func(w io.Writer) error {
		if err := acceptance.CheckSecrets([]string{evidence}, s32Secrets(lookup)); err != nil {
			fmt.Fprintf(w, "secrets: FAILED (M4-C-4, SP-11): %v\n", err)
			return err
		}
		fmt.Fprintf(w, "secrets: passed: no key, session token or call token in %s\n", evidence)
		return nil
	}
}

// guardedScope checks that stage is a build stage of story, so the evidence is
// recorded against the right story, and that a batch, which harness:DSH-M4 needs,
// is the story's and stage's and runs on lane.
func guardedScope(story, stage string, lane guarded.Lane, batch *guarded.Batch) error {
	if story == m4Story {
		if batch == nil {
			return fmt.Errorf("a %s guarded run is one batch (--batch %s)", story, guarded.Known())
		}
		if e, ok := closure.M4StageEntries[stage]; !ok || e.Kind != closure.BuildStage {
			return fmt.Errorf("--stage %q is not a build stage of %s", stage, story)
		}
	} else {
		s, known := closure.Stories[story]
		if !known {
			return fmt.Errorf("unknown story %q", story)
		}
		if batch == nil && story == closure.M5Story {
			return fmt.Errorf("a %s guarded run is one batch (--batch %s)", story, guarded.Known())
		}
		if built, known := s.Built(stage); !known || !built {
			return fmt.Errorf("--stage %q is not a build stage of %s (%s)", stage, story, strings.Join(s.BuildStages, ", "))
		}
	}
	if batch == nil {
		return nil
	}
	if batch.Story != story || batch.Stage != stage {
		return fmt.Errorf("batch %s is step %s of %s %s, not of %s %s", batch.Name(), batch.Step, batch.Story, batch.Stage, story, stage)
	}
	if !batch.RunsOn(lane) {
		return fmt.Errorf("batch %s does not run on the %s lane (lanes %v)", batch.Name(), lane, batch.Lanes)
	}
	return nil
}

// guardedRun is the state one guarded run's gates share.
type guardedRun struct {
	story string // the story whose entry condition the entry gate checks
	lane  guarded.Lane
	stage string
	// batch is the harness:DSH-M4 guarded step run, nil for a stage run.
	batch   *guarded.Batch
	commit  string
	scratch string
	probe   acceptance.SignInProbe
	// whoami returns "whoami /groups" output and acl one directory's access-control
	// listing; nil runs the program (execWhoami, execACL).
	whoami func(ctx context.Context) (string, error)
	acl    func(ctx context.Context, dir string) (string, error)
	// aclDirs are the batch's ACLInput directories, read by the inputs gate.
	aclDirs []string
	// ssh runs one remote command on alias and returns its standard output; nil
	// runs OpenSSH (execSSH). sshHost is the batch's SSHHostInput alias, read by
	// the inputs gate.
	ssh     func(ctx context.Context, alias, remote string) (string, error)
	sshHost string
	// runClient runs a code host's client; nil runs the program (askClient).
	runClient func(ctx context.Context, name string, args ...string) error
	// runVersion answers with what a program prints, runIn runs one in an
	// environment of its own; nil runs the program (askVersion, askIn).
	runVersion func(ctx context.Context, name string, args ...string) (string, error)
	runIn      guarded.RunIn
	// checkProxy checks the recording proxy with the signed-in clients; nil is
	// guarded.RecordingProxy.
	checkProxy func(ctx context.Context, in func(string) (string, bool), clients []string) error
	// keychain stores, reads back, deletes and verifies gone one probe item in
	// the OS keychain; nil runs the product's backend (keychainPreflight).
	keychain func(ctx context.Context) error
	// goTest runs go with args in dir and env, its output teed to w, and
	// returns that output; nil is the Config's go (execGoTest).
	goTest func(ctx context.Context, c *Config, dir string, env, args []string, w io.Writer) (string, error)

	plan acceptance.Plan
	// kind is a harness:DSH-M5 run's kind, counted or rehearsal, set by the entry
	// gate: the Run kind cell of its rows.
	kind string
	// index is the acceptance index the require gate read: a harness:DSH-M3
	// run's rows take each ID's Evidence cell from its entry.
	index *acceptance.Index
	// record is the --evidence record as a stage record cites it (citeRecord):
	// the Artifacts cell of a harness:DSH-M3 run's rows, "" when no record is
	// written.
	record string
	out    []guarded.Excluded
	bin    string
	sum    string
	// driver is the built dsh-scenario-driver, in a bin directory of its own
	// that the scenario child's PATH starts with (the STORE templates name it
	// without a path).
	driver string
}

func (g *guardedRun) gates(c *Config) []Gate {
	return []Gate{
		{Name: "entry", Title: "harness-gate entry: the prior story is closed (M2-DEC-1)", Run: func(ctx context.Context, w io.Writer) error {
			if g.story == m4Story {
				return guardedM4Entry(c.Root, g.stage, g.batchStep(), w)
			}
			if g.story == closure.M5Story {
				var err error
				g.kind, err = guardedM5Entry(c.Root, g.stage, g.batchStep(), w)
				return err
			}
			return guardedEntry(c.Root, g.story, w)
		}},
		{Name: "require", Title: "harness-gate require --stage " + g.stage + ", the lane's selection and the index", Run: func(ctx context.Context, w io.Writer) error {
			return g.require(ctx, c, w)
		}},
		{Name: "inputs", Title: "every run-time input of the planned scenarios set, programs resolved, sign-ins checked", Run: func(ctx context.Context, w io.Writer) error {
			return g.inputs(ctx, c, w)
		}},
		{Name: "build", Title: "dsh built once from this checkout (DSH_BIN)", Run: func(ctx context.Context, w io.Writer) error {
			return g.build(ctx, c, w)
		}},
		{Name: "preflight", Title: "the signed-in route preflight answers a real prompt on each route a planned scenario needs", Run: func(ctx context.Context, w io.Writer) error {
			return g.preflight(ctx, c, w)
		}},
		{Name: "scenarios", Title: "go test -tags scenario of the plan on scratch homes; a skip or a planned test that did not pass fails", Run: func(ctx context.Context, w io.Writer) error {
			return g.scenarios(ctx, c, w)
		}},
	}
}

// guardedEntry is runEntry's check of story, as a gate. It needs only root, so it is
// the first gate and runs before any toolchain is used; a story with no entry
// condition is refused, never skipped.
func guardedEntry(root, story string, w io.Writer) error {
	e, ok := closure.Entries[story]
	if !ok {
		return fmt.Errorf("story %s has no entry condition", story)
	}
	in, err := closure.ReadEntryInputs(root, e)
	if err != nil {
		return err
	}
	if unmet := e.Check(in); len(unmet) > 0 {
		for _, u := range unmet {
			fmt.Fprintf(w, "entry: blocker: %s\n", u)
		}
		return fmt.Errorf("%s: %s is not closed (%s); no scenario may start, %d blockers: %s", e.Story, e.Prior, entryDecisions[e.Story], len(unmet), strings.Join(unmet, "; "))
	}
	fmt.Fprintf(w, "entry: %s: %s is closed: %s\n", e.Story, e.Prior, e.Summary())
	return nil
}

// guardedM4Entry is runM4Entry's check of stage and step, as a gate: the impl.md
// entry line of the stage, with the stages the step alone needs (27.8 also needs
// DH-S-21 and DH-S-24), over the records under root.
func guardedM4Entry(root, stage, step string, w io.Writer) error {
	refused, err := closure.CheckStageEntryAt(root, stage, false, step)
	if err != nil {
		return err
	}
	for _, r := range refused {
		fmt.Fprintf(w, "entry: blocker: %s\n", r)
	}
	if len(refused) > 0 {
		return fmt.Errorf("%s: %s step %s refused (impl.md %s \"Entry\"; M4-C-1); no scenario may start, %d blockers: %s", m4Story, stage, step, stage, len(refused), strings.Join(refused, "; "))
	}
	fmt.Fprintf(w, "entry: %s: %s step %s admitted: the impl.md %s entry line holds\n", m4Story, stage, step, stage)
	return nil
}

// guardedM5Entry applies rule D-M5-1 to a guarded run of stage: counted once
// DH-S-48 is closed, else a rehearsal, which never counts. It prints and returns
// the run kind the stage record must state.
func guardedM5Entry(root, stage, step string, w io.Writer) (string, error) {
	counted, err := closure.CheckM5StageEntryAt(root, stage, closure.M5GuardedCounted, m5Lint(root))
	if err != nil {
		return "", err
	}
	if len(counted) == 0 {
		fmt.Fprintf(w, "entry: %s: %s step %s admitted\nRun kind: %s\n", closure.M5Story, stage, step, closure.RunKindCounted)
		return closure.RunKindCounted, nil
	}
	refused, err := closure.CheckM5StageEntryAt(root, stage, closure.M5GuardedRehearsal, m5Lint(root))
	if err != nil {
		return "", err
	}
	for _, r := range refused {
		fmt.Fprintf(w, "entry: blocker: %s\n", r)
	}
	if len(refused) > 0 {
		return "", fmt.Errorf("%s: %s step %s refused; no scenario may start, %d blockers: %s", closure.M5Story, stage, step, len(refused), strings.Join(refused, "; "))
	}
	for _, r := range counted {
		fmt.Fprintf(w, "entry: not counted: %s\n", r)
	}
	fmt.Fprintf(w, "entry: %s: %s step %s admitted as a rehearsal, which never counts (D-M5-1)\nRun kind: %s\n", closure.M5Story, stage, step, closure.RunKindRehearsal)
	return closure.RunKindRehearsal, nil
}

func (g *guardedRun) batchStep() string {
	if g.batch == nil {
		return ""
	}
	return g.batch.Step
}

func (g *guardedRun) require(ctx context.Context, c *Config, w io.Writer) error {
	x, scenarios, err := c.acceptance()
	if err != nil {
		return err
	}
	g.index = x
	ids, err := x.Required(g.stage)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "require: harness-gate require --stage %s: %s\n", g.stage, strings.Join(ids, ","))
	var run []string
	if g.batch != nil {
		if run, err = g.batchRun(ids, x.Required, w); err != nil {
			return err
		}
		if run, err = g.startable(ctx, run, environLookup(c), w); err != nil {
			return err
		}
	} else {
		run, g.out = guarded.Select(g.lane, ids)
	}
	for _, e := range g.out {
		fmt.Fprintf(w, "require: %s on the %s lane: %s\n", e.ID, g.lane, e.Result())
	}
	errs := []error{acceptance.Check(x, scenarios), g.requiresBuilt(c, x, run)}
	var forms []acceptance.Scenario
	if g.batch != nil && len(g.batch.Forms) > 0 {
		if forms, err = acceptance.ScanForms(c.Root, c.Modules); err != nil {
			errs = append(errs, err)
		}
	}
	for _, id := range run {
		var form string
		if g.batch != nil {
			form = g.batch.Forms[id]
		}
		sc, err := pickScenario(scenarios, forms, id, form)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		g.plan.Scenarios = append(g.plan.Scenarios, sc)
		fmt.Fprintf(w, "require: %s  %s (%s)\n", id, sc.Test, sc.File)
	}
	if err := errors.Join(errs...); err != nil {
		g.plan = acceptance.Plan{}
		return fmt.Errorf("no scenario is started:\n%w", err)
	}
	fmt.Fprintf(w, "require: %s=%s\n", acceptance.RequireEnv, strings.Join(run, ","))
	return nil
}

// batchRun is what the batch starts and requires on g's lane, from ids, the
// stage's required IDs: the batch's selection less each ID OnlyOn binds to
// another lane, which it names.
func (g *guardedRun) batchRun(ids []string, stageIDs func(string) ([]string, error), w io.Writer) ([]string, error) {
	all, err := g.batch.Select(ids)
	if err != nil {
		return nil, fmt.Errorf("no scenario is started: %w", err)
	}
	if err := g.batch.Lend(stageIDs); err != nil {
		return nil, fmt.Errorf("no scenario is started: %w", err)
	}
	run := g.batch.On(g.lane, all)
	for _, id := range all {
		if !slices.Contains(run, id) {
			fmt.Fprintf(w, "require: %s runs on the %s lane only, not on the %s lane\n", id, g.batch.OnlyOn[id], g.lane)
		}
	}
	fmt.Fprintf(w, "require: batch %s runs %s on the %s lane\n", g.batch.Name(), strings.Join(run, ","), g.lane)
	return run, nil
}

// provided is run less each ID whose outside service nobody provided, recorded
// dropped (closure.DroppedEnvironment). Every other service that a started ID needs
// must pass its own preflight (askService), else the batch starts nothing and records
// no dropped row (TEC-5 rule 3); a service no started ID needs is not asked. A
// cancelled run returns its own error and records nothing. Each
// service has one line of its own, a failed one included (P-279 (2)). No line and no
// error holds an input's value: only its name.
func (g *guardedRun) provided(ctx context.Context, run []string, lookup func(string) (string, bool), w io.Writer) ([]string, error) {
	start, dropped := g.batch.Unprovided(run, lookup)
	var (
		out     []guarded.Excluded
		errs    []error
		clients []string // the code hosts' clients that passed their own preflight
	)
	for _, name := range slices.Sorted(maps.Keys(g.batch.Provided)) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		svc := g.batch.Provided[name]
		of := func(ids []string) []string {
			return slices.DeleteFunc(slices.Clone(svc.IDs), func(id string) bool { return !slices.Contains(ids, id) })
		}
		drop := func(ids []string) {
			for _, id := range ids {
				out = append(out, guarded.Excluded{ID: id, Row: closure.DroppedEnvironment(name)})
			}
		}
		v, _ := lookup(svc.Input)
		if strings.TrimSpace(v) == "" {
			fmt.Fprintf(w, "preflight: service:%s: %s is unset: nobody provided it; %s start nothing\n", name, svc.Input, strings.Join(of(run), ", "))
			drop(dropped[name])
			continue
		}
		needed := of(start)
		if len(needed) == 0 {
			fmt.Fprintf(w, "preflight: service:%s: %s is set; not asked: no scenario that needs it starts\n", name, svc.Input)
			continue
		}
		what, err := g.askService(ctx, svc, v, lookup, clients)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if no, ok := errors.AsType[guarded.UnsupportedCodex](err); ok {
			fmt.Fprintf(w, "preflight: service:%s: %s names no supported Codex: %s; %s start nothing\n", name, svc.Input, no, strings.Join(needed, ", "))
			start = slices.DeleteFunc(start, func(id string) bool { return slices.Contains(needed, id) })
			drop(needed)
			continue
		}
		if err != nil {
			reason := err.Error()
			if svc.Discovered() {
				reason = "the discovery document of " + svc.Input + " did not load"
			}
			fmt.Fprintf(w, "preflight: service:%s: %s: %s\n", name, closure.PreflightFailure(name), reason)
			errs = append(errs, fmt.Errorf("batch %s: %s: %w", g.batch.Step, closure.PreflightFailure(name), err))
			continue
		}
		if svc.Client != "" {
			clients = append(clients, svc.Client)
		}
		fmt.Fprintf(w, "preflight: service:%s: %s\n", name, what)
	}
	if ctx.Err() != nil { // the last service may have been settled without a question
		return nil, ctx.Err()
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("no scenario is started: %w", err)
	}
	g.out = append(g.out, out...)
	return start, nil
}

// askService is the preflight of svc, whose input holds v: what it showed, or why it
// failed, in a text that may be recorded.
func (g *guardedRun) askService(ctx context.Context, svc guarded.ProvidedService, v string, lookup func(string) (string, bool), clients []string) (string, error) {
	switch {
	case svc.Program:
		return g.askCodex(ctx, v)
	case svc.Proxy:
		check := g.checkProxy
		if check == nil {
			check = func(ctx context.Context, in func(string) (string, bool), clients []string) error {
				return guarded.RecordingProxy(ctx, in, clients, g.askIn(clientTimeout))
			}
		}
		return "the proxy recorded the probe and one request of each signed-in client", check(ctx, lookup, clients)
	case svc.Client != "":
		err := guarded.CodeHost(ctx, svc.Client, v, g.askClient)
		if e, ok := errors.AsType[*guarded.CodeHostError](err); ok {
			err = errors.New(e.Reason)
		}
		return svc.Client + " is signed in and sees the repository of " + svc.Input, err
	}
	if _, err := guarded.Discover(ctx, http.DefaultClient, v); err != nil {
		return "", fmt.Errorf("%s: %w", svc.Input, err)
	}
	return "the discovery document of " + svc.Input + " loads", nil
}

// askCodex checks the Codex at path, its sign-in and one real answer, in that order
// (P-279 (4)).
func (g *guardedRun) askCodex(ctx context.Context, path string) (string, error) {
	version, err := guarded.CodexProgram(ctx, path, g.askVersion)
	if err != nil {
		return "", err
	}
	if err := g.askClient(ctx, path, "login", "status"); err != nil {
		return "", fmt.Errorf("login status of Codex %s failed", version)
	}
	dir, err := os.MkdirTemp(g.scratch, "codex-answer-")
	if err == nil {
		defer os.RemoveAll(dir)
		err = os.Mkdir(filepath.Join(dir, "work"), 0o700)
	}
	if err != nil {
		return "", errors.New("no scratch directory could be made for its answer")
	}
	if err := guarded.CodexAnswer(ctx, path, dir, g.askIn(answerTimeout)); err != nil {
		return "", errors.New("Codex " + version + " is signed in but " + err.Error())
	}
	return "Codex " + version + " is signed in and answered a real prompt", nil
}

// clientTimeout bounds each question to a code host's client and to Codex about
// itself; answerTimeout bounds Codex's one real answer.
const (
	clientTimeout = time.Minute
	answerTimeout = 5 * time.Minute
)

// askClient runs a code host's client and tells only how it ended: its output
// names the account.
func (g *guardedRun) askClient(ctx context.Context, name string, args ...string) error {
	if g.runClient != nil {
		return g.runClient(ctx, name, args...)
	}
	return runQuietly(ctx, clientTimeout, guarded.ClientEnv(name), name, args...)
}

// askIn is the guarded.RunIn that ends a program after limit.
func (g *guardedRun) askIn(limit time.Duration) guarded.RunIn {
	if g.runIn != nil {
		return g.runIn
	}
	return func(ctx context.Context, env []string, name string, args ...string) error {
		return runQuietly(ctx, limit, env, name, args...)
	}
}

// runQuietly runs a program without input and discards its output.
func runQuietly(ctx context.Context, limit time.Duration, env []string, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(slices.Clone(env), "GH_PROMPT_DISABLED=1", "NO_PROMPT=1")
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// askVersion is what a program prints within clientTimeout.
func (g *guardedRun) askVersion(ctx context.Context, name string, args ...string) (string, error) {
	if g.runVersion != nil {
		return g.runVersion(ctx, name, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second // a grandchild that holds the pipe does not hold the runner
	out, err := cmd.Output()
	return string(out), err
}

// pickScenario is the scenario test of id, or, when the batch runs id in a
// form (guarded.Batch.Forms), the form test of that name: a variant marked
// acceptance.VariantDirective, never the scenario's own test in its place.
func pickScenario(scenarios, forms []acceptance.Scenario, id, form string) (acceptance.Scenario, error) {
	if form != "" {
		if i := slices.IndexFunc(forms, func(s acceptance.Scenario) bool { return s.ID == id && s.Test == form }); i >= 0 {
			return forms[i], nil
		}
		return acceptance.Scenario{}, fmt.Errorf("required scenario %s has no scenario test %s, the form the batch runs", id, form)
	}
	if i := slices.IndexFunc(scenarios, func(s acceptance.Scenario) bool { return s.ID == id }); i >= 0 {
		return scenarios[i], nil
	}
	return acceptance.Scenario{}, fmt.Errorf("required scenario %s has no scenario test", id)
}

// requiresBuilt is guarded.RequiresBuilt; a harness:DSH-M4 or harness:DSH-M5 run
// judges each requirement built by its record, as the entry gate does (closure.ReadStageStates).
func (g *guardedRun) requiresBuilt(c *Config, x *acceptance.Index, run []string) error {
	if g.story != m4Story && g.story != closure.M5Story {
		return guarded.RequiresBuilt(x, g.stage, run)
	}
	var reqs []string
	for _, id := range run {
		if e, ok := x.Entry(id); ok {
			reqs = append(reqs, e.Requires...)
		}
	}
	slices.Sort(reqs)
	states, err := closure.ReadStageStates(c.Root, x, slices.Compact(reqs))
	if err != nil {
		return err
	}
	return guarded.RequiresBuiltBy(x, g.stage, run, func(s string) bool { return states[s].Built }, "its evidence record is neither closed nor built")
}

// environLookup reads a variable of c's environment, the last setting winning.
func environLookup(c *Config) func(string) (string, bool) {
	return func(name string) (string, bool) {
		for _, kv := range slices.Backward(c.Environ) {
			if envKey(kv) == envKey(name+"=") {
				return kv[len(name)+1:], true
			}
		}
		return "", false
	}
}

func (g *guardedRun) inputs(ctx context.Context, c *Config, w io.Writer) error {
	lookup := environLookup(c)
	var errs []error
	var signedOut []string // the scenarios whose route is not signed in
	// The committed editor goes into the scenario bin directory before any
	// program input is resolved, so DSH_SCENARIO_FS3_EDITOR resolves on the
	// PATH the scenario child gets, with no editor installed on the host.
	path := g.scenarioPath(c)
	installed := false
	install := func() error {
		if installed {
			return nil
		}
		if err := os.MkdirAll(g.binDir(), 0o700); err != nil {
			return err
		}
		editor, err := installEditor(c.Root, g.binDir())
		if err != nil {
			return err
		}
		installed = true
		fmt.Fprintf(w, "inputs: %s installed at %s\n", editorName, editor)
		return nil
	}
	for _, s := range g.plan.Scenarios {
		src, err := os.ReadFile(filepath.Join(c.Root, filepath.FromSlash(s.File)))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		names, err := guarded.Inputs(s.File, src, s.Test)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(w, "inputs: %s reads %s\n", s.ID, strings.Join(names, ", "))
		if missing := guarded.Missing(names, lookup); len(missing) > 0 {
			errs = append(errs, fmt.Errorf("%s: unset: %s (the lane's --inputs file exports them)", s.ID, strings.Join(missing, ", ")))
		}
		if contract, ok := guarded.NoReplay[s.ID]; ok {
			if replay := guarded.Replays(names, lookup); len(replay) > 0 {
				errs = append(errs, fmt.Errorf("%s: %s select the replay provider, which is no guarded record of it (%s)", s.ID, strings.Join(replay, ", "), contract))
			}
		}
		for _, n := range names {
			if service, ok := guarded.Programs[n]; ok {
				if v, set := lookup(n); set && strings.TrimSpace(v) != "" {
					if err := install(); err != nil {
						errs = append(errs, fmt.Errorf("%s: %s preflight failed: installing the committed %s: %v", s.ID, service, editorName, err))
					} else if _, err := lookPathIn(v, path); err != nil {
						errs = append(errs, fmt.Errorf("%s: %s preflight failed: %s=%s does not resolve to a program: %v", s.ID, service, n, v, err))
					}
				} else {
					errs = append(errs, fmt.Errorf("%s: %s preflight failed: %s is unset", s.ID, service, n))
				}
			}
		}
		if cred, ok := guarded.SignIn[s.ID]; ok {
			st, err := g.probe(ctx, cred)
			if err != nil || !st.SignedIn {
				signedOut = append(signedOut, s.ID)
			}
			switch {
			case err != nil:
				errs = append(errs, fmt.Errorf("%s: sign-in %s: %v", s.ID, cred, err))
			case !st.SignedIn:
				errs = append(errs, fmt.Errorf("%s: sign-in %s preflight failed: `%s`: %s", s.ID, cred, st.Command, st.Detail))
			default:
				fmt.Fprintf(w, "inputs: %s: sign-in %s via `%s`: %s\n", s.ID, cred, st.Command, st.Detail)
			}
		}
		if route, ok := guarded.RoutePreflight[s.ID]; ok {
			src, err := os.ReadFile(filepath.Join(c.Root, filepath.FromSlash(guarded.PreflightFile)))
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: route preflight: %w", s.ID, err))
				continue
			}
			names, err := guarded.PreflightInputs(src, route)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", s.ID, err))
				continue
			}
			fmt.Fprintf(w, "inputs: %s: route preflight %s on %s reads %s\n", s.ID, guarded.PreflightTest, route, strings.Join(names, ", "))
			if missing := guarded.Missing(names, lookup); len(missing) > 0 {
				errs = append(errs, fmt.Errorf("%s: route preflight on %s: unset: %s (the lane's --inputs file exports them)", s.ID, route, strings.Join(missing, ", ")))
			}
		}
	}
	if g.keychain == nil {
		g.keychain = func(ctx context.Context) error { return g.keychainPreflight(ctx, c, w) }
	}
	errs = append(errs, g.batchPreflight(ctx, lookup, w)...)
	if err := errors.Join(errs...); err != nil {
		g.routeFailed(w, signedOut)
		return fmt.Errorf("no scenario is started:\n%w", err)
	}
	return nil
}

// batchPreflight checks what the batch needs of the account and the host before
// any scenario starts: a non-elevated token and a standard user (whoami
// /groups), a clean machine (no dsh on PATH or installed: "fail (preflight:
// clean-vm)") and the user's directories whose access-control lists the
// scenarios gate lists. A failure reads "fail (preflight: windows-host)",
// never a skip (TEC-5 rule 3).
func (g *guardedRun) batchPreflight(ctx context.Context, lookup func(string) (string, bool), w io.Writer) []error {
	b := g.batch
	if b == nil {
		return nil
	}
	var errs []error
	if b.NonElevated || b.StandardUser {
		whoami := g.whoami
		if whoami == nil {
			whoami = execWhoami
		}
		switch out, err := whoami(ctx); {
		case err != nil:
			errs = append(errs, fmt.Errorf("batch %s: %s: whoami /groups: %v", b.Name(), closure.PreflightFailure("windows-host"), err))
		default:
			if sid, elevated := guarded.Elevated(out); b.NonElevated && elevated {
				errs = append(errs, fmt.Errorf("batch %s: %s: whoami /groups names %s, an elevated token; run it from a non-elevated shell of the scratch account", b.Name(), closure.PreflightFailure("windows-host"), sid))
			} else if b.NonElevated {
				fmt.Fprintf(w, "inputs: batch %s: whoami /groups names no elevated label: the token is not elevated\n", b.Name())
			}
			if b.StandardUser && guarded.Administrator(out) {
				errs = append(errs, fmt.Errorf("batch %s: %s: whoami /groups lists BUILTIN\\Administrators; run it as a standard user", b.Name(), closure.PreflightFailure("windows-host")))
			} else if b.StandardUser {
				fmt.Fprintf(w, "inputs: batch %s: whoami /groups lists no BUILTIN\\Administrators: a standard user\n", b.Name())
			}
		}
	}
	if b.CleanMachine {
		path, _ := lookup("PATH")
		local, _ := lookup("LOCALAPPDATA")
		if err := guarded.CleanMachine(path, local, pathExists); err != nil {
			errs = append(errs, fmt.Errorf("batch %s: %s: %v (restore the VM snapshot)", b.Name(), closure.PreflightFailure("clean-vm"), err))
		} else {
			fmt.Fprintf(w, "inputs: batch %s: no dsh on PATH and no %s: a clean machine\n", b.Name(), guarded.InstallDir(local))
		}
	}
	if b.ACLInput != "" {
		v, _ := lookup(b.ACLInput)
		dirs, err := b.ACLRoots(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("batch %s: %s: %v (the lane's --inputs file exports it)", b.Name(), closure.PreflightFailure("windows-host"), err))
		}
		for _, d := range dirs {
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				errs = append(errs, fmt.Errorf("batch %s: %s: %s=%s: %s is not a directory", b.Name(), closure.PreflightFailure("windows-host"), b.ACLInput, v, d))
			}
		}
		g.aclDirs = dirs
		fmt.Fprintf(w, "inputs: batch %s: ACL listed before and after the scenarios: %s\n", b.Name(), strings.Join(dirs, ", "))
	}
	if b.SSHHostInput != "" {
		v, _ := lookup(b.SSHHostInput)
		alias, err := b.SSHAlias(v)
		if err == nil {
			_, err = g.runSSH(ctx, alias, "true")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("batch %s: %s: %v", b.Name(), closure.PreflightFailure("ssh-scratch-account"), err))
		} else {
			g.sshHost = alias
			fmt.Fprintf(w, "inputs: batch %s: ssh %s answered with BatchMode and strict host keys; its home is listed before and after the scenarios\n", b.Name(), alias)
		}
	}
	if b.Keychain {
		if g.keychain == nil {
			errs = append(errs, fmt.Errorf("batch %s: %s: no keychain probe is configured", b.Name(), closure.PreflightFailure("os-keychain")))
		} else if err := g.keychain(ctx); err != nil {
			errs = append(errs, fmt.Errorf("batch %s: %s: %v", b.Name(), closure.PreflightFailure("os-keychain"), err))
		} else {
			fmt.Fprintf(w, "inputs: batch %s: the OS keychain stored, read back, deleted and verified gone a probe item\n", b.Name())
		}
	}
	return errs
}

func (g *guardedRun) runSSH(ctx context.Context, alias, remote string) (string, error) {
	if g.ssh != nil {
		return g.ssh(ctx, alias, remote)
	}
	return execSSH(ctx, alias, remote)
}

// execSSH is "ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -- alias remote":
// no prompt, and an unknown or changed host key fails instead of being trusted.
func execSSH(ctx context.Context, alias, remote string) (string, error) {
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "--", alias, remote)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("ssh %s %q: %v: %s", alias, remote, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// listRemote prints the scratch account's home listing (guarded.ScratchListing),
// line by line, and returns it keyed by the alias; none when the batch has no
// remote account.
func (g *guardedRun) listRemote(ctx context.Context, w io.Writer, when string) (map[string]string, error) {
	if g.sshHost == "" {
		return nil, nil
	}
	s, err := g.runSSH(ctx, g.sshHost, guarded.ScratchListing)
	if err != nil {
		return nil, fmt.Errorf("scratch listing %s: %v", when, err)
	}
	key := "ssh " + g.sshHost + ":~"
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		fmt.Fprintf(w, "remote %s: %s: %s\n", when, key, l)
	}
	return map[string]string{key: s}, nil
}

// compareRemote lists the scratch account's home again and fails naming what the
// scenarios left behind or removed.
func (g *guardedRun) compareRemote(ctx context.Context, w io.Writer, before map[string]string) error {
	if g.sshHost == "" {
		return nil
	}
	after, err := g.listRemote(ctx, w, "after")
	if err != nil {
		return err
	}
	if diff := guarded.ACLDiff(before, after); len(diff) > 0 {
		for _, d := range diff {
			fmt.Fprintln(w, "remote diff:", d)
		}
		return fmt.Errorf("batch %s: the scratch account's home after the run differs from before (cleanup left files): %s", g.batch.Name(), strings.Join(diff, "; "))
	}
	fmt.Fprintf(w, "remote: the scratch account's home after the run equals the listing before\n")
	return nil
}

// pathExists reports whether a file or directory exists at p.
func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// execWhoami is "whoami /groups".
func execWhoami(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "whoami", "/groups").Output()
	return string(out), err
}

// execACL is "icacls dir": the directory's own entries, where a sandbox grant on
// a root is written (an inherited entry below it goes with it).
func execACL(ctx context.Context, dir string) (string, error) {
	out, err := exec.CommandContext(ctx, "icacls", dir).CombinedOutput()
	return string(out), err
}

// listACLs prints each of the batch's directories' listing, line by line, and
// returns them by directory.
func (g *guardedRun) listACLs(ctx context.Context, w io.Writer, when string) (map[string]string, error) {
	acl := g.acl
	if acl == nil {
		acl = execACL
	}
	out := map[string]string{}
	for _, d := range g.aclDirs {
		s, err := acl(ctx, d)
		if err != nil {
			return out, fmt.Errorf("ACL %s: %s: %v", when, d, err)
		}
		out[d] = strings.ReplaceAll(s, "\r\n", "\n")
		for _, l := range strings.Split(strings.TrimRight(out[d], "\n"), "\n") {
			fmt.Fprintf(w, "acl %s: %s: %s\n", when, d, l)
		}
	}
	return out, nil
}

// guardedBuildArgs builds the guarded lane's dsh in src/harness with the
// testhook tag. The keyless replay provider (llm.replay) is in every build now
// (internal/boot/builtin/builtin.go); the tag is kept for what the stage's
// scenarios load that only a testhook build registers: the stand-in model routes
// (llm.testkit-route, llm.testkit-claude-code), the other testkit items and the
// crash component diag.crashtest (internal/boot/builtin/testhook.go).
func guardedBuildArgs(bin string) []string {
	return []string{"build", "-tags", "testhook", "-o", bin, "./cmd/dsh"}
}

func (g *guardedRun) build(ctx context.Context, c *Config, w io.Writer) error {
	mod := c.moduleOf(filepath.Join(c.Root, "src", "harness", "cmd", "dsh"))
	if mod == "" {
		return errors.New("src/harness is not one of the modules")
	}
	g.bin = filepath.Join(g.scratch, "dsh")
	if runtime.GOOS == "windows" {
		g.bin += ".exe"
	}
	if err := c.goStep(ctx, w, mod, c.env(), guardedBuildArgs(g.bin)...); err != nil {
		return err
	}
	sum, err := fileSHA256(g.bin)
	if err != nil {
		return err
	}
	g.sum = sum
	fmt.Fprintf(w, "build: DSH_BIN=%s sha256 %s\n", g.bin, sum)
	binDir := g.binDir()
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return err
	}
	g.driver = filepath.Join(binDir, driverName)
	if runtime.GOOS == "windows" {
		g.driver += ".exe"
	}
	if err := c.goStep(ctx, w, mod, c.env(), guardedDriverBuildArgs(g.driver)...); err != nil {
		return err
	}
	dsum, err := fileSHA256(g.driver)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "build: %s=%s sha256 %s\n", driverName, g.driver, dsum)
	editor, err := installEditor(c.Root, binDir)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "build: %s=%s\n", editorName, editor)
	return nil
}

// editorName is the DH-E-FS-3 editor script (DSH_SCENARIO_FS3_EDITOR), committed
// beside the inputs file: a sh script, and editorName.cmd on Windows.
const editorName = "dsh-fs3-editor"

// installEditor copies the committed editor script for this OS into bin, mode
// 0755, so the scenario finds it on PATH by name whatever mode git checked it
// out with; it returns the installed path.
func installEditor(root, bin string) (string, error) {
	name := editorName
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	data, err := os.ReadFile(filepath.Join(root, "tools", "harness-gate", "inputs", name))
	if err != nil {
		return "", err
	}
	dst := filepath.Join(bin, name)
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		return "", err
	}
	return dst, os.Chmod(dst, 0o755)
}

// driverName is the STORE scenario driver's program name, the first word of
// every STORE template of the committed inputs file.
const driverName = "dsh-scenario-driver"

// guardedDriverBuildArgs builds the STORE scenario driver in src/harness: it
// links the testhook,e2e store hooks, so it is never part of a release dsh
// (INV-G3).
func guardedDriverBuildArgs(bin string) []string {
	return []string{"build", "-tags", "testhook,e2e", "-o", bin, "./internal/testkit/scenariodriver/cmd/" + driverName}
}

// binDir is the scenario bin directory: the inputs gate installs the
// committed editor there, the build gate the driver, and the scenario child's
// PATH starts with it.
func (g *guardedRun) binDir() string { return filepath.Join(g.scratch, "bin") }

// scenarioPath is the scenario child's PATH: binDir, then the lane's PATH.
func (g *guardedRun) scenarioPath(c *Config) string {
	path := g.binDir()
	for _, e := range c.Environ {
		if envKey(e) == envKey("PATH=") {
			if _, v, _ := strings.Cut(e, "="); v != "" {
				path += string(os.PathListSeparator) + v
			}
		}
	}
	return path
}

// lookPathIn resolves file as exec.LookPath does, but searching the PATH list
// path rather than the gate's own PATH; a name with a separator is resolved as
// it stands.
func lookPathIn(file, path string) (string, error) {
	if strings.ContainsAny(file, `/\`) {
		return exec.LookPath(file)
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		if p, err := exec.LookPath(filepath.Join(dir, file)); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: not found in the scenario PATH %s", file, path)
}

// scenarioEnv is the scenario child's environment: c.env with kv, and, once the
// driver is built, PATH = scenarioPath.
func (g *guardedRun) scenarioEnv(c *Config, kv ...string) []string {
	if g.driver != "" {
		kv = append(kv, "PATH="+g.scenarioPath(c))
	}
	return c.env(kv...)
}

// preflightTimeout bounds one route's preflight: one probe turn on a real model.
const preflightTimeout = "15m"

// preflightRoutes are the client routes the planned scenarios need preflighted
// (guarded.RoutePreflight), sorted.
func (g *guardedRun) preflightRoutes() []string {
	var routes []string
	for _, s := range g.plan.Scenarios {
		if r, ok := guarded.RoutePreflight[s.ID]; ok && !slices.Contains(routes, r) {
			routes = append(routes, r)
		}
	}
	slices.Sort(routes)
	return routes
}

// preflight runs the M2 signed-in route preflight (guarded.PreflightTest)
// against the built dsh on each route a planned scenario needs, so a route that
// does not answer a real prompt stops the batch before any scenario starts. A
// skip or a failure fails the gate, as for a scenario.
func (g *guardedRun) preflight(ctx context.Context, c *Config, w io.Writer) error {
	routes := g.preflightRoutes()
	if len(routes) == 0 {
		fmt.Fprintln(w, "preflight: no planned scenario needs a signed-in route preflight")
		return nil
	}
	file := filepath.Join(c.Root, filepath.FromSlash(guarded.PreflightFile))
	mod := c.moduleOf(file)
	if mod == "" {
		return fmt.Errorf("%s is in none of the modules", guarded.PreflightFile)
	}
	pkg := "./" + filepath.ToSlash(mustRel(mod, filepath.Dir(file)))
	run := g.goTest
	if run == nil {
		run = execGoTest
	}
	for _, route := range routes {
		tmp := filepath.Join(g.scratch, "preflight-"+route)
		if err := os.MkdirAll(tmp, 0o700); err != nil {
			return err
		}
		args := []string{"test", "-tags", acceptance.BuildTag, "-count=1", "-p", "1", "-v", "-timeout", preflightTimeout, "-run", "^" + guarded.PreflightTest + "$", pkg}
		fmt.Fprintf(w, "preflight: %s on %s: go %s\n", guarded.PreflightTest, route, strings.Join(args, " "))
		env := c.env("TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp, "DSH_BIN="+g.bin, guarded.PreflightRoutesEnv+"="+route)
		out, runErr := run(ctx, c, mod, env, args, w)
		if err := scenarioVerdict(out, []string{guarded.PreflightTest}, runErr); err != nil {
			var need []string
			for _, s := range g.plan.Scenarios {
				if guarded.RoutePreflight[s.ID] == route {
					need = append(need, s.ID)
				}
			}
			g.routeFailed(w, need)
			return fmt.Errorf("the signed-in route preflight on %s failed; no scenario is started:\n%w", route, err)
		}
		fmt.Fprintf(w, "preflight: %s answered a real prompt\n", route)
	}
	return nil
}

// routeFailed prints the rows of a harness:DSH-M5 batch that stops because the client
// route of the planned scenarios ids is signed out or did not answer: each of those ends
// in its preflight (D-M5-5), and no other of the plan ran. Other stories' records have no
// such outcome, and their runner prints no row for a batch that started nothing.
func (g *guardedRun) routeFailed(w io.Writer, ids []string) {
	if g.story != closure.M5Story || len(ids) == 0 {
		return
	}
	got := map[string]string{}
	for _, id := range ids {
		if route := guarded.RoutePreflight[id]; route != "" {
			got[id] = closure.PreflightFailure("model-route-" + route)
		}
	}
	g.rows(w, got, nil)
}

// execGoTest runs c's go with args in dir and env, teeing its output to w.
func execGoTest(ctx context.Context, c *Config, dir string, env, args []string, w io.Writer) (string, error) {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, c.Go, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = io.MultiWriter(w, &out)
	cmd.Stderr = cmd.Stdout
	err := cmd.Run()
	return out.String(), err
}

func (g *guardedRun) scenarios(ctx context.Context, c *Config, w io.Writer) error {
	if len(g.plan.Scenarios) == 0 {
		fmt.Fprintln(w, "scenarios: the lane runs no scenario of", g.stage)
		g.rows(w, nil, nil)
		return nil
	}
	mod := c.moduleOf(filepath.Join(c.Root, filepath.FromSlash(g.plan.Scenarios[0].File)))
	pkg := "./" + filepath.ToSlash(mustRel(mod, filepath.Dir(filepath.Join(c.Root, filepath.FromSlash(g.plan.Scenarios[0].File)))))
	tmp, report := filepath.Join(g.scratch, "tmp"), filepath.Join(g.scratch, "report.jsonl")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	listScratch(w, "before", tmp)
	aclBefore, err := g.listACLs(ctx, w, "before")
	if err != nil {
		return fmt.Errorf("no scenario is started: %w", err)
	}
	remoteBefore, err := g.listRemote(ctx, w, "before")
	if err != nil {
		return fmt.Errorf("no scenario is started: %w", err)
	}
	args := []string{"test", "-tags", acceptance.BuildTag, "-count=1", "-p", "1", "-v", "-timeout", guardedTimeout, "-run", g.plan.RunPattern(), pkg}
	fmt.Fprintf(w, "scenarios: %s: go %s\n", c.rel(mod), strings.Join(args, " "))
	run := g.goTest
	if run == nil {
		run = execGoTest
	}
	out, runErr := run(ctx, c, mod, g.scenarioEnv(c, "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp, "DSH_BIN="+g.bin,
		acceptance.RequireEnv+"="+strings.Join(planIDs(g.plan), ","), "DSH_SCENARIO_REPORT="+report), args, w)
	listScratch(w, "after", tmp)
	aclErr := errors.Join(g.compareACLs(ctx, w, aclBefore), g.compareRemote(ctx, w, remoteBefore))
	ev := evidenceLines(out)
	fmt.Fprintf(w, "cleanup evidence: %d lines the scenarios logged before removing their scratch homes\n", len(ev))
	for _, l := range ev {
		fmt.Fprintln(w, "cleanup evidence:", l)
	}
	got := reportResults(report)
	g.rows(w, got, ev)
	verdict := errors.Join(scenarioVerdict(out, g.plan.Tests(), runErr), aclErr, g.listings(ev))
	if verdict != nil {
		fmt.Fprintf(w, "scratch kept: %s\n", filepath.ToSlash(g.scratch))
	}
	return verdict
}

// listings fails naming each planned scenario that logged no listing its batch
// requires (guarded.Batch.Listings), so a pass never stands without its cleanup
// evidence.
func (g *guardedRun) listings(ev []string) error {
	if g.batch == nil {
		return nil
	}
	var errs []error
	for _, s := range g.plan.Scenarios {
		if missing := g.batch.MissingListings(s.ID, s.Test, ev); len(missing) > 0 {
			errs = append(errs, fmt.Errorf("batch %s: %s logged no listing %q", g.batch.Name(), s.ID, missing))
		}
	}
	return errors.Join(errs...)
}

// compareACLs lists the batch's directories again and fails naming each whose
// listing differs from before: a sandbox grant the cleanup left behind.
func (g *guardedRun) compareACLs(ctx context.Context, w io.Writer, before map[string]string) error {
	if len(g.aclDirs) == 0 {
		return nil
	}
	after, err := g.listACLs(ctx, w, "after")
	if err != nil {
		return err
	}
	if diff := guarded.ACLDiff(before, after); len(diff) > 0 {
		for _, d := range diff {
			fmt.Fprintln(w, "acl diff:", d)
		}
		return fmt.Errorf("batch %s: the ACL after the run differs from before on %d directories (cleanup left entries): %s", g.batch.Name(), len(diff), strings.Join(diff, "; "))
	}
	fmt.Fprintf(w, "acl: the listing after the run equals the listing before on all %d directories\n", len(g.aclDirs))
	return nil
}

// rows prints one Scenarios-table row of the stage record per required ID: the
// report's result of each planned one ("not run (no report row)" when it wrote
// none) and the decision of each excluded one; a batch that impl.md runs on macOS
// also prints each ID's macOS row, excluded by D-2 (M4-C-3).
//
// A harness:DSH-M3 run prints the M3 Scenarios shape: an Evidence cell of its
// own after Leg, the evidence of the ID's acceptance index entry (empty when the
// index states none), and the Artifacts cell g.record, the --evidence record the
// rows are written into. No cell is inferred: a row without a record (a run
// that writes none) keeps its Artifacts cell empty, and the M3 closure refuses
// such a row as evidence ("ran but records no artifacts", M2-DEC-5).
//
// A harness:DSH-M5 row of a scenario that ran names the external programs its
// evidence line in ev lists (versions) and its account class; one that did not
// run used neither, so its Versions cell is empty and its class none. A failure reads
// "fail", the word of the M5 outcome vocabulary (evidence/README.md). The last cells
// say where it came from: the lane, the run kind and this record. The Artifacts cell
// of a dropped row and of one whose preflight failed links the preflight lines of
// this record (D-M5-5, evidence/README.md).
func (g *guardedRun) rows(w io.Writer, got map[string]string, ev []string) {
	sha7 := g.commit
	if len(sha7) > 7 {
		sha7 = sha7[:7]
	}
	env := "scratch home"
	if g.batch != nil && g.batch.Environment != "" {
		env = g.batch.Environment
	}
	lane := string(g.lane)
	row := func(id, variant, environment, commit, result string) {
		if g.story == m3Story {
			fmt.Fprintf(w, "row: | %s | %s | guarded | required | %s | %s | %s | %s | %s |\n", id, variant, g.evidence(id), environment, commit, result, g.record)
			return
		}
		if g.story == closure.M5Story {
			programs, account, artifacts := "", "none", g.record
			if endedInPreflight(result) {
				artifacts = preflightLink(g.record)
			}
			if result == "passed" || result == "failed" {
				programs = g.versions(id, ev)
				if g.batch != nil {
					account = g.batch.AccountClass(id)
				}
			}
			if result == "failed" {
				result = "fail"
			}
			fmt.Fprintf(w, "row: | %s | %s | %s | guarded | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", id, g.batchStep(), variant, environment, commit, result, artifacts, programs, account, lane, g.kind, g.record)
			return
		}
		fmt.Fprintf(w, "row: | %s | %s | guarded | required | %s | %s | %s | |\n", id, variant, environment, commit, result)
	}
	for _, id := range planIDs(g.plan) {
		r, ok := got[id]
		if !ok {
			r = "not run (no report row)"
		}
		row(id, g.lane.Variant(), env, sha7, r)
	}
	for _, e := range g.out {
		row(e.ID, g.lane.Variant(), env, sha7, e.Result())
	}
	if g.batch != nil && g.batch.MacOS {
		lane = "macos"
		for _, id := range g.batch.IDs {
			row(id, "macOS", "", "", closure.ResultMacOSReturnStage)
		}
	}
}

// versions is what id's scenario test logged under guarded.ListVersions, each
// distinct line once; "" when it logged none.
func (g *guardedRun) versions(id string, ev []string) string {
	var seen []string
	for _, s := range g.plan.Scenarios {
		for _, l := range ev {
			v, by := guarded.Logged(l, s.Test)
			v, ok := strings.CutPrefix(v, guarded.ListVersions+": ")
			if s.ID == id && by && ok && !slices.Contains(seen, v) {
				seen = append(seen, v)
			}
		}
	}
	return strings.ReplaceAll(strings.Join(seen, "; "), "|", `\|`)
}

// m3Story is harness:DSH-M3, whose stage records carry an Evidence column.
const m3Story = "harness:DSH-M3"

// evidence is the evidence kind of id's acceptance index entry, "" when the
// require gate read no index or the entry states none.
func (g *guardedRun) evidence(id string) string {
	if g.index == nil {
		return ""
	}
	e, _ := g.index.Entry(id)
	return string(e.Evidence)
}

// citeRecord is the evidence record path as a stage record's Artifacts cell
// cites it: slash-separated and relative to the repository root when the record
// is under root (as artifacts/harness/<stage>-<run>.txt is), else the absolute
// slash path; a "|" is escaped so the cell stays one cell. "" stays "".
func citeRecord(root, path string) string {
	if path == "" {
		return ""
	}
	if r, err := filepath.Rel(root, path); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r) {
		path = r
	}
	return strings.ReplaceAll(filepath.ToSlash(path), "|", `\|`)
}

// evidenceLines picks the scenarios' "evidence:" log lines out of `go test -v`
// output, each after the test that logged it: the home's files, the deleted
// sessions' absence and the log's seq range, observed before the scenario's
// cleanup removed its scratch home.
func evidenceLines(out string) []string {
	var lines []string
	test := ""
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, "\r")
		if f := strings.Fields(l); len(f) == 3 && f[0] == "===" && (f[1] == "RUN" || f[1] == "CONT") {
			test = f[2]
			continue
		}
		if _, ev, ok := strings.Cut(l, ": evidence: "); ok {
			lines = append(lines, test+": "+ev)
		}
	}
	return lines
}

func planIDs(p acceptance.Plan) []string {
	ids := make([]string, 0, len(p.Scenarios))
	for _, s := range p.Scenarios {
		ids = append(ids, s.ID)
	}
	return ids
}

// reportResults reads the scenario helper's report (C55 rows, one JSON line each)
// and returns each ID's result, the first one that is not passed when it wrote
// several. A row whose reason begins notRunPrefix -- a scenario of legs whose
// failed leg names itself and the legs after it -- reads as that reason, so the
// record names the legs not run instead of "failed". A reason that starts with a
// preflight outcome reads as that outcome (preflightOutcome).
func reportResults(path string) map[string]string {
	got := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return got
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var row struct{ Kind, ID, Result, Reason string }
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.Kind != "scenario" || row.ID == "" {
			continue
		}
		if row.Result != "passed" && strings.HasPrefix(row.Reason, notRunPrefix) {
			row.Result = row.Reason
		} else if outcome, ok := preflightOutcome(row.Reason); ok && row.Result != "passed" {
			row.Result = outcome
		}
		if prev, ok := got[row.ID]; !ok || prev == "passed" {
			got[row.ID] = row.Result
		}
	}
	return got
}

// notRunPrefix begins the reason of a report row whose scenario left legs not run.
const notRunPrefix = "not run ("

// listScratch prints every entry under dir with its size: before the run it is
// empty; after it, a passing scenario has removed its scratch home and workspace,
// and a failing one names the home it kept.
func listScratch(w io.Writer, when, dir string) {
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		n++
		kind, size := "file", int64(0)
		if d.IsDir() {
			kind = "dir"
		} else if info, ierr := d.Info(); ierr == nil {
			size = info.Size()
		}
		fmt.Fprintf(w, "scratch %s: %s %s %d\n", when, kind, filepath.ToSlash(mustRel(dir, p)), size)
		return nil
	})
	if err != nil {
		fmt.Fprintf(w, "scratch %s: listing %s: %v\n", when, dir, err)
	}
	fmt.Fprintf(w, "scratch %s: %s holds %d entries\n", when, filepath.ToSlash(dir), n)
}

func mustRel(base, p string) string {
	if r, err := filepath.Rel(base, p); err == nil {
		return r
	}
	return p
}

func fileSHA256(path string) (string, error) {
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
