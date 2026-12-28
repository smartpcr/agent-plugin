//go:build windows

package local_test

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/internal/mint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestRestrictedTokenConfinesForReal: the Windows chain is the restricted token;
// its probe stage runs under a token with no roots and has its canary refused. A
// start is created under the start's token, suspended in its job: it writes in
// its granted scratch and nowhere else, reported partial. A user root nobody
// consented to is refused sandbox/consent-denied with its access list untouched,
// and a network-denied policy sandbox/network-unenforceable; neither runs.
//
//dsh:test DH-T-SANDBOX-7, DH-T-SANDBOX-8
func TestRestrictedTokenConfinesForReal(t *testing.T) {
	ctx := context.Background()
	chain := local.Platform()
	if len(chain) != 1 || chain[0].Name() != sandbox.BackendRestrictedToken {
		t.Fatalf("the Windows chain is %v; want the restricted token alone", chain)
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	if err := local.UseDB(ctx, chain[0], db); err != nil {
		t.Fatal(err)
	}
	env := []string{reexecEnv + "=1"}
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	local.SetProbeEnv(t, env...)
	s := newService(t, chain...)
	st := s.Describe(ctx)
	if len(st) != 1 || !st[0].Available || st[0].Canary != string(launch.CanaryRefused) {
		t.Fatalf("Describe = %+v; want restricted-token available with its canary refused", st)
	}
	journal, err := winacl.Open(ctx, db, winacl.System{})
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = journal.Cleanup(ctx) })
	policy := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
		Roots: []mint.Root{{Path: scratch, Source: string(sandbox.SourceScratch)}}})
	exe := command(t)[0]
	for _, row := range []struct {
		name   string
		marker string
		ran    bool
	}{
		{"in the scratch", filepath.Join(scratch, "marker"), true},
		{"beside it", filepath.Join(t.TempDir(), "marker"), false},
	} {
		argv := []string{exe, markerRole, row.marker}
		l, err := s.Prepare(ctx, policy, argv)
		if err != nil {
			t.Fatalf("%s: Prepare: %v", row.name, err)
		}
		p, err := start(t, l, argv)
		if err != nil {
			t.Fatalf("%s: Start: %v", row.name, err)
		}
		if err := p.Wait(); err != nil && row.ran {
			t.Fatalf("%s: Wait: %v", row.name, err)
		}
		if exists(t, row.marker) != row.ran || (p.ExitCode() == 0) != row.ran {
			t.Fatalf("%s: marker exists %v, exit %d; want ran=%v", row.name, exists(t, row.marker), p.ExitCode(), row.ran)
		}
		if c := p.Confinement(); c.Backend != sandbox.BackendRestrictedToken || c.State != sandbox.StatePartial {
			t.Fatalf("%s: Confinement = %+v; want Partial under the restricted token", row.name, c)
		}
	}

	user := t.TempDir()
	before, err := winacl.System{}.Descriptor(user)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		policy sandbox.Policy
		want   herr.Reason
	}{
		{"unconsented root", issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
			Roots: []mint.Root{{Path: user, Source: string(sandbox.SourceWorkingDirectory)}}}), sandbox.CodeConsentDenied},
		{"network denied", sandboxtest.Policy(sandbox.ReadOnly), sandbox.CodeNetworkUnenforceable},
	} {
		argv := command(t)
		l, err := s.Prepare(ctx, row.policy, argv)
		if herr.Kind(err) != row.want || l.Valid() {
			t.Fatalf("%s: Prepare = %v, %v; want %s and no plan", row.name, l, err, row.want)
		}
		if exists(t, argv[2]) {
			t.Fatalf("%s: a refused command ran", row.name)
		}
	}
	if after, _ := (winacl.System{}).Descriptor(user); after != before {
		t.Fatalf("the unconsented root's descriptor changed: %s -> %s", before, after)
	}
	rows, err := journal.Rows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Path != scratch || rows[0].Owner != winacl.OwnerScratch || rows[0].State != winacl.Applied {
		t.Fatalf("journal = %+v; want the scratch's one applied grant", rows)
	}

	// The tool endpoint (DH-D-SANDBOX-7): a start whose policy carries the
	// endpoint's directory connects to the socket in it under its token; one
	// whose policy does not, cannot. The endpoint is granted, journalled as
	// the harness's own, without asking, and may be read and connected to but
	// not written: the socket cannot be replaced.
	ep, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(ep, "t.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tl.Close() })
	admitted, err := policy.WithEndpoint(ep)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		policy sandbox.Policy
		argv   []string
		want   int
	}{
		// The network is allowed (a token cannot deny it): 11 is the socket
		// reached and then TCP; 10 the socket refused.
		{"endpoint admitted", admitted, []string{exe, dialRole, sock, tl.Addr().String()}, 11},
		{"endpoint not admitted", policy, []string{exe, dialRole, sock, tl.Addr().String()}, 10},
		{"socket replaced", admitted, []string{exe, markerRole, filepath.Join(ep, "t.sock")}, 1},
		{"file beside it", admitted, []string{exe, markerRole, filepath.Join(ep, "other")}, 1},
	} {
		l, err := s.Prepare(ctx, row.policy, row.argv)
		if err != nil {
			t.Fatalf("%s: Prepare: %v", row.name, err)
		}
		p, err := start(t, l, row.argv)
		if err != nil {
			t.Fatalf("%s: Start: %v", row.name, err)
		}
		_ = p.Wait()
		if p.ExitCode() != row.want {
			t.Errorf("%s: exit %d, want %d", row.name, p.ExitCode(), row.want)
		}
	}
	if _, err := os.Stat(filepath.Join(ep, "other")); err == nil {
		t.Errorf("the start wrote in the endpoint's directory")
	}
	rows, err = journal.Rows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rows, func(g winacl.Grant) bool {
		return g.Path == ep && g.Owner == winacl.OwnerEndpoint && g.Rights == winacl.Connect && g.State == winacl.Applied
	}) {
		t.Errorf("journal = %+v; want the endpoint's applied grant", rows)
	}
}

