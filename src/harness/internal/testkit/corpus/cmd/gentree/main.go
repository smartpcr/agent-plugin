// Command gentree writes the deterministic search corpus tree (K18) into a
// directory, so DSH_SCENARIO_REPOS can name a generated tree without changing
// DH-E-RIPGREP-1:
//
//	go run ./internal/testkit/corpus/cmd/gentree [-shape F] -out DIR
//
// -shape names a tree shape file (default: the committed
// internal/testkit/corpus/testdata/deepseek-harness.shape.json); DIR must be
// missing or empty. It prints the tree's counts and hash. Exit status: 0 the tree
// is written, 2 a usage error, an unreadable shape or a failed write.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("gentree", flag.ContinueOnError)
	fl.SetOutput(stderr)
	shapePath := fl.String("shape", "", "tree shape file (default: the committed deepseek-harness shape)")
	out := fl.String("out", "", "directory to write the tree into: missing or empty")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if *out == "" || fl.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: gentree [-shape F] -out DIR")
		return 2
	}
	shape, err := corpus.DeepseekHarness()
	if *shapePath != "" {
		shape, err = corpus.ReadTreeShape(*shapePath)
	}
	if err != nil {
		fmt.Fprintln(stderr, "gentree:", err)
		return 2
	}
	if entries, err := os.ReadDir(*out); err == nil && len(entries) > 0 {
		fmt.Fprintf(stderr, "gentree: %s is not empty\n", *out)
		return 2
	}
	st, err := corpus.WriteTree(*out, shape)
	if err != nil {
		fmt.Fprintln(stderr, "gentree:", err)
		return 2
	}
	sum, _, _, err := corpus.HashTree(*out)
	if err != nil {
		fmt.Fprintln(stderr, "gentree:", err)
		return 2
	}
	fmt.Fprintf(stdout, "%s: %d files (%d hidden), %d directories (%d hidden), %d lines, %d bytes\n",
		*out, st.Files, st.HiddenFiles, st.Dirs, st.HiddenDirs, st.Lines, st.Bytes)
	for i, p := range shape.Patterns {
		fmt.Fprintf(stdout, "pattern %q: %d matching lines (%d outside hidden names)\n", p.Regex, st.Hits[i], st.VisibleHits[i])
	}
	fmt.Fprintf(stdout, "tree sha256 %s\n", sum)
	return 0
}
