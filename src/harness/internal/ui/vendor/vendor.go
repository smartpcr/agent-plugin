// Package vendor is the tree of third-party browser libraries an island loads
// (docs/harness/libs/lexical.md DH-ADR-LEXICAL-2, DH-LIB-LEXICAL-R9): each file
// is byte-identical to the published npm release it names, never patched,
// minified, bundled or rewritten. It follows ui/assets' hash discipline (M3):
// one manifest row per file with its SHA-256, size, source, version and SPDX
// licence; Check recomputes every hash; host.assets serves each file under
// /assets/<hash>-<name>, immutable.
//
// The library files import one another by bare package name ("lexical",
// "@lexical/utils"), which a browser resolves only through an import map, so
// each module row names the specifier the import map maps to its URL (Modules).
// The set is the runtime closure of what the composer island imports: lexical,
// @lexical/plain-text, @lexical/history, @lexical/text and @lexical/utils, and
// what their production builds import in turn (clipboard, dragon, extension,
// html, selection). @lexical/internal, @lexical/list and @preact/signals-core
// are in the lockfile but no production build imports them, so they are not
// vendored.
//
// The xterm family (docs/harness/libs/xtermxterm.md, DH-LIB-XTERMJS) is the
// terminal island's: @xterm/xterm's ES module and stylesheet and
// @xterm/addon-fit's ES module, each with its package's licence. Neither
// module imports anything. A family is the first segment of its rows' paths;
// an island registers only its own family's modules (Family), so one island's
// libraries never join another's import map.
package vendor

