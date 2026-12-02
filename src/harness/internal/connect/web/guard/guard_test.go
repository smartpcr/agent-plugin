package guard_test

import (
	"context"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// TestClassifierTable is the stage 6.2 scenario "Classifier table": under the
// default policy 10.0.0.1, ::1, fe80::1 and 100.64.0.1 are forbidden and
// 93.184.216.34 is allowed (DH-T-CONNECT-17).
func TestClassifierTable(t *testing.T) {
	var p guard.Policy
	for _, tc := range []struct {
		addr      string
		class     guard.Class
		forbidden bool
	}{
		{"10.0.0.1", guard.Private, true},
		{"::1", guard.Loopback, true},
		{"fe80::1", guard.LinkLocal, true},
		{"100.64.0.1", guard.Private, true},
		{"93.184.216.34", guard.Public, false},
	} {
		a := netip.MustParseAddr(tc.addr)
		if got := guard.Classify(a); got != tc.class {
			t.Errorf("Classify(%s) = %s, want %s", tc.addr, got, tc.class)
		}
		err := p.Check(a)
		if tc.forbidden != (err != nil) {
			t.Errorf("Check(%s) = %v, want forbidden %v", tc.addr, err, tc.forbidden)
		}
		if err != nil && herr.Kind(err) != guard.ReasonForbiddenAddress {
			t.Errorf("Check(%s) reason %q, want %q", tc.addr, herr.Kind(err), guard.ReasonForbiddenAddress)
		}
	}
}

// Mapped and embedded forms are judged as the IPv4 address they carry, and the
// metadata list wins over every other class.
func TestClassifyMappedFormsAndMetadata(t *testing.T) {
	for addr, want := range map[string]guard.Class{
		"::ffff:10.0.0.1":        guard.Private,
		"::ffff:127.0.0.1":       guard.Loopback,
		"64:ff9b::a9fe:a9fe":     guard.Metadata, // NAT64 of 169.254.169.254
		"::169.254.169.254":      guard.Metadata, // IPv4-compatible
		"::ffff:169.254.169.254": guard.Metadata,
		"169.254.169.254":        guard.Metadata,
		"168.63.129.16":          guard.Metadata,
		"fd00:ec2::254":          guard.Metadata,
		"169.254.1.1":            guard.LinkLocal,
		"fe80::1%eth0":           guard.LinkLocal,
		"fc00::1":                guard.Private,
		"192.168.1.1":            guard.Private,
		"0.0.0.0":                guard.Unspecified,
		"0.1.2.3":                guard.Unspecified,
		"::":                     guard.Unspecified,
		"224.0.0.1":              guard.LinkLocal, // link-local multicast
		"239.1.2.3":              guard.Multicast,
		"2606:2800:220:1::248":   guard.Public,
		"::ffff:93.184.216.34":   guard.Public,
	} {
		if got := guard.Classify(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Classify(%s) = %s, want %s", addr, got, want)
		}
	}
	if got := guard.Classify(netip.Addr{}); got != guard.Invalid {
		t.Errorf("Classify(zero) = %s", got)
	}
}

// Allowing loopback, private ranges or an operator range lifts only those
// refusals: metadata and link-local stay forbidden.
func TestPolicyAllowancesNeverReachMetadata(t *testing.T) {
	p := guard.Policy{AllowLoopback: true, AllowPrivate: true,
		Allow: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}}
	for _, a := range []string{"127.0.0.1", "::1", "10.1.2.3", "100.64.0.1", "fd12::1"} {
		if err := p.Check(netip.MustParseAddr(a)); err != nil {
			t.Errorf("allowed policy refused %s: %v", a, err)
		}
	}
	for _, a := range []string{"169.254.169.254", "168.63.129.16", "fe80::1", "169.254.7.7", "0.0.0.0", "224.0.0.1"} {
		if err := p.Check(netip.MustParseAddr(a)); herr.Kind(err) != guard.ReasonForbiddenAddress {
			t.Errorf("allowed policy let %s through: %v", a, err)
		}
	}
	exempt := guard.Policy{Allow: []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")}}
	if err := exempt.Check(netip.MustParseAddr("10.9.1.1")); err != nil {
		t.Errorf("an exempted range was refused: %v", err)
	}
	if err := exempt.Check(netip.MustParseAddr("10.8.1.1")); err == nil {
		t.Error("a range outside the exemption was allowed")
	}
	g := guard.Policy{}.Guard()
	if err := g(netip.MustParseAddrPort("[::ffff:10.0.0.1]:80")); herr.Kind(err) != guard.ReasonForbiddenAddress {
		t.Errorf("the egress guard let a mapped private address through: %v", err)
	}
	if err := g(netip.MustParseAddrPort("93.184.216.34:443")); err != nil {
		t.Errorf("the egress guard refused a public address: %v", err)
	}
}

func TestCheckURLRules(t *testing.T) {
	if _, err := guard.CheckURL("https://example.com/a?b=c"); err != nil {
		t.Fatalf("a plain https URL was refused: %v", err)
	}
	for _, raw := range []string{
		"ftp://example.com/", "file:///etc/passwd", "javascript:alert(1)", "https:///nohost",
		"https://user:pw@example.com/", "https://example.com/" + strings.Repeat("a", guard.MaxURLLength), "%zz",
	} {
		if _, err := guard.CheckURL(raw); herr.Kind(err) != guard.ReasonInvalidURL {
			t.Errorf("CheckURL(%.40q) = %v, want %s", raw, err, guard.ReasonInvalidURL)
		}
	}
}

// A name is checked by every address it resolves to.
func TestCheckHostResolvesNames(t *testing.T) {
	rec := egresstest.New(t)
	rec.Host("public.test", "93.184.216.34")
	rec.Host("sneaky.test", "93.184.216.34", "169.254.169.254")
	var p guard.Policy
	ctx := context.Background()
	if err := p.CheckHost(ctx, rec.Resolver(), mustURL(t, "https://public.test/")); err != nil {
		t.Errorf("a public name was refused: %v", err)
	}
	err := p.CheckHost(ctx, rec.Resolver(), mustURL(t, "https://sneaky.test/"))
	if herr.Kind(err) != guard.ReasonForbiddenAddress || !strings.Contains(err.Error(), "metadata") {
		t.Errorf("a name with a metadata answer was not refused as metadata: %v", err)
	}
	if err := p.CheckHost(ctx, nil, mustURL(t, "http://[fe80::1]/")); herr.Kind(err) != guard.ReasonForbiddenAddress {
		t.Errorf("a link-local literal was not refused: %v", err)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
