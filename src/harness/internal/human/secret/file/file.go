// Package file is the managed secret store (DH-D-HUMAN-7, DH-ADR-HUMAN-9): the one
// writable source of secret.Store, kept as one encrypted file under
// <home>/secrets/.
//
// Layout of the secrets directory:
//
//	store.json  the envelope: {"format":"dsh-secret-store/1","protection":"file",
//	            "generation":N,"nonce":<base64>,"sealed":<base64>}
//	store.lock  the cross-process lock every writer holds (fsx.Lock). A writer
//	            waits for it while the other writers keep publishing and gives up
//	            only when a whole LockWait passes with nothing published
//	store.key   the 32-byte data key, owner-only (protection "file"); with
//	            protection "keychain" the key is an OS keychain item instead
//	            (package secret/keychain, DH-D-HUMAN-8) and no key file exists
//
// The sealed part is AES-256-GCM over {"entries":[{"ref","value","revision"}]},
// with the envelope's format, protection and generation as additional data, so a
// tampered header fails like a wrong key. The generation counts the writes; an
// entry's revision is the generation that last wrote it, so a caller that read
// revision R and writes with ifRevision R is refused if anybody wrote the entry
// since. A write reads, changes and replaces the whole file under the lock with
// fsx.Replace (stage, sync, rename, directory sync), so two processes setting
// different references both keep their write, and a process killed before the
// rename leaves the old file whole.
//
// Errors name the store file and a byte offset or an entry number, never content:
// a malformed file may hold a value. A store whose key is missing or does not
// open it reads as absent with reason "key-lost", so the environment fallbacks
// still resolve, and writes are refused until the store is reset.
package file

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// File names under the secrets directory.
const (
	StoreFileName = "store.json"
	LockFileName  = "store.lock"
	KeyFileName   = "store.key"
)

// Origin is the store's origin in descriptions and leases.
const Origin = "store"

// DefaultLockWait is how long the lock may stay held with no write published
// before a waiting writer is refused with ReasonBusy.
const DefaultLockWait = 10 * time.Second

// maxStoreFile bounds a store read.
const maxStoreFile = 4 << 20

// Options configures a store.
type Options struct {
	// Keys holds the data key; nil keeps it in KeyFile(dir).
	Keys Keys
	// LockWait is how long a writer waits on a held lock while no other write is
	// published; zero is DefaultLockWait. It tells a stuck holder, not a busy
	// store: a wait during which the store's generation moved starts again, and
	// the caller's context is what bounds the whole wait.
	LockWait time.Duration
}

// Store is the managed store over one secrets directory.
type Store struct {
	dir      string
	keys     Keys
	lockWait time.Duration
}

var _ secret.Writer = (*Store)(nil)

// New returns the store kept in dir (home.Layout.Secrets). Nothing is read or
// created until the first call.
func New(dir string, opt Options) *Store {
	s := &Store{dir: dir, keys: opt.Keys, lockWait: opt.LockWait}
	if s.keys == nil {
		s.keys = KeyFile(dir)
	}
	if s.lockWait <= 0 {
		s.lockWait = DefaultLockWait
	}
	return s
}

// Origin implements secret.Source.
func (*Store) Origin() string { return Origin }

// Protection names where the data key is kept.
func (s *Store) Protection() string { return s.keys.Protection() }

// state is the store as read: whether a file exists, whether its key opened it,
// and its contents.
type state struct {
	exists     bool
	keyLost    bool
	generation uint64
	entries    []entry
}

func (st state) find(r secret.Ref) (entry, bool) {
	i := slices.IndexFunc(st.entries, func(e entry) bool { return e.Ref == r.String() })
	if i < 0 {
		return entry{}, false
	}
	return st.entries[i], true
}

// Lookup implements secret.Source. A store with a lost key has no value.
func (s *Store) Lookup(ctx context.Context, r secret.Ref) (secret.Value, bool, error) {
	st, err := s.read(ctx)
	if err != nil || st.keyLost {
		return secret.Value{}, false, err
	}
	e, ok := st.find(r)
	if !ok {
		return secret.Value{}, false, nil
	}
	return secret.NewValue(e.Value), true, nil
}

