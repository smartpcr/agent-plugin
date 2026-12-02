// Package install puts the dsh helper on a remote host over the operator's
// OpenSSH client (DH-D-SANDBOX-8, C119) and keeps a receipt of each install in
// the home's dsh.db.
//
// Host trust is the operator's: every ssh child runs with BatchMode=yes and
// StrictHostKeyChecking=yes, so a host missing from known_hosts, or whose key
// changed, fails with ssh/connect-failed quoting ssh, and nothing is uploaded.
// The upload goes to a temporary file beside the helper, then mv -f, so a cut
// connection never leaves a half-written helper at its path; the helper is then
// read back with sha256sum and must match the local digest before the receipt
// is written.
package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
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
}

// Receipts is the durable list of receipts, one per host.
type Receipts struct {
	ns *kv.Namespace[Receipt]
}

// OpenReceipts opens the receipts in db.
func OpenReceipts(ctx context.Context, db kv.DB) (*Receipts, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[Receipt]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &Receipts{ns: ns}, nil
}

// Get is the receipt of host.
func (r *Receipts) Get(host string) (Receipt, bool, error) { return r.ns.Get(host) }

// Hosts are the hosts with a receipt.
func (r *Receipts) Hosts() []string { return r.ns.Keys() }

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
}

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
	put := "mkdir -p " + q(path.Dir(cfg.HelperPath)) + " && cat > " + q(tmp) + " && chmod 700 " + q(tmp) + " && mv -f " + q(tmp) + " " + q(cfg.HelperPath)
	if _, err := ssh.Exec(ctx, cfg, put, bytes.NewReader(body)); err != nil {
		return Receipt{}, err
	}
	back, err := ssh.Exec(ctx, cfg, "sha256sum "+q(cfg.HelperPath)+" 2>/dev/null || shasum -a 256 "+q(cfg.HelperPath), nil)
	if err != nil {
		return Receipt{}, err
	}
	if got := strings.Fields(string(back)); len(got) == 0 || !strings.EqualFold(got[0], digest) {
		return Receipt{}, herr.Newf(ssh.ReasonHelperMismatch, "the helper read back from %s:%s does not match the upload (sha256 %s): %q", cfg.Host, cfg.HelperPath, digest, strings.TrimSpace(string(back)))
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	rc := Receipt{Host: cfg.Host, HelperPath: cfg.HelperPath, Digest: digest, OS: goos, Arch: goarch, InstalledAt: now().UTC()}
	if o.Receipts != nil {
		if err := o.Receipts.put(ctx, rc); err != nil {
			return Receipt{}, err
		}
	}
	return rc, nil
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
