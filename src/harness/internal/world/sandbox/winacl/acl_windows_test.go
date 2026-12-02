//go:build windows

package winacl_test

import (
	"bufio"
	"io"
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
	root, other := canonical(t, t.TempDir()), t.TempDir()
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
		cmd.SysProcAttr = winacl.Confine(cmd.SysProcAttr, tok)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("write %s: %v: %s", p, err, out)
		}
		return err
	}
	inside, beside := filepath.Join(root, "in.txt"), filepath.Join(other, "out.txt")
	// A directory nobody granted that a Low writer in Everyone may write: only
	// the token's restricting SIDs keep the start out of it.
	open := t.TempDir()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)S:(ML;OICI;NW;;;LW)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	sacl, _, err := sd.SACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(open, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION|windows.LABEL_SECURITY_INFORMATION, nil, nil, dacl, sacl); err != nil {
		t.Fatal(err)
	}
	lowOpen := filepath.Join(open, "out.txt")
	_ = write(inside)
	_ = write(beside)
	_ = write(lowOpen)
	if _, err := os.Stat(inside); err != nil {
		t.Errorf("the confined command could not write inside its root: %v", err)
	}
	if _, err := os.Stat(beside); err == nil {
		t.Errorf("the confined command wrote outside its root: %s", beside)
	}
	if _, err := os.Stat(lowOpen); err == nil {
		t.Errorf("the confined command wrote in a Low directory that grants Everyone write: %s", lowOpen)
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
	root := canonical(t, t.TempDir())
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

// A directory with an explicit Medium label gets it back: the grant replaced
// it with Low and no other grant needs Low.
//
//dsh:test DH-T-SANDBOX-8
func TestCleanupPutsBackAnExplicitLabel(t *testing.T) {
	root := canonical(t, t.TempDir())
	medium, err := windows.SecurityDescriptorFromString("S:(ML;OICI;NW;;;ME)")
	if err != nil {
		t.Fatal(err)
	}
	sacl, _, err := medium.SACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl); err != nil {
		t.Fatal(err)
	}
	acl := winacl.System{}
	before, err := acl.Descriptor(root)
	if err != nil || !strings.Contains(before, ";;;ME)") {
		t.Fatalf("set up a Medium label: %s, %v", before, err)
	}
	j := openJournal(t, openStore(t, filepath.Join(t.TempDir(), "dsh.db")), acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: root}}); err != nil {
		t.Fatal(err)
	}
	if granted, _ := acl.Descriptor(root); !strings.Contains(granted, ";;;LW)") {
		t.Fatalf("the grant did not set Low: %s", granted)
	}
	if rep, err := j.Cleanup(bg); err != nil || len(rep.Undone) != 1 || len(rep.Shared) != 0 {
		t.Fatalf("Cleanup = %+v, %v", rep, err)
	}
	if after, _ := acl.Descriptor(root); after != before {
		t.Errorf("after cleanup the descriptor is %s, want %s", after, before)
	}
}

// helperEnv makes the test binary a preparing process that stops between its
// intent row and the grant: "<database>|<directory>".
const helperEnv = "DSH_WINACL_PREPARE"

// stall is System with the grant replaced by a report and a wait to be killed:
// it reads its stdin, which the parent holds open and never writes.
type stall struct{ winacl.System }

func (stall) Grant(string, string, string) error {
	os.Stdout.WriteString("journalled\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return nil
}

func TestHelperPrepareAndStall(t *testing.T) {
	arg := os.Getenv(helperEnv)
	if arg == "" {
		t.Skip("helper process only")
	}
	db, dir, _ := strings.Cut(arg, "|")
	j := openJournal(t, openStore(t, db), stall{})
	_, _ = j.Apply(bg, []winacl.Root{{Path: dir, Owner: winacl.OwnerScratch}})
}

// DH-T-SANDBOX-8, INV-5 on the native lane: a preparing process is killed
// between the journal insert and the grant. Its intent row survives, the
// directory's descriptor is its pre-run one, and cleanup from another process
// (the killed holder is dead) leaves it so and empties the journal.
//
//dsh:test DH-T-SANDBOX-8
func TestKilledPreparerIsCleanedUp(t *testing.T) {
	db, dir := filepath.Join(t.TempDir(), "dsh.db"), t.TempDir()
	acl := winacl.System{}
	before, err := acl.Descriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperPrepareAndStall$", "-test.v")
	cmd.Env = append(os.Environ(), helperEnv+"="+db+"|"+dir)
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

	j := openJournal(t, openStore(t, db), acl)
	rs := rows(t, j)
	if len(rs) != 1 || rs[0].State != winacl.Intent || rs[0].PID() != cmd.Process.Pid || rs[0].Original != before {
		t.Fatalf("after the kill the journal is %+v, want the helper's intent row", rs)
	}
	if rep, err := j.Cleanup(bg); err != nil || len(rep.Undone) != 1 || len(rep.Left) != 0 {
		t.Fatalf("Cleanup = %+v, %v", rep, err)
	}
	if after, _ := acl.Descriptor(dir); after != before || len(rows(t, j)) != 0 {
		t.Errorf("after cleanup the descriptor is %s (want %s), journal %+v", after, before, rows(t, j))
	}
}

// canonical is p as grants name it.
func canonical(t *testing.T, p string) string {
	t.Helper()
	c, err := winacl.System{}.Canonical(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A directory granted through a junction and by its own path is one root: one
// SID and one journal row under the target's path; cleanup puts its
// descriptor back (DH-D-SANDBOX-6).
//
//dsh:test DH-T-SANDBOX-8
func TestAJunctionAndItsTargetShareOneGrant(t *testing.T) {
	target := canonical(t, t.TempDir())
	link := filepath.Join(t.TempDir(), "link")
	if out, err := exec.Command(`C:\Windows\System32\cmd.exe`, "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
	acl := winacl.System{}
	if got := canonical(t, link); got != target {
		t.Fatalf("Canonical(%s) = %s, want %s", link, got, target)
	}
	before, err := acl.Descriptor(target)
	if err != nil {
		t.Fatal(err)
	}
	j := openJournal(t, openStore(t, filepath.Join(t.TempDir(), "dsh.db")), acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: link, Owner: winacl.OwnerRoot}}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Apply(bg, []winacl.Root{{Path: target, Owner: winacl.OwnerRoot}}); err != nil {
		t.Fatal(err)
	}
	rs := rows(t, j)
	if len(rs) != 1 || rs[0].Path != target || rs[0].SID != winacl.RootSID(target) {
		t.Fatalf("journal: %+v; want one row for %s", rs, target)
	}
	if d, _ := acl.Descriptor(target); strings.Count(d, "(A;OICI;0x1301bf;;;"+rs[0].SID+")") != 1 {
		t.Errorf("the target holds the SID other than once: %s", d)
	}
	if rep, err := j.Cleanup(bg); err != nil || len(rep.Undone) != 1 || len(rep.Left) != 0 {
		t.Fatalf("cleanup: %+v, %v", rep, err)
	}
	if after, _ := acl.Descriptor(target); after != before {
		t.Errorf("cleanup left %s, want %s", after, before)
	}
}
