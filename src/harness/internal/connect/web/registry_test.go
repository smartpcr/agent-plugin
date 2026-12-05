package web_test

import (
	"context"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type fake struct {
	id       string
	controls []web.Control
	usable   bool
	err      error
}

func (f fake) Info() web.ProviderInfo { return web.ProviderInfo{ID: f.id, Controls: f.controls} }
func (f fake) Check(context.Context, string) web.Availability {
	return web.Availability{Usable: f.usable}
}
func (f fake) Search(_ context.Context, r web.SearchRequest) (web.SearchResult, error) {
	return web.SearchResult{Sources: []web.Source{{Title: f.id, URL: "https://" + f.id + ".test/"}}}, f.err
}

// The selection table (DH-T-CONNECT-15): configured or nothing, preferred by
// route, unique, ambiguous, missing; no fallback.
func TestSelection(t *testing.T) {
	ctx := context.Background()
	a, b := fake{id: "a", usable: true}, fake{id: "b", usable: true, controls: []web.Control{web.ControlRegion}}

	r := web.New(web.Config{})
	if got := r.Check(ctx, web.KindSearch, ""); got.Usable || got.Reason != web.ReasonProviderMissing {
		t.Errorf("empty registry = %+v", got)
	}
	unregA, _ := r.RegisterSearch(a)
	if got := r.Check(ctx, web.KindSearch, ""); !got.Usable || got.Provider != "a" {
		t.Errorf("unique = %+v", got)
	}
	if _, err := r.RegisterSearch(fake{id: "a"}); herr.Kind(err) != web.ReasonProviderDuplicate {
		t.Errorf("duplicate id = %v", err)
	}
	_, _ = r.RegisterSearch(b)
	if got := r.Check(ctx, web.KindSearch, ""); got.Reason != web.ReasonProviderAmbiguous {
		t.Errorf("two unconfigured = %+v", got)
	}

	pref := web.New(web.Config{SearchPreference: []web.Preference{{Route: "deepseek-official", Provider: "b"}}})
	_, _ = pref.RegisterSearch(a)
	_, _ = pref.RegisterSearch(b)
	if got := pref.Check(ctx, web.KindSearch, "deepseek-official"); got.Provider != "b" || !got.Usable {
		t.Errorf("preferred by route = %+v", got)
	}

	pinned := web.New(web.Config{SearchProvider: "a"})
	_, _ = pinned.RegisterSearch(b)
	if got := pinned.Check(ctx, web.KindSearch, ""); got.Usable || got.Reason != web.ReasonProviderMissing {
		t.Errorf("a configured provider fell back: %+v", got)
	}

	unregA()
	if got := r.Check(ctx, web.KindSearch, ""); got.Provider != "b" {
		t.Errorf("after unregister = %+v", got)
	}
}

// Reconfigure moves the pinned provider in place: the registered providers
// stay, and the next selection follows the new pin, or automatic when unset.
func TestReconfigureKeepsProvidersAndMovesThePin(t *testing.T) {
	ctx := context.Background()
	r := web.New(web.Config{})
	_, _ = r.RegisterSearch(fake{id: "a", usable: true})
	_, _ = r.RegisterSearch(fake{id: "b", usable: true})
	r.Reconfigure(web.Config{SearchProvider: "b"})
	if got := r.Check(ctx, web.KindSearch, ""); !got.Usable || got.Provider != "b" {
		t.Errorf("pinned to b = %+v", got)
	}
	r.Reconfigure(web.Config{})
	if got := r.Check(ctx, web.KindSearch, ""); got.Reason != web.ReasonProviderAmbiguous {
		t.Errorf("back to automatic over two = %+v", got)
	}
}

// Every control the request set is reported applied or ignored; an uncoded
// provider error becomes web/provider-error; an unusable provider is not called.
func TestSearchResultShape(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		p    fake
		want web.ControlState
	}{{fake{id: "plain", usable: true}, web.ControlIgnored}, {fake{id: "regional", usable: true, controls: []web.Control{web.ControlRegion}}, web.ControlApplied}} {
		r := web.New(web.Config{})
		_, _ = r.RegisterSearch(tc.p)
		res, err := r.Search(ctx, web.SearchRequest{Query: "q", Region: "de"})
		if err != nil || res.Provider != tc.p.id || res.Query != "q" || res.Controls[web.ControlRegion] != tc.want {
			t.Errorf("%s: %+v, %v", tc.p.id, res, err)
		}
	}
	r := web.New(web.Config{})
	_, _ = r.RegisterSearch(fake{id: "broken", usable: true, err: errors.New("boom")})
	if _, err := r.Search(ctx, web.SearchRequest{Query: "q"}); herr.Kind(err) != web.ReasonProviderError {
		t.Errorf("uncoded error = %v", err)
	}
	r = web.New(web.Config{})
	_, _ = r.RegisterSearch(fake{id: "off"})
	if _, err := r.Search(ctx, web.SearchRequest{Query: "q"}); herr.Kind(err) != web.ReasonProviderUnavailable {
		t.Errorf("unusable = %v", err)
	}
}

// Providers lists every registered provider of a kind with its own
// availability, even while the selection is ambiguous (DH-T-UISET-19's menus).
func TestProvidersListEachWithItsReason(t *testing.T) {
	ctx := context.Background()
	r := web.New(web.Config{})
	_, _ = r.RegisterSearch(fake{id: "a", usable: true})
	_, _ = r.RegisterSearch(fake{id: "b"})
	got := r.Providers(ctx, web.KindSearch, "")
	if len(got) != 2 || got[0].Info.ID != "a" || !got[0].Availability.Usable || got[0].Availability.Provider != "a" ||
		got[1].Info.ID != "b" || got[1].Availability.Usable || got[1].Availability.Reason != web.ReasonProviderUnavailable {
		t.Errorf("search providers = %+v", got)
	}
	if a := r.Check(ctx, web.KindSearch, ""); a.Reason != web.ReasonProviderAmbiguous {
		t.Errorf("selection = %+v, want ambiguous", a)
	}
	if got := r.Providers(ctx, web.KindFetch, ""); len(got) != 0 {
		t.Errorf("fetch providers = %+v, want none", got)
	}
}
