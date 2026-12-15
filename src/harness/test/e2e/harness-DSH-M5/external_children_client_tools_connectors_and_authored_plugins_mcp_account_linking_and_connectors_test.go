//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/skillset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The e2e suite of Stage 5.4 (DH-S-52 steps 52.5 and 52.6, C191, C192, C241,
// M5-TC-17, P-37). The account rows run the real oauth.Manager against
// testkit/stubmcp in OAuth mode and testkit/fakeoauth, both on loopback, with a
// keychain-held in-process secret store and the fake clock. The browser's
// round trip is the fake issuer's approval followed by a real GET of the
// callback URL on a loopback listener that serves oauth.CallbackPath. The
// skill-set row composes connector.skillset in a cordis tree over
// skill.registry. The review row reads the committed evidence and runs git.

const malFeature = "external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors.feature"

// malWait bounds each request to the stub or the issuer.
const malWait = 15 * time.Second

// malP37Files are the files P-37 puts under review (implementation-plan.md,
// P-37 "Files under review"), relative to the repository root.
var malP37Files = []string{
	"src/harness/internal/connect/mcp/oauth/oauth.go",
	"src/harness/internal/connect/mcp/oauth/link.go",
	"src/harness/internal/connect/mcp/accounts.go",
	"src/harness/internal/connect/mcp/connectors.go",
	"src/harness/internal/connect/mcp/component.go",
	"src/harness/internal/connect/mcp/bridge.go",
	"src/harness/internal/connect/connector/connector.go",
	"src/harness/internal/connect/connector/hosted/hosted.go",
	"src/harness/internal/connect/connector/cliaccount/cliaccount.go",
	"src/harness/internal/connect/connector/cliaccount/component.go",
	"src/harness/internal/connect/connector/skillset/skillset.go",
	"src/harness/internal/connect/connector/skillset/component.go",
	"src/harness/internal/archtest/secrets.go",
}

var (
	malFullSHA = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	// malItem marks a checklist item in the row: "(N)" as P-37 numbers them,
	// or "item N".
	malItem = regexp.MustCompile(`(?i)\(\s*([1-9])\s*\)|\bitem\s+([1-9])\b`)
	malPass = regexp.MustCompile(`(?i)\bpass\b`)
	malFail = regexp.MustCompile(`(?i)\bfail\b`)
)

// malSuite is the suite's *testing.T, set by the TestE2E entrypoint.
var malSuite struct{ t *testing.T }

type malState struct {
	// The review row.
	repo, row, reviewed, head, diff string

	// The account rows.
	server   string
	clk      *clock.Manual
	iss      *fakeoauth.Issuer
	spec     conn.Spec
	direct   http.RoundTripper
	store    *secret.Store
	m        *oauth.Manager
	logPath  string
	logFile  *os.File
	prevLog  *slog.Logger
	callback *httptest.Server
	origin   string
	// health is the fleet's health of the server after the revocation, then
	// after the refused refresh; pages are the connections page drawn from each.
	health []mcp.ServerHealth
	pages  []string

	// The skill-set row.
	cordis   *cordis.Context
	reg      skill.Registry
	setsRoot string
	archive  string
	pin      string
	lastErr  error
	fibers   []*cordis.Fiber
}

func (s *malState) tempDir() (string, error) {
	if malSuite.t == nil {
		return "", errors.New("the suite's testing.T is not set: run through TestE2E_external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors")
	}
	return filepath.EvalSymlinks(malSuite.t.TempDir())
}

func (s *malState) dispose() {
	for _, f := range s.fibers {
		f.Dispose()
	}
	if s.cordis != nil {
		s.cordis.Dispose()
	}
	if s.callback != nil {
		s.callback.Close()
	}
	if s.prevLog != nil {
		slog.SetDefault(s.prevLog)
	}
	if s.logFile != nil {
		_ = s.logFile.Close()
	}
}

// ---- Review outcome covers the merged files (P-37) ----

func malGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	fmt.Printf("    $ git %s\n", strings.Join(args, " "))
	if err != nil {
		return out.String(), fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// p37Row reads the P-37 row of the evidence file and resolves the PR head:
// the checkout's HEAD, in a full-history clone.
func (s *malState) p37Row(rel string) error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("fail (preflight: git): %w", err)
	}
	top, err := malGit(".", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: git): %w", err)
	}
	s.repo = strings.TrimSpace(top)
	if shallow, err := malGit(s.repo, "rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(shallow) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): the checkout is shallow (%q, %v); fetch with fetch-depth: 0", strings.TrimSpace(shallow), err)
	}
	head, err := malGit(s.repo, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	s.head = strings.TrimSpace(head)
	b, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the evidence file: %w", err)
	}
	// The outcome row is the last line naming P-37 and a full commit: a
	// later review on a later commit supersedes an earlier one.
	var named []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if strings.Contains(l, "P-37") {
			named = append(named, l)
			if malFullSHA.MatchString(l) {
				s.row = l
			}
		}
	}
	switch {
	case s.row != "":
	case len(named) == 0:
		return fmt.Errorf("%s has no P-37 row: Forge's review crew's outcome on the Stage 5.4 files "+
			"(implementation-plan.md P-37: reviewer, reviewed commit in full, file list, a pass/fail verdict per item) was never recorded", rel)
	default:
		return fmt.Errorf("%s names P-37 but no line of it names a full 40-hex reviewed commit:\n%s", rel, strings.Join(named, "\n"))
	}
	s.reviewed = malFullSHA.FindString(s.row)
	fmt.Printf("    P-37 row names %s; PR head %s\n", s.reviewed, s.head)
	return nil
}

// haveCommit makes sure the reviewed commit is in the clone, fetching it from
// origin when the squash merge left it off the checked-out history.
func (s *malState) haveCommit(sha string) error {
	if _, err := malGit(s.repo, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return nil
	}
	if _, err := malGit(s.repo, "fetch", "--no-tags", "--quiet", "origin", sha); err != nil {
		return fmt.Errorf("fail (preflight: full-history checkout): the reviewed commit %s is not in the clone and cannot be fetched: %w", sha, err)
	}
	_, err := malGit(s.repo, "cat-file", "-e", sha+"^{commit}")
	return err
}

func (s *malState) diffReviewed() error {
	if s.reviewed == "" {
		return errors.New("no reviewed commit: the P-37 row step did not run")
	}
	if err := s.haveCommit(s.reviewed); err != nil {
		return err
	}
	out, err := malGit(s.repo, append([]string{"diff", "--name-only", s.reviewed, s.head, "--"}, malP37Files...)...)
	if err != nil {
		return err
	}
	s.diff = out
	return nil
}

func (s *malState) printsNothing() error {
	if d := strings.TrimSpace(s.diff); d != "" {
		return fmt.Errorf("P-37 files changed after the reviewed commit %s, so its outcome does not cover the PR head %s:\n%s", s.reviewed, s.head, d)
	}
	return nil
}

func (s *malState) namesCommitInFull() error {
	out, err := malGit(s.repo, "rev-parse", "--verify", s.reviewed+"^{commit}")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(out); got != s.reviewed {
		return fmt.Errorf("the row's %s resolves to %s, not to itself", s.reviewed, got)
	}
	if n := len(malFullSHA.FindAllString(s.row, -1)); n != 1 {
		return fmt.Errorf("the row names %d full commits, want the one reviewed commit:\n%s", n, s.row)
	}
	return nil
}

