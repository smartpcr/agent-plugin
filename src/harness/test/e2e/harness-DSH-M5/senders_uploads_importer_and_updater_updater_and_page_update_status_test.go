//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/authsign"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

const (
	upsFeature = "senders_uploads_importer_and_updater_updater_and_page_update_status.feature"
	upsPR      = 906
	upsC       = "e71b16154ed4ee6d9358efe5f15320113488b5cd" // the stage's final code commit
	upsH       = "f511c9cd6d2fb6ee6eaa35c3f373605d557c15fc" // the head of #906
	upsSquash  = "9e943710e462739281055c6a18c7656d78b0c138" // #906 as merged into main
	ups65      = "14a219eb"                                 // Stage 6.5's commit
	upsAfter   = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-updater-post-merge-evidence-on-main"
	upsKit     = "src/harness/internal/testkit/updatefeed/testdata/"
	upsPub     = "tools/harness-gate/publish/testdata/updatekey/"
	upsN       = "0.50.7"
	upsNext    = "0.50.8"
	upsLane    = "src/harness/internal/testkit/web/lane_update_status_test.go"
)

var upsInstallTests = []string{"TestInstallSwapsOneFile", "TestAFailedInstallLeavesTheOldProgram", "TestWindowsInstallRequiresAVerifiedSigner"}

var upsSuite struct {
	t    *testing.T
	kw   map[string][]string
	repo *mcrSuite
	wsl  *sabWorld // its checkout of this commit, once a step needs it
	wt   string    // the worktree that at() moves between commits
}

type upsRun struct {
	args     []string
	code     int
	out      string
	exe      string
	before   []byte
	requests []string
}

type upsState struct {
	wteState

	keys  map[string][]byte // the four key files, by path
	gone  []mcrRun
	dir   string
	n     string // the program 0.50.7
	feeds []*updatefeed.Feed
	runs  []upsRun

	installs []upsInstall
	status   map[string]string // status.go, by where it was read
	merge    string
	calls    [][]string
	signErrs []error
	lists    []mcrRun
	sink     *uploadsink.Sink
	feed     *updatefeed.Feed
	lanes    map[string]map[string][]string

	dispatches []upsDispatch
	revs       []string
	proof      *upsProof
	diff       upsDiff
	after      upsPull // Stage 22.10's
	evidence   string  // its description

	d, file, record string // its D, and the testsign record of it at its head
	run2210         int64  // the run that made the record
	reviews         []upsNote
}

// repo is this checkout, with its full history and the commits of #906 and #913.
func (s *upsState) repo() *mcrSuite {
	if upsSuite.repo == nil {
		root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			s.tb.Fatalf("fail (preflight: service:repo-files): %v", err)
		}
		g := &mcrSuite{t: upsSuite.t, root: filepath.Clean(strings.TrimSpace(string(root))), pr: upsPR, head: upsH, worktrees: map[string]string{}}
		if out := hrdMust(g.git("rev-parse", "--is-shallow-repository")); strings.TrimSpace(out) != "false" {
			s.tb.Fatal("fail (preflight: service:repo-files): the checkout is shallow")
		}
		for _, c := range []string{"refs/remotes/origin/main", upsC, upsH, upsSquash, ups65} {
			s.fetched(g, c, "main refs/pull/906/head refs/pull/913/head")
		}
		upsSuite.repo = g
	}
	return upsSuite.repo
}

// github is repo for a step that reads GitHub: without a login it fails here, by name.
func (s *upsState) github() *mcrSuite {
	g := s.repo()
	if _, err := g.gh("auth", "status"); err != nil {
		s.tb.Fatal(err)
	}
	return g
}

// upsOwned: `git worktree list --porcelain` has dir.
func upsOwned(list, dir string) bool {
	return slices.ContainsFunc(upsLines(list), func(l string) bool {
		p, ok := strings.CutPrefix(l, "worktree ")
		return ok && (p == filepath.ToSlash(dir) || runtime.GOOS == "windows" && strings.EqualFold(p, filepath.ToSlash(dir)))
	})
}

// upsAddWorktree makes the worktree dir and keeps a copy of its .git file at mark: that names
// the worktree as this suite's, which being in the repository's list does not.
func upsAddWorktree(git func(...string) (string, error), dir, mark, sha string) error {
	if _, err := git("worktree", "add", "--quiet", "--force", "--detach", dir, sha); err != nil {
		return err
	}
	link, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return err
	}
	return os.WriteFile(mark, link, 0o600)
}

