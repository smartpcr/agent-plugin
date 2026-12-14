// Command bwjscript is the workflow interpreter of the Stage 5.8 e2e suite
// (background_workflow_jobs.feature): the engine runs it with the script's
// path as its last argument, and it does what each line of the script says.
//
//	keep <file>          writes the inherited tool endpoint and token to file
//	await <file>         waits (up to a minute) until file exists
//	call <tool> <json>   calls tool through the endpoint with the token, prints its value
//	hang                 blocks until the run is stopped
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
)

func main() { os.Exit(run(os.Args[len(os.Args)-1])) }

func run(path string) int {
	text, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		verb, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch verb {
		case "keep":
			kept := os.Getenv(tools.EnvEndpoint) + "\n" + os.Getenv(tools.EnvToken)
			if err := os.WriteFile(arg+".tmp", []byte(kept), 0o600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			if err := os.Rename(arg+".tmp", arg); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		case "await":
			if !await(arg) {
				fmt.Fprintln(os.Stderr, "never released:", arg)
				return 6
			}
		case "call":
			name, args, _ := strings.Cut(arg, " ")
			r, err := scriptwire.Send(context.Background(), os.Getenv(tools.EnvEndpoint), scriptwire.MethodCall,
				scriptwire.Request{Token: os.Getenv(tools.EnvToken), Name: name, Args: json.RawMessage(args)})
			if err != nil || r.Outcome != scriptwire.OK {
				fmt.Fprintln(os.Stderr, "call failed:", err, r.Outcome)
				return 4
			}
			fmt.Fprint(os.Stdout, string(r.Value))
		case "hang":
			<-time.After(time.Hour)
		default:
			fmt.Fprintln(os.Stderr, "unknown line:", line)
			return 3
		}
	}
	return 0
}

// await reports whether path exists within a minute.
func await(path string) bool {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(time.Minute)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-deadline:
			return false
		case <-tick.C:
		}
	}
}
