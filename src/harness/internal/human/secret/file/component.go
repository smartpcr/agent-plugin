package file

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
)

// Name is the catalogue name of Component.
const Name = "human.secrets"

// Backends of Config.Backend.
const (
	// BackendFile keeps the data key in store.key beside the store.
	BackendFile = "file"
	// BackendKeychain keeps it in the OS keychain and fails closed where none works.
	BackendKeychain = "keychain"
	// BackendAuto (the default) uses the keychain where it works and the file
	// otherwise; a store that already has a key file keeps it. The store's
	// Stat reports which protection it got.
	BackendAuto = "auto"
)

// Config is human.secrets' config: where the encrypted store under the home's
// secrets directory keeps its data key. Empty is "auto" (DH-ADR-HUMAN-9).
type Config struct {
	Backend string `json:"backend,omitempty"`
}

// Component is human.secrets: the process's secret store in the launch's home
// (home.Key), provided under secret.Key, with its key where Config.Backend says
// (DH-D-HUMAN-8). A reference the store lacks falls through to the launch
// environment snapshot (secret.LaunchKey) when boot provides one. It reads and writes only when a holder asks; loading it
// creates nothing, though "keychain" and "auto" probe the keychain with an item
// they delete again.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	layout, ok := home.Key.Lookup(ctx)
	if !ok || layout.Root() == "" {
		return fmt.Errorf("human.secrets is mounted without the launch's home (%s)", home.Key.Name())
	}
	keys, err := SelectKeys(cfg.Backend, layout.Secrets(), keychain.Default())
	if err != nil {
		return fmt.Errorf("human.secrets: %w", err)
	}
	sources := []secret.Source{New(layout.Secrets(), Options{Keys: keys})}
	if env, ok := secret.LaunchKey.Lookup(ctx); ok && env != nil {
		sources = append(sources, secret.EnvSource(env))
	}
	store := secret.NewStore(sources...)
	if _, err := secret.Key.Provide(ctx, store); err != nil {
		return err
	}
	_, err = RefreshOnChange(ctx, layout.Secrets(), store)
	return err
})

// RefreshOnChange refreshes store (secret.Store.Refresh) after each settled
// change to dir, for as long as ctx's fiber lives: another process's sign-out
// or rotation then reaches this process's leases and watched references. The
// watch follows util.watch (watch.Key): set when one is provided, even after
// ctx loaded; a tree without it has no cross-process notice. A failed refresh
// is logged and the next change tries again.
func RefreshOnChange(ctx *cordis.Context, dir string, store *secret.Store) (*cordis.Fiber, error) {
	return ctx.Inject([]string{watch.Key.Name()}, func(wc *cordis.Context) error {
		w, err := watch.Key.Get(wc)
		if err != nil {
			return err
		}
		_, err = w.Watch(wc, watch.Target{Path: dir}, func(error) {
			// A nil or degraded notice both mean "re-read".
			if _, err := store.Refresh(context.Background()); err != nil {
				wc.Logger().Error(fmt.Errorf("%s: refreshing after a change to %s: %w", Name, dir, err))
			}
		})
		return err
	})
}

// SelectKeys is the key backend of a store in dir for backend, over ring. An
// explicit "keychain" fails closed when ring does not work. "auto" honours the
// protection an existing store's envelope records: "keychain" fails closed when
// ring does not work (a transiently unreachable keychain must never read as a
// lost key the operator is told to reset), and "file" uses the key file even
// when store.key is gone (so Stat diagnoses the missing file, not a missing
// keychain item). Only without a readable store does "auto" choose: the key file
// when one is present or ring does not work, the keychain otherwise.
func SelectKeys(backend, dir string, ring keychain.Ring) (Keys, error) {
	switch backend {
	case BackendFile:
		return KeyFile(dir), nil
	case BackendKeychain:
		if err := keychain.Probe(ring); err != nil {
			return nil, err
		}
		return keychain.Key(ring, dir), nil
	case "", BackendAuto:
		// An unreadable or undecodable envelope is left for the store's own
		// reads to report; selection falls through to the absent-store choice.
		if protection, ok, err := storedProtection(dir); err == nil && ok {
			switch protection {
			case keychain.Protection:
				if err := keychain.Probe(ring); err != nil {
					return nil, err
				}
				return keychain.Key(ring, dir), nil
			case ProtectionFile:
				return KeyFile(dir), nil
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, KeyFileName)); err == nil {
			return KeyFile(dir), nil
		}
		if keychain.Probe(ring) != nil {
			return KeyFile(dir), nil
		}
		return keychain.Key(ring, dir), nil
	}
	return nil, fmt.Errorf("backend %q is not built; the backends are file, keychain and auto", backend)
}

// ForgetKeychainKey deletes the keychain item holding the data key of the store
// in dir when, and only when, the store's envelope records protection
// "keychain". An absent store, or one sealed with its key in store.key, leaves
// ring untouched, so a host whose keychain does not work is never contacted.
func ForgetKeychainKey(ctx context.Context, dir string, ring keychain.Ring) error {
	protection, ok, err := storedProtection(dir)
	if err != nil || !ok || protection != keychain.Protection {
		return err
	}
	return keychain.Key(ring, dir).Delete(ctx)
}

// storedProtection is the protection recorded in the envelope of the store in
// dir; ok is false when there is no store.
func storedProtection(dir string) (protection string, ok bool, err error) {
	path := filepath.Join(dir, StoreFileName)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var env envelope
	if err := json.Unmarshal(b, &env); err != nil {
		return "", false, fmt.Errorf("%s: %w", path, err)
	}
	return env.Protection, true, nil
}
