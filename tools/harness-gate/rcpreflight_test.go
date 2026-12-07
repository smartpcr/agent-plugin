package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// rcRelease writes the linux/amd64 archive of 1.2.3 and a dsh_checksums.txt
// listing digest for it (the archive's own when digest is empty).
func rcRelease(t *testing.T, digest string) (archive, sums string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "dsh", Mode: 0o755, Size: 3, Typeflag: tar.TypeReg})
	tw.Write([]byte("dsh"))
	tw.Close()
	gz.Close()
	if digest == "" {
		s := sha256.Sum256(buf.Bytes())
		digest = hex.EncodeToString(s[:])
	}
	dir := t.TempDir()
	archive = filepath.Join(dir, "dsh_1.2.3_linux_amd64.tar.gz")
	sums = filepath.Join(dir, "dsh_checksums.txt")
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sums, []byte(digest+"  dsh_1.2.3_linux_amd64.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return archive, sums
}

func TestRCPreflight(t *testing.T) {
	archive, sums := rcRelease(t, "")
	_, badSums := rcRelease(t, strings.Repeat("f", 64))
	release := []string{"--version", "1.2.3", "--archive", archive, "--checksums", sums}
	cases := []struct {
		name    string
		args    []string
		version string // what the installed dsh prints
		failing acceptance.Service
		code    int
		want    []string
	}{
		{"candidate installed", append([]string{"--lane", "wsl"}, release...), "dsh 1.2.3 (linux/amd64)\n", "", 0,
			[]string{"linux-wsl | wsl | pass", "safari | - | " + acceptance.NotRunMacOS, "macos-host | - | " + acceptance.NotRunMacOS,
				"release-candidate | wsl | pass: dsh_1.2.3_linux_amd64.tar.gz sha256="}},
		{"checksum mismatch", []string{"--lane", "wsl", "--version", "1.2.3", "--archive", archive, "--checksums", badSums}, "dsh 1.2.3 (x)", "", 1,
			[]string{"release-candidate | wsl | fail (preflight: release-candidate): dsh_1.2.3_linux_amd64.tar.gz has SHA-256"}},
		{"wrong version", append([]string{"--lane", "wsl"}, release...), "dsh 1.2.2 (x)", "", 1,
			[]string{`--version printed "dsh 1.2.2 (x)", not version 1.2.3`}},
		{"no candidate", []string{"--lane", "wsl"}, "", "", 1,
			[]string{"fail (preflight: release-candidate): --version, --archive and --checksums"}},
		{"failed preflight", append([]string{"--lane", "wsl"}, release...), "dsh 1.2.3 (x)", acceptance.ServiceFirefox, 1,
			[]string{"firefox | wsl | fail (preflight: firefox): down", "release-candidate | wsl | pass"}},
		{"unknown lane", []string{"--lane", "mac"}, "", "", 2, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := rcDeps{
				platform: "linux/amd64",
				probe: func(_ context.Context, s acceptance.Service) error {
					if s == c.failing {
						return errString("down")
					}
					return nil
				},
				run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
					return []byte(c.version), 0, nil
				},
			}
			var out, errb bytes.Buffer
			args := append(c.args, "--dir", t.TempDir())
			if code := rcPreflight(context.Background(), args, &out, &errb, d); code != c.code {
				t.Fatalf("exit %d, want %d\n%s%s", code, c.code, out.String(), errb.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output lacks %q:\n%s", w, out.String())
				}
			}
		})
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// rcRun is a rcDeps that passes every preflight and whose dsh prints version.
func rcRun(version string, run acceptance.CommandRunner) rcDeps {
	if run == nil {
		run = func(context.Context, string, ...string) ([]byte, int, error) { return []byte(version), 0, nil }
	}
	return rcDeps{
		platform: "linux/amd64",
		probe:    func(context.Context, acceptance.Service) error { return nil },
		run:      run,
	}
}

