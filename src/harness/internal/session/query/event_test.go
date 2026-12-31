package query_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// The reads of one session stay inside the caller's visibility, clamp their
// window at both ends of the log and refuse a position past it.
func TestEventReadsOfOneSession(t *testing.T) {
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	e := newEnvOn(t, st)
	for _, id := range []string{"seen", "hid"} {
		h := must(e.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
		for i := range 4 {
			if err := e.appendTo(id, promptDraft(t, fmt.Sprintf("prompt %d", i))); err != nil {
				t.Fatal(err)
			}
		}
	}
	marks := workspace.NewMemoryMarks()
	if err := marks.SetArchive(bg, "hid", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	q := query.New(st, query.WithMarks(marks))
	head := must(q.Head(bg, "seen"))
	last := head - 1

	for _, c := range []struct {
		seq           event.Seq
		before, after int
		wantB, wantA  int
	}{{0, 3, 1, 0, 1}, {1, 3, 0, 1, 0}, {last, 2, 9, 2, 0}, {1, -1, -1, 0, 0}} {
		r, err := q.Event(bg, "seen", c.seq, c.before, c.after)
		if err != nil || r.Event.Seq != c.seq || len(r.Before) != c.wantB || len(r.After) != c.wantA {
			t.Errorf("Event(%d, %d, %d) = seq %d, %d before, %d after, %v", c.seq, c.before, c.after, r.Event.Seq, len(r.Before), len(r.After), err)
		}
	}
	if seq, ok, err := q.Last(bg, "seen", event.UserMessage.Name()); err != nil || !ok || seq > last {
		t.Errorf("Last user message = %d %v %v", seq, ok, err)
	}
	if _, ok, err := q.Last(bg, "seen", "step/start"); ok || err != nil {
		t.Errorf("Last of a type the log lacks = %v %v", ok, err)
	}
	refusals := map[string]error{}
	_, refusals["past the end"] = q.Event(bg, "seen", last+1, 0, 0)
	_, refusals["hidden event"] = q.Event(bg, "hid", 0, 0, 0)
	_, _, refusals["hidden last"] = q.Last(bg, "hid", event.UserMessage.Name())
	_, refusals["hidden index"] = q.Index(bg, "hid")
	_, _, refusals["hidden descendants"] = q.Descendants(bg, "hid")
	for what, err := range refusals {
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s = %v, want not found", what, err)
		}
	}
	behind := query.New(st, query.WithMaxCatchUp(1))
	if _, err := query.View(bg, behind, "seen", title.TitleFold(title.Config{})); !errors.Is(err, &views.Error{Code: views.CodeBehind}) {
		t.Errorf("a view over the catch-up bound = %v, want view/behind", err)
	}
}
