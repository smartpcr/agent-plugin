//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	fslocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// Stage 9.3 (DH-S-47 47.1..47.8). Proofs, per the plan:
//   - publication set: golden. The real `harness-trace limits` command, built
//     from tools/harness-trace of this checkout, runs over a scratch copy of the
//     committed ledger and register; its listing must equal set.golden, its
//     stage rows the ledger's, and the hand-written pages 47.1..47.8 its rows;
//   - merged ledger: in-process ledger rows injected into a scratch repository,
//     once with every fragment and once with the K1 rows only;
//   - closure check: tempfs copies of the DH-S-47 exit table;
//   - product statements: the real tool pipeline on a virtual clock with the
//     real file tools over a temporary workspace;
//   - sandbox status: dsh built from this checkout, run on this host's lane
//     (Windows host or WSL), the platforms the 47.7 page describes.

const (
	kteStage       = "DH-S-47"
	kteD7Group     = "D-7"
	kteMacNotRun   = "not run (macos-return-stage)"
	kteUnitPrefix  = "UP-DEBT-limit.packages."
	kteStuckSess   = "s-kte-stuck"
	kteReadSess    = "s-kte-read"
	kteLatin1Bytes = "caf\xe9\n"
	kteWinRun      = "s47-win-4"
	kteWSLRun      = "s47-wsl-4"
)

// kteWait bounds every real-time wait; the tool scenario runs on the virtual
// clock and never sleeps.
const kteWait = 10 * time.Second

var kteD7Units = []string{
	"UP-DEBT-limit.packages.llm.llm-deepseek-account.4",
	"UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245",
}

// ktePages are the Stage 9.3 steps in order, with their hand-written pages.
var ktePages = []struct{ Num, Slug string }{
	{"47.1", "tools"},
	{"47.2", "llm"},
	{"47.3", "session-store"},
	{"47.4", "session-views"},
	{"47.5", "filesystem"},
	{"47.6", "execution"},
	{"47.7", "sandbox-ssh"},
	{"47.8", "ptc-workflow"},
}

var (
	kteBG    = context.Background()
	kteEpoch = time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
)

// kteRepoRoot is the repository root, five levels above this package.
func kteRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func kteReadRepo(rel string) (string, error) {
	root, err := kteRepoRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("the committed %s: %w", rel, err)
	}
	if len(b) == 0 {
		return "", fmt.Errorf("the committed %s is empty", rel)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

// kteGoEnv is the parent environment with the workspace off and GOFLAGS empty:
// tools/harness-trace is not part of the root go.work.
func kteGoEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			env = append(env, e)
		}
	}
	return append(env, "GOWORK=off", "GOFLAGS=")
}

func kteExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// The harness-trace command and dsh are built once per suite from this checkout.
var (
	kteBuildDir  string
	kteDirOnce   sync.Once
	kteDirErr    error
	kteTraceOnce sync.Once
	kteTraceBin  string
	kteTraceErr  error
	kteDshOnce   sync.Once
	kteDshBin    string
	kteDshErr    error
)

func kteBinDir() (string, error) {
	kteDirOnce.Do(func() { kteBuildDir, kteDirErr = os.MkdirTemp("", "dsh-kte-bin-*") })
	return kteBuildDir, kteDirErr
}

func kteGoBuild(dir string, env []string, out, pkg string) error {
	// No VCS stamp: a worktree checked out on Windows has no git status visible from WSL.
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", out, pkg)
	cmd.Dir, cmd.Env = dir, env
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s in %s: %v\n%s", pkg, dir, err, b)
	}
	return nil
}

func kteBuildTrace() (string, error) {
	kteTraceOnce.Do(func() {
		root, err := kteRepoRoot()
		if err == nil {
			var dir string
			if dir, err = kteBinDir(); err == nil {
				bin := filepath.Join(dir, kteExe("harness-trace"))
				if err = kteGoBuild(filepath.Join(root, "tools", "harness-trace"), kteGoEnv(), bin, "."); err == nil {
					kteTraceBin = bin
				}
			}
		}
		kteTraceErr = err
	})
	return kteTraceBin, kteTraceErr
}

func kteBuildDsh() (string, error) {
	kteDshOnce.Do(func() {
		root, err := kteRepoRoot()
		if err == nil {
			var dir string
			if dir, err = kteBinDir(); err == nil {
				bin := filepath.Join(dir, kteExe("dsh"))
				if err = kteGoBuild(filepath.Join(root, "src", "harness"), os.Environ(), bin, "./cmd/dsh"); err == nil {
					kteDshBin = bin
				}
			}
		}
		kteDshErr = err
	})
	return kteDshBin, kteDshErr
}

