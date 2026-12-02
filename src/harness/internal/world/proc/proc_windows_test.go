package proc_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

// The foreground process group is a POSIX notion; Windows reports it unsupported.
//
//dsh:test DH-T-NODEPTY-1
func TestForegroundGroupIsUnsupported(t *testing.T) {
	p := open(t, proc.Size{Cols: 80, Rows: 24})
	if _, err := p.ForegroundGroup(); !herr.Has(err, proc.ReasonUnsupported) {
		t.Fatalf("ForegroundGroup = %v; want %s", err, proc.ReasonUnsupported)
	}
}
