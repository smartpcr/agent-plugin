// Package assets is host.assets: the files pages reference, embedded in the binary
// and served under /assets/ (DH-D-HOST-1, docs/harness/libs/serve-static.md).
//
// Only GET and HEAD are answered. A path with a dot segment, an encoded or
// backslash separator, a directory and a miss are 404 and never return file bytes.
// The content type comes from the harness table (internal/util/mediatype); host/web
// adds nosniff and the other security headers. The ui/assets tree (C68) and the ui/vendor libraries are served beside the host's own files under
// /assets/<hash>-<name>. A file whose name carries its content hash ("app.3f2a9c1b.js", "<hash>-htmx.min.js") is
// immutable with a long cache lifetime; any other gets the build hash as its ETag
// and no-cache, so a matching If-None-Match is 304.
package assets

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	uiassets "github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/vendor"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/mediatype"
)

// Name is the component's catalogue name.
const Name = "host.assets"

// Prefix is the mount's prefix.
const Prefix = "/assets/"

//go:embed files
var embedded embed.FS

// Files is the embedded file system, rooted at its files directory.
func Files() fs.FS {
	sub, err := fs.Sub(embedded, "files")
	if err != nil {
		panic("assets: embedded files: " + err.Error())
	}
	return sub
}

// hashedName matches the bundler's naming convention: a dot, 8 to 64 lowercase
// hex digits and a dot before the extension ("app.3f2a9c1b.js").
var hashedName = regexp.MustCompile(`^[^/]+\.([0-9a-f]{8,64})\.[a-z0-9]+$`)

// prefixedName matches ui/assets' served names: 16 to 64 lowercase hex digits
// and a dash before the file's own name ("cd460a9dea440392-htmx.min.js").
var prefixedName = regexp.MustCompile(`^[0-9a-f]{16,64}-[^/]+$`)

// hashed reports whether a base name carries a content hash. A run of decimal
// digits alone is a date or version stamp ("report.20240101.json"), not a hash:
// such a file may be edited in place, so it must not be cached as immutable. A
// real hash without a letter is merely served as no-cache, which is still correct.
func hashed(base string) bool {
	if prefixedName.MatchString(base) {
		return true
	}
	m := hashedName.FindStringSubmatch(base)
	return m != nil && strings.ContainsAny(m[1], "abcdef")
}

// Tree is the file system the mount serves: the host's own files and, beside
// them, the ui/assets tree and the ui/vendor libraries under their served names.
func Tree() fs.FS { return union{Files(), uiassets.Served(), vendor.Served()} }

// union opens a name in the first file system that has it.
type union []fs.FS

func (u union) Open(name string) (fs.File, error) {
	for _, f := range u {
		if file, err := f.Open(name); err == nil {
			return file, nil
		}
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// Immutable is the Cache-Control of a content-hashed file.
const Immutable = "public, max-age=31536000, immutable"

// BuildHash is a hash over every file of fsys, names and bytes: the ETag of the
// files that carry no hash of their own. It changes exactly when the files do.
func BuildHash(fsys fs.FS) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%s\x00", p, b)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// RouteName is the route's name in the host.web table.
const RouteName = "assets.file"

// Route is the /assets/ route: a public Download subtree over fsys, so a page's
// files load before and without a credential, never compressed on the fly
// (DH-T-HOST-7). host/web writes its security headers.
func Route(fsys fs.FS, build string) web.Route {
	public, err := access.Public(access.ClassAnonymous, "a page's files load before sign-in")
	if err != nil {
		panic("assets: " + err.Error())
	}
	return web.Route{Name: RouteName, Method: http.MethodGet, Pattern: Prefix, Access: public, Kind: web.Download,
		Handle: handle(fsys, build)}
}

// handle serves fsys; the file is the request path below Prefix.
func handle(fsys fs.FS, build string) func(*web.Request) web.Response {
	etag := `"` + build + `"`
	return func(rq *web.Request) web.Response {
		name, ok := fileName(rq.URL())
		if !ok {
			return &web.Problem{Status: http.StatusNotFound}
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			// A directory fails ReadFile as well, so it is a miss.
			return &web.Problem{Status: http.StatusNotFound}
		}
		cache := []web.BytesOption{web.CacheControl("no-cache"), web.ETag(etag)}
		if hashed(path.Base(name)) {
			cache = []web.BytesOption{web.CacheControl(Immutable)}
		}
		return web.Bytes(contentType(name), bytes.NewReader(b), cache...)
	}
}

// fileName returns the fs.FS name a request URL asks for below Prefix, or false
// for a path that could name something other than one file under the root.
func fileName(u url.URL) (string, bool) {
	raw := strings.ToLower(u.RawPath)
	if strings.Contains(raw, "%2f") || strings.Contains(raw, "%5c") || strings.Contains(u.Path, `\`) {
		return "", false
	}
	name, ok := strings.CutPrefix(u.Path, Prefix)
	if !ok || name == "" || !fs.ValidPath(name) {
		return "", false
	}
	return name, true
}

func contentType(name string) string {
	typ, ok := mediatype.ByPath(name)
	if !ok {
		return mediatype.Unknown
	}
	if strings.HasPrefix(typ, "text/") || typ == "application/javascript" || typ == "application/json" {
		return typ + "; charset=utf-8"
	}
	return typ
}

// Component is host.assets: it registers Route over the embedded files in the
// host.web table.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := uiassets.Check(); err != nil {
		return err
	}
	if err := vendor.Check(); err != nil {
		return err
	}
	build, err := BuildHash(Files())
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route(Tree(), build))
	return err
}, cordis.WithInject(web.Key.Name()))
