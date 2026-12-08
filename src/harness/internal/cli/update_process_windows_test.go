package cli

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/hostclient"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// procLive is the one live host `<exe> --home home status --json` lists, or
// false when it lists none.
func procLive(t *testing.T, exe, home string) (statusHost, bool) {
	t.Helper()
	h, err := launcher.Run(t, time.Minute, launcher.Program{Argv: []string{exe, "--home", home, "status", "--json"}})
	if err != nil {
		t.Fatalf("dsh status: %v\nstderr:\n%s", err, h.Stderr.String())
	}
	var doc statusDoc
	if err := json.Unmarshal([]byte(h.Stdout.String()), &doc); err != nil {
		t.Fatalf("dsh status --json: %v:\n%s", err, h.Stdout.String())
	}
	for _, s := range doc.Hosts {
		if s.State == hostclient.Live.String() {
			return s, true
		}
	}
	return statusHost{}, false
}

// Scenario "Windows refuses two unsigned builds (P-27)": neither N nor N+1
// carries an Authenticode signature, so no publisher can be compared and
// `dsh update --yes` refuses with update/signature; the copy and the absent
// .previous file are unchanged, and the host started from the copy is the same
// live process. A Windows host prints its launch link only on a console, so the
// host is observed through `dsh status --json` rather than its page.
func TestWindowsRefusesTwoUnsignedBuilds(t *testing.T) {
	n, next := procBuild(t, procN), procBuild(t, procNext)
	exe, home := procCopy(t, n), procHome(t)
	before := fileSum(t, exe)
	host := launcher.Spawn(t, launcher.Program{Argv: []string{exe, "--home", home, "web", "--port", "0", "--no-open"}})
	var was statusHost
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		var ok bool
		was, ok = procLive(t, exe, home)
		select {
		case <-host.Process.Exited():
			return true
		default:
		}
		return ok
	}); err != nil || was.PID != host.Process.Pid() {
		t.Fatalf("the host is not live (%v, %+v):\n%s", err, was, host.Stderr.String())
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
	if now, ok := procLive(t, exe, home); !ok || now.PID != was.PID || !now.StartedAt.Equal(was.StartedAt) {
		t.Fatalf("the host is no longer the same live process: was %+v, now %+v (live %v)", was, now, ok)
	}
}
