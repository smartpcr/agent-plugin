//go:build scenario

package scenarios

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

const (
	// svcPublishedRelease is service:published-release (architecture.md TEC-3).
	svcPublishedRelease = "published-release"

	updater2MaxArchive = 512 << 20

	// updater2RestartWithin bounds the page's "restart to finish" row: the host
	// looks at its program file every minute (update.ImagePoll).
	updater2RestartWithin = 3 * time.Minute
)

// TestTheUpdateReplacesTheProgramAndRefusesWhatItCannotTrust is
// DH-E-ELECTRONUPDATER-2 (docs/harness/libs/electron-updater.md; Stage 3.8,
// batch 50.9u; M5-TC-13; DH-D-CLI-8).
//
// Given release N unpacked from its archive into a writable directory, a second
// copy in a directory nothing may write, a web host of N running from the
// writable copy, and a private feed of N+1 with a tampered and a foreign-key
// copy, all signed with the test update key (the foreign copy excepted). When
// (1) `dsh update --check` runs; (2) `dsh update` runs against the tampered
// and the foreign-key copy; (3) it runs from the read-only copy; (4) it runs
// against the feed. Then (1) N+1 is reported and nothing changes; (2) and (3)
// each is refused with its reason and the program is still N; (4) the program
// is N+1's bytes and says so (on Windows still validly signed by N's
// publisher), while the running host still answers as N and says a restart is
// pending; and no run writes to the home or leaves a file in the temporary
// directory.
//
// TEC-3 preflight: the manifests of N and N+1 are fetched and verified with the
// test key, both archives of this platform are downloaded and match their
// manifest's digests, and on Windows both programs are validly signed by one
// publisher, all before anything of them runs. An unset feed records "dropped (environment unavailable:
// published-release)" (D-M5-5), a failing one "fail (preflight:
// published-release)"; neither skips.
//
// Cleanup: the host is stopped, the read-only directory is made writable again
// and every directory is removed with the scenario; the feed is the operator's.
//
// Inputs: DSH_UPDATE_FEED_URL, a root holding stable/ (N+1), previous/stable/
// (N), tampered/stable/ and foreign/stable/ as the updater2-windows job of
// harness-testsign.yml lays them out. N and N+1 come from the feed, not from
// DSH_BIN: the update must run from the bytes that were released.
//
//dsh:scenario DH-E-ELECTRONUPDATER-2
func TestTheUpdateReplacesTheProgramAndRefusesWhatItCannotTrust(t *testing.T) {
	scenario.Run(t, "DH-E-ELECTRONUPDATER-2", scenario.Needs{Deadline: 30 * time.Minute}, func(s *scenario.S) {
		feed := strings.TrimSuffix(m5Input(t, svcPublishedRelease, "DSH_UPDATE_FEED_URL", "the private test-key feed's root"), "/")
		n, err := updater2Release(feed + "/previous")
		m5Preflight(t, svcPublishedRelease, err)
		next, err := updater2Release(feed)
		m5Preflight(t, svcPublishedRelease, err)
		if n.version == next.version {
			m5Preflight(t, svcPublishedRelease, fmt.Errorf("the feed offers %s as both N and N+1", n.version))
		}
		t.Logf("preflight %s: N %s, N+1 %s at %s", svcPublishedRelease, n.version, next.version, feed)

		dir := s.TempDir()
		bin := updater2Unpack(t, filepath.Join(dir, "writable"), n)
		fixed := updater2Unpack(t, filepath.Join(dir, "readonly"), n)
		m5Preflight(t, svcPublishedRelease, updater2SamePublisher(s.Context(), fixed, updater2Unpack(t, filepath.Join(dir, "next"), next)))
		home, tmp := filepath.Join(dir, "home"), filepath.Join(dir, "tmp")
		for _, d := range []string{home, tmp} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dsh := func(root, program string, args ...string) dshRun {
			t.Helper()
			return runDsh(t, 5*time.Minute, []string{update1Env(root), "DSH_HOME=" + home, "TMPDIR=" + tmp, "TEMP=" + tmp, "TMP=" + tmp}, program, args...)
		}
		reports := func(step, program, want string) {
			t.Helper()
			if r := dsh(feed, program, "--version"); r.code != 0 || !strings.Contains(r.stdout, want) {
				t.Errorf("%s: %s --version exited %d and printed %q, want %s", step, filepath.Base(filepath.Dir(program)), r.code, r.stdout, want)
			}
		}
		before := sha256Digest(n.program)
		t.Logf("evidence: versions: N %s, N+1 %s, %s/%s", n.version, next.version, runtime.GOOS, runtime.GOARCH)
		t.Logf("evidence: binary sha256 before update: %s", updater2Sum(t, bin))
		reports("before the update", bin, n.version)

		h := updater1Host(t, bin, "--home", s.Home, "--layer", writeLayer(t, s19NoOpen), "web")
		m5StopFirst(t, s, h.Host)
		page := storageSignIn(t, s.Context(), storageLaunchLink(t, h, 2*time.Minute))
		if p := updater1About(page); !strings.Contains(p, n.version) || strings.Contains(p, updater2RestartRow) {
			t.Fatalf("the host's page before the update does not read %s with no restart pending:\n%s", n.version, p)
		}

		// (1) The check reports N+1 and changes nothing.
		r := dsh(feed, bin, "update", "--check", "--json")
		var doc struct{ Result, Running, Available string }
		if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil || r.code != 0 ||
			doc.Result != updater1Available || doc.Available != next.version || doc.Running != n.version {
			t.Fatalf("(1) the check exited %d with %+v (%v)\n%s%s", r.code, doc, err, r.stdout, r.stderr)
		}
		if got := updater2Sum(t, bin); got != before {
			t.Fatalf("(1) the check changed the program: %s became %s", before, got)
		}

		// (2) and (3): each refusal names its reason and leaves N in place.
		updater2ReadOnly(t, s, filepath.Dir(fixed))
		for _, c := range []struct{ name, root, program, reason string }{
			{"(2) the tampered archive", feed + "/tampered", bin, "update/digest"},
			{"(2) the foreign-key feed", feed + "/foreign", bin, "update/signature"},
			{"(3) the read-only copy", feed, fixed, "update/not-owned"},
		} {
			r := dsh(c.root, c.program, "update", "--yes")
			if r.code == 0 || !strings.Contains(r.stdout+r.stderr, c.reason) {
				t.Errorf("%s: `dsh update` exited %d without %s:\n%s%s", c.name, r.code, c.reason, r.stdout, r.stderr)
			}
			if got := updater2Sum(t, c.program); got != before {
				t.Fatalf("%s: the refused update changed the program: %s became %s", c.name, before, got)
			}
			reports(c.name, c.program, n.version)
			t.Logf("%s refused: exit %d, %s", c.name, r.code, strings.TrimSpace(r.stderr))
		}

		// (4) The update replaces the program by N+1's bytes.
		r = dsh(feed, bin, "update", "--yes", "--json")
		var done struct{ Result, Available string }
		if err := json.Unmarshal([]byte(r.stdout), &done); err != nil || r.code != 0 || done.Result != "updated" || done.Available != next.version {
			t.Fatalf("(4) the update exited %d with %+v (%v)\n%s%s\n%s", r.code, done, err, r.stdout, r.stderr, homeListing(t, dir))
		}
		after := updater2Sum(t, bin)
		t.Logf("evidence: binary sha256 after update: %s", after)
		if want := sha256Digest(next.program); after != want {
			t.Errorf("(4) the program's digest is %s, want N+1's %s", after, want)
		}
		reports("(4) after the update", bin, next.version)
		if err := updater2SamePublisher(s.Context(), fixed, bin); err != nil {
			t.Errorf("(4) the replaced program: %v", err)
		}

		var p string
		if !pollUntil(updater2RestartWithin, 2*time.Second, func() bool {
			p = updater1About(page)
			return strings.Contains(p, updater2RestartRow)
		}) {
			t.Errorf("(4) the running host never said a restart is pending:\n%s", p)
		}
		if !strings.Contains(p, n.version) {
			t.Errorf("(4) the running host's page no longer reports %s:\n%s", n.version, p)
		}
		select {
		case <-h.Process.Exited():
			t.Errorf("(4) the running host exited (code %d) during the update", h.code())
		default:
		}
		for what, d := range map[string]string{"home": home, "temporary directory": tmp} {
			if left := homeListing(t, d); left != "" {
				t.Errorf("the runs left files in the %s:\n%s", what, left)
			}
		}
	})
}

