package egress

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reasons the system proxy source reports (DH-D-UTIL-9, DH-ADR-UTIL-10). Each is a
// diagnostic: the system source can only add a proxy, never stop a launch.
const (
	// ReasonSystemProxyUnread is a reader that failed, exceeded its bound or does
	// not exist on this platform; no system proxy is used.
	ReasonSystemProxyUnread herr.Reason = "egress/system-proxy-unread"
	// ReasonSystemProxyPAC is a proxy auto-configuration address (or automatic
	// detection) in the system settings; it is never fetched or evaluated, and no
	// system proxy is used.
	ReasonSystemProxyPAC herr.Reason = "egress/system-proxy-pac"
	// ReasonSystemBypassUnsupported is a system bypass entry with no NO_PROXY
	// equivalent (WinINET "<local>" or an inner wildcard such as "*.corp.*"); the
	// proxy is still used, and the hosts it names go through it.
	ReasonSystemBypassUnsupported herr.Reason = "egress/system-bypass-unsupported"
	// ReasonSystemProxyHTTPOnly is a system setting that proxies http but sends
	// https directly (a WinINET per-scheme list without "https="). The proxy names
	// cannot say that, because HTTPS falls back to the HTTP proxy
	// (DH-ADR-UNDICI-2), so the HTTP proxy is not used either.
	ReasonSystemProxyHTTPOnly herr.Reason = "egress/system-proxy-http-only"
	// ReasonSystemBypassReversed is a system bypass list that names the only hosts
	// that use the proxy (KDE's ReversedException=true), with every other host
	// connecting directly. NO_PROXY cannot express an allow-list, so no system
	// proxy is used.
	ReasonSystemBypassReversed herr.Reason = "egress/system-bypass-reversed"
)

// SystemReadBound is how long a SettingsReader may take before the launch goes on
// without the system proxy.
const SystemReadBound = 2 * time.Second

// ErrNoSystemReader is what a platform without a system proxy reader returns.
var ErrNoSystemReader = errors.New("system proxy settings are not read on this platform")

// SystemProxy is the operating system's static proxy setting, as a reader found
// it. Values are proxy addresses ("host:port" or a URL); blank is unset.
type SystemProxy struct {
	// Source names where the setting was read ("windows-internet-settings",
	// "kde-kioslaverc"); diagnostics name it.
	Source string
	// HTTP and HTTPS are the proxies of their schemes.
	HTTP, HTTPS string
	// HTTPSDirect means a blank (or refused) HTTPS connects directly rather than
	// through the HTTP proxy, as in a WinINET per-scheme list without "https=".
	HTTPSDirect bool
	// SOCKS is a SOCKS5 proxy for every scheme without a proxy of its own.
	SOCKS string
	// Bypass lists hosts, domains and addresses that connect directly, in the
	// NO_PROXY forms ("example.com", ".example.com", "*.example.com", "10.0.0.0/8").
	Bypass []string
	// Unsupported counts the bypass entries a reader could not express in a
	// NO_PROXY form; each is left out of Bypass and reported as one
	// ReasonSystemBypassUnsupported diagnostic that does not quote them.
	Unsupported int
	// ReversedBypass means Bypass lists the only hosts that use the proxy and
	// every other host connects directly (KDE's ReversedException=true); when set,
	// no system proxy is used (ReasonSystemBypassReversed).
	ReversedBypass bool
	// AutoConfig is a proxy auto-configuration address, or "auto-detect" for
	// automatic detection; when set, no system proxy is used.
	AutoConfig string
}

// SettingsReader reads the operating system's proxy setting: ReadSystemProxy on a
// launch, a fake in tests. A zero SystemProxy is "no proxy set".
type SettingsReader func(ctx context.Context) (SystemProxy, error)

// NoSystemProxy is a SettingsReader that finds nothing.
func NoSystemProxy(context.Context) (SystemProxy, error) { return SystemProxy{}, nil }

// SystemProxyEnv calls read once, bounded by SystemReadBound, and returns the
// setting as upper-case proxy names (HTTP_PROXY, HTTPS_PROXY, ALL_PROXY,
// NO_PROXY): what boot freezes in step 1 as the launch source "system", below
// every other source, so Resolve applies the same validation, bypass list and
// ChildEnv overlay to it. A reader that fails or is slow, a PAC address, and a
// value that is not a proxy address each yield one diagnostic and add nothing; a
// diagnostic never quotes a value. A nil read is NoSystemProxy.
func SystemProxyEnv(read SettingsReader) (map[string]string, []Diagnostic) {
	if read == nil {
		return nil, nil
	}
	sp, err := readBounded(read)
	if err != nil {
		return nil, []Diagnostic{{Reason: ReasonSystemProxyUnread, Name: "system", Message: err.Error() + "; no system proxy is used"}}
	}
	return sp.names()
}

