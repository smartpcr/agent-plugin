//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
)

// Human6ReadLog folds session's log in the home at root (Human6Log).
func Human6ReadLog(ctx context.Context, root, session string) (Human6Log, error) {
	recs, err := readLog(ctx, root, session)
	if err != nil {
		return Human6Log{}, err
	}
	return human6Fold(recs)
}

// human6Main runs human6-log: its JSON goes to stdout, an error to stdout as
// "error: ..." (exit 1), a usage error to stderr (exit 2).
func human6Main(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("human6-log", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	session := fs.String("session", "", "the session")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "usage: human6-log takes no arguments, got %q\n", fs.Args())
		return ExitUsage
	}
	if err := needs("human6-log", map[string]string{"home": *root, "session": *session}); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUsage
	}
	l, err := Human6ReadLog(context.Background(), *root, *session)
	if err == nil {
		err = json.NewEncoder(stdout).Encode(l)
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %v\n", err)
		return ExitRefused
	}
	return ExitOK
}
