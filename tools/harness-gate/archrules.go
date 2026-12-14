package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/surface"
)

// ArchTags are the builds whose package graph the architecture rules read
// (M5-TC-57, C242 rules 3 and 4): the default build and each build-tagged one.
var ArchTags = []string{"", "dsh_bedrock", "dsh_vertex", "dsh_azure", "dsh_testupdatekey"}

// ArchCheckCommand is the dsh module's command that evaluates internal/archtest's
// rules (archtest.TaggedRules, then archtest.SurfaceRules) over a listed graph,
// a read surface and the run-time routes; this module cannot import it.
const ArchCheckCommand = "./internal/testkit/archcheck"

// routeSurfaceTimeout bounds TestRouteSurface: a composition that fails to
// settle is a gate failure, not a hang.
const routeSurfaceTimeout = 300 * time.Second

// archRulesStep is the M5-TC-57 driver and the C242 surface wiring (P-2). Per
// tag of ArchTags it writes, beside each other in one temporary directory, the
// dsh module's graph "go list -deps -json -tags=<tag> ./..." (deps-<i>.json),
// the surface surface.Read extracts from the source (surface-<i>.json) and the
// run-time routes of TestRouteSurface (routes-<i>.json), builds
// ArchCheckCommand with the tag and executes that binary over the three files
// -- the binary, not go run, so its exit status 2 reaches the gate as 2. It
// prints one line per violation. Every tag is attempted; each failure names its
// tag.
func (c *Config) archRulesStep(ctx context.Context, w io.Writer) error {
	mod, err := c.dshModule()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "harness-gate-arch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	env := c.env("GOFLAGS=")
	var errs []error
	for i, tag := range ArchTags {
		build := "the default build"
		if tag != "" {
			build = "-tags=" + tag
		}
		if err := c.archTag(ctx, w, mod, env, tmp, i, tag, build); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", build, err))
		}
	}
	return errors.Join(errs...)
}

// archTag is archRulesStep for one tag; build names it in the output.
func (c *Config) archTag(ctx context.Context, w io.Writer, mod string, env []string, tmp string, i int, tag, build string) error {
	file := func(kind string) string { return filepath.Join(tmp, fmt.Sprintf("%s-%d.json", kind, i)) }
	graph, surf, routes := file("deps"), file("surface"), file("routes")
	if err := c.listGraph(ctx, mod, env, tag, graph); err != nil {
		fmt.Fprintf(w, "FAIL %s: go list -deps -json (%s)\n%v\n", c.rel(mod), build, err)
		return fmt.Errorf("%s: go list -deps -json -tags=%s ./...: %w", c.rel(mod), tag, err)
	}
	if err := writeSurface(ctx, mod, env, tag, surf); err != nil {
		fmt.Fprintf(w, "FAIL %s: surface.Read (%s)\n%v\n", c.rel(mod), build, err)
		return fmt.Errorf("%s: surface.Read -tags=%s: %w", c.rel(mod), tag, err)
	}
	fmt.Fprintf(w, "ok   %s: surface.Read (%s)\n", c.rel(mod), build)
	if err := c.goStep(ctx, w, mod, env, "test", "-tags="+tag, "-count=1", "-timeout="+routeSurfaceTimeout.String(),
		"-run", "^TestRouteSurface$", ArchCheckCommand, "-args", "-routes-out="+routes); err != nil {
		return err
	}
	bin := filepath.Join(tmp, fmt.Sprintf("archcheck-%d", i))
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if err := c.goStep(ctx, w, mod, env, "build", "-tags="+tag, "-o", bin, ArchCheckCommand); err != nil {
		return err
	}
	label := fmt.Sprintf("architecture rules over %s (archcheck -tag=%s -graph -surface -routes)", build, tag)
	out, err := c.command(ctx, mod, env, bin, "-tag="+tag, "-graph="+graph, "-surface="+surf, "-routes="+routes)
	if err := c.report(ctx, w, mod, label, out, err); err != nil {
		return err
	}
	// The registrars archcheck leaves unchecked as not linked into cmd/dsh
	// (P-28) stay visible in a passing gate's output.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, ": not linked into cmd/dsh") {
			fmt.Fprintf(w, "     %s\n", strings.TrimSpace(line))
		}
	}
	return nil
}

// writeSurface writes surface.Read of the dsh module in dir, built with tag, to
// file as JSON.
func writeSurface(ctx context.Context, dir string, env []string, tag, file string) error {
	f, err := surface.Read(ctx, dir, env, tag)
	if err != nil {
		return err
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o600)
}

// listGraph writes the standard output of "go list -deps -json -tags=<tag> ./..."
// in dir to file; the error carries the go command's standard error.
func (c *Config) listGraph(ctx context.Context, dir string, env []string, tag, file string) error {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, c.Go, "list", "-deps", "-json", "-tags="+tag, "./...")
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, f, &stderr
	err = cmd.Run()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%w\n%s", err, stderr.String())
	}
	return nil
}
