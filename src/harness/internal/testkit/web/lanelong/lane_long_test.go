//go:build scenario

package lanelong

import (
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/dshbin's TestMain removes the dsh builds the lane runs
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/web is the browser lane whose long tests run here
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// TestLaneS48LongSessions is DH-E-UICONV-7's long sessions (impl.md 48.15).
func TestLaneS48LongSessions(t *testing.T) { web.LaneS48LongSessions(t) }

// TestLaneS48ReasoningStream is DH-E-UICONV-7's long stream (impl.md 48.15).
func TestLaneS48ReasoningStream(t *testing.T) { web.LaneS48ReasoningStream(t) }
