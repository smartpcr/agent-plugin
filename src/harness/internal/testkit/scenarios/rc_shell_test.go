//go:build scenario

package scenarios

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the reference zone rules, independent of the machine's and the product's

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The helpers of the release-candidate shell and page-policy scenarios
// authored in DH-S-48 (impl.md 48.1..48.5; implementation-plan Stage 10.2):
// DH-E-UTIL-3, DH-E-WEBAPP-1/-2/-4, DH-E-GOUISTACK-3/-4, DH-E-UICORE-4 and
// DH-E-UIKIT-3, and the untagged TestZonedScheduleWithoutZoneDatabase.
// DH-E-JOBS-6 is Stage 10.3's row; its test is TestZonedScheduleOnCleanWindows
// (jobs_view_llm_scenario_test.go). Each runs the candidate (DSH_BIN) itself; the
// real browser is the operator's driver DSH_SCENARIO_<ID>_UI, run once per
// step with {step}, as DH-E-UICONV-2's is.

// rcHost is the candidate's dsh web on a home, signed in as the owner.
type rcHost struct {
	h      *dshHost
	c      *storageClient
	origin string
}

// startRC starts `dsh web` on home with layer (s19NoOpen, the launch
// disabled, or a layer that ends with it) and signs in.
func startRC(t *testing.T, s *scenario.S, home, layer string, env ...string) rcHost {
	t.Helper()
	h := startDshOnTerminal(t, append([]string{"DSH_HOME=" + home}, env...), s.Bin,
		"--home", home, "--layer", writeLayer(t, layer), "web")
	s.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	link := storageLaunchLink(t, h, 2*time.Minute)
	return rcHost{h: h, c: storageSignIn(t, s.Context(), link), origin: originOf(link)}
}

// rcDrive runs the browser driver input for step and decodes its report into
// v. The driver gets {step}, {bin}, {home}, {browser} (DSH_BROWSER) and vars;
// it signs its browser in itself by running `{bin} --home {home} web`.
func rcDrive(t *testing.T, s *scenario.S, input, step string, vars map[string]string, v any) {
	t.Helper()
	all := map[string]string{"step": step, "bin": s.Bin, "home": s.Home, "browser": os.Getenv("DSH_BROWSER")}
	maps.Copy(all, vars)
	operatorJSON(t, input, "drives the browser through "+step, all, v)
}

// rcSend is one HTMX request on the owner's routes; it returns the status and
// the body.
func rcSend(t *testing.T, c *storageClient, method, path string, form url.Values) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(c.ctx, method, c.origin+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", c.origin)
	req.Header.Set("X-DSH-Token", c.token)
	req.Header.Set("HX-Request", "true")
	code, body := c.do(req, method+" "+path, "text/html")
	return code, string(body)
}

var (
	rcTime     = regexp.MustCompile(`<time datetime="([^"]+)">`)
	rcFieldErr = regexp.MustCompile(`class="ws-field-error"[^>]*>([^<]*)<`)
	rcRow      = regexp.MustCompile(`data-schedule="([^"]+)"[^>]*data-revision="([0-9]+)"`)
	rcZoneSrc  = regexp.MustCompile(`(?i)zone[^\n]*embedded`)
)

// rcPreview asks the schedule editor's draft check (sent with the whole form,
// as the editor's hx-include does) for the rule's next occurrences; a refusal
// fails.
func rcPreview(t *testing.T, c *storageClient, rule url.Values) []time.Time {
	t.Helper()
	form := url.Values{"title": {"preview"}, "prompt": {"report the time"}, "target": {"new_once"}}
	maps.Copy(form, rule)
	code, body := rcSend(t, c, http.MethodPost, "/schedules/preview", form)
	if m := rcFieldErr.FindStringSubmatch(body); code != http.StatusOK || m != nil {
		t.Fatalf("the preview of %v answered %d, refused: %v\n%s", rule, code, m, body)
	}
	var at []time.Time
	for _, m := range rcTime.FindAllStringSubmatch(body, -1) {
		x, err := time.Parse(time.RFC3339, m[1])
		if err != nil {
			t.Fatalf("preview time %q: %v", m[1], err)
		}
		at = append(at, x)
	}
	return at
}

