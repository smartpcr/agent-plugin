//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.13 (P-258 (4)): the new seal of the redacted lane record. The stage's PR
// is merged, so X is its squash commit on origin/main and B the squash's parent. No
// message here prints the record's bytes: a broken redaction must not reach a log.

const (
	rlsTop  = "evidence_record_repair_recovery_redacted_lane_record_seal_repair_on_main"
	rlsItem = "ws-harness-dsh-m5-phase-evidence-record-repair-recovery-stage-redacted-lane-record-seal-repair-on-main"

	rlsName   = "win-c9a00a2-20261225T1255Z.txt"
	rlsRecord = "docs/stories/harness-DSH-M1/evidence/runs/" + rlsName
	rlsReadme = "docs/stories/harness-DSH-M1/evidence/README.md"
	rlsStage  = "docs/stories/harness-DSH-M5/evidence/DH-S-49.md"

	rlsOld    = "94974b6718db01b9fa79a4da41b8ef1684b484840d47f1c3e5c8dfa12f73ec0f"
	rlsNew    = "0e233dc2cf2af6732eaa251d42fe893f85a9b14785ad363881d276d1263f42fb"
	rlsMarker = "[launch token redacted, P-250 (4) (6)]"

	rlsDiag    = "GOWORK=off go -C " + rctsMod + " run . lanediag --check --out ../../docs/stories/harness-DSH-M1/evidence/runs"
	rlsRecords = "GOWORK=off go -C " + rctsMod + " run . records --story harness:DSH-M5 --root ../.."
	rlsBroken  = "lanediag: check: " + rlsName + ": the sha256: line does not match the bytes before it"

	rlsProof    = "Two-lane proof of the integrated code: Stage 3.13's lane records of its E"
	rlsSentence = "Stage 3.13's lanes ended with no qualifying record; the proof is now Stage 3.8's two lane records (P-258 (2))."
)

var (
	rlsSquashRe = regexp.MustCompile(`^([0-9a-f]{40}) .*\b` + rlsItem + ` \(#\d+\)$`)
	rlsDiagRe   = regexp.MustCompile(`(?m)^lanediag: check: [1-9]\d* records, every class recomputes$`)
	rlsShapeRe  = regexp.MustCompile(`(?m)\b11 stage records hold their shape$`)
)

type rlsSuite struct{ lqbSuite } // its worktrees and live runs; head is X, base is B

var rls = &rlsSuite{lqbSuite{rctsSuite{trees: map[string]*mgfTree{}}}}

func (s *rlsSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *rlsSuite) setup() error {
	top, err := mgfOut("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %w", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if _, err := s.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %w", err)
	}
	out, err := s.git("log", "--first-parent", "--format=%H %s", "--fixed-strings", "--grep="+rlsItem, "origin/main")
	if err != nil {
		return err
	}
	var found []string
	for _, l := range mgfLines(out) {
		if m := rlsSquashRe.FindStringSubmatch(l); m != nil {
			found = append(found, m[1])
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("origin/main has the stage's squash commit %d times, want once: %q", len(found), found)
	}
	s.head = found[0]
	if s.base, err = s.rev(s.head + "^"); err != nil {
		return err
	}
	fmt.Printf("    | X %s, B %s\n", s.head, s.base)
	return nil
}

// show is git show's output as bytes. mgfOut would turn the record's CRLF into LF.
func (s *rlsSuite) show(commit, file string) ([]byte, error) {
	fmt.Printf("    $ git show %s:%s\n", commit[:8], file)
	c := exec.Command("git", "show", commit+":"+file)
	c.Dir = s.root
	b, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("git show %s:%s: %w", commit, file, err)
	}
	return b, nil
}

func (s *rlsSuite) lanediag(tree string) (rctsRun, error) { return s.run(tree, rlsDiag, "") }