// TestRestrictedTokenCannotReadTheHome: a start under the token can read
// neither the home's secrets/ nor connect to a socket in its run/, which the
// backend seals with a Medium no-read-up label (DH-D-SANDBOX-7); it still
// reaches the tool endpoint it was admitted to, and reads beside the home.
//
//dsh:test DH-T-SANDBOX-8
func TestRestrictedTokenCannotReadTheHome(t *testing.T) {
	ctx := context.Background()
	chain := local.Platform()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	if err := local.UseDB(ctx, chain[0], db); err != nil {
		t.Fatal(err)
	}
	env := []string{reexecEnv + "=1"}
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	local.SetProbeEnv(t, env...)
	// A short root: a Unix socket's path is at most 108 bytes.
	short, err := os.MkdirTemp("", "dh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	root, err := winacl.System{}.Canonical(short)
	if err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(root, "home")
	for _, d := range []string{home.SecretsDir, home.RunDir} {
		if err := os.MkdirAll(filepath.Join(h, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(h, home.SecretsDir, "key")
	public := filepath.Join(h, "config.toml")
	for _, f := range []string{secret, public} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listen := func(sock string) {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_ = c.Close()
			}
		}()
	}
	control := filepath.Join(h, home.RunDir, "c.sock")
	listen(control)
	ep, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	listen(filepath.Join(ep, "t.sock"))
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tl.Close() })

	// The limits are not under test, here and in the other tests of this file: the
	// stage is this test binary started again, which can take longer than the
	// product's 5 s on a loaded host.
	s, err := local.New(ctx, local.Config{Home: h, ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, chain)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	journal, err := winacl.Open(ctx, db, winacl.System{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = journal.Cleanup(ctx) })
	scratch, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	policy, err := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
		Roots: []mint.Root{{Path: scratch, Source: string(sandbox.SourceScratch)}}}).WithEndpoint(ep)
	if err != nil {
		t.Fatal(err)
	}
	exe := command(t)[0]
	for _, row := range []struct {
		name string
		argv []string
		want int
	}{
		{"secret read", []string{exe, readRole, secret}, 1},
		{"control socket", []string{exe, dialRole, control, tl.Addr().String()}, 10},
		{"endpoint", []string{exe, dialRole, filepath.Join(ep, "t.sock"), tl.Addr().String()}, 11},
		{"home outside the sealed directories", []string{exe, readRole, public}, 0},
	} {
		l, err := s.Prepare(ctx, policy, row.argv)
		if err != nil {
			t.Fatalf("%s: Prepare: %v", row.name, err)
		}
		p, err := start(t, l, row.argv)
		if err != nil {
			t.Fatalf("%s: Start: %v", row.name, err)
		}
		_ = p.Wait()
		if p.ExitCode() != row.want {
			t.Errorf("%s: exit %d, want %d", row.name, p.ExitCode(), row.want)
		}
	}
	for _, d := range []string{home.SecretsDir, home.RunDir} {
		sd, err := winacl.System{}.Descriptor(filepath.Join(h, d))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sd, "(ML;OICI;NWNR;;;ME)") {
			t.Errorf("%s: descriptor %s; want the Medium no-read-up label", d, sd)
		}
	}
	// The harness itself, at Medium, still reads its store.
	if _, err := os.ReadFile(secret); err != nil {
		t.Errorf("the harness cannot read its own secret: %v", err)
	}
}

