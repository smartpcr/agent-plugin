package conformance_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
)

var errBroken = errors.New("broken")

// hooks rewrite what the fake's browser returns; a nil hook passes it through.
type hooks struct {
	unnamed  bool
	openErr  error
	navigate func(browser.Page, error) (browser.Page, error)
	snapshot func(browser.Snapshot, error) (browser.Snapshot, error)
	tabs     func([]browser.Tab, error) ([]browser.Tab, error)
	shot     func(browser.Image, error) (browser.Image, error)
	page     func(browser.Page, error) (browser.Page, error)
	click    func(error) error
	typ      func(error) error
	close    func(error) error
}

type brokenProvider struct {
	*fake.Provider
	h *hooks
}

func (p brokenProvider) Info() browser.Info {
	i := p.Provider.Info()
	if p.h.unnamed {
		i.Name = ""
	}
	return i
}

func (p brokenProvider) Open(ctx context.Context, r browser.OpenRequest) (browser.Browser, error) {
	if p.h.openErr != nil {
		return nil, p.h.openErr
	}
	b, err := p.Provider.Open(ctx, r)
	return brokenBrowser{b, p.h}, err
}

type brokenBrowser struct {
	browser.Browser
	h *hooks
}

func (b brokenBrowser) Navigate(ctx context.Context, tab, url string) (browser.Page, error) {
	p, err := b.Browser.Navigate(ctx, tab, url)
	if b.h.navigate != nil {
		return b.h.navigate(p, err)
	}
	return p, err
}

func (b brokenBrowser) Snapshot(ctx context.Context, tab string, o browser.SnapshotOptions) (browser.Snapshot, error) {
	sn, err := b.Browser.Snapshot(ctx, tab, o)
	if b.h.snapshot != nil {
		return b.h.snapshot(sn, err)
	}
	return sn, err
}

func (b brokenBrowser) Tabs(ctx context.Context, op browser.TabOp) ([]browser.Tab, error) {
	ts, err := b.Browser.Tabs(ctx, op)
	if b.h.tabs != nil {
		return b.h.tabs(ts, err)
	}
	return ts, err
}

func (b brokenBrowser) Screenshot(ctx context.Context, tab string, o browser.ShotOptions) (browser.Image, error) {
	img, err := b.Browser.Screenshot(ctx, tab, o)
	if b.h.shot != nil {
		return b.h.shot(img, err)
	}
	return img, err
}

func (b brokenBrowser) Page(ctx context.Context, tab string) (browser.Page, error) {
	p, err := b.Browser.Page(ctx, tab)
	if b.h.page != nil {
		return b.h.page(p, err)
	}
	return p, err
}

func (b brokenBrowser) Click(ctx context.Context, tab string, t browser.Target) error {
	err := b.Browser.Click(ctx, tab, t)
	if b.h.click != nil {
		return b.h.click(err)
	}
	return err
}

func (b brokenBrowser) Type(ctx context.Context, tab string, t browser.Target, text string, submit bool) error {
	err := b.Browser.Type(ctx, tab, t, text, submit)
	if b.h.typ != nil {
		return b.h.typ(err)
	}
	return err
}

func (b brokenBrowser) Close(ctx context.Context) error {
	err := b.Browser.Close(ctx)
	if b.h.close != nil {
		return b.h.close(err)
	}
	return err
}

func fail[T any](T, error) (T, error) {
	var zero T
	return zero, errBroken
}

func failErr(error) error { return errBroken }

func shotAs(mime string, w, h int) func(browser.Image, error) (browser.Image, error) {
	return func(img browser.Image, err error) (browser.Image, error) {
		img.MIME, img.Width, img.Height = mime, w, h
		return img, err
	}
}

