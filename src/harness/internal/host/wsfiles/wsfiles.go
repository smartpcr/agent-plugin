// Package wsfiles reads the files a session can read for the browser (C150,
// DH-D-API-9): bounded listing, line-paged text, download and literal search
// over the filesystem seam of the session's world. Every read is bounded by
// Config; nothing here writes. Listing and search stay inside the session's
// directory; a reader from Outside also reads a named absolute path where the
// filesystem backend allows it (api.md, Workspace files).
package wsfiles

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Config bounds every read (UP-CFG-dsh-api-workspace-files).
type Config struct {
	MaxBytes     int64 `json:"maxBytes,omitempty"`
	MaxFileBytes int64 `json:"maxFileBytes,omitempty"`
	MaxLines     int   `json:"maxLines,omitempty"`
	MaxEntries   int   `json:"maxEntries,omitempty"`
	// Poll is how often Watch compares a file by Stat where no watch covers it.
	Poll   time.Duration `json:"poll,omitempty"`
	Search SearchConfig  `json:"search,omitempty"`
}

// SearchConfig bounds one search.
type SearchConfig struct {
	MaxResults int           `json:"maxResults,omitempty"`
	MaxEntries int           `json:"maxEntries,omitempty"`
	Timeout    time.Duration `json:"timeout,omitempty"`
}

func orDefault[T int | int64 | time.Duration](v, d T) T {
	if v <= 0 {
		return d
	}
	return v
}

// Validate refuses a page budget under one rune: a page of a multi-byte rune
// could not hold it.
func (c Config) Validate() error {
	if c.MaxBytes > 0 && c.MaxBytes < utf8.UTFMax {
		return fmt.Errorf("wsfiles: maxBytes %d is under one rune (%d bytes)", c.MaxBytes, utf8.UTFMax)
	}
	return nil
}

func (c Config) withDefaults() Config {
	c.MaxBytes = orDefault(c.MaxBytes, 2<<20)
	c.MaxFileBytes = orDefault(c.MaxFileBytes, 32<<20)
	c.MaxLines = orDefault(c.MaxLines, 5000)
	c.MaxEntries = orDefault(c.MaxEntries, 2000)
	c.Poll = orDefault(c.Poll, time.Second)
	c.Search.MaxResults = orDefault(c.Search.MaxResults, 512)
	c.Search.MaxEntries = orDefault(c.Search.MaxEntries, 100_000)
	c.Search.Timeout = orDefault(c.Search.Timeout, 30*time.Second)
	return c
}

// Entry is one row of a listing.
type Entry struct {
	Name   string      `json:"name"`
	Type   fs.FileType `json:"type"`
	Size   int64       `json:"size"`
	Hidden bool        `json:"hidden,omitempty"`
}

// Listing is a directory cut at MaxEntries: More says entries were left out.
// Its rows are sorted by name whatever order the provider gave.
type Listing struct {
	Dir     string  `json:"dir"`
	Entries []Entry `json:"entries"`
	More    bool    `json:"more,omitempty"`
}

// Line is one line of a page; Cut says a giant line was cut at MaxBytes.
type Line struct {
	N int `json:"n"`
	// Col is the byte offset in the line where Text starts: nonzero for the
	// continuation of a giant line.
	Col  int    `json:"col,omitempty"`
	Text string `json:"text"`
	Cut  bool   `json:"cut,omitempty"`
}

// Text is a page of a text file from line From, with the file's line total.
type Text struct {
	Path  string `json:"path"`
	From  int    `json:"from"`
	Lines []Line `json:"lines"`
	Total int    `json:"total"`
	More  bool   `json:"more,omitempty"`
	// NextLine and NextCol are where the next page starts when More: a cut
	// line's next segment, or the next line at column 0.
	NextLine int    `json:"nextLine,omitempty"`
	NextCol  int    `json:"nextCol,omitempty"`
	Size     int64  `json:"size"`
	Version  string `json:"version"`
	// Changed says the file changed while it was read (api.md §6.3): Version is
	// the version it ended at, which the lines may not match.
	Changed bool `json:"changed,omitempty"`
}

// Download is a whole file for a ranged, conditional answer.
type Download struct {
	Name string
	ETag string
	Body *bytes.Reader
	// Changed says the file changed while it was read; ETag is then empty, as
	// the bytes match no version.
	Changed bool
	// Version is the version of the bytes in Body: the one read, zero when
	// Changed. A caller that resolved the file earlier compares it to learn
	// whether these are the bytes it resolved.
	Version fs.Version
}

