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

// composePolicy is the page policy of a table: ui.BasePolicy. Stage 3.4 joins one
// script-src hash per registered import map here, at the swap, never per response.
func composePolicy([]*entry) string { return ui.BasePolicy }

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

// setSecurityHeaders writes the six security headers with policy as the CSP.
func setSecurityHeaders(h http.Header, policy string) {
	h.Set(HeaderCSP, policy)
	h.Set(HeaderContentTypeOptions, "nosniff")
	h.Set(HeaderReferrerPolicy, "no-referrer")
	h.Set(HeaderOpenerPolicy, "same-origin")
	h.Set(HeaderResourcePolicy, "same-origin")
	h.Set(HeaderPermissionsPolicy, permissionsPolicy)
}
