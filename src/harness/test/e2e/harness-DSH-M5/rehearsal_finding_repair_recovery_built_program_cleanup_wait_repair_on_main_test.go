//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 23.4 (P-278): the e2e suite of the built program clean-up repair on main.
// Scenario 1 calls dshbin's clean-up in this checkout from a test of its own, which an
// overlay adds to the package. Scenario 2 reads the PR's diff with git alone. Scenario 3
// reads the PR live (P-87 (3)) and holds its block to git. The command runner, the gh
// reads and the step trace are Stage 22.1's (mcr).

const (
	bcwFeature = "rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main.feature"
	bcwBranch  = "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-built-program-cleanup-wait-repair-on-main"
	bcwE2E     = "src/harness/test/e2e/harness-DSH-M5/rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main"
	bcwHeading = "### Built program clean-up (P-278)"

	// The PR is merged, so its head X is fixed. Scenario 3 holds it to what gh reports.
	bcwPR = 1050
	bcwX  = "ea314ac2307e36b57e72444ec368c370aa4fdd0b"

	bcwDir     = "src/harness/internal/testkit/dshbin/"
	bcwProgram = bcwDir + "dshbin.go"
	bcwTests   = bcwDir + "dshbin_windows_test.go"

	bcwWaits, bcwStays    = "TestCleanUpWaitsForAHeldProgram", "TestCleanUpFailsWhenTheProgramStaysHeld"
	bcwCatalogue, bcwHome = "TestReleaseWebServesTheCatalogue", "TestRemoveHomeWaitsForAHeldDatabase"

	// P-222 (3)'s command.
	bcwCommand = "GOWORK=off go -C src/harness test -tags= -race -v -count=3 -timeout 30m -run '^(" + bcwCatalogue + "|" + bcwHome + ")$' ./internal/boot/builtin"
	bcwMarker  = "[launch token redacted, P-250 (4) (6)]"

	bcwHold, bcwShort = 3 * time.Second, 200 * time.Millisecond
)

// bcwLines is P-280 (2): the one line its repair adds to each of three files.
var bcwLines = map[string]string{
	"src/harness/internal/testkit/browser/browser_chromium_test.go":           "//lint:ignore scenarioimport tests the kit's own browser driver, which testkit/scenario wraps, so it bounds its wait with internal/testkit/procwait",
	"src/harness/internal/testkit/scenarios/xforge_browser_scenario_test.go":  "//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go",
	"src/harness/internal/testkit/scenarios/xforge_requests_scenario_test.go": "//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go",
}

var bcw *mcrSuite

// ---- scenario 1: the clean-up on a program held open ----

// bcwProbe is a test in package dshbin. It holds a dsh.exe open, calls the clean-up and
// prints what it saw; the steps judge that.
const bcwProbe = `package dshbin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBcwProbe(t *testing.T) {
	probe := func(name string, code int, limit, hold time.Duration) {
		t.Run(name, func(t *testing.T) {
			build := filepath.Join(t.TempDir(), "dshbin")
			program := filepath.Join(build, "build-1", "dsh.exe")
			if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(program, []byte("a program"), 0o600); err != nil {
				t.Fatal(err)
			}
			held, err := os.Open(program)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			out, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			mu.Lock()
			before := dir
			dir = build
			mu.Unlock()
			stderr := os.Stderr
			os.Stderr = out
			defer func() {
				os.Stderr = stderr
				mu.Lock()
				dir = before
				mu.Unlock()
			}()
			start := time.Now()
			if hold > 0 {
				defer time.AfterFunc(hold, func() { held.Close() }).Stop()
			}
			status := cleanUp(code, limit)
			took := time.Since(start)
			there := func() bool { _, err := os.Stat(program); return err == nil }
			gone := func() bool { _, err := os.Stat(build); return os.IsNotExist(err) }
			r := map[string]any{"Name": name, "Status": status, "Took": took, "Build": build, "There": there(), "Gone": gone()}
			printed, err := os.ReadFile(out.Name())
			if err != nil {
				t.Fatal(err)
			}
			r["Stderr"] = string(printed)
			held.Close()
			if err := os.RemoveAll(build); err != nil {
				t.Error(err)
			}
			r["Removed"] = gone()
			line, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Printf("\nbcw: %s\n", line)
		})
	}
	probe("late", 0, time.Minute, 3*time.Second)
	probe("held0", 0, 200*time.Millisecond, 0)
	probe("held3", 3, 200*time.Millisecond, 0)
}
`

type bcwSeen struct {
	Name, Build, Stderr  string
	Status               int
	Took                 time.Duration
	There, Gone, Removed bool
}

func bcwReports(r mcrRun, names ...string) (map[string]bcwSeen, error) {
	if err := ptsZero(r); err != nil {
		return nil, err
	}
	all := map[string]bcwSeen{}
	for _, l := range ptsLines(r) {
		if j, ok := strings.CutPrefix(l, "bcw: "); ok {
			var s bcwSeen
			if err := json.Unmarshal([]byte(j), &s); err != nil {
				return nil, fmt.Errorf("%s: %w", l, err)
			}
			fmt.Printf("    | %s\n", l)
			all[s.Name] = s
		}
	}
	if got := slices.Sorted(maps.Keys(all)); !slices.Equal(got, names) {
		return nil, fmt.Errorf("the clean-ups %q reported, want %q:\n%s", got, names, r.out)
	}
	return all, nil
}

