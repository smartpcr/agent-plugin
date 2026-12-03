// Command genref writes the protocol reference page, the TypeScript client and the
// Python wire module with its golden from the committed schema file (DH-D-SDK-10,
// DH-D-PYSDK-2). It is run by go generate in
// internal/wire/protoschema:
//
//	go -C src/harness generate ./internal/wire/protoschema
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/protoschema"
)

// main fails with a panic, not os.Exit, which only the product's entry points
// call (DH-T-BOOT-22); go generate reports either as a failed directive.
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "genref:", err)
		panic("genref failed")
	}
}

// run renders the files under the repository root in args.
func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: genref <repository root>")
	}
	return write(args[0])
}

func write(root string) error {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(protoschema.SchemaFile)))
	if err != nil {
		return err
	}
	f, err := protoschema.Load(data)
	if err != nil {
		return err
	}
	py, err := protoschema.Python(f)
	if err != nil {
		return err
	}
	for name, out := range map[string][]byte{
		protoschema.ReferenceFile:  protoschema.Reference(f),
		protoschema.TypeScriptFile: protoschema.TypeScript(f),
		protoschema.PythonFile:     py,
		protoschema.PythonGolden:   py,
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, out, 0o644); err != nil {
			return err
		}
	}
	return nil
}
