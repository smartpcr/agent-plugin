//go:build windows

package winacl_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

var aceRE = regexp.MustCompile(`\(([^;()]*);([^;()]*);`)

// explicitForm is dir's access list written back, with no inheritance
// processing, as a list neither auto-inherited nor protected whose entries are
// all explicit: the form an older API or tool leaves (the GitHub Windows
// runner's TEMP).
func explicitForm(t *testing.T, dir string) {
	t.Helper()
	cur, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	s := cur.String()
	i := strings.Index(s, "D:")
	if i < 0 {
		t.Fatalf("no access list on %s: %s", dir, s)
	}
	d := s[i+2:]
	if j := strings.Index(d, "S:"); j >= 0 {
		d = d[:j]
	}
	if strings.HasPrefix(d, "P") {
		t.Fatalf("the access list of %s is protected: %s", dir, s)
	}
	d = d[strings.Index(d, "("):]
	d = aceRE.ReplaceAllStringFunc(d, func(ace string) string {
		m := aceRE.FindStringSubmatch(ace)
		var flags string
		for k := 0; k+2 <= len(m[2]); k += 2 {
			if f := m[2][k : k+2]; f != "ID" {
				flags += f
			}
		}
		return "(" + m[1] + ";" + flags + ";"
	})
	sd, err := windows.SecurityDescriptorFromString("D:" + d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.WRITE_DAC|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION, sd); err != nil {
		t.Fatal(err)
	}
}

// DH-T-SANDBOX-9 on the native lane: a directory whose access list is neither
// auto-inherited nor protected is converted by the grant's write; cleanup puts
// the list back in its original form, so the descriptor is the pre-run one.
//
//dsh:test DH-T-SANDBOX-9
func TestCleanupKeepsTheFormOfAnOlderAccessList(t *testing.T) {
	root := canonical(t, t.TempDir())
	explicitForm(t, root)
	acl := winacl.System{}
	before, err := acl.Descriptor(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(before, "D:AI") || strings.Contains(before, "ID;") {
		t.Fatalf("set up an explicit access list: %s", before)
	}
	j := openJournal(t, openStore(t, filepath.Join(t.TempDir(), "dsh.db")), acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: root, Owner: winacl.OwnerRoot}}); err != nil {
		t.Fatal(err)
	}
	if granted, _ := acl.Descriptor(root); !strings.Contains(granted, "D:AI") || !strings.Contains(granted, winacl.RootSID(root)) {
		t.Fatalf("the grant did not convert the access list and add the SID's entry: %s", granted)
	}
	if rep, err := j.Cleanup(bg); err != nil || len(rep.Undone) != 1 || len(rep.Left) != 0 {
		t.Fatalf("Cleanup = %+v, %v", rep, err)
	}
	if after, _ := acl.Descriptor(root); after != before {
		t.Errorf("after cleanup the descriptor is %s, want %s", after, before)
	}
}

// Preflight refuses what cannot be granted: a missing path, a file and the
// root of a volume. It accepts a directory the caller owns.
func TestPreflightRefusesWhatCannotBeGranted(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := winacl.Preflight(dir); err != nil {
		t.Errorf("Preflight(%s) = %v", dir, err)
	}
	vol := filepath.VolumeName(dir) + `\`
	for _, p := range []string{filepath.Join(dir, "missing"), file, vol} {
		if err := winacl.Preflight(p); err == nil {
			t.Errorf("Preflight(%s) accepted it", p)
		}
	}
}

// SealHome skips a directory that does not exist and labels the one that does.
func TestSealHomeSkipsAMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := winacl.SealHome(filepath.Join(dir, "missing"), dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := (winacl.System{}).Descriptor(dir); !strings.Contains(got, "NWNR;;;ME)") {
		t.Errorf("the existing directory was not sealed: %s", got)
	}
}

// The system refuses a path it cannot name, a SID it cannot parse and rights it
// does not know, and changes nothing. A revoke of a SID with no entries whose
// journalled descriptor cannot be parsed writes nothing; it fails only when the
// label must be put back from that descriptor.
func TestSystemRefusesWhatItCannotRead(t *testing.T) {
	dir := canonical(t, t.TempDir())
	acl := winacl.System{}
	before, err := acl.Descriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acl.Canonical("a\x00b"); err == nil {
		t.Error("Canonical accepted a path with a NUL")
	}
	if _, err := acl.Identity("a\x00b"); err == nil {
		t.Error("Identity accepted a path with a NUL")
	}
	if err := acl.Grant(dir, "not-a-sid", winacl.Edits); err == nil {
		t.Error("Grant accepted a malformed SID")
	}
	if err := acl.Grant(dir, winacl.RootSID(dir), "everything"); err == nil {
		t.Error("Grant accepted unknown rights")
	}
	if err := acl.Revoke(dir, "not-a-sid", before, false); err == nil {
		t.Error("Revoke accepted a malformed SID")
	}
	if err := acl.Revoke(dir, winacl.RootSID(dir), "not a descriptor", false); err != nil {
		t.Errorf("Revoke with nothing to remove and no label to put back = %v", err)
	}
	if err := acl.Revoke(dir, winacl.RootSID(dir), "not a descriptor", true); err == nil {
		t.Error("Revoke put back a label from a descriptor it could not parse")
	}
	if after, _ := acl.Descriptor(dir); after != before {
		t.Errorf("the refusals changed the descriptor to %s, want %s", after, before)
	}
}