// Hit is a search result: Line 0 is a match on the path itself, Dir when that
// path is a directory.
type Hit struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text,omitempty"`
	Dir  bool   `json:"dir,omitempty"`
}

// SearchOptions are a search's choices.
type SearchOptions struct {
	// Hidden includes dot-files and dot-directories.
	Hidden bool
	// Exclude are literal path substrings left out.
	Exclude []string
}

// Results are a search's hits; More says a bound stopped it.
type Results struct {
	Hits []Hit `json:"hits"`
	More bool  `json:"more,omitempty"`
	// Unread counts the directories and files under the root that could not be
	// read: the results are partial when it is nonzero.
	Unread int `json:"unread,omitempty"`
}

// Service is the session file reader over one filesystem provider.
type Service struct {
	fs  fs.FS
	cfg Config
	// outside lets Text and Open name an absolute path the backend may read.
	outside bool
	engine  watch.Engine
}

// Key is the service host.wsfiles provides.
var Key = cordis.NewServiceKey[*Service]("host.wsfiles")

// New is a Service over f bounded by cfg; zero fields take the defaults.
func New(f fs.FS, cfg Config) *Service { return &Service{fs: f, cfg: cfg.withDefaults()} }

// Outside is a reader whose named reads (Text, Open) also take an absolute
// path, under the filesystem backend's own read authority instead of the
// session directory's fence; a final symbolic link is still refused, and List
// and Search stay fenced. It is the owner's: the person reads their own files.
func (s *Service) Outside() *Service {
	c := *s
	c.outside = true
	return &c
}

// named is the path a named read reads: an absolute one as the backend
// resolves it, for an Outside reader, else the fenced path.
func (s *Service) named(ctx context.Context, root, p string) (string, error) {
	if s.outside && filepath.IsAbs(p) && !strings.ContainsRune(p, 0) {
		return filepath.Clean(p), nil
	}
	return s.fence(ctx, root, p)
}

// Config is the effective bounds.
func (s *Service) Config() Config { return s.cfg }

func ref(root, p string, noFollow bool) fs.Ref {
	if p == "" {
		p = "."
	}
	return fs.Ref{Path: p, Dir: root, NoFollowFinal: noFollow}
}

// fence answers p cleaned and relative to root, refusing an absolute path, a
// climb out of root and a path through any symbolic link: the browser reads
// the session's tree and nothing a link leads out of it to.
func (s *Service) fence(ctx context.Context, root, p string) (string, error) {
	slashed := strings.ReplaceAll(p, "\\", "/")
	c := path.Clean("/" + slashed)[1:]
	if path.IsAbs(slashed) || filepath.IsAbs(p) || filepath.VolumeName(p) != "" || slices.Contains(strings.Split(slashed, "/"), "..") {
		return "", herr.Newf(fs.CodeInvalidPath, "%q is not a path inside the session's directory", p)
	}
	if c == "" {
		return ".", nil
	}
	parts := strings.Split(c, "/")
	for i := range parts {
		info, err := s.fs.Stat(ctx, ref(root, strings.Join(parts[:i+1], "/"), true))
		if err != nil {
			return "", err
		}
		if info.Exists && info.Type == fs.TypeSymlink {
			return "", herr.Newf(fs.CodeSandboxDenied, "%s goes through a symbolic link", p)
		}
	}
	return c, nil
}

// Stat describes p under root without following a final link.
func (s *Service) Stat(ctx context.Context, root, p string) (fs.Info, error) {
	p, err := s.fence(ctx, root, p)
	if err != nil {
		return fs.Info{}, err
	}
	return s.stat(ctx, root, p)
}

func (s *Service) stat(ctx context.Context, root, p string) (fs.Info, error) {
	info, err := s.fs.Stat(ctx, ref(root, p, true))
	if err == nil && !info.Exists {
		err = herr.Newf(fs.CodeNotFound, "%s does not exist", p)
	}
	return info, err
}

