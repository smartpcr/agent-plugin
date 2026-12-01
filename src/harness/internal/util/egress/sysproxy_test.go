package egress_test

import (
	"context"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

func reader(sp egress.SystemProxy, err error) egress.SettingsReader {
	return func(context.Context) (egress.SystemProxy, error) { return sp, err }
}

func proxyHost(l egress.Lookup, target string) string {
	u, _ := url.Parse(target)
	if p := egress.ProxyFor(l, u); p != nil {
		return p.Host
	}
	return ""
}

// Stage 2.4 scenario "Proxy set only in OS settings is used": a fake settings
// reader returning http://proxy.test:3128 and an empty environment; the route to
// api.example.test goes through the proxy and the bypass list exempts localhost.
//
//dsh:test DH-T-UTIL-21
func TestSystemProxyOnlyInOSSettingsIsUsed(t *testing.T) {
	sp := egress.ParseWinINET(1, "proxy.test:3128", "localhost;*.corp.test;<local>", "")
	if sp.HTTP != "proxy.test:3128" || sp.HTTPS != "proxy.test:3128" || !slices.Equal(sp.Bypass, []string{"localhost", "*.corp.test"}) {
		t.Fatalf("ParseWinINET = %+v", sp)
	}
	l, diags := egress.WithSystemProxy(lookup(nil), reader(egress.SystemProxy{HTTP: "http://proxy.test:3128", HTTPS: "http://proxy.test:3128", Bypass: []string{"localhost"}}, nil))
	if len(diags) != 0 {
		t.Fatalf("diagnostics %v", diags)
	}
	for target, want := range map[string]string{
		"https://api.example.test/v1": "proxy.test:3128",
		"http://api.example.test/":    "proxy.test:3128",
		"http://localhost:8080/":      "",
	} {
		if got := proxyHost(l, target); got != want {
			t.Errorf("%s: proxy %q, want %q", target, got, want)
		}
	}
	if v, ok := l("NO_PROXY"); !ok || v != "localhost" {
		t.Errorf("NO_PROXY = %q, %v", v, ok)
	}

	// The system proxy carries a real request of a client Resolve builds.
	proxy, seen := proxyServer(t)
	l, _ = egress.WithSystemProxy(nil, reader(egress.SystemProxy{HTTP: proxy.URL}, nil))
	svc, _, err := egress.Resolve(l, egress.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.CloseIdleConnections)
	c, err := svc.Client("model-request", permit.New(t, "model-request", "http://api.example.test"), egress.Options{})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("http://api.example.test/v1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "via proxy api.example.test" || seen.Load() != 1 {
		t.Fatalf("response %q, proxy saw %d; want the request through the system proxy", b, seen.Load())
	}
}

// Every environment value wins over the system source, name by name and in either
// case; the system source supplies only the proxy names.
//
//dsh:test DH-T-UTIL-21
func TestSystemProxyIsLowestPrecedence(t *testing.T) {
	sys := reader(egress.SystemProxy{HTTP: "sys:1", HTTPS: "sys:2", Bypass: []string{"sys.test"}}, nil)
	l, _ := egress.WithSystemProxy(lookup(map[string]string{"https_proxy": "http://env:9", "PATH": "/bin"}), sys)
	if got := proxyHost(l, "https://api.example.test/"); got != "env:9" {
		t.Errorf("https proxy %q, want the environment's", got)
	}
	if got := proxyHost(l, "http://api.example.test/"); got != "sys:1" {
		t.Errorf("http proxy %q, want the system's", got)
	}
	if got := proxyHost(l, "http://sys.test/"); got != "" {
		t.Errorf("the system bypass list is not applied: %q", got)
	}
	if v, ok := l("PATH"); !ok || v != "/bin" {
		t.Errorf("a non-proxy name is not the environment's: %q, %v", v, ok)
	}
	if _, ok := l("http_proxy"); ok {
		t.Error("the system value answers the lower-case name too")
	}
	l, _ = egress.WithSystemProxy(lookup(map[string]string{"NO_PROXY": "env.test"}), sys)
	if got := proxyHost(l, "http://sys.test/"); got != "sys:1" {
		t.Errorf("the environment's NO_PROXY does not replace the system's: %q", got)
	}
}

// A PAC address, a failed or slow reader, a platform without a reader and a value
// that is not a proxy address each yield no system proxy and one diagnostic that
// never quotes the value; a disabled setting is quietly nothing.
//
//dsh:test DH-T-UTIL-21
func TestSystemProxyDiagnostics(t *testing.T) {
	slow := func(ctx context.Context) (egress.SystemProxy, error) {
		select {
		case <-ctx.Done():
		case <-time.After(time.Minute):
		}
		return egress.SystemProxy{HTTP: "late:1"}, nil
	}
	for _, tc := range []struct {
		name   string
		read   egress.SettingsReader
		reason string
		proxy  string
	}{
		{"pac", reader(egress.ParseWinINET(1, "p:1", "", "http://wpad.test/proxy.pac"), nil), string(egress.ReasonSystemProxyPAC), ""},
		{"failed", reader(egress.SystemProxy{}, errors.New("access denied")), string(egress.ReasonSystemProxyUnread), ""},
		{"no reader", reader(egress.SystemProxy{}, egress.ErrNoSystemReader), string(egress.ReasonSystemProxyUnread), ""},
		{"slow", slow, string(egress.ReasonSystemProxyUnread), ""},
		{"refused", reader(egress.SystemProxy{HTTP: "ftp://user:s3cret@p:21", HTTPS: "p:2"}, nil), string(egress.ReasonRefusedProxyValue), "p:2"},
		{"disabled", reader(egress.ParseWinINET(0, "p:1", "", ""), nil), "", ""},
		{"nil", nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, diags := egress.WithSystemProxy(lookup(nil), tc.read)
			var reasons []string
			for _, d := range diags {
				reasons = append(reasons, string(d.Reason))
				if strings.Contains(d.String(), "s3cret") {
					t.Errorf("diagnostic quotes the value: %s", d)
				}
			}
			if want := []string{tc.reason}; tc.reason == "" && len(reasons) != 0 || tc.reason != "" && !slices.Equal(reasons, want) {
				t.Errorf("diagnostics %v, want %q", diags, tc.reason)
			}
			if got := proxyHost(l, "https://api.example.test/"); got != tc.proxy {
				t.Errorf("https proxy %q, want %q", got, tc.proxy)
			}
		})
	}
}

