package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// changedDefaultLimit is changed-coverage's default --limit, the deadline of the
// whole command: the smaller of 10 minutes and L - T_s - 3m30s, rounded down to
// whole minutes, where L is Forge's build-gate limit and T_s the time of the build
// gate's "--through staticcheck" run on the Windows lane host (P-79 (B) 5;
// README.md, changed-coverage).
const changedDefaultLimit = 10 * time.Minute

// changedWaitDelay bounds how long a child's output is still read once the deadline
// has ended its process, so a grandchild holding the pipe cannot keep the command
// past the 30-second bound of P-79 (B) 5.
const changedWaitDelay = 10 * time.Second

// changedCoverRun builds and runs one package's coverage test binary, exactly as the
// coverage gate does (Config.coverBinary). changed-coverage calls it through this
// variable so its tests can count the binaries it builds and runs.
var changedCoverRun = (*Config).coverBinary

// changedModule is one module with changed packages.
type changedModule struct {
	Dir      string
	Packages []goPackage // every package "go list -tags= ./..." lists, in its order
	Changed  []goPackage // the changed ones among them, in the same order
}

// changedResult is changed-coverage's outcome for one changed package.
type changedResult struct {
	Package  string
	Coverage PackageCoverage
	Floor    int    // CoverageFloor, or the package's CoverageDebt pin
	Ran, Of  int    // the test binaries of its module run for it, of all of them
	Reason   string // set when the package is not judged
	Err      error  // set when it fails a coverage rule (CheckCoverageDebt)
}

func (r changedResult) line() string {
	switch {
	case r.Reason != "":
		return fmt.Sprintf("changed-coverage: %s not judged (%s)", r.Package, r.Reason)
	case r.Ran < r.Of:
		return fmt.Sprintf("changed-coverage: %s >= %s%% floor %d partial (%d of %d test binaries)", r.Package, formatPercent(r.Coverage.Percent()), r.Floor, r.Ran, r.Of)
	default:
		return fmt.Sprintf("changed-coverage: %s %s%% floor %d complete", r.Package, formatPercent(r.Coverage.Percent()), r.Floor)
	}
}

// limitReason is the not-judged reason of a package the deadline left undecided.
const limitReason = "limit"

// runChangedCoverage is "harness-gate changed-coverage [--root dir] [--base ref]
// [--limit d] [--complete]": the coverage of the product-module packages a branch
// changes since its merge base with --base, measured and judged as the coverage
// gate does (P-79 (B)). It is a fast check for a branch, like --through, never a
// gate or a full pass. It exits 1 naming each package that fails a coverage rule,
// 0 otherwise (also when the deadline leaves packages not judged), and 2 on a usage
// or setup error.
func runChangedCoverage(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("harness-gate changed-coverage", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "../..", "repository root")
	base := flags.String("base", "origin/main", "the ref whose merge base with HEAD the changed paths are listed against")
	limit := flags.Duration("limit", changedDefaultLimit, "deadline of the whole command, discovery and runs; a package it leaves undecided is printed not judged and does not fail")
	complete := flags.Bool("complete", false, "run every test binary of each changed package's module, so every judged figure is complete")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "harness-gate changed-coverage: unexpected arguments %q\n", flags.Args())
		return 2
	}
	if *limit <= 0 {
		fmt.Fprintf(stderr, "harness-gate changed-coverage: --limit %s is not positive\n", *limit)
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, *limit)
	defer cancel()
	cfg, mods, err := discoverChanged(ctx, *root, *base)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stdout, "changed-coverage: not judged (limit during discovery)")
			return 0
		}
		fmt.Fprintf(stderr, "harness-gate changed-coverage: %v\n", err)
		return 2
	}
	if len(mods) == 0 {
		fmt.Fprintln(stdout, "changed-coverage: no changed package")
		return 0
	}
	return reportChanged(stdout, cfg.runChanged(ctx, stderr, mods, *complete))
}

