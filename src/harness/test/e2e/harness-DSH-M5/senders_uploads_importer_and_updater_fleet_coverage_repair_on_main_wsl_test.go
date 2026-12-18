//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The e2e agent's four WSL verification runs on H (P-120 (2)): scenario 1's
// coverage and race runs and scenario 3's coverage runs on the head and on
// its scratch copy. Each runs once, live, when DSH_M5_FCR_LIVE=1 and its
// record is missing, and is sealed at once in testdata/fcr; every later suite
// run replays the record and never runs the command again on that head.

const (
	fcrLiveEnv = "DSH_M5_FCR_LIVE"
	fcrRecords = "testdata/fcr"
)

var fcrOKRe = regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(fcrPkg) + `\s`)

type fcrWSLRun struct {
	label    string
	checkout string // how the run's checkout was made and checked
	run      pcrRun
	profile  string
	cv       pcrCover
	cvErr    error
	record   string
	replayed bool
}

func (s *fcrSuite) recordPath(label string) string {
	return filepath.Join(fcrRecords, fmt.Sprintf("wsl-%s-%s.txt", s.head[:12], label))
}

func (s *fcrSuite) haveRecords(labels ...string) bool {
	for _, l := range labels {
		if _, err := os.Stat(s.recordPath(l)); err != nil {
			return false
		}
	}
	return true
}

func fcrLive(labels ...string) error {
	if os.Getenv(fcrLiveEnv) == "1" {
		return nil
	}
	return fmt.Errorf("fail (no sealed record for %v): the e2e agent's WSL runs on this head are made once (P-120 (2)); run the suite once with %s=1 -timeout 60m to make and seal them in %s", labels, fcrLiveEnv, fcrRecords)
}

func (s *fcrSuite) writeRecord(r *fcrWSLRun, host, gov string, started time.Time) error {
	var b strings.Builder
	fmt.Fprintf(&b, "fcr run record\nlabel: %s\ncommit: %s\nhost: %s\ngo: %s\ncheckout: %s\ncommand: %s\nstarted: %s\nelapsed: %.1f\nexit: %d\n",
		r.label, s.head, host, strings.TrimSpace(gov), r.checkout, r.run.cmd, started.UTC().Format(time.RFC3339), r.run.took.Seconds(), r.run.exit)
	sec := func(name, text string) {
		fmt.Fprintf(&b, "--- %s ---\n%s", name, text)
		if text != "" && !strings.HasSuffix(text, "\n") {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "--- end of %s ---\n", name)
	}
	sec("output", r.run.out)
	if r.profile != "" {
		sec("profile", strings.ReplaceAll(r.profile, "\r\n", "\n"))
	}
	sum := sha256.Sum256([]byte(b.String()))
	b.WriteString("sha256: " + hex.EncodeToString(sum[:]) + "\n")
	r.record = s.recordPath(r.label)
	if err := os.MkdirAll(filepath.Dir(r.record), 0o755); err != nil {
		return err
	}
	return os.WriteFile(r.record, []byte(b.String()), 0o644)
}

var fcrSecRe = regexp.MustCompile(`(?s)^--- (output|profile) ---\n(.*?)--- end of (output|profile) ---\n`)

