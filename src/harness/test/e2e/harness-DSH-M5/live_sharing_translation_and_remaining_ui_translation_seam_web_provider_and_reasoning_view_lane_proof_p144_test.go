//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cucumber/godog"
)

// P-144 (3) and P-150 (4), (5): the crew-fix evidence on #764 is read back
// from the comments the index names, never from the agent's own files.

type tprComment struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	IssueURL  string `json:"issue_url"`
	CreatedAt string `json:"created_at"`
}

type tprOut struct {
	cmd, exit, sha, want, text, squash, host string
	parts, of, count, seq                    int
}

type tprRun struct {
	n                       int
	outcome, accepted, read string
	terminal                bool
}

const (
	tprIndexHead = "Crew fixes index (P-150)"
	tprSummary   = "**Crew fixes (P-150).**"
	tprPkg       = "github.com/smartpcr/agent-plugin/src/harness/internal/"
	tprMaxChars  = 60000
)

var (
	tprIdx     = regexp.MustCompile(`^Evidence comment (\d+): (\*\*.+\*\*)$`)
	tprSumPart = regexp.MustCompile(`^\*\*Crew fixes \(P-150\), part (\d+) of (\d+)\.\*\*$`)
	tprPart    = regexp.MustCompile(`^\*\*Crew fix output \(P-150\): (.+), part (\d+) of (\d+)\.\*\*$`)
	tprHeader  = regexp.MustCompile("^squash `([0-9a-f]{40})`; host `([^`]+)`; command `(.+)`; exit (\\d+|none); sha256sum `([0-9a-f]{64})`; count (\\d+)$")
	tprCmd     = regexp.MustCompile("^- `(.+)` exit (\\d+|none): sha256sum `([0-9a-f]{64})`, count (\\d+), parts 1 to (\\d+) of \\*Crew fix output \\(P-150\\): (.+)\\*$")
	tprCover   = regexp.MustCompile("^- `internal/([a-z/]+)`: ([0-9.]+)% (under|at or over) F\\(p\\) (\\d+): (read set of P-150 \\(3ii\\)|accepted by P-150 \\(3i\\) own-test figure ([0-9.]+); gate figure not measured)$")
	tprCovOut  = regexp.MustCompile(`^ok  \t` + regexp.QuoteMeta(tprPkg) + `(\S+)\t\S+\tcoverage: ([0-9.]+)% of statements$`)
	tprPin     = regexp.MustCompile(`^\s*"([^"]+)":\s*(\d+),`)
	tprRunLine = regexp.MustCompile(`^changed-coverage run (\d+): limit (\d+m); outcome \(([gnp])\)([^;]*); exit (\d+|none); read set at start: ([^;]+); accepted: (.+)$`)
	tprAband   = regexp.MustCompile(`^abandoned launch (\d+): stopped before a result \(P-150 \(3iii\)\); reason: [^;\s][^;]*; changed-coverage lines: 0; exit file: none; block: (abandoned \d+)$`)
	tprFigure  = regexp.MustCompile(`^(?:([0-9.]+)% floor (\d+) complete|>= ([0-9.]+)% floor (\d+) partial \((\d+) of (\d+) test binaries\))$`)
	tprBinary  = regexp.MustCompile(`^not judged \(test binary (.+)\.test failed\)$`)
	tprReason  = regexp.MustCompile(`^not judged \((limit|test binary \S+\.test failed|go tool covdata textfmt failed|go test -cover of the packages without tests failed|coverage directory: .+)\)$`)
	tprSection = regexp.MustCompile(`^==> (\S+)\.(ps1|pid|log) <==$`)
	tprBinLine = regexp.MustCompile("^failed binary of run (\\d+): ([a-z/]+)\\.test, outside the read set; `([^`]+)` exit 0; block: (run \\d+ binary [a-z/]+)$")
)

// tprFig reads changedcov.go's two figure forms, `<x>% floor <F> complete`
// and `>= <x>% floor <F> partial (<k> of <n> test binaries)` with 1 <= k < n.
func tprFig(v string) (string, int, bool) {
	f := tprFigure.FindStringSubmatch(v)
	if f == nil {
		return "", 0, false
	}
	if f[1] != "" {
		fl, _ := strconv.Atoi(f[2])
		return f[1], fl, true
	}
	fl, _ := strconv.Atoi(f[4])
	k, _ := strconv.Atoi(f[5])
	n, _ := strconv.Atoi(f[6])
	return f[3], fl, k >= 1 && k < n
}

// tprRead checks the index (P-144 (3)) and rebuilds every output from its
// parts' fenced lines, returning the outputs by name and the summary body.
// The index lists the summary's part or parts first, then the outputs' parts
// (P-144 (2)); tprRuns checks the outputs follow the summary's order.
func tprRead(cs []tprComment, pr string) (map[string]tprOut, string, error) {
	byID := map[int64]tprComment{}
	var idx []tprComment
	for _, c := range cs {
		c.Body = strings.ReplaceAll(c.Body, "\r\n", "\n")
		byID[c.ID] = c
		if c.Body == tprIndexHead || strings.HasPrefix(c.Body, tprIndexHead+"\n") {
			idx = append(idx, c)
		}
	}
	if len(idx) != 1 || utf8.RuneCountInString(idx[0].Body) > tprMaxChars {
		return nil, "", fmt.Errorf("%d comments begin %q, want one of at most %d characters", len(idx), tprIndexHead, tprMaxChars)
	}
	fences := map[string][]int{}
	outs, seen, summary := map[string]tprOut{}, map[string]bool{}, ""
	var cur string
	sumParts, sumOf := 0, 0
	for _, l := range tlpLines(idx[0].Body)[1:] {
		m := tprIdx.FindStringSubmatch(l)
		if m == nil {
			return nil, "", fmt.Errorf("index line %q", l)
		}
		id, _ := strconv.ParseInt(m[1], 10, 64)
		c, ok := byID[id]
		ls := tlpLines(c.Body)
		if !ok || !strings.HasSuffix(c.IssueURL, "/issues/"+pr) || len(ls) == 0 || ls[0] != m[2] || seen[m[2]] || utf8.RuneCountInString(c.Body) > tprMaxChars {
			return nil, "", fmt.Errorf("index line %q: the comment is missing, off #%s, repeated, not headed so or over %d characters (P-134 (5f))", l, pr, tprMaxChars)
		}
		seen[m[2]] = true
		if sp := tprSumPart.FindStringSubmatch(m[2]); sp != nil || m[2] == tprSummary {
			k, n := 1, 1
			if sp != nil {
				k, _ = strconv.Atoi(sp[1])
				n, _ = strconv.Atoi(sp[2])
			}
			if len(outs) > 0 || k != sumParts+1 || (k > 1 && (n != sumOf || sp == nil)) || (sp == nil && sumParts > 0) {
				return nil, "", fmt.Errorf("index line %q: the summary's parts come first, in order 1 to n (P-144 (2))", l)
			}
			if k == 1 {
				summary = c.Body
			} else {
				summary = strings.TrimSuffix(summary, "\n") + "\n" + strings.Join(ls[1:], "\n")
			}
			sumParts, sumOf = k, n
			continue
		}
		if sumParts == 0 {
			return nil, "", fmt.Errorf("index line %q: an output part listed before the summary (P-144 (2))", l)
		}
		p := tprPart.FindStringSubmatch(m[2])
		if p == nil {
			return nil, "", fmt.Errorf("index heading %q is neither the summary nor an output part", m[2])
		}
		k, _ := strconv.Atoi(p[2])
		n, _ := strconv.Atoi(p[3])
		o := outs[p[1]]
		if (k == 1) != (cur != p[1]) || k != o.parts+1 || (k > 1 && n != o.of) {
			return nil, "", fmt.Errorf("%q is out of order", m[2])
		}
		body := ls[1:]
		if k == 1 {
			h := tprHeader.FindStringSubmatch(ls[min(1, len(ls)-1)])
			if h == nil {
				return nil, "", fmt.Errorf("%q has no header line", m[2])
			}
			o = tprOut{squash: h[1], host: h[2], cmd: h[3], exit: h[4], sha: h[5], want: h[6], of: n, seq: len(outs)}
			body = ls[2:]
		}
		o.parts = k
		text, err := tprFenced(body)
		if err != nil {
			return nil, "", fmt.Errorf("%q: %v", m[2], err)
		}
		o.text += text
		fences[p[1]] = append(fences[p[1]], len(body[0]))
		outs[p[1]], cur = o, p[1]
	}
	if summary == "" || sumParts != sumOf {
		return nil, "", fmt.Errorf("the index names %d of the %d parts of %s", sumParts, sumOf, tprSummary)
	}
	for name, o := range outs {
		sum := sha256.Sum256([]byte(o.text))
		// P-134 (5f) counts characters, not bytes.
		o.count = utf8.RuneCountInString(o.text)
		if o.parts != o.of || hex.EncodeToString(sum[:]) != o.sha || strconv.Itoa(o.count) != o.want {
			return nil, "", fmt.Errorf("%s: parts %d of %d rebuild to sha256sum %x, count %d; its header names %s, count %s", name, o.parts, o.of, sum[:4], o.count, o.sha[:8], o.want)
		}
		want := 3
		for _, run := range regexp.MustCompile("`+").FindAllString(o.text, -1) {
			want = max(want, len(run)+1)
		}
		for k, f := range fences[name] {
			if f != want {
				return nil, "", fmt.Errorf("%s part %d's fence is %d backticks; P-134 (5f) wants %d, one more than the text's longest run and at least three", name, k+1, f, want)
			}
		}
		outs[name] = o
	}
	return outs, summary, nil
}

