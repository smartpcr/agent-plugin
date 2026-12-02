//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

const driverPkg = "./internal/testkit/scenariodriver/cmd/dsh-scenario-driver"

const stepWithin = 60 * time.Second

func TestMain(m *testing.M) { dshbin.Main(m) }

func newHome(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "home")
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	return root
}

// emptySession creates a session with no events and no holder.
func emptySession(t *testing.T, root string) string {
	t.Helper()
	s, err := openStore(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	id := newSessionID()
	w, err := s.Create(t.Context(), store.Header{ID: id, CreatedAt: time.Now().UTC()}, store.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	return id
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func TestUsageErrorsExitTwo(t *testing.T) {
	root := newHome(t)
	for _, args := range [][]string{
		nil,
		{"pid"},
		{"no-such-verb", "--home", root},
		{"serve", "--home", root},
		{"pid", "--home", root, "--proc", "../escape"},
		{"fork", "--home", root},
		{"kill", "--home", root, "--proc", "p1", "extra"},
	} {
		var out, errb bytes.Buffer
		if code := Main(args, &out, &errb); code != ExitUsage {
			t.Errorf("%q: exit %d, want %d (stdout %q, stderr %q)", args, code, ExitUsage, out.String(), errb.String())
		}
	}
}

func TestKillWithoutAServeIsANoOp(t *testing.T) {
	var out bytes.Buffer
	if code := Main([]string{"kill", "--home", newHome(t), "--proc", "p1"}, &out, &out); code != ExitOK || !strings.Contains(out.String(), "killed=none") {
		t.Fatalf("exit %d: %s", code, out.String())
	}
}

// E2E-G2-07 (the seeding half) and the store verbs of E2E-G2-06 that need no host.
func TestSeedForkImagesAndLargeWriteRealStoreArtefacts(t *testing.T) {
	ctx := t.Context()
	root := newHome(t)
	id := emptySession(t, root)
	if err := Seed(ctx, root, id); err != nil {
		t.Fatal(err)
	}
	l := home.New(root)
	if names := files(t, filepath.Join(l.Root(), "blobs", "v1", attachments.NamesDir)); len(names) != 2 {
		t.Fatalf("blobs/v1/names holds %v, want two image links", names)
	}
	if sp := files(t, filepath.Join(l.Spill(), spill.OwnerDir(id))); len(sp) != 1 {
		t.Fatalf("the spill directory of %s holds %v, want one file", id, sp)
	}
	recs, err := readLog(ctx, root, id)
	if err != nil {
		t.Fatal(err)
	}
	var images, spilled int
	for _, r := range recs {
		images += len(imageRefs(r))
		if r.Type == "tool/result" && strings.Contains(r.Payload, `"spill":`) {
			spilled++
		}
	}
	if images != 2 || spilled != 1 {
		t.Fatalf("the log holds %d image parts and %d spilled results, want 2 and 1", images, spilled)
	}

	var out bytes.Buffer
	if code := Main([]string{"images", "--home", root, "--session", id}, &out, &out); code != ExitOK {
		t.Fatalf("images: exit %d: %s", code, out.String())
	}
	paths := regexp.MustCompile(`(?m)^image=(.+)$`).FindAllStringSubmatch(out.String(), -1)
	if len(paths) != 2 {
		t.Fatalf("images printed %q, want two image= lines", out.String())
	}
	for _, m := range paths {
		if p := strings.TrimSpace(m[1]); !filepath.IsAbs(p) {
			t.Errorf("image path %s is not absolute", p)
		} else if _, err := os.Stat(p); err != nil {
			t.Errorf("image %s: %v", p, err)
		}
	}

	out.Reset()
	if code := Main([]string{"fork", "--home", root, "--session", id}, &out, &out); code != ExitOK {
		t.Fatalf("fork: exit %d: %s", code, out.String())
	}
	fm := regexp.MustCompile(`(?m)^fork=(\S+)$`).FindStringSubmatch(out.String())
	if fm == nil || !strings.Contains(out.String(), "session="+fm[1]) {
		t.Fatalf("fork printed %q, want fork=<id> and session=<id>", out.String())
	}
	forkImages, err := Images(ctx, root, fm[1])
	if err != nil || len(forkImages) != 1 || forkImages[0] != strings.TrimSpace(paths[0][1]) {
		t.Fatalf("the fork's images are %v (%v), want only the first %s", forkImages, err, paths[0][1])
	}

	large, err := Large(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	lrecs, err := readLog(ctx, root, large)
	if err != nil {
		t.Fatal(err)
	}
	spilled = 0
	for _, r := range lrecs {
		if strings.Contains(r.Payload, `"spill":`) {
			spilled++
		}
	}
	if len(lrecs) != LargeEvents || spilled != 1 {
		t.Fatalf("large wrote %d events with %d spilled results, want %d and 1", len(lrecs), spilled, LargeEvents)
	}

	if err := Delete(ctx, root, fm[1]); err != nil {
		t.Fatalf("deleting the fork: %v", err)
	}
	if _, err := readLog(ctx, root, fm[1]); err == nil {
		t.Fatal("the deleted fork is still readable")
	}
}

// E2E-G2-08: delete-begin returns after the first committed chunk, kill ends the
// worker, and the next open of the store finishes the tombstoned deletion.
func TestInterruptedChunkedDeleteFinishesOnReopen(t *testing.T) {
	drv := dshbin.Program(t, driverPkg, "testhook", "e2e")
	ctx := t.Context()
	root := newHome(t)
	large, err := Large(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	out := runDriver(t, ExitOK, drv, "delete-begin", "--home", root, "--session", large)
	if !regexp.MustCompile(`(?m)^chunk=1\s*$`).MatchString(out) {
		t.Fatalf("delete-begin printed %q, want chunk=1", out)
	}
	wm := regexp.MustCompile(`(?m)^worker=(\d+)\s*$`).FindStringSubmatch(out)
	if wm == nil {
		t.Fatalf("delete-begin printed no worker=<pid>: %q", out)
	}
	wait, cancel := context.WithTimeout(ctx, stepWithin)
	defer cancel()
	first := progressOf(t, root, large)
	// The worker keeps deleting after delete-begin returns: its progress moves.
	untilProgress(wait, t, root, large, func(p Progress) bool { return p.Deleted > first.Deleted })
	kout := runDriver(t, ExitOK, drv, "kill", "--home", root, "--proc", "host")
	if !strings.Contains(kout, "worker="+wm[1]) {
		t.Fatalf("kill did not kill worker %s: %q", wm[1], kout)
	}
	pid, _ := strconv.Atoi(wm[1])
	procwait.Until(wait, t, func() bool { return subprocesstest.Exited(pid) })
	if _, err := os.Stat(progressPath(root, large)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the killed worker's record remains: %v", err)
	}
	// The session is tombstoned at the first chunk: a later delete finds no
	// session; the store's next open (below) finishes the deletion.
	if dout := runDriver(t, ExitRefused, drv, "delete", "--home", root, "--session", large); !strings.Contains(dout, "session/not-found") {
		t.Fatalf("delete after the interrupted deletion printed %q, want session/not-found", dout)
	}
	var rep struct {
		deleting []string
		clean    bool
		err      error
	}
	procwait.Until(wait, t, func() bool {
		s, err := openStore(ctx, root)
		if err != nil {
			rep.err = err
			return false
		}
		defer s.Close(context.Background())
		r, err := s.Check(ctx)
		rep.deleting, rep.clean, rep.err = r.Deleting, r.Clean(), err
		return err == nil && len(r.Deleting) == 0
	})
	if !rep.clean {
		t.Fatal("the store check reports damage after the interrupted deletion finished")
	}
	if _, err := readLog(ctx, root, large); err == nil {
		t.Fatal("the deleted large session is still readable")
	}
	if sp := files(t, filepath.Join(home.New(root).Spill(), spill.OwnerDir(large))); len(sp) != 0 {
		t.Fatalf("spill files of the deleted session remain: %v", sp)
	}
}

// E2E-G2-05 and E2E-G2-06: the session verbs against a real dsh --profile sdk on
// a keyless replay route, and the store verbs' ownership refusal.
func TestServeDrivesARealDshAndRefusesAHeldDelete(t *testing.T) {
	dsh := dshbin.Path(t, "testhook")
	drv := dshbin.Program(t, driverPkg, "testhook", "e2e")
	root := newHome(t)
	// The attachment store lets create --image carry a picture (DH-E-STORAGE-2).
	attach := filepath.Join(t.TempDir(), "attach.yml")
	if err := os.WriteFile(attach, []byte("- insert:\n    - id: attach\n      name: storage.attachments\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	serve := launcher.Spawn(t, launcher.Program{Argv: []string{drv, "serve", "--home", root, "--proc", "p1", "--bin", dsh, "--replay", "8", "--layer", attach}})
	var st State
	wait, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	procwait.Until(wait, t, func() bool {
		var err error
		st, err = ReadState(root, "p1")
		return err == nil
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("serve stderr:\n%s", serve.Stderr.String())
		}
		runDriver(t, ExitOK, drv, "kill", "--home", root, "--proc", "p1")
		if !serve.Await(30 * time.Second) {
			t.Errorf("serve did not exit within 30s of kill; stderr:\n%s", serve.Stderr.String())
		}
	})
	if rel, err := filepath.Rel(root, StatePath(root, "p1")); err != nil || !strings.HasPrefix(rel, "..") {
		t.Errorf("the state file %s is inside the home %s", StatePath(root, "p1"), root)
	}
	if st.Proc != "p1" || st.DriverPid == 0 || st.DshPid == 0 || st.Token == "" || st.Home != root || st.StartedAt.IsZero() || !strings.HasPrefix(st.Addr, "127.0.0.1:") {
		t.Fatalf("state file %+v", st)
	}

	verb := func(code int, args ...string) string {
		t.Helper()
		return runDriver(t, code, drv, append(args, "--home", root, "--proc", "p1")...)
	}
	if out := verb(ExitOK, "pid"); !strings.Contains(out, "pid="+strconv.Itoa(st.DshPid)) {
		t.Fatalf("pid printed %q, want pid=%d", out, st.DshPid)
	}
	out := verb(ExitOK, "create", "--text", "first prompt")
	sm := regexp.MustCompile(`(?m)^session=(\S+)\s*$`).FindStringSubmatch(out)
	if sm == nil {
		t.Fatalf("create printed %q, want session=<id>", out)
	}
	id := sm[1]
	if _, err := sendTo(t.Context(), st, "wrong-token", Call{Verb: "pid"}); err == nil {
		t.Fatal("a call with a wrong token was served")
	} else if rf := new(Refusal); !errors.As(err, &rf) || rf.Code != "driver/token" {
		t.Fatalf("a wrong token was refused with %v, want driver/token", err)
	}
	verb(ExitOK, "resume", "--session", id)
	if out := verb(ExitOK, "begin", "--session", id); !strings.Contains(out, "turn-start-seq=") {
		t.Fatalf("begin printed %q", out)
	}
	verb(ExitOK, "prompt", "--session", id, "--text", "queued prompt")

	// E2E-G2-06: a session the host holds is refused; released, it is deleted.
	if out := runDriver(t, ExitRefused, drv, "delete", "--home", root, "--session", id); !strings.Contains(out, "session/owned") {
		t.Fatalf("delete of a held session printed %q, want session/owned", out)
	}
	if _, err := readLog(t.Context(), root, id); err != nil {
		t.Fatalf("the refused delete changed the session: %v", err)
	}
	verb(ExitOK, "close", "--session", id)
	if serve.Await(0) {
		t.Fatal("serve exited after close; it serves until its child exits")
	}
	// requests prints the bodies the route captured, in the order sent.
	reqs := strings.Split(strings.TrimSpace(verb(ExitOK, "requests", "--session", id)), "\n")
	caps, err := os.ReadDir(requestsDir(root, "p1"))
	if err != nil || len(caps) != len(reqs) || len(reqs) < 2 {
		t.Fatalf("requests printed %d lines, the capture holds %d files (%v)", len(reqs), len(caps), err)
	}
	for i, c := range caps {
		data, err := os.ReadFile(filepath.Join(requestsDir(root, "p1"), c.Name()))
		var want bytes.Buffer
		if err != nil || json.Compact(&want, data) != nil || reqs[i] != want.String() {
			t.Fatalf("request %d is not the capture %s (%v):\n%s", i, c.Name(), err, reqs[i])
		}
	}
	firstAt := slices.IndexFunc(reqs, func(r string) bool { return strings.Contains(r, "first prompt") })
	queuedAt := slices.IndexFunc(reqs, func(r string) bool { return strings.Contains(r, "queued prompt") })
	if firstAt < 0 || queuedAt <= firstAt || strings.Contains(reqs[firstAt], "queued prompt") {
		t.Fatalf("the first request carrying the queued prompt (%d) does not follow the first prompt's (%d):\n%s", queuedAt, firstAt, strings.Join(reqs, "\n"))
	}
	runDriver(t, ExitRefused, drv, "requests", "--home", root, "--proc", "nocapture", "--session", id)
	runDriver(t, ExitOK, drv, "delete", "--home", root, "--session", id)
	if _, err := readLog(t.Context(), root, id); err == nil {
		t.Fatal("the released session survived its delete")
	}

	// DH-E-STORAGE-2's ATTACH: create --image carries the file inline, stored once.
	png := filepath.Join(t.TempDir(), "attach.png")
	if err := os.WriteFile(png, pngPixel(7), 0o600); err != nil {
		t.Fatal(err)
	}
	aout := verb(ExitOK, "create", "--image", png, "--text", "describe the image")
	aid := regexp.MustCompile(`(?m)^session=(\S+)\s*$`).FindStringSubmatch(aout)
	if aid == nil {
		t.Fatalf("create --image printed %q", aout)
	}
	verb(ExitOK, "close", "--session", aid[1])
	im := regexp.MustCompile(`(?m)^image=(.+?)\s*$`).FindAllStringSubmatch(runDriver(t, ExitOK, drv, "images", "--home", root, "--session", aid[1]), -1)
	if len(im) != 1 {
		t.Fatalf("images of the attached session = %q, want one", im)
	}
	if got, err := os.ReadFile(im[0][1]); err != nil || !bytes.Equal(got, pngPixel(7)) {
		t.Fatalf("the stored image %s is not the attached file (%v)", im[0][1], err)
	}
	if out := runDriver(t, ExitUsage, drv, "create", "--home", root, "--proc", "p1", "--image", filepath.Join(root, "absent.png")); !strings.Contains(out, "--image") {
		t.Fatalf("create with a missing --image printed %q", out)
	}

	// E2E-G2-07 through the host: create --seed runs a turn, releases the
	// session and seeds it, so images lists the two seeded objects.
	sout := verb(ExitOK, "create", "--seed", "--text", "seeded prompt")
	sid := regexp.MustCompile(`(?m)^session=(\S+)\s*$`).FindStringSubmatch(sout)
	if sid == nil {
		t.Fatalf("create --seed printed %q", sout)
	}
	if iout := runDriver(t, ExitOK, drv, "images", "--home", root, "--session", sid[1]); strings.Count(iout, "image=") != 2 {
		t.Fatalf("images of the seeded session printed %q, want two image= lines", iout)
	}
	// STORE-6 never resumes a seeded session; it deletes it with no host holding it.
	runDriver(t, ExitOK, drv, "delete", "--home", root, "--session", sid[1])
	if _, err := readLog(t.Context(), root, sid[1]); err == nil {
		t.Fatal("the seeded session survived its delete")
	}
}

// runDriver runs the built driver once and checks its exit status.
func runDriver(t *testing.T, code int, drv string, args ...string) string {
	t.Helper()
	h, err := launcher.Run(t, stepWithin, launcher.Program{Argv: append([]string{drv}, args...)})
	out := h.Stdout.String() + h.Stderr.String()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	if got := h.Process.ExitCode(); got != code {
		t.Fatalf("%v: exit %d, want %d\n%s", args, got, code, out)
	}
	return out
}

// progressOf reads the delete worker's progress record of id; absent or
// unreadable is the zero Progress.
func progressOf(t *testing.T, root, id string) Progress {
	t.Helper()
	var p Progress
	data, err := readRecord(progressPath(root, id))
	if err == nil {
		_ = json.Unmarshal(data, &p)
	}
	return p
}

// untilProgress waits until fact holds of the delete worker's progress of id
// and fails, naming the last progress read and the worker's log, if it does
// not: a worker that stopped writing progress says why there.
func untilProgress(ctx context.Context, t *testing.T, root, id string, fact func(Progress) bool) {
	t.Helper()
	var last Progress
	if err := procwait.Poll(ctx, func() bool { last = progressOf(t, root, id); return fact(last) }); err != nil {
		log, lerr := os.ReadFile(filepath.Join(StateDir(root), "delete-"+id+".log"))
		t.Fatalf("delete worker progress of %s: %v; last %+v; worker log (%v):\n%s", id, err, last, lerr, log)
	}
}

// Kill is idempotent only where it is confirmed: a record of a pid with no
// process is removed, an unreadable record is an error and is kept.
func TestKillRemovesADeadWorkersRecordAndKeepsAnUnreadableOne(t *testing.T) {
	root := newHome(t)
	h, err := launcher.Run(t, stepWithin, launcher.Program{Argv: []string{dshbin.Program(t, driverPkg, "testhook", "e2e")}})
	if err != nil {
		t.Fatal(err)
	}
	dead := h.Process.Pid()
	if !subprocesstest.Exited(dead) {
		t.Fatalf("pid %d still runs after its exit", dead)
	}
	if err := home.EnsurePrivateDir(StateDir(root)); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(progressPath(root, "gone"), Progress{Session: "gone", Pid: dead}); err != nil {
		t.Fatal(err)
	}
	lines, err := Kill(root, "host")
	if err != nil || strings.Contains(strings.Join(lines, " "), "worker=") {
		t.Fatalf("kill of a dead worker's record: %v %v", lines, err)
	}
	if _, err := os.Stat(progressPath(root, "gone")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the dead worker's record remains: %v", err)
	}
	if err := os.WriteFile(progressPath(root, "torn"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := Main([]string{"kill", "--home", root, "--proc", "host"}, &out, &out); code == ExitOK {
		t.Fatalf("kill with an unreadable worker record exited 0: %s", out.String())
	}
	if _, err := os.Stat(progressPath(root, "torn")); err != nil {
		t.Fatalf("the unreadable record was removed: %v", err)
	}
}

// committedTemplates decodes the committed guarded-dh-s-16.env (the grammar is
// inputs.Load's; tools/harness-gate tests it, this module only reads it).
func committedTemplates(t *testing.T) (map[string]string, string) {
	t.Helper()
	mod, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(mod, "..", "..", "tools", "harness-gate", "inputs")
	data, err := os.ReadFile(filepath.Join(dir, "guarded-dh-s-16.env"))
	if err != nil {
		t.Fatal(err)
	}
	tm := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^(DSH_SCENARIO_\w+)='([^']*)'\r?$`).FindAllStringSubmatch(string(data), -1) {
		tm[m[1]] = m[2]
	}
	return tm, dir
}

// shellArgv runs line through the platform shell as the scenarios do
// (realenv_test.go shellArgv): sh -c, or cmd /d /c on a batch file holding it.
func shellArgv(t *testing.T, line string, env subprocess.Env) []string {
	t.Helper()
	argv := []string{"sh", "-c", line}
	if runtime.GOOS == "windows" {
		bat := filepath.Join(t.TempDir(), "line.cmd")
		if err := os.WriteFile(bat, []byte("@echo off\r\n"+line+"\r\n@exit /b %errorlevel%\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		argv = []string{"cmd", "/d", "/c", bat}
	}
	sh, err := subprocess.Lookup(argv[0], env)
	if err != nil {
		t.Fatal(err)
	}
	argv[0] = sh
	return argv
}

var placeholder = regexp.MustCompile(`\{[a-z]+\}`)

// E2E-G2-09c: every STORE template of the committed inputs file, its
// placeholders expanded the way the scenarios expand them ({home} with a space
// and shell metacharacters), runs through the platform shell with the driver
// directory first on PATH, finds the driver by name and exits 0 with its
// documented lines. STORE2_START, which needs claude, runs in the next test over a stand-in.
func TestCommittedTemplatesRunThroughTheHostShell(t *testing.T) {
	dsh := dshbin.Path(t, "testhook")
	drv := dshbin.Program(t, driverPkg, "testhook", "e2e")
	root := filepath.Join(t.TempDir(), "a home & (x)")
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	tm, _ := committedTemplates(t)
	env := []string{"PATH=" + filepath.Dir(drv) + string(os.PathListSeparator) + os.Getenv("PATH"), "DSH_BIN=" + dsh}
	shellEnv := subprocess.Env(os.Environ())
	ran := map[string]bool{}
	expand := func(name string, vars map[string]string) string {
		t.Helper()
		v, ok := tm[name]
		if !ok {
			t.Fatalf("%s is not in guarded-dh-s-16.env", name)
		}
		ran[name] = true
		vars["home"] = root
		for k, x := range vars {
			v = strings.ReplaceAll(v, "{"+k+"}", x)
		}
		if p := placeholder.FindString(v); p != "" {
			t.Fatalf("%s leaves %s unexpanded: %s", name, p, v)
		}
		return v
	}
	step := func(name string, vars map[string]string, want string) string {
		t.Helper()
		line := expand(name, vars)
		h, err := launcher.Run(t, stepWithin, launcher.Program{Argv: shellArgv(t, line, shellEnv), Env: env})
		out := h.Stdout.String() + h.Stderr.String()
		if err != nil || h.Process.ExitCode() != ExitOK {
			t.Fatalf("%s: %s: %v exit %d\n%s", name, line, err, h.Process.ExitCode(), out)
		}
		if !regexp.MustCompile(`(?m)^` + want).MatchString(out) {
			t.Fatalf("%s printed %q, want a line %s", name, out, want)
		}
		return out
	}
	session := func(name, out string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^session=(\S+)\s*$`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("%s printed %q, want session=<id>", name, out)
		}
		return m[1]
	}
	serve := func(name, proc string) *launcher.Host {
		t.Helper()
		h := launcher.Spawn(t, launcher.Program{Argv: shellArgv(t, expand(name, map[string]string{"proc": proc}), shellEnv), Env: env})
		wait, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		procwait.Until(wait, t, func() bool {
			_, err := ReadState(root, proc)
			return err == nil
		})
		return h
	}
	stopped := func(h *launcher.Host) {
		t.Helper()
		if !h.Await(30 * time.Second) {
			t.Fatalf("serve did not exit within 30s of the kill template; stderr:\n%s", h.Stderr.String())
		}
	}

	// STORE-1 on proc a.
	a := serve("DSH_SCENARIO_STORE1_START", "a")
	p := map[string]string{"proc": "a"}
	step("DSH_SCENARIO_STORE1_PID", p, `pid=\d+`)
	id := session("create", step("DSH_SCENARIO_STORE1_CREATE", p, `session=`))
	step("DSH_SCENARIO_STORE1_RESUME", map[string]string{"proc": "a", "session": id}, `session=`)
	step("DSH_SCENARIO_STORE1_BEGIN", map[string]string{"proc": "a", "session": id}, `session=`)
	step("DSH_SCENARIO_STORE1_KILL", p, `killed=\d+`)
	stopped(a)

	// STORE-6 and STORE-2 on proc host.
	host := serve("DSH_SCENARIO_STORE6_START", "host")
	seeded := session("create", step("DSH_SCENARIO_STORE6_CREATE", map[string]string{}, `session=`))
	if out := step("DSH_SCENARIO_STORE6_IMAGES", map[string]string{"session": seeded}, `image=`); strings.Count(out, "image=") != 2 {
		t.Fatalf("images printed %q, want two image= lines", out)
	}
	step("DSH_SCENARIO_STORE6_FORK", map[string]string{"session": seeded}, `session=`)
	large := session("large", step("DSH_SCENARIO_STORE6_LARGE", map[string]string{}, `session=`))
	step("DSH_SCENARIO_STORE6_DELETE", map[string]string{"session": large}, `deleted=`)
	prompted := session("prompt", step("DSH_SCENARIO_STORE2_PROMPT", map[string]string{"session": "",
		"prompt": "Run exactly this shell command and nothing else: sleep 60 && echo done > late.txt"}, `session=`))
	step("DSH_SCENARIO_STORE2_PROMPT", map[string]string{"session": prompted, "prompt": "and again"}, `session=`)
	reqs := step("DSH_SCENARIO_STORE2_REQUEST", map[string]string{"session": prompted}, `\{`)
	for _, line := range strings.Split(strings.TrimSpace(reqs), "\n") {
		if !json.Valid([]byte(strings.TrimSpace(line))) {
			t.Fatalf("requests printed a line that is no JSON document: %q", line)
		}
	}
	big := session("large", step("DSH_SCENARIO_STORE6_LARGE", map[string]string{}, `session=`))
	step("DSH_SCENARIO_STORE6_DELETE_BEGIN", map[string]string{"session": big}, `chunk=1`)
	step("DSH_SCENARIO_STORE6_KILL", map[string]string{}, `killed=\d+`)
	stopped(host)

	// STORE-2's restart: resume on a new host, kill it, delete with none running.
	host = serve("DSH_SCENARIO_STORE6_START", "host")
	step("DSH_SCENARIO_STORE2_RESUME", map[string]string{"session": prompted}, `session=`)
	step("DSH_SCENARIO_STORE2_KILL", map[string]string{}, `killed=\d+`)
	stopped(host)
	step("DSH_SCENARIO_STORE2_DELETE", map[string]string{"session": prompted}, `deleted=`)

	for name := range tm {
		if strings.HasPrefix(name, "DSH_SCENARIO_STORE") && name != "DSH_SCENARIO_STORE2_START" && !ran[name] {
			t.Errorf("%s was not run", name)
		}
	}
}

// E2E-G2-09d, DH-E-STORE-2's request capture: the committed STORE2 templates
// start the claude-code route with the driver's recording proxy as its client,
// over a sign-in-free stand-in installed as claude on PATH. REQUEST lists each
// session's requests alone, in the order sent, across a kill, restart and
// resume, and each is what the client itself received (the stand-in's record).
func TestStore2TemplatesCaptureEachSessionsClaudeRequestsAcrossARestart(t *testing.T) {
	dsh := dshbin.Path(t, "testhook")
	drv := dshbin.Program(t, driverPkg, "testhook", "e2e")
	standin := dshbin.Program(t, "./internal/testkit/claudestandin/cmd/claude-standin", "e2e")
	mod, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	bin, record := t.TempDir(), t.TempDir()
	data, err := os.ReadFile(standin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"+filepath.Ext(standin)), data, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, ws := filepath.Join(dir, "home"), filepath.Join(dir, "workspace")
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	tm, _ := committedTemplates(t)
	sep := string(os.PathListSeparator)
	env := []string{"PATH=" + bin + sep + filepath.Dir(drv) + sep + os.Getenv("PATH"), "DSH_BIN=" + dsh,
		"STANDIN_FIXTURE=" + filepath.Join(mod, "internal", "llm", "provider", "claudecode", "testdata", "text.jsonl"),
		"STANDIN_RECORD=" + record}
	shellEnv := subprocess.Env(os.Environ())
	line := func(name, session, prompt string) []string {
		t.Helper()
		v := tm[name]
		for k, x := range map[string]string{"home": root, "workspace": ws, "session": session, "prompt": prompt, "route": "claude-code", "model": "sonnet"} {
			v = strings.ReplaceAll(v, "{"+k+"}", x)
		}
		if v == "" || placeholder.MatchString(v) {
			t.Fatalf("%s expands to %q", name, v)
		}
		return shellArgv(t, v, shellEnv)
	}
	step := func(name, session, prompt string) string {
		t.Helper()
		h, err := launcher.Run(t, stepWithin, launcher.Program{Argv: line(name, session, prompt), Env: env})
		out := h.Stdout.String() + h.Stderr.String()
		if err != nil || h.Process.ExitCode() != ExitOK {
			t.Fatalf("%s: %v exit %d\n%s", name, err, h.Process.ExitCode(), out)
		}
		return out
	}
	var host *launcher.Host
	start := func() {
		t.Helper()
		_ = os.Remove(StatePath(root, "host"))
		host = launcher.Spawn(t, launcher.Program{Argv: line("DSH_SCENARIO_STORE2_START", "", ""), Env: env})
		wait, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		procwait.Until(wait, t, func() bool { _, err := ReadState(root, "host"); return err == nil })
	}
	kill := func() {
		t.Helper()
		step("DSH_SCENARIO_STORE2_KILL", "", "")
		if !host.Await(30 * time.Second) {
			t.Fatalf("the host did not exit after the kill; stderr:\n%s", host.Stderr.String())
		}
	}
	t.Cleanup(func() {
		if t.Failed() && host != nil {
			t.Logf("serve stderr:\n%s", host.Stderr.String())
		}
	})
	// requests waits for session's n-th request (the host's state: polled).
	requests := func(session string, n int) []ClaudeRequest {
		t.Helper()
		var lines []string
		wait, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		if err := procwait.Poll(wait, func() bool {
			lines = nonEmpty(step("DSH_SCENARIO_STORE2_REQUEST", session, ""))
			return len(lines) >= n
		}); err != nil {
			var types []string
			recs, lerr := readLog(t.Context(), root, session)
			for _, r := range recs {
				types = append(types, r.Type+" "+r.Payload)
			}
			t.Fatalf("%s: %d of %d requests: %v\nlog %v (%v)\ncaptures %v", session, len(lines), n, err, types, lerr, files(t, claudeRequestsDir(root, "host")))
		}
		out := make([]ClaudeRequest, len(lines))
		for i, l := range lines {
			if err := json.Unmarshal([]byte(l), &out[i]); err != nil || out[i].SessionID == "" {
				t.Fatalf("request line %d of %s is no ClaudeRequest (%v): %s", i, session, err, l)
			}
		}
		if len(out) != n {
			t.Fatalf("%s has %d requests, want %d", session, len(out), n)
		}
		return out
	}
	// seen checks r is the run the stand-in last received.
	seen := func(r ClaudeRequest) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(record, "seen.json"))
		var s struct {
			Args  []string
			Stdin string
		}
		if err != nil || json.Unmarshal(raw, &s) != nil || !slices.Equal(s.Args, r.Args) || s.Stdin != r.Stdin {
			t.Fatalf("the capture is not what the client received (%v):\ncaptured %q %q\nreceived %s", err, r.Args, r.Stdin, raw)
		}
	}
	sessionOf := func(out string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^session=(\S+)\s*$`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("prompt printed %q, want session=<id>", out)
		}
		return m[1]
	}

	start()
	a := sessionOf(step("DSH_SCENARIO_STORE2_PROMPT", "", "alpha one"))
	a1 := requests(a, 1)[0]
	b := sessionOf(step("DSH_SCENARIO_STORE2_PROMPT", "", "beta one"))
	b1 := requests(b, 1)[0]
	seen(b1)
	if !strings.Contains(a1.Stdin, "alpha one") || strings.Contains(a1.Stdin, "beta one") || !strings.Contains(b1.Stdin, "beta one") || strings.Contains(b1.Stdin, "alpha one") {
		t.Fatalf("a request carries the other session's prompt:\n%s: %q\n%s: %q", a, a1.Stdin, b, b1.Stdin)
	}
	if a1.Files[claudecode.SystemFile] == "" {
		t.Errorf("the capture lacks the attempt's system prompt file: %v", a1.Files)
	}
	kill()

	start()
	step("DSH_SCENARIO_STORE2_RESUME", a, "")
	step("DSH_SCENARIO_STORE2_PROMPT", a, "alpha two")
	ra := requests(a, 2)
	seen(ra[1])
	if ra[0].SessionID != a1.SessionID || ra[1].SessionID == a1.SessionID || !strings.Contains(ra[1].Stdin, "alpha one") || !strings.Contains(ra[1].Stdin, "alpha two") {
		t.Fatalf("the resumed session's second request does not follow its first:\n%q\n%q", ra[0].Stdin, ra[1].Stdin)
	}
	if rb := requests(b, 1); rb[0].SessionID != b1.SessionID {
		t.Fatalf("%s's requests changed after %s resumed: %v", b, a, rb)
	}
	all := nonEmpty(runDriver(t, ExitOK, drv, "requests", "--home", root, "--proc", "host"))
	var order []string
	for _, l := range all {
		order = append(order, claudeSessionOf(l))
	}
	if want := []string{a1.SessionID, b1.SessionID, ra[1].SessionID}; !slices.Equal(order, want) {
		t.Fatalf("the proc's requests are in the order %v, want %v", order, want)
	}
	kill()
}

// nonEmpty are out's lines that hold more than space.
func nonEmpty(out string) []string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// DH-E-FS-3's editor: the committed script, installed on PATH beside the driver
// as the guarded build installs it, saves the file until stop exists and logs
// each save as "<start> <end> <sha256>" of what it read, writing that back.
func TestCommittedEditorScriptSavesUntilStopped(t *testing.T) {
	drv := dshbin.Program(t, driverPkg, "testhook", "e2e")
	tm, dir := committedTemplates(t)
	name := tm["DSH_SCENARIO_FS3_EDITOR"]
	script := name
	if runtime.GOOS == "windows" {
		script += ".cmd"
	}
	data, err := os.ReadFile(filepath.Join(dir, script))
	if err != nil {
		t.Fatalf("DSH_SCENARIO_FS3_EDITOR=%q names no committed script: %v", name, err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, script), data, 0o755); err != nil {
		t.Fatal(err)
	}
	path := "PATH=" + bin + string(os.PathListSeparator) + filepath.Dir(drv) + string(os.PathListSeparator) + os.Getenv("PATH")
	prog, err := subprocess.LookupProgram(name, subprocess.Env([]string{path}))
	if err != nil {
		t.Fatal(err)
	}
	// The scenario starts the editor by name (exec.Command); Windows runs the
	// .cmd it resolves to through cmd.exe, as here.
	argv := []string{prog.Path}
	if prog.Batch {
		cmd, err := subprocess.Lookup("cmd", subprocess.Env(os.Environ()))
		if err != nil {
			t.Fatal(err)
		}
		argv = []string{cmd, "/d", "/c", prog.Path}
	}
	work := filepath.Join(t.TempDir(), "editor work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	file, logPath, stop := filepath.Join(work, "f.txt"), filepath.Join(work, "saves.log"), filepath.Join(work, "stop")
	const content = "anchor\nline two\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	h := launcher.Spawn(t, launcher.Program{Argv: append(argv, file, logPath, stop), Env: []string{path}})
	wait, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	procwait.Until(wait, t, func() bool {
		b, _ := os.ReadFile(logPath)
		return bytes.Count(b, []byte("\n")) >= 5
	})
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !h.Await(30*time.Second) || h.Process.ExitCode() != ExitOK {
		t.Fatalf("the editor did not exit 0 after stop: %d\n%s", h.Process.ExitCode(), h.Stderr.String())
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != hex.EncodeToString(sum[:]) {
			t.Fatalf("log line %q: want <start> <end> <sha256 of the file>", line)
		}
		start, err1 := time.Parse(time.RFC3339Nano, f[0])
		end, err2 := time.Parse(time.RFC3339Nano, f[1])
		if err1 != nil || err2 != nil || end.Before(start) {
			t.Fatalf("log line %q: times %v %v", line, err1, err2)
		}
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != content {
		t.Fatalf("the saves changed the file: %q %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(work, ".*")); len(left) != 0 {
		t.Errorf("the editor left %v", left)
	}
}

// setContention sets Contention for one test.
func setContention(t *testing.T, d time.Duration) {
	t.Helper()
	was := Contention
	Contention = d
	t.Cleanup(func() { Contention = was })
}

// A save the platform refuses for good is returned at once, not swallowed:
// on POSIX a directory that refuses the rename (EACCES, never contended); on
// Windows a read-only file (access denied, which contention also reports) is
// returned once Contention of consecutive refusals has passed. Nothing is
// logged for a save that did not land.
func TestEditReturnsARenameThePlatformRefuses(t *testing.T) {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		t.Skip("root renames in a read-only directory")
	}
	setContention(t, 200*time.Millisecond)
	work := t.TempDir()
	file, logPath, stop := filepath.Join(work, "f.txt"), filepath.Join(t.TempDir(), "saves.log"), filepath.Join(work, "stop")
	if err := os.WriteFile(file, []byte("anchor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if err := os.Chmod(file, 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(file, 0o600) })
	} else {
		// The temporary file already exists, so only the rename needs the
		// directory's write permission.
		if err := os.WriteFile(filepath.Join(work, ".f.txt.fs3-edit"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(work, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(work, 0o700) })
	}
	done := make(chan error, 1)
	go func() { done <- Edit(file, logPath, stop) }()
	wait, cancel := context.WithTimeout(t.Context(), stepWithin)
	defer cancel()
	var err error
	select {
	case err = <-done:
	case <-wait.Done():
		t.Fatal("Edit kept saving a file whose rename the platform refuses")
	}
	if err == nil || !strings.Contains(err.Error(), "saving "+file) {
		t.Fatalf("Edit = %v, want the refused save of %s", err, file)
	}
	if contended(errors.Unwrap(err)) != (runtime.GOOS == "windows") || (runtime.GOOS != "windows") == strings.Contains(err.Error(), "refused for over") {
		t.Errorf("Edit = %v: on %s the refusal is classified wrongly", err, runtime.GOOS)
	}
	if b, _ := os.ReadFile(logPath); len(b) != 0 {
		t.Errorf("a refused save was logged: %q", b)
	}
}

// writeJSON's rename over a record a reader holds open (on Windows, refused
// with a contention error while the reader has it) is retried until the
// reader lets go, so a delete worker's progress never freezes on a racing
// reader; the new record is whole.
func TestWriteJSONRetriesARenameARacingReaderHolds(t *testing.T) {
	setContention(t, stepWithin)
	path := progressPath(newHome(t), "s")
	if err := writeJSON(path, Progress{Session: "s", Pid: 1, Deleted: 1}); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- writeJSON(path, Progress{Session: "s", Pid: 1, Deleted: 2}) }()
	wait, cancel := context.WithTimeout(t.Context(), stepWithin)
	defer cancel()
	// Either the rename landed (POSIX) or it is being retried: its temporary
	// file waits beside the record.
	var finished error
	held := false
	procwait.Until(wait, t, func() bool {
		select {
		case finished = <-done:
			return true
		default:
		}
		tmps, _ := filepath.Glob(path + ".*.tmp")
		held = len(tmps) > 0
		return held
	})
	if runtime.GOOS == "windows" && !held {
		t.Errorf("the rename over a held record landed at once (%v): no contention was exercised", finished)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if held {
		select {
		case finished = <-done:
		case <-wait.Done():
			t.Fatal("writeJSON did not finish after the reader let go")
		}
	}
	if finished != nil {
		t.Fatalf("writeJSON over a held record: %v", finished)
	}
	data, err := readRecord(path)
	var p Progress
	if err != nil || json.Unmarshal(data, &p) != nil || p.Deleted != 2 {
		t.Fatalf("the record after the retried rename: %q %v", data, err)
	}
}

// INV-G3 (E2E-G2-11): the release dsh does not link the driver.
func TestReleaseDshDoesNotLinkTheDriver(t *testing.T) {
	mod, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	env := subprocess.Env(os.Environ())
	gobin, err := subprocess.Lookup("go", env)
	if err != nil {
		t.Fatal(err)
	}
	var out testkit.Buffer
	p, err := subprocess.Start(t.Context(), subprocess.Spec{
		Argv: []string{gobin, "list", "-deps", "-tags=", "./cmd/dsh"}, Dir: mod, Env: env,
		Stdout: &out, Stderr: &out, Launch: sandbox.Trusted("INV-G3: go list of the release dsh"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err != nil || p.ExitCode() != 0 {
		t.Fatalf("go list: %v exit %d\n%s", err, p.ExitCode(), out.String())
	}
	deps := out.String()
	if !strings.Contains(deps, "/internal/session/store") {
		t.Fatalf("go list printed no dsh dependencies:\n%s", deps)
	}
	if strings.Contains(deps, "testkit/scenariodriver") {
		t.Fatal("the release dsh links internal/testkit/scenariodriver (INV-G3)")
	}
}

// Cancelling serve ends it and its child even while the SDK stays connected.
func TestServeCancellationStopsTheChild(t *testing.T) {
	dsh := dshbin.Path(t, "testhook")
	root := newHome(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var st State
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, ServeOptions{Home: root, Proc: "c1", Bin: dsh, Replay: 1, Stderr: io.Discard, Ready: func(s State) { st = s; cancel() }})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(stepWithin):
		t.Fatal("serve did not return within 60s of its cancellation")
	}
	if st.DshPid == 0 || !subprocesstest.Exited(st.DshPid) {
		t.Fatalf("the dsh child %d outlived serve", st.DshPid)
	}
	if _, err := ReadState(root, "c1"); err == nil {
		t.Fatal("the state file outlived serve")
	}
}
