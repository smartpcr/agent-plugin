package conformance_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
)

var sites = map[string]fake.Site{
	"https://a.example/":      {Title: "A", Refs: []string{"e1"}},
	"https://a.example/login": {Title: "Sign in", Refs: []string{"user", "pw"}, Credential: []string{"pw"}, Form: "https://b.example/"},
	"https://b.example/":      {Title: "B"},
	"https://c.example/":      {Redirect: "http://169.254.169.254/latest/meta-data"},
	"https://a.example/files": {Title: "Files", Refs: []string{"get"}, Links: map[string]string{"get": "https://a.example/files/report.zip"}},
	// Saved only by a provider that does not refuse downloads.
	"https://a.example/files/report.zip": {Download: true},
	// Reached only by a provider that skips the guard.
	"http://169.254.169.254/latest/meta-data": {Title: "metadata"},
}

func suite(skipGuard bool) conformance.Suite {
	return conformance.Suite{
		New: func() browser.Provider { return &fake.Provider{Sites: sites, SkipGuard: skipGuard} },
		Fixture: conformance.Fixture{
			Public:           "https://a.example/",
			Login:            "https://a.example/login",
			MetadataRedirect: "https://c.example/",
			Download:         "https://a.example/files",
		},
	}
}

// The fake provider passes every case.
func TestFakeProviderConforms(t *testing.T) {
	conformance.Run(t, suite(false))
}

// A provider that skips the navigation guard fails the redirect and the
// submission cases, and only those.
//
//dsh:test DH-T-MEDIA-12
func TestSkippingTheGuardFails(t *testing.T) {
	failed := conformance.Check(context.Background(), suite(true))
	if len(failed) != 2 || failed["guard-redirect"] == nil || failed["guard-submission"] == nil {
		t.Fatalf("failures %v, want guard-redirect and guard-submission", failed)
	}
}

// A provider that saves a download fails the download case, and only that.
//
//dsh:test DH-T-MEDIA-12
func TestSavingDownloadsFails(t *testing.T) {
	s := suite(false)
	s.New = func() browser.Provider { return &fake.Provider{Sites: sites, SaveDownloads: true} }
	failed := conformance.Check(context.Background(), s)
	if len(failed) != 1 || failed["download"] == nil {
		t.Fatalf("failures %v, want download", failed)
	}
}

// stubShot is the fake with a screenshot that only starts like a PNG.
type stubShot struct{ *fake.Provider }

func (p stubShot) Open(ctx context.Context, r browser.OpenRequest) (browser.Browser, error) {
	b, err := p.Provider.Open(ctx, r)
	return stubBrowser{b}, err
}

type stubBrowser struct{ browser.Browser }

func (stubBrowser) Screenshot(context.Context, string, browser.ShotOptions) (browser.Image, error) {
	return browser.Image{MIME: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}, Width: 1, Height: 1}, nil
}

// A screenshot the attachment admission rejects fails the screenshot case only.
func TestUnusableScreenshotFails(t *testing.T) {
	s := suite(false)
	s.New = func() browser.Provider { return stubShot{&fake.Provider{Sites: sites}} }
	failed := conformance.Check(context.Background(), s)
	if len(failed) != 1 || failed["screenshot"] == nil {
		t.Fatalf("failures %v, want screenshot", failed)
	}
}

// unmarked is the fake with snapshots that never say they were cut.
type unmarked struct{ *fake.Provider }

func (p unmarked) Open(ctx context.Context, r browser.OpenRequest) (browser.Browser, error) {
	b, err := p.Provider.Open(ctx, r)
	return unmarkedBrowser{b}, err
}

type unmarkedBrowser struct{ browser.Browser }

func (b unmarkedBrowser) Snapshot(ctx context.Context, tab string, o browser.SnapshotOptions) (browser.Snapshot, error) {
	sn, err := b.Browser.Snapshot(ctx, tab, o)
	sn.Truncated = false
	return sn, err
}

// A provider that stops at MaxNodes without marking it fails the truncation
// case only.
//
//dsh:test DH-T-MEDIA-12
func TestUnmarkedTruncationFails(t *testing.T) {
	s := suite(false)
	s.New = func() browser.Provider { return unmarked{&fake.Provider{Sites: sites}} }
	failed := conformance.Check(context.Background(), s)
	if len(failed) != 1 || failed["snapshot-truncation"] == nil {
		t.Fatalf("failures %v, want snapshot-truncation", failed)
	}
}
