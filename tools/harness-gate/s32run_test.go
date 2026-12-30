package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// s32Fixture is a committed closure fixture tree of the DH-S-32 entry.
func s32Fixture(name string) string {
	return filepath.Join("closure", "testdata", "dhs32_entry", name)
}

// s32Fake is a host whose shell holds env, whose services are all there, and whose
// scenario run records the IDs it was asked to run and writes out to the record.
type s32Fake struct {
	env    map[string]string
	out    string
	probed []acceptance.Service
	ran    [][]string
	routes []acceptance.Route
}

func (f *s32Fake) deps() s32Deps {
	return s32Deps{
		lookup: func(n string) (string, bool) { v, ok := f.env[n]; return v, ok },
		probe: func(_ context.Context, s acceptance.Service) error {
			f.probed = append(f.probed, s)
			return nil
		},
		run: func(_ context.Context, _ *Config, w io.Writer, route acceptance.Route, ids []string) error {
			f.ran = append(f.ran, ids)
			f.routes = append(f.routes, route)
			_, err := io.WriteString(w, f.out)
			return err
		},
	}
}

func s32Select(t *testing.T, lane string, ids ...string) []acceptance.AcceptanceRow {
	t.Helper()
	rows, err := acceptance.SelectS32(lane, ids)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// Scenario: Missing key fails the preflight. With no key in the tester's shell,
// DH-E-LLM-4 records "fail (preflight: owner-runtime-key)" and never runs; the row
// that passed its preflight runs, and the run fails so DH-S-32 stays open.
func TestS32RunnerMissingOwnerKeyFailsTheRow(t *testing.T) {
	f := &s32Fake{}
	c := &Config{Root: s32Fixture("closed")}
	var out bytes.Buffer
	res := Run(context.Background(), &out, c.S32Gates("wsl", acceptance.RouteClaudeCode, s32Select(t, "wsl", "DH-E-LLM-4", "DH-E-VIEW-3"), f.deps()))
	if ExitCode(res) != 1 || len(res) != 3 {
		t.Fatalf("exit %d after %d gates, want 1 at the scenarios gate:\n%s", ExitCode(res), len(res), out.String())
	}
	if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-VIEW-3"}) {
		t.Errorf("ran %q, want only DH-E-VIEW-3 (DH-E-LLM-4 failed its preflight)", f.ran)
	}
	for _, want := range []string{
		"entry: DH-S-22 closed at 22c9d07",
		"DH-E-LLM-4 (step 32.1, lane wsl, credential owner-runtime-key): preflight linux-wsl, owner-runtime-key: fail (preflight: owner-runtime-key)",
		"row: DH-E-LLM-4: fail (preflight: owner-runtime-key)",
		"DH-S-32 stays open",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}
	if slices.Contains(f.probed, acceptance.ServiceOwnerKey) {
		t.Error("the owner key was probed; it is read from the shell alone")
	}
}

// Scenario: Entry refuses a run before S22 closes. Over the committed acceptance
// index, the runner stops at the entry naming step 22.12: no preflight probe and no
// scenario runs.
func TestS32RunnerEntryRefusesBeforeAnyScenario(t *testing.T) {
	root := t.TempDir()
	src := s32Fixture("s22_open")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		data, err := os.ReadFile(p)
		if err == nil {
			writeFile(t, filepath.Join(root, rel), string(data))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)), string(index))
	f := &s32Fake{env: map[string]string{acceptance.OwnerKeyEnv: "owner-key-0123456789"}}
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: root}).S32Gates("wsl", acceptance.RouteClaudeCode, s32Select(t, "wsl"), f.deps()))
	if ExitCode(res) != 1 || len(res) != 1 || res[0].Name != "entry" {
		t.Fatalf("results %+v, want the entry gate alone, failed:\n%s", res, out.String())
	}
	if !strings.Contains(out.String(), "step 22.12") {
		t.Errorf("refusal does not name step 22.12:\n%s", out.String())
	}
	if len(f.probed) != 0 || len(f.ran) != 0 {
		t.Errorf("probed %q, ran %q before the entry admitted the run", f.probed, f.ran)
	}
}

