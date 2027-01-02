//go:build scenario

package scenarios

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// analyticsCatalogue is the declared analytics catalogue (ui/usage, C175): each
// event's fields and every value each may take. The scenario restates it, so a
// change to the catalogue fails here until the row is read again.
var analyticsCatalogue = map[string]map[string][]string{
	"ui.page_view": {"view": {"about", "directory", "files", "gallery", "home", "import", "inspector", "keymap", "other", "schedules", "session", "settings", "setup", "side", "team", "trajectory"}},
	"ui.shortcut":  {"command": {"composer.newline", "composer.send", "composer.submit", "nav.focus", "custom"}},
}

// reportResource are the five resource attributes a report record carries
// (host/telemetry/report).
var reportResource = []string{"dsh.installation.id", "host.arch", "os.type", "service.name", "service.version"}

// TestAnalyticsSendsExactlyTheDeclaredCatalog is DH-E-HOST-12 (Stage 11.2, step
// 58.18; M5-ENV-2): opting in to analytics sends exactly the declared catalog
// and nothing else.
//
// Given a fresh home whose every request goes through service:tls-proxy (a
// per-run CA) and whose M5 kinds all point at service:recording-collector,
// with the reporter and usage counting mounted, and analytics turned on in the
// sharing page. When the owner uses the page for one scripted session (pages
// opened, a prompt sent with Ctrl+Enter) and then opts out and uses it again.
// Then the set of captured event names equals the declared catalog, each record
// carries only enumerated fields and the five resource attributes, the home's
// installation identifier exists once the first record is accepted and is the
// one every record names, and nothing arrives after opt-out.
//
// TEC-3 preflight: a probe event sent through the proxy (its CA loaded and a
// probe request captured) reaches the collector; the chromium preflight passes.
// An input the run lacks records "dropped (environment unavailable:
// <service>)" and a failing probe "fail (preflight: <service>)", each with the
// preflight record; neither skips.
//
// Cleanup: DSH_SCENARIO_HOST12_CLEANUP (over {keep}) stops the collector and
// the proxy and deletes the collector's file, keeping it when the scenario
// failed (an undeclared field arrived); the home is removed with the test.
//
// Inputs: the proxy and collector inputs of DH-E-HOST-3, the
// DSH_SCENARIO_M5_ROUTE/MODEL/MODEL_HOST/LAYER route inputs and
// DSH_SCENARIO_HOST12_CLEANUP.
//
//dsh:scenario DH-E-HOST-12
func TestAnalyticsSendsExactlyTheDeclaredCatalog(t *testing.T) {
	scenario.Run(t, "DH-E-HOST-12", scenario.Needs{Bin: true, Deadline: time.Hour}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_HOST12_CLEANUP", "stops the collector and the proxy and deletes the collector's file; {keep} is true when the file is kept")
		proxy := preflightTLSProxy(t)
		col := preflightCollector(t, proxy)
		drive := m5Chromium(t, s)
		r := m5RouteInputs(t, s, proxy)

		_, origin := m5Launch(t, s, drive, proxy.env(), r.layer, writeLayer(t, reportLayer(col.url)))
		if id := identityID(t, s.Home); id != "" {
			t.Fatalf("a fresh home holds the installation identifier %s before analytics is on", id)
		}
		drive.openSharing(t, origin)
		drive.toggleKind(t, origin, "sharing-analytics-switch", "sharing-analytics", "on")

		sid := useThePage(t, drive, origin, s.Workspace, r, "", "Say hello.")
		var got []otlpRecord
		waitUntil(t, 5*time.Minute, "every declared analytics event at the collector", func() bool {
			got = col.records(t, col.mark)
			return slices.Equal(eventNames(got), slices.Sorted(maps.Keys(analyticsCatalogue)))
		})
		id := identityID(t, s.Home)
		if id == "" {
			t.Fatal("records were accepted but the home holds no installation identifier")
		}
		for _, rec := range got {
			checkDeclared(t, rec, id)
		}

		drive.openSharing(t, origin)
		drive.toggleKind(t, origin, "sharing-analytics-switch", "sharing-analytics", "off")
		mark := fileMark(t, col.file)
		useThePage(t, drive, origin, s.Workspace, r, sid, "Name a colour.")
		// The no-send window the row watches: past the reporter's flush interval,
		// a record accepted after opt-out would have arrived.
		hold(t, 2*time.Minute)
		if after := strings.TrimSpace(col.since(t, mark)); after != "" {
			t.Errorf("requests arrived after opting out of analytics:\n%s", after)
		}
	})
}

