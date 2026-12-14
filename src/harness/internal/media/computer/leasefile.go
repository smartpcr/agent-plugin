package computer

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// LeaseFileName is the desktop lease's lock file when the desktop has no
// display name to tell it from another of the user's desktops.
const LeaseFileName = "computer-desktop.lock"

// DesktopLeaseFile is the desktop lease's lock file (DH-ADR-MEDIA-6 (d)): in
// the user's runtime directory and never in a dsh home, so every dsh process of
// the user that can drive this desktop contends for it whatever its --home. On
// Windows it is %LOCALAPPDATA%\dsh\run; elsewhere it is $XDG_RUNTIME_DIR, else
// dsh/run in the user's own cache directory (never a shared directory another
// user could make first), and the name carries a hash of
// the display ($WAYLAND_DISPLAY, else $DISPLAY) so two desktops of one user do
// not contend. The directory is made when the lease is first taken.
func DesktopLeaseFile() (string, error) {
	var dir, display string
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" || !filepath.IsAbs(base) {
			var err error
			if base, err = os.UserCacheDir(); err != nil {
				return "", fmt.Errorf("computer: no runtime directory for the desktop lease: %w", err)
			}
		}
		dir = filepath.Join(base, "dsh", "run")
	} else {
		dir = os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" || !filepath.IsAbs(dir) {
			base, err := os.UserCacheDir()
			if err != nil {
				return "", fmt.Errorf("computer: no runtime directory for the desktop lease: %w", err)
			}
			dir = filepath.Join(base, "dsh", "run")
		}
		display = cmp.Or(os.Getenv("WAYLAND_DISPLAY"), os.Getenv("DISPLAY"))
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("computer: no absolute runtime directory for the desktop lease")
	}
	if display == "" {
		return filepath.Join(dir, LeaseFileName), nil
	}
	h := sha256.Sum256([]byte(display))
	return filepath.Join(dir, fmt.Sprintf("computer-desktop-%x.lock", h[:6])), nil
}