// rlsRefused wants exit 1 with the broken seal of the record as the one complaint.
func rlsRefused(r rctsRun) error {
	var got []string
	for _, l := range mgfLines(r.out) {
		if strings.HasPrefix(l, "lanediag:") {
			got = append(got, l)
		}
	}
	if r.exit != 1 || !slices.Equal(got, []string{rlsBroken}) {
		return fmt.Errorf("exit %d with %q, want exit 1 with only %q", r.exit, got, rlsBroken)
	}
	return nil
}

func rlsPrinted(r rctsRun, want *regexp.Regexp) error {
	if r.exit != 0 || !want.MatchString(r.out) {
		return fmt.Errorf("exit %d, want 0 and a line that matches %s, of %s\n%s", r.exit, want, r.cmd, mgfTail(r.out, 20))
	}
	return nil
}

// ---- the record's bytes ----

// rlsSplit cuts a record before its last line, which it returns without its LF.
func rlsSplit(b []byte) (body []byte, last string, err error) {
	t, ok := bytes.CutSuffix(b, []byte("\n"))
	i := bytes.LastIndexByte(t, '\n')
	if !ok || i < 0 {
		return nil, "", errors.New("the record does not end with a line of its own")
	}
	return b[:i+1], string(t[i+1:]), nil
}

func rlsSameBody(was, now []byte) error {
	a, _, err := rlsSplit(was)
	if err != nil {
		return err
	}
	b, _, err := rlsSplit(now)
	if err != nil {
		return err
	}
	fmt.Printf("    | %d bytes before the last line at B, %d at X\n", len(a), len(b))
	if bytes.Equal(a, b) {
		return nil
	}
	at := 0
	for at < min(len(a), len(b)) && a[at] == b[at] {
		at++
	}
	return fmt.Errorf("the record's bytes before its last line differ from offset %d on", at)
}

func rlsLast(b []byte, seal string) error {
	_, last, err := rlsSplit(b)
	if err == nil && last != "sha256: "+seal {
		err = fmt.Errorf("the record's last line is not sha256: %s", seal)
	}
	return err
}

func rlsSealed(b []byte) error {
	body, last, err := rlsSplit(b)
	if err != nil {
		return err
	}
	if sum := fmt.Sprintf("sha256: %x", sha256.Sum256(body)); sum != last {
		return fmt.Errorf("the bytes before the last line have %s, which the last line does not say", sum)
	}
	return nil
}

// rlsRedacted wants the marker to be the whole value of line 133's token.
func rlsRedacted(b []byte) error {
	ls := bytes.Split(b, []byte("\n"))
	if len(ls) < 133 {
		return fmt.Errorf("the record has %d lines", len(ls))
	}
	if _, value, ok := bytes.Cut(ls[132], []byte("?token=")); !ok || string(bytes.TrimSuffix(value, []byte("\r"))) != rlsMarker {
		return fmt.Errorf("the token of line 133 is not %q", rlsMarker)
	}
	return nil
}

// changed runs the lanediag check in a second checkout of X whose record has one
// letter in the other case.
func (s *rlsSuite) changed() (r rctsRun, err error) {
	w, err := s.worktree(s.head)
	if err != nil {
		return r, err
	}
	key := s.head + "+changed"
	s.trees[key] = w
	if rel, err := filepath.Rel(s.root, w.dir); err == nil && filepath.IsLocal(rel) {
		return r, fmt.Errorf("the second checkout %s is inside the repository", w.dir)
	}
	p := filepath.Join(w.dir, filepath.FromSlash(rlsRecord))
	b, err := os.ReadFile(p)
	if err != nil {
		return r, err
	}
	if err := rlsSealed(b); err != nil {
		return r, fmt.Errorf("before the change: %w", err)
	}
	body, _, _ := rlsSplit(b)
	at := bytes.IndexFunc(body, func(c rune) bool { return c >= 'a' && c <= 'z' })
	if at < 0 {
		return r, errors.New("the record has no letter to change")
	}
	b[at] ^= 0x20
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return r, err
	}
	st, err := w.git("status", "--porcelain", "--untracked-files=all")
	if err != nil || strings.TrimSpace(st) != "M "+rlsRecord {
		return r, fmt.Errorf("the second checkout's changes are %q, want only the record (%v)", st, err)
	}
	fmt.Printf("    | the byte at offset %d changed\n", at)
	return s.lanediag(key)
}