// upsRemoveWorktree removes dir through git when it is the worktree that mark names. What it
// does not know, or git does not remove, stays as it is.
func upsRemoveWorktree(git func(...string) (string, error), dir, mark string) error {
	list, err := git("worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	made, err := os.ReadFile(mark)
	link, err2 := os.ReadFile(filepath.Join(dir, ".git"))
	if info, err3 := os.Lstat(dir); errors.Join(err, err2, err3) != nil || !info.IsDir() || !upsOwned(list, dir) || !bytes.Equal(made, link) {
		return fmt.Errorf("%s is not a worktree this suite made, so it stays", dir)
	}
	if _, err := git("worktree", "remove", "--force", dir); err != nil {
		return fmt.Errorf("%s stays: %w", dir, err)
	}
	return os.Remove(mark)
}

// at is a clean worktree of the commit, at the same path in every run: go's build
// cache keys a package by its directory, so in a new folder all of it compiles again, for
// minutes. A second suite at the same time finds the path locked and gets a new folder, and
// so does a run that finds something there which this suite did not make.
func (s *upsState) at(sha string) string {
	g := s.repo()
	if upsSuite.wt == "" {
		base := filepath.Join(hrdMust(os.UserCacheDir()), "dsh-e2e-ups")
		s.must(os.MkdirAll(base, 0o700))
		lock, err := fsx.TryLock(filepath.Join(base, "lock"))
		if errors.Is(err, fsx.ErrLocked) {
			return hrdMust(g.checkout(sha))
		}
		s.must(err)
		t, dir, mark := upsSuite.t, filepath.Join(base, "wt"), filepath.Join(base, "owner")
		if _, err := os.Lstat(dir); err == nil { // what a killed run left
			if err := upsRemoveWorktree(g.git, dir, mark); err != nil {
				t.Logf("a new folder is used: %v", err)
				s.must(lock.Unlock())
				return hrdMust(g.checkout(sha))
			}
		}
		t.Cleanup(func() {
			if err := lock.Unlock(); err != nil {
				t.Errorf("unlock %s: %v", base, err)
			}
		})
		s.must(upsAddWorktree(g.git, dir, mark, sha))
		t.Cleanup(func() {
			if err := upsRemoveWorktree(g.git, dir, mark); err != nil {
				t.Errorf("remove the suite's worktree: %v", err)
			}
		})
		upsSuite.wt = dir
	}
	hrdMust(g.must(upsSuite.wt, "git", "checkout", "--quiet", "--detach", sha))
	if st := hrdMust(g.must(upsSuite.wt, "git", "status", "--porcelain", "--ignored")); st != "" {
		s.tb.Fatalf("the worktree of %s is not clean:\n%s", sha, st)
	}
	return upsSuite.wt
}

func (s *upsState) goTest(dir, line string) mcrRun {
	return hrdMust(s.repo().goRun(dir, "go -C src/harness test "+line))
}

// goTests runs the lines side by side: each spends most of its time in one linker.
func (s *upsState) goTests(dir string, lines ...string) []mcrRun {
	g, runs, errs := s.repo(), make([]mcrRun, len(lines)), make([]error, len(lines))
	var wg sync.WaitGroup
	for i, l := range lines {
		wg.Go(func() { runs[i], errs[i] = g.goRun(dir, "go -C src/harness test "+l) })
	}
	wg.Wait()
	s.must(errors.Join(errs...))
	return runs
}

func upsOnly(tests ...string) string { return "-v -run ^(" + strings.Join(tests, "|") + ")$ " }

// ---- the key pair ----

func (s *upsState) readKeys() {
	s.keys = map[string][]byte{}
	for _, dir := range []string{upsPub, upsKit} {
		for _, f := range []string{"test.key", "test.pub"} {
			s.keys[dir+f] = hrdMust(os.ReadFile(filepath.Join(s.repo().root, filepath.FromSlash(dir+f))))
		}
	}
}

func (s *upsState) keyTests() {
	s.gone = s.goTests(s.repo().root, "-v ./internal/testkit/updatefeed/...", "-v -tags dsh_testupdatekey ./internal/update/...")
}

func (s *upsState) copiesSame() {
	for _, f := range []string{"test.key", "test.pub"} {
		if !bytes.Equal(s.keys[upsPub+f], s.keys[upsKit+f]) {
			s.tb.Errorf("%s differs from %s", upsKit+f, upsPub+f)
		}
	}
}

func upsKeys(t testing.TB) updatefeed.Keys {
	dir := filepath.Join("..", "..", "..", "internal", "testkit", "updatefeed", "testdata")
	return updatefeed.LoadKeys(t, filepath.Join(dir, "test.key"), filepath.Join(dir, "foreign.key"))
}

func (s *upsState) signedForPublisher() {
	pub := hrdMust(base64.StdEncoding.DecodeString(strings.TrimSpace(string(s.keys[upsPub+"test.pub"]))))
	files := hrdMust(updatefeed.Build(upsKeys(s.tb), updatefeed.Options{Channel: "stable", Version: upsNext,
		Archives: map[string][]byte{"linux/amd64": []byte("archive")}}))
	v := update.Verifier{Root: update.TrustRoot{Keys: []update.Key{{ID: "publisher", Public: ed25519.PublicKey(pub)}}}}
	if _, err := v.Manifest(files[update.ManifestFile], files[update.ManifestSigFile]); err != nil {
		s.tb.Errorf("the manifest does not verify: %v", err)
	}
}

// changedKeyFails changes a byte of each copy in a worktree, never in this checkout.
func (s *upsState) changedKeyFails() {
	dir := s.at(strings.TrimSpace(hrdMust(s.repo().git("rev-parse", "HEAD"))))
	for _, f := range []string{"test.key", "test.pub"} {
		file := filepath.Join(dir, filepath.FromSlash(upsKit+f))
		was := hrdMust(os.ReadFile(file))
		now := bytes.Clone(was)
		now[len(now)/2] ^= 1
		s.must(os.WriteFile(file, now, 0o600))
		r := s.goTest(dir, "./internal/testkit/updatefeed/...")
		s.must(os.WriteFile(file, was, 0o600))
		if want := "testdata/" + f + " differs from "; r.code == 0 || !strings.Contains(r.out, want) {
			s.tb.Errorf("with a changed %s the run exits %d, want a failure with %q:\n%s", f, r.code, want, r.out)
		}
	}
}

// ---- the built program ----

// build is dsh as release v, with the test update key. dshbin takes the version from
// GOFLAGS only, so it is set while dshbin builds.
func (s *upsState) build(v string) string {
	old, had := os.LookupEnv("GOFLAGS")
	s.must(os.Setenv("GOFLAGS", strings.TrimSpace(old+" -ldflags=-X=main.version="+v)))
	defer func() {
		if had {
			_ = os.Setenv("GOFLAGS", old)
		} else {
			_ = os.Unsetenv("GOFLAGS")
		}
	}()
	return dshbin.Path(s.tb, "dsh_testupdatekey")
}

func (s *upsState) refusedFeeds() {
	s.n = s.build(upsN)
	archive := hrdMust(updatefeed.Archive(runtime.GOOS, hrdMust(os.ReadFile(s.build(upsNext)))))
	for _, v := range []updatefeed.Variant{updatefeed.Tampered, updatefeed.ForeignKey} {
		s.feeds = append(s.feeds, updatefeed.New(s.tb, upsKeys(s.tb), updatefeed.Options{Version: upsNext, Variant: v,
			Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: archive}}))
	}
}

