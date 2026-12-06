package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Runner runs name with args and the extra environment env and returns its standard
// output; a failure's error carries its standard error. Tests replace it.
type Runner func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)

// Exec is the Runner that runs the command.
func Exec(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func orExec(r Runner) Runner {
	if r == nil {
		return Exec
	}
	return r
}

// GHClient is the Client of the release job: the GitHub CLI (gh, authenticated by
// GH_TOKEN) against the repository Repo (owner/name).
type GHClient struct {
	Repo string
	Run  Runner
}

var notFound = regexp.MustCompile(`HTTP 404|release not found`)

func (g GHClient) gh(ctx context.Context, args ...string) (string, error) {
	out, err := orExec(g.Run)(ctx, nil, "gh", args...)
	return strings.TrimSpace(string(out)), err
}

// ReleaseExists reports a published dsh release for tag: a published release (the
// releases/tags endpoint returns no draft) carrying ManifestFile, which CreateRelease
// uploads last. The Go sample's release on the same tag alone is not one.
func (g GHClient) ReleaseExists(ctx context.Context, tag string) (bool, error) {
	out, err := g.gh(ctx, "api", "repos/"+g.Repo+"/releases/tags/"+tag, "--jq", `(.draft|tostring) + " " + ([.assets[].name] | index("`+ManifestFile+`") != null | tostring)`)
	if err != nil {
		if notFound.MatchString(err.Error()) {
			return false, nil
		}
		return false, err
	}
	return out == "false true", nil
}

// TagCommit returns the commit tag points at, through an annotated tag object.
func (g GHClient) TagCommit(ctx context.Context, tag string) (string, bool, error) {
	out, err := g.gh(ctx, "api", "repos/"+g.Repo+"/git/ref/tags/"+tag, "--jq", `.object.type + " " + .object.sha`)
	if err != nil {
		if notFound.MatchString(err.Error()) {
			return "", false, nil
		}
		return "", false, err
	}
	typ, sha, _ := strings.Cut(out, " ")
	if typ == "tag" {
		if sha, err = g.gh(ctx, "api", "repos/"+g.Repo+"/git/tags/"+sha, "--jq", ".object.sha"); err != nil {
			return "", false, err
		}
	} else if typ != "commit" {
		return "", false, fmt.Errorf("tag %s points at a %q object, not a commit", tag, typ)
	}
	return sha, true, nil
}

// CreateTag creates the lightweight tag at commit.
func (g GHClient) CreateTag(ctx context.Context, tag, commit string) error {
	_, err := g.gh(ctx, "api", "-X", "POST", "repos/"+g.Repo+"/git/refs", "-f", "ref=refs/tags/"+tag, "-f", "sha="+commit)
	return err
}

// CreateRelease publishes the assets on the tag; ManifestFile is always uploaded
// last, so ReleaseExists holds only once every asset is there. The release is
// looked up with gh release view, which, unlike the releases/tags endpoint, also
// finds a draft:
//   - none: the release is created as a draft with the assets, then published;
//   - a draft (an earlier run failed after creating it): the assets are uploaded
//     to it again (--clobber) and it is published, so the run resumes it;
//   - a published release (the release job's Go sample release on the same tag):
//     the assets are uploaded to it (--clobber, so a re-run completes it).
func (g GHClient) CreateRelease(ctx context.Context, r Release) error {
	var files []string
	manifest := ""
	for _, a := range r.Assets {
		if filepath.Base(a.Path) != a.Name {
			return fmt.Errorf("asset %s is at %s, whose file name differs; gh uploads the file name", a.Name, a.Path)
		}
		if a.Name == ManifestFile {
			manifest = a.Path
		} else {
			files = append(files, a.Path)
		}
	}
	if manifest == "" {
		return fmt.Errorf("release %s has no %s", r.Tag, ManifestFile)
	}
	draft, err := g.gh(ctx, "release", "view", r.Tag, "--repo", g.Repo, "--json", "isDraft", "--jq", ".isDraft")
	switch {
	case err == nil && (draft == "true" || draft == "false"):
		if _, err := g.gh(ctx, append([]string{"release", "upload", r.Tag, "--repo", g.Repo, "--clobber"}, files...)...); err != nil {
			return err
		}
		if _, err := g.gh(ctx, "release", "upload", r.Tag, "--repo", g.Repo, "--clobber", manifest); err != nil || draft == "false" {
			return err
		}
	case err == nil:
		return fmt.Errorf("release %s: gh release view printed isDraft %q", r.Tag, draft)
	case !notFound.MatchString(err.Error()):
		return err
	default:
		args := []string{"release", "create", r.Tag, "--repo", g.Repo, "--verify-tag", "--draft", "--title", r.Name,
			"--notes", r.Name + ": the assets, their SHA-256 and signing identity are listed in " + ManifestFile + "."}
		if _, err := g.gh(ctx, append(append(args, files...), manifest)...); err != nil {
			return err
		}
	}
	_, err = g.gh(ctx, "release", "edit", r.Tag, "--repo", g.Repo, "--draft=false")
	return err
}

// PublishedManifest downloads ManifestFile of the published release tag.
func (g GHClient) PublishedManifest(ctx context.Context, tag string) (string, error) {
	out, err := orExec(g.Run)(ctx, nil, "gh", "release", "download", tag, "--repo", g.Repo, "--pattern", ManifestFile, "--output", "-")
	return string(out), err
}

// DeleteDraftRelease deletes the release tag only while it is a draft.
func (g GHClient) DeleteDraftRelease(ctx context.Context, tag string) error {
	draft, err := g.gh(ctx, "release", "view", tag, "--repo", g.Repo, "--json", "isDraft", "--jq", ".isDraft")
	if err != nil {
		return err
	}
	if draft != "true" {
		return fmt.Errorf("release %s is not a draft (isDraft %q); a published release is never deleted", tag, draft)
	}
	_, err = g.gh(ctx, "release", "delete", tag, "--repo", g.Repo, "--yes")
	return err
}

// PyWheels is Step.Wheels with the step-37.5 tool of the release checkout at root
// (src/harness/internal/release/pywheel/cmd/pywheel): one wheel per public target from
// binDir/<goos>_<goarch>/dsh[.exe], and the pure wheel. No macOS wheel is built.
func PyWheels(root string, run Runner) func(ctx context.Context, version, binDir, outDir string) ([]string, error) {
	return func(ctx context.Context, version, binDir, outDir string) ([]string, error) {
		var paths []string
		for _, plat := range wheelPlatforms() {
			target := strings.Replace(plat, "/", "_", 1)
			args := []string{"-C", filepath.Join(root, "src", "harness"), "run", "./internal/release/pywheel/cmd/pywheel",
				"--version", version, "--target", target, "--out", outDir,
				"--sources", filepath.Join(root, "src", "sdk", "python", "dsh_sdk"), "--license", filepath.Join(root, "LICENSE")}
			if plat != "any" {
				exe := "dsh"
				if strings.HasPrefix(plat, "windows/") {
					exe += ".exe"
				}
				args = append(args, "--binary", filepath.Join(binDir, target, exe))
			}
			out, err := orExec(run)(ctx, []string{"GOWORK=off", "GOFLAGS="}, "go", args...)
			if err != nil {
				return nil, fmt.Errorf("wheel %s: %w", target, err)
			}
			for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				name, _, ok := strings.Cut(strings.TrimSpace(l), " ")
				if !ok || WheelPlatform(name) != plat {
					return nil, fmt.Errorf("wheel %s: the tool printed %q, not a %s wheel", target, l, plat)
				}
				paths = append(paths, filepath.Join(outDir, name))
			}
		}
		return paths, nil
	}
}

// VulnModules are the modules the release tags, each checked by govulncheck.
var VulnModules = []string{"src/go", "src/sdk", "src/harness"}

// GoVulncheck runs the govulncheck pinned in tools/harness-gate on each of
// VulnModules of the release checkout at root; any finding or failure fails it.
func GoVulncheck(ctx context.Context, root string, run Runner) VulnResult {
	var report strings.Builder
	var errs []error
	for _, mod := range VulnModules {
		out, err := orExec(run)(ctx, []string{"GOWORK=off", "GOFLAGS="}, "go", "-C", filepath.Join(root, "tools", "harness-gate"),
			"tool", "govulncheck", "-C", filepath.Join(root, filepath.FromSlash(mod)), "./...")
		fmt.Fprintf(&report, "== govulncheck ./... in %s\n%s\n", mod, bytes.TrimSpace(out))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", mod, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return VulnResult{Summary: "govulncheck failed: " + strings.ReplaceAll(err.Error(), "\n", "; "), Report: report.String()}
	}
	return VulnResult{Passed: true, Summary: "govulncheck ./... found no vulnerabilities in " + strings.Join(VulnModules, ", "), Report: report.String()}
}
