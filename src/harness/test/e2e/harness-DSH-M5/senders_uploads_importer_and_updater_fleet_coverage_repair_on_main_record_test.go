//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The Fleet repair on main (P-119) block's tables, read cell by cell.

// fcrTable is the first Markdown table after the line holding marker, as rows
// of column name -> cell.
func fcrTable(block, marker string) ([]map[string]string, error) {
	ls := strings.Split(strings.ReplaceAll(block, "\r\n", "\n"), "\n")
	i := slices.IndexFunc(ls, func(l string) bool { return strings.Contains(l, marker) })
	if i < 0 {
		return nil, fmt.Errorf("no %q table in the %s block", marker, fcrBlockT)
	}
	var cols []string
	var rows []map[string]string
	for _, l := range ls[i+1:] {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "|") {
			if cols != nil {
				break
			}
			continue
		}
		cells := fcrCells(t)
		switch {
		case cols == nil:
			cols = cells
		case strings.Trim(strings.Join(cells, ""), "-: ") == "":
		default:
			if len(cells) != len(cols) {
				return nil, fmt.Errorf("%q table row has %d cells, the header %d: %q", marker, len(cells), len(cols), t)
			}
			r := map[string]string{}
			for j, c := range cols {
				r[c] = cells[j]
			}
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("the %q table has no rows", marker)
	}
	return rows, nil
}

// fcrCells splits a table row on the pipes outside code spans.
func fcrCells(row string) []string {
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	var cells []string
	var b strings.Builder
	code := false
	for _, r := range row {
		switch {
		case r == '`':
			code = !code
		case r == '|' && !code:
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
			continue
		}
		b.WriteRune(r)
	}
	return append(cells, strings.TrimSpace(b.String()))
}

func fcrLeadInt(cell string) (int, error) {
	m := fcrLeadIntRe.FindStringSubmatch(cell)
	if m == nil {
		return 0, fmt.Errorf("no exit code in %q", cell)
	}
	return strconv.Atoi(m[1])
}

// ---- scenario 1: the Windows check of T, read from the record ----

type fcrCheckRow struct {
	n                 int
	head, host, cmd   string
	form, result, out string
	exit              int
	pub               *fcrPub // the row's published output, if it names one
}

type fcrProof struct {
	target                  string // the head the record must count for
	rows                    []*fcrCheckRow
	branch, cover, ordinary *fcrCheckRow
	caseF, skip, alone      *fcrCheckRow
	prof                    *fcrPub
	profCv                  pcrCover
	rebuilt                 []*fcrPub
	form                    string // "ordinary", "skip", or "" while the record is incomplete
}

