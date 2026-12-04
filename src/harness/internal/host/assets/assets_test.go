package assets_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	uiassets "github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/vendor"
)

var files = fstest.MapFS{
	"app.css":               {Data: []byte("body{}")},
	"app.3f2a9c1b.js":       {Data: []byte("let x")},
	"0123456789abcdef-x.js": {Data: []byte("let y")},
	"img/logo.svg":          {Data: []byte("<svg/>")},
	"blob.unknownext":       {Data: []byte("??")},
}

// table is a host.web table holding only the assets route over files.
func table(t *testing.T) *web.Routes {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	routes := web.New(web.Config{}, web.Options{})
	f, err := r.Apply("assets", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, assets.Route(files, "b1"))
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	t.Cleanup(f.Dispose)
	return routes
}

func serve(routes *web.Routes, method, target string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/assets"+target, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

//dsh:test DH-T-HOST-6
func TestServesFilesWithTypesAndCaching(t *testing.T) {
	routes := table(t)
	serve := func(method, target string, header http.Header) *httptest.ResponseRecorder {
		return serve(routes, method, target, header)
	}
	rec := serve("GET", "/app.css", nil)
	h := rec.Header()
	if rec.Code != 200 || rec.Body.String() != "body{}" || h.Get("Content-Type") != "text/css; charset=utf-8" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-cache" || h.Get("ETag") != `"b1"` {
		t.Errorf("GET /app.css = %d %q %v", rec.Code, rec.Body.String(), h)
	}
	if rec := serve("GET", "/app.css", http.Header{"If-None-Match": {`"b1"`}}); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("matching If-None-Match = %d with %d bytes, want 304 and none", rec.Code, rec.Body.Len())
	}
	if rec := serve("GET", "/app.3f2a9c1b.js", nil); rec.Code != 200 || rec.Header().Get("Cache-Control") != assets.Immutable || rec.Header().Get("ETag") != "" {
		t.Errorf("hashed file = %d %v, want immutable with no build ETag", rec.Code, rec.Header())
	}
	if rec := serve("GET", "/0123456789abcdef-x.js", nil); rec.Code != 200 || rec.Header().Get("Cache-Control") != assets.Immutable {
		t.Errorf("hash-prefixed file = %d %v, want immutable", rec.Code, rec.Header())
	}
	if rec := serve("HEAD", "/img/logo.svg", nil); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" {
		t.Errorf("HEAD /img/logo.svg = %d %v", rec.Code, rec.Header())
	}
	if rec := serve("GET", "/blob.unknownext", nil); rec.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("unknown extension type %q", rec.Header().Get("Content-Type"))
	}
	if rec := serve("GET", "/app.css", http.Header{"Range": {"bytes=1-2"}}); rec.Code != http.StatusPartialContent || rec.Body.String() != "od" {
		t.Errorf("satisfiable range = %d %q, want 206 \"od\"", rec.Code, rec.Body.String())
	}
}

// A range past the end of an asset, or an If-Match it does not satisfy, is a
// Problem: problem+json for a JSON client, a notice for htmx.
//
//dsh:test DH-T-HOST-6
func TestAssetRefusalsAreProblems(t *testing.T) {
	routes := table(t)
	for _, c := range []struct {
		header http.Header
		status int
	}{
		{http.Header{"Range": {"bytes=100-200"}}, http.StatusRequestedRangeNotSatisfiable},
		{http.Header{"If-Match": {`"b0"`}}, http.StatusPreconditionFailed},
	} {
		js := c.header.Clone()
		js.Set("Accept", "application/json")
		rec := serve(routes, "GET", "/app.css", js)
		var p web.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != c.status ||
			rec.Header().Get("Content-Type") != web.MediaProblem || p.Status != c.status ||
			p.RequestID == "" || p.RequestID != rec.Header().Get(web.HeaderRequestID) {
			t.Errorf("%v json = %d %v %q (%v)", c.header, rec.Code, rec.Header(), rec.Body.String(), err)
		}
		hx := c.header.Clone()
		hx.Set("HX-Request", "true")
		rec = serve(routes, "GET", "/app.css", hx)
		if rec.Code != c.status || rec.Header().Get("HX-Retarget") != web.Notices || !strings.Contains(rec.Body.String(), "notice-error") {
			t.Errorf("%v htmx = %d %v %q", c.header, rec.Code, rec.Header(), rec.Body.String())
		}
	}
}

