package sessions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/toolcard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// interrupted is seed's s1 reopened and left with turn 2 open by a writer that
// stopped without ending it: an allowed shell call c1 is running.
func interrupted(t *testing.T) (*sqlite.Store, session.Service) {
	t.Helper()
	st, svc := seed(t, root(t), "reply")
	h, _, err := svc.Open(bg, nil, "s1", session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	use := must(vocab.RestoreMessage("a2", vocab.RoleAssistant, nil, vocab.ToolUseBlock("c1", "shell", json.RawMessage(`{"command":"sleep 100"}`))))
	must(h.AppendGroup(bg, []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 2})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 2, Step: 1})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: use})),
		must(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "shell", Arguments: `{"command":"sleep 100"}`})),
		must(approval.AskedType.Draft(approval.Asked{ID: "ap1", Kind: approval.KindApproval, Agent: "root", Tool: "shell", Call: "c1", Reason: "runs a command"})),
		must(approval.DecidedType.Draft(approval.Decided{ID: "ap1", Tool: "shell", Call: "c1", Outcome: approval.OutcomeAllowedOnce, By: approval.By{Principal: "owner"}})),
	}))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	return st, svc
}

// storedTypes is the type of each record in s1's log, in order.
func storedTypes(t *testing.T, st *sqlite.Store) []string {
	t.Helper()
	r := must(st.OpenRead(bg, "s1"))
	defer func() { _ = r.Close(bg) }()
	var out []string
	for _, rec := range must(r.Read(bg, 0, 1000, store.ReadOptions{})) {
		out = append(out, rec.Type)
	}
	return out
}

// closeFails is a session.Service whose CloseInterrupted answers err.
type closeFails struct {
	session.Service
	err   error
	calls int
}

func (c *closeFails) CloseInterrupted(context.Context, session.ID) error {
	c.calls++
	return c.err
}

// openPage GETs /sessions/s1 on routes over st with lookup as Deps.Sessions,
// drawing tool cards; it answers the status, the body and the lines logged.
func openPage(t *testing.T, st *sqlite.Store, lookup func() (session.Service, bool)) (int, string, []string) {
	t.Helper()
	q := query.New(st)
	var mu sync.Mutex
	var logged []string
	d := sessions.Deps{
		Query: func() (*query.Service, bool) { return q, true },
		Transcript: func() (*transcript.Service, bool) {
			tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
			must(tr.Define(toolcard.Def()))
			return tr, true
		},
		Sessions: lookup,
		Log: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, fmt.Sprintf(format, args...))
		},
	}
	routes := table(t, root(t), d, access.Stores{Sessions: q}, nil)
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/s1", nil))
	mu.Lock()
	defer mu.Unlock()
	return rec.Code, rec.Body.String(), slices.Clone(logged)
}

const (
	cardRunning = `data-call="c1" data-state="running"`
	cardUnknown = `data-call="c1" data-state="outcome-unknown"`
)

// Restart shows outcome unknown through session.open (flow F5 step 3): a GET
// of a free session whose writer died appends the closers (c1's outcome-unknown
// result, step and turn ends) and the end-seed before the page is drawn, so c1's card reads outcome-unknown from the
// durable log; nothing is logged.
func TestOpenClosesAnInterruptedTurn(t *testing.T) {
	st, svc := interrupted(t)
	before := storedTypes(t, st)
	code, body, logged := openPage(t, st, func() (session.Service, bool) { return svc, true })
	if code != http.StatusOK {
		t.Fatalf("GET /sessions/s1: %d %s", code, body)
	}
	after := storedTypes(t, st)
	if len(after) < len(before) || !slices.Equal(after[:len(before)], before) {
		t.Fatalf("the stored log changed under the page:\nbefore %v\nafter  %v", before, after)
	}
	// c1's outcome-unknown result, then the step and turn ends and the end-seed.
	if want := []string{event.ToolResult.Name(), event.StepEndType.Name(), event.TurnEndType.Name(), event.EndSeed.Name()}; !slices.Equal(after[len(before):], want) {
		t.Fatalf("GET appended %v, want the closers %v", after[len(before):], want)
	}
	if !strings.Contains(body, cardUnknown) || strings.Contains(body, cardRunning) {
		t.Fatalf("the card does not read outcome-unknown:\n%s", body)
	}
	if len(logged) != 0 {
		t.Fatalf("logged %q, want nothing", logged)
	}
	if _, ok := svc.Get("s1"); ok {
		t.Fatal("session.open left s1 live")
	}
}

// Without Deps.Sessions, or when its lookup finds nothing, session.open writes
// nothing and draws what is stored: c1 still running.
func TestOpenWithoutSessionsClosesNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		lookup func(session.Service) func() (session.Service, bool)
	}{
		{"nil", func(session.Service) func() (session.Service, bool) { return nil }},
		{"not found", func(svc session.Service) func() (session.Service, bool) {
			return func() (session.Service, bool) { return svc, false }
		}},
		{"nil service", func(session.Service) func() (session.Service, bool) {
			return func() (session.Service, bool) { return nil, true }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, svc := interrupted(t)
			before := storedTypes(t, st)
			code, body, logged := openPage(t, st, c.lookup(svc))
			if code != http.StatusOK {
				t.Fatalf("GET /sessions/s1: %d %s", code, body)
			}
			if after := storedTypes(t, st); !slices.Equal(after, before) {
				t.Fatalf("GET wrote to the log:\nbefore %v\nafter  %v", before, after)
			}
			if !strings.Contains(body, cardRunning) {
				t.Fatalf("the card does not draw the stored running call:\n%s", body)
			}
			if len(logged) != 0 {
				t.Fatalf("logged %q, want nothing", logged)
			}
		})
	}
}

// A CloseInterrupted that fails is logged once and the page still answers 200
// with what is stored; one that finds no session (store.ErrNotFound) is not
// logged.
func TestOpenCloseInterruptedFailure(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		logged bool
	}{
		{"failure", errors.New("boom"), true},
		{"not found", fmt.Errorf("gone: %w", store.ErrNotFound), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, svc := interrupted(t)
			before := storedTypes(t, st)
			stub := &closeFails{Service: svc, err: c.err}
			code, body, logged := openPage(t, st, func() (session.Service, bool) { return stub, true })
			if code != http.StatusOK {
				t.Fatalf("GET /sessions/s1: %d %s", code, body)
			}
			if stub.calls != 1 {
				t.Fatalf("CloseInterrupted called %d times, want 1", stub.calls)
			}
			if after := storedTypes(t, st); !slices.Equal(after, before) {
				t.Fatalf("GET wrote to the log:\nbefore %v\nafter  %v", before, after)
			}
			if !strings.Contains(body, cardRunning) || !strings.Contains(body, `<div class="t-user">hello</div>`) {
				t.Fatalf("the page does not draw what is stored:\n%s", body)
			}
			if !c.logged {
				if len(logged) != 0 {
					t.Fatalf("logged %q, want nothing", logged)
				}
				return
			}
			if len(logged) != 1 || !strings.Contains(logged[0], "closing the interrupted turn of s1") || !strings.Contains(logged[0], "boom") {
				t.Fatalf("logged %q, want one line with the cause", logged)
			}
		})
	}
}