func (s *upsState) dsh(exe, feed string, args ...string) upsRun {
	argv := append([]string{exe, "--home", s.tb.TempDir()}, args...)
	h, err := launcher.Run(s.tb, 3*time.Minute, launcher.Program{Argv: argv, Env: []string{cli.FeedEnv + "=" + feed}})
	if err != nil {
		s.tb.Fatalf("dsh %q: %v\n%s", args, err, h.Stderr.String())
	}
	r := upsRun{args: args, code: h.Process.ExitCode(), out: h.Stdout.String() + h.Stderr.String(), exe: exe}
	s.tb.Logf("dsh %s: exit %d: %s", strings.Join(args, " "), r.code, strings.TrimSpace(r.out))
	return r
}

func (s *upsState) updateRuns(line string) {
	args := strings.Fields(strings.TrimPrefix(line, "dsh "))
	program := hrdMust(os.ReadFile(s.n))
	for _, f := range s.feeds {
		exe := filepath.Join(s.tb.TempDir(), filepath.Base(s.n))
		s.must(os.WriteFile(exe, program, 0o755))
		r := s.dsh(exe, f.Origin(), args...)
		r.before, r.requests = program, f.Requests()
		s.runs = append(s.runs, r)
	}
}

// upsRefused: the update was refused for the named reason, and at the manifest. On Windows
// an unsigned program is refused with the same reason, but only after its archive was read.
func upsRefused(r upsRun, reason string) error {
	if r.code == 0 || !strings.Contains(r.out, reason) {
		return fmt.Errorf("the run exits %d, want a refusal naming %s:\n%s", r.code, reason, r.out)
	}
	return upsManifestOnly(r.requests)
}

func upsManifestOnly(requests []string) error {
	if want := []string{update.ManifestFile, update.ManifestSigFile}; !slices.Equal(requests, want) {
		return fmt.Errorf("the feed was asked for %q, want %q", requests, want)
	}
	return nil
}

func (s *upsState) copiesKept() {
	for _, r := range s.runs {
		if !bytes.Equal(hrdMust(os.ReadFile(r.exe)), r.before) {
			s.tb.Errorf("%s changed", r.exe)
		}
		if got := s.beside(r.exe); len(got) != 0 {
			s.tb.Errorf("the refused update left %q", got)
		}
	}
}

func (s *upsState) beside(exe string) (names []string) {
	for _, e := range hrdMust(os.ReadDir(filepath.Dir(exe))) {
		if e.Name() != filepath.Base(exe) {
			names = append(names, e.Name())
		}
	}
	return names
}

// ---- the product's own process proofs ----

func (s *upsState) needWindows() {
	if runtime.GOOS != "windows" {
		s.tb.Fatalf("fail (preflight: service:windows-host): this host is %s", runtime.GOOS)
	}
}

func (s *upsState) wslCheckout() {
	if upsSuite.wsl != nil {
		return
	}
	const missing = "fail (preflight: service:linux-wsl): %v"
	g := s.repo()
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		s.tb.Fatalf(missing, err)
	}
	head := strings.TrimSpace(hrdMust(g.git("rev-parse", "HEAD")))
	common := strings.TrimSpace(hrdMust(g.git("rev-parse", "--path-format=absolute", "--git-common-dir")))
	w := &sabWorld{s: g}
	r := hrdMust(w.wsl(sabSetup, common, head))
	if err := ptsZero(r); err != nil {
		s.tb.Fatalf(missing, err)
	}
	for _, l := range ptsLines(r) {
		if v, ok := strings.CutPrefix(l, "dir="); ok {
			w.wslDir = v
		} else if v, ok := strings.CutPrefix(l, "go="); ok {
			w.wslGo = v
		}
	}
	if !strings.Contains(w.wslDir, "/.cache/dsh-e2e/sab.") || w.wslGo == "" {
		s.tb.Fatalf("the checkout in %s printed no directory:\n%s", dbcDistro, r.out)
	}
	upsSuite.t.Cleanup(func() { _ = exec.Command("wsl.exe", "-d", dbcDistro, "-e", "rm", "-rf", w.wslDir).Run() })
	upsSuite.wsl = w
}

func (s *upsState) inWSL(pkg string, tests ...string) mcrRun {
	s.wslCheckout()
	w := upsSuite.wsl
	line := "go -C src/harness test -v -run '^(" + strings.Join(tests, "|") + ")$' " + pkg
	return hrdMust(w.wsl(sabBudgetEnv+line, w.wslDir+"/r", "", w.wslGo))
}

func (s *upsState) passed(r mcrRun, tests ...string) {
	s.must(wctPassed(r, 1, tests...))
	s.tb.Logf("passed: %s", strings.Join(tests, ", "))
}

// ---- the signer branches ----

type upsInstall struct {
	replaced, probed bool
	dir, exe, prev   string
	err              error
}

func (s *upsState) install(tab *godog.Table) {
	for _, row := range tab.Rows[1:] {
		old, fresh, fail, result := row.Cells[0].Value, row.Cells[1].Value, row.Cells[2].Value, row.Cells[3].Value
		i := upsInstall{replaced: result == "replaced", dir: s.tb.TempDir()}
		i.exe = filepath.Join(i.dir, "dsh")
		s.must(os.WriteFile(i.exe, []byte("old program"), 0o755))
		archive := filepath.Join(s.tb.TempDir(), updatefeed.ArchiveName(upsNext, runtime.GOOS, runtime.GOARCH))
		s.must(os.WriteFile(archive, hrdMust(updatefeed.Archive(runtime.GOOS, []byte("new program"))), 0o600))
		i.prev, i.err = update.Install{Exe: i.exe, Archive: archive, GOOS: runtime.GOOS, Version: upsNext,
			Probe: func(context.Context, string) (string, error) { i.probed = true; return upsNext, nil },
			Publisher: func(p string) (string, error) {
				if filepath.Base(p) == "dsh" {
					return old, nil
				}
				if fail != "" {
					return "", errors.New(fail)
				}
				return fresh, nil
			}}.Run(context.Background())
		s.tb.Logf("%q then %q, reader error %q: previous %q, %v", old, fresh, fail, filepath.Base(i.prev), i.err)
		s.installs = append(s.installs, i)
	}
}

