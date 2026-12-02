package fileref

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/textsearch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Config is fileref.Config (UP-CFG-dsh-file-reference-local).
type Config struct {
	// MaxResults bounds the candidates of one List.
	MaxResults int `json:"maxResults,omitempty"`
	// MaxEntries bounds the paths the index holds.
	MaxEntries int `json:"maxEntries,omitempty"`
	// ExcludedDirectories are directory names never walked.
	ExcludedDirectories []string `json:"excludedDirectories,omitempty"`
}

// Default is the configuration with its defaults.
func Default() Config {
	return Config{
		MaxResults: 20,
		MaxEntries: 50000,
		ExcludedDirectories: []string{
			".git", ".hg", ".svn", "node_modules", ".venv", "venv", "__pycache__",
			"dist", "build", "target", "bin", "obj", ".next", ".cache",
		},
	}
}

// Candidate is one path offered for a mention: slash-separated, relative to the
// workspace root, with a trailing slash for a directory.
type Candidate struct {
	Path string
	Dir  bool
	// Mention is the text that picking the candidate inserts.
	Mention string
}

// Index is the bounded path index of one workspace. It is built once by Build;
// a caller rebuilds it when the workspace changes (the fs.Observed update is
// the provider's, not this value's). An Index is immutable and safe to share.
type Index struct {
	cfg       Config
	paths     []Candidate
	search    *textsearch.Index
	truncated bool
}

// Build walks root breadth first through the seam, skipping excluded
// directory names and symbolic links, and keeps at most cfg.MaxEntries paths;
// Truncated reports whether any were left out. A directory that cannot be read
// is skipped; only a cancelled context fails the build.
func Build(ctx context.Context, seam fs.FS, root string, cfg Config) (*Index, error) {
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = Default().MaxEntries
	}
	if cfg.MaxResults <= 0 {
		cfg.MaxResults = Default().MaxResults
	}
	ix := &Index{cfg: cfg}
	queue := []string{"."}
	for len(queue) > 0 && !ix.truncated {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel := queue[0]
		queue = queue[1:]
		entries, more, err := seam.ReadDir(ctx, fs.Ref{Path: filepath.FromSlash(rel), Dir: root}, cfg.MaxEntries-len(ix.paths)+1)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		for _, e := range entries {
			if len(ix.paths) == cfg.MaxEntries {
				ix.truncated = true
				break
			}
			p := path.Join(rel, e.Name)
			switch e.Type {
			case fs.TypeDir:
				if slices.Contains(cfg.ExcludedDirectories, e.Name) {
					continue
				}
				ix.paths = append(ix.paths, Candidate{Path: p + "/", Dir: true, Mention: Format(p + "/")})
				queue = append(queue, p)
			case fs.TypeFile:
				ix.paths = append(ix.paths, Candidate{Path: p, Mention: Format(p)})
			}
		}
		if more {
			ix.truncated = true
		}
	}
	keys := make([]textsearch.Keys, len(ix.paths))
	for i, c := range ix.paths {
		keys[i] = textsearch.Keys{Fuzzy: []string{path.Base(strings.TrimSuffix(c.Path, "/"))}, Substring: []string{c.Path}}
	}
	ix.search = textsearch.New(keys)
	return ix, nil
}

// Len is the number of indexed paths.
func (ix *Index) Len() int { return len(ix.paths) }

// Truncated reports whether the walk stopped at Config.MaxEntries.
func (ix *Index) Truncated() bool { return ix.truncated }

// List returns at most Config.MaxResults candidates for query, best first (an
// empty query lists paths in walk order: shallow first, by name), and whether
// the index is incomplete.
func (ix *Index) List(query string) ([]Candidate, bool) {
	var out []Candidate
	if strings.TrimSpace(query) == "" {
		out = ix.paths[:min(len(ix.paths), ix.cfg.MaxResults)]
	} else {
		for _, i := range ix.search.Search(query) {
			if len(out) == ix.cfg.MaxResults {
				break
			}
			out = append(out, ix.paths[i])
		}
	}
	return slices.Clone(out), ix.truncated
}
