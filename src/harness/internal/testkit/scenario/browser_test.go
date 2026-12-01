package scenario

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
)

// TestMain runs the tests through dshbin, which builds the stub browser once per
// test binary and removes it when the tests end.
func TestMain(m *testing.M) { dshbin.Main(m) }

// stubBrowser is internal/testkit/browser's stub Chromium: `--version` prints
// DSH_STUBBROWSER_VERSION; a headless start exits at once, or never answers the
// DevTools pipe with DSH_STUBBROWSER_HANG=1.
func stubBrowser(t *testing.T) string {
	t.Helper()
	return dshbin.Program(t, "./internal/testkit/browser/testdata/stubbrowser")
}

// OpenBrowser without a usable Chromium -- none at DSH_BROWSER, one below the
// version floor, one that exits or hangs on its headless start -- fails t once
// with the preflight's reason and never skips it (M3-C-15); it does not return.
func TestOpenBrowserFailsAndNeverSkipsWithoutAUsableChromium(t *testing.T) {
	stub := stubBrowser(t)
	floor := strconv.Itoa(browser.MinMajor) + ".0.7000.1"
	cases := []struct {
		name, path, version, hang string
		reason                    string
	}{
		{"missing", filepath.Join(t.TempDir(), "no-such-chromium"), "", "", string(browser.ReasonUnavailable)},
		{"too old", stub, strconv.Itoa(browser.MinMajor-1) + ".0.7000.1", "", string(browser.ReasonTooOld)},
		{"exits on start", stub, floor, "", string(browser.ReasonUnavailable)},
		{"hangs on start", stub, floor, "1", string(browser.ReasonStartTimeout)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(browser.EnvBrowser, c.path)
			t.Setenv("DSH_STUBBROWSER_VERSION", c.version)
			t.Setenv("DSH_STUBBROWSER_HANG", c.hang)
			r := &recorder{TB: t}
			returned := false
			r.run(func() {
				OpenBrowser(r, filepath.Join(t.TempDir(), "profile"))
				returned = true
			})
			if returned {
				t.Error("OpenBrowser returned without a usable Chromium")
			}
			if r.Skipped() {
				t.Errorf("OpenBrowser skipped: %q", r.skips)
			}
			if len(r.failures) != 1 || !strings.Contains(r.failures[0], c.reason) {
				t.Errorf("failures %q, want one naming %s", r.failures, c.reason)
			}
		})
	}
}
