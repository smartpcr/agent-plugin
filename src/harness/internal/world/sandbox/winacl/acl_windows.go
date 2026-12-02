//go:build windows

package winacl

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// System is the Windows access-control API (golang.org/x/sys/windows).
type System struct{}

var _ ACL = System{}

// descInfo is what a descriptor holds here: the access list and the label.
const descInfo = windows.DACL_SECURITY_INFORMATION | windows.LABEL_SECURITY_INFORMATION

// lowLabel is the Low mandatory label, inherited, forbidding write-up.
const lowLabel = "S:(ML;OICI;NW;;;LW)"

// Identity is the volume serial and file index of the directory.
func (System) Identity(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return "", fmt.Errorf("identify %s: %w", path, err)
	}
	return fmt.Sprintf("%08x:%08x%08x", fi.VolumeSerialNumber, fi.FileIndexHigh, fi.FileIndexLow), nil
}

// Descriptor is the SDDL of the directory's access list and label. A null
// label list is written as none: NTFS keeps a label list once one was set,
// and a null one means the same (no label, Medium by default).
func (System) Descriptor(path string) (string, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, descInfo)
	if err != nil {
		return "", fmt.Errorf("read the descriptor of %s: %w", path, err)
	}
	s := sd.String()
	if sacl, _, err := sd.SACL(); sacl == nil || err != nil {
		if i := strings.Index(s, "S:"); i >= 0 {
			s = s[:i]
		}
	}
	return s, nil
}

// Grant adds, in one call, an inheritable allow of read, write and execute for
// sid, an inheritable deny of delete-child on containers (deleting then needs
// DELETE on the child itself), and the Low label.
func (System) Grant(path, sid string) error {
	s, err := windows.StringToSid(sid)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the access list of %s: %w", path, err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		return err
	}
	trustee := windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_UNKNOWN, TrusteeValue: windows.TrusteeValueFromSID(s)}
	dacl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{
		{AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.FILE_GENERIC_EXECUTE | windows.DELETE,
			AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT, Trustee: trustee},
		{AccessPermissions: fileDeleteChild, AccessMode: windows.DENY_ACCESS, Inheritance: windows.SUB_CONTAINERS_ONLY_INHERIT, Trustee: trustee},
	}, old)
	if err != nil {
		return fmt.Errorf("build the access list of %s: %w", path, err)
	}
	label, err := windows.SecurityDescriptorFromString(lowLabel)
	if err != nil {
		return err
	}
	sacl, _, err := label.SACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, descInfo, nil, nil, dacl, sacl); err != nil {
		return fmt.Errorf("grant %s on %s: %w", sid, path, err)
	}
	return nil
}

// Restore sets the access list, its protection and the label back to original.
// The access list goes through SetNamedSecurityInfo (one with no list gets a
// null one, as it had); the label is written with the original descriptor
// itself, so a directory that had no label list reads back without one.
func (System) Restore(path, original string) error {
	sd, err := windows.SecurityDescriptorFromString(original)
	if err != nil {
		return fmt.Errorf("parse the journalled descriptor of %s: %w", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil && err != windows.ERROR_OBJECT_NOT_FOUND {
		return err
	}
	ctl, _, err := sd.Control()
	if err != nil {
		return err
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if ctl&windows.SE_DACL_PROTECTED != 0 {
		info = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("restore the access list of %s: %w", path, err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.WRITE_OWNER|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open %s to restore its label: %w", path, err)
	}
	defer windows.CloseHandle(h)
	if err := windows.SetKernelObjectSecurity(h, windows.LABEL_SECURITY_INFORMATION, sd); err != nil {
		return fmt.Errorf("restore the label of %s: %w", path, err)
	}
	return nil
}

var (
	advapi32                  = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken = advapi32.NewProc("CreateRestrictedToken")
)

const (
	disableMaxPrivilege = 0x1
	fileDeleteChild     = 0x40
	writeRestricted     = 0x8
)

// RestrictedToken is a primary token derived from this process's: every
// privilege but change-notify removed, write access restricted to sids and the
// logon session (a write needs both the user and one of these to be allowed),
// and Low integrity. The caller closes it.
func RestrictedToken(sids []string) (windows.Token, error) {
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &cur); err != nil {
		return 0, err
	}
	defer cur.Close()
	var restrict []windows.SIDAndAttributes
	for _, s := range sids {
		sid, err := windows.StringToSid(s)
		if err != nil {
			return 0, err
		}
		restrict = append(restrict, windows.SIDAndAttributes{Sid: sid})
	}
	groups, err := cur.GetTokenGroups()
	if err != nil {
		return 0, err
	}
	for _, g := range groups.AllGroups() {
		if g.Attributes&windows.SE_GROUP_LOGON_ID != 0 {
			restrict = append(restrict, windows.SIDAndAttributes{Sid: g.Sid})
		}
	}
	var tok windows.Token
	var first *windows.SIDAndAttributes
	if len(restrict) > 0 {
		first = &restrict[0]
	}
	r, _, e := procCreateRestrictedToken.Call(uintptr(cur), disableMaxPrivilege|writeRestricted,
		0, 0, 0, 0, uintptr(len(restrict)), uintptr(unsafe.Pointer(first)), uintptr(unsafe.Pointer(&tok)))
	if r == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken: %w", e)
	}
	low, err := windows.CreateWellKnownSid(windows.WinLowLabelSid)
	if err != nil {
		tok.Close()
		return 0, err
	}
	tml := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: low, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(tok, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&tml)), tml.Size()); err != nil {
		tok.Close()
		return 0, fmt.Errorf("lower the token to Low integrity: %w", err)
	}
	return tok, nil
}

// Confine makes cmd start under tok (CreateProcessAsUser).
func Confine(cmd *exec.Cmd, tok windows.Token) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = syscall.Token(tok)
}