func bcwReleased(s bcwSeen) error {
	if s.Status != 0 || s.Took < bcwHold || !s.Gone {
		return fmt.Errorf("the clean-up returned %d after %s, directory gone %t; want 0 after at least %s and the directory gone", s.Status, s.Took, s.Gone, bcwHold)
	}
	if !strings.HasPrefix(s.Stderr, "dshbin: "+s.Build+" was removed after ") || strings.Count(s.Stderr, "\n") != 1 {
		return fmt.Errorf("stderr is %q, want one line that %s was removed after a wait", s.Stderr, s.Build)
	}
	return nil
}

func bcwRefused(s bcwSeen, want int) error {
	if s.Status != want || s.Took < bcwShort {
		return fmt.Errorf("%s: the clean-up returned %d after %s, want %d after at least %s", s.Name, s.Status, s.Took, want, bcwShort)
	}
	if !strings.HasPrefix(s.Stderr, "dshbin: removing "+s.Build+": ") || !strings.Contains(s.Stderr, "dsh.exe") || strings.Count(s.Stderr, "\n") != 1 {
		return fmt.Errorf("%s: stderr is %q, want one line \"dshbin: removing\" that names the dsh.exe", s.Name, s.Stderr)
	}
	return nil
}

func bcwStayed(s bcwSeen) error {
	if !s.There || s.Gone || !s.Removed {
		return fmt.Errorf("%s: dsh.exe there %t and directory gone %t after the clean-up, removed once released %t; want true, false, true", s.Name, s.There, s.Gone, s.Removed)
	}
	return nil
}

// ---- scenario 2: what the PR changes ----

// bcwOnly: files are only allowed ones and, all or none of them, P-280's three, each
// with its one line added and none removed.
func bcwOnly(files []string, diffs map[string]string, allowed ...string) error {
	found := 0
	for _, f := range files {
		if slices.Contains(allowed, f) {
			continue
		}
		line, ok := bcwLines[f]
		if !ok {
			return fmt.Errorf("%s changes", f)
		}
		found++
		del, add := mcrDiffLines(diffs[f])
		if len(del) != 0 || len(add) != 1 || strings.TrimSpace(add[0]) != line {
			return fmt.Errorf("%s has the removed lines %q and the added %q, want P-280 (2)'s one line added", f, del, add)
		}
	}
	if found != 0 && found != len(bcwLines) {
		return fmt.Errorf("%d of P-280's three files change", found)
	}
	return nil
}

func bcwListed(files []string, diffs map[string]string) error {
	for _, f := range []string{bcwProgram, bcwTests} {
		if !slices.Contains(files, f) {
			return fmt.Errorf("%s does not change", f)
		}
	}
	return bcwOnly(files, diffs, bcwProgram, bcwTests)
}

// bcwDecls is each function and other declaration of src as one line, without comments.
func bcwDecls(src string) (map[string]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "dshbin.go", src, 0)
	if err != nil {
		return nil, err
	}
	all := map[string]string{}
	for _, d := range f.Decls {
		var b bytes.Buffer
		if err := format.Node(&b, fset, d); err != nil {
			return nil, err
		}
		text := strings.Join(strings.Fields(b.String()), " ")
		name := text
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
			name = fn.Name.Name
		}
		all[name] = text
	}
	return all, nil
}

// bcwRun: from base to head only Run's ending and the new cleanUp differ, and together
// they do what Run's ending did.
func bcwRun(base, head string) error {
	m, err := bcwDecls(base)
	if err != nil {
		return err
	}
	x, err := bcwDecls(head)
	if err != nil {
		return err
	}
	start, end, ok := strings.Cut(m["Run"], "code := m.Run()")
	if err := ptsHas(end, "os.RemoveAll(dir)", "code = 1"); !ok || err != nil {
		return fmt.Errorf("Run at M does not remove the directory after m.Run(): %v\n%s", err, m["Run"])
	}
	if want := start + "return cleanUp(m.Run(), time.Minute) }"; x["Run"] != want {
		return fmt.Errorf("Run at X is\n%s\nwant\n%s", x["Run"], want)
	}
	if err := ptsHas(x["cleanUp"], "err := os.RemoveAll(dir) if err == nil { return code }",
		"if err = os.RemoveAll(dir); err == nil {", "over := time.NewTimer(limit)",
		`case <-over.C: fmt.Fprintf(os.Stderr, "dshbin: removing %s: %v\n", dir, err) if code == 0 { return 1 } return code }`); err != nil {
		return err
	}
	delete(x, "cleanUp")
	delete(x, "Run")
	delete(m, "Run")
	for n, text := range m {
		if !strings.HasPrefix(n, "import ") && x[n] != text {
			return fmt.Errorf("dshbin.go has at M, and not at X:\n%s", text)
		}
	}
	return nil
}

func bcwNoWayOut(diff string) error {
	_, add := mcrDiffLines(diff)
	for _, l := range add {
		if strings.Contains(l, "t.Skip") || strings.Contains(l, "time.Sleep") {
			return fmt.Errorf("the PR adds %q", l)
		}
	}
	return nil
}

func bcwTestsKept(diff string) error {
	if del, _ := mcrDiffLines(diff); len(del) != 0 {
		return fmt.Errorf("the PR removes from existing tests:\n%s", strings.Join(del, "\n"))
	}
	return nil
}

