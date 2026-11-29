//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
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
	kout := runDriver(t, ExitOK, drv, "kill", "--home", root, "--proc", "host")
	if !strings.Contains(kout, "worker="+wm[1]) {
		t.Fatalf("kill did not kill worker %s: %q", wm[1], kout)
	}
	wait, cancel := context.WithTimeout(ctx, stepWithin)
	defer cancel()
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

	serve := launcher.Spawn(t, launcher.Program{Argv: []string{drv, "serve", "--home", root, "--proc", "p1", "--bin", dsh, "--replay", "8"}})
	var st State
	wait, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	procwait.Until(wait, t, func() bool {
		var err error
		st, err = ReadState(root, "p1")
		return err == nil
	})
	t.Cleanup(func() {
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
	reqs := runDriver(t, ExitOK, drv, "requests", "--home", root, "--session", id)
	if lines := strings.Count(strings.TrimSpace(reqs), "\n") + 1; lines < 3 || !strings.Contains(reqs, "first prompt") || !strings.Contains(reqs, "queued prompt") {
		recs, _ := readLog(t.Context(), root, id)
		var types []string
		for _, r := range recs {
			types = append(types, r.Type)
			if r.Type == "turn/end" {
				types = append(types, string(r.Payload))
			}
		}
		t.Fatalf("requests printed %d lines without both prompts (create printed %q; log %v):\n%s", lines, out, types, reqs)
	}
	runDriver(t, ExitOK, drv, "delete", "--home", root, "--session", id)
	if _, err := readLog(t.Context(), root, id); err == nil {
		t.Fatal("the released session survived its delete")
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
