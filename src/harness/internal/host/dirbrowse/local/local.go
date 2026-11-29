// Package local is dirbrowse.local, the directory browser over the OS filesystem
// (DH-D-HOST-8, C63). Its roots are the configured ones, the user's home and the
// registered workspaces. Every path is cleaned, so ".." is resolved before the
// fence, then its links are resolved (filepath.EvalSymlinks; on Windows the final
// path of an open handle, which resolves junctions too) and the result must still
// be under a root: neither ".." nor a link leaves the roots. The read and the
// creation then go through an os.Root handle on that root, so a link swapped in
// after the check is refused by the os.Root walk as well.
package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/homedir"
)

// Options configure New.
type Options struct {
	// Config is the browser's configuration: its bound and its configured roots.
	Config dirbrowse.Config
	// Home is the user's home directory, a root and the listing's Home; "" is none.
	Home string
	// Workspaces, when set, lists further roots on each call: the registered
	// workspace directories.
	Workspaces func(ctx context.Context) ([]string, error)
	// Warn, when set, reports a failure that Roots cannot return.
	Warn func(format string, args ...any)
}

// Browser is the dirbrowse.Browser over the OS filesystem.
type Browser struct {
	static     []string
	home       string
	max        int
	workspaces func(ctx context.Context) ([]string, error)
	warn       func(format string, args ...any)
}

var _ dirbrowse.Browser = (*Browser)(nil)

// New returns the browser of o. A configured root must be absolute once "~" is
// expanded; one that does not exist is skipped until it does.
func New(o Options) (*Browser, error) {
	b := &Browser{max: o.Config.Max(), workspaces: o.Workspaces, warn: o.Warn}
	if b.warn == nil {
		b.warn = func(string, ...any) {}
	}
	for _, r := range o.Config.Roots {
		p, err := homedir.ExpandTilde(strings.TrimSpace(r))
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(p) {
			return nil, herr.Newf(dirbrowse.ReasonInvalid, "root %q is not an absolute path", r)
		}
		b.static = append(b.static, filepath.Clean(p))
	}
	if o.Home != "" {
		if !filepath.IsAbs(o.Home) {
			return nil, herr.Newf(dirbrowse.ReasonInvalid, "home %q is not an absolute path", o.Home)
		}
		b.home = filepath.Clean(o.Home)
		b.static = append(b.static, b.home)
	}
	return b, nil
}

// root is one root as given and with its links resolved.
type root struct{ given, real string }

// roots resolves the roots now. A root that does not exist, or is not a
// directory, is dropped (a configured or registered directory may come later),
// and two that resolve to the same directory are one. Any other failure, the
// workspace registry's or a root that cannot be resolved (denied), is returned:
// a partial set of roots would make a root look outside the roots.
func (b *Browser) roots(ctx context.Context) ([]root, error) {
	given := slices.Clone(b.static)
	if b.workspaces != nil {
		ws, err := b.workspaces(ctx)
		if err != nil {
			return nil, fmt.Errorf("dirbrowse: list the workspace roots: %w", err)
		}
		for _, w := range ws {
			if filepath.IsAbs(w) {
				given = append(given, filepath.Clean(w))
			}
		}
	}
	var out []root
	for _, g := range given {
		real, err := realPath(g)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, dirbrowse.Classify(err, "root "+g)
		}
		st, err := os.Stat(real)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, dirbrowse.Classify(err, "root "+g)
		}
		if !st.IsDir() || slices.ContainsFunc(out, func(r root) bool { return samePath(r.real, real) }) {
			continue
		}
		out = append(out, root{given: g, real: real})
	}
	slices.SortFunc(out, func(a, b root) int { return strings.Compare(dirbrowse.FoldKey(a.real), dirbrowse.FoldKey(b.real)) })
	return out, nil
}

// Roots are the resolved roots, in case-folded order. The contract gives it no
// error, so a failure resolving them is reported through Options.Warn and Roots
// is empty; List and Create return the same failure.
func (b *Browser) Roots() []string {
	roots, err := b.roots(context.Background())
	if err != nil {
		b.warn("dirbrowse: the roots cannot be resolved: %v", err)
		return nil
	}
	var out []string
	for _, r := range roots {
		out = append(out, r.real)
	}
	return out
}

// resolve fences path in two stages, both required: it must be absolute and,
// once cleaned, inside a root as written (a root's given or resolved form, so a
// root that is itself a link is reached through either); then, once its links
// are resolved, inside a root again. A link outside the roots that points into
// one is refused by the first stage, a link inside one that points out by the
// second. It returns that root and the resolved path.
func (b *Browser) resolve(ctx context.Context, path string) (string, string, error) {
	if !filepath.IsAbs(path) {
		return "", "", herr.Newf(dirbrowse.ReasonInvalid, "%q is not an absolute path", path)
	}
	clean := filepath.Clean(path)
	roots, err := b.roots(ctx)
	if err != nil {
		return "", "", err
	}
	if !slices.ContainsFunc(roots, func(r root) bool { return within(r.given, clean) || within(r.real, clean) }) {
		return "", "", herr.Newf(dirbrowse.ReasonOutsideRoots, "%s is outside the roots", clean)
	}
	real, err := realPath(clean)
	if err != nil {
		return "", "", dirbrowse.Classify(err, clean)
	}
	best := ""
	for _, r := range roots {
		if within(r.real, real) && len(r.real) > len(best) {
			best = r.real
		}
	}
	if best == "" {
		return "", "", herr.Newf(dirbrowse.ReasonOutsideRoots, "%s is outside the roots", clean)
	}
	return best, real, nil
}