// Stat implements secret.Writer.
func (s *Store) Stat(ctx context.Context, r secret.Ref) (secret.Stat, error) {
	st, err := s.read(ctx)
	if err != nil {
		return secret.Stat{}, err
	}
	out := secret.Stat{Revision: secret.RevisionAbsent, Protection: s.Protection()}
	if st.keyLost {
		reason, err := s.lostReason(ctx)
		if err != nil {
			return secret.Stat{}, err
		}
		out.Reason = strings.TrimPrefix(string(reason), "secret/")
		return out, nil
	}
	if e, ok := st.find(r); ok {
		out.Present, out.Revision = true, revision(e.Revision)
	}
	return out, nil
}

// Get reads r from this store alone and, unlike Lookup, fails when the store
// cannot be read: ReasonKeyMissing when the key's keychain item is gone,
// ReasonKeyLost when the key does not open the store, ReasonNotConfigured when r
// is not stored.
func (s *Store) Get(ctx context.Context, r secret.Ref) (secret.Value, error) {
	st, err := s.read(ctx)
	if err != nil {
		return secret.Value{}, err
	}
	if st.keyLost {
		reason, err := s.lostReason(ctx)
		if err != nil {
			return secret.Value{}, err
		}
		return secret.Value{}, herr.Newf(reason, "%s: the secret store cannot be read: its key is %s", r, strings.TrimPrefix(string(reason), "secret/key-"))
	}
	e, ok := st.find(r)
	if !ok {
		return secret.Value{}, herr.Newf(secret.ReasonNotConfigured, "%s is not in the secret store", r)
	}
	return secret.NewValue(e.Value), nil
}

// lostReason tells a key whose keychain item is gone (ReasonKeyMissing) from one
// that is present but does not open the store (ReasonKeyLost).
func (s *Store) lostReason(ctx context.Context) (herr.Reason, error) {
	m, ok := s.keys.(interface {
		Missing(context.Context) (bool, error)
	})
	if !ok {
		return secret.ReasonKeyLost, nil
	}
	missing, err := m.Missing(ctx)
	if err != nil {
		return "", err
	}
	if missing {
		return secret.ReasonKeyMissing, nil
	}
	return secret.ReasonKeyLost, nil
}

// Stored implements secret.Writer: the stored references in order.
func (s *Store) Stored(ctx context.Context) ([]secret.Ref, error) {
	st, err := s.read(ctx)
	if err != nil || st.keyLost {
		return nil, err
	}
	refs := make([]secret.Ref, 0, len(st.entries))
	for _, e := range st.entries {
		refs = append(refs, secret.MustParse(e.Ref)) // checked by open
	}
	return refs, nil
}

// Revision is the store's generation: it changes on every write, so a watcher
// compares it to know whether to refresh leases.
func (s *Store) Revision(ctx context.Context) (string, error) {
	st, err := s.read(ctx)
	if err != nil {
		return "", err
	}
	return revision(st.generation), nil
}

// Set implements secret.Writer.
func (s *Store) Set(ctx context.Context, r secret.Ref, v secret.Value, ifRevision string) (string, error) {
	if r.IsZero() {
		return "", herr.New(secret.ReasonBadRef, "no secret reference given")
	}
	if v.IsZero() {
		return "", herr.Newf(secret.ReasonEmpty, "%s: an empty value is refused; unset the reference instead", r)
	}
	var rev string
	err := s.modify(ctx, func(st *state) (bool, error) {
		cur, ok := st.find(r)
		have := secret.RevisionAbsent
		if ok {
			have = revision(cur.Revision)
		}
		if ifRevision != secret.AnyRevision && ifRevision != have {
			return false, herr.Newf(secret.ReasonStale, "%s: the stored revision is %s, not %s; read it again and retry", r, have, ifRevision)
		}
		st.generation++
		st.entries = slices.DeleteFunc(st.entries, func(e entry) bool { return e.Ref == r.String() })
		st.entries = append(st.entries, entry{Ref: r.String(), Value: v.Reveal(), Revision: st.generation})
		rev = revision(st.generation)
		return true, nil
	})
	if err != nil {
		return "", err
	}
	return rev, nil
}

