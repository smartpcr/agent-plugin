package nav

import (
	"context"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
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
