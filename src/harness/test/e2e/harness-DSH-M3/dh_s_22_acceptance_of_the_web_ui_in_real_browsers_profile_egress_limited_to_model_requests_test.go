//go:build e2e

package e2e

// The Stage 5.10 suite (implementation-plan Stage 5.10, DH-E-BUNDLE-3, TC-24s):
// TestProfilesSendOnlyModelRequests bridged once, its row recorded, and its
// evidence lines -- the hosts the recording proxy saw and the page's resource
// log -- read back and judged here, apart from the scenario's own verdict. The
// recorder the suite provides also writes a copy of its log outside the
// scenario's temporary directory, so the egress set is checked against what
// the proxy itself recorded, not only against what the scenario reported.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

const (
	s510Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_profile_egress_limited_to_model_requests.feature"
	s510Row     = "DH-E-BUNDLE-3"
	s510Test    = "TestProfilesSendOnlyModelRequests"
	// s510Hosts is the Claude Code route's allowed host list, and s510Model the
	// model the suite names, when the operator provides neither.
	s510Hosts = "api.anthropic.com"
	s510Model = "sonnet"
)

var s510T testing.TB

var (
	s510EgressLine  = regexp.MustCompile(`^evidence: egress (\S+)$`)
	s510AllowedLine = regexp.MustCompile(`^evidence: egress allowed (\S+)$`)
	s510AssetLine   = regexp.MustCompile(`^evidence: web asset (\S+) (.*)$`)
	s510OriginLine  = regexp.MustCompile(`^evidence: web origin (\S+), (\d+) page requests$`)
	// s510URLHost is a URL's scheme and, for a hierarchical URL, its authority.
	s510URLHost = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.\-]*):(?://([^/?#\s]*))?`)
)

// s510Run is the one bridged run both scenarios read.
var s510Run struct {
	once    sync.Once
	run     *brgRun
	file    string // the run file's text
	copy    string // the recorder's own copy of its log; "" when the operator provides the proxy
	allowed []string
	// The suite's own capture of the run's process tree (s510_capture_test.go).
	conns    []s510Conn
	samples  int
	recorder string
	addrs    map[netip.Addr]bool
	// On Linux the run goes in the jail (s510_jail_test.go): its gateway's log.
	gateway string
	wrap    []string
	bridge  *brgBridge
	// The first acceptance assertion that failed, which finalize records.
	failed   string
	unjailed bool
	err      error
}

var s510Entry struct {
	once sync.Once
	root string
	err  error
}

type s510Scenario struct {
	pre     s22Preflight
	root    string
	run     *brgRun
	egress  []string
	assets  []s510Asset
	origin  string
	counted int
}

type s510Asset struct{ method, url, scheme, host string }

// s510Setenv sets k to v for the rest of the suite when it is unset, and
// reports whether it did: a provided value always wins.
func s510Setenv(k, v string) (bool, error) {
	if strings.TrimSpace(os.Getenv(k)) != "" {
		return false, nil
	}
	if err := os.Setenv(k, v); err != nil {
		return false, err
	}
	s510T.Cleanup(func() { os.Unsetenv(k) })
	return true, nil
}

func (s *s510Scenario) preflight(ctx context.Context) error {
	if _, err := s54ProvideBrowser(ctx); err != nil {
		return fmt.Errorf("service:chromium: %w", err)
	}
	return s.pre.step(s510T)(ctx)
}