// recordSum checks a record's sha256 line covers everything before it.
func recordSum(t *testing.T, rec string) {
	t.Helper()
	i := strings.LastIndex(rec, "sha256: ")
	if i < 0 {
		t.Fatalf("record has no sha256 line:\n%s", rec)
	}
	sum := sha256.Sum256([]byte(rec[:i]))
	if got := strings.TrimSpace(rec[i+len("sha256: "):]); got != hex.EncodeToString(sum[:]) {
		t.Errorf("record sha256 %s does not cover its content", got)
	}
}

// The secret scan runs after the gates whatever they found, and its verdict is in
// the saved record before its exit line and checksum: a leaked value in the output,
// in a failed run or in a --log alone makes the record's exit 1, naming the file,
// line and kind, never the value; a clean run's record passes.
func TestS32RunnerSecretScanFailsALeakedKey(t *testing.T) {
	t.Parallel()
	const key = "owner-key-0123456789"
	const token = "session-tok-9876543210"
	for _, tc := range []struct {
		name, out, log string
		ids            []string
		env            map[string]string
		want           int
		names          string
	}{
		{name: "leaked output", out: "model said " + key + "\n", ids: []string{"DH-E-UICONV-5"}, env: map[string]string{acceptance.OwnerKeyEnv: key}, want: 1, names: "s32.txt:"},
		{name: "failed run", out: "reply " + token + "\n", ids: []string{"DH-E-VIEW-3", "DH-E-LLM-4"}, env: map[string]string{"GH_TOKEN": token}, want: 1, names: "s32.txt:"},
		{name: "leaked log", out: "scenarios: passed\n", log: "proxy saw " + key + "\n", ids: []string{"DH-E-UICONV-5"}, env: map[string]string{acceptance.OwnerKeyEnv: key}, want: 1, names: "proxy.log:1"},
		{name: "clean", out: "scenarios: DH-E-UICONV-5 passed\n", log: "proxy: 3 requests\n", ids: []string{"DH-E-UICONV-5"}, env: map[string]string{acceptance.OwnerKeyEnv: key}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &s32Fake{env: tc.env, out: tc.out}
			c := &Config{Root: s32Fixture("closed"), Go: "go", Environ: os.Environ()}
			dir := t.TempDir()
			rec := filepath.Join(dir, "s32.txt")
			var logs []string
			if tc.log != "" {
				logs = []string{filepath.Join(dir, "proxy.log")}
				writeFile(t, logs[0], tc.log)
			}
			var stdout bytes.Buffer
			code := c.runS32(context.Background(), rec, "abc1234", []string{"acceptance"}, "wsl", acceptance.RouteClaudeCode,
				s32Select(t, "wsl", tc.ids...), logs, f.deps(), &stdout, io.Discard)
			if code != tc.want {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.want, stdout.String())
			}
			data, err := os.ReadFile(rec)
			if err != nil {
				t.Fatal(err)
			}
			saved := string(data)
			recordSum(t, saved)
			if !strings.Contains(saved, fmt.Sprintf("\nexit: %d\n", tc.want)) {
				t.Errorf("saved record lacks exit: %d:\n%s", tc.want, saved)
			}
			_, line, _ := strings.Cut(saved, "\nsecrets: ")
			line, _, _ = strings.Cut(line, "--- end of output ---")
			if tc.want == 0 {
				if !strings.HasPrefix(line, "passed") {
					t.Errorf("saved record's scan %q, want passed", line)
				}
				return
			}
			if !strings.HasPrefix(line, "FAILED") || !strings.Contains(line, tc.names) || strings.Contains(line, key) || strings.Contains(line, token) {
				t.Errorf("saved record's scan %q, want FAILED naming %s and the kind, never the value", line, tc.names)
			}
		})
	}
}

