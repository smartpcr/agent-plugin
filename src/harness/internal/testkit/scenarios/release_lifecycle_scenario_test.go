//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport release/lifecycle is the release-verification library this scenario exists to exercise (checksums, staging, Authenticode pin, home comparison; DH-E-ELECTRONBUILDER-2); it holds no product runtime internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/release/lifecycle"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// releaseRepo is the repository whose GitHub Releases carry dsh (D-4).
const releaseRepo = "smartpcr/agent-plugin"

// releaseWait bounds one dsh command or download of the lifecycle scenario.
const releaseWait = 5 * time.Minute

// TestSignedBinaryLifecycleKeepsTheHome is the DH-E-ELECTRONBUILDER-2 scenario
// (docs/harness/libs/electron-builder.md; DH-ADR-ELECTRONBUILDER-3; run in
// DH-S-46 step 46.7, batch 46.7, on a clean Windows VM as a standard user; the
// guarded runner's preflights refuse an elevated token, an administrator and a
// machine with dsh already on PATH or installed).
//
// Given the published releases DSH_UPGRADE_FROM_TAG and DSH_RELEASE_TAG, the
// pinned signing certificate's thumbprint DSH_RELEASE_THUMBPRINT, and a session
// export DSH_SCENARIO_ELECTRONBUILDER2_SEED,
// When (1) both tags' Windows archives and dsh_checksums.txt are downloaded
// from the release and each archive's dsh.exe is staged; (2) the older dsh.exe
// seeds the scenario's harness home with the export, the seeded session is
// exported again, and the home is listed; (3) the older archive is installed
// as the operator guide says (dsh.exe unpacked into the user's
// %LOCALAPPDATA%\Programs\dsh, that folder on PATH), its web host started and
// stopped once; (4) the newer archive's dsh.exe replaces it (Upgrade); (5) the
// binary is deleted (Uninstall),
// Then (1) every archive hashes to its dsh_checksums.txt line and every staged
// dsh.exe carries a Valid, timestamped Authenticode signature by the pinned
// certificate before any dsh command runs (lifecycle.Stage); (3) and (4) the
// installed copy is signed the same, "dsh version" prints the installed tag's
// version, exactly one dsh.exe is on PATH, "dsh session list" shows the seeded
// session and its export still starts with every seeded event, byte for byte
// (lifecycle.KeepsEvents); after (4) "dsh store check" passes; (5) dsh.exe and
// its folder are gone, no dsh registry key or Start-menu entry exists, the
// home is byte-identical to its listing after the upgrade, it lost no file and
// changed none but the session database since the seed, and the seeded
// session still lists and exports with its seeded events unaltered.
// The evidence lines record both tags' checksums, the signing identity and the
// home listing before and after.
//
//dsh:scenario DH-E-ELECTRONBUILDER-2
func TestSignedBinaryLifecycleKeepsTheHome(t *testing.T) {
	scenario.Run(t, "DH-E-ELECTRONBUILDER-2", scenario.Needs{
		OS: []string{"windows"}, Deadline: 30 * time.Minute, Programs: []string{"gh", "powershell"},
	}, func(s *scenario.S) {
		pin := need(t, "DSH_RELEASE_THUMBPRINT", "the SHA-1 thumbprint of the release's code-signing certificate")
		tags := []string{need(t, "DSH_UPGRADE_FROM_TAG", "the older published release tag"), need(t, "DSH_RELEASE_TAG", "the newer published release tag")}
		seed := need(t, "DSH_SCENARIO_ELECTRONBUILDER2_SEED", "a session export file (dsh session export) to seed the harness home with")
		if lifecycle.Version(tags[0]) == lifecycle.Version(tags[1]) {
			t.Fatalf("DSH_UPGRADE_FROM_TAG and DSH_RELEASE_TAG both name %s; the upgrade needs two releases", tags[0])
		}

		// (1) Download and verify both releases' Windows archives.
		staged := make([]string, len(tags))
		for i, tag := range tags {
			dir := filepath.Join(s.TempDir(), "release-"+lifecycle.Version(tag))
			archive := lifecycle.ArchiveName(lifecycle.Version(tag), "windows", "amd64")
			if out, err := releaseCommand(t, nil, "gh", "release", "download", tag, "--repo", releaseRepo, "--dir", dir,
				"--pattern", lifecycle.ChecksumFile, "--pattern", archive); err != nil {
				t.Fatalf("(1) gh release download %s: %v\n%s", tag, err, out)
			}
			list, err := os.ReadFile(filepath.Join(dir, lifecycle.ChecksumFile))
			if err != nil {
				t.Fatal(err)
			}
			sums, err := lifecycle.ParseChecksums(string(list))
			if err != nil {
				t.Fatalf("(1) %s: %v", tag, err)
			}
			// Stage checks the archive's checksum and the extracted dsh.exe's
			// Authenticode signature before any dsh command runs, and removes a
			// binary that fails.
			st, err := lifecycle.Stage(filepath.Join(dir, archive), sums, filepath.Join(dir, "staged", "dsh.exe"), pin, authenticode)
			if err != nil {
				t.Fatalf("(1) %s: %v", tag, err)
			}
			staged[i] = st.Path
			t.Logf("evidence: DH-E-ELECTRONBUILDER-2 (1) %s %s sha256 %s matches %s", tag, archive, st.ArchiveSHA256, lifecycle.ChecksumFile)
			t.Logf("evidence: DH-E-ELECTRONBUILDER-2 (1) %s dsh.exe sha256 %s signed by %s (thumbprint %s), status %s, timestamped", tag, st.ExeSHA256, st.Signature.Subject, st.Signature.Thumbprint, st.Signature.Status)
		}

		// (2) Seed the home with one session, then export and list it.
		r := runDsh(t, releaseWait, nil, staged[0], "--home", s.Home, "session", "import", seed, "--json")
		var seeded struct {
			ID string `json:"id"`
		}
		if r.code != 0 || json.Unmarshal([]byte(r.stdout), &seeded) != nil || seeded.ID == "" {
			t.Fatalf("(2) session import exited %d:\n%s%s", r.code, r.stdout, r.stderr)
		}
		seedExport := releaseExport(t, staged[0], s.Home, seeded.ID, "(2)")
		if _, err := lifecycle.ExportEvents(seedExport); err != nil {
			t.Fatalf("(2) dsh session export %s: %v", seeded.ID, err)
		}
		before := releaseHomeListing(t, s.Home, "before")

		programs := filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "dsh")
		installed := filepath.Join(programs, "dsh.exe")
		if os.Getenv("LOCALAPPDATA") == "" || lifecycle.IsFile(installed) {
			t.Fatalf("LOCALAPPDATA is unset or %s already exists: not a clean machine", installed)
		}
		s.Cleanup(func() { _ = os.RemoveAll(programs) })
		path := programs + string(os.PathListSeparator) + os.Getenv("PATH")
		env := []string{"PATH=" + path, "DSH_HOME=" + s.Home}
		dsh := func(args ...string) dshRun {
			return runDsh(t, releaseWait, env, installed, append([]string{"--home", s.Home}, args...)...)
		}

		for i, tag := range tags {
			step := []string{"(3) install", "(4) upgrade"}[i]
			if i == 1 {
				if r := dsh("status"); r.code == 0 || !strings.Contains(r.stderr, "host/not-running") {
					t.Fatalf("%s: dsh status before replacing the binary exited %d:\n%s%s", step, r.code, r.stdout, r.stderr)
				}
			}
			if err := os.MkdirAll(programs, 0o700); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(staged[i])
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(installed, data, 0o755); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			sig := releaseSignature(t, installed)
			if err := sig.Check(pin); err != nil {
				t.Fatalf("%s %s: Get-AuthenticodeSignature: %v", step, tag, err)
			}
			t.Logf("evidence: DH-E-ELECTRONBUILDER-2 %s %s installed copy signed by %s (thumbprint %s), status %s, timestamped", step, tag, sig.Subject, sig.Thumbprint, sig.Status)
			if on := lifecycle.OnPath("dsh.exe", path, lifecycle.IsFile); len(on) != 1 {
				t.Errorf("%s: dsh.exe on PATH %d times: %v", step, len(on), on)
			}
			if r := dsh("version"); r.code != 0 || !strings.Contains(r.stdout, lifecycle.Version(tag)) {
				t.Errorf("%s: dsh version exited %d without %s:\n%s%s", step, r.code, lifecycle.Version(tag), r.stdout, r.stderr)
			}
			if r := dsh("session", "list"); r.code != 0 || !strings.Contains(r.stdout, seeded.ID) {
				t.Errorf("%s: dsh session list exited %d without the seeded %s:\n%s%s", step, r.code, seeded.ID, r.stdout, r.stderr)
			}
			if err := lifecycle.KeepsEvents(seedExport, releaseExport(t, installed, s.Home, seeded.ID, step)); err != nil {
				t.Errorf("%s: the seeded session %s lost its earlier messages: %v", step, seeded.ID, err)
			}
			if i == 0 {
				h := startDshOnTerminalIn(t, s.Workspace, env, installed, "--home", s.Home, "web", "--port", "0", "--no-open")
				h.waitFor(t, releaseWait, "the launch link", func(out string) string {
					if strings.Contains(out, "dsh: open ") {
						return "ok"
					}
					return ""
				})
				if r := dsh("stop", "--yes"); r.code != 0 || !h.await(releaseWait) {
					t.Fatalf("(3) stopping the web host: exit %d\n%s%s\n%s", r.code, r.stdout, r.stderr, h.output())
				}
			}
		}
		if r := dsh("store", "check"); r.code != 0 {
			t.Errorf("(4) dsh store check exited %d:\n%s%s", r.code, r.stdout, r.stderr)
		}
		upgraded := releaseHomeListing(t, s.Home, "after the upgrade")

		// (5) Uninstall: delete the binary; the home stays.
		if err := os.RemoveAll(programs); err != nil {
			t.Fatalf("(5) %v", err)
		}
		if on := lifecycle.OnPath("dsh.exe", path, lifecycle.IsFile); len(on) != 0 {
			t.Errorf("(5) dsh.exe still on PATH: %v", on)
		}
		left, err := releaseCommand(t, nil, "powershell", "-NoProfile", "-NonInteractive", "-Command",
			`@((Test-Path HKCU:\Software\dsh), (Test-Path HKLM:\Software\dsh), [bool](Get-ChildItem -ErrorAction SilentlyContinue "$env:APPDATA\Microsoft\Windows\Start Menu\Programs" -Recurse -Filter 'dsh*')) -join ','`)
		if err != nil || strings.TrimSpace(left) != "False,False,False" {
			t.Errorf("(5) a dsh registry key or Start-menu entry remains (HKCU, HKLM, Start menu = %s): %v", strings.TrimSpace(left), err)
		}
		after := releaseHomeListing(t, s.Home, "after")
		if err := lifecycle.Compare(upgraded, after).Unchanged(); err != nil {
			t.Errorf("(5) removing the program touched the harness home: %v", err)
		}
		change := lifecycle.Compare(before, after)
		t.Logf("evidence: DH-E-ELECTRONBUILDER-2 (5) home changes since the seed: added %v, changed %v, removed %v", change.Added, change.Changed, change.Removed)
		if err := change.Keeps(); err != nil {
			t.Errorf("(5) the uninstall did not keep the harness home: %v", err)
		}
		if r := runDsh(t, releaseWait, nil, staged[1], "--home", s.Home, "session", "list"); r.code != 0 || !strings.Contains(r.stdout, seeded.ID) {
			t.Errorf("(5) the seeded session %s is gone from the session database after uninstall:\n%s%s", seeded.ID, r.stdout, r.stderr)
		}
		if err := lifecycle.KeepsEvents(seedExport, releaseExport(t, staged[1], s.Home, seeded.ID, "(5)")); err != nil {
			t.Errorf("(5) the seeded session %s lost its earlier messages after uninstall: %v", seeded.ID, err)
		}
	})
}