// ---- scenario 3: the block ----

// bcwBlock is the text of the PR's one P-278 block, and its C.
type bcwBlock struct{ c, text string }

var (
	bcwCLine = regexp.MustCompile("(?m)^- C: `([0-9a-f]{40})`")
	bcwRow   = regexp.MustCompile("(?m)^\\| (\\d+) \\| (\\d+) \\| (\\S+Z) \\| ([0-9.]+) s \\| (\\d+) \\| (\\d+) \\| (none|\\d+) \\| `([0-9a-f]{64})` \\|$")
	bcwHeads = "| Run | Exit | Started (UTC) | Time | `" + bcwCatalogue + "` | `" + bcwHome + "` | `dshbin:` lines | SHA-256 of the log |"
	bcwLeft  = "| Commit | Exit | Time | `" + bcwCatalogue + "` | `" + bcwHome + "` | Reason |"
	// The reason is the last cell, and holds more than a dash.
	bcwLeftRow = regexp.MustCompile("^\\| `([0-9a-f]{40})` \\| (\\d+) \\| ([0-9.]+) s \\| ([0-3]) \\| ([0-3]) \\| (.*\\w.*) \\|$")
	bcwToken   = regexp.MustCompile(`(?i)[?&]token=`)
	// What can stand between a value and the space, quote, & or angle bracket that ends it.
	bcwValueEnd = regexp.MustCompile("^[)\\]'`.,;:|\\\\]*(?:[\\s\"&<>]|$)")
)

func bcwParse(desc string) (bcwBlock, error) {
	var b bcwBlock
	in, fence, found := false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		if strings.HasPrefix(l, "```") {
			fence = !fence
		} else if !fence && mcrHeadRe.MatchString(l) {
			if in = l == bcwHeading; in {
				found++
			}
		}
		if in {
			b.text += l + "\n"
		}
	}
	c := bcwCLine.FindAllStringSubmatch(b.text, -1)
	if found != 1 || len(c) != 1 {
		return b, fmt.Errorf("the PR has %d blocks %q that name C %d times, want one of each", found, bcwHeading, len(c))
	}
	b.c = c[0][1]
	return b, nil
}

// part is the paragraph of the block that starts with intro, and the fence after it.
func (b bcwBlock) part(intro string) (para, fence string, err error) {
	if strings.Count(b.text, "\n"+intro) != 1 {
		return "", "", fmt.Errorf("the block holds %q %d times, want once", intro, strings.Count(b.text, "\n"+intro))
	}
	_, rest, _ := strings.Cut(b.text, "\n"+intro)
	para, rest, _ = strings.Cut(rest, "\n\n")
	if rest, ok := strings.CutPrefix(rest, "```\n"); ok {
		fence, _, _ = strings.Cut(rest, "\n```\n")
	}
	return strings.TrimSpace(para), fence + "\n", nil
}

func bcwOne(text, prefix string) (string, error) {
	var got []string
	for _, l := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			got = append(got, v)
		}
	}
	if len(got) != 1 {
		return "", fmt.Errorf("the block has %d lines %q, want one", len(got), prefix)
	}
	return got[0], nil
}

func (b bcwBlock) tenRuns() error {
	host, script, err := b.part("- Host: the Windows lane host, in a clean detached worktree of C.")
	if err != nil {
		return err
	}
	if !strings.Contains(host, "Each run is a process of its own, one after the other") {
		return fmt.Errorf("the block does not say that the runs were made one after the other: %q", host)
	}
	line, err := bcwOne(script, "command: ")
	if err != nil {
		return err
	}
	if line != strings.ReplaceAll(bcwCommand, "'", "") {
		return fmt.Errorf("the block's command is\n%s\nwant P-222 (3)'s\n%s", line, bcwCommand)
	}
	var span [2]time.Time
	for i, p := range []string{"started: ", "ended: "} {
		v, err := bcwOne(script, p)
		if err != nil {
			return err
		}
		if span[i], err = time.Parse(time.RFC3339, v); err != nil {
			return err
		}
	}
	table, _, err := b.part(bcwHeads + "\n")
	if err != nil {
		return err
	}
	rows := bcwRow.FindAllStringSubmatch(table, -1)
	// The rule under the head is the one other line.
	if n := len(strings.Split(table, "\n")); len(rows) != 10 || n != 11 {
		return fmt.Errorf("the block has %d rows of a run in %d lines under %q, want ten in 11", len(rows), n, bcwHeads)
	}
	_, waits, err := b.part("`dshbin:` lines, word for word:")
	if err != nil {
		return err
	}
	var logs []string
	quoted, end := 0, span[0]
	for i, r := range rows {
		at, err := time.Parse(time.RFC3339, r[3])
		if err != nil {
			return err
		}
		secs, err := strconv.ParseFloat(r[4], 64)
		if err != nil {
			return err
		}
		if r[1] != strconv.Itoa(i+1) || r[2] != "0" || secs <= 0 || r[5] != "3" || r[6] != "3" {
			return fmt.Errorf("run %d is not one with exit 0, a time and three passes of each test: %s", i+1, r[0])
		}
		// The starts are cut to whole seconds.
		if at.Before(end.Add(-time.Second)) {
			return fmt.Errorf("run %d starts at %s, before the run before it ended", i+1, r[3])
		}
		end = at.Add(time.Duration(secs * float64(time.Second)))
		if slices.Contains(logs, r[8]) {
			return fmt.Errorf("run %d has the log of another run", i+1)
		}
		logs = append(logs, r[8])
		n := len(regexp.MustCompile(`(?m)^run `+r[1]+`: dshbin: \S+ was removed after \S+$`).FindAllString(waits, -1))
		if want := strings.Replace(r[7], "none", "0", 1); strconv.Itoa(n) != want {
			return fmt.Errorf("run %d has %s \"dshbin:\" lines, and the block quotes %d of them as a removal after a wait:\n%s", i+1, want, n, waits)
		}
		quoted += n
	}
	if end.After(span[1].Add(time.Second)) {
		return fmt.Errorf("the last run ends at %s, after the script", end)
	}
	if n := len(strings.Split(strings.TrimSpace(waits), "\n")); strings.Contains(waits, "dshbin: removing") || strings.TrimSpace(waits) != "" && n != quoted {
		return fmt.Errorf("the ten runs print another line than a removal after a wait:\n%s", waits)
	}
	return nil
}

