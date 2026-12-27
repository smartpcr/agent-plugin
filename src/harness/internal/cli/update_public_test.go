//go:build !dsh_testupdatekey

package cli

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
)

// D-M5-6: a public build trusts no update key, so it has no update source and
// asks no feed, even one that is configured.
func TestAPublicBuildHasNoUpdateSource(t *testing.T) {
	f := updatefeed.New(t, feedKeys(t), updatefeed.Options{})
	for _, args := range [][]string{nil, {"--yes"}, {"--check"}} {
		r := dispatchUpdateRooted(t, nil, reportsVersion("99.0.0"), f.Origin(), args...)
		if r.status != output.Unavailable || !strings.Contains(r.stderr, "no update source") {
			t.Fatalf("%q: status %d, stderr %q", args, r.status, r.stderr)
		}
		if fileSum(t, r.exe) != oldProgramSum {
			t.Fatalf("%q: the program changed", args)
		}
	}
	if got := f.Requests(); len(got) != 0 {
		t.Fatalf("requests = %q; want none", got)
	}
}
