package guarded

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// startInterceptor starts a TLS-intercepting proxy on loopback, whose authority is
// written to ca: it answers every request itself and records it in log as line says.
func startInterceptor(t *testing.T, ca, log string, line func(*http.Request) string) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "interceptor"}, NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, DNSNames: []string{"probe.example", "api.github.com", "gitlab.com"}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusBadRequest)
			return
		}
		raw, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer raw.Close()
		_, _ = io.WriteString(raw, "HTTP/1.1 200 OK\r\n\r\n")
		conn := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return
		}
		_, _ = io.WriteString(f, line(req))
		f.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
	}))
	t.Cleanup(p.Close)
	return p
}

// askThrough is a fake gh or glab: it asks its host for the user through the proxy
// and the authority that env names.
func askThrough(ctx context.Context, env []string, name string, args ...string) error {
	value := func(name string) string {
		v := "unset"
		for _, kv := range env {
			if got, ok := strings.CutPrefix(kv, name+"="); ok {
				v = got
			}
		}
		return v
	}
	host, address := "github.com", "https://api.github.com/user"
	if name == "glab" {
		host, address = "gitlab.com", "https://gitlab.com/api/v4/user"
	}
	if want := []string{"api", "--hostname", host, "user"}; !slices.Equal(args, want) {
		return fmt.Errorf("%s %q, want %q", name, args, want)
	}
	if value("NO_PROXY") != "" || value("no_proxy") != "" || value("HTTP_PROXY") != value("HTTPS_PROXY") || value("NODE_EXTRA_CA_CERTS") != value("SSL_CERT_FILE") ||
		value("GH_TELEMETRY") != "false" || value("GLAB_SEND_TELEMETRY") != "false" {
		return fmt.Errorf("%s runs in another environment than the scenario's", name)
	}
	if name == "glab" && (value("GLAB_PROXY") != value("HTTPS_PROXY") || value("GITLAB_API_HOST") != host) {
		return fmt.Errorf("glab is sent to %s through %s", value("GITLAB_API_HOST"), value("GLAB_PROXY"))
	}
	proxy, err := url.Parse(value("HTTPS_PROXY"))
	if err != nil {
		return err
	}
	pem, err := os.ReadFile(value("SSL_CERT_FILE"))
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)
	return fetch(ctx, proxy, roots, address)
}

// RecordingProxy passes only a proxy that recorded the probe and each client's
// request, after the check began, and names the first thing that is wrong in a fixed
// text.
func TestRecordingProxy(t *testing.T) {
	defer func(d time.Duration) { recordTimeout = d }(recordTimeout)
	recordTimeout = 500 * time.Millisecond
	// What the runner inherits takes no client past the proxy or to another host.
	t.Setenv("no_proxy", "*")
	t.Setenv("GLAB_PROXY", "http://192.0.2.1:9")
	t.Setenv("GITLAB_API_HOST", "other.example")
	dir := t.TempDir()
	ca, otherCA, log, empty := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "other.pem"), filepath.Join(dir, "capture.log"), filepath.Join(dir, "empty.pem")
	// Records from before the check, which prove nothing about it.
	old := "GET https://probe.example/ready\nGET https://api.github.com/user\nGET https://gitlab.com/api/v4/user\n"
	for path, text := range map[string]string{log: old, empty: "no certificate"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	recorded := func(r *http.Request) string { return r.Method + " https://" + r.Host + r.URL.String() + "\n" }
	silent := func(*http.Request) string { return "" }
	bare := func(r *http.Request) string { return "https://" + r.Host + r.URL.String() + "\n" }
	untrusting := func(ctx context.Context, env []string, name string, args ...string) error {
		if name == "glab" {
			return x509.UnknownAuthorityError{}
		}
		return askThrough(ctx, env, name, args...)
	}
	other := startInterceptor(t, otherCA, log, recorded)
	both := []string{"gh", "glab"}
	for _, tc := range []struct {
		name, input, value string
		line               func(*http.Request) string
		clients            []string
		run                RunIn
		err                string
	}{
		{"no authority", ProxyCAInput, "", recorded, both, askThrough, ProxyCAInput + " is unset"},
		{"no log", ProxyLogInput, " ", recorded, both, askThrough, ProxyLogInput + " is unset"},
		{"no probe", ProxyProbeInput, "", recorded, both, askThrough, ProxyProbeInput + " is unset"},
		{"an address without a port", TLSProxyInput, "http://127.0.0.1", recorded, both, askThrough, TLSProxyInput + " is not http://host:port"},
		{"an authority file without a certificate", ProxyCAInput, empty, recorded, both, askThrough, "the certificate authority did not load"},
		{"a log that does not exist", ProxyLogInput, filepath.Join(dir, "none"), recorded, both, askThrough, "the capture log cannot be read"},
		{"a log that is a directory", ProxyLogInput, dir, recorded, both, askThrough, "the capture log cannot be read"},
		{"a probe that is not https", ProxyProbeInput, "http://probe.example/ready", recorded, both, askThrough, "the probe is not an https address"},
		{"a closed port", TLSProxyInput, gone.URL, recorded, both, askThrough, "the probe did not come through the proxy"},
		{"another authority", TLSProxyInput, other.URL, recorded, both, askThrough, "the probe did not come through the proxy"},
		{"a proxy that logs nothing", "", "", silent, both, askThrough, "the capture log did not record the probe"},
		{"a glab that does not trust the authority", "", "", recorded, both, untrusting, "glab did not come through the proxy"},
		{"a proxy that logs no methods", "", "", bare, both, askThrough, "the capture log did not record the request of gh with its method"},
		{"gh alone", "", "", recorded, both[:1], untrusting, ""},
		{"in order", "", "", recorded, both, askThrough, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := startInterceptor(t, ca, log, tc.line)
			in := map[string]string{TLSProxyInput: proxy.URL, ProxyCAInput: ca, ProxyLogInput: log, ProxyProbeInput: "https://probe.example/ready"}
			if tc.input != "" {
				in[tc.input] = tc.value
			}
			err := RecordingProxy(t.Context(), func(n string) (string, bool) { v, ok := in[n]; return v, ok }, tc.clients, tc.run)
			if got := fmt.Sprint(err); tc.err == "" && err != nil || tc.err != "" && got != tc.err {
				t.Errorf("RecordingProxy = %v, want %q", err, tc.err)
			}
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	proxy := startInterceptor(t, ca, log, recorded)
	in := map[string]string{TLSProxyInput: proxy.URL, ProxyCAInput: ca, ProxyLogInput: log, ProxyProbeInput: "https://probe.example/ready"}
	err := RecordingProxy(ctx, func(n string) (string, bool) { v, ok := in[n]; return v, ok }, both,
		func(context.Context, []string, string, ...string) error { cancel(); return context.Canceled })
	if err != context.Canceled {
		t.Errorf("a cancelled check = %v, want its own error", err)
	}
}
