//go:build scenario && windows

package scenarios

import "golang.org/x/sys/windows"

// volumeFileSystem is the file system name of the volume holding path ("NTFS",
// "FAT32", "exFAT", ...), read as winacl.Preflight reads it.
func volumeFileSystem(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	vol := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(p, &vol[0], uint32(len(vol))); err != nil {
		return "", err
	}
	name := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumeInformation(&vol[0], nil, 0, nil, nil, nil, &name[0], uint32(len(name))); err != nil {
		return "", err
	}
	return windows.UTF16ToString(name), nil
}
