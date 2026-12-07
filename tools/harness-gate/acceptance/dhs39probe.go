package acceptance

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// The DH-S-39 preflights of the TEC-3 provided services (architecture.md TEC-3;
// e2e-scenarios.md Phase 11, pre-test bootstrap step 2). Each is read from the
// tester's shell and the lane's PATH; an absent program or variable fails the
// service, never skips it.
const (
	SSHHostAliasEnv  = "DSH_SSH_HOST_ALIAS"      // E3: the OpenSSH config alias of the scratch account
	SofficeEnv       = "DSH_SOFFICE"             // E4: soffice path; else soffice on PATH
	MCPServersEnv    = "DSH_MCP_SERVERS"         // E5: stdio command lines of the installed MCP servers (SplitCommandLines)
	BrowserEnv       = "DSH_BROWSER"             // E5: the pinned Chrome for Testing
	TLSProxyEnv      = "DSH_TLS_PROXY_URL"       // E6: the TLS-intercepting proxy
	ExtraCAEnv       = "DSH_EXTRA_CA_CERTS"      // E6: the proxy's per-run CA (PEM)
	TLSProbeURLEnv   = "DSH_TLS_PROXY_PROBE_URL" // E6: the page fetched through it; default s39ProbeURL
	OTLPCollectorEnv = "DSH_OTLP_COLLECTOR_URL"  // E6: the collector's OTLP/HTTP endpoint
	ACPClientEnv     = "DSH_ACP_CLIENT"          // E7: the ACP client's command line, with an {agent} argument
	PythonEnv        = "DSH_PYTHON"              // E7: CPython; else python3 or python on PATH
	CleanVMWSLEnv    = "DSH_CLEAN_VM_WSL"        // E7: the OpenSSH config alias of the Linux clean VM (the wsl PYSDK target)
	CleanVMWinEnv    = "DSH_CLEAN_VM_WIN"        // E7: the OpenSSH config alias of the Windows clean VM (the win PYSDK target)
)

// CleanVMEnvFor is the variable naming the clean VM of the lane that runs on goos:
// E7 is a clean VM per platform, so a win half never reaches the Linux VM.
func CleanVMEnvFor(goos string) string {
	if goos == "windows" {
		return CleanVMWinEnv
	}
	return CleanVMWSLEnv
}

const (
	s39ProbeURL     = "https://example.com/"
	s39ProbeTimeout = 30 * time.Second
	keychainProbe   = "dsh-s39-preflight"
)

// S39Probe is the DH-S-39 ServiceProbe. Base answers the services DH-S-32 already
// probes (the hosts, the routes, one Chromium start); the seams answer the rest.
type S39Probe struct {
	GOOS     string
	Getenv   func(string) string
	LookPath func(string) (string, error)
	Run      CommandRunner
	// Exchange runs argv with stdin and returns its standard output and exit status.
	Exchange func(ctx context.Context, argv []string, stdin []byte) ([]byte, int, error)
	// Start starts argv for a stepwise stdio exchange (the MCP and ACP probes).
	Start func(argv []string) (*StdioProcess, error)
	// ACPAgent is the probe agent's command line the ACP client launches.
	ACPAgent []string
	// Post sends body to target as application/json and returns the status.
	Post func(ctx context.Context, target string, body []byte) (int, error)
	// Fetch gets target through proxy, trusting the system roots and the PEM
	// certificates of caFile, and reports whether the chain ended at one of those.
	Fetch func(ctx context.Context, proxy, caFile, target string) (status int, intercepted bool, err error)
	Base  ServiceProbe
	// BaseIdentify, when set, is Base's check of service s that also returns
	// what it found (for Chromium, the browser's path and version), so a record
	// can name it; DH-S-48's CheckIdentify keeps it.
	BaseIdentify func(ctx context.Context, s Service) (string, error)
}

