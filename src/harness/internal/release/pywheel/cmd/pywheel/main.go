// Command pywheel writes the wheels of the Python client (DH-D-PYSDK-3):
//
//	go -C src/harness run ./internal/release/pywheel/cmd/pywheel \
//	    --version 1.2.3 --target linux_amd64 --binary dist/dsh --out dist/wheels
//
// It prints "<file name> <sha256>" for each wheel it writes. --target all with
// --binaries <dir> takes <dir>/<target>/dsh[.exe] for every platform row and also
// writes the pure wheel.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/release/pywheel"
)

// main fails with a panic, not os.Exit, which only the product's entry points
// call (DH-T-BOOT-22); the wheel workflow still sees a non-zero exit.
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pywheel:", err)
		panic("pywheel failed")
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("pywheel", flag.ContinueOnError)
	version := fs.String("version", "", "release version, e.g. 1.2.3 or v1.2.3-rc.1")
	target := fs.String("target", "", "a target table row (linux_amd64, ..., any) or all")
	bin := fs.String("binary", "", "the dsh binary for --target")
	bins := fs.String("binaries", "", "with --target all: a folder holding <target>/dsh[.exe]")
	sources := fs.String("sources", "../sdk/python/dsh_sdk", "the dsh_sdk package directory")
	license := fs.String("license", "../../LICENSE", "licence file for the metadata folder (empty for none)")
	out := fs.String("out", ".", "output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	rows := []pywheel.Target{}
	if *target == "all" {
		rows = pywheel.Targets
	} else {
		t, err := pywheel.Lookup(*target)
		if err != nil {
			return err
		}
		rows = append(rows, t)
	}
	for _, t := range rows {
		b := *bin
		if *target == "all" && !t.Pure() {
			b = filepath.Join(*bins, t.Name, t.Binary())
		}
		if t.Pure() {
			b = ""
		}
		res, err := pywheel.Write(pywheel.Options{Target: t, Version: *version, Binary: b, Sources: *sources, License: *license, OutDir: *out})
		if err != nil {
			return err
		}
		fmt.Printf("%s %s\n", filepath.Base(res.Path), res.SHA256)
	}
	return nil
}