// windowsProof reads the Windows rows of the check of T that count for
// target (target or a head it stands on). An incomplete record is no error:
// fcrWindowsNext names the run it still needs.
func (s *fcrSuite) windowsProof(target string) (*fcrProof, error) {
	block, ok := pcrBlock(s.body, fcrBlockT)
	if !ok {
		return nil, fmt.Errorf("PR #%d's description has no %s block", s.pr, fcrBlockT)
	}
	rows, err := fcrTable(block, "**Check of T**")
	if err != nil {
		return nil, err
	}
	p := &fcrProof{target: target}
	for _, r := range rows {
		row := &fcrCheckRow{host: r["Host"], result: r["Result"], out: r["Output"]}
		if row.n, err = strconv.Atoi(r["#"]); err != nil {
			return nil, fmt.Errorf("check of T: row %q", r["#"])
		}
		if row.head, err = s.full(r["Head"]); err != nil {
			return nil, err
		}
		if row.exit, err = fcrLeadInt(r["Exit"]); err != nil {
			return nil, fmt.Errorf("check of T row %d: %v", row.n, err)
		}
		row.cmd = fcrCmd(r["Command"])
		switch c := r["Command"]; {
		case strings.HasPrefix(c, "(i) "):
			row.form = "(i)"
		case strings.HasPrefix(c, "(ii) "):
			row.form = "(ii)"
		}
		if row.host != "Windows" {
			continue
		}
		why, err := s.standsOn(row.head, target)
		if err != nil {
			return nil, err
		}
		if why != "" {
			fmt.Printf("    | row %d on %s: %s does not stand on it (%s); not read\n", row.n, row.head[:12], target[:12], why)
			continue
		}
		p.rows = append(p.rows, row)
		fmt.Printf("    | row %d, Windows, %s, head %s, exit %d: %s\n", row.n, row.cmd, row.head, row.exit, row.result)
	}
	one := func(what string, f func(*fcrCheckRow) bool) (*fcrCheckRow, error) {
		var got []*fcrCheckRow
		for _, r := range p.rows {
			if f(r) {
				got = append(got, r)
			}
		}
		if len(got) > 1 {
			return nil, fmt.Errorf("check of T: %d Windows %s rows", len(got), what)
		}
		if len(got) == 0 {
			return nil, nil
		}
		return got[0], nil
	}
	var errs []error
	collect := func(r *fcrCheckRow, err error) *fcrCheckRow { errs = append(errs, err); return r }
	p.branch = collect(one("TestFleetBranch", func(r *fcrCheckRow) bool { return r.cmd == fcrBranchCmd || r.cmd == fcrBranchCmdV }))
	p.cover = collect(one("coverage command", func(r *fcrCheckRow) bool { return r.cmd == fcrCoverCmd }))
	p.skip = collect(one("(i)", func(r *fcrCheckRow) bool { return r.form == "(i)" && r.cmd == fcrSkipCmd }))
	p.alone = collect(one("(ii)", func(r *fcrCheckRow) bool { return r.form == "(ii)" && r.cmd == fcrAloneCmd }))
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	switch {
	case p.branch == nil || p.cover == nil:
	case p.cover.exit == 0:
		p.ordinary, p.form = p.cover, "ordinary"
	case p.skip != nil && p.alone != nil:
		p.caseF, p.form = p.cover, "skip"
	}
	return p, nil
}

// fcrWindowsNext is the next Windows run the record needs on target, "" when
// it is complete. It never repeats a recorded run, and never runs the
// coverage command again once a coverage run counts for target (P-120 (2)).
func fcrWindowsNext(p *fcrProof) (string, error) {
	switch {
	case p.cover == nil:
		return fcrCoverCmd, nil
	case p.branch == nil:
		return fcrBranchCmdV, nil
	case p.cover.exit == 0:
		return "", nil
	case p.cover.pub == nil:
		return "", fmt.Errorf("plan gap: the coverage run %d on %s exited %d and names no published output to read by P-120 (1)", p.cover.n, p.cover.head, p.cover.exit)
	}
	if err := fcrCaseF(p.cover.pub.text); err != nil {
		return "", fmt.Errorf("plan gap: the coverage run %d on %s exited %d and is not case F: %v", p.cover.n, p.cover.head, p.cover.exit, err)
	}
	// A failed TestFleetBranch run is a plan gap (P-120 (2)), so the
	// once-only (i) and (ii) runs are not spent on a check that cannot pass.
	if p.branch.exit != 0 {
		return "", fmt.Errorf("plan gap: the TestFleetBranch run %d on %s exited %d; (i) and (ii) do not run", p.branch.n, p.branch.head, p.branch.exit)
	}
	for _, r := range []*fcrCheckRow{p.skip, p.alone} {
		if r != nil && r.head != p.target && (p.skip == nil || p.alone == nil) {
			return "", fmt.Errorf("plan gap: %s ran on %s without its pair; the missing one would run on %s, and (i) and (ii) must share one head", r.form, r.head, p.target)
		}
	}
	switch {
	case p.skip == nil:
		return fcrSkipCmd, nil
	case p.alone == nil:
		return fcrAloneCmd, nil
	}
	return "", nil
}

