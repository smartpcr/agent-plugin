//go:build scenario

package scenarios

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestTheSharingPageTurnsEachKindOnAndOff is DH-E-UISET-2 (Stage 11.2, step
// 58.2; M5-ENV-2): the sharing page turns each kind on and off against a
// recording collector, and the off-switch stops all of them.
//
// Given a fresh home whose every request goes through service:tls-proxy (its
// capture holds each request's body), whose M5 kinds all point at
// service:recording-collector, with the reporter and usage counting mounted,
// and a real model route. When (1) the sharing page is opened and one turn
// runs; (2) analytics is turned on and the UI used; (3) analytics is turned
// off, session-log upload (session-log-contribution) on, and a turn runs; (4)
// the off-switch is set and a turn runs; (5) the host restarts with
// DSH_SHARING_OFF=1 and the page is opened. Then (1) every switch is off and
// the collector saw nothing; (2) only declared analytics events arrive; (3)
// the model request carries the session's log lines and the collector saw
// nothing (each kind on alone sends only its own); (4) nothing further
// arrives, no log line rides the model request, and every row reads "stopped
// by the switch"; (5) the switch is on, disabled, and names the variable.
//
// TEC-3 preflight: browser.Require's checks (chromium); a probe event sent
// through the proxy (its CA loaded and a probe request captured) reaches the
// collector. An input the run lacks records "dropped (environment
// unavailable: <service>)" and a failing probe "fail (preflight: <service>)",
// each with the preflight record; neither skips.
//
// Cleanup: DSH_SCENARIO_UISET2_CLEANUP (over {keep}) stops the collector and
// the proxy and deletes their files, keeping the collector's file when an
// assertion failed; the host is stopped and the home removed with the test.
//
// Inputs: the proxy and collector inputs of DH-E-HOST-3, the
// DSH_SCENARIO_M5_ROUTE/MODEL/MODEL_HOST/LAYER route inputs,
// DSH_SCENARIO_UISET2_LOG_LINE (a regular expression a session-log line
// matches in a model request's body, and nothing else there does) and
// DSH_SCENARIO_UISET2_CLEANUP.
//
//dsh:scenario DH-E-UISET-2
func TestTheSharingPageTurnsEachKindOnAndOff(t *testing.T) {
	scenario.Run(t, "DH-E-UISET-2", scenario.Needs{Bin: true, Deadline: time.Hour}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_UISET2_CLEANUP", "stops the collector and the proxy and deletes their files; {keep} is true when the collector's file is kept")
		drive := m5Chromium(t, s)
		proxy := preflightTLSProxy(t)
		col := preflightCollector(t, proxy)
		logLine, err := regexp.Compile(need(t, "DSH_SCENARIO_UISET2_LOG_LINE", "a regular expression only a session-log line matches in a model request"))
		if err != nil {
			t.Fatalf("DSH_SCENARIO_UISET2_LOG_LINE: %v", err)
		}
		r := m5RouteInputs(t, s, proxy)
		h, origin := m5Launch(t, s, drive, proxy.env(), r.layer, writeLayer(t, reportLayer(col.url)))

		// (1) Every switch off; a turn sends the collector nothing.
		drive.openSharing(t, origin)
		// P-23: web-fetch (per-origin, no origin permitted) and model-request
		// (the Given's route) are "Not a sender" and read on.
		for kind, state := range drive.sharingRows(t) {
			switch kind {
			case "web-fetch", "model-request":
				if state != "on" {
					t.Errorf("(1) kind %s reads %q on a fresh home with the route configured, want on", kind, state)
				}
			default:
				if state != "off" && state != "unavailable" {
					t.Errorf("(1) kind %s reads %q on a fresh home, want off", kind, state)
				}
			}
		}
		sid := drive.newSessionOn(t, origin, s.Workspace, r.route, r.model)
		pm := proxy.mark(t)
		m5Turn(t, drive, proxy, r, origin, sid, "Say hello.")
		if got := strings.TrimSpace(col.since(t, col.mark)); got != "" {
			t.Errorf("(1) the collector received a request with every switch off:\n%s", got)
		}
		if logLine.MatchString(proxy.since(t, pm)) {
			t.Error("(1) a model request carried session-log lines with session-log upload off")
		}

		// (2) Analytics alone: only declared events. records refuses any
		// request that is not a report record batch, so nothing else was sent.
		drive.openSharing(t, origin)
		drive.toggleKind(t, origin, "sharing-analytics-switch", "sharing-analytics", "on")
		useThePage(t, drive, origin, s.Workspace, r, sid, "Name a colour.")
		var recs []otlpRecord
		waitUntil(t, 5*time.Minute, "(2) analytics events at the collector", func() bool {
			recs = col.records(t, col.mark)
			return len(recs) > 0
		})
		id := identityID(t, s.Home)
		for _, rec := range recs {
			checkDeclared(t, rec, id)
		}

		// (3) Session-log upload alone: the lines ride the model request.
		drive.openSharing(t, origin)
		drive.toggleKind(t, origin, "sharing-analytics-switch", "sharing-analytics", "off")
		drive.toggleKind(t, origin, "sharing-session-log-contribution-switch", "sharing-session-log-contribution", "on")
		cm, pm := fileMark(t, col.file), proxy.mark(t)
		m5Turn(t, drive, proxy, r, origin, sid, "Count to three.")
		if !logLine.MatchString(proxy.since(t, pm)) {
			t.Errorf("(3) with session-log upload on, no model request carried a line matching %s", logLine)
		}
		if got := strings.TrimSpace(col.since(t, cm)); got != "" {
			t.Errorf("(3) the collector received a request with only session-log upload on:\n%s", got)
		}

		// (4) The off-switch stops everything.
		drive.openSharing(t, origin)
		drive.toggleKind(t, origin, "sharing-off-switch", "sharing-off", "true")
		for kind, state := range drive.sharingRows(t) {
			if state != "stopped" {
				t.Errorf("(4) kind %s reads %q with the off-switch on, want stopped", kind, state)
			}
		}
		cm, pm = fileMark(t, col.file), proxy.mark(t)
		// The switch withholds the model-request permit: the turn is refused,
		// and no model request may go out to wait for.
		m5RefusedTurn(t, drive, origin, sid, "Name a fruit.")
		useThePage(t, drive, origin, s.Workspace, r, sid, "Name a tree.")
		// The no-send window the row watches: past the reporter's flush
		// interval, a record let through would have arrived.
		hold(t, 2*time.Minute)
		if got := strings.TrimSpace(col.since(t, cm)); got != "" {
			t.Errorf("(4) the collector received a request with the off-switch on:\n%s", got)
		}
		if got := urlsIn(proxy.since(t, pm)); len(got) != 0 {
			t.Errorf("(4) %d request(s) left through the proxy with the off-switch on: %v", len(got), got)
		}
		stopHost(t, h)

		// (5) The environment locks the switch.
		_, origin = m5Launch(t, s, drive, append(proxy.env(), sharingOffEnv+"=1"), r.layer, writeLayer(t, reportLayer(col.url)))
		drive.openSharing(t, origin)
		checkLockedSwitch(t, drive, "1")
	})
}
