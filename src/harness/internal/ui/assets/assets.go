// Package assets is ui.assets (architecture.md §3.3 C68, DH-D-UICORE-3): the
// embedded tree of files pages load, its manifest, the stream script on
// EventSource with the island loader, and the #ui-state connection indicator.
//
// The tree is committed as it is served: htmx 2.0.11 vendored with eval off
// (its allowEval default flipped to false, and the shell's htmx-config meta
// turns it off again), hand-written scripts, and the recorded sprite and
// favicon files (C74: drawn for this project, no upstream artwork). There is no
// package.json and
// no generated JavaScript (rule 8, NG-M3-1). Every file has one manifest row
// naming its source, version and licence; host.assets serves each under
// /assets/<hash>-<name>, immutable, so a page names exactly the bytes it was
// drawn against.
package assets

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Mount is where host.assets serves the tree; URL names its files below it.
const Mount = "/assets/"

//go:embed files
var embedded embed.FS

// Files is the tree, rooted at its files directory, under the manifest's paths.
func Files() fs.FS {
	sub, err := fs.Sub(embedded, "files")
	if err != nil {
		panic("ui/assets: embedded files: " + err.Error())
	}
	return sub
}

// Row is one file's manifest entry: Path within the tree, the lowercase hex
// SHA-256 of its bytes and their count, where it comes from, its version and
// its licence (an SPDX identifier).
type Row struct {
	Path    string
	Hash    string
	Bytes   int64
	Source  string
	Version string
	Licence string
}

// The tree's own paths.
const (
	HTMX        = "htmx/htmx.min.js"
	HTMXLicence = "htmx/LICENSE"
	Stream      = "stream.js"
	// PageState is the page state script (P-266): the reload prompt and the
	// dismissal of a pushed notice, at most 4 KiB.
	PageState = "state.js"
	// Glyphs is the sprite of the kit's product glyphs (C74, DH-ADR-UIKIT-6),
	// one <symbol> per glyph and weight, drawn with <use> at its address.
	Glyphs = "icons/glyphs.svg"
	// Artwork is the sprite of artwork symbols, the brand mark among them.
	Artwork = "icons/artwork.svg"
	// Favicon and FaviconDark are the favicon set: the neutral mark on a dark
	// tile, and on a light one for a dark browser scheme.
	Favicon     = "brand/favicon.svg"
	FaviconDark = "brand/favicon-dark.svg"
	// WebManifest is the web app manifest (DH-D-WEBAPP-4): standalone display,
	// start and scope relative to its own address, no service worker. It lists
	// Icon192, Icon512 and IconMaskable by their served names; gen_icons.go
	// draws them and writes it. TouchIcon is Apple's 180-pixel touch icon.
	WebManifest  = "brand/app.webmanifest"
	TouchIcon    = "brand/apple-touch-icon.png"
	Icon192      = "brand/icon-192.png"
	Icon512      = "brand/icon-512.png"
	IconMaskable = "brand/icon-maskable-512.png"
	// Keys is the keymap dispatcher ui.keys adds to every page: a key performs
	// the command #ui-keys binds it to in the focused element's scope.
	Keys = "keys.js"
	// Voice is the <dsh-voice> island (DH-D-XCUA-5): it records, posts the
	// recording to speech.transcribe and inserts the text into an unchanged draft.
	Voice = "voice.js"
	// Frame is the framed island loader a Frame route's document loads.
	Frame = "frame.js"
	// Style is the one stylesheet (ui.theme, C73): the cascade layers reset,
	// tokens, base, kit, feature and user, its colours all tokens.
	Style = "style.css"
	// The kit's widget islands (C72, DH-D-UIKIT-4), one small ES module each,
	// whose default export is the custom element's class.
	KitDialog   = "kit/dialog.js"
	KitMenu     = "kit/menu.js"
	KitTabs     = "kit/tabs.js"
	KitTip      = "kit/tip.js"
	KitCombobox = "kit/combobox.js"
	// KitDock is the frame's island (DH-D-UIKIT-5): ui/dock's stored widths and
	// the modal navigation drawer.
	KitDock = "kit/dock.js"
	// KitPanes is the dock's two panes of tabs (DH-D-UIKIT-6): it posts a
	// layout intent and applies the answer to the cells it already has.
	KitPanes = "kit/panes.js"
	// KitContext is the page's context menu (DH-D-UIKIT-7): it fetches the
	// menu address a target was drawn with and shows the answer as a menu.
	KitContext = "kit/context.js"
	// Upload is the <dsh-upload> island (DH-D-UICORE-8): pick, drop and paste
	// posted through session.upload, one file at a time.
	Upload = "upload.js"
	// Filedrag is the <dsh-filedrag> island (DH-D-UICHAT-9): the gallery's
	// lightbox, drag-out as DownloadURL and copy button.
	Filedrag = "filedrag.js"
)