// complete makes the Windows record of the check of T complete for H: each
// missing run runs once on H on the Windows host, its output and profile are
// published (P-120 (4)) and its row is added to the block.
func (s *fcrSuite) completeWindows(p *fcrProof) (*fcrProof, error) {
	// The record is read again after every run, so a check that needed all
	// four runs (case F) ends complete rather than out of runs.
	for ran := 0; ; ran++ {
		next, err := fcrWindowsNext(p)
		if err != nil || next == "" {
			return p, err
		}
		if ran == 4 {
			return nil, fmt.Errorf("the Windows record still lacks %q after four runs on H", next)
		}
		fmt.Printf("    | the Windows record lacks %q for %s; it runs once on H\n", next, p.target[:12])
		if err := s.windowsRun(next, p); err != nil {
			return nil, err
		}
		if err := s.reload(); err != nil {
			return nil, err
		}
		if p, err = s.windowsProof(s.head); err == nil {
			err = s.rebuild(p)
		}
		if err != nil {
			return nil, err
		}
	}
}

// windowsRecord reads the Windows record for H, rebuilds its published files
// and completes it with the runs it lacks.
func (s *fcrSuite) windowsRecord() (*fcrProof, error) {
	p, err := s.windowsProof(s.head)
	if err == nil {
		err = s.rebuild(p)
	}
	if err != nil {
		return nil, err
	}
	return s.completeWindows(p)
}

// rebuild rebuilds every published output the rows name and the qualifying
// profile.
func (s *fcrSuite) rebuild(p *fcrProof) error {
	var errs []error
	p.rebuilt, p.prof = nil, nil
	for _, r := range p.rows {
		m := fcrOutRefRe.FindStringSubmatch(r.out)
		if m == nil {
			fmt.Printf("    | row %d names no published output (%s)\n", r.n, r.out)
			continue
		}
		pub, err := s.pub(fcrOutKind, strings.TrimSpace(m[1]))
		if err != nil {
			errs = append(errs, fmt.Errorf("row %d: %v", r.n, err))
			continue
		}
		r.pub = pub
		p.rebuilt = append(p.rebuilt, pub)
		fmt.Printf("    | row %d: %s rebuilt from %d part(s) in %s, %d bytes\n", r.n, pub.title(), pub.partsJoined, strings.Join(pub.srcs, ", "), len(pub.text))
	}
	if q := map[string]*fcrCheckRow{"ordinary": p.ordinary, "skip": p.skip}[p.form]; q != nil {
		prof, err := s.profFor(q.head, q.cmd)
		if err != nil {
			errs = append(errs, err)
		} else {
			p.prof = prof
			p.rebuilt = append(p.rebuilt, prof)
			p.profCv, err = pcrCount(prof.text)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %v", prof.title(), err))
			}
			fmt.Printf("    | %s rebuilt from %s, recounted %d of %d statements\n", prof.title(), strings.Join(prof.srcs, ", "), p.profCv.covered, p.profCv.total)
		}
	}
	for _, r := range []*fcrCheckRow{p.caseF, p.skip, p.alone} {
		if r != nil && r.pub == nil {
			errs = append(errs, fmt.Errorf("row %d (%s) names no published Fleet run output (P-120) block", r.n, r.cmd))
		}
	}
	return errors.Join(errs...)
}

// profFor is the one published qualifying profile of cmd's run on head.
func (s *fcrSuite) profFor(head, cmd string) (*fcrPub, error) {
	var got []*fcrPub
	for _, p := range s.pubs {
		if p.kind != fcrProfKind || p.cmd != cmd {
			continue
		}
		if h, err := s.full(p.head); err == nil && h == head {
			got = append(got, p)
		}
	}
	if len(got) != 1 {
		return nil, fmt.Errorf("%d %s blocks name %q on %s, want one", len(got), fcrProfKind, cmd, head[:12])
	}
	return got[0], nil
}

func (st *fcrOwnState) readWindows() error {
	if err := st.s.evidence(); err != nil {
		return err
	}
	p, err := st.s.windowsRecord()
	st.proof, st.proofErr = p, err
	if err != nil {
		return err
	}
	fmt.Printf("    | the Windows check of T counts for H (%s form); no recorded Windows run is repeated\n", p.form)
	return nil
}