// tprFenced is a part's one fenced block: an opening run of three or more
// backticks, the content, and a closing line equal to the opening, with no
// line before or after it and no content line that would close it early.
func tprFenced(ls []string) (string, error) {
	if len(ls) < 2 || len(ls[0]) < 3 || strings.Trim(ls[0], "`") != "" || ls[len(ls)-1] != ls[0] {
		return "", fmt.Errorf("its body is not one fenced block of three or more backticks")
	}
	var b strings.Builder
	for _, l := range ls[1 : len(ls)-1] {
		if t := strings.TrimRight(l, " "); len(t) >= len(ls[0]) && strings.Trim(t, "`") == "" {
			return "", fmt.Errorf("content line %q closes its fence early", l)
		}
		b.WriteString(l + "\n")
	}
	return b.String(), nil
}

// tprOutcome is P-150 (3ii)'s outcome of one run, the first of (g), (n)
// and (p) that applies, with the read-set packages it accepts.
func tprOutcome(text, exit string, read []string, floor map[string]int, limit string) (string, []string, bool) {
	if exit != "0" && exit != "1" {
		return "g", nil, true
	}
	ls := tlpLines(text)
	var cc []string
	for i, l := range ls {
		if strings.HasPrefix(l, "changed-coverage:") {
			cc = append(cc, l)
		}
		if strings.HasPrefix(l, "changed-coverage: FAILED:") {
			for _, d := range ls[i+1:] {
				if !strings.HasPrefix(d, "\t") {
					break
				}
				for _, p := range read {
					if strings.HasPrefix(d, "\t"+tprPkg+p+":") {
						return "g", nil, true
					}
				}
			}
		}
	}
	discovery := exit == "0" && len(cc) == 1 && cc[0] == "changed-coverage: not judged (limit during discovery)"
	n, terminal := discovery, discovery && limit == "360m"
	var acc []string
	for _, p := range read {
		var got []string
		for _, l := range cc {
			if v, ok := strings.CutPrefix(l, "changed-coverage: "+tprPkg+p+" "); ok {
				got = append(got, v)
			}
		}
		if len(got) > 1 || (len(got) == 0 && !discovery) {
			return "g", nil, true
		}
		if len(got) == 0 {
			continue
		}
		if b := tprBinary.FindStringSubmatch(got[0]); b != nil && slices.Contains(read, strings.TrimPrefix(b[1], tprPkg)) {
			return "g", nil, true
		}
		if tprReason.MatchString(got[0]) {
			n, terminal = true, terminal || (got[0] == "not judged (limit)" && limit == "360m")
			continue
		}
		f, fl, ok := tprFig(got[0])
		x, _ := strconv.ParseFloat(f, 64)
		if !ok || fl != floor[p] || x < float64(floor[p]) {
			return "g", nil, true
		}
		acc = append(acc, p)
	}
	if n {
		return "n", acc, terminal
	}
	return "p", acc, true
}

// tprCC is the changed-coverage command of P-150 (3ii) on base b.
func tprCC(b string) string {
	return "GOWORK=off go -C tools/harness-gate run . changed-coverage --root ../.. --base " + b + " --limit "
}

