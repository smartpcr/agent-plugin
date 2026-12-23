package install_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/install"
)

var fake string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakessh")
	if err != nil {
		panic(err)
	}
	if fake, err = fakessh.BuildTo(dir); err != nil {
		_ = os.RemoveAll(dir)
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

const helperPath = "/opt/dsh/bin/dsh"

// setup is a fake remote rooted in a temp directory and a local helper build.
func setup(t *testing.T, o fakessh.Options) (install.Options, string, []byte) {
	t.Helper()
	root := t.TempDir()
	o.Root = root
	build := filepath.Join(t.TempDir(), "dsh-linux-amd64")
	body := []byte("#!/bin/sh\necho a helper build\n")
	if err := os.WriteFile(build, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return install.Options{
		Config: ssh.Config{Host: "scratch", HelperPath: helperPath, Program: fake, Env: o.Env()},
		Binary: func(goos, goarch string) (string, error) {
			if goos != "linux" || goarch != "amd64" {
				t.Errorf("asked for a %s/%s build, want linux/amd64", goos, goarch)
			}
			return build, nil
		},
	}, root, body
}

func openHome(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Scenario: Install receipt persisted.
func TestInstallReceiptOutlivesTheHome(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	o, root, body := setup(t, fakessh.Options{})
	db := filepath.Join(t.TempDir(), "dsh.db")
	st := openHome(t, db)
	rs, err := install.OpenReceipts(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	o.Receipts = rs
	at := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	o.Now = func() time.Time { return at }
	if _, err := install.Install(ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(helperPath)))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("remote helper %q, %v: want the upload", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(helperPath+".dsh-upload"))); !os.IsNotExist(err) {
		t.Fatalf("the temporary upload is still there: %v", err)
	}

	st = openHome(t, db)
	defer st.Close(ctx)
	rs, err = install.OpenReceipts(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := rs.Hosts(); len(hosts) != 1 || hosts[0] != "scratch" {
		t.Fatalf("receipt hosts %v, want [scratch]", hosts)
	}
	rc, ok, err := rs.Get("scratch")
	sum := sha256.Sum256(body)
	if err != nil || !ok || rc.Digest != hex.EncodeToString(sum[:]) || !rc.InstalledAt.Equal(at) || rc.HelperPath != helperPath {
		t.Fatalf("receipt %+v, %v, %v: want scratch, the build's digest and %s", rc, ok, err, at)
	}
}

// A Windows remote and an untrusted host are refused before anything is
// uploaded or recorded.
func TestInstallRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		o    fakessh.Options
		want herr.Reason
	}{
		"windows":   {fakessh.Options{Uname: "MINGW64_NT-10.0 x86_64"}, ssh.ReasonUnsupportedRemote},
		"untrusted": {fakessh.Options{Refuse: "Host key verification failed."}, ssh.ReasonConnectFailed},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			o, root, _ := setup(t, tc.o)
			st := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
			defer st.Close(ctx)
			rs, err := install.OpenReceipts(ctx, st)
			if err != nil {
				t.Fatal(err)
			}
			o.Receipts = rs
			if _, err := install.Install(ctx, o); !herr.Has(err, tc.want) {
				t.Fatalf("Install = %v, want %s", err, tc.want)
			}
			if left, _ := os.ReadDir(root); len(left) != 0 || len(rs.Hosts()) != 0 {
				t.Fatalf("remote %v, receipts %v: want nothing uploaded or recorded", left, rs.Hosts())
			}
		})
	}
}

// A short upload is caught on the staged file: the installed helper is left as
// it was, the staged file is removed and nothing is recorded.
func TestTruncatedUploadKeepsTheInstalledHelper(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	o, root, _ := setup(t, fakessh.Options{Truncate: 5})
	live := filepath.Join(root, filepath.FromSlash(helperPath))
	if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
		t.Fatal(err)
	}
	old := []byte("the helper installed before")
	if err := os.WriteFile(live, old, 0o700); err != nil {
		t.Fatal(err)
	}
	st := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
	defer st.Close(ctx)
	rs, err := install.OpenReceipts(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	o.Receipts = rs
	if _, err := install.Install(ctx, o); !herr.Has(err, ssh.ReasonHelperMismatch) {
		t.Fatalf("Install = %v, want %s", err, ssh.ReasonHelperMismatch)
	}
	if got, err := os.ReadFile(live); err != nil || !bytes.Equal(got, old) {
		t.Fatalf("installed helper %q, %v: want it unchanged", got, err)
	}
	if _, err := os.Stat(live + ".dsh-upload"); !os.IsNotExist(err) {
		t.Fatalf("the staged upload is still there: %v", err)
	}
	if len(rs.Hosts()) != 0 {
		t.Fatalf("receipts %v after a failed install", rs.Hosts())
	}
}