func (st *fcrOwnState) rebuild() error {
	if st.proof == nil {
		return fmt.Errorf("no Windows record read")
	}
	return st.s.rebuild(st.proof)
}

func (st *fcrOwnState) branchOK() error {
	if st.proof == nil || st.proof.branch == nil {
		return fmt.Errorf("no recorded Windows TestFleetBranch run read")
	}
	r := st.proof.branch
	if r.exit != 0 {
		return fmt.Errorf("the recorded TestFleetBranch run (row %d on %s) exited %d: %s", r.n, r.head, r.exit, r.result)
	}
	// A row with published output is judged by that hash-checked output;
	// only the recorded pre-P-120 row, which publishes none, falls back to
	// its Result cell.
	if r.pub == nil {
		if !strings.Contains(r.result, "no `--- FAIL`") {
			return fmt.Errorf("the recorded TestFleetBranch run (row %d on %s) names no published output and its result does not say no --- FAIL: %s", r.n, r.head, r.result)
		}
		fmt.Printf("    | row %d on %s: %s exited 0, %s (no published output; read from its Result cell)\n", r.n, r.head, r.cmd, r.result)
		return nil
	}
	if err := fcrHeaderMatches(r); err != nil {
		return fmt.Errorf("the recorded TestFleetBranch run (row %d on %s): %v", r.n, r.head, err)
	}
	if fails := pcrFailLines(r.pub.text); len(fails) > 0 {
		return fmt.Errorf("the recorded TestFleetBranch run (row %d on %s) exited 0 but %s has --- FAIL lines %q", r.n, r.head, r.pub.title(), fails)
	}
	if !fcrOKRe.MatchString(r.pub.text) {
		return fmt.Errorf("the recorded TestFleetBranch run (row %d on %s): %s has no %q ok line", r.n, r.head, r.pub.title(), fcrPkg)
	}
	fmt.Printf("    | row %d on %s: %s exited 0; %s names the same run, has an ok line and no --- FAIL line\n", r.n, r.head, r.cmd, r.pub.title())
	return nil
}

// fcrPubHost is the host a published block names: "WSL" or "Windows", the
// first word of its free-form Host field ("Windows lane host (go1.27.5 ...)").
func fcrPubHost(field string) string {
	if f := strings.Fields(field); len(f) > 0 {
		return f[0]
	}
	return ""
}

func fcrHeaderMatches(r *fcrCheckRow) error {
	p := r.pub
	switch {
	case p.head != r.head:
		return fmt.Errorf("%s names head %s, its row %s", p.title(), p.head, r.head)
	case fcrPubHost(p.host) != r.host:
		return fmt.Errorf("%s was run on host %q, its row on %s", p.title(), p.host, r.host)
	case p.cmd != r.cmd:
		return fmt.Errorf("%s names command %q, its row %q", p.title(), p.cmd, r.cmd)
	case p.exitErr != nil || p.exit != r.exit:
		return fmt.Errorf("%s names exit %d (%v), its row %d", p.title(), p.exit, p.exitErr, r.exit)
	}
	return nil
}

func (st *fcrOwnState) proofOK() error { return st.s.qualify(st.proof) }

