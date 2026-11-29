// Package assets is ui.assets (architecture.md §3.3 C68, DH-D-UICORE-3): the
// embedded tree of files pages load, its manifest, the stream script on
// EventSource with the island loader, and the #ui-state connection indicator.
//
// The tree is committed as it is served: htmx 2.0.11 vendored with eval off
// (its allowEval default flipped to false, and the shell's htmx-config meta
// turns it off again), and hand-written scripts. There is no package.json and
// no generated JavaScript (rule 8, NG-M3-1). Every file has one manifest row
// naming its source, version and licence; host.assets serves each under
// /assets/<hash>-<name>, immutable, so a page names exactly the bytes it was
// drawn against.
package assets

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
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
	// Frame is the framed island loader a Frame route's document loads.
	Frame = "frame.js"
)

// HTMXVersion is the vendored htmx release.
const HTMXVersion = "2.0.11"

// manifest is the tree's manifest, one row per file; TestManifestCoversTheTree
// checks each row against the bytes, so an edited file must update its row.
var manifest = []Row{
	{Path: HTMX, Hash: "cd460a9dea4403923c6bbd47fe690ade53df278ea3c230bdaab5914186965ff4", Bytes: 52183,
		Source:  "https://registry.npmjs.org/htmx.org/-/htmx.org-2.0.11.tgz dist/htmx.min.js, allowEval default set to false",
		Version: HTMXVersion, Licence: "0BSD"},
	{Path: HTMXLicence, Hash: "d3d2456f76414f2456104660ebd65aff1c04cd7966b942bdabd63f3cdb316a38", Bytes: 642,
		Source:  "https://registry.npmjs.org/htmx.org/-/htmx.org-2.0.11.tgz LICENSE",
		Version: HTMXVersion, Licence: "0BSD"},
	{Path: Stream, Hash: "56f75af52394cb8fe9d3ec147d7159f1a65e4a60d27bb42c6a56b63e89b68ec4", Bytes: 15872, Source: "dsh", Version: "3", Licence: "MIT"},
	{Path: Frame, Hash: "8f15f4e61ab24ad8446b0411d9e53087bd5997ba1191ca967a8d07386abd16b5", Bytes: 1105, Source: "dsh", Version: "1", Licence: "MIT"},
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
			return Mount + servedName(r)
		}
	}
	panic("ui/assets: no manifest row for " + p)
}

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
	return errors.Join(append(errs, err)...)
}
