//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The runs the PR's record still lacks: the Windows check of T on H (P-120
// (2)) and the next changed-coverage run on an unsettled host. Each runs once
// on a fresh clean checkout of H, and its output, and a qualifying profile,
// are published as P-120 (4) evidence comments and added to the record.

const (
	fcrCheckTable = "**Check of T**"
	fcrCCTable    = "**Changed coverage"
	fcrPartLimit  = 60000               // bytes of fenced text per evidence comment
	fcrPythonEnv  = "DSH_M5_FCR_PYTHON" // P-118 (3)'s <py> for a WSL changed-coverage run
)

// fcrRunOut is one run's complete output and, for a coverage command, its
// profile in dir, which cleanup removes from the host's temporary file system
// once the run is published.
type fcrRunOut struct {
	out     string
	exit    int
	profile string
	dir     string
	cleanup func()
}

// fcrKeep saves a run that ran but was not published, so it can be published
// by hand instead of spending another of its bounded runs: the output, and the
// profile, go to the run's own temporary directory, which is not removed.
func fcrKeep(r fcrRunOut, label string) (string, error) {
	dir := r.dir
	if dir == "" {
		d, err := os.MkdirTemp("", "fcr-unpublished-")
		if err != nil {
			return "", err
		}
		dir = d
	}
	if err := os.WriteFile(filepath.Join(dir, label+".out.txt"), []byte(r.out), 0o644); err != nil {
		return dir, err
	}
	if r.profile != "" {
		return dir, os.WriteFile(filepath.Join(dir, label+".cover"), []byte(r.profile), 0o644)
	}
	return dir, nil
}

// fcrUnpublished keeps r and names where, for a run whose publication failed.
func fcrUnpublished(r fcrRunOut, label string, err error) error {
	dir, kerr := fcrKeep(r, label)
	if kerr != nil {
		return fmt.Errorf("%s ran (exit %d) but is not published: %v; keeping it in %s failed: %v", label, r.exit, err, dir, kerr)
	}
	return fmt.Errorf("%s ran (exit %d) but is not published: %v; its output and profile are kept in %s to publish without another run", label, r.exit, err, dir)
}

// fcrExec runs and publishes; the unit tests replace it.
type fcrExec struct {
	winRun func(cmd string) (fcrRunOut, error)  // cmd once on a fresh Windows checkout of H
	ccRun  func(host string) (fcrRunOut, error) // changed-coverage once on host
	post   func(body string) error              // a new evidence comment
	edit   func(body string) error              // the PR description
	reload func() error                         // the PR's evidence, read again
}

func (s *fcrSuite) runner() *fcrExec {
	if s.ex != nil {
		return s.ex
	}
	return &fcrExec{
		winRun: s.liveWinRun,
		ccRun:  s.liveCCRun,
		post: func(body string) error {
			return s.ghBody(body, "pr", "comment", strconv.Itoa(s.pr), "-R", s.slug)
		},
		edit: func(body string) error {
			return s.ghBody(body, "pr", "edit", strconv.Itoa(s.pr), "-R", s.slug)
		},
		reload: func() error {
			s.evOnce, s.evErr = sync.Once{}, nil
			return s.evidence()
		},
	}
}

func (s *fcrSuite) reload() error { return s.runner().reload() }

func (s *fcrSuite) ghBody(body string, args ...string) error {
	f, err := os.CreateTemp("", "fcr-body-*.md")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		return err
	}
	f.Close()
	fmt.Printf("    $ gh %s --body-file <%d bytes>\n", strings.Join(args, " "), len(body))
	_, err = pcrOut(s.git.root, "gh", append(args, "--body-file", f.Name())...)
	return err
}

// fcrNormalize is a run's output as published: LF line endings and a final
// newline.
func fcrNormalize(out string) string {
	out = strings.ReplaceAll(out, "\r\n", "\n")
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out
}

