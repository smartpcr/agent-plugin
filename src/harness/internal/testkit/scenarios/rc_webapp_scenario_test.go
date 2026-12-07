//go:build scenario

package scenarios

import (
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestWebappFirstTimeUser is the DH-E-WEBAPP-1 scenario
// (docs/harness/areas/app-web.md; DH-D-WEBAPP-1/-2/-3; authored and run in
// DH-S-48, 48.2).
//
// Given the candidate, an empty home, no model credential in the environment,
// a local stand-in provider that accepts one key, and the pinned Chromium with
// a fresh profile as the default browser (network off except loopback),
// When (1) `dsh web` runs, (2) the owner chooses "set up later" and the host
// is restarted, (3) the key is saved, (4) a message is sent, (5) the host is
// restarted and the page reloaded,
// Then (1) one tab opens on /setup in the browser's language with no token in
// the address and no request to another origin; (2) the session view opens
// with a notice and the restart brings /setup back; (3) the session view
// appears without a restart and the key is in no response and no host output;
// (4) the stand-in's answer streams; (5) no setup page, the session is there.
// Cleanup: hosts and the stand-in stop; the home by scenario.Run, the profile
// by the driver.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_WEBAPP1_UI, a command over {step}
// (open|later|after-restart|save|send|reload), {origin}, {key}, {provider} and
// {out} writing {"tabs":1,"path":"","lang":"","browserLang":"","address":"",
// "notice":false,"restarted":false,"streamed":false,"answer":"",
// "sessions":[],"foreignRequests":[],"keyInResponses":[]}.
//
//dsh:scenario DH-E-WEBAPP-1
func TestWebappFirstTimeUser(t *testing.T) {
	scenario.Run(t, "DH-E-WEBAPP-1", scenario.Needs{Bin: true, Deadline: 20 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_WEBAPP1_UI"}}, func(s *scenario.S) {
		const key = "sk-rc-webapp1-K4p9"
		stand, authorized := uisetStandIn(t, key)
		type report struct {
			Tabs                                      int
			Path, Lang, BrowserLang, Address, Answer  string
			Notice, Restarted, Streamed               bool
			Sessions, ForeignRequests, KeyInResponses []string
		}
		var outputs []string
		h, origin := startLaunching(t, s, "web")
		step := func(name string) report {
			t.Helper()
			var r report
			rcDrive(t, s, "DSH_SCENARIO_WEBAPP1_UI", name, map[string]string{"origin": origin, "key": key, "provider": stand.URL + "/v1"}, &r)
			if len(r.ForeignRequests) > 0 || len(r.KeyInResponses) > 0 {
				t.Errorf("%s: requests to other origins %q; responses carrying the key %q", name, r.ForeignRequests, r.KeyInResponses)
			}
			return r
		}
		restart := func() {
			t.Helper()
			_ = terminate(t, h)
			h.await(time.Minute)
			outputs = append(outputs, h.output())
			h, origin = startLaunching(t, s, "--layer", writeLayer(t, s19NoOpen), "web")
		}
		if r := step("open"); r.Tabs != 1 || r.Path != "/setup" || r.Lang == "" || r.Lang != r.BrowserLang || !tokenFree(r.Address) {
			t.Errorf("(1) want one tab on /setup in the browser's language with a token-free address, got %+v", r)
		}
		if r := step("later"); r.Path != "/" || !r.Notice {
			t.Errorf("(2) set up later: want the session view with a notice, got %+v", r)
		}
		restart()
		if r := step("after-restart"); r.Path != "/setup" {
			t.Errorf("(2) after the restart: want /setup, got %q", r.Path)
		}
		if r := step("save"); r.Path != "/" || r.Restarted {
			t.Errorf("(3) save: want the session view with no restart, got %+v", r)
		}
		if r := step("send"); !r.Streamed || !strings.Contains(r.Answer, "uiset3 done") || authorized() == 0 {
			t.Errorf("(4) send: want the stand-in's answer streamed (authorized %d), got %+v", authorized(), r)
		}
		restart()
		if r := step("reload"); r.Path == "/setup" || len(r.Sessions) == 0 {
			t.Errorf("(5) reload: want the session view with the session, got %+v", r)
		}
		for _, out := range append(outputs, h.output()) {
			if strings.Contains(out, key) {
				t.Error("the key is in the host's output")
			}
		}
	})
}

// TestWebappHostOutlivesTabs is the DH-E-WEBAPP-2 scenario (app-web.md;
// DH-D-WEBAPP-5, DH-D-WEBAPP-8; authored and run in DH-S-48, 48.2).
//
// Given the candidate, a home, a replayed session whose turn runs a long tool
// call, and the pinned Chromium,
// When (1) the turn starts and every tab is closed, (2) `dsh web` runs again,
// (3) stop is chosen and cancelled while the turn runs, (4) the host is killed
// from the OS, (5) it is started again, (6) stop is chosen with nothing running,
// Then (1) the host runs on and the session log grows; (2) the second command
// exits 0 and a tab opens on the same origin showing the turn; (3) the
// confirmation is the summary `dsh status` prints and the turn continues; (4)
// the tab shows "not reachable" with the start command, without a reload; (5)
// it resumes by itself, every seq once and in order, the turn closed, the
// unclean-exit notice naming the crash report; (6) the host exits 0 unasked and
// no process remains.
// Cleanup: the hosts stop; the home by scenario.Run.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_WEBAPP2_SEED over {origin} and {out}
// writing {"session":""}; DSH_SCENARIO_WEBAPP2_UI over {step}
// (start-close|second|stop-cancel|unreachable|resume|stop-idle), {origin},
// {session} and {out} writing {"origin":"","turnShown":false,
// "confirmation":"","continued":false,"shown":"","reloaded":false,
// "after":0,"seqs":[],"turnClosed":false,"crashNotice":"","asked":false};
// at resume, after is the #stream-cursor data-after the tab opened at second
// was drawn with and seqs the seq of every session event its stream delivered
// since, in order, across the crash.
//
//dsh:scenario DH-E-WEBAPP-2
func TestWebappHostOutlivesTabs(t *testing.T) {
	scenario.Run(t, "DH-E-WEBAPP-2", scenario.Needs{Bin: true, Deadline: 20 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_WEBAPP2_SEED", "DSH_SCENARIO_WEBAPP2_UI"}}, func(s *scenario.S) {
		env := []string{"DSH_HOME=" + s.Home}
		r := startRC(t, s, s.Home, s19NoOpen)
		var seeded struct{ Session string }
		operatorJSON(t, "DSH_SCENARIO_WEBAPP2_SEED", "replays the long-tool session", map[string]string{"origin": r.origin}, &seeded)
		type report struct {
			Origin, Confirmation, Shown, CrashNotice          string
			TurnShown, Continued, Reloaded, TurnClosed, Asked bool
			After                                             int64
			Seqs                                              []int64
		}
		step := func(name string) report {
			t.Helper()
			var x report
			rcDrive(t, s, "DSH_SCENARIO_WEBAPP2_UI", name, map[string]string{"origin": r.origin, "session": seeded.Session}, &x)
			return x
		}
		step("start-close")
		host := rcHostPID(t, r.h, s.Home)
		before := len(storedHistory(t, s, s.Home, seeded.Session))
		grew := pollUntil(time.Minute, time.Second, func() bool {
			return len(storedHistory(t, s, s.Home, seeded.Session)) > before
		})
		if !grew || !pidAlive(t, host) {
			t.Error("(1) with every tab closed the host stopped or the session log stopped growing")
		}
		second := runDsh(t, time.Minute, env, s.Bin, "--home", s.Home, "web")
		if x := step("second"); second.code != 0 || x.Origin != r.origin || !x.TurnShown {
			t.Errorf("(2) the second `dsh web` exited %d; its tab %+v, want the turn on %s", second.code, x, r.origin)
		}
		status := runDsh(t, time.Minute, env, s.Bin, "--home", s.Home, "status")
		if x := step("stop-cancel"); x.Confirmation == "" || !strings.Contains(squash(status.stdout), squash(x.Confirmation)) || !x.Continued {
			t.Errorf("(3) the confirmation %q is not the `dsh status` summary, or the turn stopped:\n%s", x.Confirmation, status.stdout)
		}
		rcCrash(t, r.h, s.Home)
		if x := step("unreachable"); !strings.Contains(strings.ToLower(x.Shown), "not reachable") || !strings.Contains(x.Shown, "dsh") || x.Reloaded {
			t.Errorf("(4) want \"not reachable\" with the start command and no reload, got %+v", x)
		}
		r = startRC(t, s, s.Home, s19NoOpen)
		x := step("resume")
		if !x.TurnClosed || !strings.Contains(strings.ToLower(x.CrashNotice), "crash") {
			t.Errorf("(5) want the turn closed and the crash notice, got %+v", x)
		}
		if err := rcSeqs(rcStoredSeqs(t, s, s.Home, seeded.Session), x.After, x.Seqs, true); err != nil {
			t.Errorf("(5) the resumed tab does not show every persisted seq once and in order: %v", err)
		}
		pid := rcHostPID(t, r.h, s.Home)
		if x := step("stop-idle"); x.Asked {
			t.Error("(6) stopping an idle host asked a question")
		}
		if !r.h.await(time.Minute) || r.h.code() != 0 {
			t.Errorf("(6) the host did not exit 0 (exit %d)", r.h.code())
		}
		goneWithin(t, pid, "the host", 30*time.Second)
		goneWithin(t, r.h.pid(), "its terminal host", 30*time.Second)
	})
}

// TestWebappInstalledWindow is the DH-E-WEBAPP-4 scenario (app-web.md;
// DH-D-WEBAPP-4; authored and run in DH-S-48, 48.3). Safari is excluded until
// the macOS return stage.
//
// Given the candidate, a replayed session whose turn stops at an approval, and
// the pinned Chromium with a fresh profile,
// When (1) the UI is installed from the browser's install action and opened,
// (2) its maskable icon is decoded and measured, (3) notifications are turned
// on, the window hidden and the turn run, (4) the notification is selected,
// (5) the host stops and the installed window is opened,
// Then (1) a window without browser chrome shows the same UI under the same
// cookie, with no service worker; (2) the ink radius is inside the safe zone
// (0.4 of the icon); (3) one notification names the session and the approval
// and carries no transcript text; (4) the window comes forward on that
// session; (5) it shows the browser's connection error, not stale content.
// Cleanup: the driver removes the installed app and the permission; the host
// stops; the home by scenario.Run.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_WEBAPP4_SEED over {origin} and {out}
// writing {"session":"","title":"","transcript":[]}; DSH_SCENARIO_WEBAPP4_UI
// over {step} (install|icon|notify|select|offline), {origin}, {session} and
// {out} writing {"chrome":false,"sameCookie":false,"serviceWorkers":0,
// "inkRadius":0,"notifications":[],"focused":"","connectionError":false,
// "stale":false}.
//
//dsh:scenario DH-E-WEBAPP-4
func TestWebappInstalledWindow(t *testing.T) {
	scenario.Run(t, "DH-E-WEBAPP-4", scenario.Needs{Bin: true, Deadline: 20 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_WEBAPP4_SEED", "DSH_SCENARIO_WEBAPP4_UI"}}, func(s *scenario.S) {
		r := startRC(t, s, s.Home, s19NoOpen)
		var seeded struct {
			Session, Title string
			Transcript     []string
		}
		operatorJSON(t, "DSH_SCENARIO_WEBAPP4_SEED", "replays the approval session", map[string]string{"origin": r.origin}, &seeded)
		type report struct {
			Chrome, SameCookie, ConnectionError, Stale bool
			ServiceWorkers                             int
			InkRadius                                  float64
			Notifications                              []string
			Focused                                    string
		}
		step := func(name string) report {
			t.Helper()
			var x report
			rcDrive(t, s, "DSH_SCENARIO_WEBAPP4_UI", name, map[string]string{"origin": r.origin, "session": seeded.Session}, &x)
			return x
		}
		if x := step("install"); x.Chrome || !x.SameCookie || x.ServiceWorkers != 0 {
			t.Errorf("(1) want a chromeless window under the same cookie with no service worker, got %+v", x)
		}
		if x := step("icon"); x.InkRadius <= 0 || x.InkRadius > 0.4 {
			t.Errorf("(2) the maskable icon's ink radius %.3f is outside the 0.4 safe zone", x.InkRadius)
		}
		x := step("notify")
		if len(x.Notifications) != 1 {
			t.Fatalf("(3) want one notification, got %q", x.Notifications)
		}
		if n := x.Notifications[0]; !strings.Contains(n, seeded.Title) || !strings.Contains(strings.ToLower(n), "approv") {
			t.Errorf("(3) the notification %q does not name the session %q and the approval", n, seeded.Title)
		}
		for _, line := range seeded.Transcript {
			if strings.Contains(x.Notifications[0], line) {
				t.Errorf("(3) the notification shows transcript text %q", line)
			}
		}
		if x := step("select"); x.Focused != seeded.Session {
			t.Errorf("(4) the window came forward on %q, want %q", x.Focused, seeded.Session)
		}
		_ = terminate(t, r.h)
		r.h.await(time.Minute)
		if x := step("offline"); !x.ConnectionError || x.Stale {
			t.Errorf("(5) want the browser's connection error and no stale content, got %+v", x)
		}
	})
}
