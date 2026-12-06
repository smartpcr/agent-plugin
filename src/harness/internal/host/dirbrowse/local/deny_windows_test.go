//go:build windows

package local_test

import (
	"encoding/binary"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/windows"
)

// deny takes the caller's access away from root with a deny entry for
// Everyone, and first drops this process's privileges that read past a deny
// entry (dropBypass). It fails when root is still readable. Both are restored
// at cleanup.
func deny(t *testing.T, _, root string) {
	t.Helper()
	dropBypass(t)
	if out, err := exec.Command("icacls", root, "/deny", "*S-1-1-0:(F)").CombinedOutput(); err != nil {
		t.Fatalf("icacls deny: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", root, "/remove:d", "*S-1-1-0").Run() })
	if _, err := os.ReadDir(root); err == nil {
		t.Fatalf("%s is still readable under a deny entry for Everyone", root)
	}
}

// dropBypass disables, for the test, the backup and restore privileges of this
// process's token. An elevated administrator (the GitHub Windows runner's
// runneradmin) may hold them enabled, and Go opens a directory with backup
// intent (FILE_FLAG_BACKUP_SEMANTICS, and FILE_OPEN_FOR_BACKUP_INTENT under
// os.Root), so with SeBackupPrivilege enabled a read passes any deny entry while
// a create, which os.Root makes without backup intent, is still refused.
func dropBypass(t *testing.T) {
	t.Helper()
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tok.Close() })
	for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
		var luid windows.LUID
		if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr(name), &luid); err != nil {
			t.Fatalf("look up %s: %v", name, err)
		}
		set := func(attr uint32) (prev windows.Tokenprivileges) {
			t.Helper()
			tp := windows.Tokenprivileges{PrivilegeCount: 1, Privileges: [1]windows.LUIDAndAttributes{{Luid: luid, Attributes: attr}}}
			var n uint32
			// A privilege the token does not hold succeeds with
			// ERROR_NOT_ALL_ASSIGNED and an empty previous state.
			if err := windows.AdjustTokenPrivileges(tok, false, &tp, uint32(binary.Size(prev)), &prev, &n); err != nil {
				t.Fatalf("set %s to %#x: %v", name, attr, err)
			}
			return prev
		}
		prev := set(0)
		if prev.PrivilegeCount == 1 && prev.Privileges[0].Attributes&windows.SE_PRIVILEGE_ENABLED != 0 {
			t.Logf("disabled %s for the test", name)
			t.Cleanup(func() { set(windows.SE_PRIVILEGE_ENABLED) })
		}
	}
}
