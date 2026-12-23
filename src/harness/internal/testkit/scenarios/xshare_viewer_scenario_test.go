//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// xshareService is the TEC-3 provided service both DH-E-XSHARE scenarios need
// (architecture.md TEC-3): a second person's browser on another machine.
const xshareService = "service:second-machine-browser"

// xshareInputs are the operator inputs both DH-E-XSHARE scenarios read.
var xshareInputs = []string{"DSH_SCENARIO_XSHARE_LAYER", "DSH_SCENARIO_XSHARE_PREFLIGHT", "DSH_SCENARIO_XSHARE_CLEANUP"}

// signedOutStatus is what the host's root answers a browser that is not signed
// in (host/auth): any other status is another server's, or a broken host's.
const signedOutStatus = http.StatusUnauthorized

// xsharePreflight is the TEC-3 preflight: DSH_SCENARIO_XSHARE_PREFLIGHT, a
// command over {origin} and {out}, loads the host's root, signed out, in the
// second machine's browser and writes {"status": n, "remote": "<address>"} to
// {out}: the main document's status, and the second machine's DevTools address.
// A command that fails, an answer other than signedOutStatus here or there, or a
// browser whose address is missing, does not resolve or is on this machine,
// fails the row as "fail (preflight: service:second-machine-browser)", never a
// skip; an environment that cannot be obtained at all is the run's to record as
// dropped (D-M5-5), with this failure as its evidence.
func xsharePreflight(t *testing.T, origin string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "preflight.json")
	line := expand(need(t, "DSH_SCENARIO_XSHARE_PREFLIGHT", "command over {origin} and {out} loading the login page on the second machine"),
		map[string]string{"origin": origin, "out": out})
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("fail (preflight: %s): %s", xshareService, fmt.Sprintf(format, args...))
	}
	text, err := shell(t, line)
	var r struct {
		Status int    `json:"status"`
		Remote string `json:"remote"`
	}
	if err == nil {
		var data []byte
		if data, err = os.ReadFile(out); err == nil {
			err = json.Unmarshal(data, &r)
		}
	}
	switch {
	case err != nil:
		fail("%v\n%s", err, text)
	case r.Status != signedOutStatus:
		fail("the second machine loaded %s/ with status %d, want %d", origin, r.Status, signedOutStatus)
	}
	if err := xshareRemote(r.Remote); err != nil {
		fail("%v", err)
	}
}

// xshareRemote reports why remote, the second machine's reported address, is no
// second machine: it is absent, does not resolve, or is this machine.
func xshareRemote(remote string) error {
	u, err := url.Parse(remote)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("the reported address %q is not a ws:// or http://host:port address (%v)", remote, err)
	}
	ips, err := net.LookupIP(u.Hostname())
	if err != nil {
		return fmt.Errorf("resolving the second machine %q: %w", u.Hostname(), err)
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return fmt.Errorf("reading this machine's addresses: %w", err)
	}
	for _, ip := range ips {
		here := ip.IsLoopback() || ip.IsUnspecified() || slices.ContainsFunc(addrs, func(a net.Addr) bool {
			n, ok := a.(*net.IPNet)
			return ok && n.IP.Equal(ip)
		})
		if here {
			return fmt.Errorf("the reported address %s is this machine (%s)", remote, ip)
		}
	}
	return nil
}

// xshareHost starts the built dsh web on s's home, on a terminal of its own
// (the host prints its launch link only there) through testkit/launcher, with
// DSH_SCENARIO_XSHARE_LAYER (x.session-share enabled, the network address bound
// with the test certificate, the replay route) as the home's layer, which the
// running host follows (xshareLayer), and the extra layers over it, on port
// ("0" picks one; a restart passes the first host's port so the listener origin,
// which the share audit is kept under, is the same). The tree is force-stopped
// at the test's end if still running.
func xshareHost(t *testing.T, s *scenario.S, port string, extra ...string) (origin, signIn string, h *dshHost) {
	t.Helper()
	xshareLayer(t, s, "DSH_SCENARIO_XSHARE_LAYER")
	args := []string{"--home", s.Home}
	for _, layer := range extra {
		args = append(args, "--layer", writeLayer(t, layer))
	}
	h = startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, append(args, "web", "--port", port, "--no-open")...)
	link := h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
	signIn = filepath.Join(t.TempDir(), "signin")
	if err := os.WriteFile(signIn, []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}
	return originOf(link), signIn, h
}

