package sharing_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// M5-TC-07: the sender registry is the committed 13-row table, kinds and
// descriptions in order, with each kind's settings addresses and its state on
// a fresh gate. M5 adds and removes no row, so a change to this golden is a
// reviewed change to what may leave the machine.
func TestSendersTableIsTheCommittedGolden(t *testing.T) {
	rows := sharing.New(sharing.Config{}, nil).Senders()
	if len(rows) != 13 {
		t.Fatalf("Senders() has %d rows, want 13", len(rows))
	}
	var b strings.Builder
	kinds := make([]sharing.Kind, 0, len(rows))
	for i, r := range rows {
		info, ok := sharing.Describe(r.Kind)
		if !ok || info.About != r.About {
			t.Errorf("row %d %s: Describe disagrees with Senders", i, r.Kind)
		}
		kinds = append(kinds, r.Kind)
		state := string(r.State)
		if r.Reason != "" {
			state += " (" + string(r.Reason) + ")"
		}
		fmt.Fprintf(&b, "%2d %s\n   setting:  %s\n   endpoint: %s\n   fresh:    %s\n   about:    %s\n",
			i+1, r.Kind, r.Setting, r.EndpointSetting, state, r.About)
	}
	if !slices.Equal(kinds, sharing.Kinds()) {
		t.Errorf("Senders() order %v differs from Kinds() %v", kinds, sharing.Kinds())
	}
	golden.Assert(t, "senders", b.String())
}