// ---- the three files ----

func rlsNumstat(numstat []string) error {
	files := map[string]string{}
	for _, l := range numstat {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 {
			return fmt.Errorf("a numstat line is %q", l)
		}
		files[f[2]] = f[0] + " " + f[1]
	}
	added, noneRemoved := strings.CutSuffix(files[rlsReadme], " 0")
	if len(numstat) != 3 || files[rlsRecord] != "1 1" || files[rlsStage] != "3 3" || !noneRemoved || added == "0" {
		return fmt.Errorf("the numstat is %q", numstat)
	}
	return nil
}

// rlsParagraph is the one paragraph that turns was into now.
func rlsParagraph(was, now string) (string, error) {
	a, b := strings.Split(was, "\n"), strings.Split(now, "\n")
	n, at := len(b)-len(a), 0
	for at < min(len(a), len(b)) && a[at] == b[at] {
		at++
	}
	if n <= 0 || !slices.Equal(a[at:], b[at+n:]) {
		return "", errors.New("the README at X is not B's with one block of lines added")
	}
	ps := mgfLines(strings.Join(b[at:at+n], "\n"))
	if len(ps) != 1 {
		return "", fmt.Errorf("the README has %d new paragraphs, want one line", len(ps))
	}
	return ps[0], nil
}

func rlsReadmeNames(was, now string) error {
	p, err := rlsParagraph(was, now)
	if err != nil {
		return err
	}
	fmt.Printf("    | %s\n", p)
	for _, w := range []string{"P-258", "#906", rlsOld, rlsNew, "Stage 3.8's two lane records"} {
		if !strings.Contains(p, w) {
			return fmt.Errorf("the README's new paragraph does not name %q", w)
		}
	}
	return nil
}

func rlsRow(file, step string) (string, error) {
	var rows []string
	for _, l := range strings.Split(file, "\n") {
		if strings.HasPrefix(l, "| "+step+" |") {
			rows = append(rows, l)
		}
	}
	if len(rows) != 1 {
		return "", fmt.Errorf("DH-S-49.md has %d rows %s, want 1", len(rows), step)
	}
	return rows[0], nil
}

func rlsRows(was, now string) error {
	if !strings.Contains(now, "\n| Step | Deliverable | Commit | Notes |\n") {
		return errors.New("DH-S-49.md has no table with the columns Step, Deliverable, Commit and Notes")
	}
	for _, step := range []string{"49.12", "49.13", "49.14"} {
		a, err := rlsRow(was, step)
		if err != nil {
			return fmt.Errorf("at B: %w", err)
		}
		b, err := rlsRow(now, step)
		if err != nil {
			return fmt.Errorf("at X: %w", err)
		}
		fmt.Printf("    | %s\n", b)
		text, ok := strings.CutSuffix(a, " |")
		if !ok || b != text+" "+rlsSentence+" |" {
			return fmt.Errorf("row %s is not B's followed by the new sentence:\nB: %s\nX: %s", step, a, b)
		}
		cells := mgfCells(b)
		if len(cells) != 4 || cells[2] != "" || !strings.HasPrefix(cells[3], rlsProof) {
			return fmt.Errorf("row %s has the cells %q, want a blank Commit and Notes that begin with %q", step, cells, rlsProof)
		}
	}
	return nil
}

// ---- the steps ----

type rlsState struct {
	diag, records rctsRun
	was, now      map[string][]byte // the files at B and at X
	numstat       []string
}

func (st *rlsState) read(files ...string) error {
	st.was, st.now = map[string][]byte{}, map[string][]byte{}
	for _, f := range files {
		var err error
		if st.was[f], err = rls.show(rls.base, f); err != nil {
			return err
		}
		if st.now[f], err = rls.show(rls.head, f); err != nil {
			return err
		}
	}
	return nil
}

