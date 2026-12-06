//go:build windows

package winacl

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	//lint:ignore typeassert DeleteAce, CreateRestrictedToken and GetKernelObjectSecurity are called through LazyProc.Call with unsafe.Pointer arguments, reading a stored descriptor from its buffer, an ACL's AclSize, an ACE's SID (GetAce) and an ACE's body needs unsafe.Pointer, and SetTokenInformation takes TOKEN_MANDATORY_LABEL and TOKEN_DEFAULT_DACL as a *byte sized by unsafe.Sizeof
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

// Canonical is the final path of the directory, from its open handle: every
// link, junction and short name resolved, in the volume's case, as a DOS path.
func (System) Canonical(path string) (string, error) {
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
	buf := make([]uint16, windows.MAX_LONG_PATH)
	// Flags 0: FILE_NAME_NORMALIZED | VOLUME_NAME_DOS.
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	s := windows.UTF16ToString(buf[:n])
	if rest, ok := strings.CutPrefix(s, `\\?\UNC\`); ok {
		return `\\` + rest, nil
	}
	return strings.TrimPrefix(s, `\\?\`), nil
}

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

// Preflight checks, changing nothing, that path can be granted
// (DH-ADR-SANDBOX-6): an existing directory, not a volume's root, on a file
// system with access lists and labels (NTFS or ReFS), whose access list the
// caller may read and change.
func Preflight(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	vol := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(p, &vol[0], uint32(len(vol))); err != nil {
		return fmt.Errorf("find the volume of %s: %w", path, err)
	}
	if strings.EqualFold(strings.TrimRight(windows.UTF16ToString(vol), `\`), strings.TrimRight(path, `\`)) {
		return fmt.Errorf("%s is the root of a volume; a grant there would reach every directory on it", path)
	}
	fsName := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumeInformation(&vol[0], nil, 0, nil, nil, nil, &fsName[0], uint32(len(fsName))); err != nil {
		return fmt.Errorf("read the file system of %s: %w", path, err)
	}
	if fs := windows.UTF16ToString(fsName); !strings.EqualFold(fs, "NTFS") && !strings.EqualFold(fs, "ReFS") {
		return fmt.Errorf("%s is on %s, which keeps no access lists or labels; only NTFS and ReFS can be granted", path, fs)
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("you may not change the access list of %s: %w", path, err)
	}
	return windows.CloseHandle(h)
}

// Descriptor is the SDDL of the directory's access list and label as the file
// system stores them (stored). A null label list is written as none: NTFS
// keeps a label list once one was set, and a null one means the same (no
// label, Medium by default). Only its auto-inherited flag is kept, as "S:AI",
// so that cleanup can put the flag back (putBackLabel).
func (System) Descriptor(path string) (string, error) {
	sd, err := stored(path, descInfo)
	if err != nil {
		return "", fmt.Errorf("read the descriptor of %s: %w", path, err)
	}
	s := sd.String()
	if sacl, _, err := sd.SACL(); sacl == nil || err != nil {
		if i := strings.Index(s, "S:"); i >= 0 {
			s = s[:i]
		}
		if ctl, _, err := sd.Control(); err == nil && ctl&windows.SE_SACL_AUTO_INHERITED != 0 {
			s += "S:AI"
		}
	}
	return s, nil
}

// stored is the descriptor of path as the file system keeps it, read through
// the handle with GetKernelObjectSecurity. GetNamedSecurityInfo and
// GetSecurityInfo are not used to read it: for a descriptor whose access list
// and label list are both not auto-inherited (one written by an older API or
// tool), they return a view converted against the parent's descriptor
// (ConvertToAutoInheritPrivateObjectSecurity), with the entries the parent
// hands down marked inherited, while one of the two auto-inherited is returned
// as stored. Removing a label clears the label list's auto-inherited flag, so
// that view of an unchanged access list would differ before and after a
// cleanup.
func stored(path string, info windows.SECURITY_INFORMATION) (*windows.SECURITY_DESCRIPTOR, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	for n := uint32(512); ; {
		buf := make([]uint64, (n+7)/8) // a descriptor's fields are aligned
		var need uint32
		r, _, e := procGetKernelObjectSecurity.Call(uintptr(h), uintptr(info), uintptr(unsafe.Pointer(&buf[0])), uintptr(n), uintptr(unsafe.Pointer(&need)))
		if r != 0 {
			return (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&buf[0])), nil
		}
		if !errors.Is(e, windows.ERROR_INSUFFICIENT_BUFFER) || need <= n {
			return nil, e
		}
		n = need
	}
}

// sealLabel is a Medium mandatory label, inherited by everything below, that
// forbids a lower integrity level both writing and reading.
const sealLabel = "S:(ML;OICI;NWNR;;;ME)"

// SealHome gives each of dirs that exists sealLabel (DH-D-SANDBOX-7): a Low
// token can then neither read what is in it nor connect to a socket in it.
// The harness created these directories and nobody below Medium may use them,
// so the label is kept and not journalled; a directory that already carries
// it is left alone.
func SealHome(dirs ...string) error {
	sd, err := windows.SecurityDescriptorFromString(sealLabel)
	if err != nil {
		return err
	}
	sacl, _, err := sd.SACL()
	if err != nil {
		return err
	}
	for _, d := range dirs {
		cur, err := windows.GetNamedSecurityInfo(d, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the label of %s: %w", d, err)
		}
		if strings.Contains(cur.String(), sealLabel[2:]) {
			continue
		}
		if err := windows.SetNamedSecurityInfo(d, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl); err != nil {
			return fmt.Errorf("label %s against reading from below: %w", d, err)
		}
	}
	return nil
}

// Grant adds, in one call, an inheritable allow of read, write and execute for
// sid, an inheritable deny of delete-child on containers (deleting then needs
// DELETE on the child itself), and the Low label. Under Connect the allow is of
// read and write, inherited by the files in path only, with no deny.
func (System) Grant(path, sid, rights string) error {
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
	entries := []windows.EXPLICIT_ACCESS{
		{AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.FILE_GENERIC_EXECUTE | windows.DELETE,
			AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT, Trustee: trustee},
		{AccessPermissions: fileDeleteChild, AccessMode: windows.DENY_ACCESS, Inheritance: windows.SUB_CONTAINERS_ONLY_INHERIT, Trustee: trustee},
	}
	switch rights {
	case Edits:
	case Connect:
		entries = []windows.EXPLICIT_ACCESS{{AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE,
			AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_OBJECTS_ONLY_INHERIT | windows.INHERIT_ONLY, Trustee: trustee}}
	default:
		return fmt.Errorf("unknown grant rights %q", rights)
	}
	dacl, err := windows.ACLFromEntries(entries, old)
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

// Revoke removes every explicit allow and deny entry for sid, leaving all
// other entries, inherited or added since, as they are and the list's
// protection unchanged. A list holding no entry for sid (a grant journalled but
// never made) is not written. A directory journalled with no access list gets
// a null one back once nothing else is in it. With dropLabel the label is
// written from original, so a directory that had none has none. Last, a list
// that original had in the form before auto-inheritance gets that form back
// (keepForm).
func (System) Revoke(path, sid, original string, dropLabel bool) error {
	s, err := windows.StringToSid(sid)
	if err != nil {
		return err
	}
	orig, perr := windows.SecurityDescriptorFromString(original)
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the access list of %s: %w", path, err)
	}
	cur, _, err := sd.DACL()
	if err != nil {
		return err
	}
	dacl, removed, err := without(cur, s)
	if err != nil {
		return fmt.Errorf("remove %s from the access list of %s: %w", sid, path, err)
	}
	null := strings.Contains(original, "D:NO_ACCESS_CONTROL") && dacl != nil && dacl.AceCount == 0
	if null {
		dacl = nil
	}
	if removed || null {
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			return fmt.Errorf("revoke %s on %s: %w", sid, path, err)
		}
	}
	if perr != nil {
		if dropLabel {
			return fmt.Errorf("parse the journalled descriptor of %s: %w", path, perr)
		}
		return nil
	}
	if dropLabel {
		if err := putBackLabel(path, original, orig); err != nil {
			return err
		}
	}
	return keepForm(path, orig)
}

// putBackLabel writes on path the label of orig, the journalled descriptor
// (original as text), or removes path's label when original had none.
func putBackLabel(path, original string, orig *windows.SECURITY_DESCRIPTOR) error {
	if HasLabel(original) {
		// Written as the original was set, so its inheritance flags match.
		sacl, _, err := orig.SACL()
		if err != nil {
			return err
		}
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl); err != nil {
			return fmt.Errorf("put back the label of %s: %w", path, err)
		}
		return nil
	}
	// The label list's auto-inherited flag ("S:AI" in Descriptor) is kept only
	// when the write asks for it; without it the write clears the flag.
	ctl, _, err := orig.Control()
	if err != nil {
		return err
	}
	if ctl&windows.SE_SACL_AUTO_INHERITED != 0 {
		if err := orig.SetControl(windows.SE_SACL_AUTO_INHERIT_REQ, windows.SE_SACL_AUTO_INHERIT_REQ); err != nil {
			return err
		}
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.WRITE_OWNER|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open %s to remove its label: %w", path, err)
	}
	defer windows.CloseHandle(h)
	if err := windows.SetKernelObjectSecurity(h, windows.LABEL_SECURITY_INFORMATION, orig); err != nil {
		return fmt.Errorf("remove the label of %s: %w", path, err)
	}
	return nil
}

// keepForm writes orig's access list back on path when the two differ only in
// Windows' auto-inheritance form. A list neither auto-inherited nor protected
// (written by an older API or tool, as the GitHub Windows runner's TEMP hands
// it down) is converted by any write through SetNamedSecurityInfo, the
// grant's included: the entries matching what the parent hands down are
// marked inherited and the list auto-inherited. Access is unchanged, but the
// directory would from then on follow changes of its parent, which it did not.
// When nothing else changed since, the original list goes back as it was, by a
// write that does no inheritance processing; a list with entries added or
// removed since keeps the new form. Subdirectories the grant's propagation
// converted are not journalled and keep the auto-inherited form. The list is
// read as stored, as Descriptor reads it.
func keepForm(path string, orig *windows.SECURITY_DESCRIPTOR) error {
	ctl, _, err := orig.Control()
	if err != nil {
		return err
	}
	if ctl&windows.SE_DACL_PRESENT == 0 || ctl&(windows.SE_DACL_AUTO_INHERITED|windows.SE_DACL_PROTECTED) != 0 {
		return nil
	}
	want, _, err := orig.DACL()
	if err != nil || want == nil {
		return err
	}
	sd, err := stored(path, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the access list of %s: %w", path, err)
	}
	now, _, err := sd.Control()
	if err != nil {
		return err
	}
	cur, _, err := sd.DACL()
	if err != nil || cur == nil || now&windows.SE_DACL_AUTO_INHERITED == 0 || now&windows.SE_DACL_PROTECTED != 0 {
		return err
	}
	if same, err := sameEntries(cur, want); err != nil || !same {
		return err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.WRITE_DAC|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open %s to put back the form of its access list: %w", path, err)
	}
	defer windows.CloseHandle(h)
	if err := windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION, orig); err != nil {
		return fmt.Errorf("put back the form of the access list of %s: %w", path, err)
	}
	return nil
}

// sameEntries reports whether a and b hold the same entries in the same order,
// each marked inherited or not.
func sameEntries(a, b *windows.ACL) (bool, error) {
	if a.AceCount != b.AceCount {
		return false, nil
	}
	for i := uint32(0); i < uint32(a.AceCount); i++ {
		var x, y *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(a, i, &x); err != nil {
			return false, err
		}
		if err := windows.GetAce(b, i, &y); err != nil {
			return false, err
		}
		if x.Header.AceType != y.Header.AceType || x.Header.AceSize != y.Header.AceSize ||
			x.Header.AceFlags&^windows.INHERITED_ACE != y.Header.AceFlags&^windows.INHERITED_ACE {
			return false, nil
		}
		// The entry's body follows its four-byte header.
		n := int(x.Header.AceSize) - 4
		if n > 0 && !bytes.Equal(unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(x), 4)), n), unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(y), 4)), n)) {
			return false, nil
		}
	}
	return true, nil
}

// without is a copy of acl lacking the explicit allow and deny entries for sid,
// and whether it held any. A null list stays null.
func without(acl *windows.ACL, sid *windows.SID) (*windows.ACL, bool, error) {
	if acl == nil {
		return nil, false, nil
	}
	removed := false
	size := int(*(*uint16)(unsafe.Add(unsafe.Pointer(acl), 2))) // ACL.AclSize
	buf := make([]uint64, (size+7)/8)
	out := (*windows.ACL)(unsafe.Pointer(&buf[0]))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(out)), size), unsafe.Slice((*byte)(unsafe.Pointer(acl)), size))
	for i := int(out.AceCount) - 1; i >= 0; i-- {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(out, uint32(i), &ace); err != nil {
			return nil, false, err
		}
		t := ace.Header.AceType
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 || (t != windows.ACCESS_ALLOWED_ACE_TYPE && t != windows.ACCESS_DENIED_ACE_TYPE) {
			continue
		}
		if !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(sid) {
			continue
		}
		if r, _, err := procDeleteAce.Call(uintptr(unsafe.Pointer(out)), uintptr(i)); r == 0 {
			return nil, false, err
		}
		removed = true
	}
	return out, removed, nil
}

var (
	advapi32                    = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken   = advapi32.NewProc("CreateRestrictedToken")
	procDeleteAce               = advapi32.NewProc("DeleteAce")
	procGetKernelObjectSecurity = advapi32.NewProc("GetKernelObjectSecurity")
)

// worldSID is Everyone (S-1-1-0).
const worldSID = "S-1-1-0"

const (
	disableMaxPrivilege = 0x1
	fileDeleteChild     = 0x40
	writeRestricted     = 0x8
)

// RestrictedToken is a primary token derived from this process's: every
// privilege but change-notify removed, write access restricted to sids and the
// logon session (a write needs both the user and one of these to be allowed),
// and Low integrity. The caller closes it.
//
// Nothing broader is a restricting SID. In particular Everyone is not, though
// .NET (pwsh, powershell) cannot start without it: bcrypt.dll opens the
// kernel's random-number device (\Device\CNG) for writing, which grants write
// only to Everyone and to app containers (whose SIDs cannot restrict a token).
// As a restricting SID Everyone would let the start write any Low-labelled
// object that grants Everyone write, outside every granted root.
func RestrictedToken(sids []string) (windows.Token, error) {
	return restrictedToken(sids, false, false)
}

// HelperToken is RestrictedToken with Everyone also a restricting SID, for a
// helper program the harness itself starts in a directory it made (LibreOffice,
// a plugin's interpreter). Native runtimes such as CPython and LibreOffice load
// bcrypt.dll, whose initialisation opens \Device\CNG for write, and without
// Everyone they cannot start at all (STATUS_DLL_INIT_FAILED). The cost is the
// one RestrictedToken names: the start may also write a Low-labelled object
// that grants Everyone write. Objects labelled Medium or above, the user's
// files among them, stay unwritable. A command gets it only within MsysToken,
// when its program is an msys program.
func HelperToken(sids []string) (windows.Token, error) {
	return restrictedToken(sids, true, false)
}

// MsysToken is HelperToken with the user also a restricting SID, for an msys
// program (Git Bash and the tools beside it) run from the harness's private copy
// of its runtime (operator decision `msys-shells-under-token`). The msys runtime
// creates its namespace, shared memory and signal pipes with access lists that
// grant only Everyone, or only the user and SYSTEM; without both as restricting
// SIDs it cannot start (NtCreateDirectoryObject 0xC0000022, "couldn't create
// signal pipe"). The cost: such a start may also write any Low-labelled object
// that the user may write, which includes AppData\LocalLow, the write roots
// granted to other starts and the tool endpoint directories. Low integrity still
// keeps every Medium-labelled object, the user's files and registry among them,
// unwritable.
func MsysToken(sids []string) (windows.Token, error) {
	return restrictedToken(sids, true, true)
}

func restrictedToken(sids []string, everyone, user bool) (windows.Token, error) {
	if everyone {
		sids = append(slices.Clone(sids), worldSID)
	}
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &cur); err != nil {
		return 0, err
	}
	defer cur.Close()
	if user {
		u, err := cur.GetTokenUser()
		if err != nil {
			return 0, err
		}
		sids = append(slices.Clone(sids), u.User.Sid.String())
	}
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
	var logon []*windows.SID
	for _, g := range groups.AllGroups() {
		if g.Attributes&windows.SE_GROUP_LOGON_ID != 0 {
			restrict = append(restrict, windows.SIDAndAttributes{Sid: g.Sid})
			logon = append(logon, g.Sid)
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
	if err := ownObjects(cur, tok, logon); err != nil {
		tok.Close()
		return 0, err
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

// ownObjects sets tok's default DACL, the one the process's own new objects get,
// to full access for the user, SYSTEM and the logon session. The inherited one
// grants only the user and SYSTEM, which a write-restricted token cannot write
// with, so even a console's initialisation fails (STATUS_DLL_INIT_FAILED).
func ownObjects(cur, tok windows.Token, logon []*windows.SID) error {
	u, err := cur.GetTokenUser()
	if err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	var ea []windows.EXPLICIT_ACCESS
	for _, s := range append([]*windows.SID{u.User.Sid, system}, logon...) {
		ea = append(ea, windows.EXPLICIT_ACCESS{AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.GRANT_ACCESS,
			Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(s)}})
	}
	acl, err := windows.ACLFromEntries(ea, nil)
	if err != nil {
		return err
	}
	dd := struct{ DefaultDacl *windows.ACL }{acl}
	if err := windows.SetTokenInformation(tok, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&dd)), uint32(unsafe.Sizeof(dd))); err != nil {
		return fmt.Errorf("set the token's default DACL: %w", err)
	}
	return nil
}

// Confine sets attr, or a new one when it is nil, to start a program under tok
// (CreateProcessAsUser) and returns it; programs start through
// internal/world/subprocess (SP-12), so this takes their attributes, not a command.
func Confine(attr *syscall.SysProcAttr, tok windows.Token) *syscall.SysProcAttr {
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.Token = syscall.Token(tok)
	return attr
}