// leftOut is the commit of each run that did not count, none when the block says so. A
// run is a row under bcwLeft; its failure lines may follow the table.
func (b bcwBlock) leftOut() (commits []string, err error) {
	const intro = "**Runs that do not count,** on C or an earlier commit:"
	if _, _, err := b.part(intro); err != nil {
		return nil, err
	}
	_, text, _ := strings.Cut(b.text, "\n"+intro)
	text, _, _ = strings.Cut(text, "\n\n**")
	if strings.TrimRight(text, "\n") == " none." {
		return nil, nil
	}
	table, ok := strings.CutPrefix(text, "\n\n"+bcwLeft+"\n| --- | --- | --- | --- | --- | --- |\n")
	if !ok {
		return nil, fmt.Errorf("the block says neither \"none\" for the runs that do not count nor names them under %q:%s", bcwLeft, text)
	}
	table, _, _ = strings.Cut(table, "\n\n")
	for _, l := range strings.Split(strings.TrimRight(table, "\n"), "\n") {
		m := bcwLeftRow.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("a run that does not count lacks its commit, exit code, time, count of either test or reason: %q", l)
		}
		if secs, err := strconv.ParseFloat(m[3], 64); err != nil || secs <= 0 {
			return nil, fmt.Errorf("a run that does not count has no time: %q", l)
		}
		// P-278 (4): such a failure asks for a new C.
		if m[1] == b.c && m[2] != "0" && strings.Contains(m[6], "dshbin: removing") {
			return nil, fmt.Errorf("the clean-up failed at C itself: %q", l)
		}
		commits = append(commits, m[1])
	}
	return commits, nil
}

// failsWithout: first, the first test of dshbin_windows_test.go at C, is quoted failing
// without the wait because the clean-up did not wait, and passing with it.
func (b bcwBlock) failsWithout(first string) error {
	if first != bcwWaits {
		return fmt.Errorf("the first test of %s is %s, want %s", bcwTests, first, bcwWaits)
	}
	for _, p := range []struct {
		intro, exit, result string
		says                []string
	}{
		{"**Without the wait:**", "exit 1,", "--- FAIL: ", []string{"before the program was released\n", "status 1, want 0\n", "dshbin: removing "}},
		{"**The package's own tests at C, with the wait:**", "exit 0,", "--- PASS: ", []string{"--- PASS: " + bcwStays + " (", "\nPASS\n"}},
	} {
		para, out, err := b.part(p.intro)
		if err != nil {
			return err
		}
		if !strings.Contains(para, p.exit) || !strings.Contains(para, "at C") && !strings.Contains(p.intro, "at C") {
			return fmt.Errorf("%s does not state %q at C: %s", p.intro, p.exit, para)
		}
		if err := ptsHas(out, append(p.says, p.result+first+" (")...); err != nil {
			return fmt.Errorf("%s %w", p.intro, err)
		}
	}
	return nil
}

// noToken: each token parameter, however many a line holds, has the whole marker as its
// value, or no value. The error never quotes one.
func (b bcwBlock) noToken() error {
	for i, at := range bcwToken.FindAllStringIndex(b.text, -1) {
		if !bcwValueEnd.MatchString(strings.TrimPrefix(b.text[at[1]:], bcwMarker)) {
			return fmt.Errorf("token parameter %d of the block has a value that is not the marker alone", i+1)
		}
	}
	return nil
}

// ---- the steps ----

type bcwWorld struct {
	s                *mcrSuite
	overlay          string
	seen, stayed     map[string]bcwSeen
	m                string
	files            []string
	diffs            map[string]string
	atM, atX         string
	block            bcwBlock
	ancestor         mcrRun
	later            []string
	laterF           map[string][]string
	laterD           map[string]map[string]string
	allDiff, oldDiff string
}

func (w *bcwWorld) probe() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: service:windows-host): only Windows refuses to remove an open file, this is %s", runtime.GOOS)
	}
	// go ignores an overlay entry under a Windows 8.3 name.
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	file := filepath.Join(tmp, "probe_test.go")
	if err := os.WriteFile(file, []byte(bcwProbe), 0o600); err != nil {
		return err
	}
	at := filepath.Join(w.s.root, filepath.FromSlash(bcwDir), "zz_bcw_probe_test.go")
	b, err := json.Marshal(map[string]any{"Replace": map[string]string{at: file}})
	if err != nil {
		return err
	}
	w.overlay = filepath.Join(tmp, "overlay.json")
	return os.WriteFile(w.overlay, b, 0o600)
}

