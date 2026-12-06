package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// The release job's commands (harness:DSH-M4 Stage 9.2, impl.md 46.4/46.6, M4-C-12):
//
//	harness-gate publish --root dir --version X.Y.Z[-pre] --commit sha --out dir
//	                     [--dist dir] [--repo owner/name]
//	harness-gate retire-draft --root dir --version X.Y.Z[-pre] --draft tag [--repo owner/name]
//
// publish is the only step of .github/workflows/release.yml that publishes dsh. It
// runs on the Windows job of the protected release-signing environment, which holds
// the code-signing certificate: DSH_SIGN_THUMBPRINT names it, DSH_SIGN_TIMESTAMP_URL
// is the RFC 3161 timestamp server and DSH_SIGNTOOL, when set, the signtool.exe to
// run. It first admits the release (publish.Step.Admit: clean checkout of the release
// commit, the tag, the DH-S-39 provenance and acceptance wheels) with the GitHub CLI
// client (GH_TOKEN), so a refused release builds nothing. Without --dist it then
// builds .goreleaser.dsh.yaml with the pinned GoReleaser into <out>/dist, with
// publishing skipped and no publishing token. Last it runs publish.Step.Release with
// the step-37.5 wheel tool and govulncheck. retire-draft deletes the acceptance-wheel
// draft once the committed DH-S-46 record ticks 46.4 (publish.Step.RetireDraft).
//
// Both exit 0 on success, 1 when the release is refused or fails, 2 on a usage error.

const (
	signThumbprintEnv = "DSH_SIGN_THUMBPRINT"
	signTimestampEnv  = "DSH_SIGN_TIMESTAMP_URL"
	signToolEnv       = "DSH_SIGNTOOL"
)

// publishClient and publishVuln are the release host and the vulnerability check of
// the commands, and publishBuild the GoReleaser build; tests replace them.
var (
	publishBuild  = buildRelease
	publishClient = func(repo string) publish.Client { return publish.GHClient{Repo: repo} }
	publishVuln   = func(root string) func(context.Context) publish.VulnResult {
		return func(ctx context.Context) publish.VulnResult { return publish.GoVulncheck(ctx, root, nil) }
	}
	publishWheels = func(root string) func(context.Context, string, string, string) ([]string, error) {
		return publish.PyWheels(root, nil)
	}
	publishSigner = func() (publish.Signer, error) {
		s := publish.SignTool{Tool: os.Getenv(signToolEnv), Thumbprint: os.Getenv(signThumbprintEnv), TimestampURL: os.Getenv(signTimestampEnv)}
		if s.Thumbprint == "" || s.TimestampURL == "" {
			return nil, fmt.Errorf("%s and %s must name the release certificate and timestamp server (the release-signing environment)", signThumbprintEnv, signTimestampEnv)
		}
		return s, nil
	}
)

