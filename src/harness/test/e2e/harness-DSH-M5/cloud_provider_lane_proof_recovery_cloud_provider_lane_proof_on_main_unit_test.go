//go:build e2e

package e2e

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The negative cases: each breaks one line of a good piece of evidence, and the judge the
// Stage 17.1 scenarios use must refuse it. The good evidence is read from git, not GitHub.

const clpE3 = "71a752348fa8e516e291b5d0b01e5be6067f8a2d"

func clpCommitted(t *testing.T, name string) string {
	t.Helper()
	root, err := m5clRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	out, stderr, code, err := m5arRun(root, "git", "show", "HEAD:"+m5bvRuns+name)
	if err != nil || code != 0 {
		t.Fatalf("git show %s: exit %d: %s (%v)", name, code, stderr, err)
	}
	return out
}

func clpSwap(t *testing.T, s, old, with string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("the good evidence has no %q to break", old)
	}
	return strings.Replace(s, old, with, 1)
}

func clpRefuses(t *testing.T, bad []string, want string) {
	t.Helper()
	got := strings.Join(bad, "\n")
	if want == "" && got != "" {
		t.Fatalf("good evidence refused:\n%s", got)
	}
	if !strings.Contains(got, want) {
		t.Fatalf("got %q, want a refusal holding %q", got, want)
	}
}

func TestClpSetAside(t *testing.T) {
	const win = "win-71a7523-20261223T0729Z.txt"
	rec, alone := clpCommitted(t, win), clpCommitted(t, "alone-"+win)
	file := func(f clpFailure) (string, error) { return f.dir() + "/x_test.go", nil }
	var b strings.Builder
	good := clpParseRec(win, rec)
	fs, _ := good.failures()
	for _, f := range fs {
		fmt.Fprintf(&b, "- **`%s`: `%s`** (`%s/x_test.go`). pending (P-153 (2))\n  - Record: %s\n", f.gate, f.test, f.dir(), good.quote(f.at))
	}
	const (
		fence  = "run: test TestFenceHoldsThroughASwappedLink\n"
		passed = "--- PASS: TestFenceHoldsThroughASwappedLink (12.33s)\n"
		pkg    = "FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local\t44.205s\n"
	)
	for _, c := range []struct{ name, in, old, with, want string }{
		{"as committed", "", "", "", ""},
		{"no alone run", "alone", fence, "run: test TestSomethingElse\n", "TestFenceHoldsThroughASwappedLink: no alone run"},
		{"alone twice, not three times", "alone", passed, "", "passed 2 of 3"},
		{"alone and skipped", "alone", passed, passed + "--- SKIP: TestX (0.00s)\n", "holds \"--- SKIP"},
		{"two sections for one test", "alone", fence, fence + fence, "more than one section"},
		{"no entry in the PR", "block", "`TestAckProbeJoinsTheSender`", "`TestOther`", "no entry"},
		{"another line quoted", "block", "325 `--- FAIL", "326 `--- FAIL", "quoting line 325"},
		{"a panic", "rec", pkg, "panic: boom\n" + pkg, "cannot set it aside"},
		{"a package that did not build", "rec", pkg, pkg + "FAIL\texample.com/x [build failed]\n", `package "example.com/x" with no failing test`},
		{"a package under its floor", "rec", "failing tests: TestRestrictedTokenCallsTools\n", "failing tests: TestRestrictedTokenCallsTools\nsrc/harness/x: 12% is below 85%\n", "also failed by"},
		{"a test only the summary names", "rec", "failing tests: TestPreflightVersionFloorAndStartTimeout, ", "failing tests: TestQuiet, ", "TestQuiet has no"},
		{"a budget missed for another reason", "rec", "p95 = 4.01421s over 8 searches, over the budget of 3s", "no such file", "TestBudgetDirSourceFirstMatches: no alone run"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, a, blk := rec, alone, b.String()
			switch c.in {
			case "rec":
				r = clpSwap(t, r, c.old, c.with)
			case "alone":
				a = clpSwap(t, a, c.old, c.with)
			case "block":
				blk = clpSwap(t, blk, c.old, c.with)
			}
			_, bad := clpAside(clpParseRec(win, r), clpSections(plpLines(a)), clpE3, nil, file, blk)
			clpRefuses(t, bad, c.want)
		})
	}
	t.Run("a test of E's own diff", func(t *testing.T) {
		_, bad := clpAside(good, clpSections(plpLines(alone)), clpE3, map[string]bool{"src/harness/internal/context/tmux/x_test.go": true}, file, b.String())
		clpRefuses(t, bad, "is owned")
	})
	t.Run("alone runs of another E", func(t *testing.T) {
		_, bad := clpAside(good, clpSections(plpLines(alone)), strings.Repeat("0", 40), nil, file, b.String())
		clpRefuses(t, bad, "not on a clean tree of E")
	})
}