func (w *bcwWorld) race(pick string, flags ...string) (mcrRun, error) {
	line := "GOWORK=off CGO_ENABLED=1 go -C src/harness test -race -v -count=1 -timeout 10m " + strings.Join(flags, " ") + " -run " + pick + " ./internal/testkit/dshbin"
	return (&ptsWorld{s: w.s}).run(w.s.root, line, w.overlay)
}

func (w *bcwWorld) cleanUps(into *map[string]bcwSeen, pick string, names ...string) func() error {
	return func() error {
		r, err := w.race("^TestBcwProbe$/"+pick, "-overlay=<file>")
		if err != nil {
			return err
		}
		*into, err = bcwReports(r, names...)
		return err
	}
}

func (w *bcwWorld) ownTests() error {
	r, err := w.race("^(" + bcwWaits + "|" + bcwStays + ")$")
	if err != nil {
		return err
	}
	return errors.Join(ptsZero(r), ptsHas(r.out, "--- PASS: "+bcwWaits+" (", "--- PASS: "+bcwStays+" ("))
}

// fetched has X in this clone, fetches origin/main and finds M.
func (w *bcwWorld) fetched() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", bcwX+"^{commit}")
	if err != nil {
		return err
	}
	if has.code != 0 {
		if _, err := w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", bcwPR)); err != nil {
			return err
		}
	}
	w.s.pr, w.s.head = bcwPR, bcwX
	// With s.head set, Stage 22.1's step only fetches origin/main.
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	m, err := w.s.git("merge-base", bcwX, "origin/main")
	w.m = strings.TrimSpace(m)
	return err
}

func (w *bcwWorld) diff(from, to string, files ...string) (string, error) {
	return w.s.git(append([]string{"diff", "--no-ext-diff", "--no-color", "--no-renames", from, to, "--"}, files...)...)
}

// changed is what from..to changes outside this stage's e2e files, and the diff of each
// of P-280's files among them.
func (w *bcwWorld) changed(from, to string) (files []string, diffs map[string]string, err error) {
	out, err := w.s.git("diff", "--name-only", "--no-renames", from, to, "--", ".", ":(exclude)"+bcwE2E+"*")
	if err != nil {
		return nil, nil, err
	}
	files, diffs = strings.Fields(out), map[string]string{}
	for _, f := range files {
		if bcwLines[f] == "" {
			continue
		}
		if diffs[f], err = w.diff(from, to, f); err != nil {
			return nil, nil, err
		}
	}
	return files, diffs, nil
}

func (w *bcwWorld) readChange() (err error) {
	if w.files, w.diffs, err = w.changed(w.m, bcwX); err != nil {
		return err
	}
	fmt.Printf("    | M %s\n    | %s\n", w.m, strings.Join(w.files, "\n    | "))
	if w.atM, err = w.s.git("show", w.m+":"+bcwProgram); err != nil {
		return err
	}
	if w.atX, err = w.s.git("show", bcwX+":"+bcwProgram); err != nil {
		return err
	}
	if w.allDiff, err = w.diff(w.m, bcwX, ".", ":(exclude)"+bcwE2E+"*"); err != nil {
		return err
	}
	w.oldDiff, err = w.diff(w.m, bcwX, ":(glob)**/*_test.go", ":(exclude)"+bcwE2E+"*")
	return err
}

// livePR finds the stage's one PR on GitHub, holds X to it and reads its block.
func (w *bcwWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	prs, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", bcwBranch, "--state", "all", "--json", "number,headRefOid", "-q", `.[] | "#\(.number) \(.headRefOid)"`)
	if err != nil {
		return err
	}
	if want := fmt.Sprintf("#%d %s", bcwPR, bcwX); strings.TrimSpace(prs) != want {
		return fmt.Errorf("the PRs of %s are %q, want alone %q, the head that scenario 2 reads", bcwBranch, prs, want)
	}
	if err := w.fetched(); err != nil {
		return err
	}
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = bcwParse(desc)
	return err
}

func (w *bcwWorld) readHistory() (err error) {
	fmt.Printf("    | C %s\n", w.block.c)
	if w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, bcwX); err != nil {
		return err
	}
	out, err := w.s.git("log", "--first-parent", "--no-merges", "--format=%H", w.block.c+".."+bcwX, "--", "src/harness")
	if err != nil {
		return err
	}
	w.later = strings.Fields(out)
	w.laterF, w.laterD = map[string][]string{}, map[string]map[string]string{}
	for _, c := range w.later {
		if w.laterF[c], w.laterD[c], err = w.changed(c+"^", c); err != nil {
			return err
		}
	}
	return nil
}

func (w *bcwWorld) nothingAfterC() error {
	if err := ptsZero(w.ancestor); err != nil {
		return err
	}
	repairs := 0
	for _, c := range w.later {
		if err := bcwOnly(w.laterF[c], w.laterD[c]); err != nil {
			return fmt.Errorf("%s comes after C, so it is the new C (P-276 (5)): %w", c, err)
		}
		if len(w.laterF[c]) != 0 {
			repairs++
		}
	}
	if repairs > 1 {
		return fmt.Errorf("%d commits after C make P-280's repair", repairs)
	}
	return nil
}