// HostS39Probe is S39Probe on this host over base; the ACP probe agent is this
// executable's acp-probe-agent subcommand.
func HostS39Probe(base ServiceProbe) S39Probe {
	var agent []string
	if exe, err := os.Executable(); err == nil {
		agent = []string{exe, ACPAgentCommand}
	}
	ex := func(ctx context.Context, argv []string, stdin []byte) ([]byte, int, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdin = bytes.NewReader(stdin)
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) && ctx.Err() == nil {
			return out, exit.ExitCode(), nil
		}
		return out, 0, err
	}
	return S39Probe{
		GOOS: runtime.GOOS, Getenv: os.Getenv, LookPath: exec.LookPath, Exchange: ex,
		Run: func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
			return ex(ctx, append([]string{name}, args...), nil)
		},
		Start:    func(argv []string) (*StdioProcess, error) { return StartStdio(argv, nil) },
		ACPAgent: agent,
		Post:     postJSON, Fetch: fetchThroughProxy, Base: base,
	}
}

// Check is the preflight of service s. The s39ProbeTimeout budget bounds only
// the DH-S-39 services checked here; services passed through to p.Base (for
// example the model-route completion) keep the caller's context, exactly as
// DH-S-32 runs them, so a slow cold first completion is not cut short.
func (p S39Probe) Check(ctx context.Context, s Service) error {
	switch s {
	case ServiceSSHScratch, ServiceLibreOffice, ServicePythonRuntime, ServiceCleanVM,
		ServiceMCPServers, ServiceACPClient, ServiceOSKeychain, ServiceOTLPCollector,
		ServiceTLSProxy, ServiceChromium:
		ctx, cancel := context.WithTimeout(ctx, s39ProbeTimeout)
		defer cancel()
		return p.checkOwn(ctx, s)
	}
	if p.Base == nil {
		return fmt.Errorf("no %s preflight is configured, so it cannot be checked", s)
	}
	return p.Base(ctx, s)
}

// checkOwn is the preflight of one of the DH-S-39 services listed in Check.
func (p S39Probe) checkOwn(ctx context.Context, s Service) error {
	switch s {
	case ServiceSSHScratch:
		alias := strings.TrimSpace(p.Getenv(SSHHostAliasEnv))
		if alias == "" {
			return fmt.Errorf("%s is not set: E3 names the scratch account's OpenSSH host alias", SSHHostAliasEnv)
		}
		return p.program(ctx, "ssh", nil, "ssh -o BatchMode=yes "+alias+" true", func(string) bool { return true }, "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", alias, "true")
	case ServiceLibreOffice:
		return p.program(ctx, firstSet(p.Getenv(SofficeEnv), "soffice"), nil, "soffice --version", func(out string) bool { return strings.Contains(out, "LibreOffice") }, "--version")
	case ServicePythonRuntime:
		// A set DSH_PYTHON pins the interpreter: when it does not resolve the
		// check fails rather than substituting whatever python is on PATH.
		var alts []string
		if strings.TrimSpace(p.Getenv(PythonEnv)) == "" {
			alts = []string{"python"}
		}
		return p.program(ctx, firstSet(p.Getenv(PythonEnv), "python3"), alts, "python -m pip --version", func(out string) bool { return strings.HasPrefix(out, "pip ") }, "-m", "pip", "--version")
	case ServiceCleanVM:
		return p.cleanVM(ctx)
	case ServiceMCPServers:
		return p.mcpServers(ctx)
	case ServiceACPClient:
		return p.acpClient(ctx)
	case ServiceOSKeychain:
		return p.keychain(ctx)
	case ServiceOTLPCollector:
		return p.collector(ctx)
	case ServiceTLSProxy:
		return p.tlsProxy(ctx)
	case ServiceChromium:
		return p.chromiumPair(ctx)
	}
	return fmt.Errorf("%s is not a DH-S-39 service", s)
}

func firstSet(v, fallback string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return fallback
}