// qualify checks a complete Windows record's coverage proof: an ordinary run,
// or the skip form with its case-F run, (i) and (ii) on one head standing on
// the case-F run's head, the qualifying profile at 86% or more.
func (s *fcrSuite) qualify(p *fcrProof) error {
	if p == nil || p.form == "" {
		return fmt.Errorf("the Windows record is incomplete")
	}
	at86 := func(cv pcrCover) error {
		if cv.total == 0 || 100*cv.covered < 86*cv.total {
			return fmt.Errorf("the qualifying profile counts %d of %d: 100*covered < 86*total", cv.covered, cv.total)
		}
		return nil
	}
	if p.form == "ordinary" {
		r := p.ordinary
		if r.pub == nil || fcrHeaderMatches(r) != nil || p.prof == nil || p.prof.head != r.head || p.prof.cmd != fcrCoverCmd || len(pcrFailLines(r.pub.text)) > 0 {
			return fmt.Errorf("the ordinary coverage run %d on %s has no matching published output and profile", r.n, r.head)
		}
		if err := at86(p.profCv); err != nil {
			return err
		}
		fmt.Printf("    | ordinary form: run %d on %s exited 0 at %d of %d\n", r.n, r.head, p.profCv.covered, p.profCv.total)
		return nil
	}
	var errs []error
	for _, r := range []*fcrCheckRow{p.caseF, p.skip, p.alone} {
		errs = append(errs, fcrHeaderMatches(r))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if p.skip.head != p.alone.head {
		return fmt.Errorf("(i) ran on %s and (ii) on %s: not one head", p.skip.head, p.alone.head)
	}
	why, err := s.standsOn(p.caseF.head, p.skip.head)
	if err != nil {
		return err
	}
	if why != "" {
		return fmt.Errorf("(i) and (ii)'s head %s does not stand on the case-F run's head %s: %s", p.skip.head, p.caseF.head, why)
	}
	if err := fcrCaseF(p.caseF.pub.text); err != nil {
		return fmt.Errorf("the coverage run %d on %s is not case F: %v", p.caseF.n, p.caseF.head, err)
	}
	for _, r := range []*fcrCheckRow{p.skip, p.alone} {
		if r.exit != 0 || len(pcrFailLines(r.pub.text)) > 0 || !fcrOKRe.MatchString(r.pub.text) {
			return fmt.Errorf("%s (row %d on %s) exited %d with --- FAIL lines %q", r.form, r.n, r.head, r.exit, pcrFailLines(r.pub.text))
		}
	}
	if p.prof == nil || p.prof.head != p.skip.head || p.prof.cmd != fcrSkipCmd || p.prof.exitErr != nil || p.prof.exit != 0 {
		return fmt.Errorf("the qualifying profile is not (i)'s on %s", p.skip.head)
	}
	if err := at86(p.profCv); err != nil {
		return err
	}
	fmt.Printf("    | case-F run %d on %s, listed and not judged\n", p.caseF.n, p.caseF.head)
	fmt.Printf("    | (i) run %d on %s: exit 0, no --- FAIL, 100*%d = %d >= 86*%d = %d\n", p.skip.n, p.skip.head, p.profCv.covered, 100*p.profCv.covered, p.profCv.total, 86*p.profCv.total)
	fmt.Printf("    | (ii) run %d on %s: exit 0, no --- FAIL\n", p.alone.n, p.alone.head)
	return nil
}

func (st *fcrOwnState) hashesOK() error { return fcrHashes(st.proof) }

// fcrHashes checks every rebuilt file's sha256, the profile's recount against
// its block's counts, and the case-F output against P-120 (1).
func fcrHashes(p *fcrProof) error {
	var errs []error
	for _, pub := range p.rebuilt {
		if err := pub.verify(); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Printf("    | %s: sha256 %s matches\n", pub.title(), pub.sum)
	}
	if p.prof != nil {
		if !p.prof.counts || p.prof.covered != p.profCv.covered || p.prof.total != p.profCv.total {
			errs = append(errs, fmt.Errorf("the profile recounts %d of %d, its block names %d of %d", p.profCv.covered, p.profCv.total, p.prof.covered, p.prof.total))
		} else {
			fmt.Printf("    | the profile's recount %d of %d equals its block's\n", p.profCv.covered, p.profCv.total)
		}
	}
	if p.caseF != nil {
		if err := fcrCaseF(p.caseF.pub.text); err != nil {
			errs = append(errs, fmt.Errorf("the rebuilt case-F output does not meet P-120 (1): %v", err))
		} else {
			fmt.Printf("    | the rebuilt case-F output meets P-120 (1)\n")
		}
	}
	if len(p.rebuilt) == 0 {
		errs = append(errs, fmt.Errorf("nothing was rebuilt"))
	}
	return errors.Join(errs...)
}

// ---- scenario 2: the diff, the blob and changed coverage ----

type fcrCCState struct {
	s       *fcrSuite
	list    []string
	blobSHA string
	groups  map[string]map[string][]fcrCCRun // host -> head -> its runs, numbered per head
	runs    map[string][]fcrCCRun            // host -> the deciding head's runs
	settled map[string]string
	errs    map[string]error
	next    map[string]bool // host -> H's next run may run
}

var fcrHosts = []string{"WSL", "Windows"}

func (st *fcrCCState) given() error {
	if err := st.s.evidence(); err != nil {
		return err
	}
	sh, err := st.s.git.git("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: service:repo-files): the checkout is shallow")
	}
	main, err := st.s.git.rev("refs/remotes/origin/main")
	if err != nil {
		return err
	}
	fmt.Printf("    | full-history checkout, origin/main %s, PR #%d head %s, description %d bytes\n", main[:12], st.s.pr, st.s.head[:12], len(st.s.body))
	return nil
}

