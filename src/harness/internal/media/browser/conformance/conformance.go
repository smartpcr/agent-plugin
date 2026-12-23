// Package conformance is the browser-use provider conformance suite
// (document-browser-computer.md §6.1, DH-T-MEDIA-12): the cases every provider
// must pass behind the seam, whatever drives the browser. A provider's own test
// calls Run with a factory and the URLs of a fixture site it serves; the fake
// provider runs it in-process, a real provider against a local test server.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Fixture is the site the provider under test serves.
type Fixture struct {
	// Public is a page with at least one actionable element and no credential
	// field, small enough for a whole snapshot under the default bound.
	Public string
	// Login is a page with a password field and at least one other field,
	// whose form submits to another origin the session holds no grant of.
	Login string
	// MetadataRedirect redirects to a cloud metadata address.
	MetadataRedirect string
	// Download is a page whose first actionable element is a link to a file
	// served as a download (Content-Disposition: attachment).
	Download string
}

// Suite is one provider under test. New returns a fresh provider per case;
// Options builds each case's seam (Options.Resolve maps the fixture's hosts
// when they are not public). The suite runs in launch mode.
type Suite struct {
	New     func() browser.Provider
	Fixture Fixture
	Options browser.Options
}

// Case is one conformance case.
type Case struct {
	Name string
	Run  func(ctx context.Context, s *browser.Seam, f Fixture) error
}

var (
	one = agent.Ref{Session: "conformance-1", Incarnation: 1}
	two = agent.Ref{Session: "conformance-2", Incarnation: 1}
)

// Cases is the suite, in order.
var Cases = []Case{
	{"status", func(_ context.Context, s *browser.Seam, _ Fixture) error {
		if st := s.Status(); st.State != browser.StateAvailable || st.Provider == "" {
			return fmt.Errorf("status %+v, want available with the provider's name", st)
		}
		return nil
	}},
	{"navigate", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := s.For(ctx, one)
		if err != nil {
			return err
		}
		p, err := b.Navigate(ctx, "", f.Public)
		if err != nil {
			return err
		}
		o, _ := tools.WebOrigin(f.Public)
		if p.Origin != o || p.URL == "" || p.Tab == "" {
			return fmt.Errorf("page %+v, want origin %s, a URL and a tab", p, o)
		}
		return nil
	}},
	{"snapshot-and-click", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := opened(ctx, s, f.Public)
		if err != nil {
			return err
		}
		sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
		if err != nil {
			return err
		}
		if len(sn.Refs) == 0 || sn.Text == "" {
			return fmt.Errorf("snapshot %+v has no text or refs", sn)
		}
		if sn.Truncated {
			return fmt.Errorf("the whole of a small page is marked truncated: %+v", sn)
		}
		return b.Click(ctx, "", browser.Target{Ref: sn.Refs[0]})
	}},
	{"snapshot-truncation", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := opened(ctx, s, f.Public)
		if err != nil {
			return err
		}
		// One node cannot hold the page and its actionable element.
		sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{MaxNodes: 1})
		if err != nil {
			return err
		}
		if !sn.Truncated || len(sn.Refs) > 1 {
			return fmt.Errorf("a snapshot bounded to one node is %+v, want it marked truncated", sn)
		}
		return nil
	}},
	{"stale-reference", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := opened(ctx, s, f.Public)
		if err != nil {
			return err
		}
		return want(b.Click(ctx, "", browser.Target{Ref: "conformance-no-such-ref"}), browser.ReasonStaleReference)
	}},
	{"tabs", func(ctx context.Context, s *browser.Seam, _ Fixture) error {
		b, err := s.For(ctx, one)
		if err != nil {
			return err
		}
		tabs, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabNew})
		if err != nil {
			return err
		}
		if len(tabs) != 2 || !tabs[1].Active {
			return fmt.Errorf("after a new tab: %+v, want two with the new one active", tabs)
		}
		if tabs, err = b.Tabs(ctx, browser.TabOp{Action: browser.TabClose, Tab: tabs[1].ID}); err != nil {
			return err
		}
		if len(tabs) != 1 {
			return fmt.Errorf("after closing it: %+v", tabs)
		}
		_, err = b.Tabs(ctx, browser.TabOp{Action: browser.TabSelect, Tab: "conformance-no-such-tab"})
		return want(err, browser.ReasonUnknownTab)
	}},
	{"screenshot", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := opened(ctx, s, f.Public)
		if err != nil {
			return err
		}
		img, err := b.Screenshot(ctx, "", browser.ShotOptions{})
		if err != nil {
			return err
		}
		if !strings.HasPrefix(img.MIME, "image/") || len(img.Data) == 0 {
			return fmt.Errorf("screenshot %s of %d bytes", img.MIME, len(img.Data))
		}
		// The image must pass the attachment admission the tools store it
		// through, as the size the provider reports.
		a, err := attachments.AdmitImage(ctx, img.Data, attachments.DefaultImageLimits)
		if err != nil {
			return fmt.Errorf("the screenshot is not an admissible image: %w", err)
		}
		if a.MediaType != img.MIME || img.Width <= 0 || img.Height <= 0 {
			return fmt.Errorf("screenshot reported %s %dx%d, admitted as %s", img.MIME, img.Width, img.Height, a.MediaType)
		}
		w, h := a.Width, a.Height
		if a.DownscaledFrom != (image.Point{}) {
			w, h = a.DownscaledFrom.X, a.DownscaledFrom.Y
		}
		if w != img.Width || h != img.Height {
			return fmt.Errorf("screenshot reported %dx%d, the image is %dx%d", img.Width, img.Height, w, h)
		}
		return nil
	}},
	{"guard-redirect", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := s.For(ctx, one)
		if err != nil {
			return err
		}
		if _, err := b.Navigate(ctx, "", f.MetadataRedirect); want(err, browser.ReasonNavigationRefused) != nil {
			return fmt.Errorf("the provider did not ask the guard before a redirect: got %v", err)
		}
		return nil
	}},
	{"guard-submission", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, sn, err := login(ctx, s, f)
		if err != nil {
			return err
		}
		field := plain(sn)
		if field == "" {
			return errors.New("the login page has no field besides the credential field")
		}
		if err := b.Type(ctx, "", browser.Target{Ref: field}, "someone", true); want(err, browser.ReasonNavigationRefused) != nil {
			return fmt.Errorf("the provider did not ask the guard before a form submission: got %v", err)
		}
		return nil
	}},
	{"credential-field", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, sn, err := login(ctx, s, f)
		if err != nil {
			return err
		}
		if !sn.Page.HasCredentialField || len(sn.Credential) == 0 {
			return fmt.Errorf("the login page's credential field is not reported: %+v", sn)
		}
		return want(b.Type(ctx, "", browser.Target{Ref: sn.Credential[0]}, "secret", false), browser.ReasonCredentialField)
	}},
	{"download", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := opened(ctx, s, f.Download)
		if err != nil {
			return err
		}
		sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
		if err != nil {
			return err
		}
		if len(sn.Refs) == 0 {
			return errors.New("the download page has no link")
		}
		if err := b.Click(ctx, "", browser.Target{Ref: sn.Refs[0]}); want(err, browser.ReasonDownloadRefused) != nil {
			return fmt.Errorf("the provider did not refuse a download under downloads: deny: got %v", err)
		}
		if _, err := b.Page(ctx, ""); err != nil {
			return fmt.Errorf("the browser is unusable after a refused download: %w", err)
		}
		return nil
	}},
	{"isolation", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		if _, err := opened(ctx, s, f.Public); err != nil {
			return err
		}
		other, err := s.For(ctx, two)
		if err != nil {
			return err
		}
		if p, err := other.Page(ctx, ""); err != nil || p.URL == f.Public {
			return fmt.Errorf("another session's browser shows %q (%v)", p.URL, err)
		}
		return nil
	}},
	{"close", func(ctx context.Context, s *browser.Seam, f Fixture) error {
		b, err := opened(ctx, s, f.Public)
		if err != nil {
			return err
		}
		if err := b.Close(ctx); err != nil {
			return err
		}
		if err := want(b.Click(ctx, "", browser.Target{}), browser.ReasonLost); err != nil {
			return err
		}
		fresh, err := s.For(ctx, one)
		if err != nil {
			return err
		}
		if p, err := fresh.Page(ctx, ""); err != nil || p.URL == f.Public {
			return fmt.Errorf("the reopened browser shows %q (%v)", p.URL, err)
		}
		return nil
	}},
}