import (
	"embed"
	"errors"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

//go:embed files
var embedded embed.FS

// Files is the tree, rooted at its files directory, under the manifest's paths.
func Files() fs.FS {
	sub, err := fs.Sub(embedded, "files")
	if err != nil {
		panic("ui/vendor: embedded files: " + err.Error())
	}
	return sub
}

// Row is one vendored file: assets.Row's fields, and Specifier, the bare name
// the import map gives an ES module ("" for a licence text).
type Row struct {
	assets.Row
	Specifier string
}

// LexicalVersion is the vendored Lexical release, the one upstream pins.
const LexicalVersion = "0.49.0"

// Lexical's paths in the tree.
const (
	Lexical          = "lexical/Lexical.prod.mjs"
	LexicalClipboard = "lexical/LexicalClipboard.prod.mjs"
	LexicalDragon    = "lexical/LexicalDragon.prod.mjs"
	LexicalExtension = "lexical/LexicalExtension.prod.mjs"
	LexicalHistory   = "lexical/LexicalHistory.prod.mjs"
	LexicalHTML      = "lexical/LexicalHtml.prod.mjs"
	LexicalPlainText = "lexical/LexicalPlainText.prod.mjs"
	LexicalSelection = "lexical/LexicalSelection.prod.mjs"
	LexicalText      = "lexical/LexicalText.prod.mjs"
	LexicalUtils     = "lexical/LexicalUtils.prod.mjs"
	LexicalLicence   = "lexical/LICENSE"
)

// lexical is the row of one Lexical package's file: tarball is the package's
// path on the registry, file the path inside the tarball.
func lexical(p, specifier, tarball, file, hash string, n int64) Row {
	return Row{Row: assets.Row{Path: p, Hash: hash, Bytes: n,
		Source:  "https://registry.npmjs.org/" + tarball + "-" + LexicalVersion + ".tgz " + file,
		Version: LexicalVersion, Licence: "MIT"}, Specifier: specifier}
}

// The vendored xterm.js releases (DH-LIB-XTERMJS): the add-on reads
// xterm.js internals, so the two are always upgraded together.
const (
	XtermVersion    = "6.0.0"
	XtermFitVersion = "0.11.0"
)

// The xterm family's paths in the tree.
const (
	Xterm           = "xterm/xterm.mjs"
	XtermCSS        = "xterm/xterm.css"
	XtermLicence    = "xterm/LICENSE"
	XtermFit        = "xterm/addon-fit/addon-fit.mjs"
	XtermFitLicence = "xterm/addon-fit/LICENSE"
)

// xterm is the row of one xterm family file, from the tarball of package pkg
// ("xterm" or "addon-fit") at version.
func xterm(p, specifier, pkg, version, file, hash string, n int64) Row {
	return Row{Row: assets.Row{Path: p, Hash: hash, Bytes: n,
		Source:  "https://registry.npmjs.org/@xterm/" + pkg + "/-/" + pkg + "-" + version + ".tgz " + file,
		Version: version, Licence: "MIT"}, Specifier: specifier}
}

// manifest is the tree's manifest; Check holds every row to its bytes, so a
// changed file must change its row, and a file without a row fails.
var manifest = []Row{
	lexical(Lexical, "lexical", "lexical/-/lexical", "package/dist/Lexical.prod.mjs",
		"8144c8c9b0598d7e9150cb50a8000efc1f4c811e155be04e68a5197307741188", 175413),
	lexical(LexicalClipboard, "@lexical/clipboard", "@lexical/clipboard/-/clipboard", "package/dist/LexicalClipboard.prod.mjs",
		"7b8ae1f33f982e60d149f4ad6368885733962d55a0857c862f95ce5d603d88f5", 11827),
	lexical(LexicalDragon, "@lexical/dragon", "@lexical/dragon/-/dragon", "package/dist/LexicalDragon.prod.mjs",
		"bae6f7a841461a6d2eb029c1ba7d24bcccd85bf280dcfecf8cf2eb551debd09c", 2847),
	lexical(LexicalExtension, "@lexical/extension", "@lexical/extension/-/extension", "package/dist/LexicalExtension.prod.mjs",
		"51d57bb0f70920074af372139f1f9df7cbb9196505aefca35ada1d69d6d12ad4", 31263),
	lexical(LexicalHistory, "@lexical/history", "@lexical/history/-/history", "package/dist/LexicalHistory.prod.mjs",
		"a078edba473819a3046bb6bf2a459821a0be6f6becf09ecc2d8613f1c56914f8", 5387),
	lexical(LexicalHTML, "@lexical/html", "@lexical/html/-/html", "package/dist/LexicalHtml.prod.mjs",
		"0b534d4ee9fd703e6a8934322f10e43514173831f0dac0715ceb331e3acb8ff4", 27123),
	lexical(LexicalPlainText, "@lexical/plain-text", "@lexical/plain-text/-/plain-text", "package/dist/LexicalPlainText.prod.mjs",
		"11f270bd7efa1b95445eaabf8b55315e51b3cfd244ba8006174fb8f12eecf4ea", 3771),
	lexical(LexicalSelection, "@lexical/selection", "@lexical/selection/-/selection", "package/dist/LexicalSelection.prod.mjs",
		"a74a8bd8885884e585f2848a244f5eedfb9ed288cedbc40f3107c5c8fbb5177f", 10758),
	lexical(LexicalText, "@lexical/text", "@lexical/text/-/text", "package/dist/LexicalText.prod.mjs",
		"7cc4c46a987100d33ce9123f0bebbb823c64e4baeaff4a2c519574dc182619e5", 3129),
	lexical(LexicalUtils, "@lexical/utils", "@lexical/utils/-/utils", "package/dist/LexicalUtils.prod.mjs",
		"5cbfd387c2f2d080399d4b9ad1643b8437eafb689ce12a6b1a30b2c5b58b930c", 13387),
	// One text for the family: every @lexical package ships a byte-identical LICENSE.
	lexical(LexicalLicence, "", "lexical/-/lexical", "package/LICENSE",
		"da6d3703ed11cbe42bd212c725957c98da23cbff1998c05fa4b3d976d1a58e93", 1088),
	xterm(Xterm, "@xterm/xterm", "xterm", XtermVersion, "package/lib/xterm.mjs",
		"b336ec65a086c056d4804b3d4c2347da5663d3f23c3f25be866467bd8857ad59", 344970),
	xterm(XtermCSS, "", "xterm", XtermVersion, "package/css/xterm.css",
		"854a7c0fb70e8b1a083c16797ab827299fb18744f5ad34f227b48337e33293c6", 7112),
	xterm(XtermLicence, "", "xterm", XtermVersion, "package/LICENSE",
		"b569f629d00f2626a8100df2a1798210535621e42164dfd426a6fe5aac7b0ccd", 1261),
	xterm(XtermFit, "@xterm/addon-fit", "addon-fit", XtermFitVersion, "package/lib/addon-fit.mjs",
		"2d87e1bddc73be9111de8beee5370c3bb7aac9c94e18e6f245f02ca741ef1769", 1967),
	xterm(XtermFitLicence, "", "addon-fit", XtermFitVersion, "package/LICENSE",
		"e256f01188af527e4d06d21d06fbf785ae9c50d4b328bf03cbe0ba7f0aa4228f", 1103),
}

// The families of the tree: the first segment of their rows' paths.
const (
	FamilyLexical = "lexical"
	FamilyXterm   = "xterm"
)

// Manifest is a copy of the tree's manifest, in path order.
func Manifest() []Row { return append([]Row(nil), manifest...) }

func row(p string) (Row, bool) {
	for _, r := range manifest {
		if r.Path == p {
			return r, true
		}
	}
	return Row{}, false
}

// URL is the path a page loads the tree's file p from; it panics for a path
// the manifest lacks, a programming error the tests catch.
func URL(p string) string {
	r, ok := row(p)
	if !ok {
		panic("ui/vendor: no manifest row for " + p)
	}
	return r.URL()
}

// Module is one vendored ES module as the import map names it.
type Module struct {
	Specifier, URL, Integrity string
	path                      string
}

// modules are the manifest's modules, their integrity read once.
var modules = func() []Module {
	var out []Module
	for _, r := range manifest {
		if r.Specifier == "" {
			continue
		}
		b, err := fs.ReadFile(Files(), r.Path)
		if err != nil {
			continue // Check reports it
		}
		out = append(out, Module{Specifier: r.Specifier, URL: r.URL(), Integrity: ui.Integrity(b), path: r.Path})
	}
	return out
}()

// Modules are the vendored ES modules in manifest order: each one's bare
// specifier, served URL and sha384 integrity, which an island registers with
// host.web so they join the page's import map and its policy together.
func Modules() []Module { return append([]Module(nil), modules...) }

// Family is the modules of one family (FamilyLexical, FamilyXterm) in
// manifest order: what an island that loads that library registers.
func Family(name string) []Module {
	var out []Module
	for _, m := range modules {
		if strings.HasPrefix(m.path, name+"/") {
			out = append(out, m)
		}
	}
	return out
}

// ImportMap is the import map of Modules alone, for a test or a page that
// loads nothing else.
func ImportMap() ui.ImportMap {
	imports, integrity := map[string]string{}, map[string]string{}
	for _, m := range modules {
		imports[m.Specifier] = m.URL
		integrity[m.URL] = m.Integrity
	}
	return ui.NewImportMap(imports, integrity)
}

// served maps a served name to its row.
var served = func() map[string]Row {
	out := make(map[string]Row, len(manifest))
	for _, r := range manifest {
		out[strings.TrimPrefix(r.URL(), assets.Mount)] = r
	}
	return out
}()

// Served is the tree under its served names, flat: "<hash>-<base>" opens the
// manifest row's file; any other name does not exist. host.assets serves it
// beside ui/assets' tree.
func Served() fs.FS { return servedFS{Files()} }

type servedFS struct{ tree fs.FS }

func (s servedFS) Open(name string) (fs.File, error) {
	r, ok := served[name]
	if !ok || strings.Contains(name, "/") {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return s.tree.Open(r.Path)
}

// Check holds the tree to its manifest: every row's file exists with the
// row's hash and size and names a source, version and licence; every file has
// a row; no two modules share a specifier; and no served name is also one of
// ui/assets', which host.assets serves from the same mount.
func Check() error {
	tree := Files()
	var errs []error
	named, specs := map[string]bool{}, map[string]bool{}
	theirs := map[string]bool{}
	for _, r := range assets.Manifest() {
		theirs[r.URL()] = true
	}
	for _, r := range manifest {
		named[r.Path] = true
		b, err := fs.ReadFile(tree, r.Path)
		switch {
		case err != nil:
			errs = append(errs, err)
		case int64(len(b)) != r.Bytes || assets.Sum(b) != r.Hash:
			errs = append(errs, errors.New("ui/vendor: "+r.Path+" differs from its manifest row: hash "+assets.Sum(b)+", "+strconv.Itoa(len(b))+" bytes"))
		case r.Licence == "" || r.Source == "" || r.Version == "":
			errs = append(errs, errors.New("ui/vendor: "+r.Path+" has no source, version or licence"))
		}
		if r.Specifier != "" {
			if specs[r.Specifier] {
				errs = append(errs, errors.New("ui/vendor: specifier "+r.Specifier+" named twice"))
			}
			specs[r.Specifier] = true
			if path.Ext(r.Path) != ".mjs" {
				errs = append(errs, errors.New("ui/vendor: module "+r.Path+" is not an .mjs file"))
			}
		}
		if theirs[r.URL()] {
			errs = append(errs, errors.New("ui/vendor: "+r.Path+" is served under a name ui/assets uses"))
		}
	}
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !named[p] {
			errs = append(errs, errors.New("ui/vendor: "+p+" has no manifest row"))
		}
		return err
	})
	return errors.Join(append(errs, err)...)
}