// A relative --dir is resolved before dsh runs, so the runner gets the absolute
// path of the file just verified, never a bare name exec.LookPath would search.
func TestRCPreflightRunsInstalledCandidate(t *testing.T) {
	archive, sums := rcRelease(t, "")
	work := t.TempDir()
	t.Chdir(work)
	var ran string
	d := rcRun("", func(_ context.Context, name string, _ ...string) ([]byte, int, error) {
		ran = name
		return []byte("dsh 1.2.3 (linux/amd64)"), 0, nil
	})
	var out, errb bytes.Buffer
	args := []string{"--lane", "wsl", "--version", "1.2.3", "--archive", archive, "--checksums", sums, "--dir", "."}
	if code := rcPreflight(context.Background(), args, &out, &errb, d); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
	if !filepath.IsAbs(ran) {
		t.Fatalf("ran %q, not an absolute path", ran)
	}
	got, err := os.Stat(ran)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(filepath.Join(work, "dsh"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(got, want) {
		t.Fatalf("ran %q, not the installed %s", ran, filepath.Join(work, "dsh"))
	}
	if !strings.Contains(out.String(), "installed="+ran) {
		t.Errorf("output does not name %s:\n%s", ran, out.String())
	}
	data, err := os.ReadFile(filepath.Join(work, acceptance.CandidateManifest))
	if err != nil {
		t.Fatalf("no install manifest beside the candidate: %v", err)
	}
	rec, err := acceptance.ParseCandidateRecord(data)
	exeSum := sha256.Sum256([]byte("dsh"))
	if err != nil || rec.Archive != "dsh_1.2.3_linux_amd64.tar.gz" || rec.Version != "1.2.3" || rec.ExeSHA256 != hex.EncodeToString(exeSum[:]) ||
		!strings.Contains(out.String(), rec.Archive+" sha256="+rec.ArchiveSHA256+" ") {
		t.Errorf("manifest %+v, %v; want the installed dsh's SHA-256 and the archive line of:\n%s", rec, err, out.String())
	}
}

// Without --dir the candidate goes to a temporary directory that is removed when
// the install or its version check fails and kept when it passes; a caller's
// --dir is never removed.
func TestRCPreflightTempDirCleanup(t *testing.T) {
	archive, sums := rcRelease(t, "")
	_, badSums := rcRelease(t, strings.Repeat("f", 64))
	cases := []struct {
		name      string
		sums      string
		version   string
		code      int
		remaining int
	}{
		{"installed", sums, "dsh 1.2.3 (linux/amd64)", 0, 1},
		{"checksum mismatch", badSums, "dsh 1.2.3 (linux/amd64)", 1, 0},
		{"wrong version", sums, "dsh 1.2.2 (linux/amd64)", 1, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := rcRun(c.version, nil)
			d.tempRoot = t.TempDir()
			var out, errb bytes.Buffer
			args := []string{"--lane", "wsl", "--version", "1.2.3", "--archive", archive, "--checksums", c.sums}
			if code := rcPreflight(context.Background(), args, &out, &errb, d); code != c.code {
				t.Fatalf("exit %d, want %d\n%s%s", code, c.code, out.String(), errb.String())
			}
			left, err := os.ReadDir(d.tempRoot)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != c.remaining {
				t.Fatalf("%d entries left in the temporary root, want %d: %v", len(left), c.remaining, left)
			}
			if c.remaining == 1 {
				if _, err := os.Stat(filepath.Join(d.tempRoot, left[0].Name(), "dsh")); err != nil {
					t.Fatalf("the installed candidate is gone: %v", err)
				}
			}
		})
	}
	t.Run("caller dir kept", func(t *testing.T) {
		d := rcRun("dsh 1.2.2 (linux/amd64)", nil)
		d.tempRoot = t.TempDir()
		dir := filepath.Join(t.TempDir(), "mine")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stale := filepath.Join(dir, acceptance.CandidateManifest)
		if err := os.WriteFile(stale, []byte("left by an earlier install"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		args := []string{"--lane", "wsl", "--version", "1.2.3", "--archive", archive, "--checksums", sums, "--dir", dir}
		if code := rcPreflight(context.Background(), args, &out, &errb, d); code != 1 {
			t.Fatalf("exit %d, want 1\n%s%s", code, out.String(), errb.String())
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("the caller's --dir was removed: %v", err)
		}
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Fatalf("a refused install kept the earlier %s: %v", acceptance.CandidateManifest, err)
		}
		if left, _ := os.ReadDir(d.tempRoot); len(left) != 0 {
			t.Fatalf("a temporary directory was made despite --dir: %v", left)
		}
	})
}

// rcWinRelease writes the windows/amd64 archive of 1.2.3, holding exe as dsh.exe,
// and its dsh_checksums.txt.
func rcWinRelease(t *testing.T, exe string) (archive, sums string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("dsh.exe")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte(exe))
	zw.Close()
	s := sha256.Sum256(buf.Bytes())
	dir := t.TempDir()
	archive = filepath.Join(dir, "dsh_1.2.3_windows_amd64.zip")
	sums = filepath.Join(dir, "dsh_checksums.txt")
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sums, []byte(hex.EncodeToString(s[:])+"  dsh_1.2.3_windows_amd64.zip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return archive, sums
}

// On the win lane the verified dsh.exe is installed on the clean VM over its
// DSH_CLEAN_VM_WIN alias: scp, certutil's SHA-256 of the copy, then its --version.
func TestRCPreflightCleanVM(t *testing.T) {
	const exe = "dsh-exe"
	archive, sums := rcWinRelease(t, exe)
	exeSum := sha256.Sum256([]byte(exe))
	exeSHA := hex.EncodeToString(exeSum[:])
	// certutil prints the digest in spaced pairs on older Windows.
	spaced := strings.TrimSpace(regexp.MustCompile("..").ReplaceAllString(strings.ToUpper(exeSHA), "$0 "))
	cases := []struct {
		name     string
		vmDown   bool
		vmHash   string
		vmPrints string
		code     int
		want     []string
		removed  bool
	}{
		{"installed", false, spaced, "dsh 1.2.3 (windows/amd64)\r\n", 0,
			[]string{"release-candidate | win | pass", "release-candidate | clean-vm | pass: dsh_1.2.3_windows_amd64.zip sha256=", `installed=vm7:dsh-rc-1.2.3\dsh.exe exe-sha256=` + exeSHA}, false},
		{"vm preflight failed", true, spaced, "dsh 1.2.3 (windows/amd64)", 1,
			[]string{"release-candidate | win | pass", "release-candidate | clean-vm | fail (preflight: clean-vm): not installed"}, false},
		{"copy differs", false, strings.Repeat("0", 64), "dsh 1.2.3 (windows/amd64)", 1,
			[]string{"release-candidate | clean-vm | fail (preflight: release-candidate): clean VM vm7: dsh-rc-1.2.3\\dsh.exe does not have the SHA-256 " + exeSHA}, true},
		{"wrong version on vm", false, spaced, "dsh 1.2.2 (windows/amd64)", 1,
			[]string{`release-candidate | clean-vm | fail (preflight: release-candidate): clean VM vm7: dsh-rc-1.2.3\dsh.exe --version printed "dsh 1.2.2 (windows/amd64)"`}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls []string
			d := rcDeps{
				platform: "windows/amd64",
				probe: func(_ context.Context, s acceptance.Service) error {
					if c.vmDown && s == acceptance.ServiceCleanVM {
						return errString("down")
					}
					return nil
				},
				getenv:   func(n string) string { return map[string]string{acceptance.CleanVMWinEnv: "vm7"}[n] },
				lookPath: func(n string) (string, error) { return "/bin/" + n, nil },
				run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
					call := strings.Join(append([]string{name}, args...), " ")
					calls = append(calls, call)
					switch {
					case name == "/bin/scp":
						return nil, 0, nil
					case strings.Contains(call, "certutil"):
						return []byte("SHA256 hash of dsh-rc-1.2.3\\dsh.exe:\r\n" + c.vmHash + "\r\nCertUtil: -hashfile command completed successfully.\r\n"), 0, nil
					case strings.HasSuffix(call, `dsh-rc-1.2.3\dsh.exe --version`):
						return []byte(c.vmPrints), 0, nil
					case name == "/bin/ssh":
						return nil, 0, nil
					}
					return []byte("dsh 1.2.3 (windows/amd64)"), 0, nil
				},
			}
			var out, errb bytes.Buffer
			args := []string{"--lane", "win", "--version", "1.2.3", "--archive", archive, "--checksums", sums, "--dir", t.TempDir()}
			if code := rcPreflight(context.Background(), args, &out, &errb, d); code != c.code {
				t.Fatalf("exit %d, want %d\n%s%s", code, c.code, out.String(), errb.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output lacks %q:\n%s", w, out.String())
				}
			}
			joined := strings.Join(calls, "\n")
			if c.vmDown {
				if strings.Contains(joined, "/bin/") {
					t.Errorf("the clean VM was contacted after its preflight failed:\n%s", joined)
				}
				return
			}
			if !strings.Contains(joined, "/bin/scp -o BatchMode=yes -o ConnectTimeout=10 ") || !strings.Contains(joined, " vm7:dsh-rc-1.2.3/dsh.exe") {
				t.Errorf("dsh.exe was not copied to vm7:\n%s", joined)
			}
			if got := strings.Contains(joined, "vm7 cmd /c rmdir /s /q dsh-rc-1.2.3"); got != c.removed {
				t.Errorf("removed the VM's install directory: %v, want %v\n%s", got, c.removed, joined)
			}
		})
	}
}