// TestRestrictedTokenRefusesAMisplacedEndpoint: a tool endpoint directory that
// is the home's secrets/, lies inside its run/, or lies inside a write root,
// named directly or through a junction, is refused sandbox/invalid-root before
// any label or access list changes (sandbox-ssh.md §6.2): the secrets keep
// their descriptor and the journal stays empty.
//
//dsh:test DH-T-SANDBOX-8
func TestRestrictedTokenRefusesAMisplacedEndpoint(t *testing.T) {
	ctx := context.Background()
	chain := local.Platform()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	if err := local.UseDB(ctx, chain[0], db); err != nil {
		t.Fatal(err)
	}
	local.SetProbeEnv(t, reexecEnv+"=1")
	acl := winacl.System{}
	root, err := acl.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(root, "home")
	secrets, run := filepath.Join(h, home.SecretsDir), filepath.Join(h, home.RunDir)
	inRun := filepath.Join(run, "ep")
	scratch := filepath.Join(root, "scratch")
	inScratch := filepath.Join(scratch, "ep")
	for _, d := range []string{secrets, inRun, inScratch} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	junction := func(name, target string) string {
		link := filepath.Join(root, name)
		if out, err := exec.Command(`C:\Windows\System32\cmd.exe`, "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v: %s", err, out)
		}
		return link
	}
	toRun, toScratch := junction("to-run", inRun), junction("to-scratch", inScratch)
	// Not there yet: resolved through its nearest existing ancestor.
	absent := filepath.Join(junction("to-home", h), home.RunDir, "later")
	// A junction loop cannot be resolved at all.
	loop := filepath.Join(root, "loop-a")
	junction("loop-a", filepath.Join(root, "loop-b"))
	junction("loop-b", loop)
	before, err := acl.Descriptor(secrets)
	if err != nil {
		t.Fatal(err)
	}

	s, err := local.New(ctx, local.Config{Home: h, ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, chain)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	journal, err := winacl.Open(ctx, db, acl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = journal.Cleanup(ctx) })
	policy := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
		Roots: []mint.Root{{Path: scratch, Source: string(sandbox.SourceScratch)}}})
	// What cannot be resolved is refused, not assumed disjoint.
	if p, err := policy.WithEndpoint(loop); err != nil {
		t.Fatal(err)
	} else if l, err := s.Prepare(ctx, p, command(t)); herr.Kind(err) != sandbox.CodePreparationFailed || l.Valid() {
		t.Errorf("endpoint %s: Prepare = %v, %v; want %s and no plan", loop, l, err, sandbox.CodePreparationFailed)
	}
	if after, _ := acl.Descriptor(secrets); after != before {
		t.Errorf("an unresolvable endpoint sealed the secrets: %s -> %s", before, after)
	}
	for _, ep := range []string{secrets, inRun, toRun, absent, inScratch, toScratch} {
		p, err := policy.WithEndpoint(ep)
		if err != nil {
			t.Fatal(err)
		}
		argv := command(t)
		l, err := s.Prepare(ctx, p, argv)
		if herr.Kind(err) != sandbox.CodeInvalidRoot || l.Valid() {
			t.Errorf("endpoint %s: Prepare = %v, %v; want %s and no plan", ep, l, err, sandbox.CodeInvalidRoot)
		}
	}
	if after, _ := acl.Descriptor(secrets); after != before {
		t.Errorf("the secrets' descriptor changed: %s -> %s", before, after)
	}
	if rows, err := journal.Rows(ctx); err != nil || len(rows) != 0 {
		t.Errorf("journal = %+v, %v; want no grant", rows, err)
	}
	// Beside them the endpoint is admitted.
	ok, err := policy.WithEndpoint(filepath.Join(root, "ep"))
	if err == nil {
		err = os.Mkdir(ok.Endpoint(), 0o700)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prepare(ctx, ok, command(t)); err != nil {
		t.Errorf("an endpoint outside the home and the roots: %v", err)
	}
}

