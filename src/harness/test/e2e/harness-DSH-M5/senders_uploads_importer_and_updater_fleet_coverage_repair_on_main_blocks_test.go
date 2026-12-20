//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The published evidence of Stage 3.19 (P-120 (4)): Fleet run output (P-120)
// and Fleet qualifying profile (P-120) blocks, each one fenced text, split
// into "part k of n" blocks when long. They are rebuilt by joining the parts'
// fenced text in order with LF line endings and a final newline.

const (
	fcrOutKind  = "Fleet run output (P-120)"
	fcrProfKind = "Fleet qualifying profile (P-120)"
)

var (
	fcrHeadingRe = regexp.MustCompile(`^#{1,6} `)
	fcrTitleRe   = regexp.MustCompile(`^#{1,6} (Fleet run output \(P-120\)|Fleet qualifying profile \(P-120\))(?:, part (\d+) of (\d+))?(?:: (.+))?$`)
	fcrTickRe    = regexp.MustCompile("`([^`]+)`")
	fcrHexRe     = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	fcrLeadIntRe = regexp.MustCompile(`^\s*(-?\d+)`)
	fcrCountsRe  = regexp.MustCompile(`(\d+) covered of (\d+)`)
	fcrOutRefRe  = regexp.MustCompile(`\*Fleet run output \(P-120\)(?:, part k of \d+)?: ([^*]+)\*`)
)

type fcrPart struct {
	kind, name, src string
	k, n            int
	fields          []string
	text            string
	fenced          bool
}

func fcrTicks(t string) int { return len(t) - len(strings.TrimLeft(t, "`")) }

// fcrParts reads one document's evidence blocks. A heading inside a fence is
// text, and a block ends at the next heading.
func fcrParts(src, doc string) []fcrPart {
	var (
		parts []fcrPart
		cur   *fcrPart
		fence int // the open fence's backticks, 0 when none is open
		first bool
		buf   []string
	)
	flush := func() {
		if cur != nil {
			parts = append(parts, *cur)
			cur = nil
		}
	}
	for _, l := range strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if fence > 0 {
			if n := fcrTicks(t); n >= fence && n == len(t) {
				fence = 0
				if first {
					cur.text, cur.fenced, first = "", true, false
					if len(buf) > 0 {
						cur.text = strings.Join(buf, "\n") + "\n"
					}
				}
			} else if first {
				buf = append(buf, l)
			}
			continue
		}
		if n := fcrTicks(t); n >= 3 {
			fence = n
			if cur != nil && !cur.fenced {
				first, buf = true, nil
			}
			continue
		}
		if fcrHeadingRe.MatchString(l) {
			flush()
			if m := fcrTitleRe.FindStringSubmatch(strings.TrimRight(l, " ")); m != nil {
				k, _ := strconv.Atoi(m[2])
				n, _ := strconv.Atoi(m[3])
				cur = &fcrPart{kind: m[1], name: strings.TrimSpace(m[4]), src: src, k: k, n: n}
			}
			continue
		}
		if cur != nil && !cur.fenced && strings.HasPrefix(t, "- ") {
			cur.fields = append(cur.fields, t[2:])
		}
	}
	flush()
	return parts
}

// fcrPub is one rebuilt published file with its header lines.
type fcrPub struct {
	kind, name  string
	srcs        []string
	head, host  string
	cmd, form   string
	exit        int
	exitErr     error
	sum         string
	covered     int
	total       int
	counts      bool
	text        string
	err         error // a missing, repeated or unfenced part
	partsJoined int
}

func (p *fcrPub) title() string {
	if p.name == "" {
		return p.kind
	}
	return p.kind + ": " + p.name
}

// verify checks the rebuilt text's sha256 against the block's named one.
func (p *fcrPub) verify() error {
	if p.err != nil {
		return fmt.Errorf("%s: %v", p.title(), p.err)
	}
	if p.sum == "" {
		return fmt.Errorf("%s names no sha256sum", p.title())
	}
	got := sha256.Sum256([]byte(p.text))
	if h := hex.EncodeToString(got[:]); h != p.sum {
		return fmt.Errorf("%s: the rebuilt text's sha256 is %s, the block names %s", p.title(), h, p.sum)
	}
	return nil
}

// fcrCmd is a command as the plan writes it, without the output redirection.
func fcrCmd(s string) string {
	if m := fcrTickRe.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "> <file> 2>&1"))
}