// A cancelled upload whose cleanup ssh also stalls still returns, within the
// cleanup bound, with the original cause and the cleanup's failure. The upload
// is cancelled only once its remote line has run the mkdir before the stalled
// cat, so a loaded host still connecting cannot end the install before the
// upload it cancels; the fake's record then shows the cleanup's ssh started and
// was stopped by the bound while stalled, not ended on its own.
func TestCancelledUploadWithAStalledCleanupReturns(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "record")
	o, root, _ := setup(t, fakessh.Options{Stall: []string{"cat", "rm"}, Record: rec})
	o.CleanupTimeout = 2 * time.Second
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := install.Install(ctx, o)
		done <- err
	}()
	staged := filepath.Join(root, filepath.FromSlash(path.Dir(helperPath)))
	// Reaching the mkdir takes as long as the host's load makes it, so the wait
	// has no fixed bound: it ends a minute (or a tenth of what is left, when
	// shorter) before go test's -timeout, so a hang fails here and not as the
	// binary's timeout panic.
	wait := t.Context()
	if end, ok := t.Deadline(); ok {
		var stop context.CancelFunc
		wait, stop = context.WithDeadline(wait, end.Add(-min(time.Minute, time.Until(end)/10)))
		defer stop()
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		_, err := os.Stat(staged)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			// The deferred cancel then ends the install and the cleanup joins it.
			t.Fatalf("stat the staging directory: %v", err)
		}
		select {
		case err := <-done:
			t.Fatalf("Install = %v before its upload reached the stalled cat", err)
		case <-wait.Done():
			b, _ := os.ReadFile(rec)
			t.Fatalf("Install did not reach its upload's mkdir of %s: %v; the fake ssh recorded %q", staged, wait.Err(), b)
		case <-tick.C:
		}
	}
	cancel()
	began := time.Now()
	err := <-done
	if err == nil {
		t.Fatal("a stalled upload installed")
	}
	if took := time.Since(began); took > 30*time.Second {
		t.Fatalf("Install took %s after cancellation", took)
	}
	if !strings.Contains(err.Error(), "remove the staged upload") {
		t.Fatalf("Install = %v: want the cleanup failure reported", err)
	}
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	if starts, exits := strings.Count(string(b), "start "), strings.Count(string(b), "exit "); starts != 3 || exits != 1 {
		t.Fatalf("the fake ssh recorded %q: want uname's run ended and the upload's and the cleanup's stopped while stalled", b)
	}
}