func fcrSHA(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// fcrRender renders one published file as evidence blocks, split at line
// boundaries into parts of at most limit bytes; the header fields lead part 1.
func fcrRender(kind, name string, fields []string, text string, limit int) []string {
	var chunks []string
	var cur strings.Builder
	for _, l := range strings.SplitAfter(text, "\n") {
		if l == "" {
			continue
		}
		if cur.Len() > 0 && cur.Len()+len(l) > limit {
			chunks = append(chunks, cur.String())
			cur.Reset()
		}
		cur.WriteString(l)
	}
	if cur.Len() > 0 || len(chunks) == 0 {
		chunks = append(chunks, cur.String())
	}
	var blocks []string
	for i, c := range chunks {
		var b strings.Builder
		b.WriteString("### " + kind)
		if len(chunks) > 1 {
			fmt.Fprintf(&b, ", part %d of %d", i+1, len(chunks))
		}
		b.WriteString(": " + name + "\n\n")
		if i == 0 {
			for _, f := range fields {
				b.WriteString("- " + f + "\n")
			}
			b.WriteString("\n")
		}
		fence := "```"
		for _, l := range strings.Split(c, "\n") {
			if t := strings.TrimSpace(l); t != "" && fcrTicks(t) == len(t) && len(t) >= len(fence) {
				fence = strings.Repeat("`", len(t)+1)
			}
		}
		b.WriteString(fence + "text\n" + c + fence + "\n")
		blocks = append(blocks, b.String())
	}
	return blocks
}

// fcrRef is how the record names a published output.
func fcrRef(name string, parts int) string {
	if parts > 1 {
		return fmt.Sprintf("*Fleet run output (P-120), part k of %d: %s*, k = 1 to %d", parts, name, parts)
	}
	return "*Fleet run output (P-120): " + name + "*"
}

// fcrAppendRow adds row after the last row of the table that follows marker
// in the description's Fleet repair on main (P-119) block.
func fcrAppendRow(body, marker, row string) (string, error) {
	start := strings.Index(body, fcrBlockT)
	if start < 0 {
		return "", fmt.Errorf("the description has no %s block", fcrBlockT)
	}
	at := strings.Index(body[start:], marker)
	if at < 0 {
		return "", fmt.Errorf("the %s block has no %s table", fcrBlockT, marker)
	}
	nl := "\n"
	if strings.Contains(body, "\r\n") {
		nl = "\r\n"
	}
	pos, inTable, end := start+at, false, -1
	for pos < len(body) {
		next := strings.Index(body[pos:], "\n")
		lineEnd := len(body)
		if next >= 0 {
			lineEnd = pos + next + 1
		}
		isRow := strings.HasPrefix(strings.TrimSpace(body[pos:lineEnd]), "|")
		if isRow {
			inTable, end = true, lineEnd
		} else if inTable {
			break
		}
		pos = lineEnd
	}
	if end < 0 {
		return "", fmt.Errorf("the %s table has no rows", marker)
	}
	if !strings.HasSuffix(body[:end], "\n") {
		return body[:end] + nl + row + nl + body[end:], nil
	}
	return body[:end] + row + nl + body[end:], nil
}

// fcrFields are a published output's header fields.
func fcrFields(head, host, cmd string, exit int, text string) []string {
	return []string{
		"Head: `" + head + "`",
		"Host: " + host,
		"Command: `" + cmd + " > <file> 2>&1`",
		fmt.Sprintf("Exit code: %d", exit),
		"`sha256sum`: `" + fcrSHA(text) + "  output.txt`",
	}
}

// fcrArgv is cmd's go arguments with <file> replaced.
func fcrArgv(cmd, file string) []string {
	var argv []string
	for _, a := range strings.Fields(strings.TrimPrefix(cmd, "GOWORK=off go ")) {
		argv = append(argv, strings.ReplaceAll(strings.Trim(a, "'"), "<file>", file))
	}
	return argv
}

// fcrResult is the check-of-T row's reading of a Windows run.
func fcrResult(cmd, out string, exit int, cv *pcrCover) string {
	var r []string
	if cv != nil {
		r = append(r, fmt.Sprintf("%d of %d", cv.covered, cv.total))
	}
	if cmd == fcrCoverCmd && exit != 0 && fcrCaseF(out) == nil {
		r = append(r, "listed and **not judged (case F, P-120 (1))**")
	}
	if fl := pcrFailLines(out); len(fl) > 0 {
		r = append(r, fmt.Sprintf("%d `--- FAIL` lines", len(fl)))
	} else {
		r = append(r, "no `--- FAIL`")
	}
	if strings.Contains(out, "WARNING: DATA RACE") {
		r = append(r, "`WARNING: DATA RACE`")
	}
	return strings.Join(r, ", ")
}

// windowsRun runs cmd once on H on the Windows host, publishes its output
// and, for a qualifying coverage run, its profile, and adds its row to the
// check of T. The profile is removed only after counting and publication; a
// run that is not published is kept (fcrKeep).
func (s *fcrSuite) windowsRun(cmd string, p *fcrProof) (err error) {
	x := s.runner()
	r, err := x.winRun(cmd)
	if err != nil {
		return err
	}
	label := "windows-" + fcrShort(s.head)
	defer func() {
		if err != nil {
			err = fcrUnpublished(r, label, err)
		} else if r.cleanup != nil {
			r.cleanup()
		}
	}()
	block, _ := pcrBlock(s.body, fcrBlockT)
	rows, err := fcrTable(block, fcrCheckTable)
	if err != nil {
		return err
	}
	n := 0
	for _, row := range rows {
		if k, err := strconv.Atoi(row["#"]); err == nil && k > n {
			n = k
		}
	}
	n++
	label = fmt.Sprintf("windows-%s-run-%d", fcrShort(s.head), n)
	out := fcrNormalize(r.out)
	form := map[string]string{fcrSkipCmd: "(i) ", fcrAloneCmd: "(ii) "}[cmd]
	name := fmt.Sprintf("Windows check-of-T run %d %son `%s`", n, form, fcrShort(s.head))
	blocks := fcrRender(fcrOutKind, name, fcrFields(s.head, "Windows", cmd, r.exit, out), out, fcrPartLimit)
	var cv *pcrCover
	if strings.Contains(cmd, "<file>") {
		c, err := pcrCount(fcrNormalize(r.profile))
		if err != nil {
			return fmt.Errorf("Windows run %d (%s): no profile counted: %v", n, cmd, err)
		}
		cv = &c
		if cmd == fcrSkipCmd || r.exit == 0 {
			prof := fcrNormalize(r.profile)
			f := append(fcrFields(s.head, "Windows", cmd, r.exit, prof), fmt.Sprintf("Counts: %d covered of %d statements", c.covered, c.total))
			blocks = append(blocks, fcrRender(fcrProfKind, fmt.Sprintf("Windows run %d on `%s`", n, fcrShort(s.head)), f, prof, fcrPartLimit)...)
		}
	}
	for _, b := range blocks {
		if err := x.post(b); err != nil {
			return err
		}
	}
	parts := len(fcrRender(fcrOutKind, name, nil, out, fcrPartLimit))
	row := fmt.Sprintf("| %d | `%s` | Windows | %s`%s` | %d | %s | %s |", n, fcrShort(s.head), form, cmd, r.exit, fcrResult(cmd, out, r.exit, cv), fcrRef(name, parts))
	body, err := fcrAppendRow(s.body, fcrCheckTable, row)
	if err != nil {
		return err
	}
	if err := x.edit(body); err != nil {
		return err
	}
	s.body = body
	fmt.Printf("    | Windows run %d (%s) on %s: exit %d, published in %d block(s) and added to the check of T\n", n, cmd, fcrShort(s.head), r.exit, len(blocks))
	return nil
}

// ccPublish runs changed-coverage once on host as H's run n there, publishes
// its output and adds its row; a plan-gap outcome is published and fails.
func (s *fcrSuite) ccPublish(host string, n int) (err error) {
	x := s.runner()
	r, err := x.ccRun(host)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if err != nil && !published {
			err = fcrUnpublished(r, fmt.Sprintf("%s-changed-coverage-%s-run-%d", strings.ToLower(host), fcrShort(s.head), n), err)
		}
	}()
	out := fcrNormalize(r.out)
	outcome, fleet := fcrJudge(out, r.exit, host == "Windows")
	name := fmt.Sprintf("%s changed-coverage run %d on `%s`", host, n, fcrShort(s.head))
	blocks := fcrRender(fcrOutKind, name, fcrFields(s.head, host, pcrChangedCmd, r.exit, out), out, fcrPartLimit)
	for _, b := range blocks {
		if err := x.post(b); err != nil {
			return err
		}
	}
	label := map[fcrOutcome]string{fcrPass: "**(a) pass**", fcrInconclusive: "**(c) inconclusive**", fcrInconclusiveF: "**(c) inconclusive**, case F (P-120 (1))"}[outcome]
	if label == "" {
		label = "**plan gap**"
	}
	row := fmt.Sprintf("| %s %d | `%s` | %s | published | %d | `%s` | %s. Output: %s |", host, n, fcrShort(s.head), host, r.exit, fleet, label, fcrRef(name, len(blocks)))
	body, err := fcrAppendRow(s.body, fcrCCTable, row)
	if err != nil {
		return err
	}
	if err := x.edit(body); err != nil {
		return err
	}
	s.body, published = body, true
	fmt.Printf("    | %s run %d on %s: exit %d, %s: %s; published in %d block(s)\n", host, n, fcrShort(s.head), r.exit, outcome, fleet, len(blocks))
	if outcome == fcrGap {
		return fmt.Errorf("plan gap: %s changed-coverage run %d on %s: %s (output %s)", host, n, fcrShort(s.head), fleet, name)
	}
	return nil
}

