// Command stub-lsp is the stublsp fixture as a real stdio child: it serves the
// stub language server on its standard input and output until exit.
//
//	-crash-on N     exit (code 3) on the N-th navigation request
//	-count-file F   count navigation requests in F, across restarts
//	-log-file F     append every message read to F, after a {"pid":N} line
//	-stubborn       answer no shutdown and ignore exit (idle mode)
//	-touch F        try to write marker file F on initialize (repeatable)
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stublsp"
)

func main() {
	var o stublsp.Options
	flag.IntVar(&o.CrashOn, "crash-on", 0, "navigation request on which the process exits")
	flag.StringVar(&o.CountFile, "count-file", "", "file counting navigation requests across restarts")
	flag.StringVar(&o.LogFile, "log-file", "", "file receiving every message read")
	flag.BoolVar(&o.Stubborn, "stubborn", false, "answer no shutdown and ignore exit")
	flag.BoolVar(&o.Deaf, "deaf", false, "stop reading after initialized")
	flag.Func("touch", "marker file to try to write on initialize (repeatable)", func(p string) error { o.Touch = append(o.Touch, p); return nil })
	flag.Parse()
	o.Crash = func() { os.Exit(3) }
	if err := stublsp.Serve(os.Stdin, os.Stdout, o); err != nil {
		fmt.Fprintln(os.Stderr, "stub-lsp:", err)
		os.Exit(1)
	}
}