// List lists dir, asking the provider for MaxEntries plus one and never more.
func (s *Service) List(ctx context.Context, root, dir string) (Listing, error) {
	dir, err := s.fence(ctx, root, dir)
	if err != nil {
		return Listing{}, err
	}
	raw, truncated, err := s.fs.ReadDir(ctx, ref(root, dir, false), s.cfg.MaxEntries+1)
	if err != nil {
		return Listing{}, err
	}
	out := Listing{Dir: dir, More: truncated || len(raw) > s.cfg.MaxEntries, Entries: []Entry{}}
	for _, e := range raw[:min(len(raw), s.cfg.MaxEntries)] {
		out.Entries = append(out.Entries, Entry{Name: e.Name, Type: e.Type, Size: e.Size, Hidden: strings.HasPrefix(e.Name, ".")})
	}
	slices.SortFunc(out.Entries, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// read reads the fenced regular file p (a final link refused) whole, up to
// limit. changed says a Stat after the read found another version than the
// open's; info is then the version the file ended at.
func (s *Service) read(ctx context.Context, root, p string, limit int64) (data []byte, info fs.Info, changed bool, err error) {
	info, err = s.stat(ctx, root, p)
	if err != nil {
		return nil, info, false, err
	}
	if info.Type != fs.TypeFile {
		return nil, info, false, herr.Newf(fs.CodeNotRegularFile, "%s is a %s, not a regular file", p, info.Type)
	}
	if info.Size > limit {
		return nil, info, false, herr.Newf(fs.CodeTooLarge, "%s is %d bytes, over the %d byte bound", p, info.Size, limit)
	}
	var rc io.ReadCloser
	if b, ok := s.fs.(fs.BoundedOpener); ok {
		rc, info, err = b.OpenBounded(ctx, ref(root, p, true), "", limit+1)
	} else {
		rc, info, err = s.fs.Open(ctx, ref(root, p, true))
	}
	if err != nil {
		return nil, info, false, err
	}
	defer rc.Close()
	data, err = io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, info, false, herr.Wrap(fs.CodeIO, err, "the file cannot be read")
	}
	if int64(len(data)) > limit {
		return nil, info, false, herr.Newf(fs.CodeTooLarge, "%s grew over the %d byte bound", p, limit)
	}
	// A provider may stream the file: one that changed under the read is told
	// apart by a later Stat, compared on what both versions carry.
	after, err := s.fs.Stat(ctx, ref(root, p, true))
	switch {
	case herr.Kind(err) == fs.CodeNotFound || (err == nil && !after.Exists):
		// Removed under the read: it ended at no version.
		info.Version, changed = fs.Version{}, true
	case err != nil:
		// Unverified bytes are not answered as if they were stable.
		if herr.Kind(err) == "" {
			err = herr.Wrap(fs.CodeIO, err, "the file could not be checked after its read")
		}
		return nil, info, false, err
	case comparable(info.Version, after.Version) && !info.Version.Same(after.Version):
		info, changed = after, true
	}
	return data, info, changed, nil
}

// comparable reports whether a and b carry a common token Same can decide on.
func comparable(a, b fs.Version) bool {
	return (a.HasDigest && b.HasDigest) || (a.Meta != "" && b.Meta != "")
}

func isText(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8192)], 0) < 0 && utf8.Valid(data)
}

func version(info fs.Info) string {
	if info.Version.HasDigest {
		return hex.EncodeToString(info.Version.Digest[:])
	}
	return hex.EncodeToString([]byte(info.Version.Meta))
}