// discoverChanged finds the changed packages under root: B = git merge-base base
// HEAD, the paths of "git diff --name-only --relative --no-renames -z B" (both sides
// of a move; relative to root, which need not be the top level of its repository,
// and without the paths outside it), and for each path under a module of the root
// the package of its directory,
// or of the directory holding its testdata/ directory, when "go list -tags= ./..."
// lists it for that module. It runs go version, go env, git and go list only, under
// ctx, each with changedWaitDelay (runCommandBounded, gitOutput), so a child that
// leaves its output pipe to a process the deadline does not end cannot hold
// discovery past the 30-second bound.
func discoverChanged(ctx context.Context, root, base string) (*Config, []changedModule, error) {
	cfg, err := newConfig(ctx, root, runCommandBounded)
	if err != nil {
		return nil, nil, err
	}
	cfg.Runner = runCommandBounded
	mergeBase, err := gitOutput(ctx, cfg.Root, "merge-base", base, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	out, err := gitOutput(ctx, cfg.Root, "diff", "--name-only", "--relative", "--no-renames", "-z", strings.TrimSpace(mergeBase))
	if err != nil {
		return nil, nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	mods, err := cfg.changedPackages(ctx, paths)
	return cfg, mods, err
}

// changedPackages maps paths, slash-separated and relative to the root, to the
// packages of the gated modules that hold them.
func (c *Config) changedPackages(ctx context.Context, paths []string) ([]changedModule, error) {
	var mods []changedModule
	for _, mod := range c.Modules {
		prefix := ""
		if mod != c.Root {
			prefix = c.rel(mod) + "/"
		}
		modPath := modulePath(filepath.Join(mod, "go.mod"))
		want := map[string]bool{}
		for _, p := range paths {
			rest, ok := strings.CutPrefix(p, prefix)
			if !ok {
				continue
			}
			want[packageOf(modPath, rest)] = true
		}
		if len(want) == 0 {
			continue
		}
		pkgs, err := c.listPackages(ctx, mod)
		if err != nil {
			return nil, err
		}
		m := changedModule{Dir: mod, Packages: pkgs}
		for _, pkg := range pkgs {
			if want[pkg.ImportPath] {
				m.Changed = append(m.Changed, pkg)
			}
		}
		if len(m.Changed) > 0 {
			mods = append(mods, m)
		}
	}
	return mods, nil
}

// packageOf is the import path of the package that holds rel, a slash-separated
// path relative to the module modPath: its directory, or for a path inside a
// testdata/ directory the directory holding that testdata/.
func packageOf(modPath, rel string) string {
	dirs := strings.Split(path.Dir(rel), "/")
	if i := slices.Index(dirs, "testdata"); i >= 0 {
		dirs = dirs[:i]
	}
	dir := strings.Join(dirs, "/")
	if dir == "" || dir == "." {
		return modPath
	}
	return modPath + "/" + dir
}

// gitOutput runs git with args in dir under ctx and returns its standard output.
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.WaitDelay = changedWaitDelay
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out), nil
}

