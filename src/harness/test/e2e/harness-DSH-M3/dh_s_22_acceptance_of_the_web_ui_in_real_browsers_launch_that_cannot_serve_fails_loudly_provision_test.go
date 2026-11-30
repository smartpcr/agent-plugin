//go:build e2e

package e2e

// The provided services of the Stage 5.4 legs, provisioned when the gate host does
// not bring them: service:chromium (DSH_BROWSER when set, else the machine's
// installed Chrome, else Chrome for Testing downloaded into the user cache) and,
// from a Windows host, service:linux-scratch-home (the WSL distribution, where the
// Linux leg runs natively with a scratch home under its /tmp).

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// s54CfTVersion is the Chrome for Testing provisioned when no Chrome is at hand: a
// Stable build at or above browser.MinMajor.
const s54CfTVersion = "158.0.8127.88"

var (
	s54BrowserOnce sync.Once
	s54BrowserInfo browser.Info
	s54BrowserErr  error
)

// s54ProvideBrowser provisions service:chromium once per process, exports it as
// DSH_BROWSER for the bridged scenario and returns its passed preflight.
func s54ProvideBrowser(ctx context.Context) (browser.Info, error) {
	s54BrowserOnce.Do(func() { s54BrowserInfo, s54BrowserErr = s54Provide(ctx) })
	return s54BrowserInfo, s54BrowserErr
}

func s54Provide(ctx context.Context) (browser.Info, error) {
	if v := os.Getenv(browser.EnvBrowser); v != "" {
		// A provided instance is authoritative: it passes or the leg fails.
		info, err := browser.Preflight(ctx)
		if err != nil {
			return info, fmt.Errorf("the provided %s=%s fails the preflight: %w", browser.EnvBrowser, v, err)
		}
		return info, nil
	}
	var tried []string
	if p, err := browser.RunnerChrome(); err != nil {
		tried = append(tried, err.Error())
	} else if info, err := s54Preflight(ctx, p); err != nil {
		tried = append(tried, err.Error())
	} else {
		return info, os.Setenv(browser.EnvBrowser, p)
	}
	p, err := s54ChromeForTesting(ctx)
	if err != nil {
		tried = append(tried, err.Error())
		return browser.Info{}, fmt.Errorf("no Chromium passes the preflight: %s", strings.Join(tried, "; "))
	}
	info, err := s54Preflight(ctx, p)
	if err != nil {
		return info, fmt.Errorf("Chrome for Testing %s fails the preflight: %w", s54CfTVersion, err)
	}
	return info, os.Setenv(browser.EnvBrowser, p)
}

func s54Preflight(ctx context.Context, path string) (browser.Info, error) {
	return browser.Probe{Getenv: func(k string) string {
		if k == browser.EnvBrowser {
			return path
		}
		return os.Getenv(k)
	}}.Preflight(ctx)
}

// s54ChromeForTesting downloads chrome-headless-shell of s54CfTVersion into the
// user cache (once per machine) and returns the program to run: on Linux a wrapper
// that adds the user-local copies of any shared libraries the system lacks.
func s54ChromeForTesting(ctx context.Context) (string, error) {
	plat, ok := map[string]string{"linux/amd64": "linux64", "windows/amd64": "win64", "windows/386": "win32",
		"darwin/arm64": "mac-arm64", "darwin/amd64": "mac-x64"}[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return "", fmt.Errorf("Chrome for Testing has no build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "dsh-e2e", "chrome-for-testing", s54CfTVersion, plat)
	exe := filepath.Join(dir, "chrome-headless-shell-"+plat, "chrome-headless-shell")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if _, err := os.Stat(exe); err != nil {
		url := fmt.Sprintf("https://storage.googleapis.com/chrome-for-testing-public/%s/%s/chrome-headless-shell-%s.zip", s54CfTVersion, plat, plat)
		if err := s54Unzip(ctx, url, dir); err != nil {
			return "", fmt.Errorf("download %s: %w", url, err)
		}
	}
	if runtime.GOOS != "linux" {
		return exe, nil
	}
	return s54LinuxWrapper(ctx, dir, exe)
}

func s54Unzip(ctx context.Context, url, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %s", resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	tmp := dir + ".part"
	_ = os.RemoveAll(tmp)
	for _, f := range zr.File {
		dst := filepath.Join(tmp, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(dst, tmp+string(filepath.Separator)) {
			return fmt.Errorf("zip entry %q leaves %s", f.Name, tmp)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode().Perm()|0o600)
		if err == nil {
			_, err = io.Copy(out, rc)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
		}
		rc.Close()
		if err != nil {
			return err
		}
	}
	_ = os.RemoveAll(dir)
	return os.Rename(tmp, dir)
}

// s54LibPackages are the Ubuntu packages of the shared libraries chrome-headless-shell
// needs and a minimal system may lack; each soname's alternatives are tried in order.
var s54LibPackages = map[string][]string{
	"libnss3.so": {"libnss3"}, "libnssutil3.so": {"libnss3"}, "libsmime3.so": {"libnss3"},
	"libnspr4.so": {"libnspr4"}, "libplc4.so": {"libnspr4"}, "libplds4.so": {"libnspr4"},
	"libasound.so.2": {"libasound2t64", "libasound2"},
}

var s54NotFound = regexp.MustCompile(`(?m)^\s*(\S+) => not found`)

func s54Missing(ctx context.Context, exe, libPath string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "ldd", exe)
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+libPath)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ldd %s: %w", exe, err)
	}
	var missing []string
	for _, m := range s54NotFound.FindAllStringSubmatch(string(out), -1) {
		missing = append(missing, m[1])
	}
	return missing, nil
}

