//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	neturl "net/url"
	"os"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport the web profile's page resource log is the browser lane driver's evidence (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// TestProfilesSendOnlyModelRequests is the DH-E-BUNDLE-3 scenario
// (docs/harness/areas/bundle-preset.md; DH-D-BUNDLE-2, DH-D-BUNDLE-3; tech-spec
// sec. 4.5: authored in DH-S-16, run in DH-S-22): the web, headless and sdk
// profiles send nothing but model requests.
//
// Given the built dsh behind a recording proxy that is the only route out
// (DSH_SCENARIO_BUNDLE3_PROXY starts it over {log}), an empty home, a real model
// API, the Go SDK client for sdk and a real browser for web,
// When each of the three profiles starts, runs one prompt that uses a shell tool
// and stops,
// Then the proxy log holds requests to the model route's hosts only, and every
// asset URL in the web page's resource log is loopback (impl.md 22.11, TC-24s;
// implementation-plan Stage 5.10).
// Cleanup: the home is removed by scenario.Run; the proxy log and the page's
// resource log are kept in the test log on failure.
//
// Inputs: DSH_SCENARIO_BUNDLE3_PROXY, a command over {log} running the recording
// proxy in the foreground, one requested host per log line (host, host:port, a
// URL, or "<METHOD> <host-or-URL> ..." such as a CONNECT line);
// DSH_SCENARIO_BUNDLE3_PROXY_URL, its address; DSH_SCENARIO_BUNDLE3_MODEL_HOST, the
// ";"-separated hosts the model route may reach, each exact or "*.domain" for
// its subdomains; a logged host must equal one (a host that merely contains
// one, such as api.example.com.attacker.net, is egress); DSH_SCENARIO_BUNDLE3_LAYER, a layer template file
// ({workspace}, {route}, {model}) on the signed-in Claude Code route (no API key: tech-spec sec.
// 4.3) that offers {route} with model {model} to the page's sessions
// (host.conversation); DSH_SCENARIO_CLAUDE_CODE_MODEL, the model the web
// session and the sdk connection name (no host wires a default model).
// Headless Chromium (internal/testkit/browser, host_browser_test.go) is the
// web profile's browser (C86): it signs in through the printed link, starts a
// session in the workspace, sends the prompt in the composer and waits until
// the turn settles with the shell tool's card finished and its output (not the
// answer's text) holding the marker (webTurn.shellRan). The headless run
// (--json) and the sdk Run pass only when their stored events hold a shell
// tool/call whose tool/result is no error and holds the marker (shellCallRan):
// the headless session's whole history, the sdk run's [FirstSeq, LastSeq]. Chromium itself is not behind the proxy: its requests go to the
// loopback host only, and the host's own egress is what the log records. Every
// URL the failure output prints has its token parameter redacted
// (storageRedact): the launch link carries the sign-in credential.
//
//dsh:scenario DH-E-BUNDLE-3
func TestProfilesSendOnlyModelRequests(t *testing.T) {
	scenario.Run(t, "DH-E-BUNDLE-3", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_BUNDLE3_PROXY", "DSH_SCENARIO_BUNDLE3_PROXY_URL", "DSH_SCENARIO_BUNDLE3_MODEL_HOST", "DSH_SCENARIO_BUNDLE3_LAYER", "DSH_SCENARIO_CLAUDE_CODE_MODEL"},
	}, func(s *scenario.S) {
		drive := newChromium(t)
		// Under t.TempDir, removed after the proxy tree's cleanup stops it: the
		// scenario's own directory is removed first, while the proxy holds the log.
		log := t.TempDir() + string(os.PathSeparator) + "proxy.log"
		startShellTree(t, expand(need(t, "DSH_SCENARIO_BUNDLE3_PROXY", "the recording proxy"), map[string]string{"log": log}))
		proxy := need(t, "DSH_SCENARIO_BUNDLE3_PROXY_URL", "the proxy's address")
		model := needList(t, "DSH_SCENARIO_BUNDLE3_MODEL_HOST", "the hosts the model route may reach")
		name := claudeCodeRoute.model(t)
		layer := layerInput(t, "DSH_SCENARIO_BUNDLE3_LAYER", "a layer on the signed-in Claude Code route", map[string]string{"workspace": s.Workspace, "route": claudeCodeRoute.ID, "model": name})
		for _, p := range []string{"web", "headless", "sdk"} {
			profileLayer(t, s.Home, p, layer)
		}
		env := []string{"DSH_HOME=" + s.Home, "HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "ALL_PROXY=" + proxy, "NO_PROXY="}
		prompt := "Run the shell command echo bundle3 and tell me what it printed."

		h := startDshOnTerminal(t, env, s.Bin, "--home", s.Home, "--layer", writeLayer(t, s19NoOpen), "web")
		link := h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
		origin := drive.signIn(t, link)
		sid := drive.newSessionOn(t, origin, s.Workspace, claudeCodeRoute.ID, name)
		drive.prompt(t, prompt)
		var failure string
		var last webTurn
		var reloaded time.Time
		t.Cleanup(func() {
			if t.Failed() {
				var text string
				drive.eval(t, `(document.querySelector('main') || document.body).innerText.slice(-3000)`, &text)
				t.Logf("web: the page's last probe: %+v; its text:\n%s", last, storageRedact(text))
			}
		})
		waitUntil(t, 10*time.Minute, "a finished shell call printing bundle3 and a settled turn", func() bool {
			var turn webTurn
			drive.eval(t, webTurnProbe, &turn)
			last = turn
			done, why := turn.shellRan("bundle3")
			failure = why
			// The composer's Stop is drawn with the page (ui/composer Running)
			// and the stream does not redraw it, so a page whose cards are all
			// final is reloaded to read whether the turn has ended.
			if !done && turn.cardsFinal() && time.Since(reloaded) > 15*time.Second {
				drive.openSession(t, origin, sid)
				reloaded = time.Now()
			}
			return done
		})
		if failure != "" {
			t.Errorf("web: %s", failure)
		}
		if err := terminate(t, h); err != nil || !h.await(time.Minute) {
			t.Errorf("web: the host did not stop: %v", err)
		}
		reqs := drive.requests()
		problems, resourceLog := assetReport(reqs, origin)
		for _, p := range problems {
			t.Errorf("web: %s", p)
		}
		// One evidence line per page request (tokens redacted), read by the
		// DH-S-22 bridge's own check of the resource log.
		for _, r := range reqs {
			t.Logf("evidence: web asset %s %s %d %s", r.Method, storageRedact(r.URL), r.Status, r.Type)
		}
		t.Logf("evidence: web origin %s, %d page requests", storageRedact(origin), len(reqs))
		if t.Failed() {
			t.Logf("page resource log (launch tokens redacted):\n%s", resourceLog)
		}

		if r := dshIn(t, s, 10*time.Minute, env, "headless", "--json", prompt); r.code != 0 {
			t.Errorf("headless: exit %d:\n%s", r.code, r.stderr)
		} else if job, ok := headlessSession(r.stdout); !ok {
			t.Errorf("headless: the last --json line is not a run/result naming its session:\n%s", r.stdout)
		} else if why := shellCallRan(storedHistory(t, s, s.Home, job), "bundle3"); why != "" {
			t.Errorf("headless: session %s: %s", job, why)
		}

		ctx := s.Context()
		c, err := sdk.Start(ctx, sdk.Options{Bin: s.Bin, Home: s.Home, Dir: s.Workspace, Env: env[1:],
			Defaults: &protocol.Defaults{Model: &protocol.ModelRoute{Provider: claudeCodeRoute.ID, Model: name}}})
		if err != nil {
			t.Fatalf("sdk: %v", err)
		}
		sess, err := c.Create(ctx, sdk.CreateOptions{Cwd: s.Workspace})
		var run sdk.RunResult
		if err == nil {
			run, err = sess.Run(ctx, sdk.Input{Text: prompt})
		}
		var evs []protocol.Event
		if err == nil {
			evs, err = sessionEvents(ctx, sess)
		}
		if err != nil {
			t.Errorf("sdk: the prompt failed: %v", err)
		} else if why := shellCallRan(inRun(evs, run.FirstSeq, run.LastSeq), "bundle3"); why != "" {
			t.Errorf("sdk: run %s: %s", run.MessageID, why)
		}
		if err := c.Close(ctx); err != nil {
			t.Errorf("sdk: close: %v", err)
		}

		data, err := os.ReadFile(log)
		if err != nil || len(strings.TrimSpace(string(data))) == 0 {
			t.Fatalf("the proxy logged nothing (%v): the profiles did not route through it", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			host, ok := egressHost(line)
			if ok {
				t.Logf("evidence: egress %s", host)
			}
			switch {
			case !ok:
				t.Errorf("the proxy log holds a line naming no host, counted as egress: %q", storageRedact(line))
			case !egressAllowed(host, model):
				t.Errorf("the proxy log holds a request to %s, not one of the model route's hosts %v: %s", host, model, storageRedact(line))
			}
		}
		t.Logf("evidence: egress allowed %s", strings.Join(model, ";"))
		if t.Failed() {
			t.Logf("proxy log (tokens redacted):\n%s", storageRedact(string(data)))
		}
	})
}

// httpMethods are the request methods a proxy log line may lead with.
var httpMethods = map[string]bool{
	"CONNECT": true, "GET": true, "HEAD": true, "POST": true, "PUT": true,
	"PATCH": true, "DELETE": true, "OPTIONS": true, "TRACE": true,
}

// egressHost is the host a recording proxy's log line names: the line is a
// host, host:port or URL, or a request line "<METHOD> <host-or-URL> ..." (a
// CONNECT target, say). The host is lower case without a trailing dot. A line
// in no such form names no host (false), so the caller counts it as egress
// rather than letting an unread line pass.
func egressHost(line string) (string, bool) {
	f := strings.Fields(line)
	var target string
	switch {
	case len(f) == 1 && !httpMethods[strings.ToUpper(f[0])]:
		target = f[0]
	case len(f) >= 2 && httpMethods[strings.ToUpper(f[0])]:
		target = f[1]
	default:
		return "", false
	}
	var host string
	if strings.Contains(target, "://") {
		u, err := neturl.Parse(target)
		if err != nil {
			return "", false
		}
		host = u.Hostname()
	} else {
		if strings.ContainsAny(target, "/@?#") {
			return "", false
		}
		host = target
		if h, port, err := net.SplitHostPort(target); err == nil {
			if port == "" {
				return "", false
			}
			host = h
		} else if strings.Count(target, ":") == 1 {
			return "", false
		}
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		if strings.Contains(host, ":") && net.ParseIP(host) == nil {
			return "", false
		}
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || strings.ContainsAny(host, "/@?#[] ") {
		return "", false
	}
	return host, true
}

// egressAllowed reports whether host is one of allowed: equal to an entry, or
// a strict subdomain of a "*.domain" entry. Matching is exact on labels, never
// by substring or prefix.
func egressAllowed(host string, allowed []string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, a := range allowed {
		a = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a)), ".")
		if suffix, ok := strings.CutPrefix(a, "*."); ok {
			if suffix != "" && strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if a != "" && host == a {
			return true
		}
	}
	return false
}

// headlessSession is the session the run/result line, the last line of a dsh
// headless --json run's stdout, names (headlessResult); false when there is none.
func headlessSession(stdout string) (string, bool) {
	var r headlessResult
	if json.Unmarshal([]byte(lastLine(stdout)), &r) != nil || r.Type != "run/result" || r.Session == "" {
		return "", false
	}
	return r.Session, true
}

// sessionEvents reads every stored event of sess from seq 0, page by page.
func sessionEvents(ctx context.Context, sess *sdk.Session) ([]protocol.Event, error) {
	var evs []protocol.Event
	for after := int64(-1); ; {
		page, err := sess.History(ctx, after, 1000)
		if err != nil {
			return evs, err
		}
		if len(page) == 0 {
			return evs, nil
		}
		evs = append(evs, page...)
		after = page[len(page)-1].Seq
	}
}

// shellTools are the shell tools' names: shellexec.tools's one-shot bash and
// pwsh (the standard preset's), and "shell".
var shellTools = map[string]bool{"bash": true, "pwsh": true, "shell": true}

// shellCallRan judges a run's stored events: "" when they hold a shell
// tool/call whose tool/result is no error and holds marker, else a failure
// naming the calls seen. Only the tool's result counts, never the call's
// arguments (which hold the command) or the answer's text.
func shellCallRan(evs []protocol.Event, marker string) string {
	type call struct {
		id, name      string
		called, done  bool
		isError, hold bool
	}
	byID := map[string]*call{}
	var order []*call
	for _, e := range ofType(evs, "tool/call", "tool/result") {
		var p struct {
			CallID  string `json:"call_id"`
			Name    string `json:"name"`
			IsError bool   `json:"is_error"`
		}
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return fmt.Sprintf("event %d %s does not decode: %v", e.Seq, e.Type, err)
		}
		c := byID[p.CallID]
		if c == nil {
			c = &call{id: p.CallID}
			byID[p.CallID] = c
			order = append(order, c)
		}
		if e.Type == "tool/call" {
			c.name, c.called = p.Name, true
		} else {
			c.done, c.isError, c.hold = true, p.IsError, bytes.Contains(e.Data, []byte(marker))
		}
	}
	var seen []string
	for _, c := range order {
		if shellTools[c.name] && c.called && c.done && !c.isError && c.hold {
			return ""
		}
		state := "no result"
		switch {
		case c.done && c.isError:
			state = "error"
		case c.done:
			state = "finished"
		}
		seen = append(seen, fmt.Sprintf("%s %s (%s)", c.id, c.name, state))
	}
	if len(seen) == 0 {
		return fmt.Sprintf("the run called no tool: no finished shell call printing %q", marker)
	}
	return fmt.Sprintf("no finished shell call printing %q; tool calls: %s", marker, strings.Join(seen, ", "))
}

