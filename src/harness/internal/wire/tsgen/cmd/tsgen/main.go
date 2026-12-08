// Command tsgen writes the generated files of the harness's TypeScript client
// (DH-D-SDK-11) from the committed schema file. It is run by go generate in
// internal/wire/tsgen:
//
//	go -C src/harness generate ./internal/wire/tsgen
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/tsgen"
)

// main fails with a panic, not os.Exit, which only the product's entry points
// call (DH-T-BOOT-22); go generate reports either as a failed directive.
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "tsgen:", err)
		panic("tsgen failed")
	}
}

// run renders the client under the repository root in args.
func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: tsgen <repository root>")
	}
	f, err := tsgen.Load(args[0])
	if err != nil {
		return err
	}
	return tsgen.WriteTo(f, filepath.Join(args[0], filepath.FromSlash(tsgen.Dir)))
}
