// Command layercheck decodes profile layers with the real layer decoder
// (boot/profile.ParseLayer) for TestS17InputsValueShapes in tools/harness-gate
// (harness:DSH-M2-GAPS G10/K21), whose module cannot import this one:
//
//	go run ./internal/testkit/layercheck < layers.json
//
// Standard input is a JSON array of {"name", "text"}; standard output is a JSON
// array of {"name", "ops", "error"} in the same order, where error holds the decode
// error or the first operation that could not be decoded. Exit status: 0 every
// entry was decoded or reported, 2 unreadable input.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
)

// layer is one entry of the input.
type layer struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// result is what the decoder made of one entry.
type result struct {
	Name  string `json:"name"`
	Ops   int    `json:"ops"`
	Error string `json:"error,omitempty"`
}

func main() { os.Exit(run(os.Stdin, os.Stdout, os.Stderr)) }

func run(stdin io.Reader, stdout, stderr io.Writer) int {
	var in []layer
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		fmt.Fprintf(stderr, "layercheck: %v\n", err)
		return 2
	}
	out := make([]result, 0, len(in))
	for _, l := range in {
		r := result{Name: l.Name}
		parsed, issues, err := profile.ParseLayer(l.Name, l.Name+".yaml", []byte(l.Text))
		switch {
		case err != nil:
			r.Error = err.Error()
		case len(issues) > 0:
			r.Error = fmt.Sprint(issues[0])
		default:
			r.Ops = len(parsed.Ops)
		}
		out = append(out, r)
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		fmt.Fprintf(stderr, "layercheck: %v\n", err)
		return 2
	}
	return 0
}