func (s *upsState) installsReplaced() {
	for _, i := range s.installs {
		if !i.replaced {
			continue
		}
		s.must(i.err)
		if got := string(hrdMust(os.ReadFile(i.exe))); got != "new program" {
			s.tb.Errorf("the program is %q", got)
		}
		if got := string(hrdMust(os.ReadFile(i.prev))); got != "old program" || !strings.HasSuffix(i.prev, ".previous") {
			s.tb.Errorf("%s holds %q", i.prev, got)
		}
	}
}

func (s *upsState) installsRefused(reason string) {
	for _, i := range s.installs {
		if i.replaced {
			continue
		}
		if i.err == nil || !strings.Contains(i.err.Error(), reason) || i.prev != "" || i.probed {
			s.tb.Errorf("the install returned %q, %v (ran the new program: %v), want %s", i.prev, i.err, i.probed, reason)
		}
		if got := string(hrdMust(os.ReadFile(i.exe))); got != "old program" {
			s.tb.Errorf("the program is %q", got)
		}
		if got := s.beside(i.exe); len(got) != 0 {
			s.tb.Errorf("the refused install left %q", got)
		}
	}
}

// ---- the openpath rows ----

func (s *upsState) readStatus() {
	r := hrdMust(s.repo().run(s.repo().root, nil, "git", "merge-tree", "--write-tree", upsC, ups65))
	tree, _, _ := strings.Cut(r.out, "\n")
	if s.merge = r.out; r.code > 1 || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(strings.TrimSpace(tree)) {
		s.tb.Fatalf("git merge-tree exits %d:\n%s", r.code, r.out)
	}
	s.status = map[string]string{}
	for _, at := range []string{upsC, ups65, strings.TrimSpace(tree)} {
		s.status[at] = strings.ReplaceAll(hrdMust(s.repo().git("show", at+":"+wctStatus)), "\r\n", "\n")
	}
}

// upsOpenpath: P-212 (1)'s five rows and their blank line stand once, at their place.
func upsOpenpath(src string) error {
	if block := "\n" + strings.Join(wctOpenpath, "\n") + "\n\n\t\"otlplog/closed\":"; strings.Count(src, block) != 1 {
		return errors.New(`the five openpath rows are not one block directly before "otlplog/closed"`)
	}
	if n := strings.Count(src, `"openpath/`); n != len(wctOpenpath) {
		return fmt.Errorf("the file has %d openpath keys, want %d", n, len(wctOpenpath))
	}
	return nil
}

// upsConflict: git merge-tree's output, less its first line, lists no conflict in file. An
// "Auto-merging" line is no conflict.
func upsConflict(out, file string) error {
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.HasSuffix(l, "\t"+file) || strings.HasPrefix(l, "CONFLICT") && strings.Contains(l, file) {
			return fmt.Errorf("the merge conflicts in %s: %s", file, l)
		}
	}
	return nil
}

// ---- test signing ----

const upsThumb = "0123456789ABCDEF0123456789ABCDEF01234567"

func (s *upsState) signer(thumb string) authsign.Options {
	return authsign.Options{GOOS: "windows", Tool: "signtool.exe",
		Getenv: func(k string) string { return map[string]string{authsign.ThumbprintEnv: thumb}[k] },
		Run: func(_ context.Context, argv, _ []string) (string, error) {
			s.calls = append(s.calls, argv)
			return upsThumb + "|True|1.3.6.1.5.5.7.3.3|CN=dsh test", nil
		}}
}

func (s *upsState) signsBadly(bad string) {
	for _, thumb := range []string{"", bad} {
		_, err := authsign.Preflight(context.Background(), s.signer(thumb))
		s.signErrs = append(s.signErrs, err, authsign.Sign(context.Background(), s.signer(thumb), "dsh.exe"))
	}
}

func (s *upsState) signsOnce(not string) {
	s.must(authsign.Sign(context.Background(), s.signer(upsThumb), "dsh.exe"))
	var signs [][]string
	for _, c := range s.calls {
		if len(c) > 1 && c[1] == "sign" {
			signs = append(signs, c)
		}
	}
	if len(signs) != 1 || slices.ContainsFunc(signs[0], func(a string) bool { return strings.EqualFold(a, not) }) {
		s.tb.Errorf("signtool was run as %q, want one sign without %s", signs, not)
	}
}

func (s *upsState) unsignedWorktree() {
	s.needWindows()
	if _, set := os.LookupEnv(authsign.ThumbprintEnv); set {
		s.tb.Fatalf("fail (preflight: service:windows-host): %s is set; unset it before the test", authsign.ThumbprintEnv)
	}
	s.dir = s.at(upsH)
}

// winTestSign runs only refusals of win.ps1: with no thumbprint it starts no test and no gate.
func (s *upsState) winTestSign() {
	for _, args := range [][]string{{"-TestSign"}, {"-TestSign", "-Guarded"}} {
		r := hrdMust(s.repo().run(s.dir, nil, "pwsh", append([]string{"-NoLogo", "-NoProfile", "-File", "tools/harness-gate/lanes/win.ps1"}, args...)...))
		s.tb.Logf("exit %d: %s", r.code, strings.TrimSpace(r.out))
		s.lists = append(s.lists, r)
	}
}

func upsExit(r mcrRun, code int, text string) error {
	if r.code != code || !strings.Contains(r.out, text) {
		return fmt.Errorf("%s exits %d, want %d with %q:\n%s", r.line, r.code, code, text, r.out)
	}
	return nil
}

