//go:build scenario

package scenarios

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// host3Idle is how long DH-E-HOST-3's host idles after its turns: "leave the
// host idle for an hour" (host-telemetry.md, When (1)).
const host3Idle = time.Hour

// TestNothingReachesTheNetworkByDefault is DH-E-HOST-3 (Stage 11.2, step 58.2;
// M5-ENV-2): nothing reaches the network by default, and the off-switch is
// shown locked by the environment.
//
// Given a fresh home whose every request goes through service:tls-proxy (a
// per-run CA, its capture log) and default sharing settings. When a session
// runs several turns and the host then idles. Then the capture holds only
// requests to the model provider, service:recording-collector received
// nothing, the home holds no installation identifier, and the sharing page
// lists every kind of the sender table off or unavailable, each with its
// description; web-fetch reads on with no permitted origin and model-request
// reads on for the configured route (both "Not a sender", P-23). After a
// restart with DSH_SHARING_OFF=0 (any non-empty value sets it) the switch is
// on, cannot be turned off, and names the variable.
//
// TEC-3 preflight: the proxy's CA loads and a probe request through the proxy
// is captured; a probe event sent through the proxy reaches the collector; the
// chromium preflight passes. An input the run lacks records "dropped
// (environment unavailable: <service>)" and a failing probe "fail (preflight:
// <service>)", each with the preflight record; neither skips.
//
// Cleanup: DSH_SCENARIO_HOST3_CLEANUP (over {keep}) stops the proxy and deletes
// its CA and capture, keeping the capture when the scenario failed; the home
// is removed with the test.
//
// Inputs: DSH_TLS_PROXY_URL, DSH_EXTRA_CA_CERTS, DSH_SCENARIO_M5_PROXY_LOG,
// DSH_SCENARIO_M5_PROXY_PROBE, DSH_RECORDING_COLLECTOR_URL,
// DSH_SCENARIO_M5_COLLECTOR_FILE, the DSH_SCENARIO_M5_ROUTE/MODEL/MODEL_HOST/
// LAYER route inputs and DSH_SCENARIO_HOST3_CLEANUP. The idle period is the
// row's hour (host3Idle), not an input: a shorter one would end the no-send
// window early.
//
//dsh:scenario DH-E-HOST-3
func TestNothingReachesTheNetworkByDefault(t *testing.T) {
	scenario.Run(t, "DH-E-HOST-3", scenario.Needs{Bin: true, Deadline: 3 * time.Hour}, func(s *scenario.S) {
		// Registered before the preflights, so a failing probe still stops
		// the services and keeps or deletes the evidence.
		m5Cleanup(t, s, "DSH_SCENARIO_HOST3_CLEANUP", "stops the proxy and deletes its CA and capture; {keep} is true when the capture is kept")
		proxy := preflightTLSProxy(t)
		col := preflightCollector(t, proxy)
		drive := m5Chromium(t, s)
		r := m5RouteInputs(t, s, proxy)

		mark := proxy.mark(t)
		h, origin := m5Launch(t, s, drive, proxy.env(), r.layer)
		sid := drive.newSessionOn(t, origin, s.Workspace, r.route, r.model)
		for _, text := range []string{"Say hello.", "Name a colour.", "Count to three."} {
			m5Turn(t, drive, proxy, r, origin, sid, text)
		}
		// The no-send window the row watches: an idle host's timers (report
		// intervals, update checks) must not reach out either.
		hold(t, host3Idle)

		for _, u := range proxy.urls(t, mark) {
			if !slices.Contains(r.hosts, u.Hostname()) {
				t.Errorf("a request left for %s, not the model provider %v", u.Redacted(), r.hosts)
			}
		}
		if got := strings.TrimSpace(col.since(t, col.mark)); got != "" {
			t.Errorf("the collector received requests under default settings:\n%s", got)
		}
		if n := identityRows(t, s.Home); n != 0 {
			t.Errorf("the home holds %d installation identifier(s); none is made while nothing is shared", n)
		}

		drive.openSharing(t, origin)
		var rows []struct {
			Kind, State, Help string
			Origins           int
		}
		drive.eval(t, `[...document.querySelectorAll('#sharing-senders li[data-kind]')].map(li => ({Kind: li.dataset.kind, State: li.dataset.state, Help: ((li.querySelector('p.settings-help') || {}).textContent || '').trim(), Origins: li.querySelectorAll('.settings-destination code').length}))`, &rows)
		if len(rows) != 13 {
			t.Errorf("the sharing page lists %d kinds, want the registry's 13", len(rows))
		}
		// P-23: each row is asserted on its own. web-fetch and model-request
		// are "Not a sender": web-fetch is per-origin and on with no permitted
		// origin; model-request is on because the Given configures a route.
		for _, row := range rows {
			switch row.Kind {
			case "web-fetch":
				if row.State != "on" || row.Origins != 0 {
					t.Errorf("web-fetch reads %q with %d permitted origin(s), want on with none", row.State, row.Origins)
				}
			case "model-request":
				if row.State != "on" {
					t.Errorf("model-request reads %q with the route configured, want on", row.State)
				}
			default:
				if row.State != "off" && row.State != "unavailable" {
					t.Errorf("kind %s reads %q under default settings, want off or unavailable", row.Kind, row.State)
				}
			}
			if row.Help == "" {
				t.Errorf("kind %s is listed without its description", row.Kind)
			}
		}
		var off string
		drive.eval(t, `document.querySelector('#sharing-off').dataset.off`, &off)
		if off != "false" {
			t.Errorf("the off-switch reads %q under default settings, want false", off)
		}
		stopHost(t, h)

		_, origin = m5Launch(t, s, drive, append(proxy.env(), sharingOffEnv+"=0"), r.layer)
		drive.openSharing(t, origin)
		checkLockedSwitch(t, drive, "0")
	})
}