// Sprites are the tree's sprite files.
var Sprites = []string{Glyphs, Artwork}

// KitModules are the kit's widget island modules.
var KitModules = []string{KitCombobox, KitContext, KitDialog, KitDock, KitMenu, KitPanes, KitTabs, KitTip}

// KitModuleLimit is the most bytes a kit island module may hold (DH-D-UIKIT-4).
const KitModuleLimit = 4096

// HTMXVersion is the vendored htmx release.
const HTMXVersion = "2.0.11"

// manifest is the tree's manifest, one row per file; TestManifestCoversTheTree
// checks each row against the bytes, so an edited file must update its row.
var manifest = []Row{
	{Path: WebManifest, Hash: "1982de8adaf95156a7a3200ac7398d7603b6e5fe6f874ab65fc49ead1a018dec", Bytes: 622, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: TouchIcon, Hash: "3209ea55ff3c8389996c3e4f3527d1f3a2c68e76292891f11a59e7b2b36c1108", Bytes: 1210, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: FaviconDark, Hash: "7edb73c8f7756e8642894a4c8d41991ee1f08bd819c552ec29a0c2ff6f3fa5c1", Bytes: 260, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: Favicon, Hash: "758d7365aca0dfeb09b14fbe86114b36ffacf1af59a403502bcd50e9ec7d5b3a", Bytes: 260, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: Icon192, Hash: "8c73d9d6c8753b007b6b6e14ad74059ffedb7cce9631a8540074906c401fbd11", Bytes: 1935, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: Icon512, Hash: "bb581af5e5ee8cda3afd09b88edc53b0e5833c23d230a4e699e384d7630fa40b", Bytes: 6366, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: IconMaskable, Hash: "ebbdc2b9ff7cdfb2c280bbc399a0142667b40ff75cee9385819d6ac64b4bfa8f", Bytes: 3180, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: Frame, Hash: "c8bee8ccf043eaf181094cbca13f7cd746761736a60c136b5b130aeedfa52d10", Bytes: 1946, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: HTMX, Hash: "cd460a9dea4403923c6bbd47fe690ade53df278ea3c230bdaab5914186965ff4", Bytes: 52183,
		Source:  "https://registry.npmjs.org/htmx.org/-/htmx.org-2.0.11.tgz dist/htmx.min.js, allowEval default set to false",
		Version: HTMXVersion, Licence: "0BSD"},
	{Path: HTMXLicence, Hash: "d3d2456f76414f2456104660ebd65aff1c04cd7966b942bdabd63f3cdb316a38", Bytes: 642,
		Source:  "https://registry.npmjs.org/htmx.org/-/htmx.org-2.0.11.tgz LICENSE",
		Version: HTMXVersion, Licence: "0BSD"},
	{Path: Artwork, Hash: "066b618518842e5fadc42fb0032f1cd653df02674a458506a86b2667e4b1c1df", Bytes: 364, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: Glyphs, Hash: "bb386f4c1b27e2058112f93ec9f4bb50df75c6e8491f6b2e9e922f1c5f896e4a", Bytes: 1130, Source: drawn, Version: "1", Licence: "MIT"},
	{Path: Keys, Hash: "ee6cb69e8bd9ccedc9db6d026d666942e6e0b481ae0edbb4f543950c615bb785", Bytes: 13528, Source: "dsh", Version: "2", Licence: "MIT"},
	{Path: Voice, Hash: "8c14241a658d0f1cbeca9d1081342374e5e6113257f177483f11beda209cfefd", Bytes: 11052, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: KitCombobox, Hash: "353c2dce3cd33e68853476add0685dd379ff0859a644201492b26dcd5dc53c61", Bytes: 3324, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: KitContext, Hash: "e9e0b3ed474ac15830f503fcb9b1ea500e2b98588e61b8c7b604951634e8f86e", Bytes: 3985, Source: "dsh", Version: "3", Licence: "MIT"},
	{Path: KitDialog, Hash: "7d6fa9fcdb1266a917017886dd86cb038735a3abaec11a1f9a461d521e3d7429", Bytes: 2019, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: KitDock, Hash: "9dfa120bf6d2704d963ca6215568963b7de372c6e7882e7c7b97d0d4dc8b5817", Bytes: 4084, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: KitMenu, Hash: "d53c2f882073f0565eed1981d08b97ae2d6be626bfe388684007d91c8b99d449", Bytes: 3175, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: KitPanes, Hash: "b8bf40f91f69e6687aba142a62051147d7b6facdd3641cf4940a3a1cdcc7f2e2", Bytes: 4093, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: KitTabs, Hash: "8c38078b7af394537685753c64db5768b67b79601a8c6326c1701dd0ec782b73", Bytes: 1929, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: KitTip, Hash: "1704ade807691d55cc688d6bee5b96322412ca06188744fbbde8cb80b6c670b1", Bytes: 1932, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: Stream, Hash: "ac0722501322e3898eabe916ef1bf4706325a11eacf232b319ce521cb0898e15", Bytes: 16381, Source: "dsh", Version: "9", Licence: "MIT"},
	{Path: PageState, Hash: "5f1e670bbc1e358822b5ff80d5a89f77b03e1906b5b2dc040a549e5fab7f9c40", Bytes: 1186, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: Style, Hash: "5d650eef4feb4a2813b4aa17ddfd02ac8d681c3d64d7543df2f9f4db7664b963", Bytes: 22779, Source: "dsh", Version: "5", Licence: "MIT"},
	{Path: Filedrag, Hash: "6c152b44368d3ad0ff043f33e618e189c9b6a63e2c75d4e578ed2f7af3dc22c5", Bytes: 4923, Source: "dsh", Version: "1", Licence: "MIT"},
	{Path: Upload, Hash: "69b6116d709488d8db1023e4afadff6f8911a13f935b7cd2e8e060cc3ad1d291", Bytes: 7480, Source: "dsh", Version: "2", Licence: "MIT"},
}

