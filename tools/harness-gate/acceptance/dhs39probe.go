package acceptance

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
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
	MCPServersEnv    = "DSH_MCP_SERVERS"         // E5: stdio command lines of the installed MCP servers, ';'-separated
	BrowserEnv       = "DSH_BROWSER"             // E5: the pinned Chrome for Testing
	TLSProxyEnv      = "DSH_TLS_PROXY_URL"       // E6: the TLS-intercepting proxy
	ExtraCAEnv       = "DSH_EXTRA_CA_CERTS"      // E6: the proxy's per-run CA (PEM)
	TLSProbeURLEnv   = "DSH_TLS_PROXY_PROBE_URL" // E6: the page fetched through it; default s39ProbeURL
	OTLPCollectorEnv = "DSH_OTLP_COLLECTOR_URL"  // E6: the collector's OTLP/HTTP endpoint
	ACPClientEnv     = "DSH_ACP_CLIENT"          // E7: the ACP client's stdio command line
	PythonEnv        = "DSH_PYTHON"              // E7: CPython; else python3 or python on PATH
)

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
	// Post sends body to target as application/json and returns the status.
	Post func(ctx context.Context, target string, body []byte) (int, error)
	// Fetch gets target through proxy, trusting the system roots and the PEM
	// certificates of caFile, and reports whether the chain ended at one of those.
	Fetch func(ctx context.Context, proxy, caFile, target string) (status int, intercepted bool, err error)
	Base  ServiceProbe
}

// HostS39Probe is S39Probe on this host over base.
func HostS39Probe(base ServiceProbe) S39Probe {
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
		Post: postJSON, Fetch: fetchThroughProxy, Base: base,
	}
}

// Check is the preflight of service s.
func (p S39Probe) Check(ctx context.Context, s Service) error {
	ctx, cancel := context.WithTimeout(ctx, s39ProbeTimeout)
	defer cancel()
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
		return p.program(ctx, firstSet(p.Getenv(PythonEnv), "python3"), []string{"python"}, "python -m pip --version", func(out string) bool { return strings.HasPrefix(out, "pip ") }, "-m", "pip", "--version")
	case ServiceCleanVM:
		if path, err := p.LookPath("go"); err == nil {
			return fmt.Errorf("go is on PATH (%s): this is not the E7 clean VM", path)
		}
		return nil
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
	if p.Base == nil {
		return fmt.Errorf("no %s preflight is configured, so it cannot be checked", s)
	}
	return p.Base(ctx, s)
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

// rpcResult returns the result object of the JSON-RPC response id among the lines
// of out, or nil.
func rpcResult(out []byte, id int) map[string]any {
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var m struct {
			ID     *int           `json:"id"`
			Result map[string]any `json:"result"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.ID != nil && *m.ID == id && m.Result != nil {
			return m.Result
		}
	}
	return nil
}

const mcpProbe = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"dsh-s39-preflight","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
`

// mcpServers starts each server of MCPServersEnv over stdio and needs it to list
// at least one tool.
func (p S39Probe) mcpServers(ctx context.Context) error {
	var lines []string
	for _, l := range strings.Split(p.Getenv(MCPServersEnv), ";") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return fmt.Errorf("%s lists no MCP server: E5 lists the installed servers' stdio command lines", MCPServersEnv)
	}
	for _, l := range lines {
		argv := strings.Fields(l)
		out, _, err := p.Exchange(ctx, argv, []byte(mcpProbe))
		if err != nil {
			return fmt.Errorf("MCP server %s did not start: %v", argv[0], err)
		}
		tools, _ := rpcResult(out, 2)["tools"].([]any)
		if len(tools) == 0 {
			return fmt.Errorf("MCP server %s listed no tools (initialize, tools/list)", argv[0])
		}
	}
	return nil
}

const acpProbe = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}
`

// acpClient is the E7 ACP client's initialize round trip: the command line of
// ACPClientEnv answers initialize with a protocol version.
func (p S39Probe) acpClient(ctx context.Context) error {
	argv := strings.Fields(p.Getenv(ACPClientEnv))
	if len(argv) == 0 {
		return fmt.Errorf("%s is not set: E7 names the ACP client's stdio command line", ACPClientEnv)
	}
	out, _, err := p.Exchange(ctx, argv, []byte(acpProbe))
	if err != nil {
		return fmt.Errorf("ACP client %s did not start: %v", argv[0], err)
	}
	if _, ok := rpcResult(out, 1)["protocolVersion"]; !ok {
		return fmt.Errorf("ACP client %s gave no initialize result with a protocolVersion", argv[0])
	}
	return nil
}

// keychain writes, reads and deletes a probe item in the lane user's keychain:
// Windows Credential Manager through cmdkey, the Secret Service through
// secret-tool (which needs a session bus under WSL).
func (p S39Probe) keychain(ctx context.Context) error {
	type step struct {
		what  string
		argv  []string
		stdin string
		want  string
	}
	steps := []step{
		{"write", []string{"secret-tool", "store", "--label=" + keychainProbe, "service", keychainProbe}, keychainProbe, ""},
		{"read", []string{"secret-tool", "lookup", "service", keychainProbe}, "", keychainProbe},
		{"delete", []string{"secret-tool", "clear", "service", keychainProbe}, "", ""},
	}
	if p.GOOS == "windows" {
		steps = []step{
			{"write", []string{"cmdkey", "/generic:" + keychainProbe, "/user:dsh", "/pass:" + keychainProbe}, "", ""},
			{"read", []string{"cmdkey", "/list:" + keychainProbe}, "", keychainProbe},
			{"delete", []string{"cmdkey", "/delete:" + keychainProbe}, "", ""},
		}
	}
	if _, err := p.LookPath(steps[0].argv[0]); err != nil {
		return fmt.Errorf("%s is not on PATH, so the keychain probe item cannot be written", steps[0].argv[0])
	}
	for _, s := range steps {
		out, code, err := p.Exchange(ctx, s.argv, []byte(s.stdin))
		if err != nil || code != 0 {
			return fmt.Errorf("the keychain probe item could not %s (%s exited %d: %v)", s.what, s.argv[0], code, err)
		}
		if s.want != "" && !strings.Contains(string(out), s.want) {
			return fmt.Errorf("the keychain probe item read back other than written (%s)", s.argv[0])
		}
	}
	return nil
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