// The recorded settings forms: WinINET per-scheme lists (a SOCKS4 entry dropped)
// and KDE's kioslaverc manual, PAC, detection and environment modes.
//
//dsh:test DH-T-UTIL-21
func TestSystemProxyParsers(t *testing.T) {
	w := egress.ParseWinINET(1, "http=h1:80;https=h2:443;socks=s:1080", "", "")
	if w.HTTP != "h1:80" || w.HTTPS != "h2:443" || w.SOCKS != "" {
		t.Errorf("WinINET per-scheme = %+v", w)
	}
	kde := "[General]\nhttpProxy=wrong 1\n[Proxy Settings]\nProxyType=1\nhttpProxy=http://proxy.test 3128\nhttpsProxy=proxy.test:3129\nsocksProxy=socks://s.test 1080\nNoProxyFor=localhost,.corp.test\n"
	k := egress.ParseKDE(kde)
	if k.HTTP != "http://proxy.test:3128" || k.HTTPS != "proxy.test:3129" || k.SOCKS != "s.test:1080" || !slices.Equal(k.Bypass, []string{"localhost", ".corp.test"}) {
		t.Errorf("KDE manual = %+v", k)
	}
	l, diags := egress.WithSystemProxy(nil, reader(k, nil))
	if len(diags) != 0 || proxyHost(l, "https://a.test/") != "proxy.test:3129" || proxyHost(l, "https://x.corp.test/") != "" {
		t.Errorf("KDE setting resolved to %q (diagnostics %v)", proxyHost(l, "https://a.test/"), diags)
	}
	if v, _ := l("ALL_PROXY"); v != "socks5://s.test:1080" {
		t.Errorf("ALL_PROXY = %q", v)
	}
	for text, auto := range map[string]string{
		"[Proxy Settings]\nProxyType=2\nProxy Config Script=http://wpad.test/p.pac": "http://wpad.test/p.pac",
		"[Proxy Settings]\nProxyType=3":                                             "auto-detect",
		"[Proxy Settings]\nProxyType=4\nhttpProxy=h 1":                              "",
		"[Proxy Settings]\nProxyType=0\nhttpProxy=h 1":                              "",
	} {
		if got := egress.ParseKDE(text); got.AutoConfig != auto || got.HTTP != "" {
			t.Errorf("ParseKDE(%q) = %+v", text, got)
		}
	}
}