// tprRuns checks the summary's command, run, failed-binary and abandoned
// lines against the rebuilt outputs, each changed-coverage command on base
// b, and returns the runs and the packages left unaccepted.
func tprRuns(summary string, outs map[string]tprOut, b string) ([]tprRun, []string, error) {
	floor, listed := map[string]int{}, map[string]bool{}
	var read, left []string
	var runs []tprRun
	ns, abandoned := 0, 0
	bins, used, prev := map[string]bool{}, map[string]bool{}, -1
	use := func(name string) bool {
		ok := name != "" && !used[name]
		used[name] = true
		return ok
	}
	for _, l := range tlpLines(summary) {
		if m := tprCover.FindStringSubmatch(l); m != nil {
			floor[m[1]], _ = strconv.Atoi(m[4])
			if strings.HasPrefix(m[5], "read set") {
				read = append(read, m[1])
			}
		} else if m := tprCmd.FindStringSubmatch(l); m != nil {
			o, ok := outs[m[6]]
			if !ok || listed[m[6]] || o.seq < prev || o.cmd != m[1] || o.exit != m[2] || o.sha != m[3] || strconv.Itoa(o.count) != m[4] || strconv.Itoa(o.parts) != m[5] {
				return nil, nil, fmt.Errorf("command line %q does not match its output's header and parts, or is out of the index's order", l)
			}
			listed[m[6]], prev = true, o.seq
		} else if m := tprAband.FindStringSubmatch(l); m != nil {
			name := tprRunName(outs, m[2])
			o, ok := outs[name]
			if abandoned++; !ok || !use(name) || m[2] != "abandoned "+m[1] || o.exit != "none" || (o.cmd != tprCC(b)+"180m" && o.cmd != tprCC(b)+"360m") || strings.Contains("\n"+o.text, "\nchanged-coverage:") || m[1] != strconv.Itoa(abandoned) || abandoned > 2 {
				return nil, nil, fmt.Errorf("abandoned line %q: its output is missing, has an exit, another command or a changed-coverage: line, or is the third", l)
			}
			if err := tprLaunch(o); err != nil {
				return nil, nil, fmt.Errorf("abandoned launch %s: %v", m[1], err)
			}
		} else if m := tprBinLine.FindStringSubmatch(l); m != nil {
			name := tprRunName(outs, m[4])
			o, ok := outs[name]
			cmd := "GOWORK=off go -C src/harness test -count=1 ./internal/" + m[2]
			if !ok || !use(name) || !bins[m[2]] || m[1] != strconv.Itoa(len(runs)) || m[4] != "run "+m[1]+" binary "+m[2] || m[3] != cmd || o.cmd != cmd || o.exit != "0" || !strings.HasPrefix(o.text, "ok  \t"+tprPkg+m[2]+"\t") || strings.Contains(o.text, "FAIL") {
				return nil, nil, fmt.Errorf("failed-binary line %q: want a failed binary of run %d outside the read set, checked by %q with exit 0 and an ok line", l, len(runs), cmd)
			}
			delete(bins, m[2])
		} else if m := tprRunLine.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[1])
			name := tprRunName(outs, "run "+m[1])
			o, ok := outs[name]
			want := map[bool]string{true: "180m", false: "360m"}[n == 1]
			if len(read) == 0 {
				return nil, nil, fmt.Errorf("run line %q: the read set is empty, so P-150 (3i) accepted all six and no run is due", l)
			}
			if !ok || !use(name) || n != len(runs)+1 || m[2] != want || o.cmd != tprCC(b)+want || m[5] != o.exit || m[6] != strings.Join(read, ", ") {
				return nil, nil, fmt.Errorf("run line %q: want ordinal %d, command %q, its output's exit and read set %q", l, len(runs)+1, tprCC(b)+want, read)
			}
			if len(runs) > 0 && runs[len(runs)-1].terminal {
				return nil, nil, fmt.Errorf("run %d follows terminal run %d", n, n-1)
			}
			if len(bins) > 0 {
				return nil, nil, fmt.Errorf("run %d starts before run %d's failed binaries %v have their standalone checks", n, n-1, slices.Sorted(maps.Keys(bins)))
			}
			got, acc, term := tprOutcome(o.text, o.exit, read, floor, m[2])
			accepted := strings.Join(acc, ", ")
			if accepted == "" {
				accepted = "none"
			}
			label := ""
			if got == "n" {
				ns++
				switch {
				case term:
					label = " limit at 360m: plan gap (P-152 (4))"
				case ns == 3:
					label, term = " 3 of 3: plan gap (P-150 (3ii))", true
				default:
					label = fmt.Sprintf(" %d of 3", ns)
				}
				for _, ol := range tlpLines(o.text) {
					for _, p := range read {
						v, ok := strings.CutPrefix(ol, "changed-coverage: "+tprPkg+p+" ")
						if f := tprBinary.FindStringSubmatch(v); ok && f != nil {
							bins[strings.TrimPrefix(f[1], tprPkg)] = true
						}
					}
				}
			}
			if m[3] != got || m[4] != label || m[7] != accepted {
				return nil, nil, fmt.Errorf("run %d reads (%s)%s, accepted %s; its output derives (%s)%s, accepted %s", n, m[3], m[4], m[7], got, label, accepted)
			}
			runs = append(runs, tprRun{n, got, accepted, m[6], term})
			read = slices.DeleteFunc(read, func(p string) bool { return slices.Contains(acc, p) })
		}
	}
	for name := range outs {
		if !listed[name] {
			return nil, nil, fmt.Errorf("no command line of the summary names output %q", name)
		}
		if strings.HasPrefix(name, "changed-coverage ") && !used[name] {
			return nil, nil, fmt.Errorf("no run, failed-binary or abandoned line of the summary uses output %q", name)
		}
	}
	if len(bins) > 0 {
		return nil, nil, fmt.Errorf("the last run's failed binaries %v have no standalone checks", slices.Sorted(maps.Keys(bins)))
	}
	if len(floor) != 6 || (len(runs) == 0 && len(read) > 0) {
		return nil, nil, fmt.Errorf("the summary has %d cover lines and %d run lines for read set %q, want 6 and a run unless P-150 (3i) accepts all six", len(floor), len(runs), read)
	}
	left = append(left, read...)
	return runs, left, nil
}

// tprLaunch reads an abandoned launch's output: its script, PID and log
// sections under one stem, in that order. The script sets GOWORK off and runs
// the output's command into a quoted .log file; the PID section is one
// process id; the log is non-empty. The launch's creation time and the log's
// path on disk are not recorded in the output, so they are not checked.
func tprLaunch(o tprOut) error {
	ls := tlpLines(o.text)
	var at []int
	stem := ""
	for i, l := range ls {
		if m := tprSection.FindStringSubmatch(l); m != nil {
			if len(at) == 0 {
				stem = m[1]
			}
			if m[1] != stem || len(at) > 2 || m[2] != []string{"ps1", "pid", "log"}[len(at)] {
				return fmt.Errorf("section %q is not the %s.ps1, .pid and .log sections in order", l, stem)
			}
			at = append(at, i)
		}
	}
	if len(at) != 3 || at[0] != 0 || at[2] == len(ls)-1 {
		return fmt.Errorf("want the script, PID and log sections of one stem, from the first line, with a log, got %d sections", len(at))
	}
	script, run := ls[1:at[1]], strings.TrimPrefix(o.cmd, "GOWORK=off ")
	ok := slices.Contains(script, "$env:GOWORK = 'off'") && slices.ContainsFunc(script, func(l string) bool {
		v, ok := strings.CutPrefix(l, run+" > '")
		return ok && strings.HasSuffix(v, ".log' 2>&1")
	})
	pid := ls[at[1]+1 : at[2]]
	if n, err := strconv.Atoi(strings.Join(pid, "")); !ok || len(pid) != 1 || err != nil || n <= 0 {
		return fmt.Errorf("the script does not set GOWORK off and run %q into a .log file, or the PID section %q is not one process id", run, pid)
	}
	return nil
}

