package web

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The cookies a browser may send for its view (DH-ADR-GOUISTACK-8): a language,
// which gives way to the principal's stored one (Language), the theme, and the
// time zone the first-party script stores.
const (
	CookieLang  = "lang"
	CookieTheme = "theme"
	CookieZone  = "zone"
)

// Themes are the values a theme preference may take.
var Themes = []string{"light", "dark", "system"}

// EnvOf is the view environment req carries on its own, without the principal,
// its stored language and the form token, which admission adds (Request.Env).
func EnvOf(req *http.Request) ui.Req { return envOf(req, resolveLang(req)) }

// envOf is the view environment of req in lang, with the rest resolved from req:
// direction, zone, theme, tab, platform, the side tab the URL selects (side=) and whether it is a fragment
// request.
// The principal and form token come from admission (Request.Env).
func envOf(req *http.Request, lang string) ui.Req {
	return ui.Req{Lang: lang, Dir: ui.DirOf(lang), Zone: resolveZone(req), Theme: resolveTheme(req),
		Tab: tabOf(req), Platform: platformOf(req), Partial: isHTMX(req),
		Side: req.URL.Query().Get("side"), Side2: req.URL.Query().Get("side2")}
}

// cookieValue is the value of req's cookie name; "" without one.
func cookieValue(req *http.Request, name string) string {
	c, err := req.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// Language reads the language who stored; "" when who stored none.
type Language func(ctx context.Context, who access.Principal) string

// SetLanguage installs the read of stored languages; nil removes it.
func (r *Routes) SetLanguage(f Language) {
	if f == nil {
		r.language.Store(nil)
		return
	}
	r.language.Store(&f)
}

// langOf is the language of req from peer: what its principal stored, else what
// req carries. A stored tag the catalogue does not offer counts as none, and
// nothing is read without an admitted principal (access.Admitted).
func langOf(req *http.Request, peer listen.Peer, stored *Language) string {
	if stored != nil && peer != nil && !peer.Principal().RoleOnly() {
		if l := (*stored)(req.Context(), peer.Principal()); slices.Contains(ui.Offered(), l) {
			return l
		}
	}
	return resolveLang(req)
}

// resolveLang is the language req carries on its own: the lang cookie, else the
// best match of Accept-Language, else English.
func resolveLang(req *http.Request) string {
	if l := cookieValue(req, CookieLang); slices.Contains(ui.Offered(), l) {
		return l
	}
	if l, ok := matchLang(req.Header.Get("Accept-Language")); ok {
		return l
	}
	return ui.DefaultLang
}

// matchLang is the offered language of the highest-weighted range of an
// Accept-Language value, by primary subtag ("zh-CN" is zh); among equal weights
// the first listed wins, and "*" is English. A range weighted 0 is refused.
func matchLang(header string) (string, bool) {
	offered := ui.Offered()
	best, bestQ := "", 0.0
	for _, part := range strings.Split(header, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				continue
			}
			q = f
		}
		if q <= bestQ {
			continue
		}
		primary, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
		if primary == "*" {
			primary = ui.DefaultLang
		}
		if slices.Contains(offered, primary) {
			best, bestQ = primary, q
		}
	}
	return best, best != ""
}

// resolveTheme is the theme cookie when it names a theme, else "system".
func resolveTheme(req *http.Request) string {
	if t := cookieValue(req, CookieTheme); slices.Contains(Themes, t) {
		return t
	}
	return ui.DefaultTheme
}

// resolveZone is the zone cookie when it is an IANA zone this host knows, else
// UTC.
func resolveZone(req *http.Request) string {
	z := cookieValue(req, CookieZone)
	if z == "" || z == "Local" {
		return ui.DefaultZone
	}
	if !zoneKnown(z) {
		return ui.DefaultZone
	}
	return z
}

// zoneCacheMax bounds the zone verdict cache: the cookie is client-chosen, so
// beyond this many distinct names a verdict is computed but not kept. The IANA
// database has about 600 names, so every real zone fits.
const zoneCacheMax = 1024

var (
	// loadLocation is time.LoadLocation; tests replace it to count loads.
	loadLocation = time.LoadLocation

	zoneMu    sync.RWMutex
	zoneCache = map[string]bool{}
)

// zoneKnown reports whether z loads as a zone on this host, loading each name
// at most once while the cache has room: LoadLocation reads the zoneinfo
// source on every call.
func zoneKnown(z string) bool {
	zoneMu.RLock()
	ok, hit := zoneCache[z]
	zoneMu.RUnlock()
	if hit {
		return ok
	}
	zoneMu.Lock()
	defer zoneMu.Unlock()
	if ok, hit := zoneCache[z]; hit {
		return ok
	}
	_, err := loadLocation(z)
	ok = err == nil
	if len(zoneCache) < zoneCacheMax {
		zoneCache[z] = ok
	}
	return ok
}

// platformOf is "windows", "macos" or "linux" from the Sec-CH-UA-Platform hint,
// else the User-Agent; "" when neither names one.
func platformOf(req *http.Request) string {
	switch strings.ToLower(strings.Trim(req.Header.Get("Sec-CH-UA-Platform"), `" `)) {
	case "windows":
		return "windows"
	case "macos":
		return "macos"
	case "linux", "chrome os", "chromeos":
		return "linux"
	}
	ua := req.Header.Get("User-Agent")
	switch {
	case strings.Contains(ua, "Windows"):
		return "windows"
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"):
		return ""
	case strings.Contains(ua, "Macintosh"), strings.Contains(ua, "Mac OS X"):
		return "macos"
	case strings.Contains(ua, "Linux"), strings.Contains(ua, "X11"), strings.Contains(ua, "CrOS"):
		return "linux"
	}
	return ""
}

// tabOf is the tab req names: the tab header, else the tab= query.
func tabOf(req *http.Request) string {
	if id := req.Header.Get(HeaderTab); id != "" {
		return id
	}
	return req.URL.Query().Get("tab")
}