// runCommandBounded is runCommand with changedWaitDelay: once ctx ends the process,
// its output is read for at most that long.
func runCommandBounded(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = changedWaitDelay
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// runChanged measures and judges the changed packages of mods, module by module,
// with the deadline ctx (P-79 (B) 2, 3): progress goes to w, and the results come
// back in the order of mods. Without complete a package stops early only where the
// coverage gate's verdict is already certain: an unpinned package once it reaches
// CoverageFloor (a partial figure, a lower bound of the gate's), a pinned one only
// at CoverageFloor or more (which the gate fails, naming the entry to remove).
// Every other package runs until every test binary of its module has run, so its
// figure is the gate's. A package still undecided when ctx ends is not judged
// (limit), as is each package a failed test binary was run for.
func (c *Config) runChanged(ctx context.Context, w io.Writer, mods []changedModule, complete bool) []changedResult {
	var out []changedResult
	for _, m := range mods {
		out = append(out, c.runChangedModule(ctx, w, m, complete)...)
	}
	return out
}

func (c *Config) runChangedModule(ctx context.Context, w io.Writer, m changedModule, complete bool) []changedResult {
	res := make([]changedResult, len(m.Changed))
	var active []int
	for i, pkg := range m.Changed {
		res[i].Package = pkg.ImportPath
		active = append(active, i)
	}
	settle := func(reason string) {
		for _, i := range active {
			res[i].Reason = reason
		}
		active = nil
	}
	reason := func(r string) string {
		if ctx.Err() != nil {
			return limitReason
		}
		return r
	}
	if ctx.Err() != nil {
		settle(limitReason)
		return res
	}
	work, err := newCoverWork()
	if err != nil {
		settle("coverage directory: " + err.Error())
		return res
	}
	defer work.remove()

	order := c.changedOrder(ctx, w, m)
	var base []*Profile
	var untested []string
	for _, pkg := range m.Changed {
		if !pkg.HasTests {
			untested = append(untested, pkg.ImportPath)
		}
	}
	if len(untested) > 0 {
		p, err := c.untestedProfile(ctx, w, m.Dir, untested, filepath.Join(work.dir, "untested.out"))
		if err != nil {
			settle(reason("go test -cover of the packages without tests failed"))
			return res
		}
		base = append(base, p)
	}
	judge := func(profiles []*Profile, ran int) {
		byPkg := map[string]PackageCoverage{}
		for _, pc := range Coverage(profiles...) {
			byPkg[pc.Package] = pc
		}
		active = slices.DeleteFunc(active, func(i int) bool {
			pc, ok := byPkg[res[i].Package]
			if !ok {
				pc = PackageCoverage{Package: res[i].Package}
			}
			if ran < len(order) && (complete || !reachesFloor(pc)) {
				return false
			}
			res[i] = judgeChanged(pc, ran, len(order))
			return true
		})
	}
	if len(order) == 0 {
		judge(base, 0)
		return res
	}
	for n, idx := range order {
		if len(active) == 0 || ctx.Err() != nil {
			break
		}
		pkg := m.Packages[idx]
		if err := changedCoverRun(c, ctx, w, m.Dir, pkg, work.binary(idx), work.covdir); err != nil {
			settle(reason("test binary " + pkg.ImportPath + ".test failed"))
			break
		}
		p, err := c.mergeCoverData(ctx, w, m.Dir, work.covdir, filepath.Join(work.dir, "covdata.out"))
		if err != nil {
			settle(reason("go tool covdata textfmt failed"))
			break
		}
		judge(append(slices.Clone(base), p), n+1)
	}
	settle(limitReason)
	return res
}

// reachesFloor reports whether pc covers CoverageFloor percent of its statements,
// as CheckCoverageDebt decides it.
func reachesFloor(pc PackageCoverage) bool {
	return pc.Total > 0 && pc.Covered*100 >= CoverageFloor*pc.Total
}

// judgeChanged judges pc, measured over ran of the module's of test binaries, by
// CheckCoverageDebt with CoverageFloor, CoverageDebt and runtime.GOOS.
func judgeChanged(pc PackageCoverage, ran, of int) changedResult {
	floor := CoverageFloor
	if pin, ok := DebtPin(CoverageDebt, pc.Package, runtime.GOOS); ok {
		floor = pin
	}
	return changedResult{
		Package:  pc.Package,
		Coverage: pc,
		Floor:    floor,
		Ran:      ran,
		Of:       of,
		Err:      CheckCoverageDebt([]PackageCoverage{pc}, CoverageDebt, runtime.GOOS),
	}
}

// changedOrder is the order m's test binaries run in, as indexes into m.Packages
// (P-79 (B) 3): each changed package's own test binary, then those of the
// packages whose test binaries depend on a changed package ("go list -tags= -test
// -deps"), then every other one. The order only decides how soon a package may
// stop; when go list fails the rest keep the module's order.
func (c *Config) changedOrder(ctx context.Context, w io.Writer, m changedModule) []int {
	changed := map[string]bool{}
	for _, pkg := range m.Changed {
		changed[pkg.ImportPath] = true
	}
	deps, err := c.testDeps(ctx, m.Dir)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(w, "changed-coverage: %s: the other test binaries run in go list order: %v\n", c.rel(m.Dir), err)
	}
	var own, dependents, rest []int
	for i, pkg := range m.Packages {
		switch {
		case !pkg.HasTests:
		case changed[pkg.ImportPath]:
			own = append(own, i)
		case slices.ContainsFunc(deps[pkg.ImportPath], func(d string) bool { return changed[d] }):
			dependents = append(dependents, i)
		default:
			rest = append(rest, i)
		}
	}
	return slices.Concat(own, dependents, rest)
}

// testDeps maps each package of mod with tests to the packages its test binary
// links, from "go list -tags= -test -deps".
func (c *Config) testDeps(ctx context.Context, mod string) (map[string][]string, error) {
	const format = `{{if eq .Name "main"}}{{.ImportPath}}{{"\t"}}{{join .Deps " "}}{{end}}`
	out, err := c.command(ctx, mod, c.env(), c.Go, "list", noTags, "-test", "-deps", "-f", format, "./...")
	if err != nil {
		return nil, fmt.Errorf("go list -test -deps: %w\n%s", err, out)
	}
	deps := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		main, list, ok := strings.Cut(strings.TrimSpace(line), "\t")
		pkg, isTest := strings.CutSuffix(main, ".test")
		if !ok || !isTest {
			continue
		}
		for _, d := range strings.Fields(list) {
			if !strings.HasPrefix(d, "[") {
				deps[pkg] = append(deps[pkg], d)
			}
		}
	}
	return deps, nil
}

// reportChanged prints one line per result and the failures, and returns the exit
// code: 1 when a judged package fails a coverage rule, else 0.
func reportChanged(w io.Writer, results []changedResult) int {
	var failed []error
	for _, r := range results {
		fmt.Fprintln(w, r.line())
		if r.Err != nil {
			failed = append(failed, r.Err)
		}
	}
	if len(failed) == 0 {
		return 0
	}
	fmt.Fprintf(w, "changed-coverage: FAILED: %d of %d changed packages\n", len(failed), len(results))
	for _, line := range strings.Split(errors.Join(failed...).Error(), "\n") {
		fmt.Fprintf(w, "\t%s\n", line)
	}
	return 1
}