// leftOut holds each run that did not count to C or a commit before it.
func (w *bcwWorld) leftOut() error {
	commits, err := w.block.leftOut()
	if err != nil {
		return err
	}
	for _, c := range commits {
		r, err := w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", c, w.block.c)
		if err := errors.Join(err, ptsZero(r)); err != nil {
			return fmt.Errorf("a run that does not count is at %s, neither C nor a commit before it: %w", c, err)
		}
	}
	fmt.Printf("    | %d runs that did not count\n", len(commits))
	return nil
}

func (w *bcwWorld) failsWithout() error {
	src, err := w.s.git("show", w.block.c+":"+bcwTests)
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`(?m)^func (Test\w+)\(`).FindStringSubmatch(src)
	if m == nil {
		return fmt.Errorf("%s has no test at C", bcwTests)
	}
	return w.block.failsWithout(m[1])
}

func InitializeScenario_rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, bcw.kw)
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &bcwWorld{s: bcw}

	step(`on Windows a build directory of "dshbin" that the test made under its "t.TempDir()", with a "build-" directory whose "dsh.exe" the test holds open`, w.probe)
	step("the clean-up runs with exit code 0 and the file is released after three seconds", w.cleanUps(&w.seen, "^late$", "late"))
	step("it runs again with a limit of 200 ms and the file held past it, once with exit code 0 and once with 3", w.cleanUps(&w.stayed, "^held", "held0", "held3"))
	step(`the first returns 0 after at least three seconds, the directory is gone, and stderr holds "was removed after"`, func() error { return bcwReleased(w.seen["late"]) })
	step(`the second returns 1 and the third 3, both with one line "dshbin: removing" that names the "dsh.exe"`, func() error {
		return errors.Join(bcwRefused(w.stayed["held0"], 1), bcwRefused(w.stayed["held3"], 3))
	})
	step("the directory is still there until the test releases the file and removes it", func() error {
		return errors.Join(bcwStayed(w.stayed["held0"]), bcwStayed(w.stayed["held3"]))
	})
	step(`the stage's own two clean-up tests pass with "-race"`, w.ownTests)

	step(`this stage's PR head X with "origin/main" fetched and M its merge base with "origin/main"`, w.fetched)
	step(`"git diff --name-only <M> <X>" runs, leaving out this stage's e2e files, and "dshbin.go" is read at both`, w.readChange)
	step(`the diff lists "dshbin.go" and "dshbin_windows_test.go", both under "`+bcwDir+`", and nothing else but, when the branch made P-280's repair, its three files together, each with exactly the one added line of P-280 (2) and no removed line`,
		func() error { return bcwListed(w.files, w.diffs) })
	step(`"Run" at X still removes the directory after "m.Run()", passes a limit of one minute, and still turns 0 into 1 when the removal fails`, func() error { return bcwRun(w.atM, w.atX) })
	step(`no added line holds "t.Skip" or "time.Sleep"`, func() error { return bcwNoWayOut(w.allDiff) })
	step("no line of an existing test is removed", func() error { return bcwTestsKept(w.oldDiff) })

	step(`this stage's PR head X with "origin/main" fetched and the PR's Built program clean-up (P-278) block with C`, w.livePR)
	step(`the block is read, and "git merge-base --is-ancestor <C> <X>" and "git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" run`, w.readHistory)
	step("the first command exits 0 and the second lists only this stage's e2e commits and, when there is one, a commit that changes nothing but P-280 (2)'s lines", w.nothingAfterC)
	step(`the block quotes ten runs of P-222 (3)'s command at C, one after the other, each with exit 0, its time, a count of three "--- PASS" lines for each of the two tests by name, and no "dshbin: removing" line`,
		func() error { return w.block.tenRuns() })
	step(`it names every run that did not count, with its commit, exit code, time, the count for each of the two tests and its reason, or says "none"`, w.leftOut)
	step(`it quotes the first test of "dshbin_windows_test.go" failing without the wait`, w.failsWithout)
	step(`it holds no value after "?token=" other than the marker`, func() error { return w.block.noToken() })
}

func TestE2E_rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(bcwFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	bcw = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main",
		ScenarioInitializer: InitializeScenario_rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"rehearsal_finding_repair_recovery_built_program_cleanup_wait_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the built program clean-up repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestBcwACleanUpThatDoesNotWaitIsRefused(t *testing.T) {
	late := bcwSeen{Name: "late", Build: `C:\t\dshbin`, Stderr: "dshbin: C:\\t\\dshbin was removed after 3.01s\n", Took: 3010 * time.Millisecond, Gone: true, Removed: true}
	held := bcwSeen{Name: "held0", Build: `C:\t\dshbin`, Stderr: "dshbin: removing C:\\t\\dshbin: unlinkat C:\\t\\dshbin\\build-1\\dsh.exe: in use\n", Status: 1, Took: 210 * time.Millisecond, There: true, Removed: true}
	refused := func(s bcwSeen) error { return errors.Join(bcwRefused(s, 1), bcwStayed(s)) }
	for _, c := range []struct {
		name  string
		seen  bcwSeen
		judge func(bcwSeen) error
		edit  func(*bcwSeen)
		ok    bool
	}{
		{"released late", late, bcwReleased, func(*bcwSeen) {}, true},
		{"failed at once", late, bcwReleased, func(s *bcwSeen) { s.Status, s.Took = 1, time.Millisecond }, false},
		{"back before the release", late, bcwReleased, func(s *bcwSeen) { s.Took = 2900 * time.Millisecond }, false},
		{"directory left", late, bcwReleased, func(s *bcwSeen) { s.Gone = false }, false},
		{"a silent wait", late, bcwReleased, func(s *bcwSeen) { s.Stderr = "" }, false},
		{"held past the limit", held, refused, func(*bcwSeen) {}, true},
		{"a failure hidden", held, refused, func(s *bcwSeen) { s.Status = 0 }, false},
		{"a limit not waited for", held, refused, func(s *bcwSeen) { s.Took = time.Millisecond }, false},
		{"the program not named", held, refused, func(s *bcwSeen) { s.Stderr = "dshbin: removing C:\\t\\dshbin: in use\n" }, false},
		{"two lines", held, refused, func(s *bcwSeen) { s.Stderr += s.Stderr }, false},
		{"a file that was not held", held, refused, func(s *bcwSeen) { s.There, s.Gone = false, true }, false},
		{"a directory never removed", held, refused, func(s *bcwSeen) { s.Removed = false }, false},
	} {
		c.edit(&c.seen)
		if err := c.judge(c.seen); (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.ok)
		}
	}
}

