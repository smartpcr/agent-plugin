// Command stub-mcp is the service:stub-mcp fixture as a real stdio child: it
// serves the stub MCP server on its standard input and output until stdin closes.
//
//	-tools N        add N extra tools (tool_000 ..)
//	-crash-from N   exit (code 3) on the N-th tool call and every later one,
//	                saying so on standard error
//	-count-file F   count tool calls in F, across restarts
//	-crash-once T   exit (code 3) on the first call of tool T; with -count-file,
//	                counted in F.once, so a restarted stub answers
//	-tools-file F   add the tools named in F (one per line, F relative to the cwd)
//	-computer       add the computer-use recipe (as cua-driver, every permission granted)
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
)

func main() {
	var o stubmcp.Options
	flag.IntVar(&o.Tools, "tools", 0, "extra tools to list")
	flag.IntVar(&o.CrashFrom, "crash-from", 0, "tool call from which the process exits")
	flag.StringVar(&o.CountFile, "count-file", "", "file counting tool calls across restarts")
	flag.StringVar(&o.CrashOnce, "crash-once", "", "tool whose first call exits the process")
	flag.StringVar(&o.ToolsFile, "tools-file", "", "file naming more tools, one per line")
	computer := flag.Bool("computer", false, "add the computer-use recipe")
	flag.Parse()
	if *computer {
		o.Computer = &stubmcp.Computer{}
	}
	if o.ToolsFile != "" {
		b, err := os.ReadFile(o.ToolsFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "stub-mcp:", err)
			os.Exit(1)
		}
		o.Named = strings.Fields(string(b))
	}
	o.Crash = func() {
		fmt.Fprintln(os.Stderr, "stub-mcp: crashing on a tool call")
		os.Exit(3)
	}
	if err := stubmcp.New(o).Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "stub-mcp:", err)
		os.Exit(1)
	}
}
