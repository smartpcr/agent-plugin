// Package install puts the dsh helper on a remote host over the operator's
// OpenSSH client (DH-D-SANDBOX-8, C119) and keeps a receipt of each install in
// the home's dsh.db.
//
// Host trust is the operator's: every ssh child runs with BatchMode=yes and
// StrictHostKeyChecking=yes, so a host missing from known_hosts, or whose key
// changed, fails with ssh/connect-failed quoting ssh, and nothing is uploaded.
// The upload goes to a temporary file beside the helper, which is read back with
// sha256sum and must match the local digest before mv -f replaces the helper, so
// a cut or short upload never touches an installed helper; the staged file is
// removed on failure. The helper is read back again before the receipt is
// written.
package install

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
)

// Namespace is the kv namespace of the install receipts, keyed by host alias.
const Namespace = "ssh.install-receipts"

// Receipt is one install: which helper, of which digest, is on which host.
type Receipt struct {
	Host        string    `json:"host"`
	HelperPath  string    `json:"helperPath"`
	Digest      string    `json:"digest"`
	OS          string    `json:"os"`
	Arch        string    `json:"arch"`
	InstalledAt time.Time `json:"installedAt"`
	// Owner is this home's name on the host, the alias plus the home ID
	// (Owner): the helper files its cleanup receipts under it, so another home
	// using the same alias, or this home under another alias, never reads or
	// acknowledges them.
	Owner string `json:"owner,omitempty"`
	// Former are the owners this receipt had before Owner, newest last (at
	// most ssh.MaxFormerOwners): every hello has the helper re-file their
	// pending receipts under Owner, so changing the owner never strands them.
	Former []string `json:"former,omitempty"`
}

// Pin returns cfg bound to the installed helper: its path, its digest, which
// the connection's hello must announce (ssh/helper-mismatch otherwise), and
// this home's receipt owner and former owners.
func (rc Receipt) Pin(cfg ssh.Config) ssh.Config {
	cfg.HelperPath, cfg.HelperDigest, cfg.Owner, cfg.Former = rc.HelperPath, rc.Digest, rc.Owner, rc.Former
	return cfg
}

// owned returns rc with owner want; an earlier, different owner is kept in
// Former (the oldest dropped beyond ssh.MaxFormerOwners).
func (rc Receipt) owned(prev Receipt, want string) Receipt {
	former := []string{}
	for _, f := range append(append([]string{}, prev.Former...), prev.Owner) {
		if f != "" && f != want && ssh.ValidOwner(f) && !slices.Contains(former, f) {
			former = append(former, f)
		}
	}
	if n := len(former) - ssh.MaxFormerOwners; n > 0 {
		former = former[n:]
	}
	if len(former) == 0 {
		former = nil
	}
	rc.Owner, rc.Former = want, former
	return rc
}

// HomeNamespace is the kv namespace holding the home's ID (key "home").
const HomeNamespace = "ssh.home"

// home is the record of HomeNamespace.
type home struct {
	ID string `json:"id"`
}

// homeID returns the home's ID, "h" and 16 random hex digits, made and
// persisted in db the first time and the same ever after.
func homeID(ctx context.Context, db kv.DB) (string, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[home]{Namespace: HomeNamespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return "", err
	}
	var id string
	err = ns.Update(ctx, func(tx *kv.Txn[home]) error {
		h, ok, err := tx.Get("home")
		if err != nil {
			return err
		}
		if ok && h.ID != "" {
			id = h.ID
			return nil
		}
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return fmt.Errorf("make the home ID: %w", err)
		}
		id = "h" + hex.EncodeToString(b[:])
		return tx.Put("home", home{ID: id})
	})
	return id, err
}

// maxAliasInOwner bounds the readable alias part of an owner, so the owner
// (alias, digest and ID) stays within ssh.ValidOwner's 64 characters.
const maxAliasInOwner = 28