// localSchemes are URL schemes whose resources the page makes itself, with no
// network fetch.
var localSchemes = map[string]bool{"data": true, "blob": true, "about": true}

// offLoopback lists, as "<METHOD> <URL>", each request of reqs whose URL is not
// on the loopback host: http, https, ws or wss to localhost, 127.0.0.0/8 or
// ::1. A data:, blob: or about: URL is no fetch; any other scheme, or a URL that
// does not parse, is listed.
func offLoopback(reqs []browser.Request) []string {
	var out []string
	for _, r := range reqs {
		u, err := neturl.Parse(r.URL)
		if err == nil && localSchemes[strings.ToLower(u.Scheme)] {
			continue
		}
		if err != nil || !webScheme(u.Scheme) || !loopbackHost(u.Hostname()) {
			out = append(out, r.Method+" "+storageRedact(r.URL))
		}
	}
	return out
}

func webScheme(s string) bool {
	switch strings.ToLower(s) {
	case "http", "https", "ws", "wss":
		return true
	}
	return false
}

// loopbackHost reports whether host is localhost or a loopback IP address.
func loopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loadedFrom reports whether reqs hold a document fetched from origin that got
// a response, so an empty or unrelated resource log cannot pass the asset check.
func loadedFrom(reqs []browser.Request, origin string) bool {
	for _, r := range reqs {
		if r.Type == "Document" && r.Status != 0 && strings.HasPrefix(r.URL, strings.TrimSuffix(origin, "/")+"/") {
			return true
		}
	}
	return false
}

