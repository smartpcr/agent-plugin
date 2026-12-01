package egress

import "net/url"

// ReadKDEProxy is the Linux reader with its configuration directory and file
// reader injected.
var ReadKDEProxy = readKDEProxy

// ProxyFor is the proxy the policy read through l chooses for u; nil is direct.
func ProxyFor(l Lookup, u *url.URL) *url.URL {
	p, _ := readProxy(l)
	return p.forURL(u)
}