// tprRunName is the one output named `changed-coverage <s8> <GOOS> <label>`
// (P-150 (4)), with <s8> and <GOOS> its own header's squash and host.
func tprRunName(outs map[string]tprOut, label string) string {
	var found []string
	for name, o := range outs {
		goos, _, _ := strings.Cut(o.host, " ")
		if len(o.squash) == 40 && name == "changed-coverage "+o.squash[:8]+" "+goos+" "+label {
			found = append(found, name)
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

// tprCovers derives P-150 (3i) from the six-package cover output: each cover
// line's figure is that output's, its F(p) is floor's, and the package is in
// the read set exactly when the figure is under F(p), else accepted by its
// own-test figure.
func tprCovers(summary string, outs map[string]tprOut, floor func(string) (int, error)) error {
	o, ok := outs["six packages cover windows"]
	if !ok || o.exit != "0" || !strings.Contains(o.cmd, " -count=1 -cover ") {
		return fmt.Errorf("no six packages cover output with exit 0 and -count=1 -cover")
	}
	figs := map[string]string{}
	for _, l := range tlpLines(o.text) {
		m := tprCovOut.FindStringSubmatch(l)
		if m == nil || figs[m[1]] != "" || !strings.Contains(o.cmd+" ", " ./internal/"+m[1]+" ") {
			return fmt.Errorf("cover output line %q is not one ok line of a package its command names", l)
		}
		figs[m[1]] = m[2]
	}
	n := 0
	for _, l := range tlpLines(summary) {
		m := tprCover.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n++
		f, err := floor(m[1])
		if err != nil {
			return err
		}
		x, _ := strconv.ParseFloat(m[2], 64)
		under := x < float64(f)
		if figs[m[1]] != m[2] || strconv.Itoa(f) != m[4] || under != (m[3] == "under") || under != (m[6] == "") || (!under && m[6] != m[2]) {
			return fmt.Errorf("cover line %q: the output reads %q%%, F(p) is %d", l, figs[m[1]], f)
		}
	}
	if n != 6 || len(figs) != 6 {
		return fmt.Errorf("%d cover lines and %d cover output lines, want 6 each", n, len(figs))
	}
	return nil
}

// tprFloor is F(p) on Windows at rev: p's CoverageDebt pin (its @windows key
// first), else CoverageFloor, read from tools/harness-gate/coverage.go.
func tprFloor(rev string) func(string) (int, error) {
	return func(p string) (int, error) {
		src, err := tlpGit("show", rev+":"+tlpCov)
		if err != nil {
			return 0, err
		}
		base, pin, in := 0, 0, false
		for _, l := range tlpLines(src) {
			if v, ok := strings.CutPrefix(l, "const CoverageFloor = "); ok {
				base, _ = strconv.Atoi(strings.TrimSpace(v))
			}
			in = (in || strings.HasPrefix(l, "var CoverageDebt = map[string]int{")) && l != "}"
			if m := tprPin.FindStringSubmatch(l); in && m != nil {
				n, _ := strconv.Atoi(m[2])
				if m[1] == tprPkg+p+"@windows" {
					return n, nil
				}
				if m[1] == tprPkg+p {
					pin = n
				}
			}
		}
		if base == 0 {
			return 0, fmt.Errorf("%s at %s has no CoverageFloor", tlpCov, rev[:8])
		}
		if pin > 0 {
			return pin, nil
		}
		return base, nil
	}
}

// tprP150 is P-150 (5)'s coverage clause: no run is terminal short of (p),
// the last run, when there is one, is (p), and every package of the six is
// accepted, by P-150 (3i) or a run.
func tprP150(runs []tprRun, left []string) error {
	for _, r := range runs {
		if r.terminal && r.outcome != "p" {
			return fmt.Errorf("run %d is a terminal (%s) accepting %s, which leaves %s unaccepted", r.n, r.outcome, r.accepted, strings.Join(left, ", "))
		}
	}
	if k := len(runs); k > 0 && runs[k-1].outcome != "p" {
		return fmt.Errorf("the last run, %d, is (%s), not (p), leaving %q unaccepted", runs[k-1].n, runs[k-1].outcome, left)
	}
	if len(left) > 0 {
		return fmt.Errorf("no run accepts %s", strings.Join(left, ", "))
	}
	return nil
}

type tprState struct {
	s       *tlpState
	cs      []tprComment
	outs    map[string]tprOut
	summary string
	runs    []tprRun
	left    []string
	floor   func(string) (int, error)
	base    string
	// The inventory (tpi): a fixture's git and lanes-end fixes, and what
	// commits() reads for packages() and merge().
	git            func(args ...string) (string, int, error)
	fixes, changed []string
	host, merger   string
	pairs          []tpiReply
}

// b is P-150 (3ii)'s B, the squash's one parent, unless a fixture set it.
func (r *tprState) b() (string, error) {
	if r.base == "" {
		out, err := tlpGit("log", "-1", "--format=%P", r.s.squash)
		if ps := strings.Fields(out); err != nil || len(ps) != 1 {
			return "", fmt.Errorf("the squash %s's one parent: %q (%v)", r.s.squash, out, err)
		}
		r.base = strings.TrimSpace(out)
	}
	return r.base, nil
}

func (r *tprState) read() error {
	out, err := exec.Command("gh", "api", "--paginate", "repos/smartpcr/agent-plugin/issues/"+r.s.pr+"/comments").Output()
	if err != nil {
		return fmt.Errorf("gh api the comments of #%s: %v", r.s.pr, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var page []tprComment
		if err := dec.Decode(&page); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		r.cs = append(r.cs, page...)
	}
	return nil
}

func (r *tprState) index() (err error) {
	r.outs, r.summary, err = tprRead(r.cs, r.s.pr)
	return err
}

func (r *tprState) summaryRuns() error {
	b, err := r.b()
	if err != nil {
		return err
	}
	r.runs, r.left, err = tprRuns(r.summary, r.outs, b)
	return err
}

func (r *tprState) cover() error {
	floor := r.floor
	if floor == nil {
		floor = tprFloor(r.s.squash)
	}
	return tprCovers(r.summary, r.outs, floor)
}

func (r *tprState) gap(pkg string, n int, outcome string) error {
	if err := tprP150(r.runs, r.left); err == nil || !strings.Contains(err.Error(), pkg) {
		return fmt.Errorf("P-150 (5)'s coverage clause reads %v, not a failure on %s", err, pkg)
	}
	if len(r.runs) == 0 {
		return fmt.Errorf("no run left %s unaccepted", pkg)
	}
	last := r.runs[len(r.runs)-1]
	if !slices.Equal(r.left, []string{pkg}) || last.n != n || last.outcome != outcome || !last.terminal || last.accepted != "none" {
		return fmt.Errorf("left unaccepted %q after run %d (%s, terminal %v, accepted %s)", r.left, last.n, last.outcome, last.terminal, last.accepted)
	}
	b, err := r.b()
	if err != nil {
		return err
	}
	fl := -1
	for _, l := range tlpLines(r.summary) {
		if m := tprCover.FindStringSubmatch(l); m != nil && m[1] == pkg {
			fl, _ = strconv.Atoi(m[4])
		}
	}
	name := tprRunName(r.outs, "run "+strconv.Itoa(n))
	o := r.outs[name]
	var line, diag, failed string
	ls := tlpLines(o.text)
	for i, l := range ls {
		if v, ok := strings.CutPrefix(l, "changed-coverage: "+tprPkg+pkg+" "); ok {
			if x, f, ok := tprFig(v); ok && f == fl {
				line, diag = l, tprPkg+pkg+": "+x+"% < "+strconv.Itoa(fl)+"% of statements ("
			}
		}
		if strings.HasPrefix(l, "changed-coverage: FAILED: ") {
			for _, d := range ls[i+1:] {
				if !strings.HasPrefix(d, "\t") {
					break
				}
				if line != "" && strings.HasPrefix(d[1:], diag) {
					diag, failed = d[1:], l
				}
			}
		}
	}
	if o.exit != "1" || failed == "" {
		return fmt.Errorf("run %d's output %q exits %s with no %s line of %s at F(p) %d and its diagnostic under a FAILED: line", n, name, o.exit, tprPkg+pkg, pkg, fl)
	}
	want := fmt.Sprintf("plan gap of run %d (P-150 (3ii) (%s), P-93 (3)): command `%s`; output *Crew fix output (P-150): %s*; exit 1; B `%s`; read set %s at F(p) %d; its line `%s` and the diagnostic `%s` under `%s`; terminal, no rerun; the raise is a later stage's under P-93 (3)", n, outcome, o.cmd, name, b, last.read, fl, line, diag, failed)
	var gaps []string
	for _, l := range tlpLines(r.summary) {
		if strings.HasPrefix(l, "plan gap of run ") {
			gaps = append(gaps, l)
		}
	}
	if !slices.Equal(gaps, []string{want}) {
		return fmt.Errorf("the summary's plan gap lines are %q, want only %q", gaps, want)
	}
	return nil
}

func tprSteps(ctx *godog.ScenarioContext, s *tlpState) {
	r := &tprState{s: s}
	ctx.Step(`^the comments of that PR are read with gh api$`, r.read)
	ctx.Step(`^exactly one comment begins "Crew fixes index \(P-150\)", each comment it lists is on that PR and begins with its unique heading, and each output's parts run 1 to n and rebuild to the sha256sum and count of its first part's header$`, r.index)
	ctx.Step(`^each command line of the summary names one output by its command, exit, sha256sum, count and parts, each run line has its ordinal, its command on the squash's parent B with its limit, its exit, read set and the outcome and accepted packages its output derives by P-150 \(3ii\), each failed binary of an \(n\) run has its passing standalone check listed before the next run, and at most two abandoned launches have outputs with exit none and no changed-coverage: line$`, r.summaryRuns)
	ctx.Step(`^each package's cover line reads its figure in the six-package cover output and its F\(p\) from the squash's tools/harness-gate/coverage.go, in the read set exactly when under F\(p\) and otherwise accepted by its own-test figure$`, r.cover)
	ctx.Step(`^the summary's squash line names the squash, H, H' and the host, and its commit list is git rev-list --first-parent from the records commit "([0-9a-f]{7,40})", the newest first-parent commit adding a runs/ file, to H, oldest first, each entry's parents, tree, author, subject and name-status as git prints them, the lanes-end fixes in the "Lanes-end fixes \(P-141\)" block's order ending at H', and each crew fix's finding paired by P-135 \(3c\): the finding of the first #764 reply made at or after the fix and before the merge, at a file it changes or ":0" and made before it, or "unpaired" when there is no such reply$`, r.commits)
	ctx.Step(`^the merger-resolved merge's output is exactly what its six checks print when rerun: its forge-merger@local author and parents, its second parent on origin/main, merge-tree exit 1, the diff against that tree only in the conflicted files, and each conflicted file at the squash equal to that tree's with its conflict marker lines removed$`, r.merge)
	ctx.Step(`^every output is on the squash and host, the package checks are the list, scenario list and go test -json commands of each package the crew fixes change, in order with exit 0, the cover command names exactly those packages, no other output is outside the merge and changed-coverage ones, and each changed file's selection and verdict and each test's final Action line are those the outputs derive by P-134 \(5e\) \(e1\), \(e4\)$`, r.packages)
	ctx.Step(`^"([^"]*)" is the one package neither P-150 \(3i\) nor a run accepts, after the terminal run (\d+) "\(([gnp])\)" accepting none, so P-150 \(5\)'s coverage clause fails on it, and the summary's one plan gap line names the run's command, output, exit 1, B, read set at F\(p\), and the package's line and diagnostic under the FAILED: line its output holds$`, r.gap)
}

const (
	tprB          = "GOWORK=off go -C tools/harness-gate run . changed-coverage --root ../.. --base b"
	tprLaunchText = "==> ps51-run1.ps1 <==\n$env:GOWORK = 'off'\ngo -C tools/harness-gate run . changed-coverage --root ../.. --base b --limit 180m > 'E:\\r\\run1.log' 2>&1\n==> ps51-run1.pid <==\n4242\n==> ps51-run1.log <==\ngo : downloading\n"
)

// tprFixture is a #764 in miniature: run 1 (n) accepts a/b, run 2 (g)
// leaves c/d, one abandoned launch, and one output in two parts.
func tprFixture() []tprComment {
	cs, idx := []tprComment{}, []string{tprIndexHead}
	add := func(head, body string) {
		id := int64(100 + len(cs))
		cs = append(cs, tprComment{ID: id, Body: head + "\n" + body, IssueURL: "https://api.github.com/repos/o/r/issues/764"})
		idx = append(idx, fmt.Sprintf("Evidence comment %d: %s", id, head))
	}
	var cmds []string
	out := func(name, cmd, exit string, parts ...string) {
		text := strings.Join(parts, "")
		sum := sha256.Sum256([]byte(text))
		for k, p := range parts {
			hdr := ""
			if k == 0 {
				hdr = fmt.Sprintf("squash `%s`; host `windows amd64`; command `%s`; exit %s; sha256sum `%x`; count %d\n", strings.Repeat("5", 40), cmd, exit, sum, utf8.RuneCountInString(text))
			}
			add(fmt.Sprintf("**Crew fix output (P-150): %s, part %d of %d.**", name, k+1, len(parts)), hdr+"```\n"+p+"```")
		}
		cmds = append(cmds, fmt.Sprintf("- `%s` exit %s: sha256sum `%x`, count %d, parts 1 to %d of *Crew fix output (P-150): %s*", cmd, exit, sum, utf8.RuneCountInString(text), len(parts), name))
	}
	cc := "changed-coverage: " + tprPkg
	out("changed-coverage 55555555 windows abandoned 1", tprB+" --limit 180m", "none", tprLaunchText)
	out("changed-coverage 55555555 windows run 1", tprB+" --limit 180m", "0", cc+"a/b >= 86.0% floor 85 partial (1 of 2 test binaries)\n", cc+"c/d not judged (test binary "+tprPkg+"e/f.test failed)\n")
	out("changed-coverage 55555555 windows run 2", tprB+" --limit 360m", "1", cc+"c/d 84.1% floor 85 complete\nchanged-coverage: FAILED: 1 of 2 changed packages\n", "\t"+tprPkg+"c/d: 84.1% < 85% of statements (1 of 2 covered)\n")
	cov := "GOWORK=off go -C src/harness test -tags= -count=1 -cover"
	var covered []string
	for _, p := range []string{"a/b 80.0", "c/d 79.1", "g/h 90.0", "i/j 90.0", "k/l 90.0", "m/n 90.0"} {
		f := strings.Fields(p)
		cov += " ./internal/" + f[0]
		covered = append(covered, "ok  \t"+tprPkg+f[0]+"\t1.0s\tcoverage: "+f[1]+"% of statements\n")
	}
	out("six packages cover windows", cov, "0", strings.Join(covered, ""))
	out("changed-coverage 55555555 windows run 1 binary e/f", "GOWORK=off go -C src/harness test -count=1 ./internal/e/f", "0", "ok  \t"+tprPkg+"e/f\t1.0s\n")
	sum := []string{tprSummary, "- `internal/a/b`: 80.0% under F(p) 85: read set of P-150 (3ii)", "- `internal/c/d`: 79.1% under F(p) 85: read set of P-150 (3ii)"}
	for _, p := range []string{"g/h", "i/j", "k/l", "m/n"} {
		sum = append(sum, "- `internal/"+p+"`: 90.0% at or over F(p) 85: accepted by P-150 (3i) own-test figure 90.0; gate figure not measured")
	}
	sum = append(append(sum, cmds...),
		"changed-coverage run 1: limit 180m; outcome (n) 1 of 3; exit 0; read set at start: a/b, c/d; accepted: a/b",
		"failed binary of run 1: e/f.test, outside the read set; `GOWORK=off go -C src/harness test -count=1 ./internal/e/f` exit 0; block: run 1 binary e/f",
		"changed-coverage run 2: limit 360m; outcome (g); exit 1; read set at start: c/d; accepted: none",
		"plan gap of run 2 (P-150 (3ii) (g), P-93 (3)): command `"+tprB+" --limit 360m`; output *Crew fix output (P-150): changed-coverage 55555555 windows run 2*; exit 1; B `b`; read set c/d at F(p) 85; its line `"+cc+"c/d 84.1% floor 85 complete` and the diagnostic `"+tprPkg+"c/d: 84.1% < 85% of statements (1 of 2 covered)` under `changed-coverage: FAILED: 1 of 2 changed packages`; terminal, no rerun; the raise is a later stage's under P-93 (3)",
		"abandoned launch 1: stopped before a result (P-150 (3iii)); reason: it ran under PowerShell 5.1; changed-coverage lines: 0; exit file: none; block: abandoned 1")
	add(tprSummary, strings.Join(sum[1:], "\n"))
	idx = append(idx[:1], append(idx[len(idx)-1:], idx[1:len(idx)-1]...)...)
	return append(cs, tprComment{ID: 1, Body: strings.Join(idx, "\n"), IssueURL: "https://api.github.com/repos/o/r/issues/764"})
}

// tprSplitSummary splits the fixture's summary into two parts at its first
// command line; late lists part 2 after the first output part.
func tprSplitSummary(cs []tprComment, late bool) []tprComment {
	sm, last := len(cs)-2, len(cs)-1
	ls := strings.Split(cs[sm].Body, "\n")
	i := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "- `") && strings.Contains(l, "` exit ") })
	h1, h2 := "**Crew fixes (P-150), part 1 of 2.**", "**Crew fixes (P-150), part 2 of 2.**"
	cs[sm].Body = strings.Join(append([]string{h1}, ls[1:i]...), "\n")
	cs = slices.Insert(cs, last, tprComment{ID: 999, Body: h2 + "\n" + strings.Join(ls[i:], "\n"), IssueURL: cs[sm].IssueURL})
	last++
	idx := strings.Split(cs[last].Body, "\n")
	idx[1] = strings.Replace(idx[1], tprSummary, h1, 1)
	at := 2
	if late {
		at = 3
	}
	cs[last].Body = strings.Join(slices.Insert(idx, at, "Evidence comment 999: "+h2), "\n")
	return cs
}

func TestTprReadsBackRunsAndRejectsTampering(t *testing.T) {
	r := &tprState{s: &tlpState{pr: "764"}, cs: tprFixture(), base: "b"}
	if err := r.index(); err != nil {
		t.Fatalf("the fixture's index: %v", err)
	}
	if err := r.summaryRuns(); err != nil || !slices.Equal(r.left, []string{"c/d"}) {
		t.Fatalf("the fixture's runs leave %q (%v)", r.left, err)
	}
	if err := r.gap("c/d", 2, "g"); err != nil {
		t.Fatalf("run 2's plan gap: %v", err)
	}
	edit := func(i int, old, new string) func([]tprComment) {
		return func(cs []tprComment) { cs[i].Body = strings.Replace(cs[i].Body, old, new, 1) }
	}
	last, sm := len(tprFixture())-1, len(tprFixture())-2
	for name, mut := range map[string]func([]tprComment){
		"a second index":            func(cs []tprComment) { cs[0].Body = tprIndexHead + "\n" },
		"a comment on another PR":   func(cs []tprComment) { cs[1].IssueURL = "https://api.github.com/repos/o/r/issues/765" },
		"a body under another head": edit(0, "part 1 of 1", "part 1 of 2"),
		"parts out of order": func(cs []tprComment) {
			ls := strings.Split(cs[last].Body, "\n")
			ls[5], ls[6] = ls[6], ls[5]
			cs[last].Body = strings.Join(ls, "\n")
		},
		"the summary listed last": func(cs []tprComment) {
			ls := strings.Split(cs[last].Body, "\n")
			cs[last].Body = strings.Join(append(append([]string{ls[0]}, ls[2:]...), ls[1]), "\n")
		},
		"the summary between outputs": func(cs []tprComment) {
			ls := strings.Split(cs[last].Body, "\n")
			ls[1], ls[2] = ls[2], ls[1]
			cs[last].Body = strings.Join(ls, "\n")
		},
		"a changed output line":  edit(1, "86.0%", "96.0%"),
		"a run read as (p)":      edit(sm, "outcome (g)", "outcome (p)"),
		"a gap run accepting":    edit(sm, "read set at start: c/d; accepted: none", "read set at start: c/d; accepted: c/d"),
		"run 2 at 180m":          edit(sm, "run 2: limit 360m", "run 2: limit 180m"),
		"a run after (g)":        edit(sm, "\nplan gap", "\nchanged-coverage run 3: limit 360m; outcome (g); exit 1; read set at start: c/d; accepted: none\nplan gap"),
		"a wrong (n) count":      edit(sm, "(n) 1 of 3", "(n) 2 of 3"),
		"a wrong command exit":   edit(sm, "--limit 360m` exit 1", "--limit 360m` exit 0"),
		"an unlisted output":     edit(sm, "\n- `"+tprB+" --limit 180m` exit none", "\n- dropped exit none"),
		"no failed-binary line":  edit(sm, "\nfailed binary of run 1:", "\nfailed check of run 1:"),
		"another binary checked": edit(sm, "failed binary of run 1: e/f.test", "failed binary of run 1: e/g.test"),
		"the binary checked after run 2": func(cs []tprComment) {
			ls := strings.Split(cs[sm].Body, "\n")
			i := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "failed binary") })
			bin := ls[i]
			ls = slices.Insert(slices.Delete(ls, i, i+1), i+1, bin)
			cs[sm].Body = strings.Join(ls, "\n")
		},
		"an abandoned launch of another command": func(cs []tprComment) {
			edit(0, "--limit 180m", "--limit 90m")(cs)
			edit(sm, "`"+tprB+" --limit 180m` exit none", "`"+tprB+" --limit 90m` exit none")(cs)
		},
	} {
		cs := tprFixture()
		mut(cs)
		r := &tprState{s: &tlpState{pr: "764"}, cs: cs, base: "b"}
		r.floor = func(string) (int, error) { return 85, nil }
		if r.index() == nil && r.summaryRuns() == nil && r.cover() == nil {
			t.Errorf("%s passed", name)
		}
	}
	split := &tprState{s: &tlpState{pr: "764"}, cs: tprSplitSummary(tprFixture(), false), base: "b"}
	if err := errors.Join(split.index(), split.summaryRuns()); err != nil || !slices.Equal(split.left, []string{"c/d"}) {
		t.Errorf("a summary in two parts listed first: %v", err)
	}
	if err := (&tprState{s: &tlpState{pr: "764"}, cs: tprSplitSummary(tprFixture(), true), base: "b"}).index(); err == nil || !strings.Contains(err.Error(), "P-144 (2)") {
		t.Errorf("a summary part listed after an output: %v", err)
	}
	if _, _, err := tprRuns(r.summary, r.outs, "c"); err == nil {
		t.Error("runs on base b passed for B c")
	}
	for name, mut := range map[string]func([]tprComment){
		"a gap under another B":         edit(sm, "; B `b`;", "; B `c`;"),
		"a gap quoting another figure":  edit(sm, "(1 of 2 covered)`", "(2 of 2 covered)`"),
		"a gap at another F(p)":         edit(sm, "read set c/d at F(p) 85", "read set c/d at F(p) 84"),
		"a second plan gap line":        edit(sm, "\nabandoned launch 1", "\nplan gap of run 1 (P-150 (3ii) (g), P-93 (3)): x\nabandoned launch 1"),
		"a gap without its FAILED line": edit(sm, " under `changed-coverage: FAILED: 1 of 2 changed packages`", ""),
	} {
		cs := tprFixture()
		mut(cs)
		g := &tprState{s: &tlpState{pr: "764"}, cs: cs, base: "b"}
		if err := g.index(); err != nil || g.summaryRuns() != nil {
			t.Fatalf("%s: the runs no longer read (%v)", name, err)
		}
		if g.gap("c/d", 2, "g") == nil {
			t.Errorf("%s passed", name)
		}
	}
}