// entry is the Stage 5.3 entry: the story's tree when harness-gate's DH-S-22
// entry holds, else, on its own refusal naming the cause, a scratch tree
// holding a copy of the acceptance index.
func (s *s510Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s510Entry.once.Do(func() {
		repo, err := brgRepoRoot()
		if err != nil {
			s510Entry.err = err
			return
		}
		err = s22Entry(s510T, repo)
		var refused *brgRefused
		switch {
		case err == nil:
			s510Entry.root = repo
			return
		case !errors.As(err, &refused):
			s510Entry.err = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
			return
		case refused.Code == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "DH-S-22 entry"):
			s510Entry.err = fmt.Errorf("the DH-S-22 entry was refused without naming its cause: %w", err)
			return
		}
		s510T.Logf("the DH-S-22 entry does not hold yet (M3-DEC-1); rows go to a scratch tree:\n%v", err)
		root, err := os.MkdirTemp("", "s510-root-")
		if err != nil {
			s510Entry.err = err
			return
		}
		s510T.Cleanup(func() { _ = os.RemoveAll(root) })
		index, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(brgIndex)))
		if err == nil {
			dst := filepath.Join(root, filepath.FromSlash(brgIndex))
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				err = os.WriteFile(dst, index, 0o644)
			}
		}
		s510Entry.root, s510Entry.err = root, err
	})
	s.root = s510Entry.root
	return s510Entry.err
}

// s510Go runs the go tool in dir with extra environment entries.
func s510Go(dir string, extra []string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extra...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go %s (in %s): %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return nil
}

// s510FreePort is a loopback port free when asked.
func s510FreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// provide gives the scenario every input the operator did not: a -tags
// testhook dsh (the build with the shell tool), the recording proxy on a free
// loopback port, the layer, the allowed hosts and the model.
func s510Provide(work string) (copyLog string, err error) {
	repo, err := brgRepoRoot()
	if err != nil {
		return "", err
	}
	harness := filepath.Join(repo, "src", "harness")
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	if strings.TrimSpace(os.Getenv("DSH_BIN")) == "" {
		bin := filepath.Join(work, "dsh"+exe)
		if err := s510Go(harness, nil, "build", "-tags", "testhook", "-o", bin, "./cmd/dsh"); err != nil {
			return "", err
		}
		if _, err := s510Setenv("DSH_BIN", bin); err != nil {
			return "", err
		}
		s510T.Logf("provided DSH_BIN: a -tags testhook build of this checkout, %s", bin)
	}
	proxy, url := os.Getenv("DSH_SCENARIO_BUNDLE3_PROXY"), os.Getenv("DSH_SCENARIO_BUNDLE3_PROXY_URL")
	switch {
	case strings.TrimSpace(proxy) == "" && strings.TrimSpace(url) == "":
		rec := filepath.Join(work, "egressrecorder"+exe)
		src := filepath.Join(harness, "test", "e2e", "harness-DSH-M3", "testdata", "egress", "recorder")
		if err := s510Go(src, []string{"GOWORK=off", "GOFLAGS="}, "build", "-o", rec, "."); err != nil {
			return "", err
		}
		port, err := s510FreePort()
		if err != nil {
			return "", err
		}
		copyLog = filepath.Join(work, "egress.log")
		addr := "127.0.0.1:" + strconv.Itoa(port)
		os.Setenv("DSH_SCENARIO_BUNDLE3_PROXY", fmt.Sprintf(`"%s" -listen %s -log {log} -also "%s"`, rec, addr, copyLog))
		os.Setenv("DSH_SCENARIO_BUNDLE3_PROXY_URL", "http://"+addr)
		s510T.Cleanup(func() {
			os.Unsetenv("DSH_SCENARIO_BUNDLE3_PROXY")
			os.Unsetenv("DSH_SCENARIO_BUNDLE3_PROXY_URL")
		})
		s510T.Logf("provided the recording proxy on %s (testdata/egress/recorder), its copy at %s", addr, copyLog)
	case strings.TrimSpace(proxy) == "" || strings.TrimSpace(url) == "":
		return "", errors.New("DSH_SCENARIO_BUNDLE3_PROXY and DSH_SCENARIO_BUNDLE3_PROXY_URL are provided together or not at all")
	default:
		s510T.Logf("the operator provides the recording proxy at %s", url)
	}
	layer := filepath.Join(harness, "test", "e2e", "harness-DSH-M3", "testdata", "egress", "layer.yml")
	for k, v := range map[string]string{
		"DSH_SCENARIO_BUNDLE3_LAYER":      layer,
		"DSH_SCENARIO_BUNDLE3_MODEL_HOST": s510Hosts,
		"DSH_SCENARIO_CLAUDE_CODE_MODEL":  s510Model,
		// The capture judges dsh and its children; Chromium's own calls home
		// are kept on the machine (internal/testkit/browser allocatorOptions).
		"DSH_BROWSER_LOOPBACK_ONLY": "1",
	} {
		set, err := s510Setenv(k, v)
		if err != nil {
			return "", err
		}
		if set {
			s510T.Logf("provided %s=%s", k, v)
		}
	}
	return copyLog, nil
}