func (p *fcrPub) header(fields []string) {
	p.exitErr = fmt.Errorf("no Exit code line")
	for _, f := range fields {
		key, val, _ := strings.Cut(f, ":")
		switch {
		case key == "Head":
			if m := fcrTickRe.FindStringSubmatch(val); m != nil {
				p.head = m[1]
			}
		case key == "Host":
			p.host = strings.TrimSpace(val)
		case key == "Command":
			p.cmd = fcrCmd(val)
		case key == "Form":
			p.form = strings.TrimSpace(val)
		case key == "Exit code":
			if m := fcrLeadIntRe.FindStringSubmatch(val); m != nil {
				p.exit, _ = strconv.Atoi(m[1])
				p.exitErr = nil
			}
		case key == "Counts":
			if m := fcrCountsRe.FindStringSubmatch(val); m != nil {
				p.covered, _ = strconv.Atoi(m[1])
				p.total, _ = strconv.Atoi(m[2])
				p.counts = true
			}
		case strings.HasPrefix(f, "`sha256sum`"):
			p.sum = fcrHexRe.FindString(f)
		}
	}
}

// fcrPubs joins the parts into published files. A part repeated with the
// same text counts once; repeated with other text, or missing, it spoils its
// file.
func fcrPubs(parts []fcrPart) []*fcrPub {
	var pubs []*fcrPub
	type key struct {
		kind, name string
		n          int
	}
	split := map[key]map[int]fcrPart{}
	var order []key
	for _, pt := range parts {
		if pt.n == 0 {
			if slices.ContainsFunc(pubs, func(p *fcrPub) bool { return p.kind == pt.kind && p.name == pt.name && p.text == pt.text }) {
				continue
			}
			p := &fcrPub{kind: pt.kind, name: pt.name, srcs: []string{pt.src}, text: pt.text, partsJoined: 1}
			if !pt.fenced {
				p.err = fmt.Errorf("no fenced text in %s", pt.src)
			}
			p.header(pt.fields)
			pubs = append(pubs, p)
			continue
		}
		k := key{pt.kind, pt.name, pt.n}
		if split[k] == nil {
			split[k] = map[int]fcrPart{}
			order = append(order, k)
		}
		if old, ok := split[k][pt.k]; ok && old.text != pt.text {
			split[k][-pt.k] = pt // marks a conflict
			continue
		}
		split[k][pt.k] = pt
	}
	for _, k := range order {
		ps := split[k]
		p := &fcrPub{kind: k.kind, name: k.name, partsJoined: k.n}
		var b strings.Builder
		for i := 1; i <= k.n; i++ {
			pt, ok := ps[i]
			switch _, bad := ps[-i]; {
			case bad:
				p.err = fmt.Errorf("part %d of %d is published twice with different text", i, k.n)
			case !ok:
				p.err = fmt.Errorf("part %d of %d is not published", i, k.n)
			case !pt.fenced:
				p.err = fmt.Errorf("part %d of %d has no fenced text (%s)", i, k.n, pt.src)
			}
			if p.err != nil {
				break
			}
			if i == 1 {
				p.header(pt.fields)
			}
			p.srcs = append(p.srcs, pt.src)
			b.WriteString(pt.text)
		}
		for i := range ps {
			if i > k.n {
				p.err = fmt.Errorf("part %d of %d is published", i, k.n)
			}
		}
		p.text = b.String()
		pubs = append(pubs, p)
	}
	return pubs
}

// ---- P-120 (1): case F ----

var (
	fcrCaseFFailRe = regexp.MustCompile(`^--- FAIL: TestStdioServerOutlivesStartup \(\d+(\.\d+)?s\)$`)
	fcrPkgFailRe   = regexp.MustCompile(`^FAIL\s+(\S+)`)
)

const fcrFlakeErr = "fleet_test.go:72: Close: fleet: stub: stop not confirmed"

