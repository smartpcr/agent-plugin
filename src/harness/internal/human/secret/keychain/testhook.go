//go:build testhook

package keychain

import (
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// testRing is, in a testhook build, the directory-backed fake keychain
// TestHookEnv names, so a test can run the real dsh on a temp home without
// touching the user's keychain and delete an item between two launches.
func testRing() Ring {
	dir := os.Getenv(TestHookEnv)
	if dir == "" {
		return nil
	}
	return DirRing(dir)
}

// DirRing is a fake keychain keeping each item as an owner-only file in dir.
// Only testhook builds compile it.
func DirRing(dir string) Ring { return dirRing{dir} }

type dirRing struct{ dir string }

func (r dirRing) path(service, account string) string {
	return filepath.Join(r.dir, hex.EncodeToString([]byte(service+"\x00"+account)))
}

func (r dirRing) Get(service, account string) (string, error) {
	b, err := os.ReadFile(r.path(service, account))
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotFound
	}
	return string(b), err
}

func (r dirRing) Set(service, account, value string) error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(r.path(service, account), []byte(value), 0o600)
}

func (r dirRing) Delete(service, account string) error {
	err := os.Remove(r.path(service, account))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}