// A copilot run checks and records copilot-session (backed by the route's tiny
// completion, the Copilot CLI having no status command) and runs the copilot-cli
// leg alone; a claude-code run checks claude-session and runs only its leg.
func TestS32ScenariosRunTheSelectedRoute(t *testing.T) {
	requireSelfGate(t)
	if testing.Short() {
		t.Skip("runs go test on a scratch module")
	}
	index := "built-through: DH-S-32\nstages:\n  DH-S-32:\n    - id: DH-E-VIEW-3\n      authored: DH-S-24\n      credential: claude-session\n"
	claudeFails := "\n\tforEachRoute(t, func(t *testing.T, id string) {\n\t\tif id == \"claude-code\" {\n\t\t\tt.Error(\"claude signed out\")\n\t\t}\n\t})\n"
	c := scenarioRoot(t, index, map[string]string{
		"view_scenario_test.go": scenarioSrc("DH-E-VIEW-3", "TestView", claudeFails),
		"routes_test.go":        routesSrc,
	})
	p := &countingProbe{signedIn: true}
	var out bytes.Buffer
	if err := s32Scenarios(p.probe)(context.Background(), c, &out, acceptance.RouteCopilot, []string{"DH-E-VIEW-3"}); err != nil {
		t.Fatalf("copilot run failed: %v\n%s", err, out.String())
	}
	o := out.String()
	for _, want := range []string{"sign-in copilot-session via", "DSH_SCENARIO_ROUTES=copilot-cli go test", "--- PASS: TestView/copilot-cli "} {
		if !strings.Contains(o, want) {
			t.Errorf("copilot run lacks %q:\n%s", want, o)
		}
	}
	if strings.Contains(o, "TestView/claude-code") || strings.Contains(o, "DSH_SCENARIO_ROUTES=claude-code") || len(p.asked) != 0 {
		t.Errorf("copilot run asked %q or ran a claude-code leg:\n%s", p.asked, o)
	}
	out.Reset()
	if err := s32Scenarios(p.probe)(context.Background(), c, &out, acceptance.RouteClaudeCode, []string{"DH-E-VIEW-3"}); err == nil {
		t.Fatalf("claude-code run passed; its failing claude-code leg must decide:\n%s", out.String())
	}
	o = out.String()
	if !slices.Equal(p.asked, []acceptance.Credential{acceptance.CredentialClaude}) || !strings.Contains(o, "DSH_SCENARIO_ROUTES=claude-code go test") || strings.Contains(o, "copilot-cli") {
		t.Errorf("claude-code run asked %q; want claude-session and its leg alone:\n%s", p.asked, o)
	}
}

// chromeMinMajor is the browser preflight's own floor.
func TestS32ChromeFloorIsTheBrowserFloor(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "src", "harness", "internal", "testkit", "browser", "preflight.go"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("const MinMajor = %d\n", chromeMinMajor); !strings.Contains(strings.ReplaceAll(string(src), "\r\n", "\n"), want) {
		t.Errorf("browser/preflight.go lacks %q: the S32 chromium floor drifted", want)
	}
}

