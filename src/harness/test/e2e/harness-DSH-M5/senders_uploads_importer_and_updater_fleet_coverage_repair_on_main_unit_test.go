//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const fcrCaseFOut = "--- FAIL: TestStdioServerOutlivesStartup (7.63s)\n" +
	"    fleet_test.go:72: Close: fleet: stub: stop not confirmed\n" +
	"FAIL\n" +
	"coverage: 95.1% of statements in ./internal/connect/mcp/fleet\n" +
	"FAIL\t" + fcrPkg + "\t12.3s\n" +
	"FAIL\n"

func TestFleetRepairCaseFAcceptsOnlyTheFlake(t *testing.T) {
	if err := fcrCaseF(fcrCaseFOut); err != nil {
		t.Fatalf("the plain case F output: %v", err)
	}
	for name, out := range map[string]string{
		"second failing test":    fcrCaseFOut + "--- FAIL: TestFleetBranchX (0.01s)\n    x_test.go:1: boom\n",
		"other error line":       strings.Replace(fcrCaseFOut, "stop not confirmed", "stop timed out", 1),
		"extra error line":       strings.Replace(fcrCaseFOut, "confirmed\n", "confirmed\n    fleet_test.go:80: more\n", 1),
		"panic":                  fcrCaseFOut + "panic: runtime error\n",
		"data race":              fcrCaseFOut + "WARNING: DATA RACE\n",
		"branch test line":       fcrCaseFOut + "    fleet_branches_test.go:12: log\n",
		"another package failed": fcrCaseFOut + "FAIL\t" + pcrModule + "/internal/other\t1.0s\n",
		"other test failed":      strings.Replace(fcrCaseFOut, "TestStdioServerOutlivesStartup", "TestStdioServerStarts", 1),
		"no failure":             "ok  \t" + fcrPkg + "\t1.0s\n",
	} {
		if fcrCaseF(out) == nil {
			t.Errorf("%s: read as case F", name)
		}
	}
}