// kteTableCells splits one Markdown table line into trimmed cells; nil when the
// line is not a table row or is its separator.
func kteTableCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| ---") {
		return nil
	}
	parts := strings.Split(strings.Trim(line, "|"), "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// kteSection is the lines of md under heading, up to the next "## " heading.
func kteSection(md, heading string) []string {
	lines := strings.Split(md, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != heading {
			continue
		}
		var out []string
		for _, m := range lines[i+1:] {
			if strings.HasPrefix(m, "## ") {
				break
			}
			out = append(out, m)
		}
		return out
	}
	return nil
}

// kteLedgerRow is the part of a ledger row the scenarios read, with its line.
type kteLedgerRow struct {
	Unit        string `json:"unit"`
	Stage       string `json:"stage"`
	Class       string `json:"class"`
	Disposition string `json:"disposition"`
	Agent       string `json:"agent"`
	raw         string
}

// kteMember is one line of the set listing: group, id, class, platform, stage.
type kteMember struct{ Group, ID, Class, Platform, Stage string }

// kteRun is one run of a program: its exit code and streams.
type kteRun struct {
	code           int
	stdout, stderr string
}

// problems is the problem list `limits` writes to stderr after "N problems:".
func (r kteRun) problems() []string {
	var out []string
	in := false
	for _, l := range strings.Split(strings.ReplaceAll(r.stderr, "\r\n", "\n"), "\n") {
		if strings.HasSuffix(l, " problems:") {
			in = true
			continue
		}
		if p, ok := strings.CutPrefix(l, "  - "); in && ok {
			out = append(out, p)
		}
	}
	return out
}

func kteExec(dir string, env []string, bin string, args ...string) (kteRun, error) {
	ctx, cancel := context.WithTimeout(kteBG, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Env = dir, env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return kteRun{}, fmt.Errorf("%s %v: %v\n%s", filepath.Base(bin), args, err, errb.String())
	}
	return kteRun{cmd.ProcessState.ExitCode(), strings.ReplaceAll(out.String(), "\r\n", "\n"), errb.String()}, nil
}

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type kteState struct {
	dirs     []string
	cleanups []func()

	// publication set
	scratch string
	ledger  []kteLedgerRow
	slice   []kteLedgerRow
	run     kteRun
	members []kteMember

	// closure check
	record     string // the copy of the evidence record
	recordText string
	closure    kteRun

	// product statements
	root     *cordis.Context
	tab      scope.Table
	svc      tools.Service
	clk      *clock.Manual
	grace    time.Duration
	ws       string
	started  chan struct{}
	release  chan struct{}
	released bool
	late     chan struct{}
	stuck    tools.Result
	detached []tools.DetachedCall
	read     tools.Result

	// sandbox status
	dsh    string
	home   string
	status kteRun
}

func (s *kteState) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dsh-kte-*")
	if err != nil {
		return "", err
	}
	s.dirs = append(s.dirs, d)
	if real, err := filepath.EvalSymlinks(d); err == nil {
		d = real
	}
	return d, nil
}

func (s *kteState) close() {
	if s.release != nil && !s.released {
		close(s.release)
		s.released = true
	}
	// A detached body appends its late return to the session: let it land
	// before the session closes and the root is disposed.
	if s.svc != nil {
		timeout := time.After(kteWait)
	wait:
		for len(s.svc.Detached()) > 0 {
			select {
			case <-s.late:
			case <-timeout:
				break wait
			}
		}
	}
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	for _, d := range s.dirs {
		os.RemoveAll(d)
	}
}

// ---------------------------------------------------------------------------
// Publication set (golden) and merged ledger (in-process)
// ---------------------------------------------------------------------------

func kteCopy(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

const (
	kteLedgerRel   = "docs/harness/trace/ledger.jsonl"
	kteRegisterRel = "docs/harness/debt/carried-core.md"
)

// loadLedger reads the committed ledger and makes a scratch repository holding
// copies of the builder's inputs, so the pages it writes never touch the docs.
func (s *kteState) loadLedger(rel string) error {
	root, err := kteRepoRoot()
	if err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed ledger: %w", err)
	}
	defer f.Close()
	s.ledger = nil
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\uFEFF"))
		if line == "" {
			continue
		}
		var r kteLedgerRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return fmt.Errorf("%s:%d: %v", rel, n, err)
		}
		r.raw = line
		s.ledger = append(s.ledger, r)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if len(s.ledger) == 0 {
		return fmt.Errorf("%s holds no rows", rel)
	}
	if s.scratch, err = s.tempDir(); err != nil {
		return err
	}
	for _, in := range []string{kteLedgerRel, kteRegisterRel} {
		if err := kteCopy(filepath.Join(root, filepath.FromSlash(in)), filepath.Join(s.scratch, filepath.FromSlash(in))); err != nil {
			return fmt.Errorf("copying %s: %w", in, err)
		}
	}
	return nil
}

func (s *kteState) committedLedger(rel string) error { return s.loadLedger(rel) }

// limits runs `harness-trace limits` over the scratch repository and parses its
// listing.
func (s *kteState) limits(args ...string) (kteRun, error) {
	bin, err := kteBuildTrace()
	if err != nil {
		return kteRun{}, err
	}
	r, err := kteExec(s.scratch, kteGoEnv(), bin, append([]string{"limits", "-repo", s.scratch}, args...)...)
	if err != nil {
		return r, err
	}
	s.members = nil
	for i, line := range strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			return r, fmt.Errorf("listing line %d %q has %d fields, want 5\nstderr:\n%s", i+1, line, len(f), r.stderr)
		}
		s.members = append(s.members, kteMember{f[0], f[1], f[2], f[3], f[4]})
	}
	if len(s.members) == 0 {
		return r, fmt.Errorf("harness-trace limits listed no row (exit %d):\n%s", r.code, r.stderr)
	}
	return r, nil
}

func (s *kteState) builderRuns() error {
	var err error
	s.run, err = s.limits()
	return err
}

func (s *kteState) noProblem() error {
	if s.run.code != 0 || len(s.run.problems()) > 0 || !strings.HasSuffix(strings.TrimRight(s.run.stderr, "\r\n"), "ok") {
		return fmt.Errorf("the builder exited %d:\n%s", s.run.code, s.run.stderr)
	}
	return nil
}

func (s *kteState) setHolds(stage, platform, scope, d7 int) error {
	var gs, gp, gc, gd int
	for _, m := range s.members {
		if m.Group == kteD7Group {
			gd++
			continue
		}
		gs++
		switch m.Class {
		case "platform-limit":
			gp++
		case "scope-boundary":
			gc++
		}
	}
	if gs != stage || gp != platform || gc != scope || gd != d7 {
		return fmt.Errorf("the set holds %d %s rows (%d platform limits, %d scope boundaries) and %d D-7 rows; want %d (%d, %d) and %d",
			gs, kteStage, gp, gc, gd, stage, platform, scope, d7)
	}
	want := fmt.Sprintf("%s: %d rows (%d platform limits, %d scope boundaries) + %d D-7 rows", kteStage, stage, platform, scope, d7)
	if !strings.Contains(s.run.stderr, want) {
		return fmt.Errorf("the builder did not report %q:\n%s", want, s.run.stderr)
	}
	if want := fmt.Sprintf("publication set: %d ids", stage+d7); !strings.Contains(s.run.stderr, want) {
		return fmt.Errorf("the builder did not report %q:\n%s", want, s.run.stderr)
	}
	return nil
}

