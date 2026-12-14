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
//	-computer-omit L  with -computer, drop each comma-separated recipe tool
//	                (click) or argument (get_window_state.max_image_dimension) in L
//	-env-tools L    add a tool env_NAME for each NAME in the comma-separated L
//	                set in the environment, so a test sees what the child got
//
// The browser recipe takes Playwright MCP's own options, so x.browser.mcp's
// playwright recipe can launch it in the server's place:
//
//	--browser B          add the browser tools (any B)
//	--proxy-server URL   fetch every page through the proxy at URL
//	--proxy-bypass LIST  loopback hosts skip the proxy, as in Chrome, unless LIST holds <-loopback>
//	--ignore-https-errors  accept any certificate
//	-stall-after TOOL    from TOOL's first call on, every later browser call hangs until cancelled
//	--isolated, --headless, --executable-path P   accepted and ignored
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
	computerOmit := flag.String("computer-omit", "", "comma-separated recipe tools (click) or arguments (get_window_state.max_image_dimension) to drop")
	envTools := flag.String("env-tools", "", "variables to report, each set one as a tool env_NAME")
	flag.StringVar(&o.Browser, "browser", "", "add the browser recipe's tools")
	flag.StringVar(&o.Proxy, "proxy-server", "", "proxy the browser recipe fetches pages through")
	flag.StringVar(&o.ProxyBypass, "proxy-bypass", "", "hosts fetched without the proxy; loopback is unless it holds <-loopback>")
	flag.BoolVar(&o.IgnoreHTTPSErrors, "ignore-https-errors", false, "accept any certificate")
	flag.StringVar(&o.StallAfter, "stall-after", "", "browser tool from whose first call on every later browser call hangs")
	flag.Bool("isolated", false, "ignored")
	flag.Bool("headless", false, "ignored")
	flag.String("executable-path", "", "ignored")
	flag.Parse()
	if *computer {
		o.Computer = &stubmcp.Computer{}
		for _, part := range strings.Split(*computerOmit, ",") {
			if part = strings.TrimSpace(part); part != "" {
				o.Computer.Omit = append(o.Computer.Omit, part)
			}
		}
	}
	if o.ToolsFile != "" {
		b, err := os.ReadFile(o.ToolsFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "stub-mcp:", err)
			os.Exit(1)
		}
		o.Named = strings.Fields(string(b))
	}
	for _, name := range strings.Split(*envTools, ",") {
		if _, ok := os.LookupEnv(name); ok && name != "" {
			o.Named = append(o.Named, "env_"+name)
		}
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