// List returns window w of path's directories, or of the roots for "".
func (b *Browser) List(ctx context.Context, path string, w dirbrowse.Window) (dirbrowse.Listing, error) {
	w = w.Bounded(b.max)
	if err := ctx.Err(); err != nil {
		return dirbrowse.Listing{}, err
	}
	if path == "" {
		return b.rootsLevel(ctx, w)
	}
	top, real, err := b.resolve(ctx, path)
	if err != nil {
		return dirbrowse.Listing{}, err
	}
	r, err := os.OpenRoot(top)
	if err != nil {
		return dirbrowse.Listing{}, dirbrowse.Classify(err, top)
	}
	defer r.Close()
	rel, err := filepath.Rel(top, real)
	if err != nil {
		return dirbrowse.Listing{}, herr.Wrap(dirbrowse.ReasonOutsideRoots, err, real)
	}
	entries, more, err := dirbrowse.Scan(ctx, r.FS(), filepath.ToSlash(rel), w)
	if err != nil {
		return dirbrowse.Listing{}, escaped(err, real)
	}
	for i := range entries {
		entries[i].Path = filepath.Join(real, entries[i].Name)
	}
	l := dirbrowse.Listing{Path: real, Entries: entries, Window: w, More: more, Home: b.resolvedHome()}
	if rel != "." {
		l.Parent = filepath.Dir(real)
		l.Ancestors = []string{top}
		parts := strings.Split(rel, string(filepath.Separator))
		for i := 1; i < len(parts); i++ {
			l.Ancestors = append(l.Ancestors, filepath.Join(top, filepath.Join(parts[:i]...)))
		}
	}
	return l, nil
}

func (b *Browser) rootsLevel(ctx context.Context, w dirbrowse.Window) (dirbrowse.Listing, error) {
	roots, err := b.roots(ctx)
	if err != nil {
		return dirbrowse.Listing{}, err
	}
	l := dirbrowse.Listing{Entries: []dirbrowse.Entry{}, Window: w, Home: b.resolvedHome()}
	end := w.End()
	for i := w.Offset; i < len(roots) && i < end; i++ {
		l.Entries = append(l.Entries, dirbrowse.Entry{Name: roots[i].real, Path: roots[i].real})
	}
	l.More = len(roots) > end
	return l, nil
}

func (b *Browser) resolvedHome() string {
	if b.home == "" {
		return ""
	}
	if real, err := realPath(b.home); err == nil {
		return real
	}
	return ""
}

// Create makes the directory name in parent. name must be one path segment; an
// existing child of that name is refused.
func (b *Browser) Create(ctx context.Context, parent, name string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !segment(name) {
		return "", herr.Newf(dirbrowse.ReasonInvalid, "%q is not one path segment", name)
	}
	top, real, err := b.resolve(ctx, parent)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(real); err != nil {
		return "", dirbrowse.Classify(err, real)
	} else if !st.IsDir() {
		return "", herr.Newf(dirbrowse.ReasonNotFound, "%s is not a directory", real)
	}
	r, err := os.OpenRoot(top)
	if err != nil {
		return "", dirbrowse.Classify(err, top)
	}
	defer r.Close()
	rel, err := filepath.Rel(top, real)
	if err != nil {
		return "", herr.Wrap(dirbrowse.ReasonOutsideRoots, err, real)
	}
	child := filepath.Join(real, name)
	if err := r.Mkdir(filepath.Join(rel, name), 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", herr.Wrap(dirbrowse.ReasonExists, err, child+" already exists")
		}
		return "", escaped(dirbrowse.Classify(err, child), child)
	}
	return child, nil
}

// pathEscapes is the text of the error an os.Root operation returns for a path
// that leaves the root; the os package does not export it.
const pathEscapes = "path escapes from parent"

// escaped is err as outside-roots when it is an os.Root refusal of a path that
// leaves its root (a link changed after the fence); any other err unchanged.
func escaped(err error, path string) error {
	var pe *fs.PathError
	if _, ok := herr.ReasonOf(err); !ok && errors.As(err, &pe) && pe.Err != nil && pe.Err.Error() == pathEscapes {
		return herr.Wrap(dirbrowse.ReasonOutsideRoots, err, path+" leaves its root")
	}
	return err
}

// segment reports whether name is one non-empty path segment other than "." and
// "..", without a separator (or, on Windows, a drive or stream colon). On Windows
// it also refuses a name Win32 would change or redirect, so the created path is
// the returned one: a trailing dot or space (stripped by CreateDirectory), a
// character Win32 forbids, and a reserved device name (CON, NUL, COM1, ...).
func segment(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, 0) {
		return false
	}
	seps := "/" + string(filepath.Separator)
	if runtime.GOOS == "windows" {
		seps += `\:<>"|?*`
	}
	if strings.ContainsAny(name, seps) {
		return false
	}
	if runtime.GOOS != "windows" {
		return true
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, c := range name {
		if c < 0x20 {
			return false
		}
	}
	return !reservedDevice(name)
}

// reservedDevice reports whether name is a Windows reserved device name, alone
// or with an extension ("nul", "CON.txt", "com1 .log"), without regard to case.
func reservedDevice(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) >= 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		switch base[3:] {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return true
		}
	}
	return false
}

// within reports whether path is dir or below it. filepath.Rel compares without
// regard to case on Windows.
func within(dir, path string) bool {
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.VolumeName(dir), filepath.VolumeName(path)) {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