// bridged provisions the inputs and bridges the row, once for both scenarios.
func (s *s510Scenario) bridged() error {
	if s.root == "" {
		return errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	s510Run.once.Do(func() {
		work, err := os.MkdirTemp("", "s510-")
		if err != nil {
			s510Run.err = err
			return
		}
		s510T.Cleanup(func() { _ = os.RemoveAll(work) })
		if s510Run.copy, err = s510Provide(work); err != nil {
			s510Run.err = fmt.Errorf("provisioning the scratch home's egress recorder: %w", err)
			return
		}
		s510Run.allowed = s510List(os.Getenv("DSH_SCENARIO_BUNDLE3_MODEL_HOST"))
		if s510Run.copy != "" {
			wrap, flag, gw, err := s510JailWrap(work, s510Run.allowed)
			if err != nil {
				s510Run.err = fmt.Errorf("building the egress jail: %w", err)
				return
			}
			if wrap != nil {
				os.Setenv("DSH_SCENARIO_BUNDLE3_PROXY", os.Getenv("DSH_SCENARIO_BUNDLE3_PROXY")+flag)
				s510Run.wrap, s510Run.gateway = wrap, gw
			}
		}
		repo, err := brgRepoRoot()
		if err != nil {
			s510Run.err = err
			return
		}
		b := &brgBridge{harness: filepath.Join(repo, "src", "harness"), pkg: brgScenarios, root: s.root, out: os.Stdout, wrap: s510Run.wrap, hold: true}
		s510Run.bridge = b
		// Built before the capture starts, so the go tool has nothing left to
		// fetch while the capture runs.
		if err := s510Go(b.harness, nil, "test", "-tags", "scenario", "-run", "^$", brgScenarios); err != nil {
			s510Run.err = fmt.Errorf("building the scenario package before the capture: %w", err)
			return
		}
		s510Run.recorder = s510RecorderName(os.Getenv("DSH_SCENARIO_BUNDLE3_PROXY"))
		if s510Run.wrap != nil {
			s510Run.recorder = "egressjail" // jailed, the gateway makes the run's only dials
		}
		s510Run.addrs = map[netip.Addr]bool{}
		s510Resolve(s510Run.allowed, s510Run.addrs)
		capture, err := s510StartCapture(uint32(os.Getpid()))
		if err != nil {
			s510Run.err = err
			return
		}
		r, err := b.run(s510T, s510Row, s510Test)
		conns, samples, cerr := capture.Stop()
		s510Resolve(s510Run.allowed, s510Run.addrs)
		s510Run.conns, s510Run.samples = conns, samples
		// Kept before any error return: the held run file already says
		// pending, and finalize only records a verdict for a known run.
		s510Run.run = r
		if r == nil {
			s510Run.err = fmt.Errorf("the bridge did not run %s %s: %v", s510Row, s510Test, err)
			if cerr != nil {
				s510Run.err = fmt.Errorf("%w; the egress capture stopped reading the TCP table: %v", s510Run.err, cerr)
			}
			return
		}
		data, rerr := os.ReadFile(r.File)
		if rerr == nil {
			s510Run.file = strings.ReplaceAll(string(data), "\r\n", "\n")
		}
		if cerr != nil {
			s510Run.err = fmt.Errorf("the egress capture stopped reading the TCP table: %w", cerr)
			return
		}
		if rerr != nil {
			s510Run.err = fmt.Errorf("%s's run file %s: %w", s510Row, r.File, rerr)
			return
		}
	})
	s.run = s510Run.run
	return s510Run.err
}

func s510List(v string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		if f = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(f)), "."); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func (s *s510Scenario) provided() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	if s.root == "" {
		return errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	return nil
}