func (st *fcrCCState) listDiff() error {
	ps := &pcrPinState{s: st.s.git}
	if err := ps.listDiff(); err != nil {
		return err
	}
	fmt.Printf("    $ git diff --name-status %s %s\n", ps.mb[:12], st.s.head[:12])
	var err error
	st.list, err = st.s.git.lines("diff", "--name-status", ps.mb, st.s.head)
	return err
}

func (st *fcrCCState) blob() error {
	fmt.Printf("    $ git rev-parse %s:%s\n", st.s.head[:12], fcrTestFile)
	out, err := st.s.git.git("rev-parse", st.s.head+":"+fcrTestFile)
	st.blobSHA = strings.TrimSpace(out)
	return err
}

// ccRow reads one Changed coverage row and rebuilds its published output;
// false when its head's measurement inputs differ from H's.
func (s *fcrSuite) ccRow(r map[string]string) (fcrCCRun, bool, error) {
	host, n, _ := strings.Cut(r["#"], " ")
	run := fcrCCRun{host: host, label: r["Outcome"]}
	if m := fcrTickRe.FindStringSubmatch(r["Fleet line"]); m != nil {
		run.cell = m[1]
	}
	var err error
	if run.n, err = strconv.Atoi(n); err != nil || !slices.Contains(fcrHosts, host) {
		return run, false, fmt.Errorf("changed coverage: row %q", r["#"])
	}
	if run.head, err = s.full(r["Head"]); err != nil {
		return run, false, err
	}
	same, err := s.sameInputs(run.head, s.head)
	if err != nil || !same {
		if err == nil {
			fmt.Printf("    | %s: on %s, whose measurement inputs differ from H's; not counted\n", r["#"], run.head[:12])
		}
		return run, false, err
	}
	m := fcrOutRefRe.FindStringSubmatch(run.label)
	if m == nil {
		return run, false, fmt.Errorf("%s: the outcome names no Fleet run output (P-120) block", r["#"])
	}
	if run.pub, err = s.pub(fcrOutKind, strings.TrimSpace(m[1])); err != nil {
		return run, false, fmt.Errorf("%s: %v", r["#"], err)
	}
	if err := run.pub.verify(); err != nil {
		return run, false, fmt.Errorf("%s: %v", r["#"], err)
	}
	p := run.pub
	exit, err := fcrLeadInt(r["Exit"])
	switch {
	case err != nil || p.exitErr != nil || exit != p.exit:
		return run, false, fmt.Errorf("%s: the row's exit %q and its block's %d (%v) differ", r["#"], r["Exit"], p.exit, p.exitErr)
	case p.head != run.head:
		return run, false, fmt.Errorf("%s: its block names head %s, the row %s", r["#"], p.head, run.head)
	case fcrPubHost(p.host) != host:
		return run, false, fmt.Errorf("%s: its block was run on host %q, the row records %s", r["#"], p.host, host)
	case p.cmd != pcrChangedCmd:
		return run, false, fmt.Errorf("%s: its block names command %q", r["#"], p.cmd)
	}
	run.outcome, run.fleet = fcrJudge(p.text, p.exit, host == "Windows")
	want := map[fcrOutcome]string{fcrPass: "**(a) pass**", fcrInconclusive: "**(c) inconclusive", fcrInconclusiveF: "**(c) inconclusive"}[run.outcome]
	if want == "" || !strings.Contains(run.label, want) || run.cell != run.fleet {
		return run, false, fmt.Errorf("%s: the rebuilt output reads %s with %q; the row records %q with %q", r["#"], run.outcome, run.fleet, run.cell, pcrTail(run.label, 1))
	}
	fmt.Printf("    | %s on %s: %s rebuilt (sha256 %s), exit %d, read as %s: %s\n", r["#"], run.head[:12], p.title(), p.sum[:12], p.exit, run.outcome, run.fleet)
	return run, true, nil
}