func TestClpNoOwned(t *testing.T) {
	const all = "src/harness/internal/session/store/allevents"
	for _, c := range []struct{ name, file, pkg, want string }{
		{"a diff of only the package's testdata", all + "/testdata/persisted.notes", all, "a package of the diff"},
		{"a directory inside testdata", all + "/testdata/old/persisted.notes", all, "a package of the diff"},
		{"a source file", all + "/allevents.go", all, "a package of the diff"},
		{"the parent of the changed package", all + "/testdata/persisted.notes", "src/harness/internal/session/store", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &clpState{clpWorld: &clpWorld{
				recs:  map[string]*clpRec{"win": {name: "win.txt", lane: "win"}, "wsl": {name: "wsl.txt", lane: "wsl"}},
				fails: map[string][]clpFailure{"wsl": {{gate: "coverage", test: "TestX", pkg: clpMod + c.pkg}}},
			}}
			k := &m5bvChk{}
			s.noOwned(k, []string{c.file})
			clpRefuses(t, k.bad, c.want)
		})
	}
}

func TestClpWholeRecord(t *testing.T) {
	const wsl = "wsl-71a7523-20261223T1155Z.txt"
	rec := clpCommitted(t, wsl)
	for _, c := range []struct{ name, old, with, want string }{
		{"as committed", "", "", ""},
		{"another commit", "commit: " + clpE3, "commit: " + clpE3[:39] + "0", "want E"},
		{"a dirty tree", "tree: clean", "tree: dirty", "no `tree: clean`"},
		{"edited after its seal", "harness-gate: PASS self", "harness-gate: PASS  self", "sha256"},
		{"a gate with no result", "harness-gate: PASS modules", "harness-gate: modules", "13 ended"},
	} {
		t.Run(c.name, func(t *testing.T) {
			clpRefuses(t, clpParseRec(wsl, clpSwap(t, rec, c.old, c.with)).whole(clpE3), c.want)
		})
	}
}

func TestClpTaggedTranscript(t *testing.T) {
	const name = "tagged-wsl-71a7523-20261223T1416Z-l1.txt"
	text := clpCommitted(t, name)
	var pkgs []string
	for _, p := range clpTested {
		pkgs = append(pkgs, clpMod+"src/harness/"+p)
	}
	for _, c := range []struct{ name, old, with, want string }{
		{"as committed", "", "", ""},
		{"no tests matched", "/internal/testkit/cloudcred\t0.195s", "/internal/testkit/cloudcred\t0.195s [no tests to run]", "no ok line with tests run"},
		{"no test files", "ok  \t" + clpMod + "src/harness/internal/testkit/cloudcred\t0.195s", "?   \t" + clpMod + "src/harness/internal/testkit/cloudcred\t[no test files]", "no ok line with tests run"},
		{"a failure", "launcher exit: 0", "--- FAIL: TestX (0.00s)\nlauncher exit: 0", "holds \"--- FAIL"},
		{"the launcher failed", "launcher exit: 0", "launcher exit: 1", `no line "launcher exit: 0"`},
		{"a step 5 only its script holds", "\nstep 5: ", "\nstep five: ", "no step 5 line"},
		{"another ticket", "--ticket 71a7523-wsl", "--ticket 71a7523-win", "--ticket 71a7523-wsl"},
		{"a wait", "--wait 0s", "--wait 10m", "--wait 0s"},
		{"a leftover process", "lanerun: swept 0 processes", "lanerun: killed leftover 41", "killed leftover"},
		{"an unclean tree afterwards", "93fc8\n0", "93fc8\n1", "tree-state check prints"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := clpSwap(t, text, c.old, c.with)
			_, bad := clpTagged("wsl", name, s, clpE3, pkgs)
			clpRefuses(t, append(bad, clpSupervisor(name, s)...), c.want)
		})
	}
}

