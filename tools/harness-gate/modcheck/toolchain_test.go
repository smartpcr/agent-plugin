package modcheck

import (
	"errors"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// goTool runs the go command from dir with the workspace selected by gowork ("" for
// the root go.work, "off" to ignore it). Nothing may be downloaded: GOPROXY is off.
func goTool(t *testing.T, dir, gowork string, args ...string) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the go toolchain is required: %v", err)
	}
	cmd := exec.Command(gobin, args...)
	cmd.Dir = dir
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		key = strings.ToUpper(key)
		return key == "GOWORK" || key == "GOFLAGS" || key == "GOPROXY"
	})
	if gowork != "" {
		env = append(env, "GOWORK="+gowork)
	}
	cmd.Env = append(env, "GOPROXY=off", "GOFLAGS=-mod=readonly")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %s (in %s, GOWORK=%q): %v\n%s", strings.Join(args, " "), dir, gowork, err, out)
	}
	return string(out)
}

func TestWorkspaceBuildsThreeModules(t *testing.T) {
	patterns := []string{"./src/go/...", "./src/sdk/...", "./src/harness/..."}
	goTool(t, repoRoot, "", append([]string{"build"}, patterns...)...)
	goTool(t, repoRoot, "", append([]string{"vet"}, patterns...)...)

	got := strings.Fields(goTool(t, repoRoot, "", "list", "-m"))
	var want []string
	for _, m := range Modules {
		want = append(want, m.Path)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("go list -m = %v, want %v", got, want)
	}

	for _, m := range Modules {
		goTool(t, filepath.Join(repoRoot, filepath.FromSlash(m.Dir)), "off", "build", "./...")
	}
}

func TestReleaseBuildIgnoresWorkspace(t *testing.T) {
	harness := filepath.Join(repoRoot, "src", "harness")
	if err := CheckToolchain11(committedRepo(t)); err != nil {
		t.Fatalf("release build needs a replace-free src/harness/go.mod: %v", err)
	}
	binary := filepath.Join(t.TempDir(), "dsh")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	goTool(t, harness, "off", "build", "-o", binary, "./cmd/dsh")

	out, err := exec.Command(binary, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("dsh --version: %v\n%s", err, out)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 || fields[0] != "dsh" || fields[1] == "" {
		t.Errorf("dsh --version printed %q, want \"dsh <version> (...)\"", out)
	}

	versioned := filepath.Join(t.TempDir(), filepath.Base(binary))
	goTool(t, harness, "off", "build", "-ldflags", "-X main.version=v1.2.3", "-o", versioned, "./cmd/dsh")
	out, err = exec.Command(versioned, "--version").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "dsh v1.2.3 (") {
		t.Errorf("dsh built with -X main.version=v1.2.3 printed %q (err %v)", out, err)
	}
}

// git runs a read-only git command in the checkout.
func git(t *testing.T, args ...string) (string, error) {
	t.Helper()
	gitbin, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is required to resolve the module pins offline: %v", err)
	}
	cmd := exec.Command(gitbin, args...)
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	return string(out), err
}

// pinBase is the branch every pinned revision must already be on: the pull
// request's base (origin/$GITHUB_BASE_REF) in a GitHub Actions PR build, else
// origin/main. It returns "" when that ref does not resolve: an error on GitHub
// Actions, where the harness job checks out with fetch-depth: 0 and so has every
// branch, and a logged note elsewhere (a clone with no origin has no base to check).
func pinBase(t *testing.T) string {
	t.Helper()
	base := "origin/main"
	if ref := os.Getenv("GITHUB_BASE_REF"); ref != "" {
		base = "origin/" + ref
	}
	if _, err := git(t, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Errorf("the base branch %s does not resolve, so the pins cannot be checked against it: check out with fetch-depth: 0", base)
		} else {
			t.Logf("%s does not resolve in this checkout, so the pins are not checked against it here (CI checks them); git fetch origin to check them locally", base)
		}
		return ""
	}
	return base
}

