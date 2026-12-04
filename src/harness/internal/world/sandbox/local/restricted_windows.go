//go:build windows

package local

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

// restrictedBackend is the Windows restricted token (DH-D-SANDBOX-6): the stage
// is created, suspended in its job, under a write-restricted, Low-integrity
// token carrying exactly the SIDs of its write roots, each root granted to its
// SID through the grant journal.
type restrictedBackend struct {
	stage func(ctx context.Context, h Host, plan launch.Plan, policy sandbox.Policy, prefix []string, token uintptr) (Probe, error)
	acl   winacl.ACL

	mu      sync.Mutex
	journal *winacl.Journal
	later   func() (kv.DB, bool)
}

// RestrictedToken is the Windows backend.
func RestrictedToken() Backend { return &restrictedBackend{stage: runStageWith, acl: winacl.System{}} }

func (b *restrictedBackend) Name() sandbox.Backend { return sandbox.BackendRestrictedToken }

func (b *restrictedBackend) Custom() bool { return false }

func (b *restrictedBackend) Probe(context.Context, string) (Probe, error) {
	return Probe{}, herr.New(sandbox.CodeUnavailable, "the restricted-token probe needs the host (ProbeOn)")
}

// useDB keeps the lookup of the home database the grant journal lives in.
func (b *restrictedBackend) useDB(db func() (kv.DB, bool)) {
	b.mu.Lock()
	b.db = db
	b.mu.Unlock()
}

// grantJournal is the grant journal in the home database, opened the first time
// a grant needs it and again when the database was replaced; nil when no home
// database is provided now.
func (b *restrictedBackend) grantJournal(ctx context.Context) (*winacl.Journal, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, nil
	}
	db, ok := b.db()
	if !ok || db == nil {
		return nil, nil
	}
	if b.journal != nil && b.journalDB == db {
		return b.journal, nil
	}
	j, err := winacl.Open(ctx, db, b.acl)
	if err != nil {
		return nil, herr.Wrap(sandbox.CodePreparationFailed, err, "open the grant journal")
	}
	b.journal, b.journalDB = j, db
	return j, nil
}

// dbLater records where the home database is found once it is mounted: a
// sandbox.local loaded before it opens the grant journal at the first start
// that needs one, rather than never.
func (b *restrictedBackend) dbLater(db func() (kv.DB, bool)) {
	b.mu.Lock()
	b.later = db
	b.mu.Unlock()
}

// openJournal is the grant journal, opened from the later database when none
// was given at load; nil while there is still none.
func (b *restrictedBackend) openJournal(ctx context.Context) *winacl.Journal {
	b.mu.Lock()
	j, later := b.journal, b.later
	b.mu.Unlock()
	if j != nil || later == nil {
		return j
	}
	db, ok := later()
	if !ok || db == nil {
		return nil
	}
	if err := b.useDB(ctx, db); err != nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.journal
}

// ProbeOn runs a probe stage under a token with no roots: it may write nowhere,
// so the canary must be refused. Nothing is granted.
func (b *restrictedBackend) ProbeOn(ctx context.Context, h Host, canary string) (Probe, error) {
	p, err := probePolicy()
	if err != nil {
		return Probe{}, err
	}
	tok, err := winacl.RestrictedToken(nil)
	if err != nil {
		return Probe{}, herr.Wrap(sandbox.CodeUnavailable, err, "build a restricted token")
	}
	defer tok.Close()
	return b.stage(ctx, h, launch.Plan{Kind: launch.Confined, Backend: sandbox.BackendRestrictedToken, Canary: canary, Home: h.Home}, p, nil, uintptr(tok))
}

// Prefix is nil: the token, not an outside program, confines the stage.
func (b *restrictedBackend) Prefix(Host, sandbox.Policy, string) ([]string, error) { return nil, nil }