func TestClpLauncherLog(t *testing.T) {
	const name, hold = "lanerun-win-71a7523-20261223T0729Z.txt", "lanerun: hold 6h40m0s\n"
	text := clpCommitted(t, name)
	for _, c := range []struct{ name, old, with, want string }{
		{"as committed", "", "", ""},
		{"a longer hold", hold, "lanerun: hold 8h0m0s\n", "hold lines"},
		{"two holds", hold, hold + hold, "hold lines"},
		{"two acquisitions", "lanerun: acquired after ", "lanerun: acquired after 1.0 s\nlanerun: acquired after ", "acquired lines"},
		{"another lock", `\lanes.lock`, `\mine.lock`, "lock lines"},
		{"another exit", "lanerun: exit 1", "lanerun: exit 0", "exit lines"},
	} {
		t.Run(c.name, func(t *testing.T) {
			clpRefuses(t, clpLaunch(name, clpSwap(t, text, c.old, c.with), "6h40m0s", "1"), c.want)
		})
	}
}

func TestClpPointer(t *testing.T) {
	good := clpComment{ID: 7, IssueURL: "https://api.github.com/repos/o/r/issues/766", Body: "### Lanes\r\ntext"}
	for _, c := range []struct{ name, pr, id, heading, want string }{
		{"as posted", "766", "7", "### Lanes", ""},
		{"a comment of another PR", "879", "7", "### Lanes", "not to PR #879"},
		{"another comment", "766", "8", "### Lanes", "returned comment 7"},
		{"another heading", "766", "7", "### Other", "does not begin"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var bad []string
			if err := clpPointer(c.pr, c.id, c.heading, good); err != nil {
				bad = []string{err.Error()}
			}
			clpRefuses(t, bad, c.want)
		})
	}
}

func TestClpScan(t *testing.T) {
	root, err := m5clRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := clpScanCommand(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := clpScan(cmd, t.TempDir(), "clean.txt", "nothing here\n"); err != nil {
		t.Error(err)
	}
	token := "gh" + "p_" + strings.Repeat("a", 24) // no real token
	if err := clpScan(cmd, t.TempDir(), "token.txt", "one\nx "+token+"\n"); err == nil || !strings.Contains(err.Error(), "count 1, lines 2") || strings.Contains(err.Error(), token) {
		t.Errorf("a token's scan gave %v, want count 1, lines 2 and not the token", err)
	}
}

func TestClpTaggedSet(t *testing.T) {
	const win, wsl = "tagged-win-71a7523-20261223T1409Z-l1.txt", "tagged-wsl-71a7523-20261223T1416Z-l1.txt"
	good := []string{"win-71a7523-20261223T0729Z.txt", win, "lanerun-" + win, wsl, "lanerun-" + wsl}
	for _, c := range []struct{ name, drop, add, want string }{
		{"as committed", "", "", ""},
		{"a launcher log with no transcript", "", "lanerun-tagged-win-71a7523-20261223T1500Z-l2.txt", "want exactly"},
		{"a second transcript", "", "tagged-win-71a7523-20261223T1500Z-l2.txt", "two win transcripts"},
		{"another commit's session", "", "tagged-win-974675e-20261222T1816Z-l1.txt", "want exactly"},
		{"a session filed as interrupted", "", "interrupted/tagged-win-71a7523-20261223T1500Z-l2.txt", "want exactly"},
		{"a committed pre-launch capture", "", "pre-tagged-wsl-71a7523-20261223T1416Z-p1.txt", "want exactly"},
		{"a missing launcher log", "lanerun-" + wsl, "", "want exactly"},
		{"no transcript of a host", wsl, "", "no wsl transcript"},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := slices.DeleteFunc(slices.Clone(good), func(f string) bool { return f == c.drop })
			if c.add != "" {
				files = append(files, c.add)
			}
			_, bad := clpTaggedSet(files, "71a7523")
			clpRefuses(t, bad, c.want)
		})
	}
}

