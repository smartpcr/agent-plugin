//go:build !windows || dsh_testsign

package cli

import (
	"context"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// stop asks the host to end and waits for it, so its home can be started again.
func (p *procHost) stop() {
	p.t.Helper()
	if err := p.end(); err != nil {
		p.t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-time.After(time.Minute):
		p.t.Fatal("the host did not end within a minute of being asked to")
	}
}

// procSwapKeepsTheImage is the full swap of the swap proofs: start a host from a
// copy of n, `dsh update --yes` it to next from the valid feed, and check that
// the file is next with n beside it as .previous, that the running host still
// reports N with RestartPending, and that once restarted it reports N+1. start
// starts a host from a program file and home. It logs the build id the host
// reports before the update, after it and after the restart (the evidence the
// manual rows of P-27 quote).
func procSwapKeepsTheImage(t *testing.T, n, next string, start func(t *testing.T, exe, home string) *procHost) {
	t.Helper()
	exe, home := procCopy(t, n), procHome(t)
	host := start(t, exe, home)
	rel, restart := host.about()
	t.Logf("build id before the update: %s (restart pending %v, program sha256 %s)", rel, restart, fileSum(t, exe))
	if rel != procN || restart {
		t.Fatalf("before the update the host reports %q, restart pending %v", rel, restart)
	}

	code, out := procUpdate(t, exe, procFeed(t, updatefeed.Valid, procNext, next))
	if code != 0 {
		t.Fatalf("dsh update exited %d:\n%s", code, out)
	}
	if fileSum(t, exe) != fileSum(t, next) {
		t.Fatal("the program file is not N+1")
	}
	if fileSum(t, exe+".previous") != fileSum(t, n) {
		t.Fatal("the .previous file is not N")
	}
	// The page reads the program file's image on each request; the watcher's
	// notification follows within update.ImagePoll.
	ctx, cancel := context.WithTimeout(t.Context(), 2*update.ImagePoll)
	defer cancel()
	err := procwait.Poll(ctx, func() bool { rel, restart = host.about(); return restart })
	t.Logf("build id after the update: %s (restart pending %v, program sha256 %s)", rel, restart, fileSum(t, exe))
	if err != nil || rel != procN {
		t.Fatalf("after the swap the running host reports %q, restart pending %v; want %s and pending", rel, restart, procN)
	}

	host.stop()
	again := start(t, exe, home)
	rel, restart = again.about()
	t.Logf("build id after the restart: %s (restart pending %v)", rel, restart)
	if rel != procNext || restart {
		t.Fatalf("after the restart the host reports %q, restart pending %v; want %s", rel, restart, procNext)
	}
}
