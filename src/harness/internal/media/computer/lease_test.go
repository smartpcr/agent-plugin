package computer_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/fake"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	toolscore "github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// leaseChildEnv names the lease file TestHelperHoldLease holds, or with
// childHome before it the dsh home over which it mounts computer.service;
// unset, the helper is skipped.
const leaseChildEnv = "DSH_COMPUTER_LEASE_CHILD"

const childHome = "home:"

// TestHelperHoldLease is the child of the cross-process lease tests: it takes
// the desktop lease, reports "held" and holds it until the parent kills it.
func TestHelperHoldLease(t *testing.T) {
	path := os.Getenv(leaseChildEnv)
	if path == "" {
		t.Skip("the child of TestLeaseHoldsAcrossProcesses")
	}
	var s computer.Service
	if dir, ok := strings.CutPrefix(path, childHome); ok {
		s = mountComputer(t, dir)
	} else {
		seam, err := computer.New(computer.Options{LeaseFile: path})
		if err != nil {
			t.Fatal(err)
		}
		s = seam
	}
	if _, err := s.Register(provider()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.For(ctx, agent.Ref{Session: "child", Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	fmt.Println("held")
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
	}
	t.Fatal("the parent did not kill the child")
}

// holdInChild starts TestHelperHoldLease with leaseChildEnv set to v and
// returns once the child holds the lease; the child is killed at cleanup.
func holdInChild(t *testing.T, v string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLease$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), leaseChildEnv+"="+v)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close(); kill(cmd) })
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var log []string
	sc := bufio.NewScanner(out)
	for sc.Scan() && sc.Text() != "held" {
		log = append(log, sc.Text())
	}
	if sc.Text() != "held" {
		t.Fatalf("the child never held the lease:\n%s", strings.Join(log, "\n"))
	}
	return cmd
}

// A desktop lease held by another dsh process (here a child holding the lock
// file) is computer/busy naming that process, and so is one held by another
// seam of this process on the same file; killing the holder frees it, and a
// turn end releases the file for the next seam.
//
//dsh:test DH-T-MEDIA-15
func TestLeaseHoldsAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), computer.LeaseFileName)
	cmd := holdInChild(t, path)

	s, err := computer.New(computer.Options{LeaseFile: path})
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.Register(provider())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	_, err = s.For(ctx, one)
	if herr.Kind(err) != computer.ReasonBusy || !strings.Contains(err.Error(), fmt.Sprintf("another dsh process (pid %d, session child#1)", cmd.Process.Pid)) {
		t.Fatalf("For while another process holds the lease: %v", err)
	}
	if s.Status().LeaseHolder != "" {
		t.Fatalf("a refused lease is held: %+v", s.Status())
	}

	kill(cmd)
	if _, err := s.For(ctx, one); err != nil {
		t.Fatalf("For after the holder process died: %v", err)
	}
	other, _ := computer.New(computer.Options{LeaseFile: path})
	rel2, err := other.Register(provider())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rel2)
	if _, err := other.For(ctx, two); herr.Kind(err) != computer.ReasonBusy {
		t.Fatalf("another seam on the same file while one holds it: %v", err)
	}
	s.EndTurn(one.Session, 1)
	if _, err := other.For(ctx, two); err != nil {
		t.Fatalf("another seam after the holder's turn end: %v", err)
	}
}

// isolateRuntime points the user's runtime directory, as DesktopLeaseFile
// reads it, at a fresh directory (a child process inherits it), and returns it.
func isolateRuntime(t *testing.T) string {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("LOCALAPPDATA", dir)
	return dir
}

// mountComputer mounts computer.service, with the tool registry it needs, on a
// fresh root over the dsh home at dir.
func mountComputer(t *testing.T, dir string) computer.Service {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	return mountOn(t, root, dir)
}