func TestClpInventory(t *testing.T) {
	const (
		win, wsl = "win-71a7523-20261223T0729Z", "wsl-71a7523-20261223T1155Z"
		reh      = wsl + "-rehearse.txt"
		inner    = "lanerun-" + wsl + "-inner.txt"
		class    = "class-" + win + "-a"
	)
	good := []string{
		win + ".txt", "lanerun-" + win + ".txt", "alone-" + win + ".txt",
		wsl + ".txt", "lanerun-" + wsl + ".txt", inner, reh,
		"tagged-win-71a7523-20261223T1409Z-l1.txt", "lanerun-tagged-win-71a7523-20261223T1409Z-l1.txt",
	}
	seal := func(s string) string { return fmt.Sprintf("%ssha256: %x\n", s, sha256.Sum256([]byte(s))) }
	verdict := func(v string) string { return seal("attempt: 1\n" + v + "\n") }
	undiag := map[string]string{}
	for _, n := range []string{"1", "2", "3"} {
		undiag[class+n+".txt"] = verdict("run undiagnosed")
	}
	two := map[string]string{class + "1.txt": undiag[class+"1.txt"], class + "2.txt": undiag[class+"2.txt"]}
	unsealed := strings.Replace(clpCommitted(t, reh), "rehearse: 6 binaries", "rehearse: 5 binaries", 1)
	head, _, _ := strings.Cut(clpCommitted(t, reh), "sha256: ")
	for _, c := range []struct {
		name, lane, drop string
		add              map[string]string
		want             string
	}{
		{"Windows as committed", "win", "", nil, ""},
		{"WSL as committed", "wsl", "", nil, ""},
		{"two undiagnosed attempts beside the run", "win", "", two, ""},
		{"three undiagnosed attempts beside the run", "win", "", undiag, "4 attempts on E (1 runs, 3 undiagnosed)"},
		{"a queue-busy diagnosis", "win", "", map[string]string{class + "1.txt": verdict("run queue-busy")}, ""},
		{"a load-interrupted diagnosis", "win", "", map[string]string{class + "1.txt": verdict("run load-interrupted")}, "its run was interrupted"},
		{"a class file with no verdict", "win", "", map[string]string{class + "1.txt": verdict("class: undiagnosed")}, "no verdict line"},
		{"a class file of no record", "win", "", map[string]string{"class-win-71a7523-20261223T0900Z-a1.txt": verdict("run undiagnosed")}, "classes no record"},
		{"a diagnosis run with no class file", "win", "", map[string]string{"diag-" + win + "-a1-1.txt": ""}, "with no class file"},
		{"a rehearsal record of no gate record", "wsl", "", map[string]string{"wsl-71a7523-20261223T1300Z-rehearse.txt": ""}, "run {launch: group:20261223T1300Z}: no gate record"},
		{"three orphan rehearsals beside the run", "wsl", "", map[string]string{"wsl-71a7523-20261223T1300Z-rehearse.txt": "", "wsl-71a7523-20261223T1301Z-rehearse.txt": "", "wsl-71a7523-20261223T1302Z-rehearse.txt": ""}, "4 attempts on E (4 runs"},
		{"a second record in one launch's window", "win", "", map[string]string{"win-71a7523-20261223T0800Z.txt": ""}, "no outer launcher log"},
		{"a launch that made no record", "win", "", map[string]string{"lanerun-win-71a7523-20261223T0500Z.txt": ""}, "run {launch:20261223T0500Z group:}: no gate record"},
		{"no rehearsal record", "wsl", reh, nil, "no rehearsal record"},
		{"no inner log", "wsl", inner, nil, "no inner launcher log"},
		{"a failed rehearsal", "wsl", "", map[string]string{reh: seal(strings.Replace(head, "\nexit: 0\n", "\nexit: 1\n", 1))}, "no exit 0"},
		{"a rehearsal of another commit", "wsl", "", map[string]string{reh: seal(strings.Replace(head, "commit: 71", "commit: 81", 1))}, "its gate record"},
		{"an edited rehearsal", "wsl", "", map[string]string{reh: unsealed}, "not sealed"},
		{"an inner log with another exit", "wsl", "", map[string]string{inner: seal("lanerun: exit 137\n")}, "its outer log"},
		{"an interrupted run", "win", "", map[string]string{"interrupted/win-71a7523-20261223T0500Z.txt": ""}, "was interrupted"},
		{"a file of no kind", "wsl", "", map[string]string{wsl + "-notes.txt": ""}, "belongs to no run"},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := slices.DeleteFunc(slices.Clone(good), func(f string) bool { return f == c.drop })
			for f := range c.add {
				if !slices.Contains(files, f) {
					files = append(files, f)
				}
			}
			_, bad := clpInventory(c.lane, "71a7523", files, func(f string) (string, error) {
				if x, ok := c.add[f]; ok {
					return x, nil
				}
				return clpCommitted(t, f), nil
			})
			clpRefuses(t, bad, c.want)
		})
	}
}

