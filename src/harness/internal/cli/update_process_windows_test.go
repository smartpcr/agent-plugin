package cli

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// procStartHost starts the host on a pseudoconsole; stop closes it, which the
// host receives as CTRL_CLOSE_EVENT, its SIGTERM.
func procStartHost(t *testing.T, exe, home string) *procHost {
	t.Helper()
	return procStartInTerminal(t, exe, home, func(term *subprocess.Terminal) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return term.PTY().Hangup(ctx)
	})
}

// Scenario "Windows refuses two unsigned builds (P-27)": neither N nor N+1
// carries an Authenticode signature, so no publisher can be compared and
// `dsh update --yes` refuses with update/signature; the copy and the absent
// .previous file are unchanged, and the host started from the copy, still
// answering the same signed-in session, reports N with no restart pending.
func TestWindowsRefusesTwoUnsignedBuilds(t *testing.T) {
	n, next := procBuild(t, procN), procBuild(t, procNext)
	exe, home := procCopy(t, n), procHome(t)
	before := fileSum(t, exe)
	host := procStartHost(t, exe, home)
	if rel, restart := host.about(); rel != procN || restart {
		t.Fatalf("before the update the host reports %q, restart pending %v", rel, restart)
	}

	code, out := procUpdate(t, exe, procFeed(t, updatefeed.Valid, procNext, next))
	if code == 0 || !strings.Contains(out, string(update.ReasonSignature)) {
		t.Fatalf("exit %d, want a refusal naming %s:\n%s", code, update.ReasonSignature, out)
	}
	if fileSum(t, exe) != before {
		t.Fatal("the program file changed")
	}
	if _, err := os.Stat(exe + ".previous"); !os.IsNotExist(err) {
		t.Fatalf("a .previous file was left: %v", err)
	}
	if rel, restart := host.about(); rel != procN || restart {
		t.Fatalf("after the refusal the host reports %q, restart pending %v; want %s and none", rel, restart, procN)
	}
}
