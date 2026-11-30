//go:build scenario

package scenarios

import (
	"slices"
	"strings"
	"testing"

	//lint:ignore scenarioimport checks DH-E-BUNDLE-3's reading of the browser lane driver's resource log (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// TestEgressHostReadsEachLogForm pins the host DH-E-BUNDLE-3 reads from each
// proxy log line form, and that a line naming no host is not read as one.
func TestEgressHostReadsEachLogForm(t *testing.T) {
	for _, tc := range []struct {
		line, host string
		ok         bool
	}{
		{"api.anthropic.com", "api.anthropic.com", true},
		{"  API.Anthropic.COM.  ", "api.anthropic.com", true},
		{"api.anthropic.com:443", "api.anthropic.com", true},
		{"CONNECT api.anthropic.com:443 HTTP/1.1", "api.anthropic.com", true},
		{"connect api.anthropic.com:443", "api.anthropic.com", true},
		{"https://api.anthropic.com/v1/messages", "api.anthropic.com", true},
		{"POST https://api.anthropic.com/v1/messages 200", "api.anthropic.com", true},
		{"https://api.anthropic.com@evil.example/", "evil.example", true},
		{"[2001:db8::1]:443", "2001:db8::1", true},
		{"2001:db8::1", "2001:db8::1", true},
		{"", "", false},
		{"GET", "", false},
		{"api.anthropic.com/v1/messages", "", false},
		{"user@evil.example", "", false},
		{"2026-11-30T05:00:00Z api.anthropic.com", "", false},
		{"api.anthropic.com:notaport:", "", false},
		{"host:", "", false},
	} {
		host, ok := egressHost(tc.line)
		if host != tc.host || ok != tc.ok {
			t.Errorf("egressHost(%q) = %q, %v; want %q, %v", tc.line, host, ok, tc.host, tc.ok)
		}
	}
}

// TestEgressAllowedMatchesWholeHosts is the bypass the substring check let
// through: a host that only contains an allowed one is egress.
func TestEgressAllowedMatchesWholeHosts(t *testing.T) {
	allowed := []string{"api.anthropic.com", " *.claude.ai ", "Statsig.Anthropic.com."}
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"api.anthropic.com", true},
		{"API.ANTHROPIC.COM.", true},
		{"statsig.anthropic.com", true},
		{"a.claude.ai", true},
		{"x.y.claude.ai", true},
		{"claude.ai", false},
		{"evilclaude.ai", false},
		{"api.anthropic.com.attacker.net", false},
		{"attacker-api.anthropic.com", false},
		{"anthropic.com", false},
		{"", false},
	} {
		if got := egressAllowed(tc.host, allowed); got != tc.want {
			t.Errorf("egressAllowed(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
	if egressAllowed("anything", []string{"", "*."}) {
		t.Errorf("an empty or bare wildcard entry allowed a host")
	}
}

// TestOffLoopbackListsEveryRemoteAsset pins which page requests count as
// fetched from off the loopback host.
func TestOffLoopbackListsEveryRemoteAsset(t *testing.T) {
	reqs := []browser.Request{
		{Method: "GET", URL: "http://127.0.0.1:4100/"},
		{Method: "GET", URL: "http://127.0.0.1:4100/assets/app.js"},
		{Method: "GET", URL: "http://127.5.6.7:80/a.css"},
		{Method: "GET", URL: "http://[::1]:4100/live"},
		{Method: "GET", URL: "ws://localhost:4100/socket"},
		{Method: "GET", URL: "http://LOCALHOST./x"},
		{Method: "GET", URL: "data:image/png;base64,AAAA"},
		{Method: "GET", URL: "blob:http://127.0.0.1:4100/1234"},
		{Method: "GET", URL: "about:blank"},
		{Method: "GET", URL: "https://fonts.googleapis.com/css2?family=Inter"},
		{Method: "GET", URL: "http://localhost.attacker.net/x.js"},
		{Method: "GET", URL: "http://127.0.0.1.nip.io/x.js"},
		{Method: "GET", URL: "http://10.0.0.5:4100/x.js"},
		{Method: "GET", URL: "ftp://127.0.0.1/x"},
		{Method: "GET", URL: "chrome-extension://abc/x.js"},
		{Method: "GET", URL: "http://%zz/"},
	}
	want := []string{
		"GET https://fonts.googleapis.com/css2?family=Inter",
		"GET http://localhost.attacker.net/x.js",
		"GET http://127.0.0.1.nip.io/x.js",
		"GET http://10.0.0.5:4100/x.js",
		"GET ftp://127.0.0.1/x",
		"GET chrome-extension://abc/x.js",
		"GET http://%zz/",
	}
	if got := offLoopback(reqs); !slices.Equal(got, want) {
		t.Errorf("offLoopback = %q\nwant %q", got, want)
	}
}

// TestLoadedFromNeedsAnAnsweredDocumentOfTheOrigin is the guard against a
// vacuous asset check: no page of the origin, no pass.
func TestLoadedFromNeedsAnAnsweredDocumentOfTheOrigin(t *testing.T) {
	origin := "http://127.0.0.1:4100"
	for _, tc := range []struct {
		name string
		reqs []browser.Request
		want bool
	}{
		{"the session page", []browser.Request{{URL: origin + "/sessions/s1", Type: "Document", Status: 200}}, true},
		{"no request", nil, false},
		{"only a script", []browser.Request{{URL: origin + "/app.js", Type: "Script", Status: 200}}, false},
		{"a document with no response", []browser.Request{{URL: origin + "/", Type: "Document", Failed: "net::ERR_CONNECTION_REFUSED"}}, false},
		{"another port's document", []browser.Request{{URL: origin + "0/", Type: "Document", Status: 200}}, false},
	} {
		if got := loadedFrom(tc.reqs, origin); got != tc.want {
			t.Errorf("%s: loadedFrom = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestAssetReportRedactsAPlantedLaunchToken plants a launch token in the
// resource log -- the sign-in link, an off-loopback asset and a failure text --
// and checks no failure output the scenario prints carries it.
func TestAssetReportRedactsAPlantedLaunchToken(t *testing.T) {
	const planted = "PLANTED-launch-7f3a9c"
	origin := "http://127.0.0.1:4100"
	reqs := []browser.Request{
		{Method: "GET", URL: origin + "/?token=" + planted, Status: 303, Type: "Document"},
		{Method: "GET", URL: "https://cdn.example/x.js?v=1&token=" + planted, Type: "Script", Failed: "net::ERR_FAILED at ?token=" + planted},
	}
	problems, log := assetReport(reqs, origin)
	if len(problems) != 1 {
		t.Fatalf("problems = %q, want the off-loopback asset alone", problems)
	}
	for _, out := range append(problems, log) {
		if strings.Contains(out, planted) {
			t.Errorf("failure output carries the planted token:\n%s", out)
		}
	}
	if !strings.Contains(log, "[launch token redacted]") || !strings.Contains(problems[0], "https://cdn.example/x.js?v=1&[launch token redacted]") {
		t.Errorf("the redaction left no marker:\n%s\n%s", problems[0], log)
	}
}

// TestShellRanNeedsAFinishedShellCardPrintingTheMarker is the bypass the text
// heuristic let through: an answer repeating the marker with no tool run.
func TestShellRanNeedsAFinishedShellCardPrintingTheMarker(t *testing.T) {
	ok := webToolCard{Call: "c1", State: "finished", Name: "shell", Output: "Output bundle3\n"}
	for _, tc := range []struct {
		name     string
		turn     webTurn
		done     bool
		failFrag string
	}{
		{"the answer repeats the marker with no tool card", webTurn{}, false, ""},
		{"a finished shell card printing the marker, turn settled", webTurn{Cards: []webToolCard{ok}}, true, ""},
		{"the turn is still busy", webTurn{Busy: true, Cards: []webToolCard{ok}}, false, ""},
		{"another card still waits for approval", webTurn{Cards: []webToolCard{ok, {Call: "c2", State: "waiting-approval", Name: "shell"}}}, false, ""},
		{"the marker only in the arguments, not the output", webTurn{Cards: []webToolCard{{Call: "c1", State: "finished", Name: "shell", Output: "Output\n"}}}, true, "no finished shell call"},
		{"the shell call failed", webTurn{Cards: []webToolCard{{Call: "c1", State: "failed", Name: "shell", Output: "bundle3"}}}, true, "c1 shell (failed)"},
		{"the shell call was denied", webTurn{Cards: []webToolCard{{Call: "c1", State: "denied", Name: "shell"}}}, true, "c1 shell (denied)"},
		{"another tool printed the marker", webTurn{Cards: []webToolCard{{Call: "c1", State: "finished", Name: "read", Output: "bundle3"}}}, true, "c1 read (finished)"},
		{"the real shell tool is bash", webTurn{Cards: []webToolCard{{Call: "c1", State: "finished", Name: "bash", Output: "bundle3"}}}, true, ""},
	} {
		done, fail := tc.turn.shellRan("bundle3")
		if done != tc.done || (tc.failFrag == "") != (fail == "") || !strings.Contains(fail, tc.failFrag) {
			t.Errorf("%s: shellRan = %v, %q; want %v and a failure holding %q", tc.name, done, fail, tc.done, tc.failFrag)
		}
	}
}

// TestCardsFinalIsAStopDrawnBeforeTheCardsSettled: only a busy page whose
// cards are all final is reloaded to redraw its composer.
func TestCardsFinalIsAStopDrawnBeforeTheCardsSettled(t *testing.T) {
	ok := webToolCard{Call: "c1", State: "finished", Name: "bash"}
	for _, tc := range []struct {
		name string
		turn webTurn
		want bool
	}{
		{"busy, every card final", webTurn{Busy: true, Cards: []webToolCard{ok}}, true},
		{"busy, no card yet", webTurn{Busy: true}, false},
		{"busy, a card still running", webTurn{Busy: true, Cards: []webToolCard{ok, {Call: "c2", State: "running"}}}, false},
		{"settled", webTurn{Cards: []webToolCard{ok}}, false},
	} {
		if got := tc.turn.cardsFinal(); got != tc.want {
			t.Errorf("%s: cardsFinal = %v, want %v", tc.name, got, tc.want)
		}
	}
}
