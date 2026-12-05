package vendor_test

import (
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/vendor"
)

// Every vendored file exists, matches its SHA-256 and size and names a source,
// version and licence; no file under the tree lacks a row; the import map
// built from the manifest names every module exactly once, at its served URL
// with its integrity.
//
//dsh:test DH-T-LEXICAL-6
func TestManifestCoversTheTree(t *testing.T) {
	if err := vendor.Check(); err != nil {
		t.Fatal(err)
	}
	rows := map[string]int{}
	for _, r := range vendor.Manifest() {
		rows[r.Path]++
	}
	files := 0
	err := fs.WalkDir(vendor.Files(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		if base := path.Base(p); base == "package.json" || strings.HasSuffix(base, ".map") {
			t.Errorf("%s: the tree holds no package manifest or source map", p)
		}
		if rows[p] != 1 {
			t.Errorf("%s has %d manifest rows, want 1", p, rows[p])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files != len(rows) {
		t.Errorf("%d files, %d manifest rows: a row names no file", files, len(rows))
	}

	m := vendor.ImportMap()
	imports, integrity := m.Imports(), m.Integrity()
	mods := vendor.Modules()
	if len(imports) != len(mods) || len(mods) != 12 {
		t.Fatalf("import map names %d modules, %d registered, want 12", len(imports), len(mods))
	}
	for _, mod := range mods {
		if imports[mod.Specifier] != mod.URL || integrity[mod.URL] != mod.Integrity || !strings.HasPrefix(mod.Integrity, "sha384-") {
			t.Errorf("%s: map %q / %q, want %q / %q", mod.Specifier, imports[mod.Specifier], integrity[mod.URL], mod.URL, mod.Integrity)
		}
	}
}

// Each island registers its own family alone: the composer's Lexical modules
// and the terminal's xterm modules split Modules between them, in order.
func TestFamiliesSplitTheModules(t *testing.T) {
	lex, xt := vendor.Family(vendor.FamilyLexical), vendor.Family(vendor.FamilyXterm)
	if len(lex) != 10 || len(xt) != 2 {
		t.Fatalf("lexical %d, xterm %d modules, want 10 and 2", len(lex), len(xt))
	}
	if got, want := append(append([]vendor.Module(nil), lex...), xt...), vendor.Modules(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("families %v, modules %v", got, want)
	}
	for _, m := range xt {
		if !strings.HasPrefix(m.Specifier, "@xterm/") {
			t.Errorf("xterm family holds %s", m.Specifier)
		}
	}
	if len(vendor.Family("lex")) != 0 {
		t.Error("a family matches a path prefix that is not a whole segment")
	}
}

// staticImport matches an ES module's static import or re-export specifier
// in minified output: `from"x"`, `from "x"`, `import"x"`.
var staticImport = regexp.MustCompile(`(?:\bfrom|\bimport)\s*["']([^"']+)["']`)

// dynamicImport matches import( that is not a property access ("o.$import(").
var dynamicImport = regexp.MustCompile(`(?:^|[^.\w$])import\s*\(`)

// inertURLs are the http:// strings xterm.js 6.0.0 and its fit add-on carry
// that nothing fetches: a credit in a licence comment and the XHTML and SVG
// namespace names passed to createElementNS. Any other http:// fails.
var inertURLs = []string{"http://bellard.org/jslinux/", "http://www.w3.org/1999/xhtml", "http://www.w3.org/2000/svg"}

// Every bare specifier a vendored module imports resolves through the map to
// another vendored module, so the island loads the closure and nothing is
// fetched from a name the page cannot serve; and each file is an upstream
// production build: no dynamic code, no process.env switch, no remote URL.
func TestModulesFormAClosure(t *testing.T) {
	imports := vendor.ImportMap().Imports()
	seen := 0
	for _, r := range vendor.Manifest() {
		if r.Specifier == "" {
			continue
		}
		b, err := fs.ReadFile(vendor.Files(), r.Path)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, m := range staticImport.FindAllStringSubmatch(src, -1) {
			seen++
			if _, ok := imports[m[1]]; !ok {
				t.Errorf("%s imports %q, which no vendored module provides", r.Path, m[1])
			}
		}
		for _, inert := range inertURLs {
			src = strings.ReplaceAll(src, inert, "")
		}
		for _, banned := range []string{"process.env", "eval(", "new Function(", "http://", "https://cdn"} {
			if strings.Contains(src, banned) {
				t.Errorf("%s contains %q", r.Path, banned)
			}
		}
		if dynamicImport.MatchString(src) {
			t.Errorf("%s has a dynamic import", r.Path)
		}
	}
	if seen == 0 {
		t.Error("no import found in any module: the pattern is wrong")
	}
}

// Served exposes only the served names, flat, so host.assets cannot be asked
// for the tree's own paths; every module URL opens the file's bytes.
func TestServedNames(t *testing.T) {
	served := vendor.Served()
	for _, r := range vendor.Manifest() {
		want := assets.Mount + r.Hash[:16] + "-" + path.Base(r.Path)
		if got := vendor.URL(r.Path); got != want {
			t.Errorf("URL(%s) = %s, want %s", r.Path, got, want)
		}
		b, err := fs.ReadFile(served, strings.TrimPrefix(want, assets.Mount))
		if err != nil || assets.Sum(b) != r.Hash {
			t.Errorf("%s: served bytes %v", want, err)
		}
		if _, err := served.Open(r.Path); err == nil {
			t.Errorf("the tree path %s opens; only served names should", r.Path)
		}
	}
	if _, err := served.Open("x-" + url.PathEscape("../LICENSE")); err == nil {
		t.Error("an unknown name opens")
	}
}

// The manifest is pinned as a golden, one line per row, so a re-vendor shows
// as a reviewed diff.
func TestManifestGolden(t *testing.T) {
	var b strings.Builder
	for _, r := range vendor.Manifest() {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", r.Path, r.Specifier, r.Hash, r.Bytes, r.Version, r.Licence, vendor.URL(r.Path), r.Source)
	}
	golden.Assert(t, "manifest", []byte(b.String()))
}
