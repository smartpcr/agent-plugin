package fileref

import (
	"context"
	"io"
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
	// IgnoreFiles are the names of the ignore files honoured in every walked
	// directory (gitignore syntax), for that directory and below.
	IgnoreFiles []string `json:"ignoreFiles,omitempty"`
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
		IgnoreFiles: []string{".gitignore", ".ignore"},
	}
}

// Candidate is one path offered for a mention: slash-separated, relative to the
// workspace root, with a trailing slash for a directory.
type Candidate struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir,omitempty"`
	// Mention is the text that picking the candidate inserts.
	Mention string `json:"mention"`
}

// Index is the bounded path index of one workspace. It is built once by Build;
// a Provider rebuilds it when fs.Observed reports a change. An Index is
// immutable and safe to share.
type Index struct {
	cfg       Config
	seam      fs.FS
	root      string
	paths     []Candidate
	known     map[string]struct{}
	search    *textsearch.Index
	truncated bool
}

// walked is a directory queued by Build and the ignore rules in force there.
type walked struct {
	rel   string
	rules []rule
}

// Build walks root breadth first through the seam, skipping excluded
// directory names, paths the ignore files exclude and symbolic links, and
// keeps at most cfg.MaxEntries paths;
// Truncated reports whether any were left out. A directory that cannot be read
// is skipped; only a cancelled context fails the build.
func Build(ctx context.Context, seam fs.FS, root string, cfg Config) (*Index, error) {
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = Default().MaxEntries
	}
	if cfg.MaxResults <= 0 {
		cfg.MaxResults = Default().MaxResults
	}
	ix := &Index{cfg: cfg, seam: seam, root: root, known: map[string]struct{}{}}
	queue := []walked{{rel: "."}}
	for len(queue) > 0 && !ix.truncated {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel, rules := queue[0].rel, queue[0].rules
		queue = queue[1:]
		entries, more, err := seam.ReadDir(ctx, fs.Ref{Path: filepath.FromSlash(rel), Dir: root}, cfg.MaxEntries-len(ix.paths)+1)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		rules = readIgnores(ctx, seam, root, rel, entries, cfg.IgnoreFiles, rules)
		for _, e := range entries {
			if len(ix.paths) == cfg.MaxEntries {
				ix.truncated = true
				break
			}
			p := path.Join(rel, e.Name)
			switch e.Type {
			case fs.TypeDir:
				if slices.Contains(cfg.ExcludedDirectories, e.Name) || ignored(rules, p, true) {
					continue
				}
				ix.paths = append(ix.paths, Candidate{Path: p + "/", Dir: true, Mention: Format(p + "/")})
				queue = append(queue, walked{rel: p, rules: rules})
			case fs.TypeFile:
				if ignored(rules, p, false) {
					continue
				}
				ix.paths = append(ix.paths, Candidate{Path: p, Mention: Format(p)})
			default:
				continue
			}
			ix.known[p] = struct{}{}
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

// readIgnores is rules followed by those of the ignore files among the
// entries of directory rel, read through the seam and bounded; an unreadable
// one is skipped. The parent's slice is never appended to in place.
func readIgnores(ctx context.Context, seam fs.FS, root, rel string, entries []fs.DirEntry, names []string, rules []rule) []rule {
	present := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name == name && e.Type == fs.TypeFile })
	})
	return openIgnores(ctx, seam, root, rel, present, rules)
}

// openIgnores is rules followed by those of the named ignore files of
// directory rel; a missing or unreadable one is skipped.
func openIgnores(ctx context.Context, seam fs.FS, root, rel string, names []string, rules []rule) []rule {
	for _, name := range names {
		rc, _, err := seam.Open(ctx, fs.Ref{Path: filepath.FromSlash(path.Join(rel, name)), Dir: root})
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxIgnoreBytes))
		_ = rc.Close()
		if err != nil {
			continue
		}
		rules = append(slices.Clip(rules), parseIgnore(rel, data)...)
	}
	return rules
}

