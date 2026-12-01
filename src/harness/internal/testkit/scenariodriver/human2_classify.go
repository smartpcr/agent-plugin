//go:build testhook && e2e

package scenariodriver

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
)

// human2Classified is what human2-classify prints: ClassifyHuman2Answer's
// reading of one answer and the language it read the answer's detail in.
type human2Classified struct {
	Human2Answer
	Lang string `json:"lang"`
}

// human2ClassifyMain runs human2-classify: it reads the host's answer to
// interaction.answer, the status --status and the body in --body-file, and
// prints ClassifyHuman2Answer's verdict with Human2Lang as JSON on stdout (exit
// 0); bad flags or an unreadable body file are a usage error on stderr (exit 2).
// A scenario reaches the classifier through this verb, so it imports no driver
// package.
func human2ClassifyMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("human2-classify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	status := fs.Int("status", 0, "the HTTP status of the answer")
	bodyFile := fs.String("body-file", "", "the file holding the answer's body")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "usage: human2-classify takes no arguments, got %q\n", fs.Args())
		return ExitUsage
	}
	if *status <= 0 || *bodyFile == "" {
		fmt.Fprintln(stderr, "usage: human2-classify needs --status and --body-file")
		return ExitUsage
	}
	body, err := os.ReadFile(*bodyFile)
	if err != nil {
		fmt.Fprintf(stderr, "human2-classify: reading the body: %v\n", err)
		return ExitUsage
	}
	out := human2Classified{Human2Answer: ClassifyHuman2Answer(*status, string(body)), Lang: Human2Lang}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		fmt.Fprintf(stderr, "human2-classify: %v\n", err)
		return ExitUsage
	}
	return ExitOK
}