// Unset implements secret.Writer.
func (s *Store) Unset(ctx context.Context, r secret.Ref) error {
	return s.UnsetIf(ctx, r, secret.AnyRevision)
}

// UnsetIf implements secret.ConditionalUnsetter: it removes r only if r's
// revision is still ifRevision, under the same lock as the check.
func (s *Store) UnsetIf(ctx context.Context, r secret.Ref, ifRevision string) error {
	if r.IsZero() {
		return herr.New(secret.ReasonBadRef, "no secret reference given")
	}
	return s.modify(ctx, func(st *state) (bool, error) {
		cur, ok := st.find(r)
		have := secret.RevisionAbsent
		if ok {
			have = revision(cur.Revision)
		}
		if ifRevision != secret.AnyRevision && ifRevision != have {
			return false, herr.Newf(secret.ReasonStale, "%s: the stored revision is %s, not %s; read it again and retry", r, have, ifRevision)
		}
		if !ok {
			return false, nil
		}
		st.generation++
		st.entries = slices.DeleteFunc(st.entries, func(e entry) bool { return e.Ref == r.String() })
		return true, nil
	})
}

// afterStage runs once a write has staged the new file and before it is renamed
// over the old one. Tests replace it to kill a writer at that point.
var afterStage = func() {}

// modify runs change on the current state under the lock and, when it reports a
// change, replaces the file durably.
func (s *Store) modify(ctx context.Context, change func(*state) (bool, error)) error {
	if err := home.EnsurePrivateDir(s.dir); err != nil {
		return herr.Wrap(secret.ReasonSource, err, "the secrets directory is refused")
	}
	lock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	// A writer killed before its rename left its staged file; the next writer
	// removes those older than a day, as fsx asks of a stager.
	_, _ = fsx.SweepStaged(s.dir, 24*time.Hour)

	st, err := s.read(ctx)
	if err != nil {
		return err
	}
	if st.keyLost {
		return herr.New(secret.ReasonKeyLost, "the secret store's key is lost, so its values cannot be read or kept; reset the store to start again")
	}
	key, err := s.keys.Create(ctx)
	if err != nil {
		return err
	}
	changed, err := change(&st)
	if err != nil || !changed {
		return err
	}
	slices.SortFunc(st.entries, func(a, b entry) int {
		switch {
		case a.Ref < b.Ref:
			return -1
		case a.Ref > b.Ref:
			return 1
		}
		return 0
	})
	data, err := seal(key, s.Protection(), st.generation, st.entries)
	if err != nil {
		return err
	}
	err = fsx.Replace(filepath.Join(s.dir, StoreFileName), func(w io.Writer) error {
		if _, err := w.Write(data); err != nil {
			return err
		}
		afterStage()
		return nil
	}, fsx.Options{Perm: 0o600, Durable: true})
	if err != nil {
		return herr.Wrap(secret.ReasonSource, err, "the secret store cannot be written")
	}
	return nil
}

// lockWaitEnded runs each time a wait of LockWait ends with the lock still held,
// before the store looks for a write published during that wait. Tests replace
// it to publish, or to release the lock, at exactly that point.
var lockWaitEnded = func() {}