// has reports whether the slash path p (a directory without its slash) is
// indexed.
func (ix *Index) has(p string) bool {
	_, ok := ix.known[p]
	return ok
}

// Len is the number of indexed paths.
func (ix *Index) Len() int { return len(ix.paths) }

// Truncated reports whether the walk stopped at Config.MaxEntries.
func (ix *Index) Truncated() bool { return ix.truncated }

// List is ListContext without a deadline.
func (ix *Index) List(query string) ([]Candidate, bool) {
	return ix.ListContext(context.Background(), query)
}

// ListContext returns at most Config.MaxResults candidates for query, best
// first (an empty query lists paths in walk order: shallow first, by name),
// and whether the index is incomplete. When the index is truncated and query
// contains a slash, the directory it names is read live through the seam, with
// the same excluded directories and ignore files, and its entries whose name
// starts with the rest of the query come first, so a path the bound left out
// can still be offered.
func (ix *Index) ListContext(ctx context.Context, query string) ([]Candidate, bool) {
	var out []Candidate
	if strings.TrimSpace(query) == "" {
		out = slices.Clone(ix.paths[:min(len(ix.paths), ix.cfg.MaxResults)])
		return out, ix.truncated
	}
	seen := map[string]struct{}{}
	if ix.truncated && strings.Contains(query, "/") {
		for _, c := range ix.live(ctx, query) {
			if len(out) == ix.cfg.MaxResults {
				break
			}
			seen[c.Path] = struct{}{}
			out = append(out, c)
		}
	}
	for _, i := range ix.search.Search(query) {
		if len(out) == ix.cfg.MaxResults {
			break
		}
		if _, dup := seen[ix.paths[i].Path]; dup {
			continue
		}
		out = append(out, ix.paths[i])
	}
	return out, ix.truncated
}

// live is the entries of the directory named by query up to its last slash
// whose name starts (case-insensitively) with the rest, read through the seam
// and bounded by Config.MaxEntries. A directory outside the root, under an
// excluded or ignored directory, or unreadable yields none.
func (ix *Index) live(ctx context.Context, query string) []Candidate {
	if ix.seam == nil {
		return nil
	}
	cut := strings.LastIndex(query, "/")
	dir, prefix := path.Clean(strings.TrimPrefix(query[:cut], "/")), strings.ToLower(query[cut+1:])
	if dir == ".." || strings.HasPrefix(dir, "../") || strings.ContainsAny(dir, `\:`) {
		return nil
	}
	var rules []rule
	rel := "."
	if dir != "." {
		for _, name := range strings.Split(dir, "/") {
			rules = openIgnores(ctx, ix.seam, ix.root, rel, ix.cfg.IgnoreFiles, rules)
			rel = path.Join(rel, name)
			if slices.Contains(ix.cfg.ExcludedDirectories, name) || ignored(rules, rel, true) {
				return nil
			}
		}
	}
	entries, _, err := ix.seam.ReadDir(ctx, fs.Ref{Path: filepath.FromSlash(rel), Dir: ix.root}, ix.cfg.MaxEntries)
	if err != nil {
		return nil
	}
	rules = readIgnores(ctx, ix.seam, ix.root, rel, entries, ix.cfg.IgnoreFiles, rules)
	var out []Candidate
	for _, e := range entries {
		if !strings.HasPrefix(strings.ToLower(e.Name), prefix) {
			continue
		}
		p := path.Join(rel, e.Name)
		switch e.Type {
		case fs.TypeDir:
			if slices.Contains(ix.cfg.ExcludedDirectories, e.Name) || ignored(rules, p, true) {
				continue
			}
			out = append(out, Candidate{Path: p + "/", Dir: true, Mention: Format(p + "/")})
		case fs.TypeFile:
			if ignored(rules, p, false) {
				continue
			}
			out = append(out, Candidate{Path: p, Mention: Format(p)})
		}
	}
	return out
}