func (s *s510Scenario) sessionRuns() error { return s.bridged() }

func (s *s510Scenario) rowPassed() error {
	if s.run == nil {
		return errors.New("no bridged run of " + s510Test)
	}
	if s.run.Bridged != "passed" || !strings.Contains(s510Run.file, "result: "+brgPending+"\n") {
		// The run file is in a scratch tree removed with the test; keep its end.
		lines := strings.Split(s510Run.file, "\n")
		s510T.Logf("the end of %s:\n%s", s.run.File, strings.Join(lines[max(0, len(lines)-60):], "\n"))
		return fmt.Errorf("%s's bridged tests read %q; the run's output is in %s", s510Row, s.run.Bridged, s.run.File)
	}
	if len(s.run.Skips) > 0 {
		return fmt.Errorf("%s skipped %v: a skip proves nothing", s510Row, s.run.Skips)
	}
	return nil
}

// s510Evidence is the run file's evidence: lines.
func s510Evidence(file string) []string {
	_, rest, ok := strings.Cut(file, "\nevidence:\n")
	if !ok {
		return nil
	}
	body, _, _ := strings.Cut(rest, "\n\noutput:\n")
	return strings.Split(strings.TrimSpace(body), "\n")
}

// s510Allowed is the scenario's own egressAllowed rule: an exact host, or
// "*.suffix" for any host below suffix.
func s510Allowed(host string, allowed []string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, a := range allowed {
		if suffix, ok := strings.CutPrefix(a, "*."); ok {
			if suffix != "" && strings.HasSuffix(host, "."+suffix) {
				return true
			}
		} else if host == a {
			return true
		}
	}
	return false
}

// s510ProxyHost is the host a recorder log line names: "CONNECT host:port" or
// "<METHOD> <URL>"; an UNREAD line, or any other, names none.
func s510ProxyHost(line string) (string, bool) {
	f := strings.Fields(line)
	if len(f) != 2 {
		return "", false
	}
	target := f[1]
	if f[0] != "CONNECT" {
		m := s510URLHost.FindStringSubmatch(target)
		if m == nil || m[2] == "" {
			return "", false
		}
		target = m[2]
	}
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		host = strings.Trim(target, "[]")
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host, host != ""
}