func TestTprReadsOneFencePairAndEveryOutputOnce(t *testing.T) {
	if got, err := tprFenced([]string{"````", "```", "x", "````"}); err != nil || got != "```\nx\n" {
		t.Errorf("a four-backtick fence holding a three-backtick line: %q, %v", got, err)
	}
	for name, ls := range map[string][]string{
		"a line before the fence":  {"note", "```", "x", "```"},
		"a line after the fence":   {"```", "x", "```", "note"},
		"a closing line too short": {"````", "x", "```"},
		"a second block":           {"```", "x", "```", "```", "y", "```"},
		"an early close":           {"```", "x", "````", "y", "```"},
	} {
		if _, err := tprFenced(ls); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	for name, mut := range map[string]func([]tprComment){
		"a fence one longer than needed": func(cs []tprComment) {
			cs[1].Body = strings.ReplaceAll(cs[1].Body, "```", "````")
		},
		"a run output named under another squash": func(cs []tprComment) {
			for i := range cs {
				cs[i].Body = strings.ReplaceAll(cs[i].Body, "changed-coverage 55555555 windows run 1", "changed-coverage 5 windows run 1")
			}
		},
	} {
		cs := tprFixture()
		mut(cs)
		r := &tprState{s: &tlpState{pr: "764"}, cs: cs, base: "b"}
		if r.index() == nil && r.summaryRuns() == nil {
			t.Errorf("%s passed", name)
		}
	}
	one := func(fence, extra string, count ...int) error {
		text := "a ``` b — é\n"
		sum := sha256.Sum256([]byte(text))
		u := "https://api.github.com/repos/o/r/issues/764"
		head := "**Crew fix output (P-150): x windows, part 1 of 1.**"
		n := append(count, utf8.RuneCountInString(text))[0]
		_, _, err := tprRead([]tprComment{
			{ID: 1, Body: tprIndexHead + "\nEvidence comment 3: " + tprSummary + "\nEvidence comment 2: " + head, IssueURL: u},
			{ID: 2, Body: head + fmt.Sprintf("\nsquash `%s`; host `windows amd64`; command `c`; exit 0; sha256sum `%x`; count %d\n", strings.Repeat("5", 40), sum, n) + fence + "\n" + text + fence, IssueURL: u},
			{ID: 3, Body: tprSummary + "\n" + extra, IssueURL: u},
		}, "764")
		return err
	}
	if err := one("````", strings.Repeat("é", tprMaxChars-len(tprSummary)-1)); err != nil {
		t.Errorf("a four-backtick fence over a three-backtick run, in a comment of 60,000 characters: %v", err)
	}
	if one("```", "") == nil {
		t.Error("a fence no longer than the text's backtick run passed")
	}
	if one("````", "", len("a ``` b — é\n")) == nil {
		t.Error("an output counted in bytes, not characters, passed")
	}
	if one("````", strings.Repeat("é", tprMaxChars-len(tprSummary))) == nil {
		t.Error("a comment of 60,001 characters passed")
	}
	o := tprOut{cmd: tprB + " --limit 180m", text: tprLaunchText}
	if err := tprLaunch(o); err != nil {
		t.Fatalf("the fixture's launch: %v", err)
	}
	for name, c := range map[string][2]string{
		"no PID":              {"4242\n", ""},
		"two PIDs":            {"4242\n", "4242\n4243\n"},
		"another command":     {"--limit 180m >", "--limit 360m >"},
		"GOWORK left on":      {"$env:GOWORK = 'off'\n", ""},
		"sections reordered":  {"ps51-run1.pid", "ps51-run1.log"},
		"another stem":        {"==> ps51-run1.log", "==> ps51-run2.log"},
		"an empty log":        {"go : downloading\n", ""},
		"a line before":       {"==> ps51-run1.ps1", "x\n==> ps51-run1.ps1"},
		"output not redirect": {".log' 2>&1", ".log'"},
	} {
		if tprLaunch(tprOut{cmd: o.cmd, text: strings.Replace(o.text, c[0], c[1], 1)}) == nil {
			t.Errorf("a launch with %s passed", name)
		}
	}
	sm := len(tprFixture()) - 2
	swap := func(body string) string {
		ls := strings.Split(body, "\n")
		i := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "- `"+tprB) })
		ls[i], ls[i+1] = ls[i+1], ls[i]
		return strings.Join(ls, "\n")
	}
	for name, mut := range map[string]func(string) string{
		"an omitted abandoned line": func(b string) string {
			return strings.Replace(b, "\nabandoned launch 1: stopped", "\nlaunch note 1: stopped", 1)
		},
		"an abandoned block of another line": func(b string) string { return strings.Replace(b, "block: abandoned 1", "block: abandoned 2", 1) },
		"an abandoned line without its reason": func(b string) string {
			return strings.Replace(b, "reason: it ran under PowerShell 5.1; ", "", 1)
		},
		"an abandoned line of another declaration": func(b string) string {
			return strings.Replace(b, "stopped before a result (P-150 (3iii))", "stopped (P-150 (3iii))", 1)
		},
		"command lines out of index order": swap,
	} {
		cs := tprFixture()
		cs[sm].Body = mut(cs[sm].Body)
		r := &tprState{s: &tlpState{pr: "764"}, cs: cs, base: "b"}
		if r.index() != nil || r.summaryRuns() == nil {
			t.Errorf("%s passed", name)
		}
	}
	r := &tprState{s: &tlpState{pr: "764"}, cs: tprFixture(), base: "b"}
	if err := r.index(); err != nil {
		t.Fatal(err)
	}
	cc, run1 := "changed-coverage: "+tprPkg, "changed-coverage 55555555 windows run 1"
	o = r.outs[run1]
	o.text = strings.Replace(o.text, cc+"c/d not judged (test binary "+tprPkg+"e/f.test failed)\n", cc+"c/d not judged (limit)\n"+cc+"z/z not judged (test binary "+tprPkg+"e/f.test failed)\n", 1)
	r.outs[run1] = o
	if err := r.summaryRuns(); err == nil || !strings.Contains(err.Error(), "failed-binary line") {
		t.Errorf("a failed binary on a line outside the read set was checked as run 1's: %v", err)
	}
	r = &tprState{s: &tlpState{pr: "764"}, cs: tprFixture(), base: "b"}
	if err := r.index(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a/b`: 80.0%", "c/d`: 79.1%"} {
		r.summary = strings.Replace(r.summary, p+" under F(p) 85: read set of P-150 (3ii)", p[:5]+": 90.0% at or over F(p) 85: accepted by P-150 (3i) own-test figure 90.0; gate figure not measured", 1)
	}
	if err := r.summaryRuns(); err == nil || !strings.Contains(err.Error(), "read set is empty") {
		t.Errorf("run 1 on an empty read set: %v", err)
	}
}