// Owner is the receipt owner of alias for the home whose ID is id: the alias,
// each character ssh.ValidOwner refuses (and "~", the receipt file's
// separator) replaced by "-" and cut to 28 characters for reading, then "."
// and the first 16 hex digits of the SHA-256 of the whole alias, so aliases
// that read alike ("u@h" and "u-h", or a shared long prefix) stay apart, then
// "." and the ID.
func Owner(alias, id string) string {
	sum := sha256.Sum256([]byte(alias))
	b := []byte(alias)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			b[i] = '-'
		}
	}
	if len(b) > maxAliasInOwner {
		b = b[:maxAliasInOwner]
	}
	if len(b) == 0 {
		b = []byte("host")
	}
	return string(b) + "." + hex.EncodeToString(sum[:8]) + "." + id
}

// Receipts is the durable list of receipts, one per host, of one home.
type Receipts struct {
	ns   *kv.Namespace[Receipt]
	home string
}

// OpenReceipts opens the receipts in db and the home's ID, made the first time.
func OpenReceipts(ctx context.Context, db kv.DB) (*Receipts, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[Receipt]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	id, err := homeID(ctx, db)
	if err != nil {
		return nil, err
	}
	return &Receipts{ns: ns, home: id}, nil
}

// HomeID is the ID of the home the receipts are in.
func (r *Receipts) HomeID() string { return r.home }

// Get is the receipt of host.
func (r *Receipts) Get(host string) (Receipt, bool, error) { return r.ns.Get(host) }

// Hosts are the hosts with a receipt.
func (r *Receipts) Hosts() []string { return r.ns.Keys() }

// Open opens the ssh world of cfg.Host pinned to its install receipt: the
// helper path and digest come from the receipt, whatever cfg says, so a host
// never installed is ssh/unavailable and a helper replaced since its install
// fails hello with ssh/helper-mismatch. The receipt owner is Owner(host, home
// ID); a receipt recorded with no owner or another one is given it, persisted,
// and the other owner is kept in Former so its pending receipts are adopted.
func (r *Receipts) Open(ctx context.Context, cfg ssh.Config, onState func(ssh.State, error)) (*ssh.Connection, Receipt, error) {
	rc, ok, err := r.Get(cfg.Host)
	if err != nil {
		return nil, Receipt{}, err
	}
	if !ok {
		return nil, Receipt{}, herr.Newf(ssh.ReasonUnavailable, "no helper is installed on %s; run `dsh ssh install %s`", cfg.Host, cfg.Host)
	}
	if rc.Digest == "" {
		return nil, rc, herr.Newf(ssh.ReasonHelperMismatch, "the install receipt of %s names no digest; run `dsh ssh install %s`", cfg.Host, cfg.Host)
	}
	if want := Owner(rc.Host, r.home); rc.Owner != want {
		rc = rc.owned(rc, want)
		if err := r.put(ctx, rc); err != nil {
			return nil, rc, err
		}
	}
	c, err := ssh.Open(rc.Pin(cfg), onState)
	return c, rc, err
}

func (r *Receipts) put(ctx context.Context, rc Receipt) error {
	return r.ns.Update(ctx, func(tx *kv.Txn[Receipt]) error { return tx.Put(rc.Host, rc) })
}

// Options is one install.
type Options struct {
	// Config names the host, the helper's remote path and the ssh program.
	Config ssh.Config
	// Binary returns the local helper build for the remote's GOOS and GOARCH.
	Binary func(goos, goarch string) (string, error)
	// Receipts, when not nil, records the install.
	Receipts *Receipts
	// Now stamps the receipt; nil is time.Now.
	Now func() time.Time
	// CleanupTimeout bounds the removal of a failed upload; zero is
	// DefaultCleanupTimeout.
	CleanupTimeout time.Duration
}

// DefaultCleanupTimeout bounds the removal of a failed upload.
const DefaultCleanupTimeout = 30 * time.Second

