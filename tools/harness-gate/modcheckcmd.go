package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
)

// runModcheck is "harness-gate modcheck [--root dir]": the module rules of the
// modules gate without its go commands (no tidy, no verify): CheckToolchain11,
// CheckRepoReasons and CheckCloudJustifications (M5-C-3) on the checkout. The root
// is the nearest directory at or above --root that holds go.work, so
// "go -C tools/harness-gate run . modcheck" checks the repository. It exits 0 when
// every rule holds, 1 naming each violation, 2 when the files cannot be read.
func runModcheck(args []string, stdout, stderr io.Writer) int {
	root, ok := subcommandFlags("modcheck", args, stderr, nil)
	if !ok {
		return 2
	}
	abs, err := workspaceRoot(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate modcheck: %v\n", err)
		return 2
	}
	repo, err := modcheck.Load(abs)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate modcheck: %v\n", err)
		return 2
	}
	libs := os.DirFS(filepath.Join(abs, filepath.FromSlash(modcheck.LibsDir)))
	if err := errors.Join(modcheck.CheckToolchain11(repo), modcheck.CheckRepoReasons(repo), modcheck.CheckCloudJustifications(repo, libs)); err != nil {
		fmt.Fprintf(stdout, "harness-gate modcheck: FAILED:\n%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "harness-gate modcheck: passed: %d product, %d test and %d tools modules; every cloud module has its %s record\n", len(repo.Mods), len(repo.Tests), len(repo.Tools), modcheck.LibsDir)
	return 0
}

// workspaceRoot returns the nearest directory at or above dir that holds go.work.
func workspaceRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for d := abs; ; {
		if _, err := os.Stat(filepath.Join(d, "go.work")); err == nil {
			return d, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", fmt.Errorf("no go.work at or above %s", abs)
		}
		d = parent
	}
}