func TestTprCoversDeriveP150ThreeIFromTheCoverOutput(t *testing.T) {
	f85 := func(string) (int, error) { return 85, nil }
	r := &tprState{s: &tlpState{pr: "764"}, cs: tprFixture(), floor: f85}
	if err := r.index(); err != nil || r.cover() != nil {
		t.Fatalf("the fixture's cover lines: %v, %v", err, r.cover())
	}
	r.floor = func(p string) (int, error) { return map[bool]int{true: 79, false: 85}[p == "a/b"], nil }
	if r.cover() == nil {
		t.Error("a/b's 80.0% stayed in the read set over a pin of 79")
	}
	r.floor = f85
	for _, c := range [][2]string{
		{"`internal/a/b`: 80.0% under", "`internal/a/b`: 80.1% under"},
		{"`internal/g/h`: 90.0% at or over F(p) 85: accepted by P-150 (3i) own-test figure 90.0", "`internal/g/h`: 90.0% at or over F(p) 85: accepted by P-150 (3i) own-test figure 91.0"},
		{"`internal/c/d`: 79.1% under F(p) 85: read set of P-150 (3ii)", "`internal/c/d`: 79.1% at or over F(p) 85: accepted by P-150 (3i) own-test figure 79.1; gate figure not measured"},
		{"`internal/m/n`: 90.0% at or over F(p) 85", "`internal/m/n`: 90.0% at or over F(p) 79"},
	} {
		s := r.summary
		r.summary = strings.Replace(s, c[0], c[1], 1)
		if r.summary == s || r.cover() == nil {
			t.Errorf("%q passed", c[1])
		}
		r.summary = s
	}
	cs := tprFixture()
	cs = append(cs[:len(cs)-1], tprComment{ID: 9, Body: tprIndexHead, IssueURL: cs[0].IssueURL}, cs[len(cs)-1])
	if _, _, err := tprRead(cs, "764"); err == nil {
		t.Error("a second index holding only its heading passed")
	}
	cs = tprFixture()
	cs[1].Body = strings.TrimSuffix(cs[1].Body, "```")
	if _, _, err := tprRead(cs, "764"); err == nil {
		t.Error("an output part with an open fence passed")
	}
}

