package sessions

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// Bounds of a file completion: entries read from one directory, and
// candidates answered.
const (
	maxReadEntries = 1000
	maxCandidates  = 50
)

// WorkspaceFiles is the FileSource over the host filesystem: the candidates of
// a prefix are the entries of its directory, under the session's working
// directory, whose name starts with the prefix's last segment. The directory
// is opened through an os.Root at the working directory, so neither ".." nor a
// link leads outside it; a directory is suffixed "/".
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
	if strings.HasPrefix(prefix, "/") || !fs.ValidPath(clean) {
		return []string{}, nil
	}
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(clean)
	if err != nil {
		// A directory that is not there, or not inside cwd, has no candidates.
		return []string{}, nil
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(maxReadEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return []string{}, nil
	}
	out := []string{}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), name) {
			continue
		}
		c := dir + e.Name()
		if e.IsDir() {
			c += "/"
		}
		out = append(out, c)
	}
	slices.Sort(out)
	if len(out) > maxCandidates {
		out = out[:maxCandidates]
	}
	return out, nil
}