// The host probes: WSL from the kernel, the route's one tiny completion, Chrome
// (version floor and headless start) and the logging proxy.
func TestS32ServiceProbe(t *testing.T) {
	ctx := context.Background()
	var asked []string
	run := func(code int, out string) acceptance.CommandRunner {
		return func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			asked = append([]string{name}, args...)
			return []byte(out), code, nil
		}
	}
	read := func(v string) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return []byte(v), nil }
	}
	env := func(m map[string]string) func(string) string { return func(n string) string { return m[n] } }
	path := func(have ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			if slices.Contains(have, n) || strings.Contains(n, "/") {
				if strings.Contains(n, "missing") {
					return "", errors.New("not found")
				}
				return "/bin/" + filepath.Base(n), nil
			}
			return "", errors.New("not found")
		}
	}
	none := env(nil)
	// chrome answers --version with version and the headless load with page/exit.
	chrome := func(version, page string, exit int) acceptance.CommandRunner {
		return func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			if slices.Contains(args, "--version") {
				return []byte(version), 0, nil
			}
			if !slices.Contains(args, "--dump-dom") || !slices.Contains(args, "--headless=new") {
				return nil, 0, fmt.Errorf("unexpected %q", args)
			}
			return []byte(page), exit, nil
		}
	}
	winDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(winDir, "151.0.7000.12"), 0o755); err != nil {
		t.Fatal(err)
	}
	const page = "<html><head></head><body></body></html>\n"
	browserEnv := env(map[string]string{"DSH_BROWSER": "/opt/cft/chrome"})
	p := func(goos string, readFile func(string) ([]byte, error), getenv func(string) string, lookPath func(string) (string, error), r acceptance.CommandRunner) s32Probe {
		return s32Probe{goos: goos, readFile: readFile, readDir: os.ReadDir, getenv: getenv, lookPath: lookPath, run: r}
	}
	for _, tc := range []struct {
		name string
		p    s32Probe
		s    acceptance.Service
		ok   bool
	}{
		{"wsl kernel", p("linux", read("Linux 5.15-microsoft-standard-WSL2"), none, path(), nil), acceptance.ServiceLinuxWSL, true},
		{"plain linux", p("linux", read("Linux 6.1"), none, path(), nil), acceptance.ServiceLinuxWSL, false},
		{"windows is not wsl", p("windows", read(""), none, path(), nil), acceptance.ServiceLinuxWSL, false},
		{"claude completes", p("linux", nil, none, path(), run(0, "ok\n")), acceptance.ServiceRouteClaude, true},
		{"copilot exits 1", p("linux", nil, none, path(), run(1, "")), acceptance.ServiceRouteCopilot, false},
		{"empty completion", p("linux", nil, none, path(), run(0, " \n")), acceptance.ServiceRouteClaude, false},
		{"chrome starts headless", p("linux", nil, none, path("chromium"), chrome("Chromium 150.0.7000.1", page, 0)), acceptance.ServiceChromium, true},
		{"DSH_BROWSER chrome for testing", p("linux", nil, browserEnv, path(), chrome("Google Chrome for Testing 158.0.8127.37", page, 0)), acceptance.ServiceChromium, true},
		{"DSH_BROWSER not found", p("linux", nil, env(map[string]string{"DSH_BROWSER": "/x/missing"}), path("chromium"), chrome("Chromium 150.0.1.1", page, 0)), acceptance.ServiceChromium, false},
		{"DSH_BROWSER not a browser", p("linux", nil, browserEnv, path(), chrome("", "", 0)), acceptance.ServiceChromium, false},
		{"chrome too old", p("linux", nil, browserEnv, path(), chrome("Chromium 120.0.6099.1", page, 0)), acceptance.ServiceChromium, false},
		{"chrome fails to start", p("linux", nil, browserEnv, path(), chrome("Chromium 150.0.7000.1", "", 1)), acceptance.ServiceChromium, false},
		{"chrome loads no page", p("linux", nil, browserEnv, path(), chrome("Chromium 150.0.7000.1", "", 0)), acceptance.ServiceChromium, false},
		{"windows chrome version beside", p("windows", nil, env(map[string]string{"DSH_BROWSER": filepath.ToSlash(winDir) + "/chrome.exe"}), func(n string) (string, error) { return filepath.Join(winDir, "chrome.exe"), nil }, chrome("", page, 0)), acceptance.ServiceChromium, true},
		{"no chrome", p("linux", nil, none, path(), nil), acceptance.ServiceChromium, false},
	} {
		if err := tc.p.check(ctx, tc.s); (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%v", tc.name, err, tc.ok)
		}
		// identify passes or fails as check does, and a pass names what it found.
		id, err := tc.p.identify(ctx, tc.s)
		if (err == nil) != tc.ok {
			t.Errorf("%s: identify err %v, want ok=%v", tc.name, err, tc.ok)
		}
		if wantID := tc.ok && tc.s == acceptance.ServiceChromium; (id != "") != wantID {
			t.Errorf("%s: identify = %q, want an identity: %v", tc.name, id, wantID)
		}
	}
	if id, err := p("linux", nil, browserEnv, path(), chrome("Google Chrome for Testing 158.0.8127.37", page, 0)).identify(ctx, acceptance.ServiceChromium); err != nil || id != "/bin/chrome (version 158.0.8127.37)" {
		t.Errorf("identify(chromium) = %q, %v; want the pinned path and its version", id, err)
	}
	p("linux", nil, none, path(), run(0, "ok")).check(ctx, acceptance.ServiceRouteCopilot)
	if !slices.Equal(asked, []string{"copilot", "-p", tinyPrompt}) {
		t.Errorf("copilot completion ran %q", asked)
	}
}

// proxyListener serves one answer to every connection until the test ends.
func proxyListener(t *testing.T, answer string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serveProxy(t, l, answer)
}