// TestPinsResolveToCommittedModules proves, without a network, that every pin of
// src/harness/go.mod is usable by a GOWORK=off build even though cmd/dsh imports
// neither module yet: the pinned revision (a commit, or the <dir>/<version> tag of a
// release pin) is in this repository's history and already on the base branch
// (pinBase), so a squash merge cannot orphan it; a pseudo-version's timestamp is its
// committer time; its go.mod declares the required module path at or below the go
// floor; and that go.mod's hash is the one go.sum records.
func TestPinsResolveToCommittedModules(t *testing.T) {
	repo := committedRepo(t)
	pins, err := Pins(repo.Mods["src/harness"])
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) != 2 {
		t.Fatalf("src/harness pins %d product modules, want 2", len(pins))
	}
	base := pinBase(t)
	sums := ParseSums(repo.HarnessSum)
	for _, pin := range pins {
		var rev, ref string
		pseudo, err := ParsePseudo(pin.Version)
		switch {
		case releasePattern.MatchString(pin.Version):
			rev = pin.Module.Dir + "/" + pin.Version
			ref = "refs/tags/" + rev
		case err != nil:
			t.Errorf("%s: %v", pin.Directive, err)
			continue
		default:
			rev, ref = pseudo.Rev, pseudo.Rev
		}
		commit, err := git(t, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil {
			t.Errorf("%s: revision %s is not in this checkout's history (fetch it, or re-pin with GOWORK=off go get <module>@<commit>)", pin.Directive, rev)
			continue
		}
		commit = strings.TrimSpace(commit)
		// In a PR build the PR's own commits are present, so a pin at one of them
		// passes the lookup above; the squash merge then leaves it off main, and
		// main fails once the PR branch is deleted.
		if base != "" {
			if _, err := git(t, "merge-base", "--is-ancestor", commit, base); err != nil {
				var exit *exec.ExitError
				if errors.As(err, &exit) && exit.ExitCode() == 1 {
					t.Errorf("%s: pinned revision %s is not on %s; a squash merge would orphan it. Pin a commit already on %s (GOWORK=off go -C src/harness get %s@<commit on %s>)", pin.Directive, rev, base, base, pin.Module.Path, base)
				} else {
					t.Errorf("%s: git merge-base --is-ancestor %s %s: %v", pin.Directive, rev, base, err)
				}
			}
		}
		if pseudo.Rev != "" {
			unix, err := git(t, "show", "-s", "--format=%ct", commit)
			if err != nil {
				t.Fatal(err)
			}
			seconds, err := strconv.ParseInt(strings.TrimSpace(unix), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if at := time.Unix(seconds, 0).UTC(); !at.Equal(pseudo.Time) {
				t.Errorf("%s: revision %s was committed at %s, the pseudo-version says %s", pin.Directive, rev, at, pseudo.Time)
			}
		}
		mod, err := git(t, "show", commit+":"+pin.Module.Dir+"/go.mod")
		if err != nil {
			t.Errorf("%s: revision %s has no %s/go.mod", pin.Directive, rev, pin.Module.Dir)
			continue
		}
		file, err := Parse(pin.Module.Dir+"/go.mod@"+rev, []byte(mod))
		if err != nil {
			t.Fatal(err)
		}
		if m := file.All("module"); len(m) != 1 || m[0].Args != pin.Module.Path {
			t.Errorf("%s: %s/go.mod at %s declares %v", pin.Directive, pin.Module.Dir, rev, m)
		}
		// At or below the floor, not equal to it: a revision pinned before the floor
		// was raised (go-floor-1-27-4) keeps its older go line, and the build still
		// runs on the floor because src/harness states it. A pin above the floor
		// would raise the harness's go line behind RM-2's back.
		if g := file.All("go"); len(g) != 1 || version.Compare("go"+g[0].Args, "go"+Floor) > 0 {
			t.Errorf("%s: %s/go.mod at %s is above the go %s floor: %v", pin.Directive, pin.Module.Dir, rev, Floor, g)
		}
		key := pin.Module.Path + " " + pin.Version + "/go.mod"
		if got := GoModHash([]byte(mod)); sums[key] != got {
			t.Errorf("%s: go.sum records %q for %s, the pinned go.mod hashes to %s", pin.Directive, sums[key], key, got)
		}
	}
}
