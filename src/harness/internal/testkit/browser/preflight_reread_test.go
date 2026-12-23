package browser

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// A browser whose first `--version` run says nothing in time is still told too old
// when its headless start fails, and unavailable when it is at the floor: a loaded
// machine does not turn one reason into the other, nor stretch the preflight.
func TestPreflightReadsASlowVersionAgain(t *testing.T) {
	bin := stub(t)
	for _, c := range []struct {
		name  string
		major int
		want  herr.Reason
	}{
		{"too old", MinMajor - 1, ReasonTooOld},
		{"at the floor", MinMajor, ReasonUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(EnvBrowser, bin)
			t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(c.major)+".0.7000.1")
			t.Setenv("DSH_STUBBROWSER_VERSION_HANG", filepath.Join(t.TempDir(), "hung"))
			start := time.Now()
			info, err := Preflight(t.Context())
			if took := time.Since(start); took > 11*time.Second {
				t.Errorf("the preflight took %s, want within 11s", took)
			}
			wantReason(t, err, c.want)
			if c.major < MinMajor && info.Major != c.major {
				t.Errorf("info %+v, want major %d", info, c.major)
			}
		})
	}
}