func upsListed(r mcrRun, test string) bool {
	return slices.Contains(strings.Split(strings.ReplaceAll(r.out, "\r\n", "\n"), "\n"), test)
}

// ---- the scheduled check ----

// upsClock counts the timers set on it, also those that are given up at once.
type upsClock struct {
	*clock.Manual
	timers atomic.Int64
}

func (c *upsClock) After(d time.Duration) <-chan time.Time {
	c.timers.Add(1)
	return c.Manual.After(d)
}

// checkHost mounts update.check over s.feed, with the sharing gate's permit on. stop takes
// the host down and returns when every goroutine that the component started has ended.
func (s *upsState) checkHost(on bool) (clk *upsClock, c *update.Checker, stop func()) {
	st := hrdMust(sqlite.Open(context.Background(), filepath.Join(s.tb.TempDir(), "home.db")))
	s.tb.Cleanup(func() { _ = st.Close(context.Background()) })
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.UpdateCheck: {Enabled: true, Endpoint: s.feed.Origin()}}}, nil)
	clk = &upsClock{Manual: clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))}
	root := cordis.New()
	s.tb.Cleanup(root.Dispose)
	deps, err := root.Apply("deps", func(c *cordis.Context) error {
		_, e1 := egress.Key.Provide(c, egresstest.New(s.tb, s.feed.Origin()).Service())
		_, e2 := kv.DBKey.Provide(c, kv.DB(st))
		_, e3 := sharing.ConfiguredKey.Provide(c, gate)
		return errors.Join(e1, e2, e3)
	})
	s.must(err)
	s.must(deps.Wait())
	fiber, err := root.Use(update.NewComponent(func() update.Host {
		return update.Host{Running: upsN, Clock: clk, Root: updatefeed.TrustRoot(),
			Executable: func() (string, error) { return "", context.Canceled }}
	}), update.Config{Check: on})
	s.must(err)
	s.must(fiber.Wait())
	return clk, hrdMust(update.StatusKey.Get(root)), root.Dispose
}

// noCheck: a check loop sets its timer before it looks whether it must stop, so once the
// host is down a count of 0 shows that none ran, however late a goroutine was scheduled.
func (s *upsState) noCheck() {
	clk, _, stop := s.checkHost(false)
	clk.Advance(update.StartDelay + update.Interval + update.Jitter)
	stop()
	if n := clk.timers.Load(); n != 0 {
		s.tb.Errorf("the check is off and set %d timers", n)
	}
}

func (s *upsState) firstCheck() {
	clk, c, stop := s.checkHost(true)
	if !clk.BlockUntil(1, 5*time.Second) {
		s.tb.Fatal("the check set no timer")
	}
	ended := c.Changed()
	clk.Advance(update.StartDelay)
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		s.tb.Fatal("no check ended after the start delay")
	}
	if st := c.Status(); st.Available != upsNext || !st.Notice() {
		s.tb.Errorf("the check found %+v, want %s", st, upsNext)
	}
	stop()
	if clk.timers.Load() == 0 {
		s.tb.Error("the running check set no timer that the clock counted")
	}
}

// ---- the pull requests ----

func (s *upsState) browserRun() {
	g := s.github()
	var runs []struct {
		DatabaseID int64
		Status     string
	}
	s.must(wctJSON(hrdMust(g.gh("run", "list", "--repo", mcrSlug, "--workflow", "harness-browser-lane.yml", "--commit", upsH, "--event", "pull_request", "--json", "databaseId,status")), &runs))
	if len(runs) != 1 || runs[0].Status != "completed" {
		s.tb.Fatalf("H has the browser-lane runs %+v, want one that completed", runs)
	}
	id := strconv.FormatInt(runs[0].DatabaseID, 10)
	var arts struct{ Artifacts []blrArtifact }
	s.must(wctJSON(hrdMust(g.gh("api", "repos/"+mcrSlug+"/actions/runs/"+id+"/artifacts?per_page=100")), &arts))
	s.lanes = map[string]map[string][]string{}
	for job, artifact := range blrImages {
		hrdMust(blrNewest(runs[0].DatabaseID, artifact, arts.Artifacts))
		dir := s.tb.TempDir()
		hrdMust(g.gh("run", "download", id, "--repo", mcrSlug, "--name", artifact, "--dir", dir))
		s.lanes[job] = hrdMust(blrLane(string(hrdMust(os.ReadFile(filepath.Join(dir, "lane.json"))))))
	}
}

type upsPull struct {
	Number     int
	State      string
	HeadRefOid string

	MergeCommit struct{ Oid string }
}

// upsMerged is the one pull request of Stage 22.10, which must have merged.
func upsMerged(out string) (upsPull, error) {
	var prs []upsPull
	if err := json.Unmarshal([]byte(upsJSON(out)), &prs); err != nil {
		return upsPull{}, err
	}
	const blocked = "fail (preflight: service:github-test-repo): this row reads Stage 22.10's merged pull request (P-252 (1)), and "
	switch {
	case len(prs) != 1:
		return upsPull{}, fmt.Errorf(blocked+"its branch has %d pull requests", len(prs))
	case prs[0].State != "MERGED":
		return upsPull{}, fmt.Errorf(blocked+"#%d is %s", prs[0].Number, prs[0].State)
	case prs[0].MergeCommit.Oid == "":
		return upsPull{}, fmt.Errorf(blocked+"#%d names no merge commit", prs[0].Number)
	}
	return prs[0], nil
}

func (s *upsState) stage2210() {
	g := s.github()
	s.after = hrdMust(upsMerged(hrdMust(g.gh("pr", "list", "--repo", mcrSlug, "--head", upsAfter, "--state", "all", "--json", "number,state,headRefOid,mergeCommit"))))
	s.fetched(g, s.after.MergeCommit.Oid, "main")
	s.fetched(g, s.after.HeadRefOid, fmt.Sprintf("refs/pull/%d/head", s.after.Number))
}

