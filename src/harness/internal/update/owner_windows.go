//go:build windows

package update

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// ownedByUser refuses a program file whose owner is neither this process's
// user nor, when this process runs elevated, the Administrators group (the
// owner of files an elevated installer writes). TrustedInstaller, SYSTEM and
// other users' files are refused. Any error reading either side refuses.
func ownedByUser(path string, _ os.FileInfo) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("cannot read the owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("cannot read the owner: %v", err)
	}
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return fmt.Errorf("cannot read this process's user: %w", err)
	}
	if owner.Equals(user.User.Sid) {
		return nil
	}
	if owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		groups, err := token.GetTokenGroups()
		if err != nil {
			return fmt.Errorf("cannot read this process's groups: %w", err)
		}
		for _, g := range groups.AllGroups() {
			if g.Sid.Equals(owner) && g.Attributes&windows.SE_GROUP_ENABLED != 0 && g.Attributes&windows.SE_GROUP_USE_FOR_DENY_ONLY == 0 {
				return nil
			}
		}
	}
	return fmt.Errorf("owner %s is not %s", owner, user.User.Sid)
}