// fcrReadRecord checks a record's seal and returns its fields and run.
func fcrReadRecord(p string) (map[string]string, fcrWSLRun, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fcrWSLRun{}, err
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	i := strings.LastIndex(text, "sha256: ")
	if i < 0 {
		return nil, fcrWSLRun{}, fmt.Errorf("%s: no sha256 line", p)
	}
	sum := sha256.Sum256([]byte(text[:i]))
	if got := strings.TrimSpace(text[i+len("sha256: "):]); got != hex.EncodeToString(sum[:]) {
		return nil, fcrWSLRun{}, fmt.Errorf("%s: sha256 %s does not seal its bytes (%x)", p, got, sum)
	}
	head, rest, ok := strings.Cut(text[:i], "--- output ---\n")
	if !ok || !strings.HasPrefix(head, "fcr run record\n") {
		return nil, fcrWSLRun{}, fmt.Errorf("%s: not an fcr run record", p)
	}
	fields := map[string]string{}
	for _, l := range pcrLines(head)[1:] {
		k, v, _ := strings.Cut(l, ": ")
		fields[k] = v
	}
	r := fcrWSLRun{label: fields["label"], checkout: fields["checkout"], record: p, replayed: true}
	r.run.cmd = fields["command"]
	if r.run.exit, err = strconv.Atoi(fields["exit"]); err != nil {
		return nil, fcrWSLRun{}, fmt.Errorf("%s: exit %q", p, fields["exit"])
	}
	if el, err := strconv.ParseFloat(fields["elapsed"], 64); err == nil {
		r.run.took = time.Duration(el * float64(time.Second))
	}
	rest = "--- output ---\n" + rest
	for rest != "" {
		m := fcrSecRe.FindStringSubmatch(rest)
		if m == nil || m[1] != m[3] {
			return nil, fcrWSLRun{}, fmt.Errorf("%s: unreadable text: %q", p, pcrTail(rest, 3))
		}
		if m[1] == "output" {
			r.run.out = m[2]
		} else {
			r.profile = m[2]
		}
		rest = rest[len(m[0]):]
	}
	return fields, r, nil
}

// wslRun returns the label's run: its sealed record, or, when there is none,
// one live run of cmd on h, sealed at once.
func (s *fcrSuite) wslRun(label, cmd string, h *pcrHost) (fcrWSLRun, error) {
	if s.haveRecords(label) {
		fields, r, err := fcrReadRecord(s.recordPath(label))
		if err != nil {
			return r, err
		}
		switch {
		case fields["commit"] != s.head:
			return r, fmt.Errorf("%s: recorded on %s, not H %s", r.record, fields["commit"], s.head)
		case !strings.HasPrefix(fields["host"], "WSL"):
			return r, fmt.Errorf("%s: recorded on host %q, not WSL", r.record, fields["host"])
		case r.run.cmd != cmd:
			return r, fmt.Errorf("%s: recorded command %q, want %q", r.record, r.run.cmd, cmd)
		case r.label != label:
			return r, fmt.Errorf("%s: label %q, want %q", r.record, r.label, label)
		}
		fmt.Printf("    | %s: the run on %s is sealed in %s (%s, %s, exit %d after %.1fs); replayed, not run again (P-120 (2))\n",
			label, s.head[:12], filepath.ToSlash(r.record), fields["host"], fields["go"], r.run.exit, r.run.took.Seconds())
		fmt.Printf("    | %s: checkout: %s\n", label, r.checkout)
		return r, r.count()
	}
	if err := fcrLive(label); err != nil {
		return fcrWSLRun{}, err
	}
	if h == nil {
		return fcrWSLRun{}, fmt.Errorf("%s: no WSL checkout to run on", label)
	}
	gov, err := h.output("", "go", "version")
	if err != nil {
		return fcrWSLRun{}, err
	}
	r := fcrWSLRun{label: label, checkout: h.dir}
	if c, ok := fcrCheckouts[h]; ok {
		r.checkout = c
	}
	ctx, cancel := fcrCtx()
	defer cancel()
	started := time.Now()
	var cleanupErr error
	if strings.Contains(cmd, "-coverprofile=<file>") {
		tmp, err := h.tempDir()
		if err != nil {
			return r, fmt.Errorf("%s: temporary directory: %v", h.name, err)
		}
		prof := path.Join(tmp, "fleet.cover")
		r.run = h.goCmd(ctx, strings.Replace(cmd, "<file>", prof, 1), "-C", "src/harness", "test", "-tags=", "-count=1", "-covermode=set",
			"-coverpkg=./internal/connect/mcp/fleet", "-coverprofile="+prof, "./internal/connect/mcp/fleet")
		r.profile, err = h.readFile(prof)
		if err != nil {
			r.profile = ""
		}
		// The profile is counted while it is still on the host's temporary
		// file system, and removed only after counting (service:tempfs).
		r.run.cmd = cmd
		if ctx.Err() == nil {
			r.count()
		}
		if err := h.removeAll(tmp); err != nil {
			// Reported after sealing, so a completed run is not lost.
			cleanupErr = fmt.Errorf("%s: remove %s: %v", h.name, tmp, err)
		} else {
			fmt.Printf("    | [%s] profile counted, then %s removed\n", h.name, tmp)
		}
	} else {
		r.run = h.goCmd(ctx, cmd, "-C", "src/harness", "test", "-tags=", "-count=3", "-race", "-run", "^TestFleetBranch", "./internal/connect/mcp/fleet")
	}
	r.run.cmd = cmd
	// A run stopped by the suite's deadline is not an outcome of H: sealing
	// it would fail every later replay, so it is not recorded.
	if ctx.Err() != nil {
		err := fmt.Errorf("WSL: %s was stopped at the suite's deadline after %s; not recorded", label, r.run.took.Round(time.Second))
		if cleanupErr != nil {
			err = fmt.Errorf("%v; %v", err, cleanupErr)
		}
		return r, err
	}
	if err := s.writeRecord(&r, "WSL "+pcrWSLDistro(), gov, started); err != nil {
		if cleanupErr != nil {
			return r, fmt.Errorf("seal %s: %v; %v", label, err, cleanupErr)
		}
		return r, fmt.Errorf("seal %s: %v", label, err)
	}
	fmt.Printf("    | %s: sealed in %s\n", label, filepath.ToSlash(r.record))
	if cleanupErr != nil {
		return r, cleanupErr
	}
	return r, nil
}