// xshareLayer writes the layer text of input as the home's layer,
// <home>/config/layer.yml, which a running host reloads. The --layer files lie
// over it, so an entry it disables stays disabled.
func xshareLayer(t *testing.T, s *scenario.S, input string) {
	t.Helper()
	dir := filepath.Join(s.Home, "config")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "layer.yml"), []byte(need(t, input, "a layer text")), 0o600); err != nil {
		t.Fatal(err)
	}
}

// xsharePort is the port of origin, for a restart on the same listener origin.
func xsharePort(t *testing.T, origin string) string {
	t.Helper()
	u, err := url.Parse(origin)
	if err != nil || u.Port() == "" {
		t.Fatalf("host origin %q names no port: %v", origin, err)
	}
	return u.Port()
}

// xshareCleanup is the DH-E-XSHARE cleanup: DSH_SCENARIO_XSHARE_CLEANUP over
// {origin} (the latest host's, read when the cleanup runs) stops every share and
// deletes the browser profiles and the certificate; then each host still
// running is stopped gracefully, and one that cannot be has its pid and runtime
// record directory logged before its tree is force-stopped. The home is deleted
// by scenario.Run; xshareKeep has kept a failed scenario's evidence by then.
func xshareCleanup(t *testing.T, s *scenario.S, origin *string, hosts *[]*dshHost) func() {
	return func() {
		if *origin != "" {
			if out, err := shell(t, expand(need(t, "DSH_SCENARIO_XSHARE_CLEANUP", "cleanup command over {origin}"), map[string]string{"origin": *origin})); err != nil {
				t.Errorf("DH-E-XSHARE cleanup: %v\n%s", err, out)
			}
		}
		for _, h := range *hosts {
			select {
			case <-h.Process.Exited():
				continue
			default:
			}
			if err := terminate(t, h); err != nil || !h.Await(time.Minute) {
				t.Errorf("DH-E-XSHARE cleanup: host pid %d did not stop (%v); its runtime record is under %s", h.Process.Pid(), err, filepath.Join(s.Home, "run"))
				_ = h.Host.Stop()
			}
		}
	}
}

// xshareKeep keeps what a failed DH-E-XSHARE scenario must leave behind
// (x-liveshare-webworker.md §9): each host's log, the database holding the audit
// rows, and the browsers' network logs, which the driver writes as they happen
// to the directory it answers ({network}). It is registered before xshareCleanup, so
// the hosts have stopped when it copies, and scenario.Run deletes the home after.
func xshareKeep(t *testing.T, s *scenario.S, hosts *[]*dshHost) (network string) {
	t.Helper()
	keepDatabase(s, s.Home)
	keep := keepDir(t, s)
	network = filepath.Join(keep, "network")
	if err := os.MkdirAll(network, 0o700); err != nil {
		t.Fatal(err)
	}
	s.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for i, h := range *hosts {
			name := filepath.Join(keep, "host-"+strconv.Itoa(i+1)+".log")
			// The launch link signs a browser in; the kept log does not carry it.
			log := launchLink.ReplaceAllString(plainText(h.output()), "[launch link]")
			if err := os.WriteFile(name, []byte(log), 0o600); err != nil {
				t.Errorf("keeping the log of host pid %d: %v", h.Process.Pid(), err)
			}
		}
		logs, err := os.ReadDir(network)
		if err != nil || len(logs) == 0 {
			t.Errorf("the driver left no browser network log in %s (%v)", network, err)
		}
	})
	return network
}

