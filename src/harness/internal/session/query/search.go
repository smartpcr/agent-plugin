package query

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// Search is a full-text search (DH-D-VIEW-6) within what the caller may see:
// the store ranks only documents of sessions the caller sees, so a hidden or
// out-of-scope session never appears in a page, never moves its cursor and
// cannot be told from one that does not exist. q.Visible is the caller's rule
// and replaces any rule q carried. A store without a search index (the memory
// store) fails with search/unsupported.
func (s *Service) Search(ctx context.Context, q search.Query) (search.Page, error) {
	st, ok := s.st.(search.Searcher)
	if !ok {
		return search.Page{}, store.Errorf(search.CodeUnsupported, "this session store has no search index")
	}
	q.Visible = func(id string) (bool, error) {
		ws, f, err := s.access(ctx, session.ID(id))
		if err != nil {
			return false, err
		}
		return s.caller.Sees(ws, f), nil
	}
	return st.Search(ctx, q)
}