// count counts the run's profile, if it wrote one.
func (r *fcrWSLRun) count() error {
	if strings.Contains(r.run.cmd, "-coverprofile=") {
		if r.cv, r.cvErr = pcrCount(r.profile); r.cvErr == nil {
			fmt.Printf("    | %s: %d of %d statements covered (%.1f%%)\n", r.label, r.cv.covered, r.cv.total, 100*float64(r.cv.covered)/float64(r.cv.total))
		}
	}
	return nil
}

// passed checks exit 0, the package's ok line and no --- FAIL or data race.
func (r *fcrWSLRun) passed() error {
	var bad []string
	if r.run.exit != 0 {
		bad = append(bad, fmt.Sprintf("exit %d", r.run.exit))
	}
	if fl := pcrFailLines(r.run.out); len(fl) > 0 {
		bad = append(bad, fmt.Sprintf("--- FAIL lines %q", fl))
	}
	if strings.Contains(r.run.out, "WARNING: DATA RACE") {
		bad = append(bad, "a WARNING: DATA RACE line")
	}
	if strings.Contains(r.run.out, "[no tests to run]") {
		bad = append(bad, "[no tests to run]")
	}
	if !fcrOKRe.MatchString(r.run.out) {
		bad = append(bad, "no ok line for "+fcrPkg)
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s: %s\n%s", r.label, strings.Join(bad, ", "), pcrTail(r.run.out, 20))
	}
	fmt.Printf("    | %s: exit 0, ok %s, no --- FAIL, no WARNING: DATA RACE\n", r.label, fcrPkg)
	return nil
}

// fcrCheckouts holds each live host's checkout facts for its records.
var fcrCheckouts = map[*pcrHost]string{}

func (s *fcrSuite) wslHead() (*pcrHost, error) {
	h, err := s.git.wslCheckout()
	if err != nil {
		return nil, err
	}
	fcrCheckouts[h] = fmt.Sprintf("fresh clean shallow checkout %s in WSL %s at %s; git status --porcelain --untracked-files=all printed nothing", h.dir, pcrWSLDistro(), s.head)
	return h, nil
}

// ---- scenario 1: the package's own tests, in WSL ----