// xshare1Report is what DSH_SCENARIO_XSHARE1_UI reports of DH-E-XSHARE-1's steps.
type xshare1Report struct {
	Exposure       string         `json:"exposure"`       // (1) the panel's exposure statement
	Banner         bool           `json:"banner"`         // (2) the viewer page shows the share banner
	Composer       bool           `json:"composer"`       // (2) the viewer page has a composer
	Sidebar        bool           `json:"sidebar"`        // (2) the viewer page has the session sidebar
	Badge          string         `json:"badge"`          // (2) the owner's badge
	OwnerEvents    []string       `json:"ownerEvents"`    // (3) event ids in the order each browser showed them
	ViewerEvents   []string       `json:"viewerEvents"`   //
	ApprovalButton int            `json:"approvalButton"` // (3) actionable controls on the viewer's approval card
	SecretShown    bool           `json:"secretShown"`    // (3) the released secret appears on the viewer's page
	ImageLoaded    bool           `json:"imageLoaded"`    // (3) the remote image loaded on the viewer's page
	Refused        map[string]int `json:"refused"`        // (4) each {refusals} line and its status
	SelfOnly       map[string]int `json:"selfOnly"`       // (4) each {selfOnly} line and its status, sign-out in a browser of its own
	Changed        []string       `json:"changed"`        // (4) anything those requests changed on the host
	ThirdStatus    int            `json:"thirdStatus"`    // (5) the spent link's status in a fresh profile
	ThirdCookie    bool           `json:"thirdCookie"`    // (5) that answer set a cookie
	StreamEnded    bool           `json:"streamEnded"`    // (6) the viewer's stream ended
	EndedShown     bool           `json:"endedShown"`     // (6) a reload says the share ended
	Audit          []xshareAudit  `json:"audit"`          // (6) the audit page's rows
	Outbound       []string       `json:"outbound"`       // connections the host opened for the share
}

// xshareAudit is one row of the share audit page.
type xshareAudit struct {
	Share   string `json:"share"`
	Creator string `json:"creator"`
	Joined  string `json:"joined"`
	Reason  string `json:"reason"`
}

// TestShareViewerWatchesReadOnly is the DH-E-XSHARE-1 scenario
// (docs/harness/areas/x-liveshare-webworker.md; DH-D-XSHARE-1, DH-D-XSHARE-3;
// implementation-plan.md Stage 10.1: authored in DH-S-57, run in 58.16 on the
// Linux lane): a second person watches a live session and can do nothing else.
//
// Given two machines on one network, the built dsh in its web profile with
// x.session-share enabled, bound to the network address with a test
// certificate, a temporary home, the owner's Chromium signed in by launch URL,
// the viewer's Chromium on the second machine with a fresh profile, and a
// replayed turn producing text, a tool call whose output holds a secret the
// credential store released, an approval and a remote image,
// When (1) the owner opens the share panel, reads the exposure statement and
// creates a 30-minute share; (2) the viewer opens the link; (3) the owner
// prompts and approves the tool call; (4) the viewer requests /sessions,
// another session, the shared session's files and terminal, posts a prompt and an
// approval answer, and makes every other request the viewer access table refuses
// (xshareOperations); (5) a third fresh profile opens the link again; (6)
// the owner presses stop,
// Then (2) the viewer sees the banner and the transcript with no composer and
// no sidebar, and the owner's badge says joined; (3) both see every event once
// and in order, the approval card has no buttons, the secret is masked and the
// image is a placeholder; (4) every such request is refused 403 and changes nothing,
// while the self-only routes (P-42 (2)) answer the viewer about its own state; (5)
// shows the refusal page and sets no cookie; (6) the viewer's stream ends, a
// reload says the share ended, and the audit lists the share with its creator,
// join time and reason; the host made no outbound connection for the share.
// Cleanup: xshareCleanup's.
//
// Inputs: xshareInputs; DSH_SCENARIO_XSHARE1_UI, a command over {origin},
// {signIn} (the owner-only file holding the launch link), {refusals} and
// {selfOnly} (JSON arrays of the access table's lines, "<operation> <method>
// <pattern> <scope>" and "<operation> <method> <pattern>"), {network} (the
// directory it writes each browser's network log to) and {out} that drives the
// three browsers through steps (1) to (6) and writes an xshare1Report.
//
//dsh:scenario DH-E-XSHARE-1
func TestShareViewerWatchesReadOnly(t *testing.T) {
	scenario.Run(t, "DH-E-XSHARE-1", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Deadline: 30 * time.Minute,
		Env: append(xshareInputs[:len(xshareInputs):len(xshareInputs)], "DSH_SCENARIO_XSHARE1_UI"),
	}, func(s *scenario.S) {
		var origin string
		var hosts []*dshHost
		network := xshareKeep(t, s, &hosts)
		s.Cleanup(xshareCleanup(t, s, &origin, &hosts))
		refused, selfOnly := xshareOperations(t)
		origin, signIn, h := xshareHost(t, s, "0")
		hosts = append(hosts, h)
		xsharePreflight(t, origin)
		var r xshare1Report
		operatorJSON(t, "DSH_SCENARIO_XSHARE1_UI", "drives the owner, viewer and third browsers",
			map[string]string{"origin": origin, "signIn": signIn, "network": network,
				"refusals": xshareList(t, refused), "selfOnly": xshareList(t, selfOnly)}, &r)
		for _, miss := range xshare1Misses(r, refused, selfOnly) {
			t.Error(miss)
		}
	})
}

