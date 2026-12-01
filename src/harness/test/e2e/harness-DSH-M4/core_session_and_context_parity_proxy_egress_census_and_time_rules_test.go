//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/recur"
)

// pecModuleDir is the harness module root, relative to this package.
var pecModuleDir = filepath.Join("..", "..", "..")

// pecDNS is the proxy scenario's in-memory name server: "localhost" is
// 127.0.0.1 and every other name is NXDOMAIN, so nothing reaches a real network.
// It records every name it is asked for.
type pecDNS struct {
	mu    sync.Mutex
	asked []string
}

func (d *pecDNS) resolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go d.serve(server)
		return client, nil
	}}
}

func (d *pecDNS) names() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.asked)
}

// serve answers length-prefixed DNS queries (the stream form the Go resolver uses
// on a connection that is not a PacketConn) until c closes.
func (d *pecDNS) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	for {
		var n [2]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(n[:]))
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		resp := d.answer(q)
		if resp == nil {
			return
		}
		if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(resp))), resp...)); err != nil {
			return
		}
	}
}

func (d *pecDNS) answer(q []byte) []byte {
	if len(q) < 12 || binary.BigEndian.Uint16(q[4:]) != 1 {
		return nil
	}
	var labels []string
	i := 12
	for i < len(q) && q[i] != 0 {
		l := int(q[i])
		if i+1+l > len(q) {
			return nil
		}
		labels = append(labels, string(q[i+1:i+1+l]))
		i += 1 + l
	}
	if i+5 > len(q) {
		return nil
	}
	name := strings.ToLower(strings.Join(labels, "."))
	d.mu.Lock()
	d.asked = append(d.asked, name)
	d.mu.Unlock()
	qtype := binary.BigEndian.Uint16(q[i+1:])
	known := name == "localhost"
	var answer []byte
	if known && qtype == 1 { // A
		answer = append(answer, 0xC0, 12)
		answer = binary.BigEndian.AppendUint16(answer, 1)
		answer = binary.BigEndian.AppendUint16(answer, 1)
		answer = binary.BigEndian.AppendUint32(answer, 60)
		answer = binary.BigEndian.AppendUint16(answer, 4)
		answer = append(answer, 127, 0, 0, 1)
	}
	flags := uint16(0x8580)
	if !known {
		flags |= 3 // NXDOMAIN
	}
	out := append([]byte{}, q[0:2]...)
	out = binary.BigEndian.AppendUint16(out, flags)
	out = binary.BigEndian.AppendUint16(out, 1)
	ancount := uint16(0)
	if answer != nil {
		ancount = 1
	}
	out = binary.BigEndian.AppendUint16(out, ancount)
	out = binary.BigEndian.AppendUint32(out, 0)
	out = append(out, q[12:i+5]...)
	return append(out, answer...)
}

type pecPermit struct {
	kind, dest string
	ctx        context.Context
}

func (p pecPermit) Kind() string             { return p.kind }
func (p pecPermit) Destination() string      { return p.dest }
func (p pecPermit) Context() context.Context { return p.ctx }

type pecState struct {
	// census
	pkgs   []archtest.Package
	graph  []archtest.Dialer
	census []archtest.CensusEntry

	// proxy
	lookup   egress.Lookup
	diags    []egress.Diagnostic
	dns      *pecDNS
	svc      *egress.Service
	ctx      context.Context
	client   *http.Client
	cancel   context.CancelFunc
	routeErr error
	proxyURL string

	// recurrence
	rule  recur.Rule
	loc   *time.Location
	clock time.Time
	got   []time.Time
}

// ---------------------------------------------------------------------------
// Scenario: Census equals the dial-capable dependency set
// ---------------------------------------------------------------------------

func (s *pecState) headOfTheHarnessModule() error {
	if _, err := os.Stat(filepath.Join(pecModuleDir, "cmd", "dsh")); err != nil {
		return fmt.Errorf("the dsh command is not at %s: %w", pecModuleDir, err)
	}
	if _, err := exec.LookPath("go"); err != nil {
		return fmt.Errorf("the go tool is required for go list: %w", err)
	}
	return nil
}

func (s *pecState) censusListsDialCapable(pattern, a, b, c string) error {
	for _, p := range []string{a, b, c} {
		if !slices.Contains(archtest.DialPackages, p) {
			return fmt.Errorf("%s is not one of archtest.DialPackages %v", p, archtest.DialPackages)
		}
	}
	args := strings.Fields(pattern)
	if len(args) < 3 || args[0] != "go" || args[1] != "list" {
		return fmt.Errorf("unexpected listing command %q", pattern)
	}
	target := args[len(args)-1]
	s.pkgs = nil
	for _, goos := range archtest.CensusOS {
		cmd := exec.Command("go", "list", "-deps", "-json", target)
		cmd.Dir = pecModuleDir
		cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("go list (GOOS=%s): %v\n%s", goos, err, stderr.String())
		}
		pkgs, err := archtest.Parse(bytes.NewReader(out))
		if err != nil {
			return err
		}
		s.pkgs = append(s.pkgs, pkgs...)
	}
	s.graph = archtest.DialCapable(s.pkgs)
	if !slices.ContainsFunc(s.graph, func(d archtest.Dialer) bool { return d.Package == archtest.EgressPackage }) {
		return fmt.Errorf("the dial-capable set has no %s; the listing is wrong", archtest.EgressPackage)
	}
	return nil
}

