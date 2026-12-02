package dock

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The dock's examples (DH-D-UIKIT-10), which the gallery shows and pins to its
// goldens. Their intents are POSTs, as every dock's are; the token is a
// placeholder no forgery check admits.

func sampleCells(ids ...string) map[string]ui.SafeHTML {
	out := map[string]ui.SafeHTML{}
	for _, id := range ids {
		out[id], _ = kit.Views.Data.HTML(ui.Req{}, kit.Data{Value: id + ".go"})
	}
	return out
}

func sampleTab(id string, n int) Tab {
	return Tab{ID: id, Kind: "file", Address: id + ".go", Title: kit.Msg(msg.GallerySampleItem, n)}
}

var sampleIntent = kit.Request{Route: "gallery", Path: "/gallery", Token: "example", Target: "#main"}

var _ = []ui.Example{
	ui.AddExample(View, "single", Panes{ID: "gallery-dock", Label: kit.Msg(msg.GallerySampleLabel), Intent: sampleIntent,
		Layout: Layout{Arrangement: Single, Rev: 3, Panes: [2]Pane{{Tabs: []Tab{sampleTab("a", 1), sampleTab("b", 2)}, Active: "b"}}},
		Cells:  sampleCells("a", "b")}),
	ui.AddExample(View, "split", Panes{ID: "gallery-dock-split", Label: kit.Msg(msg.GallerySampleLabel), Intent: sampleIntent,
		Layout: Layout{Arrangement: Split, Ratio: 0.5, Rev: 4, Panes: [2]Pane{
			{Tabs: []Tab{sampleTab("a", 1)}, Active: "a"}, {Tabs: []Tab{sampleTab("b", 2)}, Active: "b"}}},
		Cells: sampleCells("a", "b")}),
	ui.AddExample(View, "blocked", Panes{ID: "gallery-dock-blocked", Label: kit.Msg(msg.GallerySampleLabel), Intent: sampleIntent,
		Layout: Layout{Arrangement: Single, Rev: 1, Panes: [2]Pane{{Tabs: []Tab{sampleTab("a", 1)}, Active: "a"}}},
		Cells:  sampleCells("a")}),
}