// tlsProxyListener is proxyListener behind TLS with a fresh self-signed
// certificate for 127.0.0.1; it returns the address and the certificate's PEM.
func tlsProxyListener(t *testing.T, answer string) (string, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "dsh test logging proxy"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	return serveProxy(t, l, answer), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func serveProxy(t *testing.T, l net.Listener, answer string) string {
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, _ := bufio.NewReader(conn).ReadString('\n')
				if strings.HasPrefix(line, "CONNECT ") {
					io.WriteString(conn, answer)
				}
			}()
		}
	}()
	return l.Addr().String()
}

// The UTIL-4 logging-proxy preflight: the proxy DSH_TLS_PROXY_URL names must answer
// a CONNECT, over a verified TLS handshake for https (trusting DSH_EXTRA_CA_CERTS);
// unset, malformed, closed, silent, untrusted or with a CA file holding no
// certificate it fails, and its error never holds the URL's credentials.
func TestS32LoggingProxyPreflight(t *testing.T) {
	up := proxyListener(t, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
	silent := proxyListener(t, "")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	l.Close()
	secure, cert := tlsProxyListener(t, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
	other, _ := tlsProxyListener(t, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
	dir := t.TempDir()
	caPEM := filepath.Join(dir, "ca.pem")
	writeFile(t, caPEM, string(cert))
	notPEM := filepath.Join(dir, "ca.txt")
	writeFile(t, notPEM, "not a certificate\n")
	badPEM := filepath.Join(dir, "bad.pem")
	writeFile(t, badPEM, "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n")
	var d net.Dialer
	for _, tc := range []struct {
		name string
		env  map[string]string
		ok   bool
	}{
		{"proxy answers", map[string]string{"DSH_TLS_PROXY_URL": "http://" + up, "DSH_EXTRA_CA_CERTS": caPEM}, true},
		{"https proxy trusted by its CA", map[string]string{"DSH_TLS_PROXY_URL": "https://" + secure, "DSH_EXTRA_CA_CERTS": caPEM}, true},
		{"https proxy without its CA", map[string]string{"DSH_TLS_PROXY_URL": "https://user:s3cret@" + secure}, false},
		{"https proxy with another CA", map[string]string{"DSH_TLS_PROXY_URL": "https://" + other, "DSH_EXTRA_CA_CERTS": caPEM}, false},
		{"https URL on a plain proxy", map[string]string{"DSH_TLS_PROXY_URL": "https://" + up, "DSH_EXTRA_CA_CERTS": caPEM}, false},
		{"http URL on a TLS proxy", map[string]string{"DSH_TLS_PROXY_URL": "http://" + secure}, false},
		{"CA file holds an unparsable certificate", map[string]string{"DSH_TLS_PROXY_URL": "http://" + up, "DSH_EXTRA_CA_CERTS": badPEM}, false},
		{"unset", nil, false},
		{"not a proxy URL", map[string]string{"DSH_TLS_PROXY_URL": "ftp://" + up}, false},
		{"closed port", map[string]string{"DSH_TLS_PROXY_URL": "http://user:s3cret@" + closed}, false},
		{"silent listener", map[string]string{"DSH_TLS_PROXY_URL": "http://" + silent}, false},
		{"CA file holds no certificate", map[string]string{"DSH_TLS_PROXY_URL": "http://" + up, "DSH_EXTRA_CA_CERTS": notPEM}, false},
	} {
		h := s32Probe{goos: "windows", readFile: os.ReadFile, getenv: func(n string) string { return tc.env[n] }, dial: d.DialContext}
		err := h.check(context.Background(), acceptance.ServiceLoggingProxy)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%v", tc.name, err, tc.ok)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: error %q holds the proxy URL's password", tc.name, err)
		}
	}
}

// Scenario: OS proxy scenario on Windows (step 32.3). The DH-E-UTIL-4 preflight
// reads the WinINET setting as the product does: the proxy is enabled there, its
// https address is the logging proxy (an http-only list sends https direct), no
// PAC address is set, ProxyOverride bypasses loopback alone, and no proxy or
// bypass variable is in the environment; otherwise it fails.
func TestS32SystemProxyPreflight(t *testing.T) {
	const proxy = "http://127.0.0.1:8888"
	reg := func(lines ...string) string {
		return "\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings\r\n" +
			"    MigrateProxy    REG_DWORD    0x1\r\n" + strings.Join(lines, "\r\n") + "\r\n"
	}
	on := []string{"    ProxyEnable    REG_DWORD    0x1", "    ProxyServer    REG_SZ    127.0.0.1:8888"}
	for _, tc := range []struct {
		name, goos, out string
		code            int
		env             map[string]string
		ok              bool
	}{
		{"system proxy is the logging proxy", "windows", reg(on...), 0, nil, true},
		{"per-protocol list, https entry", "windows", reg("    ProxyEnable    REG_DWORD    0x1", "    ProxyServer    REG_SZ    http=10.0.0.1:80;https=127.0.0.1:8888"), 0, nil, true},
		{"not windows", "linux", reg(on...), 0, nil, false},
		{"HTTPS_PROXY also set", "windows", reg(on...), 0, map[string]string{"HTTPS_PROXY": proxy}, false},
		{"all_proxy also set", "windows", reg(on...), 0, map[string]string{"all_proxy": proxy}, false},
		{"proxy disabled", "windows", reg("    ProxyEnable    REG_DWORD    0x0", "    ProxyServer    REG_SZ    127.0.0.1:8888"), 0, nil, false},
		{"no ProxyServer", "windows", reg("    ProxyEnable    REG_DWORD    0x1"), 0, nil, false},
		{"another proxy", "windows", reg("    ProxyEnable    REG_DWORD    0x1", "    ProxyServer    REG_SZ    127.0.0.1:9999"), 0, nil, false},
		{"PAC address set", "windows", reg(append(on, "    AutoConfigURL    REG_SZ    http://127.0.0.1/proxy.pac")...), 0, nil, false},
		{"reg query fails", "windows", "", 1, nil, false},
		{"no logging proxy named", "windows", reg(on...), 0, map[string]string{"DSH_TLS_PROXY_URL": ""}, false},
		// Item 1: an http-only per-protocol list sends https direct (egress HTTPSDirect).
		{"http-only list", "windows", reg("    ProxyEnable    REG_DWORD    0x1", "    ProxyServer    REG_SZ    http=127.0.0.1:8888"), 0, nil, false},
		{"empty https entry", "windows", reg("    ProxyEnable    REG_DWORD    0x1", "    ProxyServer    REG_SZ    http=127.0.0.1:8888;https="), 0, nil, false},
		{"socks-only list", "windows", reg("    ProxyEnable    REG_DWORD    0x1", "    ProxyServer    REG_SZ    socks=127.0.0.1:8888"), 0, nil, false},
		// Item 2: a bypass that can match the model host sends it past the proxy.
		{"NO_PROXY=* set", "windows", reg(on...), 0, map[string]string{"NO_PROXY": "*"}, false},
		{"no_proxy set", "windows", reg(on...), 0, map[string]string{"no_proxy": "api.deepseek.com"}, false},
		{"ProxyOverride *", "windows", reg(append(on, "    ProxyOverride    REG_SZ    *")...), 0, nil, false},
		{"ProxyOverride a vendor domain", "windows", reg(append(on, "    ProxyOverride    REG_SZ    <local>;*.anthropic.com")...), 0, nil, false},
		{"ProxyOverride an IP prefix", "windows", reg(append(on, "    ProxyOverride    REG_SZ    10.*")...), 0, nil, false},
		{"ProxyOverride loopback and <local>", "windows", reg(append(on, "    ProxyOverride    REG_SZ    localhost;127.0.0.1;<local>")...), 0, nil, true},
	} {
		env := map[string]string{"DSH_TLS_PROXY_URL": proxy}
		for k, v := range tc.env {
			env[k] = v
		}
		var asked []string
		h := s32Probe{goos: tc.goos, getenv: func(n string) string { return env[n] }, run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			asked = append([]string{name}, args...)
			return []byte(tc.out), tc.code, nil
		}}
		err := h.check(context.Background(), acceptance.ServiceSystemProxy)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%v", tc.name, err, tc.ok)
		}
		if tc.ok && !slices.Equal(asked, []string{"reg", "query", winINETKey}) {
			t.Errorf("%s: ran %q, want reg query of the WinINET key", tc.name, asked)
		}
	}
}