// Each broken provider fails exactly the cases that check what it breaks.
func TestBrokenProvidersFail(t *testing.T) {
	everyBrowserCase := []string{"navigate", "snapshot-and-click", "snapshot-truncation", "stale-reference", "tabs",
		"screenshot", "guard-redirect", "guard-submission", "credential-field", "download", "isolation", "close"}
	tests := []struct {
		name string
		h    hooks
		want []string
	}{
		{"unnamed", hooks{unnamed: true}, []string{"status"}},
		{"open-fails", hooks{openErr: errBroken}, everyBrowserCase},
		{"navigate-fails", hooks{navigate: fail[browser.Page]}, []string{"navigate", "snapshot-and-click", "snapshot-truncation",
			"stale-reference", "screenshot", "guard-redirect", "guard-submission", "credential-field", "download", "isolation", "close"}},
		{"navigate-wrong-page", hooks{navigate: func(browser.Page, error) (browser.Page, error) { return browser.Page{}, nil }},
			[]string{"navigate", "guard-redirect"}},
		{"snapshot-fails", hooks{snapshot: fail[browser.Snapshot]}, []string{"snapshot-and-click", "snapshot-truncation",
			"guard-submission", "credential-field", "download"}},
		{"snapshot-empty", hooks{snapshot: func(sn browser.Snapshot, err error) (browser.Snapshot, error) {
			return browser.Snapshot{Page: sn.Page, Truncated: sn.Truncated}, err
		}}, []string{"snapshot-and-click", "guard-submission", "credential-field", "download"}},
		{"snapshot-always-truncated", hooks{snapshot: func(sn browser.Snapshot, err error) (browser.Snapshot, error) {
			sn.Truncated = true
			return sn, err
		}}, []string{"snapshot-and-click"}},
		{"tabs-fail", hooks{tabs: fail[[]browser.Tab]}, []string{"tabs"}},
		{"tabs-new-inactive", hooks{tabs: func(ts []browser.Tab, err error) ([]browser.Tab, error) {
			for i := range ts {
				ts[i].Active = false
			}
			return ts, err
		}}, []string{"tabs"}},
		{"tabs-close-keeps", hooks{tabs: func(ts []browser.Tab, err error) ([]browser.Tab, error) {
			if len(ts) == 1 {
				ts = append(ts, browser.Tab{ID: "extra"})
			}
			return ts, err
		}}, []string{"tabs"}},
		{"screenshot-fails", hooks{shot: fail[browser.Image]}, []string{"screenshot"}},
		{"screenshot-not-image", hooks{shot: shotAs("text/plain", 64, 40)}, []string{"screenshot"}},
		{"screenshot-wrong-mime", hooks{shot: shotAs("image/jpeg", 64, 40)}, []string{"screenshot"}},
		{"screenshot-wrong-size", hooks{shot: shotAs("image/png", 65, 40)}, []string{"screenshot"}},
		{"page-fails", hooks{page: fail[browser.Page]}, []string{"snapshot-and-click", "stale-reference", "guard-submission",
			"credential-field", "download", "isolation", "close"}},
		{"page-shows-public", hooks{page: func(p browser.Page, err error) (browser.Page, error) {
			p.URL = "https://a.example/"
			return p, err
		}}, []string{"guard-submission", "credential-field", "download", "isolation", "close"}},
		{"click-fails", hooks{click: failErr}, []string{"snapshot-and-click", "download"}},
		{"type-fails", hooks{typ: failErr}, []string{"guard-submission"}},
		{"close-fails", hooks{close: failErr}, []string{"close"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := suite(false)
			s.New = func() browser.Provider { return brokenProvider{&fake.Provider{Sites: sites}, &tc.h} }
			failed := conformance.Check(context.Background(), s)
			if got := slices.Sorted(maps.Keys(failed)); !slices.Equal(got, slices.Sorted(slices.Values(tc.want))) {
				t.Fatalf("failures %v, want %v", failed, tc.want)
			}
		})
	}
}

// A login page whose only field is the credential field fails the submission
// case; one that reports no credential field fails the credential case.
func TestLoginFixtureFails(t *testing.T) {
	s := suite(false)
	s.New = func() browser.Provider {
		return brokenProvider{&fake.Provider{Sites: sites}, &hooks{snapshot: func(sn browser.Snapshot, err error) (browser.Snapshot, error) {
			sn.Refs = sn.Credential
			sn.Page.HasCredentialField = false
			return sn, err
		}}}
	}
	failed := conformance.Check(context.Background(), s)
	if got := slices.Sorted(maps.Keys(failed)); !slices.Equal(got, []string{"credential-field", "download", "guard-submission", "snapshot-and-click"}) {
		t.Fatalf("failures %v", failed)
	}
}

// A suite that cannot build its seam or register its provider fails every case.
func TestUnrunnableSuiteFails(t *testing.T) {
	tests := map[string]func(*conformance.Suite){
		"attach":      func(s *conformance.Suite) { s.Options.Config.Mode = browser.ModeAttach },
		"bad-config":  func(s *conformance.Suite) { s.Options.Config.Mode = "bogus" },
		"no-provider": func(s *conformance.Suite) { s.New = func() browser.Provider { return nil } },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			s := suite(false)
			mutate(&s)
			if failed := conformance.Check(context.Background(), s); len(failed) != len(conformance.Cases) {
				t.Fatalf("failures %v, want every case", failed)
			}
		})
	}
}
