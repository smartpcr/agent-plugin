package scenario

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// A program that links this package declares the types a real dsh writes into
// every session, so it reads such a log instead of refusing it as
// session/unknown-type.
func TestTypesOfEverySessionAreDeclared(t *testing.T) {
	for _, name := range []string{"agent-preset/selected", "workspace-root/change"} {
		if _, ok := event.Default().Lookup(name); !ok {
			t.Errorf("%s is not declared: a scenario cannot read the log of a session dsh created", name)
		}
	}
}