// s54LinuxWrapper extracts, without root, the packages of the libraries exe lacks
// (apt-get download, dpkg -x) beside it and writes a wrapper adding them to
// LD_LIBRARY_PATH; with nothing missing it returns exe.
func s54LinuxWrapper(ctx context.Context, dir, exe string) (string, error) {
	missing, err := s54Missing(ctx, exe, "")
	if err != nil || len(missing) == 0 {
		return exe, err
	}
	root := filepath.Join(dir, "libs")
	debs := filepath.Join(dir, "debs")
	if err := os.MkdirAll(debs, 0o755); err != nil {
		return "", err
	}
	var done []string
	for _, so := range missing {
		alts, ok := s54LibPackages[so]
		if !ok {
			return "", fmt.Errorf("%s lacks %s, which no known package provides", exe, so)
		}
		if slices.ContainsFunc(alts, func(p string) bool { return slices.Contains(done, p) }) {
			continue
		}
		var errs []error
		for _, pkg := range alts {
			cmd := exec.CommandContext(ctx, "apt-get", "download", pkg)
			cmd.Dir = debs
			out, err := cmd.CombinedOutput()
			if err == nil {
				done = append(done, pkg)
				errs = nil
				break
			}
			errs = append(errs, fmt.Errorf("apt-get download %s: %v: %s", pkg, err, out))
		}
		if len(errs) > 0 {
			return "", errors.Join(errs...)
		}
	}
	files, _ := filepath.Glob(filepath.Join(debs, "*.deb"))
	for _, f := range files {
		if out, err := exec.CommandContext(ctx, "dpkg", "-x", f, root).CombinedOutput(); err != nil {
			return "", fmt.Errorf("dpkg -x %s: %v: %s", f, err, out)
		}
	}
	var libDirs []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(d.Name(), ".so") && !slices.Contains(libDirs, filepath.Dir(p)) {
			libDirs = append(libDirs, filepath.Dir(p))
		}
		return nil
	})
	libPath := strings.Join(libDirs, ":")
	if still, err := s54Missing(ctx, exe, libPath); err != nil || len(still) > 0 {
		return "", fmt.Errorf("%s still lacks %v with %s: %v", exe, still, libPath, err)
	}
	wrapper := filepath.Join(dir, "chrome")
	script := fmt.Sprintf("#!/bin/sh\nLD_LIBRARY_PATH='%s'${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}\nexport LD_LIBRARY_PATH\nexec '%s' \"$@\"\n", libPath, exe)
	return wrapper, os.WriteFile(wrapper, []byte(script), 0o755)
}

// s54WSL runs a script in the default WSL distribution's login shell, so its PATH
// has the distribution's Go. The script goes in a file: wsl.exe would expand the
// shell's $ itself on a command line.
func s54WSL(ctx context.Context, script string, stdout io.Writer) error {
	dir, err := os.MkdirTemp("", "s54wsl")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(f, []byte(script), 0o644); err != nil {
		return err
	}
	p, err := s54WSLPath(ctx, f)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "wsl.exe", "-e", "bash", "-l", p)
	cmd.Stdout, cmd.Stderr = stdout, stdout
	return cmd.Run()
}