func TestTprP150AcceptsOnlyWhenEveryPackageIsAccepted(t *testing.T) {
	ok := []tprRun{{1, "n", "a/b", "a/b, c/d", false}, {2, "p", "c/d", "c/d", true}}
	if err := tprP150(ok, nil); err != nil {
		t.Fatalf("a (p) run accepting the rest: %v", err)
	}
	if err := tprP150(nil, nil); err != nil {
		t.Fatalf("no run when P-150 (3i) accepts all six: %v", err)
	}
	if tprP150(nil, []string{"c/d"}) == nil || tprP150(ok[:1], nil) == nil {
		t.Error("no run with c/d left, or a last (n) run with nothing left, passed")
	}
	for name, c := range map[string]struct {
		runs []tprRun
		left []string
	}{
		"a terminal (g)":        {[]tprRun{{1, "n", "a/b", "a/b, c/d", false}, {2, "g", "none", "c/d", true}}, []string{"c/d"}},
		"(n) limit at 360m":     {[]tprRun{{1, "n", "a/b", "a/b, c/d", true}}, []string{"c/d"}},
		"a package left at (n)": {[]tprRun{{1, "n", "a/b", "a/b, c/d", false}}, []string{"c/d"}},
	} {
		if err := tprP150(c.runs, c.left); err == nil || !strings.Contains(err.Error(), "c/d") {
			t.Errorf("%s: %v", name, err)
		}
	}
	r := &tprState{s: &tlpState{pr: "764"}, cs: tprFixture(), base: "b"}
	if r.index() != nil || r.summaryRuns() != nil || tprP150(r.runs, r.left) == nil {
		t.Error("the fixture's terminal run 2 (g) passed P-150 (5)")
	}
}

