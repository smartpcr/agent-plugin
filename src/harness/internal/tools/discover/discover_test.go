package discover_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/discover"
)

// log keeps every appended draft, stamped, so the test can replay the fold.
type log struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *log) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := event.Seq(len(l.evs) + 1)
	rec, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(rec))
	return event.Receipt{Seq: seq}, nil
}

func (l *log) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

// replay folds the log through tools.disclosed, as a restart would.
func (l *log) replay() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	def := tools.DisclosedView()
	s := def.Init(session.Header{})
	for _, ev := range l.evs {
		if slices.Contains(def.Types, ev.Type()) {
			s, _ = def.Apply(s, ev)
		}
	}
	return s
}

func newService(t *testing.T) (*cordis.Context, tools.Service) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var tab scope.Table
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) error {
		var err error
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return root, core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
}

// stubTools is a 300-tool MCP server's set, as the bridge declares it: Deferred.
func stubTools(n int) []*tools.Declaration {
	out := make([]*tools.Declaration, 0, n)
	for i := range n {
		name := fmt.Sprintf("tool_%03d", i)
		out = append(out, tools.Dynamic(tools.DynamicSpec{
			Name: "mcp__stub__" + name, Description: "Stub tool " + name + ".", Origin: "mcp:stub",
			Schema: json.RawMessage(`{"type":"object","properties":{}}`), Disclosure: tools.Deferred,
			Run: func(context.Context, json.RawMessage, tools.Run) (json.RawMessage, error) {
				return json.RawMessage(`"ran ` + name + `"`), nil
			},
		}))
	}
	return out
}

func pinned(name string) *tools.Declaration {
	return tools.Dynamic(tools.DynamicSpec{
		Name: name, Description: "Pinned " + name + ".", Origin: "test",
		Schema: json.RawMessage(`{"type":"object","properties":{}}`),
		Run: func(context.Context, json.RawMessage, tools.Run) (json.RawMessage, error) {
			return json.RawMessage(`"ok"`), nil
		},
	})
}

func declared(v tools.StepView) []string {
	var out []string
	for _, d := range tools.Declared(v) {
		out = append(out, d.Name())
	}
	slices.Sort(out)
	return out
}

func call(t *testing.T, svc tools.Service, v tools.StepView, l tools.Log, id, name, args string) tools.Result {
	t.Helper()
	res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: l,
		Calls: []tools.CallRequest{{ID: id, Name: name, Arguments: args}}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Results[0]
}

// Scenario "Large tool set disclosed on demand" (Stage 6.1, DH-T-TOOLS-19): with
// 300 deferred stub tools, the request declares only the disclosure tool and the
// pinned tools; a disclosure call adds the requested tool on the next request,
// and after a replay of the log; a direct call to an undisclosed reachable tool
// runs, and one to an unreachable tool does not.
//
//dsh:test DH-T-TOOLS-19
func TestLargeToolSetDisclosedOnDemand(t *testing.T) {
	root, svc := newService(t)
	set := append(stubTools(300), discover.Tool(), pinned("mcp__stub__pinned_a"), pinned("pinned_b"))
	if _, err := svc.RegisterSet(root, set); err != nil {
		t.Fatal(err)
	}
	l := &log{}
	ag := agent.Ref{Session: session.ID("disclose"), Incarnation: 1}

	v1, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v1.Release()
	if got, want := declared(v1), []string{"mcp__stub__pinned_a", "pinned_b", discover.Name}; !slices.Equal(got, want) {
		t.Fatalf("first request declares %v, want %v", got, want)
	}
	if n := len(tools.Undisclosed(v1)); n != 300 {
		t.Fatalf("undisclosed = %d, want 300", n)
	}

	// A direct call to an undisclosed reachable tool runs: reach decides.
	if r := call(t, svc, v1, l, "c1", "mcp__stub__tool_299", "{}"); r.IsError || !strings.Contains(r.Text, "ran tool_299") {
		t.Fatalf("direct call of an undisclosed tool: %+v", r)
	}
	if r := call(t, svc, v1, l, "c2", "mcp__stub__no_such", "{}"); !r.IsError {
		t.Fatalf("a call to an unreachable tool ran: %+v", r)
	}

	r := call(t, svc, v1, l, "c3", discover.Name, `{"query":"mcp__stub__tool_042"}`)
	if r.IsError || !strings.Contains(r.Text, `"name": "mcp__stub__tool_042"`) {
		t.Fatalf("tool_search: %+v", r)
	}
	if got := declared(v1); slices.Contains(got, "mcp__stub__tool_042") {
		t.Fatal("the disclosure changed the current step's declarations")
	}
	disclosed := l.replay()
	if !slices.Equal(disclosed, []string{"mcp__stub__tool_042"}) {
		t.Fatalf("replayed tools.disclosed = %v", disclosed)
	}

	v2, err := svc.Resolve(context.Background(), tools.Target{Agent: ag, Disclosed: disclosed})
	if err != nil {
		t.Fatal(err)
	}
	defer v2.Release()
	if got, want := declared(v2), []string{"mcp__stub__pinned_a", "mcp__stub__tool_042", "pinned_b", discover.Name}; !slices.Equal(got, want) {
		t.Fatalf("next request declares %v, want %v", got, want)
	}

	// A keyword search ranks name hits and discloses at most the limit; an
	// already disclosed tool is not searched again.
	r = call(t, svc, v2, l, "c4", discover.Name, `{"query":"tool_04","limit":3}`)
	if r.IsError {
		t.Fatalf("keyword search: %+v", r)
	}
	if got, want := l.replay(), []string{"mcp__stub__tool_040", "mcp__stub__tool_041", "mcp__stub__tool_042", "mcp__stub__tool_043"}; !slices.Equal(got, want) {
		t.Fatalf("after keyword search tools.disclosed = %v, want %v", got, want)
	}
	if r := call(t, svc, v2, l, "c5", discover.Name, `{"query":"nothing-matches"}`); r.IsError || !strings.Contains(r.Text, "No unlisted tool") {
		t.Fatalf("empty search: %+v", r)
	}
}
