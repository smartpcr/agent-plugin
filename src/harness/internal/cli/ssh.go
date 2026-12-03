package cli

// dsh ssh install|check|receipts (DH-D-SANDBOX-8, C119): install puts the dsh
// helper on an ssh host the operator already trusts (known_hosts, BatchMode) and
// records a receipt in the home; check connects pinned to that receipt's path
// and digest (install.Receipts.Open) and reports the cleanup receipts of lost
// helper instances (DH-ADR-SANDBOX-10).

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/install"
)

func sshCommand() *command {
	return &command{
		spec: cmdline.Spec{Name: "dsh ssh", Summary: "Install and inspect the remote helper of the ssh world"},
		children: []*command{{
			spec: cmdline.Spec{Name: "dsh ssh install", Summary: "Install the dsh helper on an ssh host and record a receipt",
				Description: "Runs the OpenSSH client in batch mode with strict host-key checking, so <host>\n" +
					"must already be in known_hosts. Checks the remote is Linux or macOS, uploads the\n" +
					"helper to a staging file, verifies its SHA-256, moves it to --path and records\n" +
					"the host, path and digest in the home. Later connections require that digest.",
				Options: []cmdline.Option{
					{Name: "path", Kind: cmdline.String, Value: "path", Help: "The helper's absolute path on the host"},
					{Name: "binary", Kind: cmdline.String, Value: "file", Help: "The dsh build for the host's platform; this binary when the platforms match"},
					{Name: "ssh", Kind: cmdline.String, Value: "program", Default: "ssh", Help: "The OpenSSH client to run"},
					jsonOption(),
				},
				Args:     cmdline.Args{Name: "host", Help: "An ssh destination, usually a Host alias", Min: 1, Max: 1},
				Examples: []cmdline.Example{{Command: "dsh ssh install --path /home/me/.dsh/bin/dsh scratch"}}},
			run:    runSSHInstall,
			access: adminWrite,
		}, {
			spec: cmdline.Spec{Name: "dsh ssh check", Summary: "Connect to an installed helper and report it and its lost instances",
				Description: "Opens the ssh world of <host> pinned to its install receipt: the helper path and\n" +
					"SHA-256 come from the receipt, and a helper that announces another digest is\n" +
					"refused (ssh/helper-mismatch). Reports the cleanup receipts of earlier helper\n" +
					"instances this home lost on that host, then acknowledges them.",
				Options: []cmdline.Option{
					{Name: "ssh", Kind: cmdline.String, Value: "program", Default: "ssh", Help: "The OpenSSH client to run"},
					jsonOption(),
				},
				Args:     cmdline.Args{Name: "host", Help: "An ssh destination with an install receipt", Min: 1, Max: 1},
				Examples: []cmdline.Example{{Command: "dsh ssh check scratch"}}},
			run:    runSSHCheck,
			access: adminWrite,
		}, {
			spec: cmdline.Spec{Name: "dsh ssh receipts", Summary: "List the recorded helper installs",
				Options: []cmdline.Option{jsonOption()}},
			run:    runSSHReceipts,
			access: adminWrite,
		}},
	}
}

// openReceipts mounts the writing admin tree and opens the install receipts in
// the home database; the caller closes the tree.
func openReceipts(st *state) (*adminTree, *install.Receipts, error) {
	t, err := st.openAdmin()
	if err != nil {
		return nil, nil, err
	}
	s, err := adminService(t, "session.store", session.StoreKey)
	if err != nil {
		t.close(st.env.Stderr)
		return nil, nil, err
	}
	db, ok := s.(kv.DB)
	if !ok {
		t.close(st.env.Stderr)
		return nil, nil, herr.Newf(ssh.ReasonBadConfig, "the home database (%T) keeps no tables", s)
	}
	rs, err := install.OpenReceipts(st.ctx, db)
	if err != nil {
		t.close(st.env.Stderr)
		return nil, nil, err
	}
	return t, rs, nil
}