// updater2RestartRow marks the "restart to finish updating" row
// (internal/ui/product's update-restart row).
const updater2RestartRow = `data-product-row="update-restart"`

// updater2Build is one release of the feed: its version and the program its
// archive for this platform holds.
type updater2Build struct {
	version string
	program []byte
}

// updater2Release reads the release the feed at root offers this platform: its
// manifest verified with the test key and its archive with the manifest's digest.
func updater2Release(root string) (updater2Build, error) {
	raw, err := updater1Signed(root)
	if err != nil {
		return updater2Build{}, fmt.Errorf("%s: %w", root, err)
	}
	var m struct {
		Version   string
		Platforms []struct{ OS, Arch, File, SHA256 string }
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return updater2Build{}, fmt.Errorf("%s: %w", root, err)
	}
	for _, p := range m.Platforms {
		if p.OS != runtime.GOOS || p.Arch != runtime.GOARCH {
			continue
		}
		archive, err := updater1Fetch(root, p.File, updater2MaxArchive)
		if err != nil {
			return updater2Build{}, fmt.Errorf("%s: %w", root, err)
		}
		if got := strings.TrimPrefix(sha256Digest(archive), "sha256:"); !strings.EqualFold(got, p.SHA256) {
			return updater2Build{}, fmt.Errorf("%s: %s has digest %s, its manifest says %s", root, p.File, got, p.SHA256)
		}
		program, err := updater2Program(archive)
		if err != nil {
			return updater2Build{}, fmt.Errorf("%s: %s: %w", root, p.File, err)
		}
		return updater2Build{version: m.Version, program: program}, nil
	}
	return updater2Build{}, fmt.Errorf("%s: release %s has no archive for %s/%s", root, m.Version, runtime.GOOS, runtime.GOARCH)
}

