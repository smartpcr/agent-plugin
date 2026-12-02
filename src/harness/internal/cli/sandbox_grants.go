package cli

// dsh sandbox prepare|grants|cleanup (C117, DH-ADR-SANDBOX-6): the Windows
// restricted token writes only where a directory's access list grants its root
// SID, and changing an access list the user owns needs the user's consent.
// prepare runs the preflight, asks, and grants ahead of a start, which has
// nobody to ask; grants lists the journal; cleanup replays it, newest first,
// undoing every grant (INV-5).

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

// sandboxGrantDoc is one journal row in the JSON of prepare, grants and cleanup.
type sandboxGrantDoc struct {
	Path   string       `json:"path"`
	SID    string       `json:"sid"`
	State  winacl.State `json:"state"`
	Owner  winacl.Owner `json:"owner"`
	Holder string       `json:"holder,omitempty"`
}

// sandboxCleanupDoc is the JSON form of `dsh sandbox cleanup --json`.
type sandboxCleanupDoc struct {
	Undone []sandboxGrantDoc `json:"undone"`
	Left   []string          `json:"left"`
	Shared []string          `json:"shared"`
}

func grantDocs(gs []winacl.Grant) []sandboxGrantDoc {
	out := []sandboxGrantDoc{}
	for _, g := range gs {
		out = append(out, sandboxGrantDoc{Path: g.Path, SID: g.SID, State: g.State, Owner: g.Owner, Holder: g.Holder})
	}
	return out
}

// openJournal mounts the writing admin tree and opens the grant journal in the
// home database; the caller closes the tree.
func openJournal(st *state) (*adminTree, *winacl.Journal, error) {
	acl, _, err := grantSystem()
	if err != nil {
		return nil, nil, err
	}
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
		return nil, nil, herr.Newf(sandbox.CodeUnavailable, "the home database (%T) keeps no tables", s)
	}
	j, err := winacl.Open(st.ctx, db, acl)
	if err != nil {
		t.close(st.env.Stderr)
		return nil, nil, err
	}
	return t, j, nil
}

func runSandboxPrepare(st *state, v *cmdline.Values) error {
	acl, preflight, err := grantSystem()
	if err != nil {
		return err
	}
	var roots []winacl.Root
	for _, a := range v.Args() {
		if !filepath.IsAbs(a) {
			a = filepath.Join(st.env.Request.Cwd, a)
		}
		p, err := acl.Canonical(filepath.Clean(a))
		if err != nil {
			return herr.Wrap(sandbox.CodePreparationFailed, err, "preflight of "+a+"; nothing was changed")
		}
		if err := preflight(p); err != nil {
			return herr.Wrap(sandbox.CodePreparationFailed, err, "preflight of "+p+"; nothing was changed")
		}
		roots = append(roots, winacl.Root{Path: p, Owner: winacl.OwnerRoot})
	}
	if err := consent(st, v.Bool("yes"), roots); err != nil {
		return err
	}
	t, j, err := openJournal(st)
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	done, err := j.Apply(st.ctx, roots)
	if err != nil {
		return err
	}
	if st.res.JSON() {
		return st.res.Value(grantDocs(done))
	}
	var b strings.Builder
	for _, g := range done {
		fmt.Fprintf(&b, "granted %s to %s\n", g.Path, g.SID)
	}
	return st.res.Text(b.String())
}

// consent asks, on a terminal, before any access list changes. --yes is the
// consent given ahead; with neither, nobody can be asked and nothing changes
// (sandbox/consent-denied).
func consent(st *state, yes bool, roots []winacl.Root) error {
	if yes {
		return nil
	}
	f, ok := st.env.Stdin.(*os.File)
	if !ok || !isTerminal(f) {
		return herr.New(sandbox.CodeConsentDenied,
			"granting changes the access list of each directory and nobody can be asked here (standard input is not a terminal); pass --yes to consent. Nothing was changed")
	}
	var b strings.Builder
	b.WriteString("The sandbox will be granted write access to:\n")
	for _, r := range roots {
		fmt.Fprintf(&b, "  %s\n", r.Path)
	}
	b.WriteString("Each directory's access list gets an entry for its sandbox SID, a deny of\n" +
		"delete-child and the Low label; `dsh sandbox cleanup` undoes them. Grant? [y/N] ")
	_, _ = io.WriteString(st.env.Stderr, b.String())
	line, _ := bufio.NewReader(f).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		return herr.New(sandbox.CodeConsentDenied, "the grant was declined; nothing was changed")
	}
	return nil
}

func runSandboxGrants(st *state, _ *cmdline.Values) error {
	t, j, err := openJournal(st)
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	rows, err := j.Rows(st.ctx)
	if err != nil {
		return err
	}
	if st.res.JSON() {
		return st.res.Value(grantDocs(rows))
	}
	if len(rows) == 0 {
		return st.res.Line("no grants")
	}
	var b strings.Builder
	for _, g := range rows {
		fmt.Fprintf(&b, "%s %s %s %s\n", g.State, g.Owner, g.SID, g.Path)
	}
	return st.res.Text(b.String())
}

func runSandboxCleanup(st *state, _ *cmdline.Values) error {
	t, j, err := openJournal(st)
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	rep, err := j.Cleanup(st.ctx)
	if err != nil {
		return err
	}
	doc := sandboxCleanupDoc{Undone: grantDocs(rep.Undone), Left: orNone(rep.Left), Shared: orNone(rep.Shared)}
	var b strings.Builder
	for _, g := range rep.Undone {
		fmt.Fprintf(&b, "undone %s\n", g.Path)
	}
	for _, p := range rep.Shared {
		fmt.Fprintf(&b, "label left on %s: another grant still needs it\n", p)
	}
	for _, p := range rep.Left {
		fmt.Fprintf(&b, "left %s\n", p)
	}
	if len(rep.Left) > 0 {
		_, _ = io.WriteString(st.env.Stderr, b.String())
		return herr.Newf(sandbox.CodePreparationFailed, "%d grant(s) could not be undone and stay journalled", len(rep.Left))
	}
	if st.res.JSON() {
		return st.res.Value(doc)
	}
	if b.Len() == 0 {
		return st.res.Line("nothing to undo")
	}
	return st.res.Text(b.String())
}

func orNone(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
