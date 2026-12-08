//go:build scenario

package scenarios

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// xshare2Report is what one phase of DSH_SCENARIO_XSHARE2_UI reports.
type xshare2Report struct {
	Share        string         `json:"share"`        // the share the phase created or watched
	StreamEnded  bool           `json:"streamEnded"`  // the viewer's stream ended
	ViewerStatus int            `json:"viewerStatus"` // the viewer's next request with its cookie
	ShareRoutes  map[string]int `json:"shareRoutes"`  // each share route's status (phase "disabled")
	Audit        []xshareAudit  `json:"audit"`        // the share audit page's rows
	Live         int            `json:"live"`         // shares the second process lists (phase "second")
}

// TestShareEndsByItself is the DH-E-XSHARE-2 scenario
// (docs/harness/areas/x-liveshare-webworker.md; DH-D-XSHARE-2;
// implementation-plan.md Stage 10.1: authored in DH-S-57, run in 58.16 on the
// Linux lane): a share ends by itself on expiry, on a host restart and when the
// feature is disabled, and a second dsh process on the same home sees none.
//
// Given DH-E-XSHARE-1's setup with a 2-minute default lifetime
// (DSH_SCENARIO_XSHARE2_SHORT_LAYER),
// When (1) a share is created and watched and two minutes pass; (2) a second
// share is watched, the host is killed (testkit/launcher force-stops its tree)
// and started again on the same home and port; (3) the host is started with the entry disabled
// (DSH_SCENARIO_XSHARE2_OFF_LAYER) and the viewer retries; (4) a second dsh
// process is started on the same home while the restarted host has a share,
// Then (1) the stream ends, the viewer's next request is refused and the audit
// reason is expired; (2) the viewer's cookie is refused after the restart and
// the audit records that very share as host-stopped; (3) every share route answers 404 and the
// viewer is refused; (4) the second process lists no live share and cannot end
// the first host's share.
// Cleanup: xshareCleanup's; every host started here is stopped, and one that
// cannot be stopped has its pid and runtime record logged first.
//
// Inputs: xshareInputs; DSH_SCENARIO_XSHARE2_SHORT_LAYER and
// DSH_SCENARIO_XSHARE2_OFF_LAYER, layer texts; DSH_SCENARIO_XSHARE2_UI, a
// command over {origin}, {signIn}, {phase} (expire, before-kill, after-restart,
// disabled, second) and {out} that drives the owner and viewer browsers through
// the phase and writes an xshare2Report.
//
//dsh:scenario DH-E-XSHARE-2
func TestShareEndsByItself(t *testing.T) {
	scenario.Run(t, "DH-E-XSHARE-2", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Deadline: 30 * time.Minute,
		Env: append(xshareInputs[:len(xshareInputs):len(xshareInputs)],
			"DSH_SCENARIO_XSHARE2_SHORT_LAYER", "DSH_SCENARIO_XSHARE2_OFF_LAYER", "DSH_SCENARIO_XSHARE2_UI"),
	}, func(s *scenario.S) {
		var origin string
		var hosts []*dshHost
		s.Cleanup(xshareCleanup(t, s, &origin, &hosts))
		short := need(t, "DSH_SCENARIO_XSHARE2_SHORT_LAYER", "layer with a 2-minute default share lifetime")
		phase := func(origin, signIn, name string) xshare2Report {
			t.Helper()
			var r xshare2Report
			operatorJSON(t, "DSH_SCENARIO_XSHARE2_UI", "drives the "+name+" phase",
				map[string]string{"origin": origin, "signIn": signIn, "phase": name}, &r)
			return r
		}

		origin, signIn, h := xshareHost(t, s, "0", short)
		hosts = append(hosts, h)
		xsharePreflight(t, origin)
		if r := phase(origin, signIn, "expire"); !r.StreamEnded || r.ViewerStatus < 400 || !xshareEnded(r, "expired") {
			t.Errorf("(1) expiry: stream ended %v, viewer %d, audit %+v; want ended, refused, reason expired", r.StreamEnded, r.ViewerStatus, r.Audit)
		}

		r := phase(origin, signIn, "before-kill")
		if r.Share == "" {
			t.Fatal("(2) the before-kill phase named no share")
		}
		// A crash, not a shutdown: testkit/launcher force-stops the whole tree,
		// so no component disposal records the share as unloaded; the restart
		// on the same home and port (the audit's listener origin) must then
		// record that share as host-stopped.
		port := xsharePort(t, origin)
		if err := h.Host.Stop(); err != nil {
			t.Fatalf("(2) killing the host (pid %d): %v", h.Process.Pid(), err)
		}
		origin, signIn, h = xshareHost(t, s, port, short)
		hosts = append(hosts, h)
		if a := phase(origin, signIn, "after-restart"); a.ViewerStatus < 400 || !xshareEndedAs(a, r.Share, "host-stopped") {
			t.Errorf("(2) restart: viewer %d, audit %+v; want refused and %s ended host-stopped", a.ViewerStatus, a.Audit, r.Share)
		}

		second := launcher.Spawn(t, launcher.Program{Argv: []string{s.Bin, "--home", s.Home, "web", "--port", "0", "--no-open"}, Env: []string{"DSH_HOME=" + s.Home}})
		if l := phase(origin, signIn, "second"); l.Live != 0 {
			t.Errorf("(4) a second dsh process on the same home lists %d live shares, want none: live state is in memory only", l.Live)
		}
		if err := second.Stop(); err != nil {
			t.Errorf("(4) the second dsh process (pid %d) cannot be stopped: %v; its runtime record is under %s", second.Process.Pid(), err, filepath.Join(s.Home, "run"))
		}

		if err := terminate(t, h); err != nil || !h.Await(time.Minute) {
			t.Fatalf("(3) stopping the host (pid %d) before disabling the entry: %v", h.Process.Pid(), err)
		}
		origin, signIn, h = xshareHost(t, s, port, need(t, "DSH_SCENARIO_XSHARE2_OFF_LAYER", "layer disabling x.session-share"))
		hosts = append(hosts, h)
		d := phase(origin, signIn, "disabled")
		for _, route := range []string{"share.panel", "share.create", "share.list", "share.status", "share.join"} {
			if code, ok := d.ShareRoutes[route]; !ok || code != http.StatusNotFound {
				t.Errorf("(3) disabled: %s answered %d (reported %v), want 404", route, code, ok)
			}
		}
		if d.ViewerStatus < 400 {
			t.Errorf("(3) disabled: the viewer's request answered %d, want a refusal", d.ViewerStatus)
		}
	})
}

// xshareEnded reports whether r's audit holds a share ended for reason.
func xshareEnded(r xshare2Report, reason string) bool { return xshareEndedAs(r, "", reason) }

// xshareEndedAs reports whether r's audit holds share (any, when empty) ended
// for reason.
func xshareEndedAs(r xshare2Report, share, reason string) bool {
	for _, a := range r.Audit {
		if a.Reason == reason && (share == "" || a.Share == share) {
			return true
		}
	}
	return false
}
