// Package guard is the one definition of a forbidden web destination
// (DH-D-CONNECT-7, C132, docs/harness/areas/mcp-lsp-web-connector.md §6.2 "Fetch
// safety", DH-ADR-CONNECT-9). Classify names an address's class with net/netip;
// a Policy refuses the classes a fetch may not reach, and its Guard is the
// util/egress dial guard, so the same rule runs on a literal address, on every
// address a name resolves to, and in the dialler on every connection attempt,
// redirect hops included (M4-C-13).
//
// Metadata and link-local addresses are refused whatever the policy says;
// loopback and private ranges are refused unless the policy allows them.
package guard

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Outcome codes of the guard.
const (
	// ReasonForbiddenAddress refuses a destination address (TC-19).
	ReasonForbiddenAddress herr.Reason = "web/forbidden-address"
	// ReasonInvalidURL refuses a URL the rules do not admit.
	ReasonInvalidURL herr.Reason = "web/invalid-url"
)

// ErrForbiddenAddress matches every web/forbidden-address error with errors.Is.
var ErrForbiddenAddress = herr.New(ReasonForbiddenAddress, "")

// MaxURLLength bounds a URL the model may name.
const MaxURLLength = 2048

// Class is the class of an address.
type Class int

const (
	Invalid Class = iota
	Public
	Loopback
	// Private covers 10/8, 172.16/12, 192.168/16, carrier-grade NAT 100.64/10 and
	// unique-local fc00::/7.
	Private
	LinkLocal
	// Metadata is a cloud instance-metadata or platform endpoint.
	Metadata
	Unspecified
	Multicast
)

var classNames = [...]string{"invalid", "public", "loopback", "private", "link-local", "metadata", "unspecified", "multicast"}

func (c Class) String() string {
	if c < 0 || int(c) >= len(classNames) {
		return "invalid"
	}
	return classNames[c]
}

var (
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	// nat64 is the well-known NAT64 prefix (RFC 6052); its last 32 bits are an
	// IPv4 address, judged as that address.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	// compat is the deprecated IPv4-compatible form ::a.b.c.d.
	compat = netip.MustParsePrefix("::/96")
)

// metadata lists the instance-metadata and platform endpoints of the common
// clouds; 169.254.169.254 is link-local anyway, the others are not.
var metadata = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"), // AWS, Azure, GCP, OCI and others
	netip.MustParseAddr("169.254.170.2"),   // AWS ECS task metadata
	netip.MustParseAddr("168.63.129.16"),   // Azure platform (wire server)
	netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
	netip.MustParseAddr("fd00:ec2::254"),   // AWS over IPv6
}

// Classify returns a's class. IPv4-mapped, IPv4-compatible and NAT64 forms are
// judged as the IPv4 address they carry; a zone is ignored.
func Classify(a netip.Addr) Class {
	a = embedded(a.WithZone(""))
	switch {
	case !a.IsValid():
		return Invalid
	case slices.Contains(metadata, a):
		return Metadata
	case a.IsLoopback():
		return Loopback
	case a.IsUnspecified(), a.Is4() && thisNetwork.Contains(a):
		return Unspecified
	case a.IsLinkLocalUnicast(), a.IsLinkLocalMulticast():
		return LinkLocal
	case a.IsMulticast(), a.IsInterfaceLocalMulticast():
		return Multicast
	case a.IsPrivate(), cgnat.Contains(a):
		return Private
	}
	return Public
}

func embedded(a netip.Addr) netip.Addr {
	a = a.Unmap()
	if !a.Is6() {
		return a
	}
	if nat64.Contains(a) || (compat.Contains(a) && !a.IsUnspecified() && !a.IsLoopback()) {
		b := a.As16()
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	}
	return a
}

// Policy says which classes a fetch may reach. The zero Policy reaches public
// addresses only.
type Policy struct {
	// AllowLoopback lets loopback through (a developer's localhost, a test's own
	// listener); AllowPrivate lets private ranges through.
	AllowLoopback bool
	AllowPrivate  bool
	// Allow are ranges the operator exempts (web.fetch.http allowDestinations).
	// An exemption lifts a loopback or private refusal; metadata, link-local,
	// unspecified and multicast addresses stay refused.
	Allow []netip.Prefix
}

// Check returns nil when p admits a, otherwise web/forbidden-address naming the
// class.
func (p Policy) Check(a netip.Addr) error {
	if c, refused := p.refuses(a); refused {
		return herr.Newf(ReasonForbiddenAddress, "%s is a %s address", a.WithZone(""), c)
	}
	return nil
}

func (p Policy) refuses(a netip.Addr) (Class, bool) {
	c := Classify(a)
	switch c {
	case Public:
		return c, false
	case Loopback, Private:
		return c, !(c == Loopback && p.AllowLoopback || c == Private && p.AllowPrivate || p.exempt(a))
	}
	return c, true
}

func (p Policy) exempt(a netip.Addr) bool {
	a = embedded(a.WithZone(""))
	return slices.ContainsFunc(p.Allow, func(pr netip.Prefix) bool { return pr.Contains(a) })
}

// Guard is p as the util/egress dial guard (egress.Options.Guard).
func (p Policy) Guard() egress.Guard {
	return func(ap netip.AddrPort) error { return p.Check(ap.Addr()) }
}

// CheckURL applies the URL rules: http or https only, a host, no user
// information, at most MaxURLLength characters. A refusal is web/invalid-url.
func CheckURL(raw string) (*url.URL, error) {
	if len(raw) > MaxURLLength {
		return nil, herr.Newf(ReasonInvalidURL, "the URL is longer than %d characters", MaxURLLength)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, herr.Newf(ReasonInvalidURL, "%q is not a URL", raw)
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return nil, herr.Newf(ReasonInvalidURL, "scheme %q is not http or https", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, herr.New(ReasonInvalidURL, "the URL names no host")
	}
	if u.User != nil {
		return nil, herr.New(ReasonInvalidURL, "the URL carries user information")
	}
	return u, nil
}

// Addrs are the addresses of u's host: a literal address itself, a name resolved
// with r (nil is the pure-Go resolver).
func Addrs(ctx context.Context, r *net.Resolver, u *url.URL) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(u.Hostname()); err == nil {
		return []netip.Addr{a}, nil
	}
	if r == nil {
		r = &net.Resolver{PreferGo: true}
	}
	return r.LookupNetIP(ctx, "ip", u.Hostname())
}

// CheckHost checks u's host before anything is sent: a literal address directly,
// a name by resolving it with r (nil is the pure-Go resolver) and checking every
// address of the answer. The dial guard checks again at connection, so an answer
// that changes in between is still refused.
func (p Policy) CheckHost(ctx context.Context, r *net.Resolver, u *url.URL) error {
	host := u.Hostname()
	if a, err := netip.ParseAddr(host); err == nil {
		return p.Check(a)
	}
	addrs, err := Addrs(ctx, r, u)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if c, refused := p.refuses(a); refused {
			return herr.Newf(ReasonForbiddenAddress, "%s resolves to %s, a %s address", host, a.WithZone(""), c)
		}
	}
	return nil
}
