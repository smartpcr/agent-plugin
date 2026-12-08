package computer_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// leaseChildEnv names the lease file TestHelperHoldLease holds; unset, the
// helper is skipped.
const leaseChildEnv = "DSH_COMPUTER_LEASE_CHILD"

// TestHelperHoldLease is the child of TestLeaseHoldsAcrossProcesses: it takes
// the desktop lease on the file leaseChildEnv names, reports "held" and holds
// it until the parent kills it.
func TestHelperHoldLease(t *testing.T) {
	path := os.Getenv(leaseChildEnv)
	if path == "" {
		t.Skip("the child of TestLeaseHoldsAcrossProcesses")
	}
	s, err := computer.New(computer.Options{LeaseFile: path})
	if err != nil {
		t.Fatal(err)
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

// A desktop lease held by another dsh process (here a child holding the lock
// file) is computer/busy naming that process, and so is one held by another
// seam of this process on the same file; killing the holder frees it, and a
// turn end releases the file for the next seam.
//
//dsh:test DH-T-MEDIA-15
func TestLeaseHoldsAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), computer.LeaseFileName)
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLease$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), leaseChildEnv+"="+path)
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
	s.EndTurn(one.Session)
	if _, err := other.For(ctx, two); err != nil {
		t.Fatalf("another seam after the holder's turn end: %v", err)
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

// computer.service as mounted: the lease file is in the home's run directory,
// each turn/end the session log commits releases the lease (consecutive turns
// included, and nothing before it does), the session's close releases it, and
// every change reaches computer.StatusChanged.
//
//dsh:test DH-T-MEDIA-15
func TestComponentReleasesTheLeaseAtTurnEnd(t *testing.T) {
	bg := context.Background()
	h, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	tab := scope.NewTable(root)
	ss := session.NewService(root, h, session.Config{})
	layout := home.New(t.TempDir())
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		second(home.Key.Provide(root, layout)),
		second(htools.Key.Provide(root, toolscore.New(root, tab))),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	statuses := make(chan computer.Status, 64)
	if _, err := computer.StatusChanged.On(root, func(_ *cordis.Context, st computer.Status) error {
		statuses <- st
		return nil
	}); err != nil {
		t.Fatal(err)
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
	// Committed events arrive in order: at each turn/start the lease is still held.
	heldAtStart := make(chan string, 4)
	if _, err := session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == event.TurnStartType.Name() && a.Session.ID() == hd.ID() {
			heldAtStart <- svc.Status().LeaseHolder
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for turn := 1; turn <= 2; turn++ {
		if _, err := svc.For(bg, ref); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if _, err := os.Stat(filepath.Join(layout.Run(), computer.LeaseFileName)); err != nil {
			t.Fatalf("the lease file is not in the run directory: %v", err)
		}
		waitFor("the lease taken", func(st computer.Status) bool { return st.LeaseHolder == ref.String() })
		for _, d := range []event.Draft{
			must(event.TurnStartType.Draft(event.TurnStart{Turn: turn})),
			must(event.TurnEndType.Draft(event.TurnEnd{Turn: turn, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		} {
			if _, err := s.Append(bg, d); err != nil {
				t.Fatalf("turn %d: %v", turn, err)
			}
		}
		waitFor("the lease released", func(st computer.Status) bool { return st.LeaseHolder == "" })
		if h := <-heldAtStart; h != ref.String() {
			t.Fatalf("turn %d: the lease was %q at turn/start, before turn/end committed", turn, h)
		}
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
