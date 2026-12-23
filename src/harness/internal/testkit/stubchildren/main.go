//go:build e2e

// Command stubchildren is service:stub-children as one program (DSH-M5
// Stage 5.2 e2e): the Codex stand-in (testkit/codexstandin), `claude`
// (testkit/claudestandin/standin) and an ACP agent (testkit/stubacp), chosen
// by the environment each provider's child-command setting passes. A test
// builds it with `go build -tags e2e` into a temp dir and names it as the
// provider's command, never through PATH. No release build carries the tag.
//
// With MarkEnv set to a directory, every start first writes the empty file
// <role>-<pid> there, so a test can account for each process of a stand-in.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/codexstandin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
)

// MarkEnv names the directory each start is marked in.
const MarkEnv = "STUBCHILDREN_MARKS"

func main() { os.Exit(run()) }

func run() int {
	if standin.Selected() {
		mark("claude")
		return standin.Main()
	}
	if raw, ok := os.LookupEnv(codexstandin.Env); ok {
		mark("codex")
		var s codexstandin.Script
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			fmt.Fprintln(os.Stderr, "stubchildren: codex:", err)
			return 2
		}
		return codexstandin.Run(s, os.Args[1:], os.Stdin, os.Stdout)
	}
	if raw, ok := os.LookupEnv(stubacp.Env); ok {
		mark("acp")
		var s stubacp.Script
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			fmt.Fprintln(os.Stderr, "stubchildren: acp:", err)
			return 2
		}
		if s.HangOnCancel {
			signal.Ignore(os.Interrupt, syscall.SIGTERM)
		}
		if err := stubacp.Serve(context.Background(), s, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "stubchildren: acp:", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "stubchildren: no role: set %s=%s, %s or %s\n", standin.RoleEnv, standin.Role, codexstandin.Env, stubacp.Env)
	return 2
}

func mark(role string) {
	if dir := os.Getenv(MarkEnv); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, role+"-"+strconv.Itoa(os.Getpid())), nil, 0o600)
	}
}