// WithSystemProxy layers the operating system's proxy setting under env, for a
// caller without a launch snapshot: a lookup in which every name env sets (in
// either case) is env's, and a proxy name env leaves unset is the system's
// (SystemProxyEnv), at the lowest precedence.
func WithSystemProxy(env Lookup, read SettingsReader) (Lookup, []Diagnostic) {
	if env == nil {
		env = func(string) (string, bool) { return "", false }
	}
	names, diags := SystemProxyEnv(read)
	if len(names) == 0 {
		return env, diags
	}
	return func(name string) (string, bool) {
		upper := strings.ToUpper(name)
		v, own := names[upper]
		if !own {
			return env(name)
		}
		for _, n := range []string{strings.ToLower(name), upper} {
			if ev, ok := env(n); ok && strings.TrimSpace(ev) != "" {
				return env(name)
			}
		}
		if name != upper {
			// The system value answers the upper-case name only, so Resolve
			// reads it once.
			return "", false
		}
		return v, true
	}, diags
}

func readBounded(read SettingsReader) (SystemProxy, error) {
	ctx, cancel := context.WithTimeout(context.Background(), SystemReadBound)
	defer cancel()
	type result struct {
		sp  SystemProxy
		err error
	}
	done := make(chan result, 1)
	go func() {
		sp, err := read(ctx)
		done <- result{sp, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return SystemProxy{}, fmt.Errorf("system proxy settings could not be read: %w", r.err)
		}
		return r.sp, nil
	case <-ctx.Done():
		return SystemProxy{}, fmt.Errorf("system proxy settings were not read within %s", SystemReadBound)
	}
}

// names turns the setting into proxy names, dropping each value that is not a
// proxy address with a diagnostic naming the source and not the value.
func (sp SystemProxy) names() (map[string]string, []Diagnostic) {
	src := sp.Source
	if src == "" {
		src = "system"
	}
	if sp.AutoConfig != "" {
		return nil, []Diagnostic{{Reason: ReasonSystemProxyPAC, Name: src,
			Message: "a proxy auto-configuration address is set in the system settings and is not supported; export HTTPS_PROXY"}}
	}
	if sp.ReversedBypass {
		return nil, []Diagnostic{{Reason: ReasonSystemBypassReversed, Name: src + " NO_PROXY",
			Message: "the system bypass list names the only hosts that use the proxy, which NO_PROXY cannot express; no system proxy is used; export HTTPS_PROXY and NO_PROXY"}}
	}
	var diags []Diagnostic
	out := map[string]string{}
	add := func(name, v, scheme string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if !strings.Contains(v, "://") {
			v = scheme + "://" + v
		}
		if _, why := parseProxy(v); why != "" {
			diags = append(diags, Diagnostic{Reason: ReasonRefusedProxyValue, Name: src + " " + name, Message: why + "; it is not used"})
			return
		}
		out[name] = v
	}
	add("HTTP_PROXY", sp.HTTP, "http")
	add("HTTPS_PROXY", sp.HTTPS, "http")
	add("ALL_PROXY", sp.SOCKS, "socks5")
	if _, https := out["HTTPS_PROXY"]; sp.HTTPSDirect && !https && out["ALL_PROXY"] == "" && out["HTTP_PROXY"] != "" {
		// Resolve would send https through the HTTP proxy, which the system does not.
		delete(out, "HTTP_PROXY")
		diags = append(diags, Diagnostic{Reason: ReasonSystemProxyHTTPOnly, Name: src + " HTTP_PROXY",
			Message: "the system proxy is set for http only and https goes direct, which the proxy names cannot express; it is not used; export HTTP_PROXY and HTTPS_PROXY"})
	}
	if len(out) == 0 {
		return nil, diags
	}
	var bypass []string
	unsupported := sp.Unsupported
	for _, b := range sp.Bypass {
		if b = strings.TrimSpace(b); b == "" {
			continue
		}
		if strings.ContainsAny(b, ", ") {
			unsupported++
			continue
		}
		bypass = append(bypass, b)
	}
	if len(bypass) > 0 {
		out["NO_PROXY"] = strings.Join(bypass, ",")
	}
	if unsupported > 0 {
		diags = append(diags, Diagnostic{Reason: ReasonSystemBypassUnsupported, Name: src + " NO_PROXY",
			Message: strconv.Itoa(unsupported) + " bypass entries have no NO_PROXY form and go through the proxy; export NO_PROXY to send them direct"})
	}
	return out, diags
}

// ParseWinINET reads the static proxy values of the Windows Internet Settings
// (WinINET): the ProxyEnable flag, the ProxyServer list ("host:port" for every
// scheme, or "http=host:port;https=host:port;socks=host:port"), the ProxyOverride
// bypass list (";"-separated, translated by winINETBypass) and AutoConfigURL. A disabled setting with no AutoConfigURL is no proxy. A
// "socks=" entry is SOCKS4 in WinINET, which no client of egress speaks, so it is
// dropped. In the per-scheme form a scheme without an entry connects directly, so
// HTTPSDirect is set: "http=p:80" alone is not used (ReasonSystemProxyHTTPOnly)
// rather than sending https through p:80.
func ParseWinINET(enable uint32, server, override, autoConfig string) SystemProxy {
	sp := SystemProxy{Source: "windows-internet-settings", AutoConfig: strings.TrimSpace(autoConfig)}
	if enable == 0 || strings.TrimSpace(server) == "" {
		return sp
	}
	if !strings.Contains(server, "=") {
		sp.HTTP, sp.HTTPS = strings.TrimSpace(server), strings.TrimSpace(server)
	} else {
		sp.HTTPSDirect = true
		for _, part := range strings.Split(server, ";") {
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "http":
				sp.HTTP = strings.TrimSpace(v)
			case "https":
				sp.HTTPS = strings.TrimSpace(v)
			}
		}
	}
	for _, b := range strings.Split(override, ";") {
		if b = strings.TrimSpace(b); b == "" {
			continue
		}
		if nb, ok := winINETBypass(b); ok {
			sp.Bypass = append(sp.Bypass, nb)
		} else {
			sp.Unsupported++
		}
	}
	return sp
}