// fcrCaseF is nil when out, a run's complete output, is P-120 (1)'s case F.
func fcrCaseF(out string) error {
	ls := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	var fails []int
	for i, l := range ls {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "--- FAIL:"):
			fails = append(fails, i)
		case strings.Contains(l, "panic:"):
			return fmt.Errorf("a panic: line: %q", t)
		case strings.Contains(l, "WARNING: DATA RACE"):
			return fmt.Errorf("a WARNING: DATA RACE line")
		case strings.Contains(l, "fleet_branches_test.go:"):
			return fmt.Errorf("a fleet_branches_test.go: line: %q", t)
		}
		if m := fcrPkgFailRe.FindStringSubmatch(t); m != nil && m[1] != fcrPkg {
			return fmt.Errorf("a FAIL line of another package: %q", t)
		}
	}
	if len(fails) != 1 {
		return fmt.Errorf("%d --- FAIL: lines, want exactly one", len(fails))
	}
	fl := strings.TrimSpace(ls[fails[0]])
	if !fcrCaseFFailRe.MatchString(fl) {
		return fmt.Errorf("the --- FAIL: line is %q, not TestStdioServerOutlivesStartup's", fl)
	}
	var errs []string
	for _, l := range ls[fails[0]+1:] {
		if l == "" || (l[0] != ' ' && l[0] != '\t') {
			break
		}
		errs = append(errs, strings.TrimSpace(l))
	}
	if len(errs) != 1 || errs[0] != fcrFlakeErr {
		return fmt.Errorf("the test's error lines are %q, want only %q", errs, fcrFlakeErr)
	}
	return nil
}

// ---- the Changed coverage step's outcomes, P-120 (3) ----

type fcrOutcome string

const (
	fcrPass          fcrOutcome = "(a) pass"
	fcrInconclusive  fcrOutcome = "(c) inconclusive"
	fcrInconclusiveF fcrOutcome = "(c) inconclusive, case F"
	fcrGap           fcrOutcome = "plan gap"
)

var fcrPassRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)% floor (\d+) complete$`)

// fcrJudge reads one changed-coverage run's complete output; case F exists
// on the Windows lane host only.
func fcrJudge(out string, exit int, windows bool) (fcrOutcome, string) {
	prefix := "changed-coverage: " + fcrPkg + " "
	var fleet []string
	discovery := false
	for _, l := range pcrLines(out) {
		t := strings.TrimSpace(l)
		if r, ok := strings.CutPrefix(t, prefix); ok {
			fleet = append(fleet, r)
		}
		discovery = discovery || t == "changed-coverage: not judged (limit during discovery)"
	}
	switch {
	case len(fleet) == 0 && exit == 0 && discovery:
		return fcrInconclusive, "changed-coverage: not judged (limit during discovery)"
	case len(fleet) != 1:
		return fcrGap, fmt.Sprintf("%d internal/connect/mcp/fleet lines (exit %d)", len(fleet), exit)
	}
	line := prefix + fleet[0]
	if m := fcrPassRe.FindStringSubmatch(fleet[0]); m != nil {
		pct, _ := strconv.ParseFloat(m[1], 64)
		if exit == 0 && m[2] == "85" && pct >= 85 && !strings.Contains(out, "changed-coverage: FAILED") {
			return fcrPass, line
		}
		return fcrGap, line + fmt.Sprintf(" (exit %d)", exit)
	}
	if fleet[0] == "not judged (test binary "+fcrPkg+".test failed)" {
		if err := fcrCaseF(out); windows && exit == 0 && err == nil {
			return fcrInconclusiveF, line
		}
		return fcrGap, line + " (the fleet test binary's own failure, not case F)"
	}
	if strings.HasPrefix(fleet[0], "not judged (") && exit == 0 {
		return fcrInconclusive, line
	}
	return fcrGap, line + fmt.Sprintf(" (exit %d)", exit)
}

type fcrCCRun struct {
	host    string // "WSL" or "Windows"
	n       int
	head    string
	outcome fcrOutcome
	fleet   string
	cell    string // the block's fleet-line cell
	label   string // the block's outcome cell
	pub     *fcrPub
}

// fcrMore marks a head that is unsettled with fewer than three runs.
var fcrMore = errors.New("not settled")

// fcrInvalid marks a head whose runs break the budget or the run rules, which
// no other head's settlement excuses.
var fcrInvalid = errors.New("invalid record")

// fcrSettle reads one host's recorded runs on the head: settled by its first
// (a) run when every run before it is inconclusive and none follows it, or,
// on Windows only, by covered (P-120 (3)) after three inconclusive runs with
// a case F among them and a qualifying profile.
func fcrSettle(host string, runs []fcrCCRun, qualifying bool) (string, error) {
	if len(runs) > 3 {
		return "", fmt.Errorf("%s: %w: %d changed-coverage runs on the head, at most three", host, fcrInvalid, len(runs))
	}
	caseF := false
	for i, r := range runs {
		if r.n != i+1 {
			return "", fmt.Errorf("%s: %w: run %d is recorded as run %d", host, fcrInvalid, i+1, r.n)
		}
		switch r.outcome {
		case fcrPass:
			if i != len(runs)-1 {
				return "", fmt.Errorf("%s: %w: run %d follows the settling run %d", host, fcrInvalid, i+2, r.n)
			}
			return fmt.Sprintf("%s settled by run %d, %s: %s", host, r.n, fcrPass, r.fleet), nil
		case fcrInconclusiveF:
			caseF = true
		case fcrInconclusive:
		default:
			return "", fmt.Errorf("%s: %w: run %d is a plan gap: %s", host, fcrInvalid, r.n, r.fleet)
		}
	}
	switch {
	case len(runs) < 3:
		return "", fmt.Errorf("%s: %w after %d of 3 runs on the head", host, fcrMore, len(runs))
	case host != "Windows" || !caseF:
		return "", fmt.Errorf("%s: %w: three inconclusive runs with no case F among them, a plan gap", host, fcrInvalid)
	case !qualifying:
		return "", fmt.Errorf("%s: %w: three inconclusive runs with case F, but the head has no qualifying Windows coverage profile, a plan gap", host, fcrInvalid)
	}
	return fmt.Sprintf("%s settled as covered (P-120 (3)) by runs 1 to 3 and the qualifying profile", host), nil
}

type fcrDecision struct {
	runs    []fcrCCRun // the deciding head's runs
	settled string
	err     error
	next    bool // the target's own runs leave it unsettled with fewer than three
}

// fcrDecide reads one host's runs, grouped by head among the heads with the
// target's measurement inputs (P-120 (2), (3)). Each head has its own budget
// of three runs on the host, numbered from 1. Every head is checked first: a
// head whose runs break the budget or the run rules, or that has used its
// three runs without settling (a plan gap), fails the host whatever another
// head holds. The host is then settled when one head's runs settle
// it, and otherwise only the target's next run may run.
// qualifying is nil when a head has a qualifying Windows coverage profile.
func fcrDecide(host string, groups map[string][]fcrCCRun, target string, qualifying func(head string) error) fcrDecision {
	heads := make([]string, 0, len(groups))
	for h := range groups {
		heads = append(heads, h)
	}
	slices.Sort(heads)
	var errs, invalid []error
	settled := fcrDecision{}
	for _, head := range heads {
		runs := slices.Clone(groups[head])
		slices.SortFunc(runs, func(a, b fcrCCRun) int { return a.n - b.n })
		asked := host == "Windows" && len(runs) == 3 && slices.ContainsFunc(runs, func(r fcrCCRun) bool { return r.outcome == fcrInconclusiveF })
		var qerr error
		if asked {
			qerr = qualifying(head)
		}
		msg, err := fcrSettle(host, runs, asked && qerr == nil)
		if asked && qerr != nil && errors.Is(err, fcrInvalid) {
			err = fmt.Errorf("%w: %v", err, qerr)
		}
		switch {
		case err == nil && settled.settled == "":
			settled = fcrDecision{runs: runs, settled: msg + " on " + fcrShort(head)}
		case err == nil:
		case errors.Is(err, fcrInvalid):
			invalid = append(invalid, fmt.Errorf("on %s: %w", fcrShort(head), err))
		default:
			errs = append(errs, fmt.Errorf("on %s: %w", fcrShort(head), err))
		}
	}
	if len(invalid) > 0 {
		return fcrDecision{err: errors.Join(invalid...)}
	}
	if settled.settled != "" {
		return settled
	}
	d := fcrDecision{err: errors.Join(errs...)}
	runs, ok := groups[target]
	if !ok {
		d.next = true
		d.err = errors.Join(d.err, fmt.Errorf("%s: no run on %s", host, fcrShort(target)))
		return d
	}
	d.runs = slices.Clone(runs)
	slices.SortFunc(d.runs, func(a, b fcrCCRun) int { return a.n - b.n })
	_, err := fcrSettle(host, d.runs, false)
	d.next = errors.Is(err, fcrMore)
	return d
}

func fcrShort(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