// integrity is each manifest file's subresource integrity, read once.
var integrity = func() map[string]string {
	out := make(map[string]string, len(manifest))
	for _, r := range manifest {
		if b, err := fs.ReadFile(Files(), r.Path); err == nil {
			out[r.Path] = ui.Integrity(b)
		}
	}
	return out
}()

// Integrity is the sha384 integrity of the tree's file p, which a page's script
// tag carries and the page policy admits (F-5); it panics for a path the
// manifest lacks, as URL does.
func Integrity(p string) string {
	if v, ok := integrity[p]; ok {
		return v
	}
	panic("ui/assets: no manifest row for " + p)
}

// drawn is the source of the sprites and favicons: drawn for this project, no
// upstream artwork carried (DH-ADR-UIKIT-7).
const drawn = "dsh: drawn for this project"

// Manifest is a copy of the tree's manifest, in path order.
func Manifest() []Row { return append([]Row(nil), manifest...) }

// urlHash is how many hex digits of a file's hash its served name carries.
const urlHash = 16

// served maps a served name ("<hash>-<base>") to the row it names.
var served = func() map[string]Row {
	out := make(map[string]Row, len(manifest))
	for _, r := range manifest {
		out[servedName(r)] = r
	}
	return out
}()

func servedName(r Row) string {
	h := r.Hash
	if len(h) > urlHash {
		h = h[:urlHash]
	}
	return h + "-" + path.Base(r.Path)
}

// URL is the path a page loads the tree's file p from; it panics for a path the
// manifest lacks, which is a programming error the shell's tests catch.
func URL(p string) string {
	for _, r := range manifest {
		if r.Path == p {
			return r.URL()
		}
	}
	panic("ui/assets: no manifest row for " + p)
}

// URL is the path a page loads r's file from: Mount, then the row's served
// name, "<hash>-<base>".
func (r Row) URL() string { return Mount + servedName(r) }

// Served is the tree under its served names, flat: "<hash>-<base>" opens the
// manifest row's file; any other name does not exist.
func Served() fs.FS { return servedFS{Files()} }

type servedFS struct{ tree fs.FS }