func fcrLeft() (time.Duration, bool) {
	if fcrOuterT == nil {
		return 0, false
	}
	dl, ok := fcrOuterT.Deadline()
	return time.Until(dl), ok
}

func (s *fcrSuite) liveWinRun(cmd string) (fcrRunOut, error) {
	h, err := s.git.windowsCheckout("fcr-win")
	if err != nil {
		return fcrRunOut{}, err
	}
	defer h.remove()
	var tmp, prof string
	if strings.Contains(cmd, "<file>") {
		if tmp, err = h.tempDir(); err != nil {
			return fcrRunOut{}, err
		}
		prof = filepath.Join(tmp, "fleet.cover")
	}
	ctx, cancel := fcrCtx()
	defer cancel()
	r := h.goCmd(ctx, strings.Replace(cmd, "<file>", prof, 1), fcrArgv(cmd, prof)...)
	o := fcrRunOut{out: r.out, exit: r.exit}
	if tmp != "" {
		o.profile, _ = h.readFile(prof)
		o.dir = tmp
		o.cleanup = func() {
			if err := h.removeAll(tmp); err != nil {
				fmt.Printf("    | removing %s: %v\n", tmp, err)
			}
		}
	}
	if ctx.Err() != nil {
		if o.cleanup != nil {
			o.cleanup()
		}
		return fcrRunOut{}, fmt.Errorf("Windows: %s was stopped at the suite's deadline after %s; not recorded", cmd, r.took.Round(time.Second))
	}
	return o, nil
}