// A helper root the harness made itself (an Office run directory, a plugin's
// state) needs no `dsh sandbox prepare`: it is granted and journalled as the
// harness's own, like the scratch. A helper root from configuration is still
// refused sandbox/consent-denied. A backend loaded before the home database
// opens its journal at the first start once the database is there.
func TestRestrictedTokenGrantsOwnedHelperRootsWithoutConsent(t *testing.T) {
	ctx := context.Background()
	chain := local.Platform()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	var mounted bool
	local.UseDBLookup(chain[0], func() (kv.DB, bool) { return db, mounted })
	env := []string{reexecEnv + "=1"}
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	local.SetProbeEnv(t, env...)
	s := newService(t, chain...)
	owned, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ownedPolicy := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
		Roots: []mint.Root{{Path: owned, Source: string(sandbox.SourceHelperOwned)}}})
	if l, err := s.Prepare(ctx, ownedPolicy, command(t)); herr.Kind(err) != sandbox.CodeUnavailable || l.Valid() {
		t.Fatalf("before the database: Prepare = %v, %v; want sandbox/unavailable", l, err)
	}
	mounted = true
	journal, err := winacl.Open(ctx, db, winacl.System{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = journal.Cleanup(ctx) })

	marker := filepath.Join(owned, "marker")
	argv := []string{command(t)[0], markerRole, marker}
	l, err := s.Prepare(ctx, ownedPolicy, argv)
	if err != nil {
		t.Fatalf("owned helper root: Prepare: %v", err)
	}
	p, err := start(t, l, argv)
	if err != nil {
		t.Fatalf("owned helper root: Start: %v", err)
	}
	if err := p.Wait(); err != nil || !exists(t, marker) {
		t.Fatalf("owned helper root: Wait = %v, marker %v; want it written", err, exists(t, marker))
	}

	// A program that loads bcrypt.dll (.NET here, as CPython and LibreOffice
	// do) starts under the helper's token; a command's token still refuses it.
	ps := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	scratch, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		source sandbox.RootSource
		starts bool
	}{{"helper-owned", sandbox.SourceHelperOwned, true}, {"command scratch", sandbox.SourceScratch, false}} {
		dir := owned
		if !row.starts {
			dir = scratch
		}
		argv := []string{ps, "-NoProfile", "-NonInteractive", "-Command", "exit 7"}
		l, err := s.Prepare(ctx, issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
			Roots: []mint.Root{{Path: dir, Source: string(row.source)}}}), argv)
		if err != nil {
			t.Fatalf("%s: Prepare: %v", row.name, err)
		}
		p, err := start(t, l, argv)
		if err != nil {
			t.Fatalf("%s: Start: %v", row.name, err)
		}
		_ = p.Wait()
		if (p.ExitCode() == 7) != row.starts {
			t.Fatalf("%s: powershell exited %#x; want it started=%v", row.name, uint32(p.ExitCode()), row.starts)
		}
	}

	configured := t.TempDir()
	argv = command(t)
	l, err = s.Prepare(ctx, issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
		Roots: []mint.Root{{Path: configured, Source: string(sandbox.SourceHelper)}}}), argv)
	if herr.Kind(err) != sandbox.CodeConsentDenied || l.Valid() {
		t.Fatalf("configured helper root: Prepare = %v, %v; want sandbox/consent-denied", l, err)
	}
	rows, err := journal.Rows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || slices.ContainsFunc(rows, func(g winacl.Grant) bool {
		return g.Owner != winacl.OwnerScratch || (g.Path != owned && g.Path != scratch)
	}) {
		t.Fatalf("journal = %+v; want only the owned root's and the scratch's harness grants", rows)
	}
}