// rcSchedule creates rule as a schedule through the owner's route and returns
// its id, revision and the list page that shows it.
func rcSchedule(t *testing.T, c *storageClient, title string, rule url.Values) (id, rev, list string) {
	t.Helper()
	form := url.Values{"title": {title}, "prompt": {"report the time"}, "target": {"new_once"}}
	maps.Copy(form, rule)
	if code, body := rcSend(t, c, http.MethodPost, "/schedules", form); code/100 != 2 {
		t.Fatalf("creating %s answered %d:\n%s", title, code, body)
	}
	code, body := c.send(http.MethodGet, "/schedules", nil, "text/html")
	list = string(body)
	m := rcRow.FindStringSubmatch(list)
	if code != http.StatusOK || m == nil {
		t.Fatalf("the schedule list (%d) shows no row for %s:\n%s", code, title, list)
	}
	return m[1], m[2], list
}

// rcUnschedule deletes the schedule and confirms the list no longer has it.
func rcUnschedule(t *testing.T, c *storageClient, id, rev string) {
	t.Helper()
	if code, body := rcSend(t, c, http.MethodDelete, "/schedules/"+id, url.Values{"revision": {rev}}); code/100 != 2 {
		t.Errorf("deleting schedule %s answered %d:\n%s", id, code, body)
	}
	if _, body := c.send(http.MethodGet, "/schedules", nil, "text/html"); strings.Contains(string(body), `data-schedule="`+id+`"`) {
		t.Errorf("schedule %s is still listed after its delete", id)
	}
}

// rcZoneSource fails unless the host's output or `dsh status` names the
// embedded zone data as the source (DH-D-UTIL-11).
func rcZoneSource(t *testing.T, s *scenario.S, r rcHost, env []string) {
	t.Helper()
	st := runDsh(t, time.Minute, env, s.Bin, "--home", s.Home, "status")
	if text := plainText(r.h.output()) + "\n" + st.stdout + st.stderr; !rcZoneSrc.MatchString(text) {
		t.Errorf("no diagnostic names the embedded zone data as the source; host output and `dsh status` (exit %d):\n%s", st.code, storageRedact(text))
	}
}

// rcWall is the reference: the next n instants after from at hh:mm in loc on
// the days keep admits. A wall time in a gap has no instant and the day is
// skipped; one in an overlap is its earlier instant.
func rcWall(loc *time.Location, hh, mm int, from time.Time, n int, keep func(time.Month, int) bool) []time.Time {
	var out []time.Time
	day := from.In(loc)
	for d := 0; len(out) < n && d < 6*366; d++ {
		y, mo, dd := day.AddDate(0, 0, d).Date()
		if keep != nil && !keep(mo, dd) {
			continue
		}
		guess := time.Date(y, mo, dd, hh, mm, 0, 0, loc)
		var at time.Time
		for k := -8; k <= 8; k++ {
			c := guess.Add(time.Duration(k) * 15 * time.Minute)
			if cy, cm, cd := c.In(loc).Date(); cy == y && cm == mo && cd == dd && c.In(loc).Hour() == hh && c.In(loc).Minute() == mm && (at.IsZero() || c.Before(at)) {
				at = c
			}
		}
		if !at.IsZero() && at.After(from) {
			out = append(out, at.UTC())
		}
	}
	return out
}

// rcChanges is the zone's next forward (gap) and backward (overlap) clock
// changes after from, in loc. Go's ZoneBounds may end a span at a year's end
// with no change; such bounds are passed over.
func rcChanges(loc *time.Location, from time.Time) (spring, autumn time.Time) {
	at := from.In(loc)
	for i := 0; i < 8 && (spring.IsZero() || autumn.IsZero()); i++ {
		_, before := at.Zone()
		_, end := at.ZoneBounds()
		if end.IsZero() {
			break
		}
		if _, after := end.In(loc).Zone(); after > before && spring.IsZero() {
			spring = end.In(loc)
		} else if after < before && autumn.IsZero() {
			autumn = end.In(loc)
		}
		at = end.In(loc)
	}
	return spring, autumn
}

// sameDay keeps only month mo, day d.
func sameDay(mo time.Month, d int) func(time.Month, int) bool {
	return func(m time.Month, x int) bool { return m == mo && x == d }
}

// startLaunching starts the candidate with args and the browser launch on (the
// pinned browser is the system default) and returns it with its origin.
func startLaunching(t *testing.T, s *scenario.S, args ...string) (*dshHost, string) {
	t.Helper()
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, append([]string{"--home", s.Home}, args...)...)
	s.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	return h, originOf(storageLaunchLink(t, h, 2*time.Minute))
}