func (s *pecState) listEqualsGolden(golden string) error {
	f, err := os.Open(filepath.Join(pecModuleDir, "internal", "archtest", filepath.FromSlash(golden)))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if s.census, err = archtest.ParseCensus(f); err != nil {
		return err
	}
	var listed, found []string
	for _, e := range s.census {
		listed = append(listed, e.Package)
	}
	for _, d := range s.graph {
		found = append(found, d.Package)
	}
	slices.Sort(listed)
	if !slices.Equal(found, listed) {
		return fmt.Errorf("dial-capable set != %s\n found: %q\nlisted: %q", golden, found, listed)
	}
	if bad := archtest.CheckCensus(s.graph, s.census); len(bad) != 0 {
		return fmt.Errorf("census violations:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *pecState) addedPackageFailsNamingIt() error {
	rogue := archtest.HarnessModule + "/internal/e2eprobe/rogue"
	pkgs := append(slices.Clone(s.pkgs), archtest.Package{ImportPath: rogue, Imports: []string{"fmt", "net"}})
	bad := archtest.CheckCensus(archtest.DialCapable(pkgs), s.census)
	if len(bad) != 1 {
		return fmt.Errorf("CheckCensus with one unlisted package = %q, want exactly one violation", bad)
	}
	if !strings.Contains(bad[0], rogue) || !strings.Contains(bad[0], "has no entry") || !strings.Contains(bad[0], "net") {
		return fmt.Errorf("violation %q does not name %s and its missing entry", bad[0], rogue)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Proxy set only in OS settings is used
// ---------------------------------------------------------------------------

func (s *pecState) fakeSettingsReaderAndEmptyEnv(proxy string) error {
	s.proxyURL = proxy
	read := func(context.Context) (egress.SystemProxy, error) {
		return egress.SystemProxy{Source: "e2e-fake", HTTP: proxy, HTTPS: proxy, Bypass: []string{"localhost"}}, nil
	}
	empty := func(string) (string, bool) { return "", false }
	s.lookup, s.diags = egress.WithSystemProxy(empty, read)
	if len(s.diags) != 0 {
		return fmt.Errorf("system proxy diagnostics: %v", s.diags)
	}
	return nil
}

func (s *pecState) resolveRouteTo(host string) error {
	s.dns = &pecDNS{}
	svc, diags, err := egress.Resolve(s.lookup, egress.Config{Resolver: s.dns.resolver(), DialTimeout: 5 * time.Second})
	if err != nil {
		return err
	}
	if len(diags) != 0 {
		return fmt.Errorf("resolve diagnostics: %v", diags)
	}
	s.svc = svc
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.client, err = svc.Client("model-request", pecPermit{kind: "model-request", dest: "https://" + host, ctx: s.ctx}, egress.Options{})
	if err != nil {
		return err
	}
	_, s.routeErr = pecGet(s.client, "https://"+host+"/v1")
	if s.routeErr == nil {
		return fmt.Errorf("a request to %s succeeded; the scenario has no network", host)
	}
	if egress.IsNotPermitted(s.routeErr) {
		return fmt.Errorf("the request to %s was refused by the permit check, not routed: %v", host, s.routeErr)
	}
	return nil
}

func pecGet(c *http.Client, target string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func (s *pecState) proxyURLIsChosen() error {
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		if v, ok := s.lookup(name); !ok || v != s.proxyURL {
			return fmt.Errorf("%s = %q, %v; want the system proxy %s", name, v, ok, s.proxyURL)
		}
	}
	msg := s.routeErr.Error()
	if !strings.Contains(msg, "proxyconnect") || !strings.Contains(msg, "proxy.test") {
		return fmt.Errorf("the route did not go through %s: %v", s.proxyURL, s.routeErr)
	}
	asked := s.dns.names()
	if !slices.Contains(asked, "proxy.test") || slices.Contains(asked, "api.example.test") {
		return fmt.Errorf("resolved names %q: want proxy.test looked up and api.example.test left to the proxy", asked)
	}
	return nil
}

func (s *pecState) bypassExempts(host string) error {
	if v, ok := s.lookup("NO_PROXY"); !ok || !slices.Contains(strings.Split(v, ","), host) {
		return fmt.Errorf("NO_PROXY = %q, %v; want it to list %s", v, ok, host)
	}
	// A direct request carries the origin-form target ("/path"); one sent to a
	// proxy carries the absolute URL, so the server sees which route was taken.
	var seen atomic.Pointer[string]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uri := r.RequestURI
		seen.Store(&uri)
		_, _ = io.WriteString(w, "direct "+r.Host)
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		return err
	}
	origin := "http://" + net.JoinHostPort(host, port)
	c, err := s.svc.Client("model-request", pecPermit{kind: "model-request", dest: origin, ctx: s.ctx}, egress.Options{})
	if err != nil {
		return fmt.Errorf("a client permitted for %s: %v", origin, err)
	}
	defer s.svc.Release(c)
	body, err := pecGet(c, origin+"/e2e-bypass")
	switch {
	case err != nil && egress.IsNotPermitted(err):
		return fmt.Errorf("the request to %s was refused by the permit check, not routed: %v", origin, err)
	case err != nil:
		return fmt.Errorf("the request to %s did not connect directly: %v", origin, err)
	}
	if got := seen.Load(); got == nil || *got != "/e2e-bypass" {
		return fmt.Errorf("the server saw request target %v, want the direct origin-form /e2e-bypass", got)
	}
	if want := "direct " + net.JoinHostPort(host, port); body != want {
		return fmt.Errorf("response %q, want %q", body, want)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Recurrence across a DST gap has one meaning
// ---------------------------------------------------------------------------

func (s *pecState) ruleInZoneAtSpringForward(text, zone string) error {
	var hh, mm int
	if _, err := fmt.Sscanf(text, "daily %d:%d", &hh, &mm); err != nil {
		return fmt.Errorf("rule %q: %v", text, err)
	}
	rule, rej := recur.WallTime(zone, nil, caltime.LocalTime{Hour: hh, Minute: mm}, caltime.GapLater)
	if rej != nil {
		return fmt.Errorf("WallTime: %v", rej)
	}
	if want := text + " gap=later"; rule.Expression() != want {
		return fmt.Errorf("the rule states %q, want %q", rule.Expression(), want)
	}
	loc, why := caltime.LoadZone(zone)
	if why != caltime.OK {
		return fmt.Errorf("zone %s: %s", zone, why)
	}
	s.rule, s.loc = rule, loc
	// 00:00 EST on 2021-03-14, the spring-forward date in America/New_York.
	s.clock = time.Date(2021, 3, 14, 5, 0, 0, 0, time.UTC)
	if c := caltime.FormatLocal(s.clock, loc); c != "2021-03-14T00:00:00-05:00" {
		return fmt.Errorf("fake clock is %s local, want the start of the spring-forward date", c)
	}
	return nil
}

func (s *pecState) nextThree() error {
	after := s.clock
	for range 3 {
		next, ok := s.rule.Next(after)
		if !ok {
			return fmt.Errorf("%s exhausted after %s", s.rule.Expression(), after)
		}
		s.got = append(s.got, next)
		after = next
	}
	return nil
}

func (s *pecState) gapDayAndOtherDays(gapClock, otherClock string) error {
	want := []string{
		"2021-03-14T" + gapClock + ":00-04:00",
		"2021-03-15T" + otherClock + ":00-04:00",
		"2021-03-16T" + otherClock + ":00-04:00",
	}
	var got []string
	for _, t := range s.got {
		got = append(got, caltime.FormatLocal(t, s.loc))
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("occurrences %q, want %q", got, want)
	}
	// One meaning: computing again from the same clock gives the same instants.
	again, ok := s.rule.Next(s.clock)
	if !ok || !again.Equal(s.got[0]) {
		return fmt.Errorf("recomputed first occurrence %s, want %s", again, s.got[0])
	}
	return nil
}

func InitializeScenario_core_session_and_context_parity_proxy_egress_census_and_time_rules(ctx *godog.ScenarioContext) {
	s := &pecState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = pecState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		if s.cancel != nil {
			s.cancel()
		}
		if s.client != nil && s.svc != nil {
			s.svc.Release(s.client)
		}
		if s.svc != nil {
			s.svc.CloseIdleConnections()
		}
		return c, nil
	})

	ctx.Step(`^HEAD of the harness module$`, s.headOfTheHarnessModule)
	ctx.Step(`^the census test lists packages in "([^"]*)" that import "([^"]*)", "([^"]*)" or "([^"]*)"$`, s.censusListsDialCapable)
	ctx.Step(`^the list equals "([^"]*)"$`, s.listEqualsGolden)
	ctx.Step(`^a package added without a census entry fails naming it$`, s.addedPackageFailsNamingIt)

	ctx.Step(`^a fake settings reader returning "([^"]*)" and an empty environment$`, s.fakeSettingsReaderAndEmptyEnv)
	ctx.Step(`^the egress dialer resolves a route to "([^"]*)"$`, s.resolveRouteTo)
	ctx.Step(`^the proxy URL is chosen$`, s.proxyURLIsChosen)
	ctx.Step(`^the bypass list exempts "([^"]*)"$`, s.bypassExempts)

	ctx.Step(`^rule "([^"]*)" in "([^"]*)" and a fake clock at the spring-forward date$`, s.ruleInZoneAtSpringForward)
	ctx.Step(`^the next three occurrences are computed$`, s.nextThree)
	ctx.Step(`^the gap day yields "([^"]*)" local per the stated rule and the other days "([^"]*)"$`, s.gapDayAndOtherDays)
}

func TestE2E_core_session_and_context_parity_proxy_egress_census_and_time_rules(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_proxy_egress_census_and_time_rules,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_proxy_egress_census_and_time_rules.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("proxy egress census and time rules scenarios failed")
	}
}
