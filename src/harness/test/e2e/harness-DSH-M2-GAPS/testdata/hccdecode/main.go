//go:build testhook

// Command hccdecode decodes one crashtest.Config from its argument, in process,
// the way the item does (json.Unmarshal then Validate), and prints the outcome as
// JSON for the host crash component E2E suite. crashtest compiles only under the
// testhook tag, so the e2e package cannot import it directly.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag/crashtest"
)

type issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

type result struct {
	Decoded     bool     `json:"decoded"`
	ConfigError bool     `json:"configError"`
	Error       string   `json:"error,omitempty"`
	Issues      []issue  `json:"issues,omitempty"`
	Failures    []string `json:"failures"`
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: hccdecode <config-json>")
		os.Exit(2)
	}
	r := result{Failures: crashtest.Failures}
	var c crashtest.Config
	err := json.Unmarshal([]byte(os.Args[1]), &c)
	if err == nil {
		err = c.Validate()
	}
	if err == nil {
		r.Decoded = true
	} else {
		r.Error = err.Error()
		var ce *cordis.ConfigError
		if errors.As(err, &ce) {
			r.ConfigError = true
			for _, i := range ce.Issues {
				r.Issues = append(r.Issues, issue{Path: i.Path, Message: i.Message})
			}
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		os.Exit(1)
	}
}