// Step 32.3: a DH-E-UTIL-4 run on the Windows lane records its Windows row with the
// owner key's account class, and its macOS half "not run (macos-return-stage)".
func TestS32Util4RecordsTheMacOSHalf(t *testing.T) {
	f := &s32Fake{env: map[string]string{acceptance.OwnerKeyEnv: "owner-key-0123456789", acceptance.OwnerAccountEnv: "owner's DeepSeek API account"}}
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: s32Fixture("closed")}).S32Gates("win", acceptance.RouteClaudeCode, s32Select(t, "win"), f.deps()))
	if ExitCode(res) != 0 {
		t.Fatalf("exit %d:\n%s", ExitCode(res), out.String())
	}
	for _, want := range []string{
		"DH-E-UTIL-4 (step 32.3, lane win, credential owner-runtime-key): preflight windows-host, owner-runtime-key, logging-proxy, system-proxy: ready; account class: owner's DeepSeek API account",
		"row: DH-E-UTIL-4 [macOS]: not run (macos-return-stage)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "owner-key-0123456789") {
		t.Error("the record holds the owner key")
	}
	if !slices.Equal(f.probed, []acceptance.Service{acceptance.ServiceWindowsHost, acceptance.ServiceLoggingProxy, acceptance.ServiceSystemProxy}) {
		t.Errorf("probed %v", f.probed)
	}
}

