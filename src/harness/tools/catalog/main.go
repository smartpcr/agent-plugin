// Command catalog writes the generated reference catalogues of the
// documentation (DH-D-TOOLCHAIN-7): the tools, events, configuration, services,
// commands and persisted types of this build, from its running registries, into
// docs/reference/:
//
//	go -C src/harness generate ./tools/catalog
//
// The gate test of this package regenerates them and fails on any difference
// from the committed files.
package main

//go:generate go run . -out ../../../../docs/reference

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/release/catalogs"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "catalog:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("catalog", flag.ContinueOnError)
	out := fs.String("out", filepath.FromSlash("../../../../"+catalogs.Dir), "the catalogues' directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	src, err := catalogs.Live(ctx)
	if err != nil {
		return err
	}
	files, err := catalogs.Render(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(*out, f.Name), f.Data, 0o644); err != nil {
			return err
		}
		fmt.Println(filepath.Join(*out, f.Name))
	}
	return nil
}