// updater2Name is the program's file name in a release archive.
func updater2Name() string {
	if runtime.GOOS == "windows" {
		return "dsh.exe"
	}
	return "dsh"
}

// updater2Program is the program in a release archive: a zip on Windows, a
// gzipped tar elsewhere.
func updater2Program(archive []byte) ([]byte, error) {
	if runtime.GOOS == "windows" {
		z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range z.File {
			if path.Base(f.Name) != updater2Name() {
				continue
			}
			r, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer r.Close()
			return io.ReadAll(io.LimitReader(r, updater2MaxArchive))
		}
		return nil, errors.New("the archive holds no " + updater2Name())
	}
	g, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	for r := tar.NewReader(g); ; {
		h, err := r.Next()
		if err != nil {
			return nil, fmt.Errorf("the archive holds no %s: %w", updater2Name(), err)
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == updater2Name() {
			return io.ReadAll(io.LimitReader(r, updater2MaxArchive))
		}
	}
}

// updater2Unpack writes b's program into dir, a directory of its own.
func updater2Unpack(t *testing.T, dir string, b updater2Build) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, updater2Name())
	if err := os.WriteFile(p, b.program, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func updater2Sum(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return sha256Digest(b)
}

// updater2ReadOnly refuses every write in dir until the scenario's cleanup, and
// proves it: a user no permission binds (root) could not show the refusal.
func updater2ReadOnly(t *testing.T, s *scenario.S, dir string) {
	t.Helper()
	const everyone = "*S-1-1-0"
	set := func(ctx context.Context, windows []string, mode os.FileMode) error {
		if runtime.GOOS != "windows" {
			return os.Chmod(dir, mode)
		}
		if out, err := exec.CommandContext(ctx, "icacls", append([]string{dir}, windows...)...).CombinedOutput(); err != nil {
			return fmt.Errorf("icacls %v: %w\n%s", windows, err, out)
		}
		return nil
	}
	s.Cleanup(func() { // the scenario's own context has ended by now
		ctx, cancel := context.WithTimeout(context.WithoutCancel(s.Context()), time.Minute)
		defer cancel()
		if err := set(ctx, []string{"/remove:d", everyone}, 0o755); err != nil {
			t.Errorf("making %s writable again: %v", dir, err)
		}
	})
	if err := set(s.Context(), []string{"/deny", everyone + ":(WD,AD,DC)"}, 0o555); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(dir, "probe")
	if err := os.WriteFile(probe, nil, 0o600); err == nil {
		_ = os.Remove(probe)
		t.Fatalf("%s is still writable by this user; run the scenario as an ordinary user", dir)
	}
}

// updater2SamePublisher checks, on Windows, that the Authenticode signatures of
// the program n and of other are valid and made by one publisher.
func updater2SamePublisher(ctx context.Context, n, other string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	was, err := updater2Signer(ctx, n)
	if err != nil {
		return err
	}
	is, err := updater2Signer(ctx, other)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(was, "Valid ") || is != was {
		return fmt.Errorf("the signature of %s reads %q, N's %q; want both valid and by one publisher", other, is, was)
	}
	return nil
}

// updater2Signer is the status and the signer of the Authenticode signature of p.
func updater2Signer(ctx context.Context, p string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
		`$ErrorActionPreference = 'Stop'; $s = Get-AuthenticodeSignature -LiteralPath $env:DSH_SCENARIO_SIGNED; "$($s.Status) $($s.SignerCertificate.Subject)"`)
	// A PowerShell 7 parent's PSModulePath hides Get-AuthenticodeSignature from
	// Windows PowerShell.
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		return strings.EqualFold(name, "PSModulePath")
	}), "DSH_SCENARIO_SIGNED="+p)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("reading the signature of %s: %w\n%s", p, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}