// ---- godog ----

func InitializeScenario_senders_uploads_importer_and_updater_updater_and_page_update_status(ctx *godog.ScenarioContext) {
	s := &upsState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if upsSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = upsState{wteState: wteState{tb: &mapcTB{TB: upsSuite.t}}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tb == nil {
			return c, err
		}
		if cerr := s.tb.end(); cerr != nil {
			fmt.Printf("  -> error: cleanup: %s\n", strings.SplitN(cerr.Error(), "\n", 2)[0])
			return c, errors.Join(err, fmt.Errorf("cleanup: %w", cerr))
		}
		return c, err
	})
	(&mcrTrace{}).register(ctx, upsSuite.kw)
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return s.run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.run(func() { f(a) }) })
	}
	step2 := func(expr string, f func(a, b string)) {
		ctx.Step(expr, func(a, b string) error { return s.run(func() { f(a, b) }) })
	}

	step("the publisher's test key pair in tools/harness-gate and updatefeed's copy of it", s.readKeys)
	step("the updatefeed tests run, and the update tests run with the tag dsh_testupdatekey", s.keyTests)
	step("both copies are the publisher's files byte for byte", s.copiesSame)
	step2(`^"([^"]*)" passes, and "([^"]*)" passes in the tagged build$`, func(a, b string) { s.passed(s.gone[0], a); s.passed(s.gone[1], b) })
	step("a manifest that updatefeed signs with the copied test.key verifies under the publisher's test.pub", s.signedForPublisher)
	step("one changed byte in either copy fails the updatefeed run", s.changedKeyFails)

	step("dsh 0.50.7 built with the test update key, and feeds of 0.50.8 with a tampered manifest and with a foreign key", s.refusedFeeds)
	step1(`^"([^"]*)" runs from a fresh copy of the program against each feed$`, s.updateRuns)
	step1(`^each run exits non-zero naming "([^"]*)", having asked for the manifest and its signature only$`, func(reason string) {
		for _, r := range s.runs {
			s.must(upsRefused(r, reason))
		}
	})
	step("each copy has its old SHA-256 and no .previous file beside it", s.copiesKept)

	step("a clean checkout of this commit in the WSL distribution", s.wslCheckout)
	var ran string
	step1(`^"([^"]*)" of internal/cli runs in WSL$`, func(test string) { ran = test; s.gone = []mcrRun{s.inWSL("./internal/cli/", test)} })
	step("it passes: the host reports its old build with a restart pending, and the new build after a restart", func() { s.passed(s.gone[0], ran) })
	step("the Windows lane host", s.needWindows)
	step1(`^"([^"]*)" of internal/cli runs on it$`, func(test string) {
		ran = test
		s.gone = []mcrRun{s.goTest(s.repo().root, upsOnly(test)+"./internal/cli/")}
	})
	step("it passes: the update names update/signature, the copy is unchanged and the host still reports its build", func() { s.passed(s.gone[0], ran) })

	ctx.Step(mapcLit("Install.Run replaces an old program with a new one, for a publisher reader that answers:"), func(tab *godog.Table) error {
		return s.run(func() { s.install(tab) })
	})
	step("a replaced program has the new bytes, and its old bytes are at the returned .previous path", s.installsReplaced)
	step1(`^a refused one fails "([^"]*)" with its old bytes and no other file beside it$`, s.installsRefused)
	step("the install tests of internal/update pass on this host and in WSL", func() {
		s.passed(s.goTest(s.repo().root, upsOnly(upsInstallTests...)+"./internal/update/"), upsInstallTests...)
		s.passed(s.inWSL("./internal/update/", upsInstallTests...), upsInstallTests...)
	})

	step("C and Stage 6.5's commit 14a219eb", func() { s.repo() })
	step("status.go is read at both and in the tree that git merge-tree makes of them", s.readStatus)
	step(`each of the three files has the five openpath rows once, with their blank line, directly before "otlplog/closed"`, func() {
		for at, src := range s.status {
			if err := upsOpenpath(src); err != nil {
				s.tb.Errorf("status.go at %s: %v", at, err)
			}
		}
	})
	step("the merge lists no conflict in status.go", func() { s.must(upsConflict(s.merge, wctStatus)) })
	step1(`^"([^"]*)" passes on C$`, func(test string) {
		s.passed(s.goTest(s.at(upsC), "-count=1 "+upsOnly(test)+"./internal/cli/output"), test) // P-212 names -count=1
	})

	step("a command runner that records what it is asked to run", func() { s.calls = nil })
	step1(`^authsign\.Preflight and authsign\.Sign run with the thumbprint unset, and then with "([^"]*)"$`, s.signsBadly)
	step1(`^each returns an error naming "([^"]*)", and the runner was asked for nothing$`, func(name string) {
		for _, err := range s.signErrs {
			if err == nil || !strings.Contains(err.Error(), name) {
				s.tb.Errorf("the error is %v, want one naming %s", err, name)
			}
		}
		if len(s.signErrs) != 4 || len(s.calls) != 0 {
			s.tb.Errorf("%d results, and the runner was asked for %q", len(s.signErrs), s.calls)
		}
	})
	step1(`^signing with a well-formed thumbprint runs signtool sign once, without "([^"]*)"$`, s.signsOnce)

	step("a clean worktree of H on the Windows lane host, with DSH_TEST_SIGN_THUMBPRINT unset", s.unsignedWorktree)
	step("the tests of internal/cli are listed without tags and with the tag dsh_testsign", func() {
		s.lists = s.goTests(s.dir, "-tags= -list . ./internal/cli/", "-tags dsh_testsign -list . ./internal/cli/")
	})
	step1(`^both lists exit 0, and only the tagged one has "([^"]*)"$`, func(test string) {
		s.must(ptsZero(s.lists...))
		if a, b := upsListed(s.lists[0], test), upsListed(s.lists[1], test); a || !b {
			s.tb.Errorf("%s is listed without tags: %v, with dsh_testsign: %v", test, a, b)
		}
	})
	step("win.ps1 runs with -TestSign, and then with -TestSign -Guarded", s.winTestSign)
	step1(`^the first exits 3 naming "([^"]*)", and leaves no record in the worktree$`, func(name string) {
		s.must(upsExit(s.lists[0], 3, name))
		if out := hrdMust(s.repo().must(s.dir, "git", "status", "--porcelain", "--ignored")); out != "" {
			s.tb.Errorf("the run left:\n%s", out)
		}
	})
	step("the second exits 2 with the usage line", func() { s.must(upsExit(s.lists[1], 2, "usage: win.ps1 ")) })

	step("a default build of dsh, and a loopback server that counts requests as its update feed", func() {
		s.n, s.sink = dshbin.Path(s.tb), uploadsink.New(s.tb)
	})
	step(`"dsh update" runs plainly, with --yes and with --check`, func() {
		for _, flags := range [][]string{nil, {"--yes"}, {"--check"}} {
			s.runs = append(s.runs, s.dsh(s.n, s.sink.Origin(), append([]string{"update"}, flags...)...))
		}
	})
	step1(`^each run fails with "([^"]*)"$`, func(text string) {
		for _, r := range s.runs {
			if r.code == 0 || !strings.Contains(r.out, text) {
				s.tb.Errorf("dsh %q exits %d, want a failure with %q:\n%s", r.args, r.code, text, r.out)
			}
		}
	})
	step("the server got no request", func() {
		if n := s.sink.Count(); n != 0 {
			s.tb.Errorf("the server got %d requests: %+v", n, s.sink.Requests())
		}
	})

	step("an update feed with a newer release, and update.check on a clock that the test moves", func() {
		s.feed = updatefeed.New(s.tb, upsKeys(s.tb), updatefeed.Options{Version: upsNext})
	})
	step("a host with the check off idles past the check interval, and is taken down", s.noCheck)
	step("the feed got no request", func() {
		if got := s.feed.Requests(); len(got) != 0 {
			s.tb.Errorf("the feed was asked for %q", got)
		}
	})
	step("a host with the check on reaches its first check", s.firstCheck)
	step("the feed was asked for the manifest and its signature once each, and for no archive", func() { s.must(upsManifestOnly(s.feed.Requests())) })

	step("the harness-browser-lane run on H", func() { s.repo() })
	step("the lane.json of its Linux and its Windows job is read", s.browserRun)
	step1(`^"([^"]*)" passed in both, and failed or was skipped in neither$`, func(test string) {
		s.must(wctLanePassed(s.lanes, test, "browser lane (ubuntu-latest)", "browser lane (windows-latest)"))
	})
	step("its file was merged as that run had it", func() {
		hrdMust(s.repo().git("cat-file", "-e", upsH+":"+upsLane))
		hrdMust(s.repo().git("diff", "--exit-code", upsH, upsSquash, "--", upsLane))
	})

	step("H and the squash commit of #906", func() { s.repo() })
	step("every testsign run of #906's branch is read page by page, up to its total_count", func() {
		s.github()
		s.dispatches = s.dispatched("branch=" + url.QueryEscape(upsBranch))
	})
	step("run 51343008810 is among them, and each has one attempt", func() {
		if !slices.ContainsFunc(s.dispatches, func(r upsDispatch) bool { return r.ID == 51343008810 }) {
			s.tb.Errorf("run 51343008810 is not among %+v", s.dispatches)
		}
	})
	step("each of the two qualifying runs was on its D, a tree with no submodule and with main's workflow file", s.qualifying)
	step("the record of each names its D, with a clean tree, the signed swap passed and exit 0", s.signedRecords)
	step("both passed checkout and signed swap, every other run is listed in #906 with its head and conclusions, and no row or record cites it", s.otherRuns)

	step(`the block "WSL proof without a lane (P-249)" of #906 is read with the commits after the one it names`, func() { s.github(); s.readProof() })
	step("every later commit is a kind that P-249 (5) allows, and the 50.7 rows are unchanged", s.laterCommits)
	step("the block's changed packages and pins are those of the diff", s.readDiff)
	step("its Tests, Coverage and Pins runs pass on that commit for every changed package", func() { s.must(s.diff.judge(s.proof)) })

	step("the merges from a06ae2bc to C are listed, and the merge M that #906 names is among them", func() { s.github(); s.merges() })
	step("each is a merge of Forge's merger, and M made again has M's tree with no conflict", s.forgesMerges)
	step("C's builtin.go, DH-S-50.md and status.go hold main's rows and this stage's once, and no test of the stage was loosened", s.takesMain)

	step("R and R223 are ancestors of C, and the merge that brought R in is made again with no conflict", s.repairs)
	step1(`^#906 added one line to viewer_access\.golden, "([^"]*)"$`, func(line string) {
		s.must(upsOneAdded(hrdMust(s.repo().git("diff", "--unified=0", "--no-color", upsBase, upsSquash, "--", upsGolden)), line))
	})
	step("the rows of fed0beb7 and 0328a3d9 are those at 5154a87b", func() { s.olderRows(upsSquash) })
	step("one signed Windows row and one WSL row cite D, none cites effb26b5, and the two older rows are those at 5154a87b", s.rowsOnD)

	step("the lane records of b9096dc6 have their recorded blobs at H, and one commit added them and the alone record and nothing else", s.recordBlobs)
	step("each failing line of the gate record is listed in #906 with its proof, and no WSL lane record of b9096dc6 exists", func() { s.github(); s.gateFailures() })

	step("#906 changed none of the five lane files, and its block names the failure, its two lines and Stage 22.7 as its owner", func() { s.github(); s.laneFiles() })

	step("Stage 22.10's pull request has merged, and its head is fetched", s.stage2210)
	step("the testsign run on its commit D is read", s.readD)
	step(`"`+upsSigned+`" passed there on the signed builds, on a windows-latest runner`, func() { s.must(upsRecord(s.record, s.d)) })
	step("the testsign record of D names D, with a clean tree and exit 0", func() { s.readD(); s.must(upsRecord(s.record, s.d)) })
	step("D's tree has no .cer, .pfx or .p12 file", func() {
		for _, f := range upsLines(hrdMust(s.repo().git("ls-tree", "-r", "--name-only", s.d))) {
			if slices.Contains([]string{".cer", ".pfx", ".p12"}, strings.ToLower(filepath.Ext(f))) {
				s.tb.Errorf("D holds %s", f)
			}
		}
	})
	step("the reviews of that pull request are read", s.readReviews)
	step(`the review on D passes the six items of P-250 for 9e943710, with one line "P-252 at D" for each file that changed since, and no fail line`, s.reviewOnD)
	step("the reviewer is an agent that wrote none of the files", s.independent)

	step("the two test commands of P-201 (4), as Stage 22.10 quotes them on D, pass or fail only as P-252 (8) or (9) settles", func() {
		s.readD()
		s.must(upsRunsOnD(hrdMust(upsTitled(s.evidence, "Runs on D (P-252)")), s.d, upsSelfChecks(s.show(s.d, upsKeyFile))))
	})
	step("the records, sessionshare, ui/msg and ui/settings commands exit 0 on D", s.commandsOnD)
	step("Stage 22.10 quotes the two commands of P-252 (6) on 9e943710, the first with exit code 0 and the second with exit code 1, whose two failed tests P-264 settles", func() { s.readEvidence(); s.must(upsGateCheck(s.evidence)) })
	step("the workflow is the same at D and at W, is started by hand only, reads contents only and names no secret", func() {
		s.readD() // which compares the file at D with W's
		s.must(upsHandStarted(s.show(s.d, upsWorkflow)))
	})
	step("its squash commit r is compared with its head X, and with origin/main", s.readSquash)
	step("r is on main and changes DH-S-50.md, one testsign record and Stage 22.10's own e2e files only", func() { s.must(upsSquashPaths(s.revs, s.file)) })
	step("the record and the 50.7 rows are the same at X and r, and cite D", s.carried)
	step("one comment on #906 links the pull request", func() {
		out := hrdMust(s.repo().gh("api", "--paginate", "repos/"+mcrSlug+"/issues/906/comments?per_page=100", "--jq", ".[]"))
		s.must(upsLinked(out, s.after.Number))
	})
}