//dsh:test DH-T-HOST-6
func TestNeverServesOutsideOneFile(t *testing.T) {
	routes := table(t)
	for _, c := range []struct {
		method, target string
		want           int
	}{
		{"GET", "/../app.css", 404},
		{"GET", "/img/../app.css", 404},
		{"GET", "/img%2flogo.svg", 404},
		{"GET", "/img%5clogo.svg", 404},
		{"GET", "/img", 404},
		{"GET", "/img/", 404},
		{"GET", "/", 404},
		{"GET", "/missing.css", 404},
		{"POST", "/app.css", 405},
		{"PUT", "/app.css", 405},
	} {
		rec := serve(routes, c.method, c.target, nil)
		if rec.Code != c.want || strings.Contains(rec.Body.String(), "body{}") || strings.Contains(rec.Body.String(), "<svg/>") {
			t.Errorf("%s %s = %d %q, want %d and no file bytes", c.method, c.target, rec.Code, rec.Body.String(), c.want)
		}
	}
}

// host.assets registers the embedded files at /assets/ as a public route of the
// host.web table: they load through the listener with no authenticator in the
// tree, with the security headers host/web writes.
func TestComponentMountsEmbeddedFiles(t *testing.T) {
	r := cordis.New()
	r.Loggers().ClearExporters()
	r.Loggers().AddExporter(&cordis.MemoryExporter{})
	for _, use := range []struct {
		c   *cordis.Component
		cfg any
	}{{listen.Component, listen.Config{Port: new(uint16(0))}}, {access.Component, cordis.None{}}, {web.Component, web.Config{}}, {assets.Component, cordis.None{}}} {
		f, err := r.Use(use.c, use.cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Dispose)
		if err := f.Wait(); err != nil {
			t.Fatalf("%s: %v", use.c.Name(), err)
		}
	}
	var origin string
	f, err := r.Apply("origin", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err == nil {
			origin = l.Origin()
		}
		return err
	}, listen.Key.Name())
	if err != nil || f.Wait() != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	c := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	t.Cleanup(c.CloseIdleConnections)
	resp, err := c.Get(origin + "/assets/favicon.svg")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/svg+xml" || !strings.Contains(string(b), "<svg") ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
		t.Errorf("GET /assets/favicon.svg = %d %v", resp.StatusCode, resp.Header)
	}
	for _, p := range []string{uiassets.HTMX, uiassets.Stream} {
		resp, err := c.Get(origin + uiassets.URL(p))
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		typ := resp.Header.Get("Content-Type")
		if err != nil || resp.StatusCode != 200 || !strings.Contains(typ, "javascript") || resp.Header.Get("Cache-Control") != assets.Immutable {
			t.Errorf("GET %s = %d %v (%v)", uiassets.URL(p), resp.StatusCode, resp.Header, err)
		}
		for _, r := range uiassets.Manifest() {
			if r.Path == p && r.Hash != uiassets.Sum(b) {
				t.Errorf("GET %s served bytes that differ from its manifest row", uiassets.URL(p))
			}
		}
	}
	for _, r := range vendor.Manifest() {
		if r.Specifier == "" {
			continue
		}
		resp, err := c.Get(origin + vendor.URL(r.Path))
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/javascript; charset=utf-8" ||
			resp.Header.Get("Cache-Control") != assets.Immutable || uiassets.Sum(b) != r.Hash {
			t.Errorf("GET %s = %d %v (%v)", vendor.URL(r.Path), resp.StatusCode, resp.Header, err)
		}
	}
	if resp, err := c.Get(origin + "/assets/" + uiassets.Stream); err != nil || resp.StatusCode != 404 {
		t.Errorf("ui/assets file served under its bare name: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
}