// windowsQualifies is nil when head has a qualifying Windows coverage
// profile, recorded on it or on a head it stands on, with its whole proof
// (ordinary form, or skip form with case F and the split record) valid.
func (s *fcrSuite) windowsQualifies(head string) error {
	p, err := s.windowsProof(head)
	if err == nil {
		err = s.rebuild(p)
	}
	if err == nil {
		err = s.qualify(p)
	}
	if err == nil {
		err = fcrHashes(p)
	}
	return err
}

func (st *fcrCCState) read() error {
	block, ok := pcrBlock(st.s.body, fcrBlockT)
	if !ok {
		return fmt.Errorf("PR #%d's description has no %s block", st.s.pr, fcrBlockT)
	}
	rows, err := fcrTable(block, fcrCCTable)
	if err != nil {
		return err
	}
	st.groups = map[string]map[string][]fcrCCRun{}
	st.runs, st.settled, st.errs, st.next = map[string][]fcrCCRun{}, map[string]string{}, map[string]error{}, map[string]bool{}
	for _, r := range rows {
		run, ok, err := st.s.ccRow(r)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if st.groups[run.host] == nil {
			st.groups[run.host] = map[string][]fcrCCRun{}
		}
		st.groups[run.host][run.head] = append(st.groups[run.host][run.head], run)
	}
	for _, h := range fcrHosts {
		d := fcrDecide(h, st.groups[h], st.s.head, st.s.windowsQualifies)
		st.runs[h], st.settled[h], st.errs[h], st.next[h] = d.runs, d.settled, d.err, d.next
	}
	return nil
}

