// Command archcheck evaluates the architecture rules of internal/archtest over a
// package graph for tools/harness-gate, whose module cannot import this one
// (M5-TC-57, C242):
//
//	archcheck -tag dsh_bedrock -graph deps.json -surface surface.json -routes routes.json
//
// The graph is the `go list -deps -json ./...` output of this module built with
// -tags=<tag> (no -tag: the default build); the rules are
// archtest.TaggedRules(tag). With -surface and -routes (given together; P-2) it
// then evaluates archtest.SurfaceRules (C242 rules 5, 6, 9 and 10) over the
// merged surface: -surface is the static reader's JSON
// (tools/harness-gate/surface.File: archtest.Surface's fields plus Components
// and Registrars), -routes the run-time routes TestRouteSurface writes (one
// record per shipped composition). Each route gets the package of its
// component, callback and sign-in registrations are derived from the route
// patterns, Packages is the graph and Access the host/access session roles.
// Registrar coverage counts only the registrars in the transitive non-test
// Imports closure of cmd/dsh in -graph (P-28); each other registrar is printed
// as "registrar <pkg>: not linked into cmd/dsh (-tags=<tag>), not checked".
//
// Standard output has those lines and one line per violation,
// "<rule>: <violation>". Exit status: 0 no violation, 1 a violation, 2 an
// unreadable graph, surface or routes file, a tag outside archtest.BuildTags,
// or a surface a reader that found nothing could produce (no route, a missing
// or empty web record, an empty access table, an unattributed route, an
// unmounted linked registrar, or a graph without cmd/dsh or with an empty
// cmd/dsh closure), the cause on standard error. Execute the built binary, not `go run`, whose exit
// status is not the program's.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("archcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tag := fs.String("tag", "", "the build tag the graph was listed with; empty for the default build")
	graph := fs.String("graph", "", "the file holding the go list -deps -json output")
	surface := fs.String("surface", "", "the static surface reader's JSON (with -routes)")
	routes := fs.String("routes", "", "the run-time routes TestRouteSurface writes (with -surface)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if (*surface == "") != (*routes == "") {
		fmt.Fprintln(stderr, "archcheck: -surface and -routes are given together")
		return 2
	}
	if !slices.Contains(archtest.BuildTags, *tag) {
		fmt.Fprintf(stderr, "archcheck: tag %q is not one of %q\n", *tag, archtest.BuildTags)
		return 2
	}
	pkgs, err := readGraph(*graph)
	if err != nil {
		fmt.Fprintf(stderr, "archcheck: %v\n", err)
		return 2
	}
	var surf archtest.Surface
	if *surface != "" {
		var unlinked []string
		surf, unlinked, err = readSurface(*surface, *routes, *tag, pkgs)
		for _, line := range unlinked {
			fmt.Fprintln(stdout, line)
		}
		if err != nil {
			fmt.Fprintf(stderr, "archcheck: %v\n", err)
			return 2
		}
	}
	bad := 0
	for _, r := range archtest.TaggedRules(*tag) {
		for _, v := range r.Check(pkgs) {
			fmt.Fprintf(stdout, "%s: %s\n", r.Name, v)
			bad++
		}
	}
	if *surface != "" {
		for _, r := range archtest.SurfaceRules {
			for _, v := range r.Check(surf) {
				fmt.Fprintf(stdout, "%s: %s\n", r.Name, v)
				bad++
			}
		}
	}
	if bad > 0 {
		return 1
	}
	return 0
}

// readGraph parses the go list output in file; a graph with no package is an
// error, so a wrong listing cannot pass.
func readGraph(file string) ([]archtest.Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	pkgs, err := archtest.Parse(f)
	if err == nil && len(pkgs) == 0 {
		err = fmt.Errorf("%s lists no package", file)
	}
	return pkgs, err
}
