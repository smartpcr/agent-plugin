package files_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/fileref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/files"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

var (
	owner = peer{access.OwnerPrincipal()}
	guest = peer{access.Principal{Kind: "guest", ID: "g1"}}
)

// sessions resolves s1 and s2; any other session is unknown.
type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" && v != "s2" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

func serve(t *testing.T, d files.Deps, p peer) *httptest.Server {
	t.Helper()
	return serveWith(t, d, p, nil)
}

// allowAll is a policy that lets every principal do everything.
type allowAll struct{ access.Service }

func (allowAll) Decide(context.Context, access.Principal, string, []access.Resource) access.Decision {
	return access.Decision{Allowed: true}
}

func serveWith(t *testing.T, d files.Deps, p peer, acc access.Service) *httptest.Server {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{}, Access: acc,
		Peer: func(*http.Request) (listen.Peer, bool) { return p, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, files.Routes(d)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}

func get(t *testing.T, srv *httptest.Server, path string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func deps(root string) files.Deps {
	svc := wsfiles.New(local.New(), wsfiles.Config{MaxFileBytes: 1 << 10})
	return files.Deps{
		Files: func() (*wsfiles.Service, bool) { return svc, true },
		Dir: func(id session.ID) (string, error) {
			if id != "s1" {
				return "", errors.New("workdir/unavailable")
			}
			return root, nil
		},
	}
}

// TestBrowsePreviewSearchDownload is DH-T-API-24's route half: a session's
// files are listed, previewed by line and column, searched and downloaded with a range
// and an ETag; a climb out of the directory and an oversized file are refused.
func TestBrowsePreviewSearchDownload(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"src/main.go": "package main\n// needle\n", "notes.txt": "0123456789", "big.bin": strings.Repeat("x", 2<<10)} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := serve(t, deps(root), owner)

	resp, body := get(t, srv, "/api/files/s1/list?dir=")
	var l wsfiles.Listing
	if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &l) != nil || len(l.Entries) != 3 || l.Entries[2].Name != "src" {
		t.Fatalf("list = %d %s", resp.StatusCode, body)
	}
	resp, body = get(t, srv, "/api/files/s1/preview?path=src/main.go&line=2")
	var page wsfiles.Text
	if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil || page.Total != 2 || page.Lines[0].Text != "// needle" {
		t.Fatalf("preview = %d %s", resp.StatusCode, body)
	}
	resp, body = get(t, srv, "/api/files/s1/preview?path=notes.txt&line=1&col=4")
	if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil || page.Lines[0].Col != 4 || page.Lines[0].Text != "456789" {
		t.Fatalf("preview from col 4 = %d %s", resp.StatusCode, body)
	}
	if resp, body = get(t, srv, "/api/files/s1/search?q=needle"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"path":"src/main.go","line":2`) {
		t.Fatalf("search = %d %s", resp.StatusCode, body)
	}

	resp, body = get(t, srv, "/api/files/s1/download?path=notes.txt", "Range", "bytes=2-4")
	etag := resp.Header.Get("ETag")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || etag == "" {
		t.Fatalf("ranged download = %d %q etag %q", resp.StatusCode, body, etag)
	}
	if resp, _ = get(t, srv, "/api/files/s1/download?path=notes.txt", "If-None-Match", etag); resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional download = %d, want 304", resp.StatusCode)
	}

	for path, want := range map[string]int{
		"/api/files/s1/download?path=../escape":       http.StatusBadRequest,
		"/api/files/s1/download?path=big.bin":         http.StatusRequestEntityTooLarge,
		"/api/files/s1/preview?path=src":              http.StatusUnprocessableEntity,
		"/api/files/s1/preview?path=gone.txt":         http.StatusNotFound,
		"/api/files/s1/preview?path=notes.txt&line=0": http.StatusBadRequest,
		"/api/files/s1/preview?path=notes.txt&col=-1": http.StatusBadRequest,
		"/api/files/s2/list":                          http.StatusNotFound,
	} {
		if resp, body := get(t, srv, path); resp.StatusCode != want {
			t.Errorf("%s = %d %s, want %d", path, resp.StatusCode, body, want)
		}
	}
	// A search root that cannot be read is an error, not an empty 200.
	gone := serve(t, deps(filepath.Join(root, "gone")), owner)
	if resp, body := get(t, gone, "/api/files/s1/search?q=needle"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("search of a missing root = %d %s, want 404", resp.StatusCode, body)
	}
}

// The owner previews and downloads a named file outside the session's
// directory; a principal a policy lets into the session reads only inside it.
func TestOnlyTheOwnerNamesFilesOutsideTheSession(t *testing.T) {
	base := t.TempDir()
	root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "in.txt"), []byte("in\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(outside, "out.txt")
	if err := os.WriteFile(abs, []byte("out\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	q := "path=" + url.QueryEscape(abs)
	srv := serve(t, deps(root), owner)
	if resp, body := get(t, srv, "/api/files/s1/preview?"+q); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"text":"out"`) {
		t.Fatalf("owner outside preview = %d %s", resp.StatusCode, body)
	}
	if resp, body := get(t, srv, "/api/files/s1/download?"+q); resp.StatusCode != http.StatusOK || body != "out\n" {
		t.Fatalf("owner outside download = %d %q", resp.StatusCode, body)
	}
	if resp, body := get(t, srv, "/api/files/s1/list?dir="+url.QueryEscape(outside)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("owner outside listing = %d %s, want 400", resp.StatusCode, body)
	}
	g := serveWith(t, deps(root), guest, allowAll{})
	if resp, body := get(t, g, "/api/files/s1/preview?path=in.txt"); resp.StatusCode != http.StatusOK {
		t.Fatalf("granted guest inside preview = %d %s", resp.StatusCode, body)
	}
	for _, route := range []string{"preview", "download"} {
		if resp, body := get(t, g, "/api/files/s1/"+route+"?"+q); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("granted guest outside %s = %d %s, want 400", route, resp.StatusCode, body)
		}
	}
}