func (s *kteState) stageRowsAreLedger() error {
	ledger := map[string]kteLedgerRow{}
	for _, r := range s.ledger {
		if r.Stage == kteStage {
			ledger[r.Unit] = r
		}
	}
	set := map[string]bool{}
	for _, m := range s.members {
		if m.Group == kteD7Group {
			continue
		}
		set[m.ID] = true
		r, ok := ledger[m.ID]
		switch {
		case !ok:
			return fmt.Errorf("%s %s is not a %s row of the ledger", m.Group, m.ID, kteStage)
		case m.Stage != kteStage || m.Class != r.Class:
			return fmt.Errorf("%s is listed at stage %q, class %q; the ledger says %q, %q", m.ID, m.Stage, m.Class, r.Stage, r.Class)
		}
	}
	var missing []string
	for id := range ledger {
		if !set[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("%d %s rows of the ledger are not in the set: %v", len(missing), kteStage, missing)
	}
	return nil
}

func (s *kteState) memberOf(id, group string) error {
	var hits []kteMember
	for _, m := range s.members {
		if m.ID == id {
			hits = append(hits, m)
		}
	}
	if len(hits) != 1 || hits[0].Group != group {
		return fmt.Errorf("%s is listed %v, want once in group %s", id, hits, group)
	}
	return nil
}

func (s *kteState) countsAre(want string) error {
	parts := strings.Split(want, ",")
	if len(parts) != len(ktePages) {
		return fmt.Errorf("%d counts given for %d areas", len(parts), len(ktePages))
	}
	got := map[string]int{}
	for _, m := range s.members {
		got[m.Group]++
	}
	var bad []string
	for i, p := range ktePages {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil {
			return err
		}
		if got[p.Num] != n {
			bad = append(bad, fmt.Sprintf("%s: %d rows, want %d", p.Num, got[p.Num], n))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

var kteReCounts = regexp.MustCompile(`(\d+) rows: (\d+) platform limits? and (\d+) scope boundar(?:y|ies)`)

// handPagesMatch holds each hand-written page of 47.1..47.8 to the set: its
// stated counts, and its first table's rows with their class and platform.
func (s *kteState) handPagesMatch() error {
	for _, p := range ktePages {
		rel := "docs/harness/limits/" + p.Slug + ".md"
		page, err := kteReadRepo(rel)
		if err != nil {
			return err
		}
		want := map[string]kteMember{}
		var plat, scope int
		for _, m := range s.members {
			if m.Group == p.Num {
				want[m.ID] = m
				switch m.Class {
				case "platform-limit":
					plat++
				case "scope-boundary":
					scope++
				}
			}
		}
		c := kteReCounts.FindStringSubmatch(page)
		if c == nil || c[1] != strconv.Itoa(len(want)) || c[2] != strconv.Itoa(plat) || c[3] != strconv.Itoa(scope) {
			return fmt.Errorf("%s states %v, want %d rows: %d platform limits and %d scope boundaries", rel, c, len(want), plat, scope)
		}
		got := map[string]bool{}
		inTable := false
		for _, line := range strings.Split(page, "\n") {
			cells := kteTableCells(line)
			if !inTable {
				inTable = len(cells) > 3 && cells[0] == "Unit" && cells[1] == "Class" && cells[2] == "Platform"
				continue
			}
			if strings.TrimSpace(line) == "" {
				break
			}
			if cells == nil {
				continue
			}
			id := strings.Trim(cells[0], "` ")
			if !strings.HasPrefix(id, "UP-") {
				id = kteUnitPrefix + id
			}
			m, ok := want[id]
			switch {
			case !ok:
				return fmt.Errorf("%s lists %s, which is not a %s row of the set", rel, id, p.Num)
			case got[id]:
				return fmt.Errorf("%s lists %s twice", rel, id)
			case cells[1] != m.Class || strings.Trim(cells[2], "` ") != m.Platform:
				return fmt.Errorf("%s lists %s as %s on %s; the set says %s on %s", rel, id, cells[1], cells[2], m.Class, m.Platform)
			}
			got[id] = true
		}
		if len(got) != len(want) {
			return fmt.Errorf("%s lists %d rows, the set holds %d for %s", rel, len(got), len(want), p.Num)
		}
	}
	return nil
}

func (s *kteState) listingEqualsGolden(rel string) error {
	want, err := kteReadRepo(rel)
	if err != nil {
		return err
	}
	if s.run.stdout != want {
		return fmt.Errorf("the set listing differs from %s:\n--- got\n%s--- want\n%s", rel, s.run.stdout, want)
	}
	return nil
}

// injectedSlice keeps only the rows the builder publishes, DH-S-47 and the D-7
// ids, and checks that exactly one DH-S-47 row comes from another fragment.
func (s *kteState) injectedSlice(id, fragment string) error {
	if err := s.loadLedger(kteLedgerRel); err != nil {
		return err
	}
	s.slice = nil
	var others []string
	for _, r := range s.ledger {
		if r.Stage == kteStage || slices.Contains(kteD7Units, r.Unit) {
			s.slice = append(s.slice, r)
			if r.Stage == kteStage && r.Agent != fragment {
				others = append(others, r.Unit+" ("+r.Agent+")")
			}
		}
	}
	if len(others) != 1 || !strings.HasPrefix(others[0], id+" ") {
		return fmt.Errorf("precondition: the %s rows from a fragment other than %s are %v, want only %s", kteStage, fragment, others, id)
	}
	return nil
}

func (s *kteState) writeLedger(rows []kteLedgerRow) error {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.raw)
		b.WriteByte('\n')
	}
	return os.WriteFile(filepath.Join(s.scratch, filepath.FromSlash(kteLedgerRel)), []byte(b.String()), 0o644)
}

func (s *kteState) runOverSlice() error {
	if err := s.writeLedger(s.slice); err != nil {
		return err
	}
	return s.builderRuns()
}

func (s *kteState) runOverFragment(fragment string) error {
	var rows []kteLedgerRow
	for _, r := range s.slice {
		if r.Stage != kteStage || r.Agent == fragment {
			rows = append(rows, r)
		}
	}
	if len(rows) != len(s.slice)-1 {
		return fmt.Errorf("the %s rows of the slice drop %d rows, want 1", fragment, len(s.slice)-len(rows))
	}
	if err := s.writeLedger(rows); err != nil {
		return err
	}
	return s.builderRuns()
}

func (s *kteState) inSet(id string) error {
	for _, m := range s.members {
		if m.ID == id {
			return nil
		}
	}
	return fmt.Errorf("%s is not in the set", id)
}

func (s *kteState) notInSet(id string) error {
	if s.inSet(id) == nil {
		return fmt.Errorf("%s is in the set", id)
	}
	return nil
}

func (s *kteState) failsReporting(msg string) error {
	if s.run.code == 0 {
		return fmt.Errorf("the builder passed:\n%s", s.run.stderr)
	}
	if !slices.Contains(s.run.problems(), msg) {
		return fmt.Errorf("the builder did not report %q:\n%s", msg, s.run.stderr)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Closure check (tempfs)
// ---------------------------------------------------------------------------

// kteOwnRun is an observation cell citing a run of the row's own platform: the
// macOS half reads not run (D-2).
func kteOwnRun(plat string) string {
	switch plat {
	case "windows":
		return "`" + kteWinRun + "`"
	case "linux+windows":
		return "`" + kteWSLRun + "`, `" + kteWinRun + "`"
	case "macos+windows":
		return "`" + kteWinRun + "`; " + kteMacNotRun
	case "macos":
		return kteMacNotRun
	}
	return "`" + kteWSLRun + "`"
}

// kteSetObservation rewrites the observation cell of unit in md's exit table.
func kteSetObservation(md, unit, cell string) (string, error) {
	lines := strings.Split(md, "\n")
	in, hits := false, 0
	for i, l := range lines {
		if strings.HasPrefix(l, "## ") {
			in = strings.TrimSpace(l) == "## Exit table"
			continue
		}
		cells := kteTableCells(l)
		if !in || len(cells) != 7 || strings.Trim(cells[0], "` ") != unit {
			continue
		}
		cells[6] = cell
		lines[i] = "| " + strings.Join(cells, " | ") + " |"
		hits++
	}
	if hits != 1 {
		return "", fmt.Errorf("the exit table has %d rows for %s, want 1", hits, unit)
	}
	return strings.Join(lines, "\n"), nil
}

func (s *kteState) platformOf(unit string) (string, error) {
	for _, m := range s.members {
		if m.ID == unit {
			return m.Platform, nil
		}
	}
	return "", fmt.Errorf("%s is not in the publication set", unit)
}

func (s *kteState) exitTableCopy(rel string) error {
	if err := s.loadLedger(kteLedgerRel); err != nil {
		return err
	}
	if err := s.builderRuns(); err != nil {
		return err
	}
	md, err := kteReadRepo(rel)
	if err != nil {
		return err
	}
	n := 0
	for _, m := range s.members {
		if m.Group != "47.7" {
			continue
		}
		if md, err = kteSetObservation(md, m.ID, kteOwnRun(m.Platform)); err != nil {
			return err
		}
		n++
	}
	if n == 0 {
		return errors.New("the set holds no 47.7 row")
	}
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	s.record, s.recordText = filepath.Join(dir, "DH-S-47.md"), md
	return os.WriteFile(s.record, []byte(md), 0o644)
}

func (s *kteState) copyRecordsRuns(id1, p1, id2, p2 string) error {
	runs := map[string]string{}
	for _, l := range kteSection(s.recordText, "## Observations") {
		if c := kteTableCells(l); len(c) == 4 {
			runs[strings.Trim(c[0], "` ")] = c[1]
		}
	}
	for _, w := range [][2]string{{id1, p1}, {id2, p2}} {
		if runs[w[0]] != w[1] {
			return fmt.Errorf("the observations record run %s on %q, want %q", w[0], runs[w[0]], w[1])
		}
	}
	return nil
}

func (s *kteState) rowReads(plat, unit, cell string) error {
	got, err := s.platformOf(unit)
	if err != nil {
		return err
	}
	if got != plat {
		return fmt.Errorf("precondition: %s is a %s row, not %s", unit, got, plat)
	}
	md, err := kteSetObservation(s.recordText, unit, cell)
	if err != nil {
		return err
	}
	s.recordText = md
	return os.WriteFile(s.record, []byte(md), 0o644)
}

func (s *kteState) closureRuns(step string) error {
	r, err := s.limits("-evidence", s.record, "-steps", step)
	s.closure = r
	return err
}

func (s *kteState) closureFails(n int) error {
	if s.closure.code == 0 {
		return fmt.Errorf("the closure check passed:\n%s", s.closure.stderr)
	}
	if p := s.closure.problems(); len(p) != n {
		return fmt.Errorf("the closure check names %d problems, want %d: %q", len(p), n, p)
	}
	return nil
}

func (s *kteState) aProblemSays(prefix string) error {
	for _, p := range s.closure.problems() {
		if strings.HasPrefix(p, prefix) {
			return nil
		}
	}
	return fmt.Errorf("no problem starts %q: %q", prefix, s.closure.problems())
}

func (s *kteState) closurePasses() error {
	if s.closure.code != 0 || !strings.HasSuffix(strings.TrimRight(s.closure.stderr, "\r\n"), "ok") {
		return fmt.Errorf("the closure check exited %d:\n%s", s.closure.code, s.closure.stderr)
	}
	return nil
}

var kteReNoRun = regexp.MustCompile(`^(\S+): no observation run id \(\S+ row\)$`)

// committedPendingOnly runs the closure check over an unchanged copy of the
// committed record: it passes, or each problem is a row still pending label.
func (s *kteState) committedPendingOnly(label string) error {
	const rel = "docs/stories/harness-DSH-M4/evidence/DH-S-47.md"
	md, err := kteReadRepo(rel)
	if err != nil {
		return err
	}
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "DH-S-47.md")
	if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
		return err
	}
	var steps []string
	for _, p := range ktePages {
		steps = append(steps, p.Num)
	}
	r, err := s.limits("-evidence", path, "-steps", strings.Join(steps, ","))
	if err != nil {
		return err
	}
	if r.code == 0 {
		return nil
	}
	cells := map[string]string{}
	for _, l := range kteSection(md, "## Exit table") {
		if c := kteTableCells(l); len(c) == 7 {
			cells[strings.Trim(c[0], "` ")] = c[6]
		}
	}
	probs := r.problems()
	if len(probs) == 0 {
		return fmt.Errorf("the closure check of %s exited %d without a problem:\n%s", rel, r.code, r.stderr)
	}
	for _, p := range probs {
		m := kteReNoRun.FindStringSubmatch(p)
		if m == nil {
			return fmt.Errorf("the closure check of %s names %q, which is not a row waiting for its run", rel, p)
		}
		if !strings.Contains(cells[m[1]], label) {
			return fmt.Errorf("%s has no run id and reads %q, not %q", m[1], cells[m[1]], label)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Product statements (tempfs, real tool pipeline)
// ---------------------------------------------------------------------------

type kteNoIn struct{}

type kteBatch struct {
	res tools.BatchResult
	err error
}

type kteDirs struct{ root string }

func (d kteDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d kteDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d kteDirs) Path() (string, error) { return d.root, nil }
func (d kteDirs) Root() (string, error) { return d.root, nil }

// kteLateLog signals late on each tool/late-return append once it is stored.
type kteLateLog struct {
	session.Handle
	late chan<- struct{}
}

func (l kteLateLog) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	rc, err := l.Handle.Append(ctx, d)
	if d.Type() == tools.LateReturnType.Name() {
		select {
		case l.late <- struct{}{}:
		default:
		}
	}
	return rc, err
}

func (s *kteState) toolPipeline(graceS int) error {
	s.clk, s.grace, s.late = clock.NewManual(kteEpoch), time.Duration(graceS)*time.Second, make(chan struct{}, 1)
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	s.cleanups = append(s.cleanups, root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err != nil {
		return err
	}
	if err := f.Wait(); err != nil {
		return err
	}
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) error {
		var err error
		s.tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		return err
	}
	s.root = root
	s.svc = core.NewWith(root, s.tab, core.Config{Clock: s.clk, Grace: s.grace, Checkpoint: checkpoint.Default{}})
	if s.ws, err = s.tempDir(); err != nil {
		return err
	}
	wd := kteDirs{s.ws}
	o := ops.New(root, fslocal.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
	_, err = fstools.Mount(root, s.svc, o, nil, fstools.Config{})
	return err
}

func (s *kteState) stuckTool(name string, deadlineS int) error {
	s.started, s.release = make(chan struct{}, 1), make(chan struct{})
	started, release := s.started, s.release
	_, err := s.svc.Register(s.root, tools.Define(tools.Spec[kteNoIn, string]{
		Name: name, Description: "Ignores cancellation.", Timeout: time.Duration(deadlineS) * time.Second,
		Run: func(context.Context, kteNoIn, tools.Run) (string, error) {
			started <- struct{}{}
			<-release
			return "late value", nil
		},
	}))
	return err
}

func (s *kteState) latin1File(name string) error {
	return os.WriteFile(filepath.Join(s.ws, name), []byte(kteLatin1Bytes), 0o644)
}

// openStep opens a session whose step's assistant message asks for calls.
func (s *kteState) openStep(id string, calls []tools.CallRequest) (session.Handle, error) {
	h, err := session.NewService(s.root, memstore.New(), session.Config{}).Create(kteBG, nil, session.CreateOptions{Header: session.Header{ID: id}})
	if err != nil {
		return nil, fmt.Errorf("create the session: %w", err)
	}
	s.cleanups = append(s.cleanups, func() { _ = h.Close(kteBG) })
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		return nil, err
	}
	var uses []vocab.Block
	for _, c := range calls {
		uses = append(uses, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(c.Arguments)))
	}
	asked, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, uses...)
	if err != nil {
		return nil, err
	}
	for _, mk := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}) },
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
		},
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
		},
	} {
		d, err := mk()
		if err != nil {
			return nil, err
		}
		if _, err := h.Append(kteBG, d); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// start runs one batch on its own goroutine, as the step's executor would.
func (s *kteState) start(ctx context.Context, id string, calls ...tools.CallRequest) (<-chan kteBatch, error) {
	h, err := s.openStep(id, calls)
	if err != nil {
		return nil, err
	}
	v, err := s.svc.Resolve(kteBG, tools.Target{Agent: agent.Ref{Session: session.ID(id), Incarnation: 1}})
	if err != nil {
		return nil, err
	}
	out := make(chan kteBatch, 1)
	go func() {
		defer v.Release()
		res, err := s.svc.ExecuteBatch(ctx, tools.Batch{View: v, Log: kteLateLog{Handle: h, late: s.late}, Calls: calls})
		out <- kteBatch{res, err}
	}()
	return out, nil
}

func kteAwait(out <-chan kteBatch) (tools.Result, error) {
	select {
	case b := <-out:
		if b.err != nil {
			return tools.Result{}, fmt.Errorf("execute the batch: %w", b.err)
		}
		if len(b.res.Results) != 1 {
			return tools.Result{}, fmt.Errorf("%d results for one call", len(b.res.Results))
		}
		return b.res.Results[0], nil
	case <-time.After(kteWait):
		return tools.Result{}, errors.New("the batch is still held by its call")
	}
}

// cancelStuck cancels the turn while the body runs, then lets the grace end on
// the virtual clock: the body ignores both, so the call is answered detached.
func (s *kteState) cancelStuck(name string) error {
	ctx, cancel := context.WithCancel(kteBG)
	defer cancel()
	out, err := s.start(ctx, kteStuckSess, tools.CallRequest{ID: "c1", Name: name, Arguments: `{}`})
	if err != nil {
		return err
	}
	select {
	case <-s.started:
	case <-time.After(kteWait):
		return fmt.Errorf("the body of %s never started", name)
	}
	if !s.clk.BlockUntil(1, kteWait) {
		return fmt.Errorf("the virtual clock has %d waiters, want the deadline's", s.clk.Waiters())
	}
	cancel()
	if !s.clk.BlockUntil(2, kteWait) {
		return fmt.Errorf("the virtual clock has %d waiters, want the deadline's and the cancellation's grace", s.clk.Waiters())
	}
	select {
	case b := <-out:
		return fmt.Errorf("the batch ended before the grace: %+v", b)
	default:
	}
	s.clk.Advance(s.grace)
	if s.stuck, err = kteAwait(out); err != nil {
		return err
	}
	s.detached = s.svc.Detached()
	return nil
}

func (s *kteState) readFile(name string) error {
	args, err := json.Marshal(map[string]any{"file_path": filepath.Join(s.ws, name)})
	if err != nil {
		return err
	}
	out, err := s.start(kteBG, kteReadSess, tools.CallRequest{ID: "c1", Name: fstools.ReadName, Arguments: string(args)})
	if err != nil {
		return err
	}
	s.read, err = kteAwait(out)
	return err
}

func (s *kteState) stuckResult(name, code, cause, words string) error {
	r := s.stuck
	if r.Name != name || !r.IsError || string(r.Code) != code || string(r.Cause) != cause || r.Stage != tools.StageBody ||
		!strings.Contains(r.Text, "the turn was cancelled") || !strings.Contains(r.Text, words) {
		return fmt.Errorf("the call of %s: %+v, want %s (cause %s) saying the turn was cancelled and %q", name, r, code, cause, words)
	}
	return nil
}

func (s *kteState) listedDetached(name string) error {
	if len(s.detached) != 1 || s.detached[0].Tool != name || s.detached[0].CallID != "c1" {
		return fmt.Errorf("Detached = %+v, want %s/c1", s.detached, name)
	}
	return nil
}

func (s *kteState) pageQuotes(rel, words, unit string) error {
	page, err := kteReadRepo(rel)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(page, "\n") {
		if c := kteTableCells(l); len(c) > 0 && strings.Trim(c[0], "` ") == unit {
			if !strings.Contains(l, `"`+words+`"`) {
				return fmt.Errorf("the %s row of %s does not quote %q:\n%s", unit, rel, words, l)
			}
			return nil
		}
	}
	return fmt.Errorf("%s has no row for %s", rel, unit)
}

func (s *kteState) readFails(words string) error {
	r := s.read
	if r.Name != fstools.ReadName || !r.IsError || !strings.Contains(r.Text, words) {
		return fmt.Errorf("read_file of the Latin-1 file: %+v, want an error saying %q", r, words)
	}
	return nil
}

func (s *kteState) latin1Unchanged() error {
	b, err := os.ReadFile(filepath.Join(s.ws, "latin1.txt"))
	if err != nil {
		return err
	}
	if string(b) != kteLatin1Bytes {
		return fmt.Errorf("the Latin-1 file now holds %q", b)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Sandbox status (service:windows-host, service:linux-wsl)
// ---------------------------------------------------------------------------

// ktePlatform is the word the 47.7 page uses for this host's lane.
func ktePlatform() (string, error) {
	switch runtime.GOOS {
	case "windows":
		return "Windows", nil
	case "linux":
		return "Linux", nil
	}
	return "", fmt.Errorf("%s is not a lane of this scenario: macOS is not run until its return stage (D-2)", runtime.GOOS)
}

func (s *kteState) dshBuilt() error {
	if _, err := ktePlatform(); err != nil {
		return err
	}
	var err error
	s.dsh, err = kteBuildDsh()
	return err
}

// freshHome seeds the home the verdict depends on. On Linux the home does not
// exist yet (s47-wsl-2), the 47.7 page's "Linux before the home exists"; with an
// existing home the same host reports Full (s47-wsl-4). On Windows the home holds
// only a user layer that lengthens the restricted-token probe (s47-win-4), so a
// loaded host does not fall to Unconfined under the 5 s default (s47-win-1).
func (s *kteState) freshHome(seconds int) error {
	if seconds <= 0 {
		return fmt.Errorf("probeTimeout %ds is not a positive duration", seconds)
	}
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	s.home = filepath.Join(dir, "home")
	if runtime.GOOS != "windows" {
		return nil
	}
	layer := filepath.Join(s.home, "config", "layer.yml")
	if err := os.MkdirAll(filepath.Dir(layer), 0o755); err != nil {
		return err
	}
	timeout := int64(time.Duration(seconds) * time.Second)
	return os.WriteFile(layer, []byte("- id: sandbox.local\n  merge:\n    probeTimeout: "+strconv.FormatInt(timeout, 10)+"\n"), 0o644)
}

func (s *kteState) statusRuns(command string) error {
	if s.home == "" {
		return errors.New("no home was seeded for dsh")
	}
	var err error
	s.status, err = s.dshRun(command)
	return err
}

func (s *kteState) dshRun(command string) (kteRun, error) {
	words := strings.Fields(command)
	if len(words) < 2 || words[0] != "dsh" {
		return kteRun{}, fmt.Errorf("%q is not a dsh command", command)
	}
	cwd, err := s.tempDir()
	if err != nil {
		return kteRun{}, err
	}
	return kteExec(cwd, os.Environ(), s.dsh, append([]string{"--home", s.home}, words[1:]...)...)
}

func (s *kteState) statusState(state string) error {
	if s.status.code != 0 {
		return fmt.Errorf("dsh sandbox status exited %d:\n%s\n%s", s.status.code, s.status.stdout, s.status.stderr)
	}
	if want := "state:   " + state + "\n"; !strings.HasPrefix(s.status.stdout, want) {
		return fmt.Errorf("dsh sandbox status does not start %q:\n%s", want, s.status.stdout)
	}
	return nil
}

type kteExposure struct{ Line, Where string }

// pageExposures is the 47.7 page's table of the exposures the report can list,
// and the statement the page quotes.
func kteExposures(rel string) (map[string]kteExposure, string, error) {
	page, err := kteReadRepo(rel)
	if err != nil {
		return nil, "", err
	}
	out := map[string]kteExposure{}
	var statement string
	for _, l := range kteSection(page, "## What `dsh sandbox status` reports") {
		if q, ok := strings.CutPrefix(l, "> "); ok && statement == "" {
			statement = strings.TrimSpace(q)
		}
		c := kteTableCells(l)
		if len(c) != 3 || c[0] == "Effect" || !strings.HasPrefix(c[0], "`") {
			continue
		}
		out[strings.Trim(c[0], "`")] = kteExposure{c[1], c[2]}
	}
	if len(out) == 0 || statement == "" {
		return nil, "", fmt.Errorf("%s has no exposure table or no quoted statement", rel)
	}
	return out, statement, nil
}

// kteReport is the parts of the text report the scenario reads.
type kteReport struct {
	head   []string          // effects named on the missing: and exposed: lines
	listed map[string]string // effect -> line under exposures:
	order  []string
}

func kteParseReport(out string) (kteReport, error) {
	r := kteReport{listed: map[string]string{}}
	lines := strings.Split(out, "\n")
	for _, l := range lines {
		for _, key := range []string{"missing: ", "exposed: "} {
			if v, ok := strings.CutPrefix(l, key); ok && v != "none" {
				for _, e := range strings.Split(v, ", ") {
					if !slices.Contains(r.head, e) {
						r.head = append(r.head, e)
					}
				}
			}
		}
	}
	block := false
	for _, l := range lines {
		if l == "exposures:" {
			block = true
			continue
		}
		if !block {
			continue
		}
		body, ok := strings.CutPrefix(l, "  ")
		if !ok {
			break
		}
		e, text, ok := strings.Cut(body, ": ")
		if !ok {
			return r, fmt.Errorf("exposure line %q has no effect", l)
		}
		if _, dup := r.listed[e]; dup {
			return r, fmt.Errorf("exposure %s is listed twice", e)
		}
		r.listed[e] = text
		r.order = append(r.order, e)
	}
	return r, nil
}

func (s *kteState) exposureLines(rel string) error {
	page, _, err := kteExposures(rel)
	if err != nil {
		return err
	}
	r, err := kteParseReport(s.status.stdout)
	if err != nil {
		return err
	}
	if len(r.order) == 0 {
		return fmt.Errorf("the report lists no exposure:\n%s", s.status.stdout)
	}
	a, b := slices.Clone(r.head), slices.Clone(r.order)
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		return fmt.Errorf("the report names %v missing or exposed but lists %v:\n%s", r.head, r.order, s.status.stdout)
	}
	for _, e := range r.order {
		want, ok := page[e]
		if !ok {
			return fmt.Errorf("the report lists %s, which %s does not", e, rel)
		}
		if r.listed[e] != want.Line {
			return fmt.Errorf("the report says %s: %q; %s says %q", e, r.listed[e], rel, want.Line)
		}
	}
	return nil
}

func (s *kteState) exposuresOnPlatform() error {
	const rel = "docs/harness/limits/sandbox-ssh.md"
	plat, err := ktePlatform()
	if err != nil {
		return err
	}
	page, _, err := kteExposures(rel)
	if err != nil {
		return err
	}
	r, err := kteParseReport(s.status.stdout)
	if err != nil {
		return err
	}
	for _, e := range r.order {
		if !strings.Contains(page[e].Where, plat) {
			return fmt.Errorf("the report lists %s, which %s places on %q, not %s", e, rel, page[e].Where, plat)
		}
	}
	if plat == "Windows" {
		var want []string
		for e, x := range page {
			if strings.Contains(x.Where, plat) {
				want = append(want, e)
			}
		}
		got := slices.Clone(r.order)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			return fmt.Errorf("on Windows the report lists %v; %s places %v there", got, rel, want)
		}
	}
	return nil
}

func (s *kteState) lastLineIsStatement() error {
	const rel = "docs/harness/limits/sandbox-ssh.md"
	_, quoted, err := kteExposures(rel)
	if err != nil {
		return err
	}
	if quoted != sandbox.Unaudited {
		return fmt.Errorf("%s quotes %q; the product's statement is %q", rel, quoted, sandbox.Unaudited)
	}
	if want := "\n\n" + sandbox.Unaudited + "\n"; !strings.HasSuffix(s.status.stdout, want) {
		return fmt.Errorf("the report does not end with a blank line and the statement:\n%s", s.status.stdout)
	}
	return nil
}

func (s *kteState) jsonStatement(command string) error {
	r, err := s.dshRun(command)
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("%s exited %d:\n%s\n%s", command, r.code, r.stdout, r.stderr)
	}
	var doc struct {
		State     string `json:"state"`
		Statement string `json:"statement"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
		return fmt.Errorf("%s: %v\n%s", command, err, r.stdout)
	}
	if doc.Statement != sandbox.Unaudited {
		return fmt.Errorf("%s carries statement %q, want %q", command, doc.Statement, sandbox.Unaudited)
	}
	if !strings.EqualFold(doc.State, string(sandbox.StatePartial)) {
		return fmt.Errorf("%s reports state %q, want %s", command, doc.State, sandbox.StatePartial)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

func InitializeScenario_signed_release_and_known_limits_known_limit_rows_of_tools_sessions_and_execution(ctx *godog.ScenarioContext) {
	s := &kteState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.close()
		return c, err
	})

	ctx.Step(`^the committed ledger "([^"]+)" and its register in a scratch repository$`, s.committedLedger)
	ctx.Step(`^the publication-set builder runs$`, s.builderRuns)
	ctx.Step(`^the builder reports no problem$`, s.noProblem)
	ctx.Step(`^the set holds (\d+) DH-S-47 rows, (\d+) platform limits and (\d+) scope boundaries, plus (\d+) D-7 rows$`, s.setHolds)
	ctx.Step(`^the DH-S-47 rows of the set are exactly the DH-S-47 rows of the committed ledger$`, s.stageRowsAreLedger)
	ctx.Step(`^"([^"]+)" is a member of group "([^"]+)"$`, s.memberOf)
	ctx.Step(`^the counts of 47\.1, 47\.2, 47\.3, 47\.4, 47\.5, 47\.6, 47\.7 and 47\.8 are "([^"]+)"$`, s.countsAre)
	ctx.Step(`^each hand-written page of 47\.1\.\.47\.8 states its counts and lists exactly its rows with their class and platform$`, s.handPagesMatch)
	ctx.Step(`^the set listing equals the committed golden "([^"]+)"$`, s.listingEqualsGolden)

	ctx.Step(`^an injected ledger slice of the DH-S-47 and D-7 rows in which only "([^"]+)" comes from a fragment other than "([^"]+)"$`, s.injectedSlice)
	ctx.Step(`^the builder runs over the slice$`, s.runOverSlice)
	ctx.Step(`^the builder runs over the slice with only the "([^"]+)" rows of DH-S-47$`, s.runOverFragment)
	ctx.Step(`^"([^"]+)" is in the set$`, s.inSet)
	ctx.Step(`^"([^"]+)" is not in the set$`, s.notInSet)
	ctx.Step(`^the builder fails reporting "([^"]+)"$`, s.failsReporting)

	ctx.Step(`^a copy of the exit table of "([^"]+)" in a temporary directory, every 47\.7 row citing a run of its own platform$`, s.exitTableCopy)
	ctx.Step(`^the copy records run "([^"]+)" on "([^"]+)" and run "([^"]+)" on "([^"]+)"$`, s.copyRecordsRuns)
	ctx.Step(`^in the copy the (\S+) row "([^"]+)" reads "([^"]+)"$`, s.rowReads)
	ctx.Step(`^the closure check runs over step (\S+) of the copy$`, s.closureRuns)
	ctx.Step(`^the closure check fails with exactly (\d+) problems$`, s.closureFails)
	ctx.Step(`^a problem says "([^"]+)"$`, s.aProblemSays)
	ctx.Step(`^the closure check passes$`, s.closurePasses)
	ctx.Step(`^over the committed record the closure check of 47\.1\.\.47\.8 names only rows that read "([^"]+)"$`, s.committedPendingOnly)

	ctx.Step(`^the real tool pipeline on a virtual clock with a (\d+)s grace and the file tools over a workspace in a temporary directory$`, s.toolPipeline)
	ctx.Step(`^a detached fake tool "([^"]+)" with a (\d+)s deadline that ignores cancellation$`, s.stuckTool)
	ctx.Step(`^a Latin-1 file "([^"]+)" in the workspace$`, s.latin1File)
	ctx.Step(`^the call of "([^"]+)" is cancelled and the grace ends$`, s.cancelStuck)
	ctx.Step(`^read_file opens "([^"]+)"$`, s.readFile)
	ctx.Step(`^the result of "([^"]+)" is "([^"]+)" with cause "([^"]+)" and contains "([^"]+)"$`, s.stuckResult)
	ctx.Step(`^"([^"]+)" is listed as detached$`, s.listedDetached)
	ctx.Step(`^the page "([^"]+)" quotes "([^"]+)" for "([^"]+)"$`, s.pageQuotes)
	ctx.Step(`^the read fails with "([^"]+)"$`, s.readFails)
	ctx.Step(`^the Latin-1 file is unchanged$`, s.latin1Unchanged)

	ctx.Step(`^dsh built from this checkout for this host's lane$`, s.dshBuilt)
	ctx.Step(`^a fresh home that on Linux does not exist yet \(as in s47-wsl-2\) and on Windows holds only a user layer that sets sandbox\.local probeTimeout to (\d+)s \(as in s47-win-4\)$`, s.freshHome)
	ctx.Step(`^"(dsh sandbox status)" runs with that home$`, s.statusRuns)
	ctx.Step(`^it exits 0 and reports the state "([^"]+)"$`, s.statusState)
	ctx.Step(`^it lists one exposure line per effect it names missing or exposed, in the words of the page "([^"]+)"$`, s.exposureLines)
	ctx.Step(`^every exposure it lists is one that page places on this platform, and on Windows every one it places there$`, s.exposuresOnPlatform)
	ctx.Step(`^its last line is the DH-ADR-SANDBOX-11 statement that page quotes$`, s.lastLineIsStatement)
	ctx.Step(`^"(dsh sandbox status --json)" carries the same statement$`, s.jsonStatement)
}

func TestE2E_signed_release_and_known_limits_known_limit_rows_of_tools_sessions_and_execution(t *testing.T) {
	t.Cleanup(func() {
		if kteBuildDir != "" {
			os.RemoveAll(kteBuildDir)
		}
	})
	suite := godog.TestSuite{
		Name:                "signed_release_and_known_limits_known_limit_rows_of_tools_sessions_and_execution",
		ScenarioInitializer: InitializeScenario_signed_release_and_known_limits_known_limit_rows_of_tools_sessions_and_execution,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"signed_release_and_known_limits_known_limit_rows_of_tools_sessions_and_execution.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("known limit rows of tools, sessions and execution scenarios failed")
	}
}