// useThePage opens the shell's pages and sends text with Ctrl+Enter (the
// composer.send shortcut) in session sid, or in a new one when sid is "",
// waiting for the turn; it returns the session.
func useThePage(t *testing.T, drive *chromium, origin, dir string, r m5Route, sid, text string) string {
	t.Helper()
	for _, path := range []string{"/", "/settings", "/ui/keymap"} {
		if err := drive.active(t).Navigate(origin + path); err != nil {
			t.Fatalf("opening %s: %v", path, err)
		}
	}
	if sid == "" {
		sid = drive.newSessionOn(t, origin, dir, r.route, r.model)
	} else {
		drive.openSession(t, origin, sid)
	}
	b := drive.active(t)
	if err := b.SendKeys("#composer-text", text); err != nil {
		t.Fatalf("typing the prompt: %v", err)
	}
	if err := b.PressChord("Ctrl+Enter"); err != nil {
		t.Fatalf("sending the prompt with Ctrl+Enter: %v", err)
	}
	waitUntil(t, 10*time.Minute, "the turn "+text+" ends", func() bool {
		drive.openSession(t, origin, sid)
		var busy bool
		drive.eval(t, `!!document.getElementById('composer-cancel')`, &busy)
		return !busy
	})
	return sid
}

// eventNames are the distinct event names of recs, sorted.
func eventNames(recs []otlpRecord) []string {
	var out []string
	for _, r := range recs {
		if !slices.Contains(out, r.Event) {
			out = append(out, r.Event)
		}
	}
	slices.Sort(out)
	return out
}

// checkDeclared fails unless rec is a declared analytics event carrying only
// its declared fields, each an enumerated value, and exactly the five resource
// attributes, naming installation id.
func checkDeclared(t *testing.T, rec otlpRecord, id string) {
	t.Helper()
	fields, ok := analyticsCatalogue[rec.Event]
	if !ok {
		t.Errorf("an undeclared event %q arrived: %+v", rec.Event, rec)
		return
	}
	if !slices.Equal(slices.Sorted(maps.Keys(rec.Attrs)), slices.Sorted(maps.Keys(fields))) {
		t.Errorf("event %s carries fields %v, want exactly %v", rec.Event, slices.Sorted(maps.Keys(rec.Attrs)), slices.Sorted(maps.Keys(fields)))
	}
	for k, raw := range rec.Attrs {
		if v := attrString(raw); !slices.Contains(fields[k], v) {
			t.Errorf("event %s field %s is %s, not one of %v", rec.Event, k, raw, fields[k])
		}
	}
	if got := slices.Sorted(maps.Keys(rec.Resource)); !slices.Equal(got, reportResource) {
		t.Errorf("event %s carries resource attributes %v, want exactly %v", rec.Event, got, reportResource)
	}
	if got := attrString(rec.Resource["dsh.installation.id"]); got != id {
		t.Errorf("event %s names installation %q, want the home's %s", rec.Event, got, id)
	}
}

// attrString is an OTLP/JSON attribute value's string, "" when it is not one.
func attrString(raw string) string {
	var v struct {
		StringValue string `json:"stringValue"`
	}
	_ = json.Unmarshal([]byte(raw), &v)
	return v.StringValue
}