func TestFleetRepairJudgesChangedCoverage(t *testing.T) {
	line := func(rest string) string { return "changed-coverage: " + fcrPkg + " " + rest + "\n" }
	binFail := line("not judged (test binary " + fcrPkg + ".test failed)")
	for _, c := range []struct {
		name    string
		out     string
		exit    int
		windows bool
		want    fcrOutcome
	}{
		{"pass", line("95.7% floor 85 complete"), 0, false, fcrPass},
		{"pass at the floor", line("85.0% floor 85 complete"), 0, true, fcrPass},
		{"under the floor", line("84.9% floor 85 complete"), 0, false, fcrGap},
		{"other floor", line("95.7% floor 80 complete"), 0, false, fcrGap},
		{"not complete", line("95.7% floor 85 partial"), 0, false, fcrGap},
		{"pass line but exit 1", line("95.7% floor 85 complete"), 1, false, fcrGap},
		{"pass line but FAILED", line("95.7% floor 85 complete") + "changed-coverage: FAILED: x\n", 0, false, fcrGap},
		{"discovery limit", "changed-coverage: not judged (limit during discovery)\n", 0, false, fcrInconclusive},
		{"discovery limit with a fleet line", "changed-coverage: not judged (limit during discovery)\n" + line("95.7% floor 85 complete"), 0, false, fcrPass},
		{"another binary failed", line("not judged (test binary " + pcrModule + "/internal/release/pywheel.test failed)"), 0, false, fcrInconclusive},
		{"own binary, case F, Windows", fcrCaseFOut + binFail, 0, true, fcrInconclusiveF},
		{"own binary, case F, WSL", fcrCaseFOut + binFail, 0, false, fcrGap},
		{"own binary, not case F", "--- FAIL: TestFleetBranchX (0.01s)\n    x: y\n" + binFail, 0, true, fcrGap},
		{"no fleet line", "ok\n", 0, false, fcrGap},
		{"two fleet lines", line("95.7% floor 85 complete") + line("95.7% floor 85 complete"), 0, false, fcrGap},
	} {
		if got, _ := fcrJudge(c.out, c.exit, c.windows); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func fcrSum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func TestFleetRepairRebuildsSplitBlocks(t *testing.T) {
	whole := "line 1\n```inner fence```\nline 3\n"
	part1 := "### Fleet run output (P-120), part 1 of 2: run on `abc`\n\n- Head: `abc`\n- Exit code: 0 (see below)\n" +
		"- `sha256sum` (LF): `" + fcrSum(whole) + "  f.txt`\n\n````text\nline 1\n```inner fence```\n````\n"
	part2 := "### Fleet run output (P-120), part 2 of 2: run on `abc`\n\n````\nline 3\n````\n"
	quoted := "> Re: something\n> ### Fleet run output (P-120), part 2 of 2: run on `abc`\n> ```\n> other\n> ```\n"
	parts := append(fcrParts("comment 2", part2+"\n"+quoted), fcrParts("description", "intro\n\n"+part1)...)
	pubs := fcrPubs(parts)
	if len(pubs) != 1 {
		t.Fatalf("%d published files, want 1", len(pubs))
	}
	p := pubs[0]
	if err := p.verify(); err != nil {
		t.Fatalf("rebuild: %v (text %q)", err, p.text)
	}
	if p.head != "abc" || p.exit != 0 || p.exitErr != nil || p.partsJoined != 2 || p.name != "run on `abc`" {
		t.Errorf("header read as %+v", p)
	}

	if p := fcrPubs(fcrParts("description", part1))[0]; p.err == nil || !strings.Contains(p.err.Error(), "part 2 of 2 is not published") {
		t.Errorf("a missing part: %v", p.err)
	}
	other := strings.Replace(part2, "line 3", "line three", 1)
	if p := fcrPubs(fcrParts("d", part1+part2+other))[0]; p.err == nil {
		t.Error("a part published twice with different text rebuilt")
	}
	tampered := fcrPubs(fcrParts("d", part1+strings.Replace(part2, "line 3", "line 4", 1)))[0]
	if tampered.verify() == nil {
		t.Error("a changed part passed its sha256 check")
	}
}

func TestFleetRepairReadsProfileBlock(t *testing.T) {
	prof := "mode: set\na.go:1.1,2.2 3 1\na.go:3.1,4.2 1 0\n"
	doc := "### Fleet qualifying profile (P-120)\n\n- Head: `e84363488e05849c2cc98ff635fbfacb88886eed`\n- Form: skip\n" +
		"- Command: `" + fcrSkipCmd + "` (Windows lane host)\n- Exit code: 0; no `--- FAIL` line\n" +
		"- Counts: 3 covered of 4 statements\n- `sha256sum`: `" + fcrSum(prof) + "  fleet.out`\n\n```\n" + prof + "```\n\n### Next\n"
	pubs := fcrPubs(fcrParts("comment", doc))
	if len(pubs) != 1 {
		t.Fatalf("%d files", len(pubs))
	}
	p := pubs[0]
	if err := p.verify(); err != nil {
		t.Fatal(err)
	}
	cv, err := pcrCount(p.text)
	if err != nil || cv.covered != p.covered || cv.total != p.total || !p.counts || p.cmd != fcrSkipCmd || p.name != "" {
		t.Errorf("profile read as %+v, recount %+v %v", p, cv, err)
	}
}

func TestFleetRepairSettlesHosts(t *testing.T) {
	run := func(n int, o fcrOutcome) fcrCCRun { return fcrCCRun{n: n, outcome: o} }
	pass, inc, incF := fcrPass, fcrInconclusive, fcrInconclusiveF
	for _, c := range []struct {
		name       string
		host       string
		runs       []fcrCCRun
		qualifying bool
		ok         bool
	}{
		{"first run passes", "Windows", []fcrCCRun{run(1, pass)}, false, true},
		{"second run passes after an inconclusive", "WSL", []fcrCCRun{run(1, inc), run(2, pass)}, false, true},
		{"run after the settling run", "WSL", []fcrCCRun{run(1, pass), run(2, inc)}, false, false},
		{"gap before a pass", "WSL", []fcrCCRun{run(1, fcrGap), run(2, pass)}, false, false},
		{"four runs", "WSL", []fcrCCRun{run(1, inc), run(2, inc), run(3, inc), run(4, pass)}, false, false},
		{"unsettled", "WSL", []fcrCCRun{run(1, inc)}, false, false},
		{"three inconclusive in WSL", "WSL", []fcrCCRun{run(1, inc), run(2, inc), run(3, inc)}, true, false},
		{"three inconclusive on Windows, no case F", "Windows", []fcrCCRun{run(1, inc), run(2, inc), run(3, inc)}, true, false},
		{"covered (P-120 (3))", "Windows", []fcrCCRun{run(1, inc), run(2, incF), run(3, inc)}, true, true},
		{"case F with no qualifying profile", "Windows", []fcrCCRun{run(1, incF), run(2, incF), run(3, incF)}, false, false},
		{"numbering gap", "WSL", []fcrCCRun{run(2, pass)}, false, false},
	} {
		if _, err := fcrSettle(c.host, c.runs, c.qualifying); (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestFleetRepairCoveredAssertsItsRuns(t *testing.T) {
	h := strings.Repeat("a", 40)
	run := func(n int, o fcrOutcome) fcrCCRun { return fcrCCRun{n: n, head: h, outcome: o} }
	inc, incF := fcrInconclusive, fcrInconclusiveF
	ok := func(string) error { return nil }
	for _, c := range []struct {
		name       string
		host       string
		runs       []fcrCCRun
		qualifying func(string) error
		ok         bool
	}{
		{"covered (P-120 (3))", "Windows", []fcrCCRun{run(1, inc), run(2, incF), run(3, inc)}, ok, true},
		{"covered claimed in WSL", "WSL", []fcrCCRun{run(1, inc), run(2, incF), run(3, inc)}, ok, false},
		{"covered claimed on two runs", "Windows", []fcrCCRun{run(1, incF), run(2, inc)}, ok, false},
		{"covered claimed with no case F", "Windows", []fcrCCRun{run(1, inc), run(2, inc), run(3, inc)}, ok, false},
		{"covered claimed with a gap", "Windows", []fcrCCRun{run(1, incF), run(2, fcrGap), run(3, inc)}, ok, false},
		{"covered claimed across two heads", "Windows", []fcrCCRun{run(1, incF), run(2, inc), {n: 3, head: strings.Repeat("b", 40), outcome: inc}}, ok, false},
		{"covered claimed with no qualifying profile", "Windows", []fcrCCRun{run(1, incF), run(2, inc), run(3, inc)}, func(string) error { return fmt.Errorf("no profile") }, false},
	} {
		if err := fcrCovered(c.host, c.runs, c.qualifying); (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestFleetRepairTableCells(t *testing.T) {
	block := "intro\n\n**Check of T** (x):\n\n| # | Head | Command |\n|---|---|---|\n| 1 | `abc` | `a | b` and c |\n\nafter\n| x |\n"
	rows, err := fcrTable(block, "**Check of T**")
	if err != nil || len(rows) != 1 || rows[0]["Command"] != "`a | b` and c" || rows[0]["Head"] != "`abc`" {
		t.Fatalf("rows %q, %v", rows, err)
	}
	if fcrCmd(rows[0]["Command"]) != "a | b" || fcrCmd("`x > <file> 2>&1`") != "x" {
		t.Error("fcrCmd")
	}
}

func TestFleetRepairRecordSeal(t *testing.T) {
	s := &fcrSuite{head: strings.Repeat("ab", 20)}
	dir := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	r := fcrWSLRun{label: "s1-cover", checkout: "fresh", profile: "mode: set\na.go:1.1,2.2 2 1\n"}
	r.run = pcrRun{cmd: fcrCoverCmd, out: "ok  \t" + fcrPkg + "\t1.0s\n", exit: 0}
	if err := s.writeRecord(&r, "WSL Ubuntu-24.04", "go version go1.27.5 linux/amd64", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := s.wslRun("s1-cover", fcrCoverCmd, nil)
	if err != nil || got.run.out != r.run.out || got.profile != r.profile || got.cv.covered != 2 || !got.replayed {
		t.Fatalf("replay %+v, %v", got, err)
	}
	if _, err := s.wslRun("s1-cover", fcrRaceCmd, nil); err == nil {
		t.Error("a record replayed for another command")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, r.record))
	if err := os.WriteFile(filepath.Join(dir, r.record), []byte(strings.Replace(string(raw), "exit: 0", "exit: 1", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.wslRun("s1-cover", fcrCoverCmd, nil); err == nil || !strings.Contains(err.Error(), "does not seal") {
		t.Errorf("a changed record replayed: %v", err)
	}
	t.Setenv(fcrLiveEnv, "")
	if _, err := s.wslRun("s1-race", fcrRaceCmd, nil); err == nil || !strings.Contains(err.Error(), "no sealed record") {
		t.Errorf("a missing record: %v", err)
	}
}

func TestFleetRepairBudgetsRunsPerHead(t *testing.T) {
	h, a := strings.Repeat("a", 40), strings.Repeat("b", 40)
	run := func(n int, o fcrOutcome) fcrCCRun { return fcrCCRun{n: n, outcome: o} }
	inc, incF := fcrInconclusive, fcrInconclusiveF
	ok := func(string) error { return nil }
	for _, c := range []struct {
		name          string
		host          string
		groups        map[string][]fcrCCRun
		qualifying    func(string) error
		settled, next bool
	}{
		{"two runs on each of two heads are not four on one", "WSL", map[string][]fcrCCRun{a: {run(1, inc), run(2, inc)}, h: {run(1, inc), run(2, inc)}}, ok, false, true},
		{"a pass on a head with H's inputs settles", "WSL", map[string][]fcrCCRun{a: {run(1, fcrPass)}, h: {run(1, inc)}}, ok, true, false},
		{"no run on H", "WSL", map[string][]fcrCCRun{a: {run(1, inc)}}, ok, false, true},
		{"three inconclusive on H in WSL", "WSL", map[string][]fcrCCRun{h: {run(1, inc), run(2, inc), run(3, inc)}}, ok, false, false},
		{"case F with a qualifying profile", "Windows", map[string][]fcrCCRun{h: {run(1, inc), run(2, incF), run(3, inc)}}, ok, true, false},
		{"case F without one", "Windows", map[string][]fcrCCRun{h: {run(1, incF), run(2, incF), run(3, incF)}}, func(string) error { return fmt.Errorf("(i) and (ii) on two heads") }, false, false},
		{"a gap on H", "WSL", map[string][]fcrCCRun{h: {run(1, fcrGap)}}, ok, false, false},
		{"a fourth run on another head is caught though H settles", "WSL", map[string][]fcrCCRun{a: {run(1, inc), run(2, inc), run(3, inc), run(4, fcrPass)}, h: {run(1, fcrPass)}}, ok, false, false},
		{"a run after another head's pass is caught though H settles", "Windows", map[string][]fcrCCRun{a: {run(1, fcrPass), run(2, inc)}, h: {run(1, fcrPass)}}, ok, false, false},
		{"misnumbered runs on another head are caught though it settles first", "WSL", map[string][]fcrCCRun{a: {run(1, fcrPass)}, h: {run(2, inc)}}, ok, false, false},
		{"three inconclusive with no case F on another head are a gap though H settles", "WSL", map[string][]fcrCCRun{a: {run(1, inc), run(2, inc), run(3, inc)}, h: {run(1, fcrPass)}}, ok, false, false},
		{"case F with no qualifying profile on another head is a gap though H settles", "Windows", map[string][]fcrCCRun{a: {run(1, incF), run(2, inc), run(3, inc)}, h: {run(1, fcrPass)}}, func(head string) error {
			if head == a {
				return fmt.Errorf("(i) and (ii) on two heads")
			}
			return nil
		}, false, false},
	} {
		d := fcrDecide(c.host, c.groups, h, c.qualifying)
		if (d.err == nil) != c.settled || d.next != c.next {
			t.Errorf("%s: err %v next %v, want settled %v next %v", c.name, d.err, d.next, c.settled, c.next)
		}
	}
}

func TestFleetRepairNamesTheMissingWindowsRun(t *testing.T) {
	h, tt := strings.Repeat("a", 40), strings.Repeat("c", 40)
	row := func(head string, exit int, out string) *fcrCheckRow {
		return &fcrCheckRow{head: head, exit: exit, pub: &fcrPub{text: out}}
	}
	caseF := row(tt, 1, fcrCaseFOut)
	for _, c := range []struct {
		name string
		p    fcrProof
		want string
		bad  bool
	}{
		{"nothing recorded", fcrProof{}, fcrCoverCmd, false},
		{"no TestFleetBranch run", fcrProof{cover: row(tt, 0, "ok")}, fcrBranchCmdV, false},
		{"no TestFleetBranch run after case F", fcrProof{cover: caseF}, fcrBranchCmdV, false},
		{"case F after a failed TestFleetBranch run", fcrProof{cover: caseF, branch: row(tt, 1, "--- FAIL: TestFleetBranchX (0.01s)\n")}, "", true},
		{"case F with (i) after a failed TestFleetBranch run", fcrProof{cover: caseF, branch: row(tt, 1, "FAIL\n"), skip: row(h, 0, "ok")}, "", true},
		{"ordinary and complete", fcrProof{cover: row(tt, 0, "ok"), branch: row(tt, 0, "ok")}, "", false},
		{"case F alone, as T's", fcrProof{cover: caseF, branch: row(tt, 0, "ok")}, fcrSkipCmd, false},
		{"case F with (i) on H", fcrProof{cover: caseF, branch: row(tt, 0, "ok"), skip: row(h, 0, "ok")}, fcrAloneCmd, false},
		{"case F with (i) and (ii)", fcrProof{cover: caseF, branch: row(tt, 0, "ok"), skip: row(h, 0, "ok"), alone: row(h, 0, "ok")}, "", false},
		{"(i) on another head without (ii)", fcrProof{cover: caseF, branch: row(tt, 0, "ok"), skip: row(tt, 0, "ok")}, "", true},
		{"a failed coverage run that is not case F", fcrProof{cover: row(tt, 1, "--- FAIL: TestX (0.1s)\n"), branch: row(tt, 0, "ok")}, "", true},
	} {
		c.p.target = h
		got, err := fcrWindowsNext(&c.p)
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("%s: %q, %v; want %q, error %v", c.name, got, err, c.want, c.bad)
		}
	}
}

// fcrFake records what a run publishes, in order. desc is the PR's
// description as GitHub holds it; the suite sees it only through reload.
type fcrFake struct {
	s        *fcrSuite
	desc     string
	posts    []string
	events   []string
	failPost bool
}

func fcrFakeSuite(t *testing.T, out fcrRunOut) *fcrFake {
	body := "## " + fcrBlockT + "\n\n" + fcrCheckTable + " (x):\n\n| # | Head | Host | Command | Exit | Result | Output |\n|---|---|---|---|---|---|---|\n" +
		"| 1 | `cccccccc` | Windows | `" + fcrCoverCmd + "` | 1 | case F | x |\n\n" +
		fcrCCTable + " (x):**\n\n| # | Head | Host | Output file | Exit | Fleet line | Outcome |\n|---|---|---|---|---|---|---|\n" +
		"| WSL 1 | `aaaaaaaa` | WSL | f | 0 | `x` | **(c) inconclusive** |\n\nafter\n"
	f := &fcrFake{s: &fcrSuite{head: strings.Repeat("a", 40), body: body}, desc: body}
	run := func() (fcrRunOut, error) {
		f.events = append(f.events, "run")
		o := out
		if o.profile != "" {
			o.cleanup = func() { f.events = append(f.events, "cleanup") }
		}
		return o, nil
	}
	f.s.ex = &fcrExec{
		winRun: func(string) (fcrRunOut, error) { return run() },
		ccRun:  func(string) (fcrRunOut, error) { return run() },
		post: func(b string) error {
			if f.failPost {
				return fmt.Errorf("gh: HTTP 502")
			}
			f.posts, f.events = append(f.posts, b), append(f.events, "post")
			return nil
		},
		edit: func(b string) error { f.desc, f.events = b, append(f.events, "edit"); return nil },
		reload: func() error {
			f.s.body, f.s.pubs = f.desc, f.pubs()
			f.events = append(f.events, "reload")
			return nil
		},
	}
	return f
}

func (f *fcrFake) pubs() []*fcrPub {
	var parts []fcrPart
	for i, b := range f.posts {
		parts = append(parts, fcrParts(fmt.Sprint("comment ", i), b)...)
	}
	return fcrPubs(parts)
}

func TestFleetRepairPublishesWindowsRun(t *testing.T) {
	prof := "mode: set\na.go:1.1,2.2 3 1\na.go:3.1,4.2 1 0\n"
	f := fcrFakeSuite(t, fcrRunOut{out: "ok  \t" + fcrPkg + "\t9.1s\r\n", profile: prof})
	if err := f.s.windowsRun(fcrSkipCmd, &fcrProof{target: f.s.head}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.events, ","); got != "run,post,post,edit,cleanup" {
		t.Errorf("events %s: the profile must be removed only after counting and publication", got)
	}
	block, _ := pcrBlock(f.desc, fcrBlockT)
	rows, err := fcrTable(block, fcrCheckTable)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows %v, %v", rows, err)
	}
	r := rows[1]
	if r["#"] != "2" || !strings.HasPrefix(r["Command"], "(i) ") || fcrCmd(r["Command"]) != fcrSkipCmd || r["Exit"] != "0" || !strings.Contains(r["Result"], "3 of 4") || !strings.Contains(r["Result"], "no `--- FAIL`") {
		t.Errorf("row %q", r)
	}
	m := fcrOutRefRe.FindStringSubmatch(r["Output"])
	pubs := f.pubs()
	if m == nil || len(pubs) != 2 {
		t.Fatalf("output %q, %d files", r["Output"], len(pubs))
	}
	for _, p := range pubs {
		if err := p.verify(); err != nil || p.head != f.s.head || p.cmd != fcrSkipCmd || p.exit != 0 || p.exitErr != nil {
			t.Errorf("%s: %+v, %v", p.title(), p, err)
		}
	}
	if pubs[0].kind != fcrOutKind || pubs[0].name != strings.TrimSpace(m[1]) || pubs[0].text != "ok  \t"+fcrPkg+"\t9.1s\n" {
		t.Errorf("the output block %+v is not the row's", pubs[0])
	}
	if p := pubs[1]; p.kind != fcrProfKind || p.text != prof || !p.counts || p.covered != 3 || p.total != 4 {
		t.Errorf("the profile block %+v", p)
	}

	f = fcrFakeSuite(t, fcrRunOut{out: fcrCaseFOut, exit: 1, profile: prof})
	if err := f.s.windowsRun(fcrCoverCmd, &fcrProof{target: f.s.head}); err != nil {
		t.Fatal(err)
	}
	if pubs := f.pubs(); len(pubs) != 1 || pubs[0].kind != fcrOutKind {
		t.Errorf("a case-F coverage run published %d files; its profile does not qualify", len(pubs))
	}
}

func TestFleetRepairPublishesChangedCoverageRun(t *testing.T) {
	long := strings.Repeat("ok  \tgithub.com/x/y\t0.1s\n", 2*fcrPartLimit/24) + "changed-coverage: " + fcrPkg + " 95.7% floor 85 complete\n"
	f := fcrFakeSuite(t, fcrRunOut{out: long})
	if err := f.s.ccPublish("Windows", 1); err != nil {
		t.Fatal(err)
	}
	pubs := f.pubs()
	if len(f.posts) < 3 || len(pubs) != 1 || pubs[0].verify() != nil || pubs[0].text != long || pubs[0].cmd != pcrChangedCmd {
		t.Fatalf("%d posts rebuilt as %+v", len(f.posts), pubs)
	}
	block, _ := pcrBlock(f.desc, fcrBlockT)
	rows, _ := fcrTable(block, fcrCCTable)
	r := rows[len(rows)-1]
	m := fcrOutRefRe.FindStringSubmatch(r["Outcome"])
	if r["#"] != "Windows 1" || !strings.Contains(r["Outcome"], "**(a) pass**") || m == nil || strings.TrimSpace(m[1]) != pubs[0].name || r["Fleet line"] != "`changed-coverage: "+fcrPkg+" 95.7% floor 85 complete`" {
		t.Errorf("row %q", r)
	}
	f = fcrFakeSuite(t, fcrRunOut{out: "changed-coverage: " + fcrPkg + " 70.0% floor 85 complete\n", exit: 1})
	if err := f.s.ccPublish("WSL", 2); err == nil || !strings.Contains(err.Error(), "plan gap") || len(f.posts) != 1 {
		t.Errorf("a plan gap: %v, %d posts", err, len(f.posts))
	}
}

func TestFleetRepairSecondHostKeepsTheFirstHostsRow(t *testing.T) {
	f := fcrFakeSuite(t, fcrRunOut{out: "changed-coverage: " + fcrPkg + " 95.7% floor 85 complete\n"})
	if err := f.s.ccPublish("WSL", 2); err != nil {
		t.Fatal(err)
	}
	if err := f.s.ccPublish("Windows", 1); err != nil {
		t.Fatal(err)
	}
	block, _ := pcrBlock(f.desc, fcrBlockT)
	rows, err := fcrTable(block, fcrCCTable)
	var got []string
	for _, r := range rows {
		got = append(got, r["#"])
	}
	if err != nil || strings.Join(got, ",") != "WSL 1,WSL 2,Windows 1" {
		t.Errorf("the description holds rows %q (%v), want WSL 1, WSL 2 and Windows 1", got, err)
	}
}

func TestFleetRepairKeepsAnUnpublishedRun(t *testing.T) {
	prof := "mode: set\na.go:1.1,2.2 3 1\n"
	dir := t.TempDir()
	f := fcrFakeSuite(t, fcrRunOut{out: "ok  \t" + fcrPkg + "\t9.1s\n", profile: prof, dir: dir})
	f.failPost = true
	err := f.s.windowsRun(fcrSkipCmd, &fcrProof{target: f.s.head})
	if err == nil || !strings.Contains(err.Error(), dir) || slices.Contains(f.events, "cleanup") || f.desc != f.s.body {
		t.Fatalf("a failed publication: %v, events %v", err, f.events)
	}
	label := "windows-" + fcrShort(f.s.head) + "-run-2"
	for name, want := range map[string]string{label + ".out.txt": "ok  \t" + fcrPkg + "\t9.1s\n", label + ".cover": prof} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s kept as %q, %v", name, b, err)
		}
	}

	f = fcrFakeSuite(t, fcrRunOut{out: "changed-coverage: " + fcrPkg + " 95.7% floor 85 complete\n"})
	f.failPost = true
	err = f.s.ccPublish("Windows", 1)
	if err == nil || !strings.Contains(err.Error(), "kept in ") {
		t.Fatalf("a failed changed-coverage publication: %v", err)
	}
	_, after, _ := strings.Cut(err.Error(), "kept in ")
	kept := strings.Fields(after)[0]
	t.Cleanup(func() { os.RemoveAll(kept) })
	if b, err := os.ReadFile(filepath.Join(kept, "windows-changed-coverage-"+fcrShort(f.s.head)+"-run-1.out.txt")); err != nil || !strings.Contains(string(b), "95.7%") {
		t.Errorf("the changed-coverage output is not kept: %q, %v", b, err)
	}
}

func TestFleetRepairCompletesAFreshCaseFCheck(t *testing.T) {
	root, head := fcrRepo(t)
	f := fcrFakeSuite(t, fcrRunOut{})
	f.s.git, f.s.head = &pcrSuite{root: root}, head
	f.s.body = "## " + fcrBlockT + "\n\n" + fcrCheckTable + " (x):\n\n| # | Head | Host | Command | Exit | Result | Output |\n|---|---|---|---|---|---|---|\n" +
		"| 1 | `" + fcrShort(head) + "` | WSL | `" + fcrCoverCmd + "` | 0 | ok | x |\n\nafter\n"
	f.desc = f.s.body
	prof := "mode: set\na.go:1.1,2.2 3 1\na.go:3.1,4.2 1 0\n"
	ok := "ok  \t" + fcrPkg + "\t9.1s\n"
	outs := map[string]fcrRunOut{
		fcrCoverCmd:   {out: fcrCaseFOut, exit: 1, profile: prof},
		fcrBranchCmdV: {out: "=== RUN   TestFleetBranchX\n--- PASS: TestFleetBranchX (0.01s)\nPASS\n" + ok},
		fcrSkipCmd:    {out: ok, profile: prof},
		fcrAloneCmd:   {out: ok},
	}
	var ran []string
	f.s.ex.winRun = func(cmd string) (fcrRunOut, error) {
		ran = append(ran, cmd)
		return outs[cmd], nil
	}
	p, err := f.s.windowsRecord()
	if err != nil {
		t.Fatalf("a fresh case-F check after runs %q: %v", ran, err)
	}
	if want := []string{fcrCoverCmd, fcrBranchCmdV, fcrSkipCmd, fcrAloneCmd}; !slices.Equal(ran, want) || p.form != "skip" || p.prof == nil || p.profCv.covered != 3 || p.profCv.total != 4 {
		t.Errorf("runs %q, form %q, profile %+v %+v", ran, p.form, p.prof, p.profCv)
	}
	if p.branch == nil || p.branch.cmd != fcrBranchCmdV {
		t.Errorf("the TestFleetBranch row %+v is not the -v run", p.branch)
	}
	if err := fcrHashes(p); err != nil {
		t.Errorf("the completed record's files: %v", err)
	}

	f = fcrFakeSuite(t, fcrRunOut{})
	f.s.git, f.s.head = &pcrSuite{root: root}, head
	f.s.body = "## " + fcrBlockT + "\n\n" + fcrCheckTable + " (x):\n\n| # | Head | Host | Command | Exit | Result | Output |\n|---|---|---|---|---|---|---|\n" +
		"| 1 | `" + fcrShort(head) + "` | WSL | `" + fcrCoverCmd + "` | 0 | ok | x |\n\nafter\n"
	f.desc = f.s.body
	outs[fcrBranchCmdV] = fcrRunOut{out: "--- FAIL: TestFleetBranchX (0.01s)\n    x_test.go:1: boom\nFAIL\n", exit: 1}
	ran = nil
	f.s.ex.winRun = func(cmd string) (fcrRunOut, error) {
		ran = append(ran, cmd)
		return outs[cmd], nil
	}
	if _, err := f.s.windowsRecord(); err == nil || !strings.Contains(err.Error(), "plan gap") || !slices.Equal(ran, []string{fcrCoverCmd, fcrBranchCmdV}) {
		t.Errorf("a failed TestFleetBranch run after case F: runs %q, %v; want a plan gap before (i) and (ii)", ran, err)
	}
}

// fcrRepo is a one-commit repository, for the steps that resolve the
// record's abbreviated heads with git.
func fcrRepo(t *testing.T) (root, head string) {
	root = t.TempDir()
	for _, a := range [][]string{{"init", "-q"}, {"-c", "user.name=x", "-c", "user.email=x@x", "commit", "-q", "--allow-empty", "-m", "h"}} {
		if _, err := pcrOut(root, "git", a...); err != nil {
			t.Fatalf("git: %v", err)
		}
	}
	head, err := pcrOut(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return root, strings.TrimSpace(head)
}

func TestFleetRepairWindowsRowCannotBorrowAWSLPass(t *testing.T) {
	root, head := fcrRepo(t)
	out := "changed-coverage: " + fcrPkg + " 95.7% floor 85 complete\n"
	for _, c := range []struct{ published, row string }{
		{"WSL Ubuntu-24.04 on the lane machine (go1.27.5 linux/amd64)", "Windows"},
		{"Windows lane host (go1.27.5 windows/amd64)", "WSL"},
		{"Windows lane host (go1.27.5 windows/amd64)", "Windows"},
	} {
		s := &fcrSuite{git: &pcrSuite{root: root}, head: head}
		name := c.published[:3] + " changed-coverage run 1"
		f := fcrFields(head, "x", pcrChangedCmd, 0, out)
		for i, l := range f {
			if strings.HasPrefix(l, "Host: ") {
				f[i] = "Host: " + c.published
			}
		}
		s.pubs = fcrPubs(fcrParts("comment", strings.Join(fcrRender(fcrOutKind, name, f, out, fcrPartLimit), "\n")))
		row := map[string]string{"#": c.row + " 1", "Head": "`" + fcrShort(head) + "`", "Exit": "0", "Fleet line": "`" + strings.TrimSpace(out) + "`", "Outcome": "**(a) pass**. Output: " + fcrRef(name, 1)}
		_, ok, err := s.ccRow(row)
		if want := fcrPubHost(c.published) == c.row; (err == nil && ok) != want {
			t.Errorf("a %s row on a block run on %q: ok %v, %v; want accepted %v", c.row, c.published, ok, err, want)
		}
	}
	r := &fcrCheckRow{head: head, host: "Windows", cmd: fcrBranchCmd, pub: &fcrPub{head: head, host: "WSL Ubuntu-24.04", cmd: fcrBranchCmd}}
	if err := fcrHeaderMatches(r); err == nil {
		t.Error("a Windows check-of-T row read a WSL block")
	}
}

func TestFleetRepairWSLRunNeedsPythonBeforeCheckout(t *testing.T) {
	defer func(o *testing.T) { fcrOuterT = o }(fcrOuterT)
	fcrOuterT = nil
	t.Setenv(fcrPythonEnv, " ")
	// s.git is nil, so reaching the checkout would panic: the preflight must
	// fail first, before a bounded run is spent.
	_, err := (&fcrSuite{}).liveCCRun("WSL")
	if err == nil || !strings.Contains(err.Error(), "preflight: python-runtime") || !strings.Contains(err.Error(), fcrPythonEnv) {
		t.Fatalf("WSL run without %s: error %v, want a python-runtime preflight naming it", fcrPythonEnv, err)
	}
}