func (s *s510Scenario) egressSubset() error {
	if err := s.rowPassed(); err != nil {
		return err
	}
	var reported []string
	var allowed []string
	for _, l := range s510Evidence(s510Run.file) {
		if m := s510AllowedLine.FindStringSubmatch(l); m != nil {
			allowed = s510List(m[1])
		} else if m := s510EgressLine.FindStringSubmatch(l); m != nil {
			reported = append(reported, strings.ToLower(m[1]))
		}
	}
	switch {
	case len(allowed) == 0:
		return errors.New("the run file records no allowed-host list (evidence: egress allowed)")
	case !slices.Equal(allowed, s510Run.allowed):
		return fmt.Errorf("the scenario judged against %v, not the model route's hosts %v", allowed, s510Run.allowed)
	case len(reported) == 0:
		return errors.New("the run file records no egress: the profiles did not route through the recorder")
	}
	for _, h := range reported {
		if !s510Allowed(h, s510Run.allowed) {
			return fmt.Errorf("the recorder saw %s, not one of the model route's hosts %v", h, s510Run.allowed)
		}
	}
	s.egress = reported
	if s510Run.copy == "" {
		s510T.Logf("egress %v within %v (the operator's proxy; no suite copy of its log)", reported, s510Run.allowed)
		return nil
	}
	f, err := os.Open(s510Run.copy)
	if err != nil {
		return fmt.Errorf("the recorder's own log %s: %w", s510Run.copy, err)
	}
	defer f.Close()
	var seen []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		h, ok := s510ProxyHost(line)
		if !ok {
			return fmt.Errorf("the recorder's own log holds a line naming no host, counted as egress: %q", brgToken.ReplaceAllString(line, "${1}REDACTED"))
		}
		if !s510Allowed(h, s510Run.allowed) {
			return fmt.Errorf("the recorder's own log holds a request to %s, not one of %v", h, s510Run.allowed)
		}
		seen = append(seen, h)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if !slices.Equal(seen, reported) {
		return fmt.Errorf("the recorder logged %v but the scenario reported %v", seen, reported)
	}
	s510T.Logf("egress: %d requests, all to %v (the recorder's own log agrees)", len(seen), s510Run.allowed)
	return nil
}

// s510RecorderName is the image the proxy command starts: its first token,
// quoted or not.
func s510RecorderName(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if strings.HasPrefix(cmd, `"`) {
		if end := strings.Index(cmd[1:], `"`); end >= 0 {
			return filepath.Base(cmd[1 : end+1])
		}
	}
	if f := strings.Fields(cmd); len(f) > 0 {
		return filepath.Base(f[0])
	}
	return ""
}

// treeEgress is the suite's own capture's verdict on the run (s510_capture_test.go):
// every off-loopback TCP connection of the run's process tree was the
// recorder's, to an address of the allowed hosts.
func (s *s510Scenario) treeEgress() error {
	if err := s.bridged(); err != nil {
		return err
	}
	if problems := s510Judge(s510Run.conns, s510Run.recorder, s510Run.allowed, s510Run.addrs); len(problems) > 0 {
		return fmt.Errorf("the process-tree capture (%d samples): %s", s510Run.samples, strings.Join(problems, "; "))
	}
	var remotes []string
	for _, c := range s510Run.conns {
		remotes = append(remotes, c.remote.String())
	}
	s510T.Logf("process-tree capture: %d samples every %v; off-loopback TCP only from %s, to %v", s510Run.samples, s510Interval, s510Run.recorder, remotes)
	return nil
}

func (s *s510Scenario) sameRun() error {
	if err := s.provided(); err != nil {
		return err
	}
	if err := s.bridged(); err != nil {
		return err
	}
	return s.rowPassed()
}

func (s *s510Scenario) readResourceLog() error {
	if s.run == nil {
		return errors.New("no bridged run of " + s510Test)
	}
	s.assets, s.origin, s.counted = nil, "", -1
	for _, l := range s510Evidence(s510Run.file) {
		if m := s510OriginLine.FindStringSubmatch(l); m != nil {
			s.origin = m[1]
			s.counted, _ = strconv.Atoi(m[2])
		} else if m := s510AssetLine.FindStringSubmatch(l); m != nil {
			a := s510Asset{method: m[1], url: m[2]}
			if u := s510URLHost.FindStringSubmatch(m[2]); u != nil {
				a.scheme, a.host = strings.ToLower(u[1]), u[2]
			}
			s.assets = append(s.assets, a)
		}
	}
	switch {
	case s.origin == "":
		return errors.New("the run file records no page origin (evidence: web origin)")
	case len(s.assets) == 0 || len(s.assets) != s.counted:
		return fmt.Errorf("the run file records %d page requests, the scenario counted %d", len(s.assets), s.counted)
	}
	return nil
}