// runPublish is "harness-gate publish".
func runPublish(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var o publish.Options
	var repo string
	root, ok := subcommandFlags("publish", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&o.Version, "version", "", "the release version X.Y.Z[-pre], without the v")
		f.StringVar(&o.Commit, "commit", "", "the release commit (full SHA): HEAD of --root and the commit vX.Y.Z points at")
		f.StringVar(&o.Out, "out", "", "the directory the candidate is written into")
		f.StringVar(&o.Dist, "dist", "", "GoReleaser's dist directory; empty builds .goreleaser.dsh.yaml into <out>/dist")
		f.StringVar(&repo, "repo", os.Getenv("GITHUB_REPOSITORY"), "the GitHub repository owner/name")
	})
	if !ok {
		return 2
	}
	if o.Version == "" || len(o.Commit) != 40 || o.Out == "" || repo == "" {
		fmt.Fprintln(stderr, "harness-gate publish: --version, --commit (a full SHA), --out and --repo (or GITHUB_REPOSITORY) are required")
		return 2
	}
	signer, err := publishSigner()
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate publish: %v\n", err)
		return 2
	}
	if o.Root, err = filepath.Abs(root); err != nil {
		fmt.Fprintf(stderr, "harness-gate publish: %v\n", err)
		return 2
	}
	if o.Out, err = filepath.Abs(o.Out); err != nil {
		fmt.Fprintf(stderr, "harness-gate publish: %v\n", err)
		return 2
	}
	build := o.Dist == ""
	if build {
		o.Dist = filepath.Join(o.Out, "dist")
	}
	step := publish.Step{Signer: signer, Client: publishClient(repo), Wheels: publishWheels(o.Root), Log: stdout}
	a, err := step.Admit(ctx, o)
	if err != nil {
		fmt.Fprintf(stdout, "harness-gate publish: FAILED: %v\n", err)
		return 1
	}
	if build {
		if err := publishBuild(ctx, stdout, o.Root, o.Dist, publish.Tag(o.Version)); err != nil {
			fmt.Fprintf(stdout, "harness-gate publish: FAILED: %v\n", err)
			return 1
		}
	}
	c, err := step.Release(ctx, a, publishVuln(o.Root))
	if err != nil {
		fmt.Fprintf(stdout, "harness-gate publish: FAILED: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "harness-gate publish: %s at %s, %d assets; commit the DH-S-46 release wheels with the 46.4 row\n", c.Tag, c.Commit, len(c.Assets))
	return 0
}

// buildRelease builds .goreleaser.dsh.yaml at root into dist with the pinned
// GoReleaser for tag: no snapshot, publishing skipped, no publishing token.
func buildRelease(ctx context.Context, w io.Writer, root, dist, tag string) error {
	c, err := NewConfig(root)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(root, GoReleaserConfig))
	if err != nil {
		return err
	}
	if distKey.Match(data) {
		return fmt.Errorf("%s sets dist:, which the release build owns", GoReleaserConfig)
	}
	bin, err := c.goreleaserBinary(ctx)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "harness-gate-publish-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	cfg := filepath.Join(tmp, GoReleaserConfig)
	quoted := "'" + strings.ReplaceAll(filepath.ToSlash(dist), "'", "''") + "'"
	if err := os.WriteFile(cfg, append(bytes.TrimRight(data, "\n"), []byte("\n\n# Set by harness-gate publish.\ndist: "+quoted+"\n")...), 0o644); err != nil {
		return err
	}
	env := slices.DeleteFunc(c.env("CGO_ENABLED=0", "GOFLAGS=", "GORELEASER_CURRENT_TAG="+tag), func(e string) bool {
		return slices.ContainsFunc(publishTokens, func(k string) bool { return envKey(e) == envKey(k+"=") })
	})
	return c.step(ctx, w, root, env, "goreleaser release --clean --skip=publish,announce -f "+GoReleaserConfig, bin, "release", "--clean", "--skip=publish,announce", "-f", cfg)
}

// runRetireDraft is "harness-gate retire-draft".
func runRetireDraft(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var version, draft, repo string
	root, ok := subcommandFlags("retire-draft", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&version, "version", "", "the published release version X.Y.Z[-pre]")
		f.StringVar(&draft, "draft", "", "the acceptance-wheel draft tag, dsh-acceptance-vX.Y.Z[-pre]")
		f.StringVar(&repo, "repo", os.Getenv("GITHUB_REPOSITORY"), "the GitHub repository owner/name")
	})
	if !ok {
		return 2
	}
	if version == "" || draft == "" || repo == "" {
		fmt.Fprintln(stderr, "harness-gate retire-draft: --version, --draft and --repo (or GITHUB_REPOSITORY) are required")
		return 2
	}
	step := publish.Step{Client: publishClient(repo), Log: stdout}
	if err := step.RetireDraft(ctx, root, version, draft); err != nil {
		fmt.Fprintf(stdout, "harness-gate retire-draft: FAILED: %v\n", err)
		return 1
	}
	return 0
}
