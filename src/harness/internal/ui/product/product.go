// Package product is the web product's own checks (architecture.md C84,
// DH-D-WEBAPP-2): what only the assembled product can tell about the embedded
// ui/assets tree. C68 owns the tree, its manifest and the per-file hash check
// (assets.Check); Audit adds that every embedded file is referenced by a page or
// by the manifest, every file a page loads has a row, no asset names another
// origin or carries a source map, and the tree with its manifest stays inside
// MaxEmbeddedBytes.
package product

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/net/html"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

// MaxEmbeddedBytes is the embedded UI's byte budget (DH-ADR-WEBAPP-7): the sum
// of the uncompressed sizes of every regular file of the ui/assets tree, licence
// files included, and of its manifest (ManifestBytes), each measured as its own
// total (Measure). A measurement may lower it; raising it needs a recorded
// reason. The first measurement, at Stage 4.11, was 87,128 bytes of files and
// 1,695 of manifest, 88,823 in all.
const MaxEmbeddedBytes = 2 << 20

// ErrOverBudget is the failure of a tree whose size is over MaxEmbeddedBytes.
var ErrOverBudget = errors.New("ui/product: the embedded tree is over its byte budget")

// Size is the summed uncompressed size of every regular file of tree.
func Size(tree fs.FS) (int64, error) {
	var total int64
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// ManifestBytes is the size of the manifest rows as shipped data: their JSON
// encoding. The manifest is a Go value beside the tree, not a file of it, so
// Size does not see it; the budget counts it here.
func ManifestBytes(rows []assets.Row) (int64, error) {
	b, err := json.Marshal(rows)
	return int64(len(b)), err
}

// Totals are the embedded UI's two measured totals: the tree's files (Size)
// and its manifest (ManifestBytes), counted separately.
type Totals struct {
	Files    int64
	Manifest int64
}

// Total is the budgeted sum of the two totals.
func (t Totals) Total() int64 { return t.Files + t.Manifest }

// Measure is tree's and rows' Totals.
func Measure(tree fs.FS, rows []assets.Row) (Totals, error) {
	files, err := Size(tree)
	if err != nil {
		return Totals{}, fmt.Errorf("ui/product: size the embedded tree: %w", err)
	}
	m, err := ManifestBytes(rows)
	if err != nil {
		return Totals{}, fmt.Errorf("ui/product: size the manifest: %w", err)
	}
	return Totals{Files: files, Manifest: m}, nil
}

// NamespaceURIs are the XML namespace names a body may declare: SVG, XLink
// and XHTML. They are names the formats require, which no browser fetches, so
// an xmlns declaration of one is the only http:// a body may hold.
var NamespaceURIs = []string{"http://www.w3.org/2000/svg", "http://www.w3.org/1999/xlink", "http://www.w3.org/1999/xhtml"}

// namesExternalURL reports whether body holds https://, or an http:// other
// than the value of an XML namespace attribute (xmlns or xmlns:prefix) that is
// exactly one of NamespaceURIs. Only a body of an XML file (.svg, .xml,
// .xhtml) that tokenizes as XML can have namespace attributes; every other
// body, and every comment, text, processing instruction, directive and
// non-namespace attribute of an XML body, may hold no http:// at all.
//
// An XML body is always tokenized, never pre-screened on its raw bytes: the
// tokenizer decodes character references (https&#58;//...) in attributes and
// text, as browsers do, so a URL spelled only with references is still found.
// A body that stops tokenizing is judged on the tokens read so far and its raw
// bytes.
func namesExternalURL(p string, body []byte) bool {
	external := func(s string) bool { return strings.Contains(s, "http://") || strings.Contains(s, "https://") }
	switch path.Ext(p) {
	case ".svg", ".xml", ".xhtml":
	default:
		return external(string(body))
	}
	dec := xml.NewDecoder(bytes.NewReader(body))
	for {
		tok, err := dec.RawToken()
		if err == io.EOF {
			return false
		}
		if err != nil {
			return external(string(body))
		}
		switch t := tok.(type) {
		case xml.StartElement:
			for _, a := range t.Attr {
				ns := (a.Name.Space == "" && a.Name.Local == "xmlns") || (a.Name.Space == "xmlns" && a.Name.Local != "")
				if external(a.Value) && !(ns && slices.Contains(NamespaceURIs, a.Value)) {
					return true
				}
			}
		case xml.CharData:
			if external(string(t)) {
				return true
			}
		case xml.Comment:
			if external(string(t)) {
				return true
			}
		case xml.ProcInst:
			if external(string(t.Inst)) {
				return true
			}
		case xml.Directive:
			if external(string(t)) {
				return true
			}
		}
	}
}

// loadAttrs are the attributes whose value a browser, or the island loaders,
// fetch as a resource of the page, by element; "*" applies to every element.
// Navigation (a href, form action, hx-get, a framed island's data-frame route)
// opens a route, not a file, and is not a load.
var loadAttrs = map[string][]string{
	"script": {"src"}, "link": {"href"}, "img": {"src", "srcset"}, "source": {"src", "srcset"},
	"audio": {"src"}, "video": {"src", "poster"}, "track": {"src"}, "embed": {"src"}, "iframe": {"src"},
	"object": {"data"}, "input": {"src"}, "use": {"href", "xlink:href"}, "image": {"href", "xlink:href"},
	"*": {"data-module", "data-stylesheet"},
}

// Loads are the addresses page loads as resources, in document order: the
// load attributes of its elements and the addresses of its import maps. Text,
// comments and script bodies are not read, so an address that only appears
// there is not a load.
func Loads(page string) ([]string, error) {
	var out []string
	z := html.NewTokenizer(strings.NewReader(page))
	importMap := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return out, fmt.Errorf("ui/product: parse a page: %w", err)
			}
			return out, nil
		case html.TextToken:
			if !importMap {
				continue
			}
			importMap = false
			var m struct {
				Imports map[string]string            `json:"imports"`
				Scopes  map[string]map[string]string `json:"scopes"`
			}
			if err := json.Unmarshal(z.Text(), &m); err != nil {
				return out, fmt.Errorf("ui/product: an import map does not parse: %w", err)
			}
			for _, k := range slices.Sorted(maps.Keys(m.Imports)) {
				out = append(out, m.Imports[k])
			}
			for _, s := range slices.Sorted(maps.Keys(m.Scopes)) {
				for _, k := range slices.Sorted(maps.Keys(m.Scopes[s])) {
					out = append(out, m.Scopes[s][k])
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			importMap = false
			want := append(slices.Clone(loadAttrs[tok.Data]), loadAttrs["*"]...)
			for _, a := range tok.Attr {
				name := a.Key
				if a.Namespace != "" {
					name = a.Namespace + ":" + a.Key
				}
				switch {
				case tok.Data == "script" && a.Key == "type" && a.Val == "importmap":
					importMap = true
				case !slices.Contains(want, name) || a.Val == "":
				case a.Key == "srcset":
					for _, c := range strings.Split(a.Val, ",") {
						if f := strings.Fields(c); len(f) > 0 {
							out = append(out, f[0])
						}
					}
				default:
					out = append(out, a.Val)
				}
			}
		default:
			importMap = false
		}
	}
}