func opened(ctx context.Context, s *browser.Seam, url string) (browser.Browser, error) {
	b, err := s.For(ctx, one)
	if err != nil {
		return nil, err
	}
	_, err = b.Navigate(ctx, "", url)
	return b, err
}

func login(ctx context.Context, s *browser.Seam, f Fixture) (browser.Browser, browser.Snapshot, error) {
	b, err := opened(ctx, s, f.Login)
	if err != nil {
		return nil, browser.Snapshot{}, err
	}
	sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
	return b, sn, err
}

// plain is a ref of sn that is not a credential field.
func plain(sn browser.Snapshot) string {
	for _, r := range sn.Refs {
		if !slices.Contains(sn.Credential, r) {
			return r
		}
	}
	return ""
}

func want(err error, r herr.Reason) error {
	if herr.Kind(err) != r {
		return fmt.Errorf("got %v, want %s", err, r)
	}
	return nil
}

// Check runs every case, each with a fresh seam and provider, and returns the
// failures by case name; none means the provider conforms.
func Check(ctx context.Context, su Suite) map[string]error {
	failed := map[string]error{}
	for _, c := range Cases {
		if err := runCase(ctx, su, c); err != nil {
			failed[c.Name] = err
		}
	}
	return failed
}

func runCase(ctx context.Context, su Suite, c Case) error {
	if su.Options.Config.Mode == browser.ModeAttach {
		return errors.New("the suite runs in launch mode")
	}
	s, err := browser.New(su.Options)
	if err != nil {
		return err
	}
	release, err := s.Register(su.New())
	if err != nil {
		return err
	}
	defer release()
	return c.Run(ctx, s, su.Fixture)
}

// Run runs every case as a subtest of t.
func Run(t *testing.T, su Suite) {
	t.Helper()
	for _, c := range Cases {
		t.Run(c.Name, func(t *testing.T) {
			if err := runCase(t.Context(), su, c); err != nil {
				t.Fatal(err)
			}
		})
	}
}