// winINETBypass translates one WinINET ProxyOverride entry into a NO_PROXY form:
// an entry without a wildcard, "*" and a leading "*." (subdomains) are kept; an
// IPv4 prefix ("10.*", "192.168.*", "10.1.*.*") becomes its CIDR block. Any other
// wildcard, and "<local>" (every host name without a dot), has no equivalent and
// reports false.
func winINETBypass(b string) (string, bool) {
	if strings.EqualFold(b, "<local>") || strings.Contains(b, "://") {
		return "", false
	}
	if b == "*" || !strings.Contains(b, "*") {
		return b, true
	}
	if rest, ok := strings.CutPrefix(b, "*."); ok && rest != "" && !strings.Contains(rest, "*") {
		return b, true
	}
	labels := strings.Split(b, ".")
	if len(labels) > 4 {
		return "", false
	}
	var octets []string
	for i, l := range labels {
		if l == "*" {
			for _, r := range labels[i:] {
				if r != "*" {
					return "", false
				}
			}
			break
		}
		n, err := strconv.Atoi(l)
		if err != nil || n < 0 || n > 255 || l != strconv.Itoa(n) {
			return "", false
		}
		octets = append(octets, l)
	}
	if len(octets) == 0 || len(octets) == 4 {
		return "", false
	}
	bits := 8 * len(octets)
	for len(octets) < 4 {
		octets = append(octets, "0")
	}
	return strings.Join(octets, ".") + "/" + strconv.Itoa(bits), true
}

// readKDEProxy reads kioslaverc in the configuration directory configDir names
// (ParseKDE). A missing file is no proxy; a configuration directory that cannot
// be found (neither XDG_CONFIG_HOME nor HOME) or a file that cannot be read is an
// error, which the launch reports as ReasonSystemProxyUnread.
func readKDEProxy(configDir func() (string, error), readFile func(string) ([]byte, error)) (SystemProxy, error) {
	dir, err := configDir()
	if err != nil {
		return SystemProxy{}, fmt.Errorf("the configuration directory: %w", err)
	}
	data, err := readFile(filepath.Join(dir, "kioslaverc"))
	if errors.Is(err, fs.ErrNotExist) {
		return SystemProxy{}, nil
	}
	if err != nil {
		return SystemProxy{}, err
	}
	return ParseKDE(string(data)), nil
}

// ParseKDE reads the [Proxy Settings] group of KDE's kioslaverc: ProxyType 1 is
// the manual proxies (httpProxy, httpsProxy, socksProxy, written "scheme://host
// port" or "host:port") with the NoProxyFor bypass list, which
// ReversedException=true turns into the list of the only proxied hosts
// (ReversedBypass); 2 is a PAC address
// ("Proxy Config Script") and 3 automatic detection; 0 and 4 (use the
// environment, which Resolve already reads) are no system proxy.
func ParseKDE(text string) SystemProxy {
	sp := SystemProxy{Source: "kde-kioslaverc"}
	vals := map[string]string{}
	in := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			in = line == "[Proxy Settings]"
			continue
		}
		if k, v, ok := strings.Cut(line, "="); in && ok {
			vals[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	kdeAddr := func(v string) string {
		if h, p, ok := strings.Cut(v, " "); ok {
			if _, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
				return strings.TrimSpace(h) + ":" + strings.TrimSpace(p)
			}
		}
		return v
	}
	switch vals["ProxyType"] {
	case "1":
		sp.HTTP = kdeAddr(vals["httpProxy"])
		sp.HTTPS = kdeAddr(vals["httpsProxy"])
		if s := kdeAddr(vals["socksProxy"]); s != "" {
			if _, rest, ok := strings.Cut(s, "://"); ok {
				s = rest
			}
			sp.SOCKS = s
		}
		for _, b := range strings.Split(vals["NoProxyFor"], ",") {
			if b = strings.TrimSpace(b); b != "" {
				sp.Bypass = append(sp.Bypass, b)
			}
		}
		sp.ReversedBypass = strings.EqualFold(vals["ReversedException"], "true")
	case "2":
		sp.AutoConfig = vals["Proxy Config Script"]
		if sp.AutoConfig == "" {
			sp.AutoConfig = "auto-config"
		}
	case "3":
		sp.AutoConfig = "auto-detect"
	}
	return sp
}