func TestE2E_senders_uploads_importer_and_updater_updater_and_page_update_status(t *testing.T) {
	kw, err := mcrKeywords(upsFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	upsSuite.t, upsSuite.kw, upsSuite.repo, upsSuite.wsl, upsSuite.wt = t, kw, nil, nil, ""
	t.Cleanup(func() { upsSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_updater_and_page_update_status",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_updater_and_page_update_status,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{upsFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the updater and page update status scenarios failed")
	}
}

// ---- what the judges must take and refuse ----

func TestUpsRefused(t *testing.T) {
	both := []string{update.ManifestFile, update.ManifestSigFile}
	for name, c := range map[string]struct {
		r  upsRun
		ok bool
	}{
		"refused at the manifest":  {upsRun{code: 1, out: "update/signature: no", requests: both}, true},
		"refused after an archive": {upsRun{code: 1, out: "update/signature: no", requests: append(slices.Clone(both), "dsh.zip")}, false},
		"exit 0":                   {upsRun{out: "update/signature", requests: both}, false},
		"another reason":           {upsRun{code: 1, out: "update/swap", requests: both}, false},
		"no request":               {upsRun{code: 1, out: "update/signature"}, false},
	} {
		wctVerdict(t, name, upsRefused(c.r, "update/signature"), c.ok)
	}
}

func TestUpsOpenpath(t *testing.T) {
	rows := strings.Join(wctOpenpath, "\n") + "\n"
	const next = "\t\"otlplog/closed\":    Unavailable,\n"
	good := "\n" + rows + "\n" + next
	for name, c := range map[string]struct {
		src string
		ok  bool
	}{
		"in place":        {good, true},
		"twice":           {good + good, false},
		"no blank line":   {"\n" + rows + next, false},
		"a row again":     {good + wctOpenpath[0] + "\n", false},
		"a row missing":   {"\n" + strings.Join(wctOpenpath[1:], "\n") + "\n\n" + next, false},
		"at another spot": {next + "\n" + rows, false},
	} {
		wctVerdict(t, name, upsOpenpath(c.src), c.ok)
	}
	const file = "a/status.go"
	for name, c := range map[string]struct {
		out string
		ok  bool
	}{
		"merged by git":         {"Auto-merging " + file + "\n", true},
		"another file conflict": {"100644 74af 1\ta/b.md\nCONFLICT (content): Merge conflict in a/b.md\n", true},
		"an unmerged entry":     {"100644 74af 2\t" + file + "\n", false},
		"a conflict message":    {"CONFLICT (content): Merge conflict in " + file + "\n", false},
	} {
		wctVerdict(t, name, upsConflict(c.out, file), c.ok)
	}
}

func TestUpsMerged(t *testing.T) {
	for out, ok := range map[string]bool{
		`[]`: false,
		`[{"number":7,"state":"OPEN","headRefOid":"a"}]`:                                                                     false,
		`[{"number":7,"state":"CLOSED","headRefOid":"a"}]`:                                                                   false,
		`[{"number":7,"state":"MERGED","headRefOid":"a"}]`:                                                                   false,
		`[{"number":7,"state":"MERGED","headRefOid":"a","mergeCommit":{"oid":"b"}}]`:                                         true,
		`[{"number":7,"state":"MERGED","headRefOid":"a","mergeCommit":{"oid":"b"}}]` + "\nhint: wait with gh event listen\n": true,
		`not json`: false,
	} {
		_, err := upsMerged(out)
		wctVerdict(t, out, err, ok)
	}
}