func s54WSLPath(ctx context.Context, win string) (string, error) {
	out, err := exec.CommandContext(ctx, "wsl.exe", "-e", "wslpath", "-a", filepath.ToSlash(win)).Output()
	if err != nil {
		return "", fmt.Errorf("wslpath %s: %w", win, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// s54WSLReady checks the default WSL distribution is a Linux with Go.
func s54WSLReady() error {
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var out bytes.Buffer
	if err := s54WSL(ctx, "uname -s\ncommand -v go\n", &out); err != nil {
		return fmt.Errorf("wsl.exe: %v: %s", err, out.String())
	}
	if l := strings.Fields(out.String()); len(l) < 2 || l[0] != "Linux" {
		return fmt.Errorf("the WSL distribution is no Linux with Go: %q", out.String())
	}
	return nil
}

// s54ANSI matches godog's colour codes.
var s54ANSI = regexp.MustCompile("\x1b\\[[0-9;]*m")

// s54ShortTemp is a temporary directory for the bridged run on Windows, whose
// AF_UNIX addresses hold at most 107 bytes: the scenario's home under t.TempDir()
// puts dsh's control socket 92 bytes below TMP, so TMP is a directory at the root
// of its volume. Elsewhere it is "", leaving TMPDIR alone.
func s54ShortTemp() (string, error) {
	if runtime.GOOS != "windows" {
		return "", nil
	}
	return os.MkdirTemp(filepath.VolumeName(os.TempDir())+`\`, "")
}

// s54Quote quotes s for sh.
func s54Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// s54RunWSL runs this suite's Linux leg inside WSL on this checkout and reads back
// what its steps 1-4 observed there. The inner run is the same scenario run
// natively, so it must itself pass whole.
func s54RunWSL(repo string, res *s54Result) error {
	ctx, cancel := brgContext(s54T)
	defer cancel()
	dir, err := os.MkdirTemp("", "s54res")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	resFile := filepath.Join(dir, "linux.json")
	var vars []string
	for _, p := range []struct{ name, win string }{{s54ResultEnv, resFile}, {"S54_REPO", repo}} {
		w, err := s54WSLPath(ctx, p.win)
		if err != nil {
			return err
		}
		vars = append(vars, p.name+"="+s54Quote(w))
	}
	// A worktree's .git names its git dir by a Windows path, which git in WSL
	// cannot follow; GIT_DIR and GIT_WORK_TREE name both by their WSL paths.
	if b, err := os.ReadFile(filepath.Join(repo, ".git")); err == nil {
		if gd, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			if !filepath.IsAbs(gd) {
				gd = filepath.Join(repo, gd)
			}
			w, err := s54WSLPath(ctx, gd)
			if err != nil {
				return err
			}
			vars = append(vars, "GIT_DIR="+s54Quote(w), `GIT_WORK_TREE="$S54_REPO"`)
		}
	}
	timeout := "60m"
	if at, ok := s54T.Deadline(); ok {
		timeout = (time.Until(at) - 2*time.Minute).Round(time.Second).String()
	}
	run := "^TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_launch_that_cannot_serve_fails_loudly$"
	script := "set -e\nexport " + vars[0] + " " + vars[1] + "\n"
	for _, v := range vars[2:] {
		script += "export " + v + "\n"
	}
	script += "export " + s54TagsEnv + "=@leg-linux\nunset DSH_BROWSER\ncd \"$S54_REPO/src/harness\"\n" +
		"exec go test -tags e2e -count=1 -v -timeout " + timeout + " -run '" + run + "' ./test/e2e/harness-DSH-M3/\n"
	var out bytes.Buffer
	err = s54WSL(ctx, script, &out)
	text := s54ANSI.ReplaceAllString(strings.ReplaceAll(out.String(), "\r\n", "\n"), "")
	s54T.Logf("the Linux leg inside WSL:\n%s", text)
	if err != nil {
		return fmt.Errorf("the Linux leg inside WSL failed: %w", err)
	}
	if !strings.Contains(text, "1 scenarios (1 passed)") {
		return errors.New("the Linux leg inside WSL did not run and pass its one scenario")
	}
	b, err := os.ReadFile(resFile)
	if err != nil {
		return fmt.Errorf("the Linux leg inside WSL left no results: %w", err)
	}
	return json.Unmarshal(b, res)
}
