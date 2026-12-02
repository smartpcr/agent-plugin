//go:build windows

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

func grantRows(t *testing.T, root string) []sandboxGrantDoc {
	t.Helper()
	r := adminRun(t, "", "--home", root, "sandbox", "grants", "--json")
	var docs []sandboxGrantDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &docs) != nil {
		t.Fatalf("sandbox grants: %+v", r)
	}
	return docs
}

func descriptor(t *testing.T, dir string) string {
	t.Helper()
	d, err := winacl.System{}.Descriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// DH-ADR-SANDBOX-6: prepare changes an access list only with consent. Without a
// terminal and without --yes nobody can be asked: consent-denied, no row and an
// unchanged descriptor. With --yes the directory is journalled and granted, and
// cleanup puts its descriptor back and empties the journal. A volume root fails
// the preflight.
func TestSandboxPrepareAsksThenCleanupUndoes(t *testing.T) {
	root, dir := t.TempDir(), canonicalDir(t, t.TempDir())
	before := descriptor(t, dir)

	r := adminRun(t, "y\n", "--home", root, "sandbox", "prepare", dir)
	if r.status != output.Denied || !strings.Contains(r.stderr, "sandbox/consent-denied") {
		t.Fatalf("prepare without consent: %+v", r)
	}
	if got := descriptor(t, dir); got != before {
		t.Fatalf("a refused prepare changed the descriptor:\n%s\nwas\n%s", got, before)
	}
	if rows := grantRows(t, root); len(rows) != 0 {
		t.Fatalf("a refused prepare journalled %+v", rows)
	}

	vol := filepath.VolumeName(dir) + `\`
	if r := adminRun(t, "", "--home", root, "sandbox", "prepare", "--yes", vol); r.status == output.OK || !strings.Contains(r.stderr, "root of a volume") {
		t.Errorf("prepare of %s: %+v", vol, r)
	}

	r = adminRun(t, "", "--home", root, "sandbox", "prepare", "--yes", dir)
	if r.status != output.OK || !strings.HasPrefix(r.stdout, "granted "+dir+" to S-1-9-") {
		t.Fatalf("prepare --yes: %+v", r)
	}
	if rows := grantRows(t, root); len(rows) != 1 || rows[0].State != winacl.Applied || rows[0].Path != dir || rows[0].Owner != winacl.OwnerRoot {
		t.Fatalf("journal after prepare: %+v", rows)
	}
	if descriptor(t, dir) == before {
		t.Fatal("prepare did not grant")
	}

	r = adminRun(t, "", "--home", root, "sandbox", "cleanup")
	if r.status != output.OK || r.stdout != "undone "+dir+"\n" {
		t.Fatalf("cleanup: %+v", r)
	}
	if got := descriptor(t, dir); got != before {
		t.Errorf("descriptor after cleanup:\n%s\nwant\n%s", got, before)
	}
	if rows := grantRows(t, root); len(rows) != 0 {
		t.Errorf("journal after cleanup: %+v", rows)
	}
}

const cliPrepareEnv = "DSH_CLI_PREPARE"

// stallGrant is the system API with the grant replaced by a report and a wait
// to be killed: it reads its stdin, which the parent holds open and never writes.
type stallGrant struct{ winacl.System }

func (stallGrant) Grant(string, string, string) error {
	os.Stdout.WriteString("journalled\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return nil
}

func TestHelperCLIPrepareAndStall(t *testing.T) {
	arg := os.Getenv(cliPrepareEnv)
	if arg == "" {
		t.Skip("helper process only")
	}
	root, dir, _ := strings.Cut(arg, "|")
	ctx := context.Background()
	s, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		t.Fatal(err)
	}
	j, err := winacl.Open(ctx, s, stallGrant{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = j.Apply(ctx, []winacl.Root{{Path: dir, Owner: winacl.OwnerRoot}})
}

// The stage's native scenario (DH-T-SANDBOX-8, INV-5): a restricted-token
// preparation is killed between its journal insert and its grant. The row
// survives in the home database, the directory's descriptor is its pre-run one,
// and `dsh sandbox cleanup` leaves it so and empties the journal.
//
//dsh:test DH-T-SANDBOX-8
func TestSandboxCleanupAfterKilledPreparer(t *testing.T) {
	root, dir := t.TempDir(), canonicalDir(t, t.TempDir())
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	before := descriptor(t, dir)
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperCLIPrepareAndStall$", "-test.v")
	cmd.Env = append(os.Environ(), cliPrepareEnv+"="+root+"|"+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	hold, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = hold.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	sc := bufio.NewScanner(out)
	for sc.Scan() && sc.Text() != "journalled" {
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	rows := grantRows(t, root)
	if len(rows) != 1 || rows[0].State != winacl.Intent || rows[0].Path != dir {
		t.Fatalf("journal after the kill: %+v", rows)
	}
	if got := descriptor(t, dir); got != before {
		t.Fatalf("descriptor after the kill:\n%s\nwant\n%s", got, before)
	}
	r := adminRun(t, "", "--home", root, "sandbox", "cleanup", "--json")
	var doc sandboxCleanupDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &doc) != nil || len(doc.Undone) != 1 || len(doc.Left) != 0 {
		t.Fatalf("cleanup: %+v", r)
	}
	if got := descriptor(t, dir); got != before {
		t.Errorf("descriptor after cleanup:\n%s\nwant\n%s", got, before)
	}
	if rows := grantRows(t, root); len(rows) != 0 {
		t.Errorf("journal after cleanup: %+v", rows)
	}
}

// canonicalDir is p as the grant journal names it.
func canonicalDir(t *testing.T, p string) string {
	t.Helper()
	c, err := winacl.System{}.Canonical(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
