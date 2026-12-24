//go:build scenario

package scenarios

import (
	"net/http"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// xshare2Report is what one phase of DSH_SCENARIO_XSHARE2_UI reports. A pointer
// is a fact its phase must report: nil fails the phase, never passes it.
type xshare2Report struct {
	Share          string         `json:"share"`          // the share the phase created and joined
	StreamEnded    *bool          `json:"streamEnded"`    // the viewer's stream ended
	ViewerStatus   int            `json:"viewerStatus"`   // the viewer's next request with its cookie
	OwnerBadge     *bool          `json:"ownerBadge"`     // the owner's page shows a badge
	OwnerStreaming *bool          `json:"ownerStreaming"` // the owner's open page showed an event sent after the edit
	ShareRoutes    map[string]int `json:"shareRoutes"`    // each of the seven share routes' status for the owner
	Audit          []xshareAudit  `json:"audit"`          // the share audit page's rows
	Second         *xshare2Second `json:"second"`         // phase "second"
}

// xshare2Second is what the second host answered about the first host's share.
type xshare2Second struct {
	BadgeShare   string `json:"badgeShare"`   // the share its session page names in the badge
	ReadOnly     *bool  `json:"readOnly"`     // that badge is drawn with no stop control
	StopStatus   int    `json:"stopStatus"`   // its answer to stopping that share
	StillWatched *bool  `json:"stillWatched"` // afterwards the viewer's stream on the first host still delivers
}

// TestShareEndsByItself is the DH-E-XSHARE-2 scenario
// (docs/harness/areas/x-liveshare-webworker.md; DH-D-XSHARE-2;
// implementation-plan.md Stage 10.1: authored in DH-S-57, run in 58.16 on the
// Linux lane): a share ends by itself on expiry, on a host restart and when the
// feature is disabled in the running host, and a second dsh process on the same
// home shows another host's share but cannot end it.
//
// Given DH-E-XSHARE-1's setup with a 2-minute default lifetime
// (DSH_SCENARIO_XSHARE2_SHORT_LAYER),
// When (1) a share is created and watched and two minutes pass; (2) a second
// share is watched, the host is killed (testkit/launcher force-stops its tree)
// and started again on the same home and port; (3) a third share is watched and
// the home's layer is rewritten with the entry disabled
// (DSH_SCENARIO_XSHARE2_DISABLED) under the running host; (4) the layer is
// restored, a fourth share is watched, and a second dsh process is started on
// the same home,
// Then (1) the stream ends, the owner's badge goes without a reload, the
// viewer's next request is refused 401 (every refusal of an ended share's cookie
// here is: its browser session is gone) and the audit reason is expired; (2) the
// viewer's cookie is refused after the restart, the owner's page shows no badge
// and the audit records that very share as host-stopped; (3) in the same
// process the viewer's stream ends and its next request is refused, every share
// route answers 404 and the owner's conversation keeps streaming; (4) the
// second process's own page shows the fourth share's badge read-only, its stop
// is refused, and the viewer keeps watching on the first host.
// Cleanup: the home's layer is restored; then xshareCleanup's: every host
// started here is stopped, and one that cannot be stopped has its pid and
// runtime record logged first.
//
// Inputs: xshareInputs; DSH_SCENARIO_XSHARE2_SHORT_LAYER, a layer text;
// DSH_SCENARIO_XSHARE2_DISABLED, DSH_SCENARIO_XSHARE_LAYER's text with the
// x.session-share entry disabled; DSH_SCENARIO_XSHARE2_UI, a command over
// {origin}, {signIn}, {phase} (expire, before-kill, after-restart,
// before-disable, disabled, before-second, second), {share} (the share the
// phase is about, empty when it creates one), {firstOrigin} (the host that
// holds it), {network} (the directory it adds each browser's network log to) and
// {out} that drives the owner and viewer browsers through the
// phase and writes an xshare2Report. The browsers stay open between phases.
//
//dsh:scenario DH-E-XSHARE-2
func TestShareEndsByItself(t *testing.T) {
	scenario.Run(t, "DH-E-XSHARE-2", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Deadline: 30 * time.Minute,
		Env: append(xshareInputs[:len(xshareInputs):len(xshareInputs)],
			"DSH_SCENARIO_XSHARE2_SHORT_LAYER", "DSH_SCENARIO_XSHARE2_DISABLED", "DSH_SCENARIO_XSHARE2_UI"),
	}, func(s *scenario.S) {
		var origin string
		var hosts []*dshHost
		network := xshareKeep(t, s, &hosts)
		stop := xshareCleanup(t, s, &origin, &hosts)
		s.Cleanup(func() {
			// stop runs even when the layer cannot be restored.
			defer stop()
			xshareLayer(t, s, "DSH_SCENARIO_XSHARE_LAYER")
		})
		short := need(t, "DSH_SCENARIO_XSHARE2_SHORT_LAYER", "layer with a 2-minute default share lifetime")
		phase := func(origin, signIn, name, share, firstOrigin string) xshare2Report {
			t.Helper()
			var r xshare2Report
			operatorJSON(t, "DSH_SCENARIO_XSHARE2_UI", "drives the "+name+" phase",
				map[string]string{"origin": origin, "signIn": signIn, "phase": name, "share": share, "firstOrigin": firstOrigin, "network": network}, &r)
			return r
		}
		// watched runs a phase that creates and joins a share, and answers its id.
		watched := func(origin, signIn, name string) (string, xshare2Report) {
			t.Helper()
			r := phase(origin, signIn, name, "", origin)
			if r.Share == "" {
				t.Fatalf("the %s phase named no share", name)
			}
			return r.Share, r
		}

		var signIn string
		var h *dshHost
		origin, signIn, h = xshareHost(t, s, "0", short)
		hosts = append(hosts, h)
		xsharePreflight(t, origin)
		if id, r := watched(origin, signIn, "expire"); !is(r.StreamEnded, true) || !is(r.OwnerBadge, false) || r.ViewerStatus != http.StatusUnauthorized || !xshareEndedAs(r, id, "expired") {
			t.Errorf("(1) expiry: %+v; want the stream ended, no badge, the viewer refused 401 and %s ended expired", r, id)
		}

		killed, _ := watched(origin, signIn, "before-kill")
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
		if a := phase(origin, signIn, "after-restart", killed, origin); a.ViewerStatus != http.StatusUnauthorized || !is(a.OwnerBadge, false) || !xshareEndedAs(a, killed, "host-stopped") {
			t.Errorf("(2) restart: %+v; want the viewer refused 401, no badge and %s ended host-stopped", a, killed)
		}

		third, _ := watched(origin, signIn, "before-disable")
		xshareLayer(t, s, "DSH_SCENARIO_XSHARE2_DISABLED")
		d := phase(origin, signIn, "disabled", third, origin)
		for _, route := range []string{"share.panel", "share.create", "share.stop", "share.stop-all", "share.list", "share.status", "share.join"} {
			if code, ok := d.ShareRoutes[route]; !ok || code != http.StatusNotFound {
				t.Errorf("(3) disabled: %s answered %d (reported %v), want 404", route, code, ok)
			}
		}
		if !is(d.StreamEnded, true) || d.ViewerStatus != http.StatusUnauthorized {
			t.Errorf("(3) disabled: stream ended %v, viewer %d; want ended and refused 401", is(d.StreamEnded, true), d.ViewerStatus)
		}
		if !is(d.OwnerStreaming, true) {
			t.Error("(3) disabled: the owner's conversation did not keep streaming")
		}
		select {
		case <-h.Process.Exited():
			t.Fatalf("(3) the host (pid %d) ended when the entry was disabled, want it to run on", h.Process.Pid())
		default:
		}

		xshareLayer(t, s, "DSH_SCENARIO_XSHARE_LAYER")
		fourth, f := watched(origin, signIn, "before-second")
		if !xshareEndedAs(f, third, "unloaded") {
			t.Errorf("(3) the audit %+v does not record %s ended unloaded", f.Audit, third)
		}
		// The second process has a listener and a launch link of its own: the
		// phase asks that host, not the first, for its badge and its stop.
		secondOrigin, secondSignIn, second := xshareHost(t, s, "0", short)
		hosts = append(hosts, second)
		if secondOrigin == origin {
			t.Fatalf("(4) both dsh processes answer at %s", origin)
		}
		r := phase(secondOrigin, secondSignIn, "second", fourth, origin).Second
		switch {
		case r == nil:
			t.Error("(4) the phase reported nothing about the second process")
		case r.BadgeShare != fourth || !is(r.ReadOnly, true):
			t.Errorf("(4) the second process's badge names %q, read-only %v; want %s read-only", r.BadgeShare, is(r.ReadOnly, true), fourth)
		case r.StopStatus != http.StatusConflict || !is(r.StillWatched, true):
			t.Errorf("(4) stopping %s from the second process answered %d, still watched %v; want 409 and the viewer still watching",
				fourth, r.StopStatus, is(r.StillWatched, true))
		}
	})
}

// is reports whether v was reported and is want.
func is(v *bool, want bool) bool { return v != nil && *v == want }

// xshareEndedAs reports whether r's audit holds share ended for reason.
func xshareEndedAs(r xshare2Report, share, reason string) bool {
	for _, a := range r.Audit {
		if a.Reason == reason && a.Share == share {
			return true
		}
	}
	return false
}