// A receipt pins later connections to the installed helper's digest.
func TestReceiptPinsTheHelper(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	rc := install.Receipt{Host: "scratch", HelperPath: helperPath, Digest: "d-installed"}
	for name, tc := range map[string]struct {
		announced string
		ok        bool
	}{"same": {"d-installed", true}, "other": {"d-replaced", false}} {
		t.Run(name, func(t *testing.T) {
			cfg := rc.Pin(ssh.Config{Host: "scratch", Workspace: t.TempDir(), Program: fake, Env: fakessh.Options{Digest: tc.announced}.Env()})
			c, err := ssh.Open(cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close(ctx)
			err = c.Connect(ctx)
			if tc.ok && err != nil {
				t.Fatalf("Connect to the pinned helper: %v", err)
			}
			if !tc.ok && !herr.Has(err, ssh.ReasonHelperMismatch) {
				t.Fatalf("Connect = %v, want %s", err, ssh.ReasonHelperMismatch)
			}
		})
	}
}

// Receipts.Open takes the helper path and digest from the persisted receipt,
// not from the caller: after the home is reopened, the installed helper
// connects, a replaced one is refused and a host never installed is
// unavailable.
func TestOpenUsesThePersistedPin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	o, root, body := setup(t, fakessh.Options{})
	db := filepath.Join(t.TempDir(), "dsh.db")
	st := openHome(t, db)
	rs, err := install.OpenReceipts(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	o.Receipts = rs
	if _, err := install.Install(ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
	st = openHome(t, db)
	defer st.Close(ctx)
	if rs, err = install.OpenReceipts(ctx, st); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	installed := hex.EncodeToString(sum[:])
	for name, tc := range map[string]struct {
		announced string
		want      herr.Reason
	}{"installed": {installed, ""}, "replaced": {"d-replaced", ssh.ReasonHelperMismatch}} {
		t.Run(name, func(t *testing.T) {
			cfg := ssh.Config{Host: "scratch", HelperPath: "/elsewhere/dsh", HelperDigest: tc.announced, Workspace: t.TempDir(), Program: fake,
				Env: fakessh.Options{Root: root, Digest: tc.announced}.Env()}
			c, rc, err := rs.Open(ctx, cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close(ctx)
			if rc.Digest != installed || rc.HelperPath != helperPath {
				t.Fatalf("receipt %+v, want %s at %s", rc, installed, helperPath)
			}
			err = c.Connect(ctx)
			if tc.want == "" && err != nil {
				t.Fatalf("Connect to the installed helper: %v", err)
			}
			if tc.want != "" && !herr.Has(err, tc.want) {
				t.Fatalf("Connect = %v, want %s", err, tc.want)
			}
		})
	}
	if _, _, err := rs.Open(ctx, ssh.Config{Host: "never", Program: fake}, nil); !herr.Has(err, ssh.ReasonUnavailable) {
		t.Fatalf("Open of a host never installed: %v, want %s", err, ssh.ReasonUnavailable)
	}
}

// Two homes using the same alias get different receipt owners: each home's
// next connection reports only the instance that home lost, and a reinstall
// keeps the owner.
func TestHomesSharingAnAliasOwnTheirReceipts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	receipts := t.TempDir()
	o, root, body := setup(t, fakessh.Options{})
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	env := fakessh.Options{Root: root, Digest: digest, Receipts: receipts}.Env()
	type home struct {
		rs       *install.Receipts
		instance string
		owner    string
	}
	homes := make([]*home, 2)
	connect := func(h *home) []ssh.CleanupReceipt {
		var mu sync.Mutex
		var lost []ssh.CleanupReceipt
		c, rc, err := h.rs.Open(ctx, ssh.Config{Host: "scratch", Workspace: t.TempDir(), Program: fake, Env: env,
			OnLost: func(_ string, l []ssh.CleanupReceipt, _ []string) { mu.Lock(); lost = append(lost, l...); mu.Unlock() }}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		hello, _ := c.Hello()
		if err := c.Close(ctx); err != nil {
			t.Fatal(err)
		}
		h.instance, h.owner = hello.Instance, rc.Owner
		mu.Lock()
		defer mu.Unlock()
		return lost
	}
	for i := range homes {
		st := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
		defer st.Close(ctx)
		rs, err := install.OpenReceipts(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		o.Receipts = rs
		if _, err := install.Install(ctx, o); err != nil {
			t.Fatal(err)
		}
		homes[i] = &home{rs: rs}
		if lost := connect(homes[i]); len(lost) != 0 {
			t.Fatalf("home %d first connection reports %+v, want nothing", i, lost)
		}
	}
	if homes[0].owner == "" || homes[0].owner == homes[1].owner {
		t.Fatalf("owners %q and %q, want two distinct", homes[0].owner, homes[1].owner)
	}
	for i, h := range homes {
		if want := install.Owner("scratch", h.rs.HomeID()); h.owner != want || !strings.HasPrefix(want, "scratch.") || !strings.HasSuffix(want, "."+h.rs.HomeID()) {
			t.Fatalf("home %d owner %q, want the alias plus the home ID %q", i, h.owner, want)
		}
	}
	o.Receipts = homes[0].rs
	rc, err := install.Install(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Owner != homes[0].owner {
		t.Fatalf("reinstall owner %q, want %q kept", rc.Owner, homes[0].owner)
	}
	for i, h := range homes {
		was := h.instance
		lost := connect(h)
		if len(lost) != 1 || lost[0].Instance != was {
			t.Fatalf("home %d reports %+v, want only its instance %s", i, lost, was)
		}
	}
}

// The home ID is made once and survives a reopen of the home; the owner is the
// alias plus that ID, so one home under two aliases has two owners, and an
// alias the owner charset refuses is made safe and bounded.
func TestOwnerIsTheAliasPlusTheHomeID(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "dsh.db")
	st := openHome(t, db)
	rs, err := install.OpenReceipts(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	id := rs.HomeID()
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
	st = openHome(t, db)
	defer st.Close(ctx)
	if rs, err = install.OpenReceipts(ctx, st); err != nil {
		t.Fatal(err)
	}
	if id == "" || rs.HomeID() != id {
		t.Fatalf("home ID %q after reopen, want %q", rs.HomeID(), id)
	}
	if a, b := install.Owner("scratch", id), install.Owner("other", id); a == b || !strings.HasPrefix(a, "scratch.") || !strings.HasSuffix(a, "."+id) {
		t.Fatalf("owners %q and %q, want scratch.<digest>.%s and a different one", a, b, id)
	}
	if a, b := install.Owner("scratch", id), install.Owner("scratch", "h0000000000000000"); a == b {
		t.Fatalf("one alias in two homes has one owner %q", a)
	}
	long := install.Owner("me@host~x/"+strings.Repeat("a", 80), id)
	if !ssh.ValidOwner(long) || !strings.HasPrefix(long, "me-host-x-a") || strings.ContainsAny(long, "@~/") {
		t.Fatalf("owner %q of an unsafe alias", long)
	}
	// Aliases that read alike after the charset and length bound stay apart.
	prefix := strings.Repeat("p", 40)
	for _, pair := range [][2]string{{"user@host", "user-host"}, {prefix + "a", prefix + "b"}, {"a~b", "a/b"}} {
		a, b := install.Owner(pair[0], id), install.Owner(pair[1], id)
		if a == b || !ssh.ValidOwner(a) || !ssh.ValidOwner(b) {
			t.Fatalf("owners of %q and %q: %q and %q, want two distinct valid owners", pair[0], pair[1], a, b)
		}
	}
}

// A receipt recorded under another owner (an earlier owner scheme) keeps it as
// a former owner: the next connection has the helper re-file that owner's
// pending cleanup receipt, reports it and acknowledges it, so nothing is
// stranded; reinstalling keeps the former owner.
func TestFormerOwnerReceiptsAreReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	receipts := t.TempDir()
	o, root, body := setup(t, fakessh.Options{})
	sum := sha256.Sum256(body)
	env := fakessh.Options{Root: root, Digest: hex.EncodeToString(sum[:]), Receipts: receipts}.Env()
	st := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
	defer st.Close(ctx)
	rs, err := install.OpenReceipts(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	o.Receipts = rs
	rc, err := install.Install(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	const legacy = "h0123456789abcdef"
	raw, err := kv.Open(ctx, st, kv.Spec[install.Receipt]{Namespace: install.Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		t.Fatal(err)
	}
	rc.Owner = legacy
	if err := raw.Update(ctx, func(tx *kv.Txn[install.Receipt]) error { return tx.Put(rc.Host, rc) }); err != nil {
		t.Fatal(err)
	}
	// Reopen, as a home restarted after the earlier scheme would.
	if rs, err = install.OpenReceipts(ctx, st); err != nil {
		t.Fatal(err)
	}
	o.Receipts = rs
	pending := filepath.Join(receipts, legacy+"~gone.json")
	b, _ := json.Marshal(ssh.CleanupReceipt{Instance: "gone", Why: "lease lapsed", Clean: true})
	if err := os.WriteFile(pending, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var lost []ssh.CleanupReceipt
	c, rc, err := rs.Open(ctx, ssh.Config{Host: rc.Host, Workspace: t.TempDir(), Program: fake, Env: env,
		OnLost: func(_ string, l []ssh.CleanupReceipt, _ []string) { mu.Lock(); lost = append(lost, l...); mu.Unlock() }}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := install.Owner(rc.Host, rs.HomeID()); rc.Owner != want || len(rc.Former) != 1 || rc.Former[0] != legacy {
		t.Fatalf("receipt owner %q former %q, want %q former [%s]", rc.Owner, rc.Former, want, legacy)
	}
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lost) != 1 || lost[0].Instance != "gone" {
		t.Fatalf("lost %+v, want the former owner's instance gone", lost)
	}
	ents, _ := os.ReadDir(receipts)
	for _, e := range ents {
		if strings.Contains(e.Name(), "gone") {
			t.Fatalf("acknowledged receipt %s is still on the host", e.Name())
		}
	}
	if rc, err = install.Install(ctx, o); err != nil || len(rc.Former) != 1 || rc.Former[0] != legacy {
		t.Fatalf("reinstall former %q, %v; want [%s] kept", rc.Former, err, legacy)
	}
}
