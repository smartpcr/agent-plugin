package sessionref

import (
	"context"
	"errors"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// MaxBodyMatches bounds the sessions one body-word search offers.
const MaxBodyMatches = 20

// BodyMatch is a session found by words of its messages rather than by its
// title (DH-D-CONTEXT-12).
type BodyMatch struct {
	ID session.ID
	// Title is the session's first prompt, "" when it has none; Snippet is the
	// text around the session's strongest match.
	Title   string
	Snippet string
}

// BodyMatches is DH-D-CONTEXT-12: the sessions whose messages hold the words
// of text, strongest first, one row per session, at most MaxBodyMatches. It
// asks the store's full-text index in ranked mode through svc, which must
// already be the caller's view (query.Service.As): a session the caller may
// not see is never ranked, so it is never offered. offered reports a session
// already offered (a title match, the citing session, one the menu filters
// out); it is skipped, so a caller that lists these after its title matches
// ranks every title match above every body match and offers each session once.
// Skipped sessions never hide later ones: the search's pages are followed until
// MaxBodyMatches sessions are found or the ranked candidates (at most
// search.MaxCandidates) run out.
// A store without a search index (the memory store) offers none.
func BodyMatches(ctx context.Context, svc *query.Service, text string, offered func(session.ID) bool) ([]BodyMatch, error) {
	if svc == nil || strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var out []BodyMatch
	seen := map[session.ID]bool{}
	q := search.Query{Text: text, Mode: search.Ranked, Limit: search.MaxLimit}
	for {
		p, err := svc.Search(ctx, q)
		if errors.Is(err, &store.Error{Code: search.CodeUnsupported}) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, h := range p.Hits {
			id := session.ID(h.Session)
			if seen[id] || (offered != nil && offered(id)) {
				continue
			}
			seen[id] = true
			o, err := svc.Observe(ctx, id, query.Window{Limit: 1})
			if errors.Is(err, &store.Error{Code: store.CodeNotFound}) {
				continue // deleted or hidden since the search
			}
			if err != nil {
				return nil, err
			}
			out = append(out, BodyMatch{ID: id, Title: o.Views.Summary.Preview, Snippet: h.Snippet})
			if len(out) == MaxBodyMatches {
				return out, nil
			}
		}
		if p.Next == "" || p.Next == q.Cursor {
			return out, nil
		}
		q.Cursor = p.Next
	}
}