// Install checks the host, uploads the helper, reads it back and records the
// receipt.
func Install(ctx context.Context, o Options) (Receipt, error) {
	cfg := o.Config
	if !path.IsAbs(cfg.HelperPath) {
		return Receipt{}, herr.Newf(ssh.ReasonBadConfig, "the helper path %q is not an absolute remote path", cfg.HelperPath)
	}
	out, err := ssh.Exec(ctx, cfg, "uname -s -m", nil)
	if err != nil {
		return Receipt{}, err
	}
	goos, goarch, err := Platform(string(out))
	if err != nil {
		return Receipt{}, err
	}
	local, err := o.Binary(goos, goarch)
	if err != nil {
		return Receipt{}, err
	}
	body, err := os.ReadFile(local)
	if err != nil {
		return Receipt{}, herr.Wrap(ssh.ReasonBadConfig, err, "read the helper build")
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])

	q := ssh.ShellQuote
	tmp := cfg.HelperPath + ".dsh-upload"
	// Stage, verify the staged bytes, and only then replace the helper: a short
	// or damaged upload never reaches cfg.HelperPath.
	stage := "mkdir -p " + q(path.Dir(cfg.HelperPath)) + " && cat > " + q(tmp) + " && chmod 700 " + q(tmp)
	if _, err := ssh.Exec(ctx, cfg, stage, bytes.NewReader(body)); err != nil {
		return Receipt{}, o.discard(ctx, tmp, err)
	}
	if err := verify(ctx, cfg, tmp, digest); err != nil {
		return Receipt{}, o.discard(ctx, tmp, err)
	}
	if _, err := ssh.Exec(ctx, cfg, "mv -f "+q(tmp)+" "+q(cfg.HelperPath), nil); err != nil {
		return Receipt{}, o.discard(ctx, tmp, err)
	}
	if err := verify(ctx, cfg, cfg.HelperPath, digest); err != nil {
		return Receipt{}, err
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	rc := Receipt{Host: cfg.Host, HelperPath: cfg.HelperPath, Digest: digest, OS: goos, Arch: goarch, InstalledAt: now().UTC()}
	if o.Receipts != nil {
		// The owner depends only on the alias and the home, so a reinstall
		// keeps it and earlier receipts stay this home's.
		prev, _, err := o.Receipts.Get(cfg.Host)
		if err != nil {
			return Receipt{}, err
		}
		rc = rc.owned(prev, Owner(cfg.Host, o.Receipts.home))
		if err := o.Receipts.put(ctx, rc); err != nil {
			return Receipt{}, err
		}
	}
	return rc, nil
}

// verify reads p back on the remote and compares its SHA-256 with digest.
func verify(ctx context.Context, cfg ssh.Config, p, digest string) error {
	q := ssh.ShellQuote
	back, err := ssh.Exec(ctx, cfg, "sha256sum "+q(p)+" 2>/dev/null || shasum -a 256 "+q(p), nil)
	if err != nil {
		return err
	}
	if got := strings.Fields(string(back)); len(got) == 0 || !strings.EqualFold(got[0], digest) {
		return herr.Newf(ssh.ReasonHelperMismatch, "%s:%s read back does not match the upload (sha256 %s): %q", cfg.Host, p, digest, strings.TrimSpace(string(back)))
	}
	return nil
}

// discard removes the staged upload and returns cause, joined with the removal's
// own failure. The removal outlives ctx's cancellation, so a cancelled install
// still cleans up, but never CleanupTimeout: a remote that stopped answering
// cannot hold the install open.
func (o Options) discard(ctx context.Context, tmp string, cause error) error {
	limit := o.CleanupTimeout
	if limit <= 0 {
		limit = DefaultCleanupTimeout
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	if _, err := ssh.Exec(cctx, o.Config, "rm -f "+ssh.ShellQuote(tmp), nil); err != nil {
		return errors.Join(cause, fmt.Errorf("remove the staged upload %s:%s: %w", o.Config.Host, tmp, err))
	}
	return cause
}

// Platform maps `uname -s -m` to GOOS and GOARCH. Only Linux and macOS on amd64
// or arm64 are supported; anything else, Windows included, is
// ssh/unsupported-remote.
func Platform(uname string) (goos, goarch string, err error) {
	f := strings.Fields(uname)
	if len(f) == 2 {
		switch strings.ToLower(f[0]) {
		case "linux":
			goos = "linux"
		case "darwin":
			goos = "darwin"
		}
		switch f[1] {
		case "x86_64", "amd64":
			goarch = "amd64"
		case "aarch64", "arm64":
			goarch = "arm64"
		}
	}
	if goos == "" || goarch == "" {
		return "", "", herr.Newf(ssh.ReasonUnsupportedRemote, "the remote is %q: the helper runs on Linux or macOS, amd64 or arm64", strings.TrimSpace(uname))
	}
	return goos, goarch, nil
}