func TestBcwAChangeOutsideTheRepairIsRefused(t *testing.T) {
	own := []string{bcwProgram, bcwTests}
	three := slices.Sorted(maps.Keys(bcwLines))
	diffs := func(extra string) map[string]string {
		d := map[string]string{}
		for f, l := range bcwLines {
			d[f] = "diff --git a/x b/x\n@@ -1 +1,2 @@\n+\t" + l + "\n" + extra
		}
		return d
	}
	for _, c := range []struct {
		name  string
		files []string
		diffs map[string]string
		ok    bool
	}{
		{"the two files", own, nil, true},
		{"with P-280's repair", slices.Concat(own, three), diffs(""), true},
		{"two of P-280's files", slices.Concat(own, three[:2]), diffs(""), false},
		{"a second line in P-280's files", slices.Concat(own, three), diffs("+x\n"), false},
		{"a line removed from P-280's files", slices.Concat(own, three), diffs("-x\n"), false},
		{"no test", own[:1], nil, false},
		{"a product file", append(slices.Clone(own), "src/harness/cmd/dsh/main.go"), nil, false},
	} {
		if err := bcwListed(c.files, c.diffs); (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.ok)
		}
	}
	const hunk = "diff --git a/x b/x\n@@ -1 +1 @@\n"
	if bcwNoWayOut(hunk+"+\tt.Skip(\"no\")\n") == nil || bcwNoWayOut(hunk+"+\ttime.Sleep(limit)\n") == nil || bcwTestsKept(hunk+"-\tt.Fatal(err)\n") == nil {
		t.Error("a skip, a sleep or a removed test line is accepted")
	}
}

func TestBcwARunThatChecksLessIsRefused(t *testing.T) {
	const squash = "0a0b7dd9be968f4ee8bf450da6c93a64fe1640f1" // the PR's commit on main
	var src [2]string
	for i, rev := range []string{squash + "^", squash} {
		out, err := exec.Command("git", "show", rev+":"+bcwProgram).Output()
		if err != nil {
			t.Fatal(err)
		}
		src[i] = string(out)
	}
	base, good := src[0], src[1]
	if err := bcwRun(base, good); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	for name, swap := range map[string][2]string{
		"another limit":        {"m.Run(), time.Minute", "m.Run(), time.Hour"},
		"no removal":           {"return cleanUp(m.Run(), time.Minute)", "return m.Run()"},
		"the stage not served": {"launch.ServeIfAsked(os.Args[1:], os.Stderr); ok", "0, false; ok"},
		"a failure kept as 0":  {"\t\t\t\treturn 1\n", "\t\t\t\treturn 0\n"},
		"another limit inside": {"NewTimer(limit)", "NewTimer(2 * limit)"},
		"another change":       {"return variant() == base", "return true"},
	} {
		if bcwRun(base, sabSwap(good, swap[0], swap[1])) == nil {
			t.Errorf("%s: read as the repair", name)
		}
	}
}

