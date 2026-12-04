package tools

import (
	"io"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
)

type engineResult struct{ e office.EngineInfo }

func (engineResult) Open() (io.ReadCloser, error) { return nil, io.EOF }
func (engineResult) Size() int64                  { return 0 }
func (engineResult) Pages() int                   { return 0 }
func (engineResult) MissingFonts() []string       { return nil }
func (engineResult) FontsIncomplete() bool        { return false }
func (r engineResult) Engine() office.EngineInfo  { return r.e }
func (engineResult) Release()                     {}

// A partly confined engine (Windows: the network) says so in every result; a
// fully confined one adds nothing.
func TestReportNamesPartialEnforcement(t *testing.T) {
	got := report(engineResult{office.EngineInfo{Version: "26.8.3", Enforcement: "partial", Ungoverned: "network"}})
	if !strings.Contains(got, "Sandbox enforcement: partial (network ungoverned).") {
		t.Errorf("report = %q, want the partial enforcement with the network ungoverned", got)
	}
	if got := report(engineResult{office.EngineInfo{Version: "26.8.3", Enforcement: "full"}}); strings.Contains(got, "enforcement") {
		t.Errorf("a fully confined engine reported %q", got)
	}
}
