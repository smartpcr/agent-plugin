//go:build windows && dsh_testsign

package cli

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/authsign"
)

// The Windows signed swap (P-27) needs the operator's test certificate, so it
// is built only with -tags dsh_testsign, on the Windows lane machine that has
// it: with the tag, a missing DSH_TEST_SIGN_THUMBPRINT, certificate, private key
// or signtool.exe fails the test at authsign.Preflight; it never skips.

// procSigned is a copy of the program at bin, so dshbin's build stays
// unsigned, signed with the test certificate and verified; it returns the copy
// and its signer.
func procSigned(t *testing.T, bin string) (string, authsign.Cert) {
	t.Helper()
	exe := procCopy(t, bin)
	if err := authsign.Sign(t.Context(), authsign.Options{}, exe); err != nil {
		t.Fatal(err)
	}
	c, err := authsign.Verify(t.Context(), authsign.Options{}, exe)
	if err != nil {
		t.Fatal(err)
	}
	return exe, c
}

// Scenario "Signed swap on Windows, running host keeps its image (P-27)": N and
// N+1 signed by the same test certificate pass update.Swap's publisher check;
// `dsh update --yes` from the copy a running host was started from swaps the
// file, the host still reports N with RestartPending, and once restarted
// reports N+1.
func TestWindowsSignedSwapKeepsTheHostImage(t *testing.T) {
	if _, err := authsign.Preflight(t.Context(), authsign.Options{}); err != nil {
		t.Fatalf("test signing preflight (P-27): %v", err)
	}
	n, nc := procSigned(t, procBuild(t, procN))
	next, nextc := procSigned(t, procBuild(t, procNext))
	if nc.Subject != nextc.Subject || nc.Subject == "" {
		t.Fatalf("N is signed by %q and N+1 by %q; the swap needs one publisher", nc.Subject, nextc.Subject)
	}
	procSwapKeepsTheImage(t, n, next, procStartHost)
}