func (st *rlsState) readDiff() error {
	fmt.Printf("    $ git diff --numstat %s %s\n", rls.base[:8], rls.head[:8])
	out, err := rls.git("diff", "--numstat", "--no-renames", rls.base, rls.head)
	if err != nil {
		return err
	}
	st.numstat = slices.DeleteFunc(mgfLines(out), func(l string) bool {
		return strings.Contains(l, "\t"+rctsMod+"/test/e2e/harness-DSH-M5/"+rlsTop)
	})
	fmt.Printf("    | %s\n", strings.Join(st.numstat, "\n    | "))
	return st.read(rlsReadme, rlsStage)
}

var rlsKW map[string][]string

func InitializeScenario_evidence_record_repair_recovery_redacted_lane_record_seal_repair_on_main(ctx *godog.ScenarioContext) {
	st := &rlsState{}
	(&mgfTrace{kw: rlsKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("a clean checkout of X", func() error {
		return rctsSteps(rls.ready, func() error { return rls.checkout(rls.head) })
	})
	step("the lanediag check and the records check run there with GOWORK=off", func() (err error) {
		if st.diag, err = rls.lanediag(rls.head); err != nil {
			return err
		}
		st.records, err = rls.run(rls.head, rlsRecords, "")
		return err
	})
	step(`the lanediag check exits 0 and prints "lanediag: check: <n> records, every class recomputes"`, func() error { return rlsPrinted(st.diag, rlsDiagRe) })
	step(`the records check exits 0 and prints "11 stage records hold their shape"`, func() error { return rlsPrinted(st.records, rlsShapeRe) })
	step("the same lanediag check in a clean checkout of B exits 1 and names only the redacted record", func() error {
		if err := rls.checkout(rls.base); err != nil {
			return err
		}
		r, err := rls.lanediag(rls.base)
		if err != nil {
			return err
		}
		return rlsRefused(r)
	})

	step("X and B with origin/main fetched", rls.ready)
	step("the record is read as bytes with git show at B and at X", func() error { return st.read(rlsRecord) })
	step("the two are equal up to the last line", func() error { return rlsSameBody(st.was[rlsRecord], st.now[rlsRecord]) })
	step("the last line is the old seal at B and the new seal at X", func() error {
		return errors.Join(rlsLast(st.was[rlsRecord], rlsOld), rlsLast(st.now[rlsRecord], rlsNew))
	})
	step("the new seal is the SHA-256 of all bytes before it", func() error { return rlsSealed(st.now[rlsRecord]) })
	step(`line 133 still holds "`+rlsMarker+`" in the token's place`, func() error { return rlsRedacted(st.now[rlsRecord]) })
	step("in a second clean checkout of X with one byte changed before the last line the lanediag check exits 1 and names the file", func() error {
		r, err := rls.changed()
		if err != nil {
			return err
		}
		return rlsRefused(r)
	})

	step("git diff --numstat B X runs without this stage's e2e files, and the README and DH-S-49.md are read at both", st.readDiff)
	step("the only paths are the record with 1 1, the README with no line removed and DH-S-49.md with 3 3", func() error { return rlsNumstat(st.numstat) })
	step("the README's one new paragraph names P-258, #906, both seals and Stage 3.8's two lane records", func() error {
		return rlsReadmeNames(string(st.was[rlsReadme]), string(st.now[rlsReadme]))
	})
	step("rows 49.12 to 49.14 keep their text and blank Commit cells, followed by the one new sentence", func() error {
		return rlsRows(string(st.was[rlsStage]), string(st.now[rlsStage]))
	})
}

func TestE2E_evidence_record_repair_recovery_redacted_lane_record_seal_repair_on_main(t *testing.T) {
	var err error
	if rlsKW, err = mgfKeywords(rlsTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	rls.end, _ = t.Deadline()
	t.Cleanup(rls.close)
	suite := godog.TestSuite{
		Name:                rlsTop,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_redacted_lane_record_seal_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{rlsTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the redacted lane record seal repair on main scenarios failed")
	}
}