// Text answers a page of the text file p from line from (1-based) and byte col
// of that line: at most MaxLines lines and MaxBytes of text, a longer line cut
// at a rune boundary, and the line total. NextLine and NextCol resume a cut line
// where it stopped, so a giant line reads in segments.
func (s *Service) Text(ctx context.Context, root, p string, from, col int) (Text, error) {
	p, err := s.named(ctx, root, p)
	if err != nil {
		return Text{}, err
	}
	data, info, changed, err := s.read(ctx, root, p, s.cfg.MaxFileBytes)
	if err != nil {
		return Text{}, err
	}
	if !isText(data) {
		return Text{}, herr.Newf(fs.CodeNotText, "%s is not text", p)
	}
	from = max(from, 1)
	lines := strings.SplitAfter(string(data), "\n")
	if n := len(lines); lines[n-1] == "" {
		lines = lines[:n-1]
	}
	out := Text{Path: p, From: from, Total: len(lines), Size: int64(len(data)), Version: version(info), Changed: changed, Lines: []Line{}}
	budget := s.cfg.MaxBytes
	for i := from - 1; i < len(lines); i++ {
		if len(out.Lines) == s.cfg.MaxLines || budget <= 0 {
			out.More, out.NextLine = true, i+1
			break
		}
		l := Line{N: i + 1, Text: strings.TrimRight(lines[i], "\r\n")}
		if i == from-1 && col > 0 {
			l.Col = min(col, len(l.Text))
			for l.Col > 0 && l.Col < len(l.Text) && !utf8.RuneStart(l.Text[l.Col]) {
				l.Col--
			}
			l.Text = l.Text[l.Col:]
		}
		if int64(len(l.Text)) > budget {
			cut := int(budget)
			for cut > 0 && !utf8.RuneStart(l.Text[cut]) {
				cut--
			}
			if cut == 0 && len(out.Lines) == 0 {
				_, n := utf8.DecodeRuneInString(l.Text)
				return Text{}, herr.Newf(fs.CodeTooLarge, "%s: a %d-byte rune is over the %d-byte page budget", p, n, s.cfg.MaxBytes)
			}
			if cut > 0 {
				out.Lines = append(out.Lines, Line{N: l.N, Col: l.Col, Text: l.Text[:cut], Cut: true})
			}
			out.More, out.NextLine, out.NextCol = true, l.N, l.Col+cut
			break
		}
		budget -= int64(len(l.Text))
		out.Lines = append(out.Lines, l)
	}
	return out, nil
}

// Open reads the regular file p whole, up to MaxFileBytes, for a download.
func (s *Service) Open(ctx context.Context, root, p string) (Download, error) {
	p, err := s.named(ctx, root, p)
	if err != nil {
		return Download{}, err
	}
	data, info, changed, err := s.read(ctx, root, p, s.cfg.MaxFileBytes)
	if err != nil {
		return Download{}, err
	}
	d := Download{Name: path.Base(strings.ReplaceAll(p, "\\", "/")), Body: bytes.NewReader(data), Changed: changed}
	if !changed {
		d.ETag, d.Version = `"`+version(info)+`"`, info.Version
	}
	return d, nil
}

// Search finds q literally in the paths and text lines under root,
// breadth-first, visiting at most Search.MaxEntries entries, answering at most
// Search.MaxResults hits and stopping at Search.Timeout.
func (s *Service) Search(ctx context.Context, root, q string, o SearchOptions) (Results, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Search.Timeout)
	defer cancel()
	res := Results{Hits: []Hit{}}
	if q == "" {
		return res, nil
	}
	queue, visited := []string{""}, 0
	hit := func(h Hit) bool {
		if len(res.Hits) == s.cfg.Search.MaxResults {
			res.More = true
			return false
		}
		res.Hits = append(res.Hits, h)
		return true
	}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		entries, _, err := s.fs.ReadDir(ctx, ref(root, dir, false), s.cfg.Search.MaxEntries-visited+1)
		if ctx.Err() != nil {
			res.More = true
			return res, nil
		}
		if err != nil && dir == "" {
			return Results{}, err
		}
		if err != nil {
			res.Unread++
			continue
		}
		for _, e := range entries {
			if visited++; visited > s.cfg.Search.MaxEntries {
				res.More = true
				return res, nil
			}
			rel := path.Join(dir, e.Name)
			if (!o.Hidden && strings.HasPrefix(e.Name, ".")) || slices.ContainsFunc(o.Exclude, func(x string) bool { return x != "" && strings.Contains(rel, x) }) {
				continue
			}
			if strings.Contains(e.Name, q) && !hit(Hit{Path: rel, Dir: e.Type == fs.TypeDir}) {
				return res, nil
			}
			switch {
			case e.Type == fs.TypeDir:
				queue = append(queue, rel)
			case e.Type == fs.TypeFile && e.Size <= s.cfg.MaxBytes:
				data, _, _, err := s.read(ctx, root, rel, s.cfg.MaxBytes)
				if err != nil {
					res.Unread++
					continue
				}
				if !isText(data) {
					continue
				}
				for i, line := range strings.Split(string(data), "\n") {
					if strings.Contains(line, q) && !hit(Hit{Path: rel, Line: i + 1, Text: strings.TrimRight(line, "\r")}) {
						return res, nil
					}
				}
			}
		}
	}
	return res, nil
}