func TestClpEvidenceCommits(t *testing.T) {
	const e2, e1 = "974675e98392b626ab764023486006bde3dddebd", "88978caa8b4221f37ce9da0148ada1067e43d703"
	other := strings.Repeat("0", 40)
	commit := func(h string) clpCommit { return clpCommit{hash: h, status: []string{"M\t" + m5bvDHS51}} }
	records := clpCommit{hash: "records", status: []string{"A\t" + m5bvRuns + "x.txt"}}
	for _, c := range []struct {
		name   string
		hashes []string
		pick1  []string
		want   string
	}{
		{"as committed", []string{clpE3, e2, e1}, []string{e1}, ""},
		{"three commits, another E 1", []string{clpE3, e2, other}, []string{e1}, "want E 3"},
		{"three commits, another E 2", []string{clpE3, other, e1}, []string{e1}, "want E 3"},
		{"E 1 and E 2 swapped", []string{clpE3, e1, e2}, []string{e1}, "want E 3"},
		{"a fourth", []string{clpE3, e2, e1, other}, []string{e1}, "want E 3"},
		{"the E 1 line rewritten later", []string{clpE3, e2, e1}, []string{e2, e1}, "the E 1 line"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := []clpCommit{records}
			for _, h := range c.hashes {
				cs = append(cs, commit(h))
			}
			clpRefuses(t, clpEvidence(cs, map[string][]string{"3": {clpE3}, "2": {e2}, "1": c.pick1}, clpE3, e2, e1), c.want)
		})
	}
}

