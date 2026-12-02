//go:build windows

package winacl_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

// DH-T-SANDBOX-9 on the native lane: a command started under the restricted
// token writes inside its granted root and not beside it; cleanup puts the
// root's descriptor back exactly and empties the journal.
//
//dsh:test DH-T-SANDBOX-9
func TestRestrictedTokenWritesOnlyGrantedRoots(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	acl := winacl.System{}
	before, err := acl.Descriptor(root)
	if err != nil {
		t.Fatal(err)
	}
	j := openJournal(t, openStore(t, filepath.Join(t.TempDir(), "dsh.db")), acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: root, Owner: winacl.OwnerRoot}}); err != nil {
		t.Fatal(err)
	}
	if rs := rows(t, j); len(rs) != 1 || rs[0].State != winacl.Applied {
		t.Fatalf("journal after the grant: %+v", rs)
	}
	if granted, _ := acl.Descriptor(root); !strings.Contains(granted, winacl.RootSID(root)) || !strings.Contains(granted, "(ML;OICI;NW;;;LW)") {
		t.Fatalf("the grant did not add the SID's entry and the Low label: %s", granted)
	}
	tok, err := winacl.RestrictedToken([]string{winacl.RootSID(root)})
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	write := func(p string) error {
		cmd := exec.Command(`C:\Windows\System32\cmd.exe`, "/d", "/c", "echo x>"+p)
		winacl.Confine(cmd, tok)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("write %s: %v: %s", p, err, out)
		}
		return err
	}
	inside, beside := filepath.Join(root, "in.txt"), filepath.Join(other, "out.txt")
	_ = write(inside)
	_ = write(beside)
	if _, err := os.Stat(inside); err != nil {
		t.Errorf("the confined command could not write inside its root: %v", err)
	}
	if _, err := os.Stat(beside); err == nil {
		t.Errorf("the confined command wrote outside its root: %s", beside)
	}

	if rep, err := j.Cleanup(bg); err != nil || len(rep.Left) != 0 || len(rep.Undone) != 1 {
		t.Fatalf("Cleanup = %+v, %v", rep, err)
	}
	after, err := acl.Descriptor(root)
	if err != nil {
		t.Fatal(err)
	}
	if after != before || len(rows(t, j)) != 0 {
		t.Errorf("after cleanup the descriptor is %s (want %s), journal %+v", after, before, rows(t, j))
	}
}

// DH-T-SANDBOX-8 on the native lane: an entry someone adds after the grant
// survives cleanup, which removes only the journalled SID's entries and the
// Low label the directory did not have.
//
//dsh:test DH-T-SANDBOX-8
func TestCleanupKeepsAnEntryAddedAfterTheGrant(t *testing.T) {
	root := t.TempDir()
	acl := winacl.System{}
	j := openJournal(t, openStore(t, filepath.Join(t.TempDir(), "dsh.db")), acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: root, Owner: winacl.OwnerRoot}}); err != nil {
		t.Fatal(err)
	}
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	cur, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	dacl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{AccessPermissions: windows.FILE_GENERIC_READ, AccessMode: windows.GRANT_ACCESS,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(everyone)}}}, cur)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}

	if rep, err := j.Cleanup(bg); err != nil || len(rep.Undone) != 1 || len(rep.Left) != 0 || len(rep.Shared) != 0 {
		t.Fatalf("Cleanup = %+v, %v", rep, err)
	}
	after, err := acl.Descriptor(root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after, ";;;WD)") || strings.Contains(after, winacl.RootSID(root)) || winacl.HasLabel(after) {
		t.Errorf("after cleanup the descriptor is %s; want the Everyone entry kept, the grant's entries and label gone", after)
	}
}