// requestLines is reqs one per line, for the failure log, each URL's token
// query parameter redacted (storageRedact): the first request is the launch
// link, whose ?token= is a sign-in credential, and the scenario log is kept as
// the run's evidence.
func requestLines(reqs []browser.Request) string {
	var b strings.Builder
	for _, r := range reqs {
		fmt.Fprintf(&b, "%s %s %d %s %s\n", r.Method, storageRedact(r.URL), r.Status, r.Type, storageRedact(r.Failed))
	}
	return b.String()
}

// assetReport is the web profile's asset check over the page's resource log
// reqs: the problems (assets off the loopback host, or no page of origin) and
// the log to print on failure. Neither carries a launch token.
func assetReport(reqs []browser.Request, origin string) (problems []string, log string) {
	if off := offLoopback(reqs); len(off) > 0 {
		problems = append(problems, fmt.Sprintf("the page fetched %d asset(s) from off the loopback host:\n%s", len(off), strings.Join(off, "\n")))
	}
	if !loadedFrom(reqs, origin) {
		problems = append(problems, fmt.Sprintf("the page's resource log holds no document from %s: the asset check saw no page", storageRedact(origin)))
	}
	return problems, requestLines(reqs)
}

// webTurnProbe reads the session page: busy while the composer offers Stop
// (#composer-cancel, ui/composer), and each tool card (ui/toolcard: div.tc with
// data-call and data-state) with its tool name and its output body's text,
// which excludes the call's arguments. A settled card's output is fetched when
// opened (DH-D-UICONV-8), so the probe opens it; a later probe reads it.
const webTurnProbe = `(() => ({
  busy: !!document.getElementById('composer-cancel'),
  cards: [...document.querySelectorAll('div.tc[data-call]')].map((c) => ({
    call: c.dataset.call || '',
    state: c.dataset.state || '',
    name: ((c.querySelector('.tc-name') || {}).textContent || '').trim(),
    output: (c.querySelectorAll('details.tc-output[data-lazy]').forEach((x) => { x.open = true; }),
      (c.querySelector('.tc-output') || {}).textContent || ''),
  })),
}))()`

