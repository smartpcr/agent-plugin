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
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// The release job's commands (harness:DSH-M4 Stage 9.2, impl.md 46.4/46.6, M4-C-12):
//
//	harness-gate publish --root dir --version X.Y.Z[-pre] --commit sha --out dir
//	                     [--dist dir] [--repo owner/name] [--release-kind public|test-key]
//	                     [--channel stable] [--evidence dir]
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
// --release-kind (C243, D-M5-6, tech-spec M5-I-14) is public for every public M5
// release: the update-metadata step is never called, none of update.json,
// update.json.sig, SHA256SUMS and SHA256SUMS.sig is attached, and the release
// evidence (--evidence, default --out) records "update metadata: none (D-M5-6)". Only
// test-key calls the step for --channel; it fails closed when DSH_UPDATE_KEY, the
// Ed25519 update key kept apart from the Authenticode certificate, is not set, and it
// accepts only the test key, on a harness-gate built with -tags dsh_testupdatekey. The
// test key is refused for a public release (publish/test-key-public).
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
	// publishUpdateMetadata is the update-metadata step handed to publish.Step; only a
	// test-key release calls it.
	publishUpdateMetadata = func(u publish.UpdateMetadata) func(context.Context, string, *publish.Candidate) ([]publish.Asset, error) {
		return u.Write
	}
	publishNow = func() time.Time { return time.Now().UTC().Truncate(time.Second) }
)

// runPublish is "harness-gate publish".
func runPublish(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var o publish.Options
	var repo, kindFlag, channel, evidence string
	root, ok := subcommandFlags("publish", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&o.Version, "version", "", "the release version X.Y.Z[-pre], without the v")
		f.StringVar(&o.Commit, "commit", "", "the release commit (full SHA): HEAD of --root and the commit vX.Y.Z points at")
		f.StringVar(&o.Out, "out", "", "the directory the candidate is written into")
		f.StringVar(&o.Dist, "dist", "", "GoReleaser's dist directory; empty builds .goreleaser.dsh.yaml into <out>/dist")
		f.StringVar(&repo, "repo", os.Getenv("GITHUB_REPOSITORY"), "the GitHub repository owner/name")
		f.StringVar(&kindFlag, "release-kind", string(publish.ReleasePublic), "public (no update metadata, D-M5-6) or test-key (runs the update-metadata step with "+publish.UpdateKeyEnv+")")
		f.StringVar(&channel, "channel", publish.DefaultUpdateChannel, "the update channel of a test-key release's update.json")
		f.StringVar(&evidence, "evidence", "", "the directory the release evidence ("+publish.ReleaseEvidenceFile+") is written into; empty is --out")
	})
	if !ok {
		return 2
	}
	if o.Version == "" || len(o.Commit) != 40 || o.Out == "" || repo == "" {
		fmt.Fprintln(stderr, "harness-gate publish: --version, --commit (a full SHA), --out and --repo (or GITHUB_REPOSITORY) are required")
		return 2
	}
	kind, err := publish.ParseReleaseKind(kindFlag)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate publish: --release-kind: %v\n", err)
		return 2
	}
	// The release-kind check comes before any file is opened: a test-key release
	// without its key fails closed, and the test key never signs a public release.
	key, err := publish.ParseUpdateKey(os.Getenv(publish.UpdateKeyEnv))
	if err == nil {
		err = publish.CheckReleaseKind(kind, key, publish.TestUpdateKeyBuild)
	}
	if err != nil {
		fmt.Fprintf(stdout, "harness-gate publish: FAILED: %v\n", err)
		return 1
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
	if evidence == "" {
		evidence = o.Out
	}
	um := publish.UpdateMetadata{Kind: kind, Key: key, Channel: channel, PublishedAt: publishNow(), TestKeyBuild: publish.TestUpdateKeyBuild}
	step := publish.Step{Signer: signer, Client: publishClient(repo), Wheels: publishWheels(o.Root), Kind: kind, UpdateMetadata: publishUpdateMetadata(um), Log: stdout}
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
	if err := os.MkdirAll(evidence, 0o755); err == nil {
		err = os.WriteFile(filepath.Join(evidence, publish.ReleaseEvidenceFile), []byte(c.ReleaseEvidence()), 0o644)
	}
	if err != nil {
		fmt.Fprintf(stdout, "harness-gate publish: FAILED: %s published, but its release evidence is not written: %v\n", c.Tag, err)
		return 1
	}
	fmt.Fprintf(stdout, "harness-gate publish: %s at %s, %d assets, %s; commit the DH-S-46 release wheels with the 46.4 row\n", c.Tag, c.Commit, len(c.Assets), c.UpdateMetadata)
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

// runUpdateMetadata is "harness-gate update-metadata": the update-metadata step alone,
// over the archives of one test-key version already in --dir, for the private feed of a
// guarded run. It never runs for a public release: like a test-key publish it needs the
// test key in DSH_UPDATE_KEY and a build with dsh_testupdatekey (D-M5-6). --tampered and
// --foreign also write the two copies of the feed an updater must refuse.
func runUpdateMetadata(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var version, dir, channel, tampered, foreign string
	if _, ok := subcommandFlags("update-metadata", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&version, "version", "", "the version X.Y.Z[-pre] of the archives, without the v")
		f.StringVar(&dir, "dir", "", "the feed directory: holds the archives, and gets the four update-metadata files")
		f.StringVar(&channel, "channel", publish.DefaultUpdateChannel, "the update channel of update.json")
		f.StringVar(&tampered, "tampered", "", "also write a copy of the feed whose archives are altered into this directory")
		f.StringVar(&foreign, "foreign", "", "also write a copy of the feed signed by a key no build trusts into this directory")
	}); !ok {
		return 2
	}
	if version == "" || dir == "" {
		fmt.Fprintln(stderr, "harness-gate update-metadata: --version and --dir are required")
		return 2
	}
	files, err := func() ([]publish.Asset, error) {
		key, err := publish.ParseUpdateKey(os.Getenv(publish.UpdateKeyEnv))
		if err != nil {
			return nil, err
		}
		um := publish.UpdateMetadata{Kind: publish.ReleaseTestKey, Key: key, Channel: channel, PublishedAt: publishNow(), TestKeyBuild: publish.TestUpdateKeyBuild}
		files, err := um.WriteFeed(ctx, dir, version)
		if err == nil && tampered != "" {
			err = publish.CopyTampered(files, tampered)
		}
		if err == nil && foreign != "" {
			err = publish.CopyForeign(files, foreign)
		}
		return files, err
	}()
	if err != nil {
		fmt.Fprintf(stdout, "harness-gate update-metadata: FAILED: %v\n", err)
		return 1
	}
	for _, a := range files {
		fmt.Fprintf(stdout, "update-metadata: %s %s\n", a.SHA256, a.Name)
	}
	return 0
}