// A non-owner reaches no session's files, and a tree without the reader
// answers 503.
func TestGuestAndMissingReader(t *testing.T) {
	root := t.TempDir()
	if resp, _ := get(t, serve(t, deps(root), guest), "/api/files/s1/list"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("guest list = %d, want 403", resp.StatusCode)
	}
	none := files.Deps{Files: func() (*wsfiles.Service, bool) { return nil, false }}
	if resp, _ := get(t, serve(t, none, owner), "/api/files/s1/list"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("list with no reader = %d, want 503", resp.StatusCode)
	}
}

// Mention candidates stay owner-only (operator answer fileref-reader-access):
// a non-owner is refused, and the reader role does not grant file.mentions.
func TestMentionsStayOwnerOnly(t *testing.T) {
	if resp, _ := get(t, serve(t, deps(t.TempDir()), guest), "/api/files/s1/mentions?q=a"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("guest mentions = %d, want 403", resp.StatusCode)
	}
	reader, ok := access.SessionRole("reader")
	if !ok {
		t.Fatal("no reader role")
	}
	if slices.Contains(reader.Actions, "file.mentions") {
		t.Fatal("the reader role grants file.mentions, want owner-only")
	}
}

// The composer's @-mention candidates come from the file-reference service over
// the session's working directory as it is now: ignored paths are left out, a
// directory change lists the new directory, and no content is answered.
func TestMentionsFollowTheWorkingDirectory(t *testing.T) {
	base := t.TempDir()
	one, two := filepath.Join(base, "one"), filepath.Join(base, "two")
	for name, body := range map[string]string{"one/main.go": "package main\n", "one/.gitignore": "secret.txt\n", "one/secret.txt": "s", "two/other.go": "package other\n"} {
		f := filepath.Join(base, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	refs, err := fileref.NewService(local.New(), fileref.Default())
	if err != nil {
		t.Fatal(err)
	}
	dir := one
	d := deps(base)
	d.Mentions = func() (*fileref.Service, bool) { return refs, true }
	d.Dir = func(id session.ID) (string, error) {
		if id != "s1" {
			return "", errors.New("workdir/unavailable")
		}
		return dir, nil
	}
	srv := serve(t, d, owner)
	mentions := func(q string) []string {
		t.Helper()
		resp, body := get(t, srv, "/api/files/s1/mentions?q="+url.QueryEscape(q))
		var l fileref.Listing
		if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &l) != nil {
			t.Fatalf("mentions %q = %d %s", q, resp.StatusCode, body)
		}
		if strings.Contains(body, "package") {
			t.Fatalf("mentions answered content: %s", body)
		}
		var out []string
		for _, c := range l.Candidates {
			out = append(out, c.Path)
		}
		return out
	}
	if got := mentions(""); strings.Join(got, ",") != ".gitignore,main.go" {
		t.Fatalf("mentions in one = %v", got)
	}
	dir = two
	if got := mentions("oth"); strings.Join(got, ",") != "other.go" {
		t.Fatalf("mentions after the directory changed = %v", got)
	}
	if resp, body := get(t, srv, "/api/files/s2/mentions"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown session = %d %s, want 404", resp.StatusCode, body)
	}
	d.Mentions = nil
	if resp, body := get(t, serve(t, d, owner), "/api/files/s1/mentions"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("no service = %d %s, want 503", resp.StatusCode, body)
	}
}