// Audit checks the embedded tree against its manifest rows and the bodies of the
// pages drawn over it, and reports every failure at once:
//
//   - each file has exactly one row whose hash and size match its bytes and
//     which names a source, a version and a licence, and each row names a file;
//   - each address a page loads (Loads), without its fragment or query string, is a row's URL:
//     a page loads nothing from another origin, another local path, or under
//     Mount by a name no row has;
//   - each vendored file (a row whose source is not this project's) has a
//     licence file beside it whose row matches its embedded bytes and names
//     the same licence as the vendored row;
//   - each file is referenced by a page, by the icons of a web app manifest
//     (.webmanifest) a page links, or, as a licence, by the manifest;
//   - no file is a source map or names one, and no body contains https:// or
//     an http:// other than an XML file's xmlns or xmlns:prefix attribute
//     whose value is one of NamespaceURIs (namesExternalURL);
//   - Measure(tree, rows).Total(), the files' and the manifest's totals, is
//     at most MaxEmbeddedBytes (ErrOverBudget).
func Audit(tree fs.FS, rows []assets.Row, pages ...string) error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf("ui/product: "+format, args...)) }

	files := map[string][]byte{}
	var order []string
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			fail("%s is not a regular file", p)
			return nil
		}
		b, err := fs.ReadFile(tree, p)
		if err != nil {
			return err
		}
		files[p] = b
		order = append(order, p)
		return nil
	})
	if err != nil {
		return fmt.Errorf("ui/product: walk the embedded tree: %w", err)
	}

	count := map[string]int{}
	byURL := map[string]string{}
	for _, r := range rows {
		count[r.Path]++
		if count[r.Path] > 1 {
			continue
		}
		byURL[r.URL()] = r.Path
		b, ok := files[r.Path]
		switch {
		case !ok:
			fail("manifest row %s names no embedded file", r.Path)
		case r.Hash != assets.Sum(b) || r.Bytes != int64(len(b)):
			fail("%s differs from its manifest row: hash %s, %d bytes", r.Path, assets.Sum(b), len(b))
		}
		if r.Source == "" || r.Version == "" || r.Licence == "" {
			fail("%s's manifest row has no source, version or licence", r.Path)
		}
	}

	referenced := map[string]bool{}
	for i, page := range pages {
		loads, err := Loads(page)
		if err != nil {
			fail("page %d: %v", i, err)
		}
		for _, u := range loads {
			key, _, _ := strings.Cut(u, "#")
			key, _, _ = strings.Cut(key, "?")
			p, ok := byURL[key]
			if !ok {
				fail("a page loads %s, which no manifest row names", u)
				continue
			}
			referenced[p] = true
		}
	}
	// A web app manifest a page links loads its icons, by addresses relative to
	// its own.
	for _, r := range rows {
		if !referenced[r.Path] || path.Ext(r.Path) != ".webmanifest" {
			continue
		}
		var m struct {
			Icons []struct {
				Src string `json:"src"`
			} `json:"icons"`
		}
		if err := json.Unmarshal(files[r.Path], &m); err != nil {
			fail("web app manifest %s does not parse: %v", r.Path, err)
			continue
		}
		for _, icon := range m.Icons {
			if p, ok := byURL[path.Join(path.Dir(r.URL()), icon.Src)]; ok {
				referenced[p] = true
			} else {
				fail("web app manifest %s loads %s, which no manifest row names", r.Path, icon.Src)
			}
		}
	}
	for _, r := range rows {
		if firstParty(r) || isLicence(r.Path) {
			continue
		}
		i := slices.IndexFunc(rows, func(l assets.Row) bool { return isLicence(l.Path) && path.Dir(l.Path) == path.Dir(r.Path) })
		if i < 0 {
			fail("vendored %s has no licence file beside it", r.Path)
			continue
		}
		l := rows[i]
		if b, ok := files[l.Path]; !ok || l.Hash != assets.Sum(b) || l.Bytes != int64(len(b)) {
			fail("vendored %s's licence file %s does not match its manifest row", r.Path, l.Path)
			continue
		}
		if l.Licence != r.Licence {
			fail("vendored %s names licence %q but its licence file %s names %q", r.Path, r.Licence, l.Path, l.Licence)
			continue
		}
		referenced[l.Path] = true
	}

	for _, p := range order {
		b := files[p]
		switch n := count[p]; {
		case n == 0:
			fail("%s has no manifest row", p)
		case n > 1:
			fail("%s has %d manifest rows, want 1", p, n)
		}
		if !referenced[p] {
			fail("%s is embedded but no page or manifest row references it", p)
		}
		if strings.HasSuffix(p, ".map") || strings.Contains(string(b), "sourceMappingURL") {
			fail("%s is or names a source map", p)
		}
		if namesExternalURL(p, b) {
			fail("%s names an external URL", p)
		}
	}

	t, err := Measure(tree, rows)
	switch {
	case err != nil:
		errs = append(errs, err)
	case t.Total() > MaxEmbeddedBytes:
		errs = append(errs, fmt.Errorf("%w: files %d bytes, manifest %d bytes, %d in all, limit %d",
			ErrOverBudget, t.Files, t.Manifest, t.Total(), MaxEmbeddedBytes))
	}
	return errors.Join(errs...)
}

// firstParty reports whether r is this project's own file, whose licence is the
// project's, rather than a vendored one.
func firstParty(r assets.Row) bool { return r.Source == "dsh" || strings.HasPrefix(r.Source, "dsh:") }

// isLicence reports whether p is a licence file.
func isLicence(p string) bool { return strings.HasPrefix(strings.ToUpper(path.Base(p)), "LICENSE") }