// TestS32WorkflowRows binds the s32 job of harness-scenarios.yml to acceptance.S32Rows:
// one matrix row per DH-S-32 row with its step, lane and credential column; session
// and keyless rows run "harness-gate acceptance" under DSH_REQUIRE_SCENARIOS, and
// owner-runtime-key rows never run it from a runner job (D-3).
func TestS32WorkflowRows(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "harness-scenarios.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	job := workflowJob(t, text, "s32")
	var got []acceptance.AcceptanceRow
	for _, line := range strings.Split(job, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "- { scenario: ") {
			continue
		}
		f := map[string]string{}
		for _, kv := range strings.Split(strings.Trim(strings.TrimPrefix(line, "- "), "{} "), ", ") {
			k, v, _ := strings.Cut(kv, ": ")
			f[k] = strings.Trim(v, `"`)
		}
		got = append(got, acceptance.AcceptanceRow{ID: f["scenario"], Step: f["step"], Lane: f["lane"], Credential: acceptance.Credential(f["credential"])})
		owner := f["credential"] == string(acceptance.CredentialOwnerKey)
		if selfHosted := strings.Contains(f["runner"], "self-hosted"); selfHosted == owner {
			t.Errorf("s32 row %s (credential %s) runner = %s; session and keyless rows run on the lab runner, owner-runtime-key rows on none", f["scenario"], f["credential"], f["runner"])
		}
	}
	var want []acceptance.AcceptanceRow
	for _, r := range acceptance.S32Rows {
		want = append(want, acceptance.AcceptanceRow{ID: r.ID, Step: r.Step, Lane: r.Lane, Credential: r.Credential})
	}
	if !slices.Equal(got, want) {
		t.Errorf("s32 matrix rows =\n%v\nwant acceptance.S32Rows =\n%v", got, want)
	}
	for _, want := range []string{
		"if: github.event_name == 'workflow_dispatch' && inputs.stage == 'DH-S-32'",
		"DSH_REQUIRE_SCENARIOS: ${{ matrix.scenario }}",
		`run . acceptance --root ../.. --story harness:DSH-M4 --stage DH-S-32 --lane ${{ matrix.lane }} --route "$ROUTE" --scenario "$DSH_REQUIRE_SCENARIOS"`,
		"if: matrix.credential != 'owner-runtime-key'",
	} {
		if !strings.Contains(job, want) {
			t.Errorf("s32 job lacks %q", want)
		}
	}
	// Every step that invokes the runner is guarded off owner-runtime-key rows.
	for _, step := range strings.Split(job, "\n      - ")[1:] {
		if strings.Contains(step, "run . acceptance") && !strings.Contains(step, "if: matrix.credential != 'owner-runtime-key'") {
			t.Errorf("s32 step runs the acceptance runner on owner-runtime-key rows:\n%s", step)
		}
	}
	if pre := workflowJob(t, text, "preflight"); !strings.Contains(pre, "inputs.stage != 'DH-S-32'") {
		t.Error("the hosted preflight job still runs on a DH-S-32 dispatch")
	}
}
