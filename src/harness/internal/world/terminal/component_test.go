package terminal_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// Scenario: The provider owns its terminals (execution.md sec. 6.3, M4-C-10).
// Given terminal.service loaded with a backend registered by a consumer and a
// session open, When the host unloads the component, Then the session is
// closed and awaited and nothing more can be opened.
//
//dsh:test DH-T-EXEC-12
func TestComponentUnloadClosesEverySession(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	f, err := root.Use(terminal.Component, terminal.Config{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var svc *terminal.Service
	g, err := root.Inject([]string{terminal.Key.Name()}, func(c *cordis.Context) error {
		var err error
		svc, err = terminal.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeBackend{prompt: "$ "}
	release, err := svc.Register("fake", b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Register("fake", b); !herr.Has(err, terminal.ReasonUnknownType) {
		t.Fatalf("a second registration = %v, want refused", err)
	}
	info := open(t, svc, "agent-1")

	root.Dispose()
	select {
	case <-b.conn(0).Exited():
	default:
		t.Fatal("the unload returned with the session's program still running")
	}
	if got := svc.List(info.Owner); len(got) != 0 {
		t.Fatalf("after unload: %v", got)
	}
	release()
	if _, err := svc.Register("fake", b); err != nil {
		t.Fatalf("register after release: %v", err)
	}
}
