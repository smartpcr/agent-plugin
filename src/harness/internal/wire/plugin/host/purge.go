package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// Purge deletes plugin id's approved copy and state under <home>/plugins/<id>
// only when no process owns it: it takes the ownership lock a start takes
// (LockPath), so a plugin running in this or any other process (or an orphan
// whose stop was never confirmed, which keeps its lock) refuses the purge and
// leaves everything in place. The lock file itself stays: it sits outside the
// purged tree and is never unlinked, so every start and purge, before and
// after, contends on the one file.
func Purge(home string, id plugin.ID) error {
	if id == "" || strings.ContainsAny(string(id), `/\.:`) {
		return plugin.Errorf(plugin.ReasonManifestInvalid, fmt.Sprintf("plugin id %q", id))
	}
	root := filepath.Join(home, "plugins", string(id))
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	lock, err := fsx.TryLock(LockPath(home, id))
	if errors.Is(err, fsx.ErrLocked) {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is in use by a running host: stop it first", id))
	}
	if err != nil {
		return err
	}
	return errors.Join(os.RemoveAll(root), lock.Unlock())
}