func (s *fcrSuite) liveCCRun(host string) (fcrRunOut, error) {
	if left, ok := fcrLeft(); ok && left < pcrRunNeed {
		return fcrRunOut{}, fmt.Errorf("%s: changed-coverage may need %s and the suite's deadline leaves %s: rerun with -timeout 240m", host, pcrRunNeed, left.Round(time.Second))
	}
	env := slices.Clone(pcrLaneEnv)
	var h *pcrHost
	var err error
	if host == "Windows" {
		h, err = s.git.windowsCheckout("fcr-cc")
	} else {
		// Without DSH_PYTHON, internal/release/pywheel's preflight finds no
		// pip in the distro's python3 and the run is inconclusive, spending
		// one of the host's three bounded runs (P-120 (3)).
		py := strings.TrimSpace(os.Getenv(fcrPythonEnv))
		if py == "" {
			return fcrRunOut{}, fmt.Errorf("fail (preflight: python-runtime): %s: %s is not set; set it to a CPython 3.10+ with pip inside WSL (P-118 (3)) before a changed-coverage run", host, fcrPythonEnv)
		}
		if h, err = s.git.wslCheckout(); err == nil {
			// changed-coverage lists against origin/main's merge base, so the
			// WSL checkout gets the full history and origin/main.
			var src string
			if src, err = pcrOut(s.git.root, "wsl.exe", "-d", pcrWSLDistro(), "-e", "wslpath", "-a", filepath.ToSlash(s.git.common)); err == nil {
				_, err = h.output("", "git", "fetch", "-q", "--unshallow", strings.TrimSpace(src), "+refs/remotes/origin/main:refs/remotes/origin/main")
			}
			if err == nil {
				if _, perr := h.output("", py, "-m", "pip", "--version"); perr != nil {
					err = fmt.Errorf("fail (preflight: python-runtime): %s=%s has no pip in the WSL checkout: %v", fcrPythonEnv, py, perr)
				}
			}
			if err != nil {
				h.remove()
			}
			env = append(env, "DSH_PYTHON="+py)
		}
	}
	if err != nil {
		return fcrRunOut{}, err
	}
	defer h.remove()
	ctx, cancel := fcrCtx()
	defer cancel()
	fmt.Printf("    $ [%s] %s > <file> 2>&1\n", host, pcrChangedCmd)
	r := h.run(ctx, "", env, "go", "-C", "tools/harness-gate", "run", ".", "changed-coverage", "--root", "../..", "--complete", "--limit", "180m")
	if ctx.Err() != nil {
		return fcrRunOut{}, fmt.Errorf("%s: changed-coverage was stopped at the suite's deadline after %s, before its own --limit 180m; not recorded: rerun with -timeout 240m", host, r.took.Round(time.Second))
	}
	return fcrRunOut{out: r.out, exit: r.exit}, nil
}