// Token grants the start's roots and builds its token. A token cannot restrict
// sockets, so a network-denied policy is refused (sandbox/network-unenforceable).
// The session scratch is the harness's own and is granted without asking; any
// other root must already have been granted with its owner's consent (`dsh
// sandbox prepare`): there is nobody to ask here, so a first grant is refused
// (sandbox/consent-denied) and no access list is changed. The tool endpoint's
// directory is the harness's own too: it is granted without asking, with
// winacl.Connect rights (connect to the socket, nothing else), so a confined
// script can call tools back. The home's secrets/ and run/ are sealed first
// (winacl.SealHome): the start can neither read the store nor connect to a
// socket there.
func (b *restrictedBackend) Token(ctx context.Context, h Host, p sandbox.Policy, _ string) (uintptr, func(), error) {
	if !p.Network() {
		return 0, nil, herr.New(sandbox.CodeNetworkUnenforceable,
			"the policy denies the network, which a Windows restricted token cannot enforce; it was not started")
	}
	if err := b.placeEndpoint(h, p); err != nil {
		return 0, nil, err
	}
	if h.Home != "" {
		if err := winacl.SealHome(filepath.Join(h.Home, home.SecretsDir), filepath.Join(h.Home, home.RunDir)); err != nil {
			return 0, nil, herr.Wrap(sandbox.CodePreparationFailed, err, "seal the harness home")
		}
	}
	roots := p.WriteRoots()
	j := b.openJournal(ctx)
	var want []winacl.Root
	var sids []string
	helper := false
	if len(roots) > 0 || p.Endpoint() != "" {
		var err error
		if j, err = b.grantJournal(ctx); err != nil {
			return 0, nil, err
		}
		if j == nil {
			return 0, nil, herr.New(sandbox.CodeUnavailable, "no grant journal (the home database is not open); a write root or the tool endpoint cannot be granted")
		}
	}
	if len(roots) > 0 {
		rows, err := j.Rows(ctx)
		if err != nil {
			return 0, nil, herr.Wrap(sandbox.CodePreparationFailed, err, "read the grant journal")
		}
		granted := map[string]bool{}
		for _, g := range rows {
			if g.State == winacl.Applied {
				granted[g.SID] = true
			}
		}
		var unasked []string
		for _, r := range roots {
			path, err := b.acl.Canonical(r.Path)
			if err != nil {
				return 0, nil, herr.Wrap(sandbox.CodePreparationFailed, err, "resolve write root "+r.Path)
			}
			sid := winacl.RootSID(path)
			owner := winacl.OwnerRoot
			if r.Source == sandbox.SourceScratch || r.Source == sandbox.SourceHelperOwned {
				owner = winacl.OwnerScratch
				helper = helper || r.Source == sandbox.SourceHelperOwned
			} else if !granted[sid] {
				unasked = append(unasked, path)
			}
			want = append(want, winacl.Root{Path: path, Owner: owner})
			sids = append(sids, sid)
		}
		if len(unasked) > 0 {
			return 0, nil, herr.Newf(sandbox.CodeConsentDenied,
				"write root %s has never been granted to the sandbox and nobody can consent to changing its access list here; run `dsh sandbox prepare` for it first. Nothing was changed",
				strings.Join(unasked, ", "))
		}
	}
	if ep := p.Endpoint(); ep != "" {
		path, err := b.acl.Canonical(ep)
		if err != nil {
			return 0, nil, herr.Wrap(sandbox.CodePreparationFailed, err, "resolve the tool endpoint "+ep)
		}
		want = append(want, winacl.Root{Path: path, Owner: winacl.OwnerEndpoint})
		sids = append(sids, winacl.RootSID(path))
	}
	if len(want) > 0 {
		if _, err := j.Apply(ctx, want); err != nil {
			return 0, nil, err
		}
	}
	mint := winacl.RestrictedToken
	if helper {
		// A helper the harness starts in its own directory (LibreOffice, a
		// plugin's interpreter) gets the token native runtimes can start under.
		mint = winacl.HelperToken
	}
	tok, err := mint(sids)
	if err != nil {
		return 0, nil, herr.Wrap(sandbox.CodeLaunchFailed, err, "build the start's restricted token")
	}
	return uintptr(tok), func() { _ = tok.Close() }, nil
}

// placeEndpoint refuses (sandbox/invalid-root), before any label or access list
// is changed, a tool endpoint directory that is, holds or lies inside the
// home's secrets/ or run/, or that is or lies inside a write root
// (sandbox-ssh.md §6.2): its Connect grant would replace the secrets' seal with
// the Low label, and a root's inherited write grant would make the socket
// replaceable. Paths are compared as written and canonical, so a junction or a
// link to one of them is the same directory. A path that cannot be resolved
// refuses the start (sandbox/preparation-failed): disjointness is never assumed.
func (b *restrictedBackend) placeEndpoint(h Host, p sandbox.Policy) error {
	ep := p.Endpoint()
	if ep == "" {
		return nil
	}
	eps, err := b.forms(ep)
	if err != nil {
		return err
	}
	refuse := func(what string) error {
		return herr.Newf(sandbox.CodeInvalidRoot,
			"tool endpoint directory %s overlaps %s; it must lie outside the home's secrets/ and run/ and every write root. Nothing was changed", ep, what)
	}
	if h.Home != "" {
		for _, d := range []string{home.SecretsDir, home.RunDir} {
			dir := filepath.Join(h.Home, d)
			dirs, err := b.forms(dir)
			if err != nil {
				return err
			}
			for _, s := range dirs {
				for _, e := range eps {
					if within(s, e) || within(e, s) {
						return refuse(dir)
					}
				}
			}
		}
	}
	for _, r := range p.WriteRoots() {
		roots, err := b.forms(r.Path)
		if err != nil {
			return err
		}
		for _, rp := range roots {
			for _, e := range eps {
				if within(rp, e) {
					return refuse("write root " + r.Path)
				}
			}
		}
	}
	return nil
}

// forms is path as written and, when it differs, canonical. A path that does
// not exist yet is its nearest existing ancestor's canonical name with the
// rest appended; any other failure (access denied, a junction loop, an I/O
// error) is an error.
func (b *restrictedBackend) forms(path string) ([]string, error) {
	clean := filepath.Clean(path)
	c, err := b.canonical(clean)
	if err != nil {
		return nil, herr.Wrap(sandbox.CodePreparationFailed, err,
			"cannot resolve "+path+" to check where the tool endpoint lies; nothing was changed")
	}
	if strings.EqualFold(c, clean) {
		return []string{clean}, nil
	}
	return []string{clean, c}, nil
}

func (b *restrictedBackend) canonical(p string) (string, error) {
	c, err := b.acl.Canonical(p)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return c, err
	}
	parent := filepath.Dir(p)
	if parent == p {
		return "", err
	}
	rp, err := b.canonical(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(rp, filepath.Base(p)), nil
}