func TestBcwABlockThatDoesNotProveCIsRefused(t *testing.T) {
	const c = "cccccccccccccccccccccccccccccccccccccccc"
	at := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	rows := ""
	for i := range 10 {
		waits := "none"
		if i == 1 {
			waits = "1"
		}
		rows += fmt.Sprintf("| %d | 0 | %s | 30.0 s | 3 | 3 | %s | `%064d` |\n", i+1, at.Add(time.Duration(i)*30*time.Second).Format(time.RFC3339), waits, i)
	}
	good := "## [impl] x\n\n" + bcwHeading + "\n\n- C: `" + c + "`, the last commit.\n" +
		"- Host: the Windows lane host, in a clean detached worktree of C. Each run is a process of its own, one after the other.\n\n" +
		"```\nstarted: 2026-12-30T14:00:00Z\ncommand: " + strings.ReplaceAll(bcwCommand, "'", "") + "\nended: 2026-12-30T14:05:00Z\n```\n\n" +
		bcwHeads + "\n| --- | --- | --- | --- | --- | --- | --- | --- |\n" + rows + "\n" +
		"`dshbin:` lines, word for word:\n\n```\nrun 2: dshbin: C:\\t\\dshbin-1 was removed after 69ms\n```\n\n" +
		"**Runs that do not count,** on C or an earlier commit: none.\n\n" +
		"**The package's own tests at C, with the wait:** `go test`, exit 0, log.\n\n```\n--- PASS: " + bcwWaits + " (3.23s)\n--- PASS: " + bcwStays + " (0.59s)\nPASS\n```\n\n" +
		"**Without the wait:** the same package at C, exit 1, log.\n\n```\n    x_test.go:1: the clean-up ended after 9ms, before the program was released\n    x_test.go:2: status 1, want 0\n    x_test.go:3: stderr \"dshbin: removing C:\"\n--- FAIL: " + bcwWaits + " (0.01s)\n```\n\n" +
		"[open](http://127.0.0.1/?token=" + bcwMarker + ")\n\n### Filtered e2e command (P-195)\n\n?token=out of the block\n"
	judge := func(desc string) error {
		b, err := bcwParse(desc)
		if err != nil {
			return err
		}
		_, left := b.leftOut()
		return errors.Join(b.tenRuns(), left, b.failsWithout(bcwWaits), b.noToken())
	}
	if err := judge(good); err != nil {
		t.Fatalf("the block: %v", err)
	}
	const none, link = "commit: none.\n", "?token=" + bcwMarker
	early := "| `" + strings.Repeat("e", 40) + "` | 1 | 41.5 s | 3 | 2 | dshbin: removing C:\\t: in use |\n"
	atC := "| `" + c + "` | 0 | 30.0 s | 3 | 3 | made before a run that failed, so all ten were made again |\n"
	named := "commit:\n\n" + bcwLeft + "\n| --- | --- | --- | --- | --- | --- |\n" + early + atC
	for name, swap := range map[string][2]string{
		"two runs named":               {none, named},
		"with their failure lines":     {none, named + "\n```\nrun 1: --- FAIL: x\n```\n"},
		"two redacted links in a line": {link, link + "&a=b http://127.0.0.1/?token=" + bcwMarker + "`"},
		"a parameter without a value":  {link, link + ") and `?token=`"},
	} {
		if err := judge(sabSwap(good, swap[0], swap[1])); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, swap := range map[string][2]string{
		"a run with no commit":            {none, sabSwap(named, strings.Repeat("e", 40), "one before")},
		"a run with no exit code":         {none, sabSwap(named, "| 1 |", "|  |")},
		"a run with no time":              {none, sabSwap(named, "41.5 s", "0 s")},
		"a run with one count":            {none, sabSwap(named, "| 3 | 2 |", "| 3 |  |")},
		"a run with no reason":            {none, sabSwap(named, "dshbin: removing C:\\t: in use", "-")},
		"a second run not documented":     {none, sabSwap(named, "| 0 | 30.0 s |", "| 0 |  |")},
		"a clean-up that failed at C":     {none, sabSwap(named, strings.Repeat("e", 40), c)},
		"a table with no run":             {none, sabSwap(named, early+atC, "")},
		"none beside a named run":         {none, "commit: none.\n" + strings.TrimPrefix(named, "commit:\n")},
		"no word on them":                 {none, "commit:\n"},
		"a value after the marker":        {link, link + "abc"},
		"a value after the marker's stop": {link, link + ".abc"},
		"a second token in the line":      {link, link + " http://127.0.0.1/?token=abc"},
		"a second token in the link":      {link, link + "&token=abc"},
		"a cut marker":                    {link, "?token=[launch token redacted"},
		"a token in the runs' lines":      {"\nrun 2:", "\nhttp://127.0.0.1/?a=b&token=abc\nrun 2:"},
		"the block twice":                 {"## [impl] x\n", good},
		"no C":                            {"- C: `", "- D: `"},
		"another command":                 {"-count=3", "-count=1"},
		"nine runs":                       {strings.SplitAfter(rows, "\n")[9], ""},
		"a run that failed":               {"| 4 | 0 |", "| 4 | 1 |"},
		"two passes":                      {"| 30.0 s | 3 | 3 |", "| 30.0 s | 3 | 2 |"},
		"runs at the same time":           {"30.0 s", "45.0 s"},
		"a run after the script's end":    {"ended: 2026-12-30T14:05", "ended: 2026-12-30T14:03"},
		"one log twice":                   {fmt.Sprintf("%064d", 3), fmt.Sprintf("%064d", 2)},
		"a wait not quoted":               {"run 2: dshbin: C:\\t\\dshbin-1 was removed after 69ms\n", ""},
		"a wait not counted":              {"run 2:", "run 3: dshbin: C:\\t was removed after 1ms\nrun 2:"},
		"a removal that failed":           {"run 2:", "run 2: dshbin: removing C:\\t: in use\nrun 2:"},
		"a run left out":                  {"commit: none.", "commit: one, exit 1."},
		"no failure without the wait":     {"--- FAIL: " + bcwWaits, "--- PASS: " + bcwWaits},
		"a failure for another reason":    {"before the program was released", "with an error"},
		"no proof without the wait":       {"**Without the wait:**", "**Later:**"},
		"a launch token":                  {"?token=" + bcwMarker, "?token=abc"},
		"the own tests failing at C":      {"exit 0, log", "exit 1, log"},
		"the runs not one after others":   {", one after the other", ""},
	} {
		if judge(sabSwap(good, swap[0], swap[1])) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
}