// itemsAre checks that items (1) to (5) each carry the verdict want and none
// carries "fail".
func (s *malState) itemsAre(want string) error {
	if !strings.EqualFold(want, "pass") {
		return fmt.Errorf("unsupported verdict %q", want)
	}
	marks := malItem.FindAllStringSubmatchIndex(s.row, -1)
	verdict := map[string]string{}
	for i, m := range marks {
		var n string
		if m[2] >= 0 {
			n = s.row[m[2]:m[3]]
		} else {
			n = s.row[m[4]:m[5]]
		}
		end := len(s.row)
		if i+1 < len(marks) {
			end = marks[i+1][0]
		}
		seg := s.row[m[1]:end]
		switch {
		case malFail.MatchString(seg):
			verdict[n] = "fail"
		case malPass.MatchString(seg) && verdict[n] == "":
			verdict[n] = "pass"
		case verdict[n] == "":
			verdict[n] = "none"
		}
	}
	var bad []string
	for i := 1; i <= 5; i++ {
		n := fmt.Sprint(i)
		if verdict[n] != "pass" {
			bad = append(bad, fmt.Sprintf("(%s) %s", n, cmpOr(verdict[n], "missing")))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("checklist items not pass: %s\n%s", strings.Join(bad, ", "), s.row)
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---- Account rows (M5-TC-17) ----

func (s *malState) issuerWith(tokens ...string) error {
	if malSuite.t == nil {
		return errors.New("the suite's testing.T is not set")
	}
	s.clk = clock.NewManual(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	s.iss = fakeoauth.New(malSuite.t, fakeoauth.Options{Now: s.clk.Now, TTL: time.Hour, ClientID: "dsh", AccessTokens: tokens})
	s.spec = stubmcp.HTTPOAuth(malSuite.t, stubmcp.Options{}, s.iss.URL, s.iss.Valid)
	s.direct = s.spec.HTTP.Client.Transport
	return nil
}

func (s *malState) stubAndIssuer() error { return s.issuerWith() }

// manager builds the account manager whose log is the scenario's session log
// (a JSON file at debug level, also the process default logger), with its
// callback served on a loopback listener.
func (s *malState) manager(server string) error {
	if s.iss == nil {
		return errors.New("no issuer: add the stubmcp step first")
	}
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	s.logPath = filepath.Join(dir, "session.log")
	if s.logFile, err = os.Create(s.logPath); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(s.logFile, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s.prevLog = slog.Default()
	slog.SetDefault(log)

	sdir := filepath.Join(dir, "secrets")
	s.store = secret.NewStore(file.New(sdir, file.Options{Keys: keychain.Key(keychain.NewMemory(), sdir)}))
	s.server = server

	mux := http.NewServeMux()
	s.callback = httptest.NewServer(mux)
	s.origin = s.callback.URL
	s.m, err = oauth.New(oauth.Options{Secrets: s.store, Client: s.iss.Client(), Origin: func() string { return s.origin },
		Now: s.clk.Now, Log: log},
		oauth.Server{Name: server, Issuer: s.iss.URL, Resource: s.spec.HTTP.URL, ClientID: "dsh", Scope: "tickets.read"})
	if err != nil {
		return err
	}
	mux.HandleFunc("GET "+oauth.CallbackPath(server), func(w http.ResponseWriter, r *http.Request) {
		if err := s.m.Callback(r.Context(), server, r.URL.Query()); err != nil {
			http.Error(w, "the account was not linked: "+string(herr.Kind(err)), http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "linked")
	})
	return nil
}

func (s *malState) phase() oauth.Phase {
	for _, a := range s.m.Accounts(context.Background()) {
		if a.Server == s.server {
			return a.Phase
		}
	}
	return ""
}

// link runs the person's flow: Link, the issuer's approval, then the browser's
// GET of the callback on the loopback listener.
func (s *malState) link() error {
	if s.m == nil {
		return errors.New("no account manager")
	}
	ctx, cancel := context.WithTimeout(context.Background(), malWait)
	defer cancel()
	authURL, err := s.m.Link(ctx, s.server)
	if err != nil {
		return err
	}
	if p := s.phase(); p != oauth.Linking {
		return fmt.Errorf("phase during the attempt = %s, want linking", p)
	}
	cb, err := s.iss.Approve(authURL)
	if err != nil {
		return err
	}
	want := s.origin + oauth.CallbackPath(s.server)
	if got := cb.Scheme + "://" + cb.Host + cb.Path; got != want || !strings.HasPrefix(cb.Path, "/connect/") {
		return fmt.Errorf("the issuer redirected to %s, want the fixed callback %s under /connect/", got, want)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cb.String(), nil)
	if err != nil {
		return err
	}
	resp, err := s.callback.Client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the callback answered %s: %s", resp.Status, body)
	}
	if p := s.phase(); p != oauth.Linked {
		return fmt.Errorf("phase after the callback = %s, want linked", p)
	}
	return nil
}

// reach dials the stub through the account's transport and lists its tools.
func (s *malState) reach() error {
	spec := conn.Spec{HTTP: &conn.HTTP{URL: s.spec.HTTP.URL, Client: &http.Client{Transport: s.m.Transport(s.server, s.direct)}}}
	ctx, cancel := context.WithTimeout(context.Background(), malWait)
	defer cancel()
	c, err := conn.Dial(ctx, spec)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	_, err = c.ListTools(ctx)
	return err
}

func (s *malState) reachable() error {
	if err := s.reach(); err != nil {
		return fmt.Errorf("the server is not reachable: %w", err)
	}
	return nil
}

func (s *malState) reachableTimes(n int) error {
	for i := range n {
		if err := s.reach(); err != nil {
			return fmt.Errorf("reach %d of %d: %w", i+1, n, err)
		}
	}
	return nil
}

// refused reaches the server and requires the account's transport to refuse
// the request unsent with reason: no request, with or without a bearer token,
// reaches the stub. A dial timeout, a closed stub or the stub's own 401 fails
// the step, so it holds only when the missing grant cut access.
func (s *malState) refused(reason string) error {
	sent, bearer := 0, 0
	direct := s.direct
	s.direct = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent++
		if strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
			bearer++
		}
		return direct.RoundTrip(req)
	})
	err := s.reach()
	s.direct = direct
	if err == nil {
		return errors.New("the server was reached without a linked account")
	}
	if !herr.Has(err, herr.Reason(reason)) && !strings.Contains(fmt.Sprint(err), reason) {
		return fmt.Errorf("the refusal = %v, want %s", err, reason)
	}
	if sent != 0 {
		return fmt.Errorf("%d request(s) reached the stub (%d with a bearer token), want none", sent, bearer)
	}
	return nil
}

func (s *malState) refusedBeforeLink(reason string) error {
	if p := s.phase(); p != oauth.Unlinked {
		return fmt.Errorf("phase before link = %s, want unlinked", p)
	}
	return s.refused(reason)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func (s *malState) expire() error {
	s.clk.Advance(2 * time.Hour)
	return nil
}

func (s *malState) exchangesAndRefreshes(ex, re int) error {
	if c := s.iss.Counts(); c.Exchanges != ex || c.Refreshes != re {
		return fmt.Errorf("issuer counts = %+v, want %d code exchange(s) and %d refresh request(s)", c, ex, re)
	}
	return nil
}

func (s *malState) unlink() error {
	ctx, cancel := context.WithTimeout(context.Background(), malWait)
	defer cancel()
	return s.m.Unlink(ctx, s.server)
}

func (s *malState) revocations(n int) error {
	if c := s.iss.Counts(); c.Revocations != n {
		return fmt.Errorf("revocations = %d, want %d", c.Revocations, n)
	}
	return nil
}

func (s *malState) noSecretLeft() error {
	refs, err := s.store.Stored(context.Background())
	if err != nil {
		return err
	}
	var left []string
	for _, r := range refs {
		if strings.HasPrefix(r.String(), "secret://mcp/"+s.server+"/") {
			left = append(left, r.String())
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("secrets after unlink = %v, want none", left)
	}
	if p := s.phase(); p != oauth.Unlinked {
		return fmt.Errorf("phase after unlink = %s, want unlinked", p)
	}
	return nil
}

// tokenRevoked revokes tok at the issuer, as a person would at the vendor: the
// server then refuses it, and once it expires the refresh is refused too. After
// each refusal a real fleet reaches the server through the account's
// transport, as mcp.fleet's admission does, so the page draws the fleet's own
// failure text rather than one the test composed.
func (s *malState) tokenRevoked(tok string) error {
	if !s.iss.Valid(tok) {
		return fmt.Errorf("the issuer did not issue %s", tok)
	}
	resp, err := s.iss.Client().PostForm(s.iss.URL+fakeoauth.RevokePath, map[string][]string{"token": {tok}})
	if err != nil {
		return err
	}
	resp.Body.Close()
	if err := s.reach(); err == nil {
		return errors.New("a revoked token was accepted")
	}
	if err := s.admit(); err != nil {
		return fmt.Errorf("after the revocation: %w", err)
	}
	s.clk.Advance(2 * time.Hour)
	expired := s.reach()
	if !herr.Has(expired, oauth.ReasonAuthorizationRequired) && !strings.Contains(fmt.Sprint(expired), string(oauth.ReasonAuthorizationRequired)) {
		return fmt.Errorf("the refused refresh = %v, want %s", expired, oauth.ReasonAuthorizationRequired)
	}
	if err := s.admit(); err != nil {
		return fmt.Errorf("after the refused refresh: %w", err)
	}
	return nil
}

// admit adds the server to a fleet over the account's transport, as
// mcp.admit does for an oauth server, and keeps the health mcp.Health reports
// for it: the fleet's status cell and the add's error.
func (s *malState) admit() error {
	ctx, cancel := context.WithTimeout(context.Background(), malWait)
	defer cancel()
	f := fleet.New(fleet.Options{})
	defer func() { _ = f.Close(ctx) }()
	client := *s.spec.HTTP.Client
	client.Transport = s.m.Transport(s.server, s.direct)
	err := f.Add(ctx, fleet.Entry{Name: s.server, StartupTimeout: malWait,
		HTTP: &conn.HTTP{URL: s.spec.HTTP.URL, Headers: s.spec.HTTP.Headers, Client: &client}})
	if err == nil {
		return errors.New("the fleet connected with a revoked account")
	}
	st, listed := f.Status(s.server)
	if !listed || st.State != fleet.Failed || st.Message == "" {
		return fmt.Errorf("the fleet's status = %+v (listed %v), want failed with its reason", st, listed)
	}
	s.health = append(s.health, mcp.ServerHealth{Name: s.server, Listed: listed, Status: st, Err: err})
	return nil
}

// searched renders the connections page from each health the fleet reported,
// then unlinks so the log also holds the revocation's events.
func (s *malState) searched() error {
	ctx := context.Background()
	for _, h := range s.health {
		page, err := settings.ConnectionCards(ctx, ui.Req{Lang: "en"}, settings.Deps{
			MCP: func() ([]mcp.ServerHealth, bool) { return []mcp.ServerHealth{h}, true },
		})
		if err != nil {
			return err
		}
		s.pages = append(s.pages, page.String())
	}
	if len(s.pages) == 0 {
		return errors.New("no fleet health to draw: the revocation step did not run")
	}
	if err := s.unlink(); err != nil {
		return err
	}
	return s.logFile.Sync()
}

func (s *malState) sessionLog() (string, error) {
	b, err := os.ReadFile(s.logPath)
	return string(b), err
}

// logRecordsEvents checks the oauth manager's own account events. No harness
// component logs a server's failure to reach it (the fleet keeps it in its
// status cell, which the page draws), so the log's token check covers only
// the manager's lines; the test writes none of its own.
func (s *malState) logRecordsEvents() error {
	text, err := s.sessionLog()
	if err != nil {
		return err
	}
	for _, ev := range []string{"mcp account link started", "mcp account linked", "mcp account unlinked"} {
		if !strings.Contains(text, ev) {
			return fmt.Errorf("the session log has no %q event:\n%s", ev, text)
		}
	}
	return nil
}

// pageDraws checks the page drawn after the revocation, when the server itself
// refuses the token. The page after the refused refresh is searched for the
// token too, but its reason is whatever the fleet classified the transport's
// refusal as.
func (s *malState) pageDraws(server, reason string) error {
	if len(s.pages) == 0 {
		return errors.New("no connections page was drawn")
	}
	if page := s.pages[0]; !strings.Contains(page, `id="mcp-`+server+`"`) || !strings.Contains(page, reason) {
		return fmt.Errorf("the connections page does not draw %s's failure %s:\n%s", server, reason, page)
	}
	return nil
}

func (s *malState) neitherContains(tok string) error {
	text, err := s.sessionLog()
	if err != nil {
		return err
	}
	bodies := map[string]string{"session log": text}
	for i, p := range s.pages {
		bodies[fmt.Sprintf("connections page %d", i+1)] = p
	}
	for name, body := range bodies {
		if strings.Contains(body, tok) {
			return fmt.Errorf("the %s contains %s:\n%s", name, tok, body)
		}
	}
	return nil
}

// ---- Skill set only from a local directory ----

func (s *malState) registry() error {
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	s.setsRoot = filepath.Join(dir, "skillsets")
	s.cordis = cordis.New()
	s.cordis.Loggers().ClearExporters()
	s.reg = skill.New(skill.Default(), nil)
	_, err = skill.Key.Provide(s.cordis, s.reg)
	return err
}

// archiveWith writes set.tar.gz with one top-level directory holding name's
// SKILL.md.
func (s *malState) archiveWith(name string) error {
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	body := "---\ndescription: The vendor " + name + "\n---\nRead the " + name + ".\n"
	for _, h := range []*tar.Header{
		{Name: "vendor-skills-abc/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "vendor-skills-abc/" + name + "/SKILL.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if h.Size > 0 {
			if _, err := io.WriteString(tw, body); err != nil {
				return err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	s.archive = filepath.Join(dir, "set.tar.gz")
	if err := os.WriteFile(s.archive, b.Bytes(), 0o600); err != nil {
		return err
	}
	m, err := skillset.Inspect(context.Background(), s.archive, 0)
	if err != nil {
		return err
	}
	s.pin = m.Digest
	return nil
}

// turnOn composes connector.skillset with the one set and waits for it.
func (s *malState) turnOn(set skillset.Set) error {
	if s.cordis == nil {
		return errors.New("no skill registry")
	}
	f, err := s.cordis.Use(skillset.Component, skillset.Config{Root: s.setsRoot, Sets: []skillset.Set{set}})
	if err == nil {
		s.fibers = append(s.fibers, f)
		err = f.Wait()
	}
	s.lastErr = err
	return nil
}

func (s *malState) turnOnURL(name, url string) error {
	pin := s.pin
	if pin == "" {
		pin = "sha256:" + strings.Repeat("0", 64)
	}
	return s.turnOn(skillset.Set{Name: name, Source: url, Digest: pin})
}

func (s *malState) refusedWith(code string) error {
	if !herr.Has(s.lastErr, herr.Reason(code)) {
		return fmt.Errorf("turning the set on = %v, want %s", s.lastErr, code)
	}
	return nil
}

func (s *malState) nothingWritten() error {
	if _, err := os.Stat(s.setsRoot); !os.IsNotExist(err) {
		ents, _ := os.ReadDir(s.setsRoot)
		return fmt.Errorf("a refused set wrote under the root (%v): %v", err, ents)
	}
	return nil
}

func (s *malState) turnOnArchive(name string) error {
	if s.archive == "" {
		return errors.New("no archive")
	}
	if err := s.turnOn(skillset.Set{Name: name, Source: s.archive, Digest: s.pin}); err != nil {
		return err
	}
	if s.lastErr != nil {
		return fmt.Errorf("turning the local archive on: %w", s.lastErr)
	}
	return nil
}

// checked reads the installed copy's manifest: the set's files, digested, are
// the pin. A pin the archive does not match is refused.
func (s *malState) checked() error {
	dir := filepath.Join(s.setsRoot, "vendor", strings.TrimPrefix(s.pin, "sha256:"))
	b, err := os.ReadFile(filepath.Join(dir, skillset.ManifestName))
	if err != nil {
		return fmt.Errorf("the installed copy has no manifest: %w", err)
	}
	var m skillset.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if m.Digest != s.pin || m.Source != s.archive || len(m.Files) != 1 {
		return fmt.Errorf("installed manifest = %+v, want the pin %s of %s with its one file", m, s.pin, s.archive)
	}
	svc := skillset.New(filepath.Join(filepath.Dir(s.setsRoot), "mismatch"))
	defer svc.Close()
	if err := svc.Register(skillset.Set{Name: "vendor", Source: s.archive, Digest: "sha256:" + strings.Repeat("1", 64)}); err != nil {
		return err
	}
	if _, err := svc.Install(context.Background(), "vendor"); !herr.Has(err, skillset.ReasonDigestMismatch) {
		return fmt.Errorf("the archive under a wrong pin = %v, want %s", err, skillset.ReasonDigestMismatch)
	}
	return nil
}

func (s *malState) loaded(name, set string) error {
	ctx := context.Background()
	cat, err := s.reg.Snapshot(ctx, skill.View{})
	if err != nil {
		return err
	}
	e, ok := cat.Lookup(name)
	if !ok || e.Provider != skillset.ComponentName+"."+set {
		return fmt.Errorf("the catalogue has no %s from %s: %+v", name, set, cat)
	}
	d, err := s.reg.Load(ctx, skill.View{}, name, skill.ByModel)
	if err != nil {
		return err
	}
	if !strings.Contains(d.Body.Text, "Read the "+name+".") {
		return fmt.Errorf("loaded %s = %q", name, d.Body.Text)
	}
	return nil
}

// ---- Step trace ----

// malKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var malKW map[string][]string

func malKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(malFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type malTraced struct {
	id, text string
	done     bool
}

// malTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type malTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []malTraced
	start   time.Time
	failed  bool
}

func (tr *malTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = malTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(malKW[tr.name]) {
			kw = malKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, malTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := malKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors(ctx *godog.ScenarioContext) {
	s := &malState{}
	(&malTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^the P-37 row in "([^"]*)" and the PR head$`, s.p37Row)
	ctx.Step(`^git diff --name-only runs from the reviewed commit to the PR head over the P-37 files$`, s.diffReviewed)
	ctx.Step(`^it prints nothing$`, s.printsNothing)
	ctx.Step(`^the row names that commit in full$`, s.namesCommitInFull)
	ctx.Step(`^each of the five checklist items is "([^"]*)"$`, s.itemsAre)

	ctx.Step(`^stubmcp in OAuth mode behind the fake issuer on loopback$`, s.stubAndIssuer)
	ctx.Step(`^stubmcp in OAuth mode behind a fake issuer that issues "([^"]*)"$`, func(tok string) error { return s.issuerWith(tok) })
	ctx.Step(`^an account manager for "([^"]*)" on the fake clock over an in-process secret store$`, s.manager)
	ctx.Step(`^before the account is linked the server is refused "([^"]*)" with no request sent$`, s.refusedBeforeLink)
	ctx.Step(`^the account is linked through the loopback callback$`, s.link)
	ctx.Step(`^the server is reachable$`, s.reachable)
	ctx.Step(`^the access token expires on the fake clock$`, s.expire)
	ctx.Step(`^the server is reachable (\d+) times$`, s.reachableTimes)
	ctx.Step(`^the issuer served (\d+) code exchange and (\d+) refresh request$`, s.exchangesAndRefreshes)
	ctx.Step(`^the account is unlinked$`, s.unlink)
	ctx.Step(`^the issuer served (\d+) revocation request$`, s.revocations)
	ctx.Step(`^no secret of the account is left in the store$`, s.noSecretLeft)
	ctx.Step(`^the server is refused "([^"]*)" with no request sent$`, s.refused)

	ctx.Step(`^the issuer revoked "([^"]*)", so the server refuses it and the refresh is refused$`, s.tokenRevoked)
	ctx.Step(`^the session log and the connections page render are searched$`, s.searched)
	ctx.Step(`^the session log records the account events$`, s.logRecordsEvents)
	ctx.Step(`^the connections page draws the server "([^"]*)" with "([^"]*)"$`, s.pageDraws)
	ctx.Step(`^neither contains "([^"]*)"$`, s.neitherContains)

	ctx.Step(`^a skill registry and a skill-set root in a temp dir$`, s.registry)
	ctx.Step(`^a temp dir archive holding the skill "([^"]*)"$`, s.archiveWith)
	ctx.Step(`^the skill-set connector "([^"]*)" pointed at "([^"]*)" is turned on$`, s.turnOnURL)
	ctx.Step(`^it is refused "([^"]*)"$`, s.refusedWith)
	ctx.Step(`^nothing is written under the skill-set root$`, s.nothingWritten)
	ctx.Step(`^the skill-set connector "([^"]*)" pointed at the temp dir archive is turned on$`, s.turnOnArchive)
	ctx.Step(`^the installed copy is checked against its pin$`, s.checked)
	ctx.Step(`^the skill "([^"]*)" is loaded from the set "([^"]*)"$`, s.loaded)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors(t *testing.T) {
	malSuite.t = t
	t.Cleanup(func() { malSuite.t = nil })
	var err error
	if malKW, err = malKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_mcp_account_linking_and_connectors,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{malFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the MCP account linking and connectors scenarios failed")
	}
}