// Git Bash, the bash tool's program on Windows, starts under a command's token
// (operator decision msys-shells-under-token): the start runs the launcher's
// program from the harness's private copy of the msys runtime, so it never
// opens the namespace the user's own Git Bash made at Medium integrity, and its
// pipes and subshells work. It writes in its scratch and not beside it: the
// wider token still leaves every Medium-labelled directory unwritable.
//
//dsh:test DH-T-SANDBOX-7
func TestRestrictedTokenRunsGitBash(t *testing.T) {
	launcher := filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
	if _, err := os.Stat(launcher); err != nil {
		t.Skipf("Git for Windows is not installed: %v", err)
	}
	ctx := context.Background()
	chain := local.Platform()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	if err := local.UseDB(ctx, chain[0], db); err != nil {
		t.Fatal(err)
	}
	env := []string{reexecEnv + "=1"}
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	local.SetProbeEnv(t, env...)
	harnessHome := t.TempDir()
	s, err := local.New(ctx, local.Config{Home: harnessHome, ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, chain)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	journal, err := winacl.Open(ctx, db, winacl.System{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = journal.Cleanup(ctx) })
	scratch, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	beside := t.TempDir()
	policy := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
		Roots: []mint.Root{{Path: scratch, Source: string(sandbox.SourceScratch)}}})
	script := `echo hello | tr a-z A-Z > "$1/in"; (cd "$1" && ls) > "$1/listed"; echo no > "$2/out"; exit 0`
	argv := []string{launcher, "-c", script, "bash", filepath.ToSlash(scratch), filepath.ToSlash(beside)}
	l, err := s.Prepare(ctx, policy, argv)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	p, err := start(t, l, argv, "SystemRoot="+os.Getenv("SystemRoot"), "TEMP="+scratch, "TMP="+scratch)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := p.Wait(); err != nil || p.ExitCode() != 0 {
		t.Fatalf("Wait = %v, exit %#x; want Git Bash to run", err, uint32(p.ExitCode()))
	}
	if b, err := os.ReadFile(filepath.Join(scratch, "in")); err != nil || string(b) != "HELLO\n" {
		t.Fatalf("the pipeline wrote %q, %v; want HELLO", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(scratch, "listed")); err != nil || !strings.Contains(string(b), "in") {
		t.Fatalf("the subshell listed %q, %v", b, err)
	}
	if exists(t, filepath.Join(beside, "out")) {
		t.Fatal("Git Bash wrote beside its scratch")
	}
	if c := p.Confinement(); c.Backend != sandbox.BackendRestrictedToken || c.State != sandbox.StatePartial {
		t.Fatalf("Confinement = %+v; want Partial under the restricted token", c)
	}
	copies, err := os.ReadDir(filepath.Join(harnessHome, home.CacheDir, "msys"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("private runtimes = %v, %v; want one in the home's cache", copies, err)
	}
}
