package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
)

// runInputs is "harness-gate inputs --file FILE [--github-env]" (harness:DSH-M2-GAPS
// architecture.md sec. 3.2.10, K21): it decodes a committed inputs file with
// inputs.Load (FILE is relative to --root). Without --github-env it prints the
// decoded names, one per line, and no value. With --github-env it appends every
// entry to the file $GITHUB_ENV names in the NAME<<DELIM form (File.GitHubEnv),
// so every later step of the job sees the inputs as ordinary environment; a value
// naming a committed file under --root is written as its absolute path
// (File.Resolve), and a name already set in this process's environment is kept
// from the runner and logged. Exit 2 on an unreadable or invalid file.
func runInputs(args []string, stdout, stderr io.Writer) int {
	var file string
	var githubEnv bool
	root, ok := subcommandFlags("inputs", args, stderr, func(f *flag.FlagSet) {
		f.StringVar(&file, "file", "", "the inputs file, relative to --root, e.g. tools/harness-gate/inputs/s17.env")
		f.BoolVar(&githubEnv, "github-env", false, "append the inputs to the $GITHUB_ENV file instead of printing their names")
	})
	if !ok {
		return 2
	}
	if file == "" {
		fmt.Fprintln(stderr, "harness-gate inputs: --file is required")
		return 2
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(root, filepath.FromSlash(file))
	}
	f, err := inputs.Load(file)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate inputs: %v\n", err)
		return 2
	}
	if !githubEnv {
		for _, name := range f.Names() {
			fmt.Fprintln(stdout, name)
		}
		return 0
	}
	target := os.Getenv("GITHUB_ENV")
	if target == "" {
		fmt.Fprintln(stderr, "harness-gate inputs: --github-env: GITHUB_ENV is not set")
		return 2
	}
	if f, err = f.Resolve(root); err != nil {
		fmt.Fprintf(stderr, "harness-gate inputs: %v\n", err)
		return 2
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate inputs: %v\n", err)
		return 2
	}
	werr := f.GitHubEnv(os.Environ(), out, stdout)
	if cerr := out.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		fmt.Fprintf(stderr, "harness-gate inputs: %v\n", werr)
		return 2
	}
	fmt.Fprintf(stdout, "loaded %d inputs from %s\n", len(f.Entries), filepath.ToSlash(file))
	return 0
}
