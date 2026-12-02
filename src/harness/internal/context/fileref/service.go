package fileref

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Key is the file-reference service (UP-SVC-fileReferences, DH-D-CONTEXT-4):
// its one method, List, ranks the mention candidates of a workspace directory.
var Key = cordis.NewServiceKey[*Service]("context.fileref")

// MaxRoots bounds the directories a Service keeps an index of; listing one more
// drops the least recently listed.
const MaxRoots = 8

// Listing is the answer of List.
type Listing struct {
	Candidates []Candidate `json:"candidates"`
	// Truncated says the index stopped at its bound, so a path missing from
	// the candidates may still exist.
	Truncated bool `json:"truncated"`
}

// Service is the one local file-reference component over the filesystem seam
// of the workspace (DH-ADR-CONTEXT-9): one Provider per directory listed, each
// kept current from the fs.Observed notices the Service follows. The caller
// names the directory on every List (a session's working directory as it is
// now), so a change of directory lists the new one, never a stale index.
type Service struct {
	seam fs.FS
	cfg  Config

	mu sync.Mutex
	// roots are the providers, least recently listed first.
	roots []*Provider
}

// NewService is the service over seam with cfg.
func NewService(seam fs.FS, cfg Config) (*Service, error) {
	if seam == nil {
		return nil, errors.New("fileref: the service needs the filesystem seam")
	}
	return &Service{seam: seam, cfg: cfg}, nil
}

// Mount follows fs.Observed in ctx for as long as ctx's fiber lives.
func (s *Service) Mount(ctx *cordis.Context) error {
	_, err := fs.Observed.On(ctx, func(_ *cordis.Context, o fs.Observation) error {
		s.Observe(o)
		return nil
	})
	return err
}

// Observe applies one observation to every directory's provider.
func (s *Service) Observe(o fs.Observation) {
	s.mu.Lock()
	ps := slices.Clone(s.roots)
	s.mu.Unlock()
	for _, p := range ps {
		p.Observe(o)
	}
}

// List is the candidates for query under the absolute directory root.
func (s *Service) List(ctx context.Context, root, query string) (Listing, error) {
	p, err := s.provider(root)
	if err != nil {
		return Listing{}, err
	}
	ix, err := p.Index(ctx)
	if err != nil {
		return Listing{}, err
	}
	c, truncated := ix.List(query)
	if c == nil {
		c = []Candidate{}
	}
	return Listing{Candidates: c, Truncated: truncated}, nil
}

// provider is root's provider, made most recently listed.
func (s *Service) provider(root string) (*Provider, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("fileref: the listed directory must be absolute")
	}
	root = filepath.Clean(root)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, p := range s.roots {
		if p.root == root {
			s.roots = append(slices.Delete(s.roots, i, i+1), p)
			return p, nil
		}
	}
	p, err := NewProvider(s.seam, root, s.cfg)
	if err != nil {
		return nil, err
	}
	if len(s.roots) == MaxRoots {
		s.roots = slices.Delete(s.roots, 0, 1)
	}
	s.roots = append(s.roots, p)
	return p, nil
}