func TestTprOutcomeFollowsP150Order(t *testing.T) {
	cc, fl := "changed-coverage: "+tprPkg, map[string]int{"a": 85, "b": 79}
	ok := cc + "a 85.0% floor 85 complete\n" + cc + "b >= 80.0% floor 79 partial (1 of 9 test binaries)\n"
	for _, c := range []struct {
		name, text, exit, limit, want string
		acc                           []string
		terminal                      bool
	}{
		{"a pass", ok, "0", "180m", "p", []string{"a", "b"}, true},
		{"a FAILED line naming another package", ok + "changed-coverage: FAILED: 1 of 3\n\t" + tprPkg + "z: 1% < 85%\n", "1", "180m", "p", []string{"a", "b"}, true},
		{"an unrecorded exit", ok, "none", "180m", "g", nil, true},
		{"exit 2", ok, "2", "180m", "g", nil, true},
		{"two lines", ok + cc + "a 90% floor 85 complete\n", "0", "180m", "g", nil, true},
		{"a missing line", cc + "a 85.0% floor 85 complete\n", "0", "180m", "g", nil, true},
		{"another floor", cc + "a 90.0% floor 55 complete\n" + cc + "b 80% floor 79 complete\n", "0", "180m", "g", nil, true},
		{"a stale pin", ok + "changed-coverage: FAILED: 1 of 3\n\t" + tprPkg + "b: 86% reaches 85%; remove its CoverageDebt entry\n", "1", "180m", "g", nil, true},
		{"its own binary failed", cc + "a 85.0% floor 85 complete\n" + cc + "b not judged (test binary " + tprPkg + "a.test failed)\n", "0", "180m", "g", nil, true},
		{"another binary failed", cc + "a 85.0% floor 85 complete\n" + cc + "b not judged (test binary " + tprPkg + "z.test failed)\n", "0", "180m", "n", []string{"a"}, false},
		{"the limit at 360m", cc + "a not judged (limit)\n" + cc + "b 80% floor 79 complete\n", "1", "360m", "n", []string{"b"}, true},
		{"an unknown reason", cc + "a not judged (flaky)\n" + cc + "b 80% floor 79 complete\n", "0", "180m", "g", nil, true},
		{"the covdata reason", cc + "a not judged (go tool covdata textfmt failed)\n" + cc + "b 80% floor 79 complete\n", "0", "180m", "n", []string{"b"}, false},
		{"a partial without >=", cc + "a 85.0% floor 85 partial (1 of 2 test binaries)\n" + cc + "b 80% floor 79 complete\n", "0", "180m", "g", nil, true},
		{"a complete with >=", cc + "a >= 85.0% floor 85 complete\n" + cc + "b 80% floor 79 complete\n", "0", "180m", "g", nil, true},
		{"a partial of every binary", cc + "a >= 85.0% floor 85 partial (2 of 2 test binaries)\n" + cc + "b 80% floor 79 complete\n", "0", "180m", "g", nil, true},
		{"the discovery limit", "changed-coverage: not judged (limit during discovery)\n", "0", "180m", "n", nil, false},
	} {
		got, acc, term := tprOutcome(c.text, c.exit, []string{"a", "b"}, fl, c.limit)
		if got != c.want || !slices.Equal(acc, c.acc) || term != c.terminal {
			t.Errorf("%s: (%s) %q terminal %v, want (%s) %q %v", c.name, got, acc, term, c.want, c.acc, c.terminal)
		}
	}
}