// lock takes the store's lock, waiting while other writers hold it.
//
// LockWait is not a bound on the whole wait. fsx.Lock takes its turn by trying
// again, every 100 ms once it has backed off, while a process that writes one
// entry after another takes the lock again almost as soon as it releases it. A
// waiter is therefore passed over for most of such a run of writes, and when the
// run outlasts LockWait, as it can on a loaded host, the waiter used to be
// refused as if the holder were stuck, although the lock had been released
// after every write. So the wait is counted against a holder that publishes
// nothing: each time LockWait passes, the store's generation is read, and if it
// moved since the last look the wait starts again. A store that is busy for
// good is waited for until ctx ends, which is the caller's bound.
func (s *Store) lock(ctx context.Context) (*fsx.FileLock, error) {
	path := filepath.Join(s.dir, LockFileName)
	lock, err := fsx.TryLock(path)
	if err == nil {
		return lock, nil
	}
	if !errors.Is(err, fsx.ErrLocked) {
		return nil, herr.Wrap(secret.ReasonBusy, err, "the secret store's lock cannot be taken")
	}
	// The generation is read only once the lock is found held, so a write nobody
	// contends with pays nothing for it. A store that cannot be read counts as
	// one that did not move: its holder is refused after one LockWait, as before.
	seen, _ := s.published()
	for {
		wait, cancel := context.WithTimeout(ctx, s.lockWait)
		lock, err := fsx.Lock(wait, path)
		expired := ctx.Err() == nil && wait.Err() != nil
		cancel()
		if err == nil {
			return lock, nil
		}
		if !expired {
			return nil, herr.Wrap(secret.ReasonBusy, err, "the secret store's lock cannot be taken")
		}
		lockWaitEnded()
		now, ok := s.published()
		if !ok || now == seen {
			return nil, herr.Newf(secret.ReasonBusy, "another process held the secret store's lock for %s and published no write", s.lockWait)
		}
		seen = now
	}
}

// published is the generation of the store file as it stands, read without the
// lock: 0 when there is no file, since the first write publishes generation 1.
// It needs no key, so it also answers for a store whose key is lost. ok is
// false for a store file that cannot be read.
func (s *Store) published() (generation uint64, ok bool) {
	env, _, err := s.readEnvelope()
	return env.Generation, err == nil
}

// readEnvelope reads the store file without opening its sealed part. A missing
// directory or file is no envelope and no error.
func (s *Store) readEnvelope() (env envelope, exists bool, err error) {
	if _, err := os.Lstat(s.dir); errors.Is(err, fs.ErrNotExist) {
		return envelope{}, false, nil
	}
	if err := home.CheckPrivate(s.dir); err != nil {
		return envelope{}, false, herr.Wrap(secret.ReasonSource, err, "the secrets directory is refused")
	}
	path := filepath.Join(s.dir, StoreFileName)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return envelope{}, false, nil
	}
	if err != nil {
		return envelope{}, false, herr.Wrap(secret.ReasonSource, err, StoreFileName+" cannot be read")
	}
	if !info.Mode().IsRegular() {
		return envelope{}, false, herr.New(secret.ReasonSource, StoreFileName+" is refused: it is not a regular file")
	}
	f, err := fsx.Open(path)
	if err != nil {
		return envelope{}, false, herr.Wrap(secret.ReasonSource, err, StoreFileName+" cannot be read")
	}
	defer f.Close()
	if err := home.CheckPrivateFile(f); err != nil {
		return envelope{}, false, herr.Wrap(secret.ReasonSource, err, StoreFileName+" is refused")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStoreFile+1))
	if err != nil {
		return envelope{}, false, herr.Wrap(secret.ReasonSource, err, StoreFileName+" cannot be read")
	}
	if len(data) > maxStoreFile {
		return envelope{}, false, herr.Newf(secret.ReasonCorrupt, "%s is larger than %d bytes", StoreFileName, maxStoreFile)
	}
	env, err = parseEnvelope(data)
	if err != nil {
		return envelope{}, false, err
	}
	return env, true, nil
}

// read reads the store file. A missing directory or file is an empty store.
func (s *Store) read(ctx context.Context) (state, error) {
	env, exists, err := s.readEnvelope()
	if err != nil || !exists {
		return state{}, err
	}
	key, ok, err := s.keys.Load(ctx)
	if err != nil {
		return state{}, err
	}
	if !ok {
		return state{exists: true, keyLost: true, generation: env.Generation}, nil
	}
	entries, opened, err := open(key, env)
	if err != nil {
		return state{}, err
	}
	if !opened {
		return state{exists: true, keyLost: true, generation: env.Generation}, nil
	}
	return state{exists: true, generation: env.Generation, entries: entries}, nil
}

func revision(n uint64) string { return strconv.FormatUint(n, 10) }