type fcrOwnState struct {
	s           *fcrSuite
	host        *pcrHost
	cover, race fcrWSLRun
	proof       *fcrProof
	proofErr    error
}

func (st *fcrOwnState) close() {
	if st.host != nil {
		st.host.remove()
		st.host = nil
	}
}

func (st *fcrOwnState) given() error {
	if err := st.s.evidence(); err != nil {
		return err
	}
	if _, ok := pcrBlock(st.s.body, fcrBlockT); !ok {
		return fmt.Errorf("PR #%d's description has no %s block", st.s.pr, fcrBlockT)
	}
	return nil
}

func (st *fcrOwnState) checkout() error {
	if st.s.haveRecords("s1-cover", "s1-race") {
		fmt.Printf("    | both runs on %s are sealed with their checkout's facts; no new checkout is made for a run that is not repeated\n", st.s.head[:12])
		return nil
	}
	if err := fcrLive("s1-cover", "s1-race"); err != nil {
		return err
	}
	var err error
	st.host, err = st.s.wslHead()
	return err
}

func (st *fcrOwnState) coverRun() (err error) {
	st.cover, err = st.s.wslRun("s1-cover", fcrCoverCmd, st.host)
	return err
}

func (st *fcrOwnState) raceRun() (err error) {
	st.race, err = st.s.wslRun("s1-race", fcrRaceCmd, st.host)
	st.close()
	return err
}

func fcrAtLeast(label string, r fcrWSLRun, pct int) error {
	if r.cvErr != nil {
		return fmt.Errorf("%s: no profile counted: %v (exit %d)\n%s", label, r.cvErr, r.run.exit, pcrTail(r.run.out, 20))
	}
	if 100*r.cv.covered < pct*r.cv.total {
		return fmt.Errorf("%s: 100*%d < %d*%d", label, r.cv.covered, pct, r.cv.total)
	}
	fmt.Printf("    | %s: 100*%d = %d >= %d*%d = %d\n", label, r.cv.covered, 100*r.cv.covered, pct, r.cv.total, pct*r.cv.total)
	return nil
}

func (st *fcrOwnState) wslCoverOK() error { return fcrAtLeast("s1-cover", st.cover, 86) }

func (st *fcrOwnState) wslExitsOK() error {
	return errors.Join(st.cover.passed(), st.race.passed())
}

// ---- scenario 3: the file is what lifts the figure ----

type fcrLiftState struct {
	s          *fcrSuite
	head, copy *pcrHost
	h, c       fcrWSLRun
	hosts      []string
}

func (st *fcrLiftState) close() {
	if st.head != nil {
		st.head.remove() // removes the copy beside it too
		st.head, st.copy = nil, nil
	}
}

func (st *fcrLiftState) checkouts() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	if st.s.haveRecords("s3-cover-head", "s3-cover-copy") {
		fmt.Printf("    | both runs on %s are sealed with their checkouts' facts; no new checkout is made for a run that is not repeated\n", st.s.head[:12])
		return nil
	}
	if err := fcrLive("s3-cover-head", "s3-cover-copy"); err != nil {
		return err
	}
	h, err := st.s.wslHead()
	if err != nil {
		return err
	}
	st.head = h
	cp := path.Join(path.Dir(h.dir), "copy")
	fmt.Printf("    $ [WSL] cp -a %s %s && rm %s/%s\n", h.dir, cp, cp, fcrTestFile)
	if _, err := h.output("", "sh", "-c", `cp -a "$1" "$2" && rm "$2/$3"`, "_", h.dir, cp, fcrTestFile); err != nil {
		return err
	}
	distro, wslPath := pcrWSLDistro(), pcrWSLGoBin+":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	c := &pcrHost{name: "WSL", dir: cp, join: path.Join, remove: func() error { return nil }}
	c.command = func(ctx context.Context, rel string, env []string, argv ...string) *exec.Cmd {
		a := append([]string{"-d", distro, "--cd", path.Join(cp, rel), "-e", "env", "PATH=" + wslPath}, env...)
		return exec.CommandContext(ctx, "wsl.exe", append(a, argv...)...)
	}
	st.copy = c
	stat, err := c.output("", "git", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if want := " D " + fcrTestFile; strings.TrimRight(stat, "\n") != want {
		return fmt.Errorf("the scratch copy's git status is %q, want %q", stat, want)
	}
	fcrCheckouts[c] = fmt.Sprintf("scratch copy %s (cp -a) of the fresh clean checkout %s at %s with %s removed; git status --porcelain --untracked-files=all printed only ' D %s'", cp, h.dir, st.s.head, fcrTestFile, fcrTestFile)
	fmt.Printf("    | scratch copy %s: git status prints only ' D %s'\n", cp, fcrTestFile)
	return nil
}

