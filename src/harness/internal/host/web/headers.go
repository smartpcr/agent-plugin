package web

import (
	"net/http"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The security headers host/web alone writes (architecture.md §3.4 rule 3, §5.2).
// archtest rule 3 refuses these names anywhere else.
const (
	HeaderCSP                = "Content-Security-Policy"
	HeaderContentTypeOptions = "X-Content-Type-Options"
	HeaderReferrerPolicy     = "Referrer-Policy"
	HeaderOpenerPolicy       = "Cross-Origin-Opener-Policy"
	HeaderResourcePolicy     = "Cross-Origin-Resource-Policy"
	HeaderPermissionsPolicy  = "Permissions-Policy"
)

// SecurityHeaders are the six names, in the order they are written.
var SecurityHeaders = []string{HeaderCSP, HeaderContentTypeOptions, HeaderReferrerPolicy,
	HeaderOpenerPolicy, HeaderResourcePolicy, HeaderPermissionsPolicy}

// permissionsPolicy denies every powerful feature to the UI and its frames.
const permissionsPolicy = "accelerometer=(), autoplay=(), camera=(), display-capture=(), " +
	"encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), hid=(), " +
	"magnetometer=(), microphone=(), midi=(), payment=(), publickey-credentials-get=(), " +
	"screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=()"

// downloadPolicy is the policy of a Download or Bytes answer: the document can run
// nothing and load nothing, even if a browser renders it.
const downloadPolicy = "sandbox; default-src 'none'"

// composePolicy is the page policy of a table generation and the import map drawn
// with it, both from scripts (F-5, M3-C-3): ui.BasePolicy with script-src joined
// by the integrity hash of every registered script and, when any module is
// registered, of the import map naming them. One source, composed at the swap,
// never per response, so a page's import map and its CSP cannot disagree.
func composePolicy(scripts []*script) (string, ui.ImportMap) {
	imports, integrity := map[string]string{}, map[string]string{}
	var hashes []string
	for _, s := range scripts {
		hashes = append(hashes, "'"+s.Integrity+"'")
		if s.Specifier != "" {
			imports[s.Specifier] = s.URL
			integrity[s.URL] = s.Integrity
		}
	}
	m := ui.NewImportMap(imports, integrity)
	if !m.Empty() {
		hashes = append(hashes, "'"+m.Hash()+"'")
	}
	if len(hashes) == 0 {
		return ui.BasePolicy, ui.ImportMap{}
	}
	slices.Sort(hashes)
	hashes = slices.Compact(hashes)
	directives := strings.Split(ui.BasePolicy, "; ")
	for i, d := range directives {
		if strings.HasPrefix(d, "script-src ") {
			directives[i] = d + " " + strings.Join(hashes, " ")
		}
	}
	return strings.Join(directives, "; "), m
}

// framePolicy is a Frame route's policy: the page policy with the route's additions
// joined into their directives and frame-ancestors 'self', so only the UI frames it.
func framePolicy(page string, add FramePolicy) string {
	directives := strings.Split(page, "; ")
	for _, a := range add {
		name, value, _ := strings.Cut(a, " ")
		i := slices.IndexFunc(directives, func(d string) bool { return strings.HasPrefix(d, name+" ") })
		if i < 0 {
			directives = append(directives, a)
			continue
		}
		directives[i] += " " + value
	}
	for i, d := range directives {
		if strings.HasPrefix(d, "frame-ancestors ") {
			directives[i] = "frame-ancestors 'self'"
		}
	}
	return strings.Join(directives, "; ")
}

// The Referrer-Policy values. A page sends its origin only to itself, so a form
// that works without script posts with its Origin rather than Origin: null; the
// launch exchange, whose URL holds the token, sends no referrer at all.
const (
	referrerPage     = "same-origin"
	referrerExchange = "no-referrer"
)

// setSecurityHeaders writes the six security headers with policy as the CSP,
// referrer as the Referrer-Policy and permissions (permissionsPolicy with the
// allowances held, Routes.AllowFeature) as the Permissions-Policy.
func setSecurityHeaders(h http.Header, policy, referrer, permissions string) {
	h.Set(HeaderCSP, policy)
	h.Set(HeaderContentTypeOptions, "nosniff")
	h.Set(HeaderReferrerPolicy, referrer)
	h.Set(HeaderOpenerPolicy, "same-origin")
	h.Set(HeaderResourcePolicy, "same-origin")
	h.Set(HeaderPermissionsPolicy, permissions)
}
