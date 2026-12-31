package builtin

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline/report"
	timelineui "github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline/ui"
)

// timelines is the items of the weighted task tree, its timed reports and its
// web surface (DH-D-XINSPECT-4, DH-D-XINSPECT-5, C225), which X lists.
func timelines() []catalog.Item {
	return []catalog.Item{timeline.CatalogItem(), report.CatalogItem(), timelineui.Item()}
}