func TestClpLaunchNumbers(t *testing.T) {
	const (
		launch = "Transcript `tagged-wsl-71a7523-20261223T1416Z-l1.txt`:\n"
		pre    = "The pre-launch capture `p1` of `l1`, `pre-tagged-wsl-71a7523-20261223T1416Z-p1.txt`, quoted whole and not committed:\n\n```\nexit: 0\n```\n"
		good   = "*WSL session, launch l1.* " + pre + "\n" + launch
		again  = "Transcript `tagged-wsl-71a7523-20261223T1416Z-l2.txt`:\n"
	)
	for _, c := range []struct{ name, old, with, want string }{
		{"as quoted", "", "", ""},
		{"a retry in the same minute", launch, launch + strings.NewReplacer("`p1`", "`p2`", "-p1", "-p2", "`l1`", "`l2`").Replace(pre) + again, ""},
		{"two launches numbered l1", launch, launch + "Transcript `tagged-wsl-71a7523-20261223T1500Z-l1.txt`:\n", "number l1 has the stamps"},
		{"one launch quoted twice", launch, launch + launch, "quoted 2 times"},
		{"a missing launch number", launch, strings.Replace(launch, "-l1", "-l2", 1), "number l1 has the stamps []"},
		{"a later number stamped earlier", launch, launch + "Transcript `tagged-wsl-71a7523-20261223T1300Z-l2.txt`:\n", "before the number below it"},
		{"two captures numbered p1", launch, launch + strings.Replace(pre, "T1416Z", "T1500Z", 1), "number p1 has the stamps"},
		{"one capture quoted twice", launch, launch + pre + launch, "quoted 2 times beside a launch"},
		{"a capture of another launch", "`p1` of `l1`", "`p1` of `l2`", "names tagged-wsl-71a7523-20261223T1416Z-l2.txt, and the transcript below"},
		{"a capture of another minute", "T1416Z-p1", "T1415Z-p1", "names tagged-wsl-71a7523-20261223T1415Z-l1.txt, and the transcript below"},
		{"a capture headed with another number", "capture `p1`", "capture `p2`", "is headed p2"},
		{"a capture that names no launch", "`p1` of `l1`", "`p1`", "quoted 0 times beside a launch"},
		{"a launch with no capture", pre, "", "has 0 pre-launch captures"},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := clpSwap(t, good, c.old, c.with)
			_, bad := clpNumbers("wsl", clpE3[:7], body)
			clpRefuses(t, append(bad, clpCaptures("wsl", clpE3[:7], body)...), c.want)
		})
	}
}

func TestClpNotes(t *testing.T) {
	root, err := m5clRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	const file = ":src/harness/internal/session/store/allevents/testdata/persisted.notes"
	at, err := m5bvGit(root).lines("show", "HEAD"+file)
	if err != nil {
		t.Fatal(err)
	}
	middle := []string{"subagent/started 1->1 4c62226a", "subagent/started 1->1 362eb8eb", "approval/asked 2->2 c4742aca", "grant/created 1->1 567af466", "browser/state 0->1 9304a1a9"}
	i := slices.IndexFunc(at, func(l string) bool { return strings.HasPrefix(l, "schedule/seen 0->1 ") })
	for _, c := range []struct {
		name, want string
		edit       func(at, then []string)
	}{
		{"as committed", "", func(_, _ []string) {}},
		{"the two subagent/started lines swapped", "4c62226a", func(at, _ []string) { at[i+1], at[i+2] = at[i+2], at[i+1] }},
		{"another run-start hash", "32cb1c65", func(at, _ []string) { at[i+6] = strings.Replace(at[i+6], "32cb1c65", "32cb1c66", 1) }},
		{"a text that changed since", "not a line of the second commit", func(_, then []string) {
			then[slices.Index(then, at[i+4])] += " more"
		}},
		{"no schedule/seen line", "no \"schedule/seen", func(at, _ []string) { at[i] = "x" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b := slices.Clone(at), slices.Clone(at)
			c.edit(a, b)
			_, bad := clpNotes(a, b, "schedule/seen 0->1", middle, "workflow/run-start 1->1 32cb1c65")
			clpRefuses(t, bad, c.want)
		})
	}
}