// s510Loopback is an authority on the loopback interface.
func s510Loopback(authority string) bool {
	host := authority
	if h, _, err := net.SplitHostPort(authority); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *s510Scenario) assetsLoopback() error {
	if len(s.assets) == 0 {
		return errors.New("the page's resource log has not been read")
	}
	o := s510URLHost.FindStringSubmatch(s.origin)
	if o == nil || !s510Loopback(o[2]) {
		return fmt.Errorf("the page's origin %s is not loopback", s.origin)
	}
	page := false
	for _, a := range s.assets {
		switch a.scheme {
		case "data", "blob", "about":
			continue
		case "http", "https", "ws", "wss":
		default:
			return fmt.Errorf("the page fetched %s %s, a URL of no loopback host", a.method, a.url)
		}
		if !s510Loopback(a.host) {
			return fmt.Errorf("the page fetched %s %s, off loopback", a.method, a.url)
		}
		if strings.HasPrefix(a.url, s.origin+"/") && strings.HasSuffix(a.url, " Document") {
			page = true
		}
	}
	if !page {
		return fmt.Errorf("no document from %s is in the page's resource log", s.origin)
	}
	s510T.Logf("assets: %d page requests, all loopback (%s)", len(s.assets), s.origin)
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_profile_egress_limited_to_model_requests(ctx *godog.ScenarioContext) {
	s := &s510Scenario{}
	ctx.Step(s22PreflightRe, s.preflight)
	ctx.Step(`^the DH-S-22 entry decides where the rows are recorded$`, s.entry)
	ctx.Step(`^a scratch home under an egress recorder$`, s.provided)
	ctx.Step(`^a real-model session with one tool call runs in Chromium$`, s.sessionRuns)
	ctx.Step(`^the bridged DH-E-BUNDLE-3 test passed, its row held pending$`, s.rowPassed)
	ctx.Step(`^the recorded destinations are a subset of the model route's allowed hosts$`, s.egressSubset)
	ctx.Step(`^no process of the run's tree connected off loopback but the recorder, to those hosts$`, s.treeEgress)
	ctx.Step(`^the egress jail's negative controls hold on this host's Linux$`, s.jailControls)
	ctx.Step(`^the model run itself went through the jail, its gateway dialing only those hosts$`, s.runJailed)
	ctx.Step(`^the same run$`, s.sameRun)
	ctx.Step(`^the page's resource log is read$`, s.readResourceLog)
	ctx.Step(`^every asset URL is loopback$`, s.assetsLoopback)
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if status != godog.StepPassed && s510Run.failed == "" {
			why := status.String()
			if err != nil {
				why = err.Error()
			}
			s510Run.failed, s510Run.unjailed = st.Text+": "+why, errors.Is(err, s510ErrUnjailed)
		}
		return c, err
	})
}

// s510Verdict is the held row's result once the suite has run: passed only
// when every scenario passed; a model run that went unjailed is "not run",
// its confined run still owed; any other failed assertion is "failed".
func s510Verdict(status int, failed string, unjailed bool) string {
	switch {
	case status == 0 && failed == "":
		return "passed"
	case failed == "":
		failed = fmt.Sprintf("the Stage 5.10 suite exited %d", status)
	}
	if unjailed {
		return "not run (Stage 5.10 confinement unproven: " + failed + ")"
	}
	return "failed (Stage 5.10 assertion: " + failed + ")"
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_profile_egress_limited_to_model_requests(t *testing.T) {
	s510T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_profile_egress_limited_to_model_requests",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_profile_egress_limited_to_model_requests,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s510Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	status := suite.Run()
	if r := s510Run.run; r != nil {
		if err := s510Run.bridge.finalize(t, r, s510Verdict(status, s510Run.failed, s510Run.unjailed)); err != nil {
			t.Errorf("recording %s's verdict: %v", s510Row, err)
		}
	}
	if status != 0 {
		t.Fatal("the Stage 5.10 scenarios failed")
	}
}