func (st *fcrLiftState) coverRuns() error {
	var err1, err2 error
	st.h, err1 = st.s.wslRun("s3-cover-head", fcrCoverCmd, st.head)
	st.c, err2 = st.s.wslRun("s3-cover-copy", fcrCoverCmd, st.copy)
	st.hosts = append(st.hosts, "WSL", "WSL")
	st.close()
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if !strings.Contains(st.c.checkout, "removed") || strings.Contains(st.h.checkout, "removed") {
		return fmt.Errorf("the records' checkouts are %q and %q: want the head's and its copy without the file", st.h.checkout, st.c.checkout)
	}
	return nil
}

func (st *fcrLiftState) exitsOK() error {
	var errs []error
	for _, r := range []fcrWSLRun{st.h, st.c} {
		if r.run.exit != 0 || len(pcrFailLines(r.run.out)) > 0 || !fcrOKRe.MatchString(r.run.out) {
			errs = append(errs, fmt.Errorf("plan gap: %s exited %d with --- FAIL lines %q:\n%s", r.label, r.run.exit, pcrFailLines(r.run.out), pcrTail(r.run.out, 20)))
			continue
		}
		fmt.Printf("    | %s: exit 0, ok %s, no --- FAIL\n", r.label, fcrPkg)
	}
	return errors.Join(errs...)
}

func (st *fcrLiftState) copyUnder() error {
	r := st.c
	if r.cvErr != nil {
		return fmt.Errorf("s3-cover-copy: no profile counted: %v", r.cvErr)
	}
	if 100*r.cv.covered >= 85*r.cv.total {
		return fmt.Errorf("s3-cover-copy: 100*%d >= 85*%d, the copy without the file is not under the floor", r.cv.covered, r.cv.total)
	}
	fmt.Printf("    | s3-cover-copy: 100*%d = %d < 85*%d = %d\n", r.cv.covered, 100*r.cv.covered, r.cv.total, 85*r.cv.total)
	return nil
}

func (st *fcrLiftState) headOver() error {
	if err := fcrAtLeast("s3-cover-head", st.h, 86); err != nil {
		return err
	}
	if st.h.cv.total != st.c.cv.total {
		return fmt.Errorf("the head's profile counts %d statements, the copy's %d: the same package measured differently", st.h.cv.total, st.c.cv.total)
	}
	fmt.Printf("    | the file alone lifts %d to %d of %d statements\n", st.c.cv.covered, st.h.cv.covered, st.h.cv.total)
	return nil
}

func (st *fcrLiftState) noWindows() error {
	for _, h := range st.hosts {
		if h != "WSL" {
			return fmt.Errorf("the scenario ran on %s", h)
		}
	}
	for _, r := range []fcrWSLRun{st.h, st.c} {
		if fields, _, err := fcrReadRecord(r.record); err != nil || !strings.HasPrefix(fields["host"], "WSL") {
			return fmt.Errorf("%s: not a WSL record (%v)", r.record, err)
		}
	}
	fmt.Printf("    | both runs are WSL runs; no Windows command ran and no Windows figure is compared\n")
	return nil
}
