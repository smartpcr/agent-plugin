package nav

import (
	"context"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
)

// openFails is a store whose every OpenRead answers err.
type openFails struct {
	store.Store
	err   error
	opens int
}

func (s *openFails) OpenRead(context.Context, string) (store.Reader, error) {
	s.opens++
	return nil, s.err
}

// A session gone from the store, or with no records, has no title and no
// error; a store that fails to open it is an error, not a missing title.
func TestTitleTellsAFailedReadFromNoTitle(t *testing.T) {
	st := &openFails{Store: memstore.New()}
	var tr *tree
	f, err := testkit.Tree(t).Apply("deps", func(ctx *cordis.Context) error {
		tr = &tree{ctx: ctx}
		_, err := session.StoreKey.Provide(ctx, st)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	bg := context.Background()
	if v, err := tr.title(bg, "s1", 0); v != "" || err != nil || st.opens != 0 {
		t.Fatalf("an empty log = %q %v after %d opens, want no title, no error, no open", v, err, st.opens)
	}
	st.err = store.ErrNotFound
	if v, err := tr.title(bg, "s1", 3); v != "" || err != nil {
		t.Fatalf("a deleted session = %q %v, want no title and no error", v, err)
	}
	disk := errors.New("disk I/O error")
	st.err = disk
	if _, err := tr.title(bg, "s1", 3); !errors.Is(err, disk) {
		t.Fatalf("a failed open = %v, want %v", err, disk)
	}
}

// readsCounted is a store that counts the log reads of its readers.
type readsCounted struct {
	store.Store
	reads int
}

func (s *readsCounted) OpenRead(ctx context.Context, id string) (store.Reader, error) {
	r, err := s.Store.OpenRead(ctx, id)
	return countedReader{r, s}, err
}

type countedReader struct {
	store.Reader
	s *readsCounted
}

func (r countedReader) Read(ctx context.Context, from store.Seq, limit int, o store.ReadOptions) ([]store.Record, error) {
	r.s.reads++
	return r.Reader.Read(ctx, from, limit, o)
}

// A session no host has opened, as an imported one, has no stored title row: its
// title is the newest in its log, below the head asked for, and the log is read
// once for each head.
func TestTitleOfASessionNeverOpenedIsInItsLog(t *testing.T) {
	bg := context.Background()
	st := &readsCounted{Store: memstore.New()}
	w, err := st.Create(bg, store.Header{ID: "s1"}, store.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var recs []event.Record
	add := func(d event.Draft, err error) {
		if err != nil {
			t.Fatal(err)
		}
		rec, err := d.Stamp(event.Seq(len(recs)), 1)
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, rec)
	}
	add(title.TitleType.Draft(title.TitlePayload{Title: "First", Source: title.SourceUser, Pinned: true}))
	add(title.TitleType.Draft(title.TitlePayload{Title: "Second", Source: title.SourceUser, Pinned: true}))
	for len(recs) < 600 { // more than one page of records after the titles
		add(event.TurnStartType.Draft(event.TurnStart{Turn: len(recs)}))
	}
	if err := w.Append(bg, store.Batch{Records: recs}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(bg); err != nil {
		t.Fatal(err)
	}
	var tr *tree
	f, err := testkit.Tree(t).Apply("deps", func(ctx *cordis.Context) error {
		tr = &tree{ctx: ctx}
		_, err := session.StoreKey.Provide(ctx, st)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	for _, tc := range []struct {
		head event.Seq
		want string
	}{{1, "First"}, {600, "Second"}} {
		if v, err := tr.title(bg, "s1", tc.head); v != tc.want || err != nil {
			t.Errorf("the title at %d = %q %v, want %q", tc.head, v, err, tc.want)
		}
	}
	before := st.reads
	if v, err := tr.title(bg, "s1", 600); v != "Second" || err != nil || st.reads != before {
		t.Errorf("asked again: %q %v after %d more reads, want none", v, err, st.reads-before)
	}
}
