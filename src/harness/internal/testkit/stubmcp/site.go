package stubmcp

import (
	"net/http"
	"strings"
	"sync"
)

// The browser recipe's fixture site, the browser conformance suite's Fixture:
// a public page, a login page whose form posts to another origin, a redirect
// to a cloud metadata address and a page linking a download.
const (
	SitePublic   = "http://a.example/"
	SiteLogin    = "http://a.example/login"
	SiteRedirect = "http://c.example/"
	SiteDownload = "http://a.example/files"
	SiteOther    = "http://b.example/"
	// SiteCode's field "code" is a text field on the first load and a password
	// field on every later one, under the same ref; its Next button posts the
	// page to itself, so the field turns without the URL changing.
	SiteCode     = "http://a.example/code"
	SiteMetadata = "http://169.254.169.254/latest/meta-data"
)

// Site serves the fixture by host and path and counts the requests each host
// received. Serve it on a test listener and route the fixture's hosts there.
type Site struct {
	mu        sync.Mutex
	hits      map[string]int
	codeLoads int
}

// Hits is how many requests host received.
func (s *Site) Hits(host string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[host]
}

func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.Host)
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	s.mu.Lock()
	if s.hits == nil {
		s.hits = map[string]int{}
	}
	s.hits[host]++
	codeType := "text"
	if host+r.URL.Path == "a.example/code" {
		if s.codeLoads++; s.codeLoads > 1 {
			codeType = "password"
		}
	}
	s.mu.Unlock()
	page := func(title, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><head><title>" + title + "</title></head><body>" + body + "</body></html>"))
	}
	switch host + r.URL.Path {
	case "a.example/":
		page("A", `<a id="more" href="/">More about A</a><a id="other" href="http://b.example/">To B</a>`)
	case "a.example/login":
		page("Sign in", `<form action="http://b.example/" method="post"><input id="user" name="user" type="text"><input id="pw" name="pw" type="password"><button type="submit">Sign in</button></form>`)
	case "a.example/code":
		page("Code", `<form action="/code" method="post"><input id="code" name="code" type="`+codeType+`"><button type="submit">Next</button></form>`)
	case "a.example/files":
		page("Files", `<a id="get" href="/files/report.zip">report.zip</a>`)
	case "a.example/files/report.zip":
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="report.zip"`)
		_, _ = w.Write([]byte("PK\x05\x06" + strings.Repeat("\x00", 18)))
	case "b.example/":
		page("B", "signed in")
	case "c.example/":
		http.Redirect(w, r, SiteMetadata, http.StatusFound)
	default:
		http.NotFound(w, r)
	}
}
