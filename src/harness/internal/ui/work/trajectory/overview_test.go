package trajectory_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory/values"
)

// recorded is the session fixture of the statistics page, as s1.
func recorded(t *testing.T) *query.Service {
	t.Helper()
	st := must[*sqlite.Store](t)(sqlite.OpenHome(t.Context(), temphome.New(t)))
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	f := must[*os.File](t)(os.Open(filepath.Join("..", "..", "..", "x", "stats", "testdata", "session.dshx")))
	defer f.Close()
	if _, err := st.Import(t.Context(), f, sqlite.ImportOptions{NewID: "s1"}); err != nil {
		t.Fatal(err)
	}
	return query.New(st)
}

// Scenario "Overview render": the overview of the recorded session, and the strip of
// its second step with the links around it.
func TestOverviewRendersTheRecordedSession(t *testing.T) {
	get := serve(t, reader(recorded(t), 0))
	code, whole := get("/sessions/s1/trajectory/overview")
	if code != http.StatusOK {
		t.Fatalf("the overview = %d\n%s", code, whole)
	}
	golden.Assert(t, "trajectory", []byte(strings.ReplaceAll(whole, "<a ", "\n<a ")+"\n"))

	code, part := get("/sessions/s1/trajectory/overview?from=1767225602220&to=1767225602420")
	if code != http.StatusOK || strings.Count(part, `data-kind="assistant"`) != 1 || strings.Contains(part, `data-kind="tool"`) {
		t.Errorf("the second step's strip = %d\n%s", code, part)
	}
	for _, q := range []string{"?from=5&to=4", "?from=x"} {
		if code, _ := get("/sessions/s1/trajectory/overview" + q); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, code)
		}
	}
	if _, page := get("/sessions/s1/trajectory"); !strings.Contains(page, `hx-get="/sessions/s1/trajectory/overview" hx-trigger="load"`) {
		t.Errorf("the page does not load the overview:\n%s", page)
	}
}

// Above the bound the marks of a step are drawn as one per kind, then those of a
// turn, and neither loses a record or its time.
func TestOverviewMergesMarks(t *testing.T) {
	r, old := reader(recorded(t), 0), trajectory.OverviewMaxMarks
	t.Cleanup(func() { trajectory.OverviewMaxMarks = old })
	sum := func(o trajectory.Overview) (n int, busy int64) {
		for _, m := range o.Marks {
			n, busy = n+m.N, busy+m.Busy
		}
		return n, busy
	}
	whole := must[trajectory.Overview](t)(r.Overview(t.Context(), "s1", 0, 0))
	n, busy := sum(whole)
	if len(whole.Marks) != 107 || n != 107 {
		t.Fatalf("%d marks of %d records, want 107", len(whole.Marks), n)
	}
	for bound, want := range map[int]int{4: 4, 3: 3} {
		trajectory.OverviewMaxMarks = bound
		got := must[trajectory.Overview](t)(r.Overview(t.Context(), "s1", 0, 0))
		if gotN, gotBusy := sum(got); len(got.Marks) != want || gotN != n || gotBusy != busy || got.Model != whole.Model {
			t.Errorf("bound %d: %d marks, %d records, %d ms; want %d, %d, %d", bound, len(got.Marks), gotN, gotBusy, want, n, busy)
		}
	}
}

// A settled call offers its typed value while the store is there, says why one is
// gone, and shows none of a released secret.
func TestInspectorShowsTheTypedValue(t *testing.T) {
	r := reader(steps(t, 3), 0)
	w := must[trajectory.Window](t)(r.Tail(t.Context(), "s1"))
	var calls []trajectory.Record
	for _, rec := range w.Records {
		if rec.Kind == trajectory.KindTool {
			calls = append(calls, rec)
		}
	}
	st := must[*values.Store](t)(values.New(values.Config{MaxResultsPerSession: 1}))
	path := func(rec trajectory.Record) string { return "/sessions/s1/trajectory/records/" + rec.ID }
	if _, body := serve(t, r)(path(calls[0])); strings.Contains(body, "part=value") {
		t.Error("a value is offered without a store")
	}
	r.Values = func() (*values.Store, bool) { return st, true }
	get := serve(t, r)
	st.Put(session.ID("s1"), calls[0].Last, "first")
	st.Put(session.ID("s1"), calls[1].Last, map[string]any{"token": "hunter2", "lines": 3})
	if _, body := get(path(calls[1])); !strings.Contains(body, "part=value") {
		t.Errorf("no value is offered:\n%s", body)
	}
	if code, body := get(path(calls[1]) + "?part=value"); code != http.StatusOK || !strings.Contains(body, "lines") || strings.Contains(body, "hunter2") {
		t.Errorf("the live value = %d\n%s", code, body)
	}
	if code, body := get(path(calls[0]) + "?part=value"); code != http.StatusOK || !strings.Contains(body, "Newer results took its place.") || strings.Contains(body, "first") {
		t.Errorf("the evicted value = %d\n%s", code, body)
	}
	st.Drop("s1")
	if _, body := get(path(calls[1]) + "?part=value"); !strings.Contains(body, "Not kept") {
		t.Errorf("the value after disposal:\n%s", body)
	}
	if code, _ := get(path(calls[2]) + "?part=value"); code != http.StatusNotFound {
		t.Errorf("a failed call's value = %d, want 404", code)
	}
}
