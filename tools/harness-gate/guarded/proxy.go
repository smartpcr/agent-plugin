package guarded

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// The inputs that say how the recording proxy of TLSProxyInput is trusted, read and
// probed. Without that address they name no proxy.
const (
	ProxyCAInput    = "DSH_EXTRA_CA_CERTS"
	ProxyLogInput   = "DSH_SCENARIO_M5_PROXY_LOG"
	ProxyProbeInput = "DSH_SCENARIO_M5_PROXY_PROBE"
)

// probeTimeout bounds the probe and recordTimeout the wait for a record of it, or of
// a client's request, in the capture log; a test shortens the latter.
const probeTimeout = 30 * time.Second

var recordTimeout = 30 * time.Second

// RecordingProxy checks the recording proxy that in names, up to the first failure
// (P-279 (2a)): its inputs, its authority, its capture log, a probe through it, and
// one request of each of clients, run as DH-E-XFORGE-3 runs them. The last finds a
// certificate store without the authority and a log without methods before the
// scenario starts. Its error is a fixed text: no address, no path, nothing from the
// capture and nothing a client printed.
func RecordingProxy(ctx context.Context, in func(string) (string, bool), clients []string, run RunIn) error {
	err := recordingProxy(ctx, in, clients, run)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func recordingProxy(ctx context.Context, in func(string) (string, bool), clients []string, run RunIn) error {
	value := func(name string) string { v, _ := in(name); return strings.TrimSpace(v) }
	for _, name := range []string{ProxyCAInput, ProxyLogInput, ProxyProbeInput} {
		if value(name) == "" {
			return errors.New(name + " is unset")
		}
	}
	proxy, err := url.Parse(value(TLSProxyInput))
	if err != nil || proxy.Scheme != "http" || proxy.Hostname() == "" || proxy.Port() == "" || proxy.User != nil || strings.Trim(proxy.Path, "/")+proxy.RawQuery+proxy.Fragment != "" {
		return errors.New(TLSProxyInput + " is not http://host:port")
	}
	roots := x509.NewCertPool()
	if pem, err := os.ReadFile(value(ProxyCAInput)); err != nil || !roots.AppendCertsFromPEM(pem) {
		return errors.New("the certificate authority did not load")
	}
	log := captureLog(value(ProxyLogInput))
	mark, err := log.size()
	if err != nil {
		return errors.New("the capture log cannot be read")
	}
	probe, err := url.Parse(value(ProxyProbeInput))
	if err != nil || probe.Scheme != "https" || probe.Hostname() == "" {
		return errors.New("the probe is not an https address")
	}
	if err := fetch(ctx, proxy, roots, probe.String()); err != nil {
		return errors.New("the probe did not come through the proxy")
	}
	if !log.records(ctx, mark, func(_ string, u *url.URL) bool {
		return strings.EqualFold(u.Hostname(), probe.Hostname()) && strings.TrimSuffix(u.Path, "/") == strings.TrimSuffix(probe.Path, "/")
	}) {
		return errors.New("the capture log did not record the probe")
	}
	address, authority := value(TLSProxyInput), value(ProxyCAInput)
	// An empty NO_PROXY alone leaves an inherited no_proxy in force outside Windows,
	// and glab prefers GLAB_PROXY to both.
	through := []string{"HTTPS_PROXY=" + address, "HTTP_PROXY=" + address, "GLAB_PROXY=" + address, "NO_PROXY=", "no_proxy=",
		"SSL_CERT_FILE=" + authority, "NODE_EXTRA_CA_CERTS=" + authority, "GH_TELEMETRY=false", "GLAB_SEND_TELEMETRY=false"}
	for _, client := range clients {
		host := codeHosts[client].host
		if mark, err = log.size(); err != nil {
			return errors.New("the capture log cannot be read")
		}
		if err := run(ctx, append(ClientEnv(client), through...), client, "api", "--hostname", host, "user"); err != nil {
			return errors.New(client + " did not come through the proxy")
		}
		if !log.records(ctx, mark, func(method string, u *url.URL) bool {
			at := u.Hostname()
			return method == http.MethodGet && (at == host || strings.HasSuffix(at, "."+host)) && strings.HasSuffix(u.Path, "/user")
		}) {
			return errors.New("the capture log did not record the request of " + client + " with its method")
		}
	}
	return nil
}

// fetch asks for address through proxy, trusting roots alone; any answer will do.
func fetch(ctx context.Context, proxy *url.URL, roots *x509.CertPool, address string) error {
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: probeTimeout, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// captureLog is the path of the proxy's log, one record per request: its absolute
// URL, after its method when the proxy records methods, then its body.
type captureLog string

// captureRecord opens a record, as DH-E-XFORGE-3 reads one.
var captureRecord = regexp.MustCompile(`^\s*(?:([A-Z]+)\s+)?(https?://[^\s"'<>]+)`)

// size is the log's length now, once it was opened for reading.
func (l captureLog) size() (int64, error) {
	f, err := os.Open(string(l))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("not a regular file")
	}
	return info.Size(), nil
}

// records waits until the log holds, after mark, a record that is the one.
func (l captureLog) records(ctx context.Context, mark int64, is func(method string, u *url.URL) bool) bool {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	for {
		for line := range strings.SplitSeq(l.after(mark), "\n") {
			if m := captureRecord.FindStringSubmatch(line); m != nil {
				if u, err := url.Parse(m[2]); err == nil && is(m[1], u) {
					return true
				}
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// after is what the log holds past mark; a read that fails is tried again by records.
func (l captureLog) after(mark int64) string {
	f, err := os.Open(string(l))
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err := f.Seek(mark, io.SeekStart); err != nil {
		return ""
	}
	text, _ := io.ReadAll(f)
	return string(text)
}
