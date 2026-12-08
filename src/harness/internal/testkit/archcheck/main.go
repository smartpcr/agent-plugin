// Command archcheck evaluates the architecture rules of internal/archtest over a
// package graph for tools/harness-gate, whose module cannot import this one
// (M5-TC-57, C242):
//
//	go run ./internal/testkit/archcheck -tag dsh_bedrock -graph deps.json
//
// The graph is the `go list -deps -json ./...` output of this module built with
// -tags=<tag> (no -tag: the default build); the rules are
// archtest.TaggedRules(tag). Standard output has one line per violation,
// "<rule>: <violation>". Exit status: 0 no violation, 1 a violation, 2 an
// unreadable graph or a tag outside archtest.BuildTags.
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
	if err := fs.Parse(args); err != nil {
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
	bad := 0
	for _, r := range archtest.TaggedRules(*tag) {
		for _, v := range r.Check(pkgs) {
			fmt.Fprintf(stdout, "%s: %s\n", r.Name, v)
			bad++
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
