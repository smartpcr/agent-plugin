package launch

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

const (
	// rootPrefix names a host's directory of profiles under the run directory;
	// its lock is the file beside it, held as long as the host runs.
	rootPrefix = "browser-cdp-"
	lockSuffix = ".lock"
	// ownerFile, in a profile, names the browser process that runs on it.
	ownerFile = "dsh-owner.json"
	// orphanExit is how long Sweep waits for a browser whose host died to exit
	// by itself (its pipe has closed) before it kills it, and again after.
	orphanExit = 3 * time.Second
)

// Root is this host's own directory of profiles under the run directory. Its
// lock is a kernel lock, so a host that dies, however it dies, frees it.
type Root struct {
	dir  string
	lock *fsx.FileLock
}

// OpenRoot makes and locks a fresh Root under runDir (home.Layout.Run()). The
// lock comes first: Sweep finds a directory by it.
func OpenRoot(runDir string) (*Root, error) {
	if err := home.EnsurePrivateDir(runDir); err != nil {
		return nil, fmt.Errorf("launch: the run directory: %w", err)
	}
	dir := filepath.Join(runDir, rootPrefix+strings.ToLower(rand.Text()))
	lock, err := fsx.TryLock(dir + lockSuffix)
	if err != nil {
		return nil, fmt.Errorf("launch: the profiles lock: %w", err)
	}
	r := &Root{dir: dir, lock: lock}
	if err := home.EnsurePrivateDir(dir); err != nil {
		return nil, errors.Join(fmt.Errorf("launch: the profiles directory: %w", err), r.Close())
	}
	return r, nil
}

// Dir is where Start makes this host's profiles.
func (r *Root) Dir() string { return r.dir }

// Close removes the directory, which no browser may use any more, and its lock.
// A directory it cannot remove keeps its lock file, for a later Sweep.
func (r *Root) Close() error {
	err := removeAll(r.dir)
	uerr := r.lock.Unlock()
	if err == nil && uerr == nil {
		err = os.Remove(r.dir + lockSuffix)
	}
	return errors.Join(err, uerr)
}

// Sweep clears what hosts that died left under runDir: for each Root whose lock
// is free it ends the browser of every profile still running, then removes the
// profiles. A running host's Root is left alone. It returns the directories it
// removed; a directory it could not clear is reported and left for the next one.
func Sweep(ctx context.Context, runDir string) (removed []string, err error) {
	locks, err := filepath.Glob(filepath.Join(runDir, rootPrefix+"*"+lockSuffix))
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, path := range locks {
		lock, err := fsx.TryLock(path)
		if errors.Is(err, fsx.ErrLocked) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		dir := strings.TrimSuffix(path, lockSuffix)
		if err := sweepRoot(ctx, dir); err != nil {
			errs = append(errs, err, lock.Unlock())
			continue
		}
		if err := errors.Join(lock.Unlock(), os.Remove(path)); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, dir)
	}
	return removed, errors.Join(errs...)
}

func sweepRoot(ctx context.Context, dir string) error {
	owners, err := filepath.Glob(filepath.Join(dir, profilePrefix+"*", ownerFile))
	if err != nil {
		return err
	}
	for _, path := range owners {
		if err := endOrphan(ctx, path); err != nil {
			return err
		}
	}
	if err := removeAll(dir); err != nil {
		return fmt.Errorf("launch: sweep %s: %w", dir, err)
	}
	return nil
}

// owner is the browser process of a profile: Start tells it from another
// process that got the same pid later.
type owner struct {
	Pid   int    `json:"pid"`
	Start string `json:"start"`
}

func writeOwner(profile string, pid int) error {
	b, err := json.Marshal(owner{Pid: pid, Start: subprocess.PidStart(pid)})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(profile, ownerFile), b, 0o600); err != nil {
		return fmt.Errorf("launch: the profile's owner: %w", err)
	}
	return nil
}

// endOrphan sees the browser an owner file names gone. One with no recorded
// start identity cannot be told from another process, so it is never killed.
func endOrphan(ctx context.Context, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("launch: sweep: %w", err)
	}
	var o owner
	if err := json.Unmarshal(b, &o); err != nil || o.Pid <= 0 || o.Start == "" {
		return nil
	}
	if gone(ctx, o) {
		return nil
	}
	_, err = subprocess.KillPid(o.Pid, o.Start)
	if gone(ctx, o) {
		return nil
	}
	return errors.Join(fmt.Errorf("launch: sweep: Chrome (pid %d) of a host that died is still running on %s", o.Pid, filepath.Dir(path)), err)
}

// gone waits up to orphanExit for o to leave.
func gone(ctx context.Context, o owner) bool {
	deadline := time.Now().Add(orphanExit)
	for subprocess.PidStart(o.Pid) == o.Start {
		if ctx.Err() != nil || time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}