func runSSHInstall(st *state, v *cmdline.Values) error {
	if v.String("path") == "" {
		return herr.New(ssh.ReasonBadConfig, "--path is required: the helper's absolute path on the host")
	}
	t, rs, err := openReceipts(st)
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	given := v.String("binary")
	rc, err := install.Install(st.ctx, install.Options{
		Config:   ssh.Config{Host: v.Args()[0], HelperPath: v.String("path"), Program: v.String("ssh")},
		Receipts: rs,
		Binary: func(goos, goarch string) (string, error) {
			if given != "" {
				return given, nil
			}
			if goos != runtime.GOOS || goarch != runtime.GOARCH {
				return "", herr.Newf(ssh.ReasonBadConfig, "the host is %s/%s and this build is %s/%s: pass --binary with a %s/%s build", goos, goarch, runtime.GOOS, runtime.GOARCH, goos, goarch)
			}
			return os.Executable()
		},
	})
	if err != nil {
		return err
	}
	if st.res.JSON() {
		return st.res.Value(rc)
	}
	return st.res.Line(receiptLine(rc))
}

func runSSHReceipts(st *state, _ *cmdline.Values) error {
	t, rs, err := openReceipts(st)
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	out := []install.Receipt{}
	for _, h := range rs.Hosts() {
		rc, ok, err := rs.Get(h)
		if err != nil {
			return err
		}
		if ok {
			out = append(out, rc)
		}
	}
	if st.res.JSON() {
		return st.res.Value(out)
	}
	if len(out) == 0 {
		return st.res.Line("no receipts")
	}
	var b strings.Builder
	for _, rc := range out {
		b.WriteString(receiptLine(rc) + "\n")
	}
	return st.res.Text(b.String())
}

// sshCheck is what dsh ssh check reports.
type sshCheck struct {
	Receipt  install.Receipt      `json:"receipt"`
	Instance string               `json:"instance"`
	Protocol int                  `json:"protocol"`
	Lost     []ssh.CleanupReceipt `json:"lost"`
	Problems []string             `json:"problems,omitempty"`
}

func runSSHCheck(st *state, v *cmdline.Values) error {
	t, rs, err := openReceipts(st)
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	var mu sync.Mutex
	out := sshCheck{Lost: []ssh.CleanupReceipt{}}
	c, rc, err := rs.Open(st.ctx, ssh.Config{Host: v.Args()[0], Program: v.String("ssh"),
		OnLost: func(_ string, lost []ssh.CleanupReceipt, problems []string) {
			mu.Lock()
			defer mu.Unlock()
			out.Lost = append(out.Lost, lost...)
			out.Problems = append(out.Problems, problems...)
		}}, nil)
	if err != nil {
		return err
	}
	err = c.Connect(st.ctx)
	h, _ := c.Hello()
	// Close lets the report of lost instances finish and be acknowledged.
	if cerr := c.Close(st.ctx); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	out.Receipt, out.Instance, out.Protocol = rc, h.Instance, h.Protocol
	if st.res.JSON() {
		return st.res.Value(out)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "helper %s:%s sha256:%s answers as instance %s (protocol %d)\n", rc.Host, rc.HelperPath, rc.Digest, h.Instance, h.Protocol)
	for _, r := range out.Lost {
		fmt.Fprintf(&b, "lost instance %s (pid %d) ended %s at %s: %d running stopped, clean %t, %d older receipts evicted\n",
			r.Instance, r.Pid, r.Why, r.Ended.Format(time.RFC3339), r.Stopped, r.Clean, r.Evicted)
	}
	for _, p := range out.Problems {
		fmt.Fprintf(&b, "receipt problem: %s\n", p)
	}
	return st.res.Text(b.String())
}

func receiptLine(rc install.Receipt) string {
	return fmt.Sprintf("installed %s:%s %s/%s sha256:%s at %s", rc.Host, rc.HelperPath, rc.OS, rc.Arch, rc.Digest, rc.InstalledAt.Format(time.RFC3339))
}