// releaseExport runs "dsh session export id --out -" with bin and returns the
// export.
func releaseExport(t *testing.T, bin, home, id, step string) []byte {
	t.Helper()
	r := runDsh(t, releaseWait, []string{"DSH_HOME=" + home}, bin, "--home", home, "session", "export", id, "--out", "-")
	if r.code != 0 {
		t.Fatalf("%s: dsh session export %s exited %d:\n%s", step, id, r.code, r.stderr)
	}
	return []byte(r.stdout)
}

// authenticode is releaseSignature for lifecycle.Stage: it returns the failure
// instead of ending the test, so Stage can remove the unverified binary.
func authenticode(file string) (lifecycle.Signature, error) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", lifecycle.SignatureScript)
	cmd.Env = append(os.Environ(), "DSH_SIGNED_FILE="+file)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return lifecycle.Signature{}, fmt.Errorf("%v\n%s", err, out)
	}
	return lifecycle.ParseSignature(out)
}

// releaseHomeListing lists the harness home (path and SHA-256 of every file) and logs
// it as evidence.
func releaseHomeListing(t *testing.T, home, when string) map[string]string {
	t.Helper()
	l, err := lifecycle.Listing(home)
	if err != nil {
		t.Fatalf("listing the harness home %s: %v", when, err)
	}
	var b strings.Builder
	for _, p := range slices.Sorted(maps.Keys(l)) {

		b.WriteString(l[p] + "  " + p + "\n")
	}
	t.Logf("evidence: DH-E-ELECTRONBUILDER-2 harness home %s (%d files, %s sha256 %s):\n%s", when, len(l), lifecycle.SessionDB, l[lifecycle.SessionDB], b.String())
	return l
}

// releaseSignature runs Get-AuthenticodeSignature on file.
func releaseSignature(t *testing.T, file string) lifecycle.Signature {
	t.Helper()
	out, err := releaseCommand(t, []string{"DSH_SIGNED_FILE=" + file}, "powershell", "-NoProfile", "-NonInteractive", "-Command", lifecycle.SignatureScript)
	if err != nil {
		t.Fatalf("Get-AuthenticodeSignature %s: %v\n%s", file, err, out)
	}
	sig, err := lifecycle.ParseSignature([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// releaseCommand runs a program with env added to the test's, within releaseWait,
// and returns its combined output.
func releaseCommand(t *testing.T, env []string, name string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), releaseWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = time.Minute
	out, err := cmd.CombinedOutput()
	return string(out), err
}
