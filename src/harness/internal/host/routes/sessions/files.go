package sessions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// Bounds of a file completion: entries read from a directory per batch, and
// candidates answered (the smallest matches, in order).
const (
	maxReadEntries = 1000
	maxCandidates  = 50
)

// WorkspaceFiles is the FileSource over the host filesystem: the candidates of
// a prefix are the entries of its directory, under the session's working
// directory, whose name starts with the prefix's last segment. The directory
// is opened through an os.Root at the working directory, so neither ".." nor a
// link leads outside it; a directory is suffixed "/". A prefix naming nothing,
// a file, or a place outside the working directory has no candidates; any
// other failure to open or read the directory is returned.
func WorkspaceFiles(st func() (store.Store, bool)) FileSource { return workspaceFiles{st} }

type workspaceFiles struct{ st func() (store.Store, bool) }

func (w workspaceFiles) Files(ctx context.Context, id session.ID, prefix string) ([]string, error) {
	st, ok := w.st()
	if !ok || st == nil {
		return nil, errors.New("routes/sessions: no session store")
	}
	sum, err := st.Stat(ctx, string(id))
	if err != nil {
		return nil, err
	}
	if sum.Header.Cwd == "" {
		return []string{}, nil
	}
	return listPrefix(sum.Header.Cwd, prefix)
}

// listPrefix is the candidates of prefix in the directory tree at cwd.
func listPrefix(cwd, prefix string) ([]string, error) {
	prefix = strings.ReplaceAll(prefix, `\`, "/")
	dir, name := path.Split(prefix)
	clean := strings.TrimSuffix(dir, "/")
	if clean == "" {
		clean = "."
	}
	if strings.HasPrefix(prefix, "/") || filepath.VolumeName(filepath.FromSlash(prefix)) != "" || !fs.ValidPath(clean) {
		return []string{}, nil
	}
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := openDir(root, clean)
	if err != nil {
		if missing(err) || outside(cwd, clean) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("routes/sessions: open %q under the working directory: %w", clean, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("routes/sessions: stat %q under the working directory: %w", clean, err)
	}
	if !fi.IsDir() {
		return []string{}, nil
	}
	// The whole directory is read in batches and filtered as it is read; only
	// the maxCandidates smallest matches are kept, so the answer does not
	// depend on the order the OS returns entries in.
	out := []string{}
	for {
		entries, err := readDir(f, maxReadEntries)
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), name) {
				continue
			}
			c := dir + e.Name()
			if e.IsDir() {
				c += "/"
			}
			out = keepSmallest(out, c)
		}
		if errors.Is(err, io.EOF) || (err == nil && len(entries) == 0) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("routes/sessions: read %q under the working directory: %w", clean, err)
		}
	}
	return out, nil
}

// keepSmallest inserts c into the sorted out, keeping at most maxCandidates of
// the smallest.
func keepSmallest(out []string, c string) []string {
	i, _ := slices.BinarySearch(out, c)
	if i >= maxCandidates {
		return out
	}
	out = slices.Insert(out, i, c)
	if len(out) > maxCandidates {
		out = out[:maxCandidates]
	}
	return out
}

// openDir and readDir are the filesystem calls of listPrefix; tests replace
// them to fail.
var (
	openDir = func(r *os.Root, name string) (*os.File, error) { return r.Open(name) }
	readDir = func(f *os.File, n int) ([]os.DirEntry, error) { return f.ReadDir(n) }
)

// missing reports an open that found no directory: nothing there, or a file
// where a directory was named.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// outside reports that name, under cwd, resolves through a link to a place
// outside cwd: the os.Root refused it, which is no candidates, not a failure.
func outside(cwd, name string) bool {
	base, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(filepath.Join(cwd, filepath.FromSlash(name)))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(base, target)
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel)
}
