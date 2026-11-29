// Package product is the web product's own checks (architecture.md C84,
// DH-D-WEBAPP-2): what only the assembled product can tell about the embedded
// ui/assets tree. C68 owns the tree, its manifest and the per-file hash check
// (assets.Check); Audit adds that every embedded file is referenced by a page or
// by the manifest, every file a page loads has a row, no asset names another
// origin or carries a source map, and the tree stays inside MaxEmbeddedBytes.
package product

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

// MaxEmbeddedBytes is the embedded UI's byte budget (DH-ADR-WEBAPP-7): the sum
// of the uncompressed sizes of every regular file of the ui/assets tree, licence
// files included. A measurement may lower it; raising it needs a recorded
// reason. The first measurement, at Stage 4.11, was 87,128 bytes.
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

// served matches a page's reference to a tree file: Mount, the 16-digit hash and
// the file's base name, up to a fragment, a query or the end of the attribute.
var served = regexp.MustCompile(regexp.QuoteMeta(assets.Mount) + `[0-9a-f]{16}-[^"'\s)#?&<>]+`)

// namespace is an XML namespace declaration: a name the format requires, which
// no browser fetches, so it is not an external URL.
var namespace = regexp.MustCompile(`xmlns(?::[A-Za-z][\w.-]*)?="http://www\.w3\.org/[0-9]{4}/[\w/]+"`)

// Audit checks the embedded tree against its manifest rows and the bodies of the
// pages drawn over it, and reports every failure at once:
//
//   - each file has exactly one row whose hash and size match its bytes and
//     which names a source, a version and a licence, and each row names a file;
//   - each /assets/ name a page loads is a row's URL;
//   - each vendored file (a row whose source is not this project's) has a
//     licence file beside it, which the manifest so references;
//   - each file is referenced by a page or, as a licence, by the manifest;
//   - no file is a source map or names one, and no body names an http:// or
//     https:// address other than an XML namespace;
//   - Size(tree) is at most MaxEmbeddedBytes (ErrOverBudget).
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
	for _, page := range pages {
		for _, u := range served.FindAllString(page, -1) {
			p, ok := byURL[u]
			if !ok {
				fail("a page loads %s, which no manifest row names", u)
				continue
			}
			referenced[p] = true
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
		referenced[rows[i].Path] = true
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
		if body := namespace.ReplaceAllString(string(b), ""); strings.Contains(body, "http://") || strings.Contains(body, "https://") {
			fail("%s names an external URL", p)
		}
	}

	size, err := Size(tree)
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("ui/product: size the embedded tree: %w", err))
	case size > MaxEmbeddedBytes:
		errs = append(errs, fmt.Errorf("%w: %d bytes, limit %d", ErrOverBudget, size, MaxEmbeddedBytes))
	}
	return errors.Join(errs...)
}

// firstParty reports whether r is this project's own file, whose licence is the
// project's, rather than a vendored one.
func firstParty(r assets.Row) bool { return r.Source == "dsh" || strings.HasPrefix(r.Source, "dsh:") }

// isLicence reports whether p is a licence file.
func isLicence(p string) bool { return strings.HasPrefix(strings.ToUpper(path.Base(p)), "LICENSE") }