// webTurn is what webTurnProbe read.
type webTurn struct {
	Busy  bool          `json:"busy"`
	Cards []webToolCard `json:"cards"`
}

type webToolCard struct {
	Call   string `json:"call"`
	State  string `json:"state"`
	Name   string `json:"name"`
	Output string `json:"output"`
}

// pendingCardStates are the tool card states that are not final.
var pendingCardStates = map[string]bool{"preparing": true, "waiting-approval": true, "running": true}

// shellRan judges the web turn: done once the turn has settled (no Stop, no
// card pending) with a shell card finished whose output holds marker. Text in
// the answer alone never counts: only the tool's own output does. A settled turn
// whose cards are all final with none such is done with a failure naming them;
// a page with no card and no Stop yet is not done (the turn may not have begun).
func (w webTurn) shellRan(marker string) (done bool, failure string) {
	ran := false
	for _, c := range w.Cards {
		if pendingCardStates[c.State] {
			return false, ""
		}
		if shellTools[c.Name] && c.State == "finished" && strings.Contains(c.Output, marker) {
			ran = true
		}
	}
	switch {
	case w.Busy:
		return false, ""
	case ran:
		return true, ""
	case len(w.Cards) == 0:
		return false, ""
	}
	var seen []string
	for _, c := range w.Cards {
		seen = append(seen, fmt.Sprintf("%s %s (%s)", c.Call, c.Name, c.State))
	}
	return true, fmt.Sprintf("the turn settled with no finished shell call printing %q; tool cards: %s", marker, strings.Join(seen, ", "))
}

// cardsFinal is a busy page with at least one tool card and none pending: the
// Stop it shows may be the one drawn when the turn began.
func (w webTurn) cardsFinal() bool {
	if !w.Busy || len(w.Cards) == 0 {
		return false
	}
	for _, c := range w.Cards {
		if pendingCardStates[c.State] {
			return false
		}
	}
	return true
}

// requests is every page request the normal and private windows recorded so
// far, tab by tab: the page's resource log.
func (c *chromium) requests() []browser.Request {
	var out []browser.Request
	for _, b := range append(append([]*browser.Browser(nil), c.tabs...), c.private) {
		if b != nil {
			out = append(out, b.Evidence().Requests...)
		}
	}
	return out
}
