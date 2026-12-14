package stubacp_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

func TestMain(m *testing.M) { stubacp.Main(m) }

// stub serves s in-process and returns a client of it with h, initialized,
// and one session; texts collects the replies streamed.
func stub(t *testing.T, s stubacp.Script, h acpwire.Handlers) (c *acpwire.Client, id string, texts func() []string) {
	t.Helper()
	ar, cw := io.Pipe()
	cr, aw := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(cancel)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = stubacp.Serve(ctx, s, ar, aw)
		_ = aw.Close()
	}()
	var mu sync.Mutex
	var got []string
	h.OnUpdate = func(_ string, u acpwire.Update) {
		mu.Lock()
		got = append(got, u.Text)
		mu.Unlock()
	}
	c = acpwire.DialWith(cr, cw, h)
	if _, err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, err := c.NewSession(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return c, id, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(got) }
}

func TestRepliesAreScriptedInOrder(t *testing.T) {
	c, id, texts := stub(t, stubacp.Script{Replies: []string{"one", "two"}}, acpwire.Handlers{})
	for range 3 {
		if stop, err := c.Prompt(t.Context(), id, "go"); err != nil || stop != acpwire.EndTurn {
			t.Fatalf("prompt = %v, %v", stop, err)
		}
	}
	if got := texts(); !slices.Equal(got, []string{"one", "two", "two"}) {
		t.Fatalf("replies %q", got)
	}
}

// The approval round trip: the stub asks its client before each reply, the
// client's choice reaches the stub, and a choice it never offered grants
// nothing.
func TestApprovalIsAskedOfTheClient(t *testing.T) {
	approval := &acpwire.Permission{ToolCallID: "call-1", Title: "write a file", Options: []acpwire.PermissionOption{
		{ID: "yes", Name: "Allow", Kind: acpwire.AllowOnce}, {ID: "no", Name: "Reject", Kind: acpwire.RejectOnce}}}
	var mu sync.Mutex
	var answer string
	var asked []acpwire.Permission
	c, id, texts := stub(t, stubacp.Script{Replies: []string{"done"}, Approval: approval}, acpwire.Handlers{
		OnPermission: func(_ context.Context, session string, p acpwire.Permission) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			if session == "" {
				return "", errors.New("no session")
			}
			asked = append(asked, p)
			return answer, nil
		}})
	for _, step := range []struct {
		answer string
		stop   acpwire.StopReason
		err    bool
	}{{"yes", acpwire.EndTurn, false}, {"no", acpwire.EndTurn, false}, {"", acpwire.Cancelled, false}, {"maybe", "", true}} {
		mu.Lock()
		answer = step.answer
		mu.Unlock()
		stop, err := c.Prompt(t.Context(), id, "go")
		if (err != nil) != step.err || stop != step.stop {
			t.Fatalf("answer %q: prompt = %q, %v", step.answer, stop, err)
		}
	}
	if got := texts(); !slices.Equal(got, []string{"done", stubacp.Rejected}) {
		t.Fatalf("replies %q", got)
	}
	if len(asked) != 4 || asked[0].ToolCallID != "call-1" || asked[0].Title != "write a file" || !slices.Equal(asked[0].Options, approval.Options) {
		t.Fatalf("asked %+v", asked)
	}
}

// Without a permission handler the client refuses the request, and the
// stub's prompt fails rather than proceeding unapproved.
func TestApprovalWithoutAHandlerIsRefused(t *testing.T) {
	approval := &acpwire.Permission{ToolCallID: "call-1", Options: []acpwire.PermissionOption{{ID: "yes", Kind: acpwire.AllowOnce}}}
	c, id, texts := stub(t, stubacp.Script{Approval: approval}, acpwire.Handlers{})
	if _, err := c.Prompt(t.Context(), id, "go"); err == nil {
		t.Fatal("an unanswered approval let the prompt proceed")
	}
	if got := texts(); len(got) != 0 {
		t.Fatalf("replies %q", got)
	}
}