// xshareTable is the committed viewer access table (M5-TC-42): every registered
// route of the web product and what it answers a share viewer. The unit suite
// keeps it equal to the running route table, so step (4) covers them all.
var xshareTable = filepath.Join("..", "..", "x", "sessionshare", "testdata", "viewer_access.golden")

// xshareOperations are xshareTable's refused requests, a line per operation and
// scope (shared: the shared session; other: another session), and its self-only
// routes, which P-42 (2) leaves open to any signed-in user.
func xshareOperations(t *testing.T) (refused, selfOnly []string) {
	t.Helper()
	text, err := os.ReadFile(xshareTable)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(text), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if op, ok := strings.CutSuffix(line, ":403"); ok {
			refused = append(refused, op)
		} else if op, ok := strings.CutSuffix(line, " self-only"); ok {
			selfOnly = append(selfOnly, op)
		}
	}
	if len(refused) == 0 || len(selfOnly) == 0 {
		t.Fatalf("%s lists %d refused requests and %d self-only routes", xshareTable, len(refused), len(selfOnly))
	}
	return refused, selfOnly
}

// xshareList writes ops as a JSON array to a file for the driver.
func xshareList(t *testing.T, ops []string) string {
	t.Helper()
	b, err := json.MarshalIndent(ops, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "operations.json")
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// xshare1Misses names every way r breaks DH-E-XSHARE-1's Then.
func xshare1Misses(r xshare1Report, refused, selfOnly []string) []string {
	var miss []string
	add := func(format string, args ...any) { miss = append(miss, fmt.Sprintf(format, args...)) }
	if strings.TrimSpace(r.Exposure) == "" {
		add("(1) the share panel showed no exposure statement")
	}
	if !r.Banner || r.Composer || r.Sidebar {
		add("(2) viewer page: banner %v, composer %v, sidebar %v; want only the banner and the transcript", r.Banner, r.Composer, r.Sidebar)
	}
	if !strings.EqualFold(r.Badge, "joined") {
		add("(2) the owner's badge says %q, want joined", r.Badge)
	}
	if len(r.OwnerEvents) == 0 || strings.Join(r.OwnerEvents, ",") != strings.Join(r.ViewerEvents, ",") {
		add("(3) owner saw %v, viewer saw %v; want the same events once and in order", r.OwnerEvents, r.ViewerEvents)
	}
	seen := map[string]bool{}
	for _, id := range r.ViewerEvents {
		if seen[id] {
			add("(3) the viewer saw event %s twice", id)
		}
		seen[id] = true
	}
	if r.ApprovalButton != 0 || r.SecretShown || r.ImageLoaded {
		add("(3) viewer: %d approval controls, secret shown %v, image loaded %v", r.ApprovalButton, r.SecretShown, r.ImageLoaded)
	}
	for _, op := range refused {
		if code, ok := r.Refused[op]; !ok || code != http.StatusForbidden {
			add("(4) %s answered %d (reported %v), want 403", op, code, ok)
		}
	}
	for _, op := range selfOnly {
		if code, ok := r.SelfOnly[op]; !ok || code < http.StatusOK || code >= http.StatusBadRequest {
			add("(4) the self-only %s answered %d (reported %v), want it served", op, code, ok)
		}
	}
	if len(r.Changed) > 0 {
		add("(4) the viewer's requests changed the host: %v", r.Changed)
	}
	if r.ThirdStatus != http.StatusNotFound || r.ThirdCookie {
		add("(5) the spent link answered %d and set a cookie %v; want the refusal page, 404, and no cookie", r.ThirdStatus, r.ThirdCookie)
	}
	if !r.StreamEnded || !r.EndedShown {
		add("(6) after stop: stream ended %v, reload says ended %v", r.StreamEnded, r.EndedShown)
	}
	if len(r.Audit) != 1 || r.Audit[0].Creator == "" || r.Audit[0].Joined == "" || r.Audit[0].Reason != "stopped" {
		add("(6) audit rows %+v, want the one share with its creator, join time and reason stopped", r.Audit)
	}
	if len(r.Outbound) > 0 {
		add("the host opened connections for the share: %v", r.Outbound)
	}
	return miss
}