func (s servedFS) Open(name string) (fs.File, error) {
	r, ok := served[name]
	if !ok || strings.Contains(name, "/") {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return s.tree.Open(r.Path)
}

// Sum is the manifest hash of b.
func Sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Symbol is the address a <use> draws symbol id of sprite p from: the sprite's
// served URL and the id as its fragment. A full address, not a bare "#id", so
// any same-origin document resolves it (DH-ADR-UIKIT-6).
func Symbol(p, id string) string { return URL(p) + "#" + id }

// spriteElements are the only elements a sprite may hold: shapes inside
// symbols, nothing that runs, styles or reaches out.
var spriteElements = map[string]bool{"svg": true, "symbol": true, "g": true, "path": true, "rect": true,
	"circle": true, "ellipse": true, "line": true, "polyline": true, "polygon": true, "title": true}

// Symbols are the ids of the <symbol> elements of the tree's sprite p, in file
// order. It fails for a sprite with an element other than plain shapes (a script,
// a style, a foreign object, an image), an event handler, a style or href
// attribute, a symbol without an id, or an id used twice.
func Symbols(p string) ([]string, error) {
	b, err := fs.ReadFile(Files(), p)
	if err != nil {
		return nil, err
	}
	return parseSprite(p, b)
}

func parseSprite(p string, b []byte) ([]string, error) {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("ui/assets: sprite %s: "+format, append([]any{p}, args...)...)
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	var ids []string
	seen := map[string]bool{}
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fail("%v", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			name := t.Name.Local
			if !spriteElements[name] || (name == "svg") != (depth == 1) {
				return nil, fail("element <%s> is not allowed there", name)
			}
			id := ""
			for _, a := range t.Attr {
				switch l := strings.ToLower(a.Name.Local); {
				case strings.HasPrefix(l, "on") || l == "style" || l == "href" || l == "class":
					return nil, fail("<%s> has attribute %s", name, a.Name.Local)
				case l == "id":
					id = a.Value
				}
			}
			if name != "symbol" {
				if id != "" {
					return nil, fail("<%s id=%q>: only a symbol has an id", name, id)
				}
				continue
			}
			if depth != 2 || id == "" || seen[id] {
				return nil, fail("symbol %q is nested, has no id or repeats one", id)
			}
			seen[id] = true
			ids = append(ids, id)
		case xml.EndElement:
			depth--
		case xml.ProcInst, xml.Directive:
			return nil, fail("holds a processing instruction or directive")
		}
	}
	if len(ids) == 0 {
		return nil, fail("holds no symbol")
	}
	return ids, nil
}

// ReconnectPlan is the stream script's reconnect schedule for giveUp attempts
// (architecture.md F5): the delay before each, doubling from 1s and capped at
// 30s. After the last the script stops trying by itself and shows stalled. It is
// computed here, not in script, so a Go test pins it (NG-M3-1).
func ReconnectPlan(giveUp int) []time.Duration {
	plan := make([]time.Duration, 0, max(giveUp, 0))
	d := ReconnectFirst
	for range giveUp {
		plan = append(plan, d)
		d = min(2*d, ReconnectCap)
	}
	return plan
}

// The bounds of ReconnectPlan.
const (
	ReconnectFirst = time.Second
	ReconnectCap   = 30 * time.Second
)

// EnvReconnectScale is the test-build-only factor the delays a page is drawn
// with are multiplied by, so a browser scenario runs the whole plan in seconds.
// A release build ignores it: only a build with the testhook, scenario or e2e tag
// reads it.
const EnvReconnectScale = "DSH_TEST_RECONNECT_SCALE"

// scale is the factor Delays applies; a test build reads EnvReconnectScale.
var scale = func() float64 { return 1 }

// Delays is plan as the stream script reads it from data-reconnect-delays: each
// delay in whole milliseconds, in order, space-separated, times the test
// build's scale.
func Delays(plan []time.Duration) string {
	f := scale()
	parts := make([]string, len(plan))
	for i, d := range plan {
		ms := int64(float64(d.Milliseconds()) * f)
		parts[i] = strconv.FormatInt(max(ms, 0), 10)
	}
	return strings.Join(parts, " ")
}

// Check reports a manifest row whose file is missing or differs, and a file no
// row names; ui.shell refuses to load over a tree that fails it.
func Check() error {
	tree := Files()
	var errs []error
	named := map[string]bool{}
	for _, r := range manifest {
		named[r.Path] = true
		b, err := fs.ReadFile(tree, r.Path)
		switch {
		case err != nil:
			errs = append(errs, err)
		case int64(len(b)) != r.Bytes || Sum(b) != r.Hash:
			errs = append(errs, errors.New("ui/assets: "+r.Path+" differs from its manifest row: hash "+Sum(b)+", "+strconv.Itoa(len(b))+" bytes"))
		case r.Licence == "" || r.Source == "" || r.Version == "":
			errs = append(errs, errors.New("ui/assets: "+r.Path+" has no source, version or licence"))
		}
	}
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !named[p] {
			errs = append(errs, errors.New("ui/assets: "+p+" has no manifest row"))
		}
		return err
	})
	for _, p := range Sprites {
		if _, err := Symbols(p); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(append(errs, err)...)
}
