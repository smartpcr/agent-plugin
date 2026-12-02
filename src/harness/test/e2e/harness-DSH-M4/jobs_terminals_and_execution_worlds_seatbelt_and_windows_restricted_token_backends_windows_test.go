//go:build e2e && windows

package e2e

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

// sbwStallGrant is the real access-control API with the grant replaced by a
// report and a wait to be killed: the preparer dies after its intent row is
// committed and before any access list changes. It waits by reading its stdin,
// which the suite holds open and never writes.
type sbwStallGrant struct{ winacl.System }

func (sbwStallGrant) Grant(string, string, string) error {
	fmt.Println(sbwJournalled)
	_, _ = io.Copy(io.Discard, os.Stdin)
	return nil
}

// init wires the Windows access-control API into the suite and, when this
// binary is re-executed as the stalling preparer, serves that role before the
// test framework starts.
func init() {
	sbwDescriptor = winacl.System{}.Descriptor
	sbwCanonical = winacl.System{}.Canonical
	arg := os.Getenv(sbwStallEnv)
	if arg == "" {
		return
	}
	root, dir, _ := strings.Cut(arg, "|")
	ctx := context.Background()
	s, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		fmt.Fprintln(os.Stderr, "open the home:", err)
		os.Exit(2)
	}
	j, err := winacl.Open(ctx, s, sbwStallGrant{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "open the grant journal:", err)
		os.Exit(2)
	}
	_, err = j.Apply(ctx, []winacl.Root{{Path: dir, Owner: winacl.OwnerRoot}})
	fmt.Fprintln(os.Stderr, "the preparer returned without stalling:", err)
	os.Exit(3)
}