func mountOn(t *testing.T, root *cordis.Context, dir string) computer.Service {
	t.Helper()
	layout := home.New(dir)
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		second(home.Key.Provide(root, layout)),
		second(htools.Key.Provide(root, toolscore.New(root, scope.NewTable(root)))),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(computer.Component, computer.Config{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	svc, err := computer.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// The desktop lease is the user's, not the dsh home's: its file is in the
// user's runtime directory, named for the display, and computer.service
// mounted over one home is computer/busy while a dsh process mounted over
// another home holds the lease.
//
//dsh:test DH-T-MEDIA-15
func TestDesktopLeaseIsTheUsers(t *testing.T) {
	rt := isolateRuntime(t)
	path, err := computer.DesktopLeaseFile()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(rt, "dsh", "run"); runtime.GOOS == "windows" && filepath.Dir(path) != want ||
		runtime.GOOS != "windows" && filepath.Dir(path) != rt {
		t.Fatalf("the lease file %s is not in the user's runtime directory %s", path, rt)
	}
	if runtime.GOOS != "windows" {
		t.Setenv("WAYLAND_DISPLAY", "wayland-9")
		if other, _ := computer.DesktopLeaseFile(); other == path {
			t.Fatalf("two displays share the lease file %s", path)
		}
	}

	cmd := holdInChild(t, childHome+t.TempDir())
	svc := mountComputer(t, t.TempDir())
	release, err := svc.Register(provider())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	_, err = svc.For(ctx, one)
	if herr.Kind(err) != computer.ReasonBusy || !strings.Contains(err.Error(), fmt.Sprintf("another dsh process (pid %d, session child#1)", cmd.Process.Pid)) {
		t.Fatalf("For while a dsh process over another home holds the lease: %v", err)
	}
}

// With no user runtime directory to put the lease file in, computer.service
// still loads but fails closed: the desktop is unavailable, saying why, rather
// than leased within this process only, where another dsh process could drive
// the same desktop.
func TestNoRuntimeDirectoryFailsClosed(t *testing.T) {
	for _, v := range []string{"XDG_RUNTIME_DIR", "XDG_CACHE_HOME", "HOME", "LOCALAPPDATA"} {
		t.Setenv(v, "")
	}
	if p, err := computer.DesktopLeaseFile(); err == nil {
		t.Fatalf("with no runtime, cache or home directory the lease file is %s", p)
	}
	svc := mountComputer(t, t.TempDir())
	release, err := svc.Register(provider())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if _, err := svc.For(ctx, one); herr.Kind(err) != computer.ReasonUnavailable || !strings.Contains(err.Error(), "desktop lease") {
		t.Fatalf("For without a lease file: %v", err)
	}
	if st := svc.Status(); st.State != computer.StateUnavailable || !strings.Contains(st.Reason, "desktop lease") || st.LeaseHolder != "" {
		t.Fatalf("Status without a lease file: %+v", st)
	}
}

// blocking is a provider whose Apps waits for proceed once it has entered.
type blocking struct {
	*fake.Provider
	entered, proceed chan struct{}
}

func (b *blocking) Apps(c context.Context) ([]computer.App, error) {
	b.entered <- struct{}{}
	<-b.proceed
	return b.Provider.Apps(c)
}

// The lease is the turn's that took it: a turn/end the committed feed delivers
// late, after a later turn of the session took the lease, releases nothing,
// and that later turn's turn/end does. A turn/end that arrives while a call of
// the holder runs releases the lease only when the call returns.
//
//dsh:test DH-T-MEDIA-15
func TestLateTurnEndKeepsTheLease(t *testing.T) {
	turn := 1
	s, err := computer.New(computer.Options{Turn: func(session.ID) int { return turn }})
	if err != nil {
		t.Fatal(err)
	}
	p := &blocking{Provider: provider(), entered: make(chan struct{}), proceed: make(chan struct{})}
	release, err := s.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if _, err := s.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	// Turn 1 has ended in the log; its turn/end is not delivered yet.
	turn = 2
	d, err := s.For(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	s.EndTurn(one.Session, 1)
	if h := s.Status().LeaseHolder; h != one.String() {
		t.Fatalf("turn 1's late turn/end released turn 2's lease: holder %q", h)
	}
	if _, err := s.For(ctx, two); herr.Kind(err) != computer.ReasonBusy {
		t.Fatalf("another session during turn 2: %v", err)
	}

	var once sync.Once
	proceed := func() { once.Do(func() { close(p.proceed) }) }
	done := make(chan struct{})
	var callErr error
	go func() { defer close(done); _, callErr = d.Apps(ctx) }()
	t.Cleanup(func() { proceed(); <-done })
	<-p.entered
	s.EndTurn(one.Session, 2)
	if h := s.Status().LeaseHolder; h != one.String() {
		t.Fatalf("turn 2's turn/end released the lease while its call ran: holder %q", h)
	}
	proceed()
	<-done
	if callErr != nil {
		t.Fatal(callErr)
	}
	if h := s.Status().LeaseHolder; h != "" {
		t.Fatalf("the lease is still held by %q after turn 2 ended and its call returned", h)
	}
	if _, err := s.For(ctx, two); err != nil {
		t.Fatalf("another session after turn 2 ended: %v", err)
	}
}

// kill kills cmd's process, if it still runs, and waits for it; a second call
// does nothing.
func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		cmd.Process.Kill() //nolint:errcheck // may be dead already
		cmd.Wait()         //nolint:errcheck // killed
		cmd.Process = nil
	}
}

// A provider whose Close fails keeps the slot, closing, with the failure in
// Status; no other provider registers over it; releasing again retries the
// Close and frees the slot once it succeeds. Every change is published.
func TestFailedCloseKeepsTheSlot(t *testing.T) {
	var seen []computer.Status
	s, err := computer.New(computer.Options{Publish: func(st computer.Status) { seen = append(seen, st) }})
	if err != nil {
		t.Fatal(err)
	}
	p := provider()
	p.CloseErrs = []error{errors.New("the server did not exit")}
	release, err := s.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.For(ctx, one); err != nil {
		t.Fatal(err)
	}
	release()
	st := s.Status()
	if p.Closed() != 1 || st.State != computer.StateUnavailable || st.Provider != "fake" ||
		!strings.Contains(st.Reason, "could not be closed: the server did not exit") {
		t.Fatalf("after a failed Close: closed %d, status %+v", p.Closed(), st)
	}
	if _, err := s.Register(provider()); err == nil || !strings.Contains(err.Error(), "could not be closed") {
		t.Fatalf("register over a provider that could not be closed: %v", err)
	}
	if _, err := s.For(ctx, one); herr.Kind(err) != computer.ReasonUnavailable {
		t.Fatalf("For while the provider could not be closed: %v", err)
	}
	release()
	if st := s.Status(); p.Closed() != 2 || st.Reason != computer.NoProvider || st.LeaseHolder != "" {
		t.Fatalf("after the retried Close: closed %d, status %+v", p.Closed(), st)
	}
	release()
	if p.Closed() != 2 {
		t.Fatalf("a release after a successful Close closed again: %d", p.Closed())
	}
	if _, err := s.Register(provider()); err != nil {
		t.Fatalf("register after the retried Close: %v", err)
	}
	var reasons []string
	for _, st := range seen {
		reasons = append(reasons, fmt.Sprintf("%s/%s/%s", st.State, st.LeaseHolder, st.Reason))
	}
	want := []string{
		"available//",
		"available/" + one.String() + "/",
		"unavailable/" + one.String() + `/the provider "fake" is closing`,
		"unavailable/" + one.String() + `/` + s0(p),
		"unavailable//" + computer.NoProvider,
		"available//",
	}
	if strings.Join(reasons, "\n") != strings.Join(want, "\n") {
		t.Fatalf("published:\n%s\nwant:\n%s", strings.Join(reasons, "\n"), strings.Join(want, "\n"))
	}
}

// s0 is the reason of p's slot while its Close has failed.
func s0(p *fake.Provider) string {
	return fmt.Sprintf("the provider %q could not be closed: the server did not exit; whether it still runs is uncertain, and releasing it again retries", p.Info().Name)
}

// computer.service as mounted: the lease file is in the user's runtime
// directory, the lease is the turn's that took it as the session log has it,
// so that turn's turn/end releases it (consecutive turns included) and an
// earlier turn's delivered late does not, the session's close releases it, and
// every change reaches computer.StatusChanged.
//
//dsh:test DH-T-MEDIA-15
func TestComponentReleasesTheLeaseAtTurnEnd(t *testing.T) {
	isolateRuntime(t)
	bg := context.Background()
	h, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	ss := session.NewService(root, h, session.Config{})
	if _, err := session.Key.Provide(root, ss); err != nil {
		t.Fatal(err)
	}
	statuses := make(chan computer.Status, 64)
	if _, err := computer.StatusChanged.On(root, func(_ *cordis.Context, st computer.Status) error {
		statuses <- st
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	svc := mountOn(t, root, t.TempDir())
	path, err := computer.DesktopLeaseFile()
	if err != nil {
		t.Fatal(err)
	}
	release, err := svc.Register(provider())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	waitFor := func(what string, ok func(computer.Status) bool) {
		t.Helper()
		timeout := time.After(time.Minute)
		for {
			select {
			case st := <-statuses:
				if ok(st) {
					return
				}
			case <-timeout:
				t.Fatalf("computer.StatusChanged never reported %s", what)
			}
		}
	}
	waitFor("the registration", func(st computer.Status) bool { return st.State == computer.StateAvailable && st.Provider == "fake" })

	hd, err := ss.Create(bg, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hd.Close(bg) })
	s, _ := ss.Get(hd.ID())
	ref := agent.Ref{Session: hd.ID(), Incarnation: 1}
	seam := svc.(*computer.Seam)
	for turn := 1; turn <= 2; turn++ {
		if _, err := s.Append(bg, must(event.TurnStartType.Draft(event.TurnStart{Turn: turn}))); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if _, err := svc.For(bg, ref); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the lease file is not in the user's runtime directory: %v", err)
		}
		waitFor("the lease taken", func(st computer.Status) bool { return st.LeaseHolder == ref.String() })
		// The previous turn's turn/end, as the committed feed may deliver it late.
		seam.EndTurn(hd.ID(), turn-1)
		if h := svc.Status().LeaseHolder; h != ref.String() {
			t.Fatalf("turn %d: turn %d's late turn/end released the lease: holder %q", turn, turn-1, h)
		}
		end := event.TurnEnd{Turn: turn, Reason: event.Reason{Kind: event.ReasonCompleted}}
		if _, err := s.Append(bg, must(event.TurnEndType.Draft(end))); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		waitFor("the lease released", func(st computer.Status) bool { return st.LeaseHolder == "" })
	}
	if _, err := svc.For(bg, ref); err != nil {
		t.Fatal(err)
	}
	waitFor("the lease taken", func(st computer.Status) bool { return st.LeaseHolder == ref.String() })
	if err := hd.Close(bg); err != nil {
		t.Fatal(err)
	}
	waitFor("the lease released at close", func(st computer.Status) bool { return st.LeaseHolder == "" })
}

func second[A any](_ A, err error) error { return err }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