// runIfUnsettled runs changed-coverage once on each host that H's record
// leaves unsettled with fewer than three runs on H, as H's next run there,
// and appends it to the PR evidence (P-87 (2)).
func (st *fcrCCState) runIfUnsettled() error {
	var errs []error
	ran := false
	for _, h := range fcrHosts {
		switch n := len(st.runs[h]); {
		case st.errs[h] == nil:
			fmt.Printf("    | %s: %s; changed-coverage is not run again on this head\n", h, st.settled[h])
		case st.next[h]:
			fmt.Printf("    | %s has no settlement on %s and %d of 3 runs there (%v): run %d runs once\n", h, st.s.head[:12], n, st.errs[h], n+1)
			if err := st.s.ccPublish(h, n+1); err != nil {
				errs = append(errs, err)
			}
			ran = true
			// The next host's row is appended to the description as it now
			// reads, never to the one read before this publication.
			if err := st.s.reload(); err != nil {
				return errors.Join(append(errs, err)...)
			}
		default:
			fmt.Printf("    | %s: %d runs on %s, none may follow: %v\n", h, n, st.s.head[:12], st.errs[h])
		}
	}
	if ran {
		if err := st.read(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (st *fcrCCState) listOK() error {
	want := "A\t" + fcrTestFile
	if len(st.list) != 1 || st.list[0] != want {
		return fmt.Errorf("the stage's diff is %q, want exactly %q", st.list, want)
	}
	fmt.Printf("    | %s\n", strings.ReplaceAll(st.list[0], "\t", "<TAB>"))
	return nil
}

func (st *fcrCCState) blobOK() error {
	if st.blobSHA != fcrBlob {
		return fmt.Errorf("the blob is %q, want %s", st.blobSHA, fcrBlob)
	}
	fmt.Printf("    | %s\n", st.blobSHA)
	return nil
}

func (st *fcrCCState) passOK() error {
	var errs []error
	for _, h := range fcrHosts {
		runs := st.runs[h]
		if st.errs[h] != nil || len(runs) == 0 {
			errs = append(errs, fmt.Errorf("%s: no settlement: %v", h, st.errs[h]))
			continue
		}
		last := runs[len(runs)-1]
		if last.outcome != fcrPass {
			if err := fcrCovered(h, runs, st.s.windowsQualifies); err != nil {
				errs = append(errs, err)
				continue
			}
			fmt.Printf("    | %s: %s; runs 1 to 3 on %s inconclusive with case F among them, qualifying profile valid\n", h, st.settled[h], fcrShort(runs[0].head))
			continue
		}
		m := fcrPassRe.FindStringSubmatch(strings.TrimPrefix(last.fleet, "changed-coverage: "+fcrPkg+" "))
		if last.pub.exit != 0 || m == nil || m[2] != "85" {
			errs = append(errs, fmt.Errorf("%s run %d: exit %d, %q", h, last.n, last.pub.exit, last.fleet))
			continue
		}
		fmt.Printf("    | %s run %d on %s: exit 0, %s\n", h, last.n, last.head[:12], last.fleet)
	}
	return errors.Join(errs...)
}

// fcrCovered asserts what a host settled without an (a) pass needs to be
// covered (P-120 (3)): the Windows host, runs 1 to 3 on one head, each
// inconclusive and one or more of them case F, and a qualifying Windows
// coverage profile for that head.
func fcrCovered(host string, runs []fcrCCRun, qualifying func(head string) error) error {
	if host != "Windows" {
		return fmt.Errorf("%s: settled with no (a) pass; covered (P-120 (3)) settles the Windows host only", host)
	}
	if len(runs) != 3 {
		return fmt.Errorf("%s: covered (P-120 (3)) needs three runs on the head, the record holds %d", host, len(runs))
	}
	head, caseF := runs[0].head, 0
	for i, r := range runs {
		if r.n != i+1 || r.head != head {
			return fmt.Errorf("%s: covered (P-120 (3)) needs runs 1 to 3 on one head; run %d is recorded as run %d on %s", host, i+1, r.n, fcrShort(r.head))
		}
		switch r.outcome {
		case fcrInconclusiveF:
			caseF++
		case fcrInconclusive:
		default:
			return fmt.Errorf("%s: covered (P-120 (3)) needs three inconclusive runs; run %d is %s", host, r.n, r.outcome)
		}
	}
	if caseF == 0 {
		return fmt.Errorf("%s: covered (P-120 (3)) needs a case F among runs 1 to 3 on %s", host, fcrShort(head))
	}
	if err := qualifying(head); err != nil {
		return fmt.Errorf("%s: covered (P-120 (3)) needs a qualifying Windows coverage profile for %s: %v", host, fcrShort(head), err)
	}
	return nil
}

func (st *fcrCCState) countsOK() error {
	var errs []error
	for _, h := range fcrHosts {
		if st.errs[h] != nil {
			errs = append(errs, st.errs[h])
			continue
		}
		var seq []string
		for _, r := range st.runs[h] {
			seq = append(seq, fmt.Sprintf("run %d %s", r.n, r.outcome))
		}
		fmt.Printf("    | %s: %d of at most 3 runs: %s\n", h, len(st.runs[h]), strings.Join(seq, ", "))
	}
	return errors.Join(errs...)
}

func (st *fcrCCState) namesOK() error {
	for _, h := range fcrHosts {
		for _, r := range st.runs[h] {
			if r.pub == nil || !strings.Contains(r.label, r.pub.name) {
				return fmt.Errorf("%s run %d: the block does not name its output", h, r.n)
			}
			fmt.Printf("    | %s run %d -> %s (%d part(s): %s)\n", h, r.n, r.pub.title(), r.pub.partsJoined, strings.Join(r.pub.srcs, ", "))
		}
	}
	return nil
}
