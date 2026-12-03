package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// Purge deletes plugin id's approved copy and state under <home>/plugins/<id>
// only when no process owns it: it takes the same ownership lock a start takes,
// so a plugin running in this or any other process (or an orphan whose stop was
// never confirmed, which keeps its lock) refuses the purge and leaves everything
// in place. The lock file goes last, while still held where the platform allows
// it, so a later start never locks a different file than a live owner holds.
func Purge(home string, id plugin.ID) error {
	if id == "" || strings.ContainsAny(string(id), `/\.:`) {
		return plugin.Errorf(plugin.ReasonManifestInvalid, fmt.Sprintf("plugin id %q", id))
	}
	root := filepath.Join(home, "plugins", string(id))
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	lockPath := filepath.Join(state, LockFile)
	lock, err := fsx.TryLock(lockPath)
	if errors.Is(err, fsx.ErrLocked) {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is in use by a running host: stop it first", id))
	}
	if err != nil {
		return err
	}
	err = errors.Join(removeExcept(root, "state"), removeExcept(state, LockFile))
	if runtime.GOOS != "windows" {
		// An flock survives the unlink: nobody can open the old file any more.
		err = errors.Join(err, os.Remove(lockPath), lock.Unlock())
	} else {
		// An open file cannot be deleted on Windows; a start that locks it in
		// between keeps it, and the same file, which is all exclusion needs.
		err = errors.Join(err, lock.Unlock())
		_ = os.Remove(lockPath)
	}
	if err != nil {
		return err
	}
	// A start racing the purge may have refilled them; that start owns them now.
	_ = os.Remove(state)
	_ = os.Remove(root)
	return nil
}

// removeExcept deletes every entry of dir but keep.
func removeExcept(dir, keep string) error {
	list, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range list {
		if e.Name() != keep {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}
