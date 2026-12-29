// Command dsh-testsign signs a test build of dsh with the P-27 test certificate, or
// verifies that signature, for a guarded run whose candidates are built outside a Go
// test (harness:DSH-M5 Stage 3.8). It reads the certificate's thumbprint from
// DSH_TEST_SIGN_THUMBPRINT and adds no timestamp; see package authsign.
//
//	dsh-testsign sign <path>
//	dsh-testsign verify <path>
//
// verify prints the signer's subject, never the thumbprint. It exits 1 when signing or
// verification fails and 2 on a usage error.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/authsign"
)

func main() {
	os.Exit(run(context.Background(), authsign.Options{}, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, o authsign.Options, args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "sign" && args[0] != "verify" || args[1] == "" {
		fmt.Fprintln(stderr, "usage: dsh-testsign sign|verify <path>")
		return 2
	}
	if args[0] == "sign" {
		if err := authsign.Sign(ctx, o, args[1]); err != nil {
			fmt.Fprintln(stderr, "dsh-testsign:", err)
			return 1
		}
		return 0
	}
	c, err := authsign.Verify(ctx, o, args[1])
	if err != nil {
		fmt.Fprintln(stderr, "dsh-testsign:", err)
		return 1
	}
	fmt.Fprintln(stdout, c.Subject)
	return 0
}