// rcKill ends pid from the operating system, with no chance to clean up.
func rcKill(t *testing.T, pid int) {
	t.Helper()
	cmd := "kill -9 " + strconv.Itoa(pid)
	if runtime.GOOS == "windows" {
		cmd = "taskkill /F /PID " + strconv.Itoa(pid)
	}
	if out, err := shell(t, cmd); err != nil {
		t.Fatalf("killing the host (pid %d): %v\n%s", pid, err, out)
	}
}

// rcHostPID is the pid of the candidate's dsh itself, from its runtime record
// in home (host.launch Record): h is the terminal host that started it
// (startDshOnTerminal), a separate process. It waits for exactly one record
// whose process runs, and fails when that is h's own pid.
func rcHostPID(t *testing.T, h *dshHost, home string) int {
	t.Helper()
	var alive []int
	pollUntil(30*time.Second, 200*time.Millisecond, func() bool {
		alive = alive[:0]
		for _, r := range runtimeRecords(t, home) {
			if r.PID > 0 && pidAlive(t, r.PID) {
				alive = append(alive, r.PID)
			}
		}
		return len(alive) == 1
	})
	switch {
	case len(alive) != 1:
		t.Fatalf("%s/run names %d running hosts %v, want the candidate's one", home, len(alive), alive)
	case alive[0] == h.pid():
		t.Fatalf("the runtime record names the terminal host (pid %d), not the candidate it started", alive[0])
	}
	return alive[0]
}

// rcCrash kills the candidate's host from the operating system (rcHostPID, not
// its terminal host), confirms that process is gone and that its terminal host
// then exits with it, and returns the killed pid.
func rcCrash(t *testing.T, h *dshHost, home string) int {
	t.Helper()
	pid := rcHostPID(t, h, home)
	rcKill(t, pid)
	goneWithin(t, pid, "the killed host", 30*time.Second)
	if !h.await(time.Minute) {
		t.Errorf("the terminal host (pid %d) still runs a minute after its host (pid %d) was killed", h.pid(), pid)
	}
	return pid
}

// rcSeqs compares one tab's stream with want, the session's persisted seqs
// (storedHistory), the authoritative sequence. The page is drawn up to after
// (its #stream-cursor data-after, ui/transcript) and its stream resumes past it
// (host/stream Resume), so got, the seq of every session event the stream
// delivered since, in order and across its resets, must be the start of want's
// seqs past after: every seq once and in order, nothing missing before or
// between them and nothing that was not persisted. after must be a persisted
// seq or below the first. whole also requires want's end; without it a later
// suffix may still be streaming.
func rcSeqs(want []int64, after int64, got []int64, whole bool) error {
	if len(want) == 0 {
		return errors.New("the session has no persisted events to compare with")
	}
	if after >= want[0] && !slices.Contains(want, after) {
		return fmt.Errorf("the page is drawn up to seq %d, which was never persisted (persisted %v)", after, want)
	}
	want = slices.DeleteFunc(slices.Clone(want), func(s int64) bool { return s <= after })
	for i, g := range got {
		switch j := slices.Index(want, g); {
		case slices.Contains(got[:i], g):
			return fmt.Errorf("seq %d is shown twice: %v", g, got)
		case g <= after:
			return fmt.Errorf("seq %d is streamed again although the page is drawn up to seq %d", g, after)
		case j < 0:
			return fmt.Errorf("seq %d is shown but was never persisted (persisted past %d: %v)", g, after, want)
		case j > i:
			return fmt.Errorf("seqs %v are missing before seq %d (shown %v, persisted %v)", want[i:j], g, got, want)
		}
	}
	if len(got) == 0 {
		return fmt.Errorf("no seq is streamed past seq %d; persisted past it %v", after, want)
	}
	if whole && len(got) < len(want) {
		return fmt.Errorf("seqs %v are missing at the end (shown %v)", want[len(got):], got)
	}
	return nil
}

// rcStoredSeqs is the seqs of session's persisted history in home.
func rcStoredSeqs(t *testing.T, s *scenario.S, home, session string) []int64 {
	t.Helper()
	var out []int64
	for _, e := range storedHistory(t, s, home, session) {
		out = append(out, e.Seq)
	}
	return out
}

// tokenFree reports whether no address carries a launch token.
func tokenFree(addrs ...string) bool {
	for _, a := range addrs {
		if strings.Contains(a, tokenMark) || strings.Contains(strings.ToLower(a), "token=") {
			return false
		}
	}
	return true
}