// program resolves name (else one of alts) on PATH, runs it with args and needs
// exit 0 and output that ok accepts. what names the check in a failure.
func (p S39Probe) program(ctx context.Context, name string, alts []string, what string, ok func(string) bool, args ...string) error {
	path := ""
	for _, n := range append([]string{name}, alts...) {
		if found, err := p.LookPath(n); err == nil {
			path = found
			break
		}
	}
	if path == "" {
		return fmt.Errorf("%s is not on PATH, so `%s` cannot run", strings.Join(append([]string{name}, alts...), " or "), what)
	}
	out, code, err := p.Run(ctx, path, args...)
	switch {
	case err != nil:
		return fmt.Errorf("`%s` (%s): %v", what, path, err)
	case code != 0:
		return fmt.Errorf("`%s` (%s) exited %d", what, path, code)
	case !ok(strings.TrimSpace(string(out))):
		return fmt.Errorf("`%s` (%s) printed no expected output", what, path)
	}
	return nil
}

// sshExitFailed is the status ssh exits with when it, not the remote command, failed.
const sshExitFailed = 255

// cleanVM checks the E7 clean VM, the machine a PYSDK row installs the wheel on.
// It is a separate target per platform reached over SSH (CleanVMEnvFor the lane's
// GOOS), so the controller that runs harness-gate keeps its go toolchain while the
// target is held to having none: the VM must answer "<python> -m pip --version"
// (python3, else python), be of the lane's platform, and its shell must find no
// go executable (goOnVM). ssh's own failure (exit 255) fails the check either way.
func (p S39Probe) cleanVM(ctx context.Context) error {
	env := CleanVMEnvFor(p.GOOS)
	alias := strings.TrimSpace(p.Getenv(env))
	if alias == "" {
		return fmt.Errorf("%s is not set: E7 names this lane's clean VM's OpenSSH host alias (the controller's own PATH is not the clean VM)", env)
	}
	ssh, err := p.LookPath("ssh")
	if err != nil {
		return fmt.Errorf("ssh is not on PATH, so the clean VM %s cannot be reached", alias)
	}
	remote := func(command ...string) ([]byte, int, error) {
		return p.Run(ctx, ssh, append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", alias}, command...)...)
	}
	pip := ""
	for _, py := range []string{"python3", "python"} {
		out, code, err := remote(py, "-m", "pip", "--version")
		switch {
		case err != nil:
			return fmt.Errorf("clean VM %s: %v", alias, err)
		case code == sshExitFailed:
			return fmt.Errorf("clean VM %s: ssh failed (exit %d)", alias, code)
		case code == 0 && strings.HasPrefix(strings.TrimSpace(string(out)), "pip "):
			pip = py
		}
		if pip != "" {
			break
		}
	}
	if pip == "" {
		return fmt.Errorf("clean VM %s: neither python3 nor python answers `-m pip --version`", alias)
	}
	return goOnVM(alias, p.GOOS == "windows", remote)
}

// goOnVM asks the clean VM's shell to find a go executable, without running it:
// an installed go whose "go version" fails is still on PATH. It is first asked
// "where.exe go": a Windows VM answers it (0 found, 1 not found), a POSIX one has
// no such program (127). The answer also proves the VM's platform, which must be
// the lane's (windows): a win lane needs the where.exe answer, and a wsl lane
// needs the 127 and then "command -v go" (0 found, 1 or 127 with nothing printed
// not found). Any other answer means the search itself failed, which fails the
// check: absence is only ever a lookup that ran and found nothing.
func goOnVM(alias string, windows bool, remote func(...string) ([]byte, int, error)) error {
	ask := func(command ...string) (string, int, error) {
		out, code, err := remote(command...)
		switch {
		case err != nil:
			return "", 0, fmt.Errorf("clean VM %s: %v", alias, err)
		case code == sshExitFailed:
			return "", 0, fmt.Errorf("clean VM %s: ssh failed (exit %d)", alias, code)
		}
		return strings.TrimSpace(string(out)), code, nil
	}
	found := func(path string) error {
		return fmt.Errorf("clean VM %s has go on its PATH (%s): it is not clean", alias, path)
	}
	out, code, err := ask("where.exe", "go")
	switch {
	case err != nil:
		return err
	case (code == 0 || code == 1) && !windows:
		return fmt.Errorf("clean VM %s answers `where.exe go`, so it is a Windows VM: the wsl lane needs its Linux clean VM (%s)", alias, CleanVMWSLEnv)
	case code == 127 && windows:
		return fmt.Errorf("clean VM %s has no where.exe, so it is not a Windows VM: the win lane needs its Windows clean VM (%s)", alias, CleanVMWinEnv)
	case code == 0:
		return found(out)
	case code == 1:
		return nil
	case code != 127:
		return fmt.Errorf("clean VM %s: `where.exe go` exited %d, so whether go is on its PATH is unknown", alias, code)
	}
	out, code, err = ask("command", "-v", "go")
	switch {
	case err != nil:
		return err
	case code == 0 && out != "":
		return found(out)
	case (code == 1 || code == 127) && out == "":
		return nil
	}
	return fmt.Errorf("clean VM %s: neither `where.exe go` nor `command -v go` could search its PATH (last exit %d)", alias, code)
}

// mcpServers runs, for each server of MCPServersEnv, the MCP stdio handshake in
// order: initialize and its response, notifications/initialized, tools/list and
// its response (at least one tool); then it closes the server's input and needs
// it to exit 0 within s39StdioGrace. Every step is bounded by ctx, and the
// process is reaped on every path.
func (p S39Probe) mcpServers(ctx context.Context) error {
	lines, err := SplitCommandLines(p.Getenv(MCPServersEnv))
	if err != nil {
		return fmt.Errorf("%s: %v", MCPServersEnv, err)
	}
	if len(lines) == 0 {
		return fmt.Errorf("%s lists no MCP server: E5 lists the installed servers' stdio command lines", MCPServersEnv)
	}
	for _, argv := range lines {
		if err := p.mcpServer(ctx, argv); err != nil {
			return fmt.Errorf("MCP server %s: %v", argv[0], err)
		}
	}
	return nil
}

const s39StdioGrace = 5 * time.Second

func (p S39Probe) mcpServer(ctx context.Context, argv []string) error {
	proc, err := p.Start(argv)
	if err != nil {
		return fmt.Errorf("did not start: %v", err)
	}
	defer proc.Kill()
	if err := proc.Send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"dsh-s39-preflight","version":"1"}}}`); err != nil {
		return fmt.Errorf("initialize: %v", err)
	}
	init, err := proc.Result(ctx, 1)
	if err != nil {
		return fmt.Errorf("initialize: %v", err)
	}
	if _, ok := init["protocolVersion"]; !ok {
		return errors.New("initialize answered with no protocolVersion")
	}
	if err := proc.Send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); err != nil {
		return fmt.Errorf("notifications/initialized: %v", err)
	}
	if err := proc.Send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); err != nil {
		return fmt.Errorf("tools/list: %v", err)
	}
	list, err := proc.Result(ctx, 2)
	if err != nil {
		return fmt.Errorf("tools/list: %v", err)
	}
	if tools, _ := list["tools"].([]any); len(tools) == 0 {
		return errors.New("listed no tools")
	}
	if err := proc.Close(s39StdioGrace); err != nil {
		return fmt.Errorf("shutdown: %v", err)
	}
	return nil
}

// ACPAgentPlaceholder is the argument of ACPClientEnv the probe replaces with the
// probe agent's command line, spliced in as separate arguments.
const ACPAgentPlaceholder = "{agent}"

// acpClient is the E7 ACP client's round trip in the protocol's direction: the
// client (ACPClientEnv) is started with the probe agent (ACPAgent, the
// acp-probe-agent subcommand) in place of ACPAgentPlaceholder; it launches the
// agent and sends initialize, which the agent answers and reports. The client must
// exit 0 within ctx, and the agent's report must show initialize answered.
func (p S39Probe) acpClient(ctx context.Context) error {
	lines, err := SplitCommandLines(p.Getenv(ACPClientEnv))
	if err != nil {
		return fmt.Errorf("%s: %v", ACPClientEnv, err)
	}
	if len(lines) != 1 || !slices.Contains(lines[0], ACPAgentPlaceholder) {
		return fmt.Errorf("%s is not one command line with an %s argument: E7 names the ACP client that launches the probe agent", ACPClientEnv, ACPAgentPlaceholder)
	}
	if len(p.ACPAgent) == 0 {
		return errors.New("no ACP probe agent is configured")
	}
	report, err := os.CreateTemp("", "dsh-s39-acp-*.txt")
	if err != nil {
		return err
	}
	report.Close()
	defer os.Remove(report.Name())
	agent := append(slices.Clone(p.ACPAgent), "--report", report.Name())
	var argv []string
	for _, a := range lines[0] {
		if a == ACPAgentPlaceholder {
			argv = append(argv, agent...)
		} else {
			argv = append(argv, a)
		}
	}
	proc, err := p.Start(argv)
	if err != nil {
		return fmt.Errorf("ACP client %s did not start: %v", argv[0], err)
	}
	defer proc.Kill()
	grace := s39ProbeTimeout
	if d, ok := ctx.Deadline(); ok {
		grace = time.Until(d)
	}
	exitErr := proc.Close(grace)
	got, err := os.ReadFile(report.Name())
	if err != nil {
		return err
	}
	if !strings.Contains(string(got), "initialize answered") {
		return fmt.Errorf("ACP client %s sent the probe agent no initialize (client: %v)", argv[0], exitErr)
	}
	if exitErr != nil {
		return fmt.Errorf("ACP client %s, after initialize: %v", argv[0], exitErr)
	}
	return nil
}

// keychain writes, reads and deletes a probe item in the lane user's keychain:
// Windows Credential Manager through cmdkey, the Secret Service through
// secret-tool (which needs a session bus under WSL).
//
// The delete runs whenever the write succeeded, so a failed read-back does not
// leave the probe item behind.
func (p S39Probe) keychain(ctx context.Context) error {
	write := []string{"secret-tool", "store", "--label=" + keychainProbe, "service", keychainProbe}
	writeStdin := keychainProbe
	read := []string{"secret-tool", "lookup", "service", keychainProbe}
	readBack := func(out string) bool { return strings.Contains(out, keychainProbe) }
	del := []string{"secret-tool", "clear", "service", keychainProbe}
	if p.GOOS == "windows" {
		write = []string{"cmdkey", "/generic:" + keychainProbe, "/user:dsh", "/pass:" + keychainProbe}
		writeStdin = ""
		read = []string{"cmdkey", "/list:" + keychainProbe}
		readBack = cmdkeyListed
		del = []string{"cmdkey", "/delete:" + keychainProbe}
	}
	if _, err := p.LookPath(write[0]); err != nil {
		return fmt.Errorf("%s is not on PATH, so the keychain probe item cannot be written", write[0])
	}
	run := func(what string, argv []string, stdin string) ([]byte, error) {
		out, code, err := p.Exchange(ctx, argv, []byte(stdin))
		if err != nil || code != 0 {
			return out, fmt.Errorf("the keychain probe item could not %s (%s exited %d: %v)", what, argv[0], code, err)
		}
		return out, nil
	}
	if _, err := run("write", write, writeStdin); err != nil {
		return err
	}
	out, readErr := run("read", read, "")
	if readErr == nil && !readBack(string(out)) {
		readErr = fmt.Errorf("the keychain probe item read back other than written (%s)", read[0])
	}
	_, delErr := run("delete", del, "")
	if readErr != nil {
		if delErr != nil {
			return fmt.Errorf("%v; cleanup: %v", readErr, delErr)
		}
		return readErr
	}
	return delErr
}

// cmdkeyListed reports whether `cmdkey /list:<probe>` output shows the stored
// probe entry. cmdkey exits 0 and echoes the probe name in its header even when
// nothing matches (printing "* NONE *"), so the header alone proves nothing: the
// entry's own "Target: LegacyGeneric:target=<probe>" and "User: dsh" lines must
// be present.
func cmdkeyListed(out string) bool {
	if strings.Contains(out, "* NONE *") {
		return false
	}
	var target, user bool
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasSuffix(line, "target="+keychainProbe) {
			target = true
		}
		if f := strings.Fields(line); len(f) == 2 && f[0] == "User:" && f[1] == "dsh" {
			user = true
		}
	}
	return target && user
}

// collector posts an empty OTLP/HTTP logs batch to OTLPCollectorEnv and needs 2xx.
func (p S39Probe) collector(ctx context.Context) error {
	u, err := endpoint(p.Getenv(OTLPCollectorEnv), OTLPCollectorEnv)
	if err != nil {
		return err
	}
	target := u.String()
	if !strings.HasSuffix(u.Path, "/v1/logs") {
		target = strings.TrimSuffix(target, "/") + "/v1/logs"
	}
	code, err := p.Post(ctx, target, []byte(`{"resourceLogs":[]}`))
	if err != nil || code/100 != 2 {
		return fmt.Errorf("the OTLP collector %s did not accept an empty batch (status %d, %v)", u.Host, code, err)
	}
	return nil
}

// tlsProxy fetches the probe page through the TLS-intercepting proxy and needs the
// chain to end at the proxy's CA, so a proxy that does not intercept fails too.
func (p S39Probe) tlsProxy(ctx context.Context) error {
	u, err := endpoint(p.Getenv(TLSProxyEnv), TLSProxyEnv)
	if err != nil {
		return err
	}
	ca := strings.TrimSpace(p.Getenv(ExtraCAEnv))
	if ca == "" {
		return fmt.Errorf("%s is not set: the intercepting proxy's per-run CA certificate is needed", ExtraCAEnv)
	}
	target := firstSet(p.Getenv(TLSProbeURLEnv), s39ProbeURL)
	code, intercepted, err := p.Fetch(ctx, u.String(), ca, target)
	switch {
	case err != nil:
		return fmt.Errorf("fetching the probe URL through the proxy %s failed: %v", u.Host, err)
	case code/100 != 2 && code/100 != 3:
		return fmt.Errorf("the probe URL through the proxy %s answered status %d", u.Host, code)
	case !intercepted:
		return fmt.Errorf("the proxy %s did not intercept TLS: the probe page's chain does not end at %s", u.Host, ExtraCAEnv)
	}
	return nil
}

// chromiumPair is the 39.11 browser preflight: the Chrome pinned by BrowserEnv on
// Linux and Windows, started twice at once (two instances for DH-E-UICONV-4),
// each through Base's Chromium preflight (version floor, headless start).
func (p S39Probe) chromiumPair(ctx context.Context) error {
	if strings.TrimSpace(p.Getenv(BrowserEnv)) == "" {
		return fmt.Errorf("%s is not set: DH-S-39 runs the pinned Chrome for Testing, never a Chrome found on PATH", BrowserEnv)
	}
	if p.Base == nil {
		return errors.New("no chromium preflight is configured, so it cannot be checked")
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.Base(ctx, ServiceChromium); err != nil {
				errs[i] = fmt.Errorf("instance %d: %w", i+1, err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// endpoint parses an http or https URL from variable name; errors name the
// variable, never the value (it may carry credentials).
func endpoint(v, name string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(v))
	if strings.TrimSpace(v) == "" {
		return nil, fmt.Errorf("%s is not set", name)
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%s is not an http or https URL with a host", name)
	}
	return u, nil
}

func postJSON(ctx context.Context, target string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func fetchThroughProxy(ctx context.Context, proxy, caFile, target string) (int, bool, error) {
	pu, err := url.Parse(proxy)
	if err != nil {
		return 0, false, err
	}
	data, err := os.ReadFile(caFile)
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", ExtraCAEnv, err)
	}
	var cas []*x509.Certificate
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if c, err := x509.ParseCertificate(block.Bytes); err == nil {
			cas = append(cas, c)
		}
	}
	if len(cas) == 0 {
		return 0, false, fmt.Errorf("%s holds no PEM certificate", ExtraCAEnv)
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	for _, c := range cas {
		roots.AddCert(c)
	}
	tr := &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, false, err
	}
	resp.Body.Close()
	intercepted := false
	if resp.TLS != nil {
		for _, chain := range resp.TLS.VerifiedChains {
			for _, c := range cas {
				if chain[len(chain)-1].Equal(c) {
					intercepted = true
				}
			}
		}
	}
	return resp.StatusCode, intercepted, nil
}
