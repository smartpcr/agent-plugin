package menu

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The widgets' examples (DH-D-UIKIT-10), which the gallery shows and pins to
// its goldens. Their requests are GETs of the gallery itself, so none posts.

func sampleItem(n int) kit.Text { return kit.Msg(msg.GallerySampleItem, n) }

var sampleGet = &kit.Request{Route: "gallery", Path: "/gallery", Method: "GET", Target: "#main"}

func sampleTabs(id string, selected int) Tabs {
	return Tabs{ID: id, Label: kit.Msg(msg.GallerySampleLabel), Selected: selected, Tabs: []Tab{
		{ID: id + "-1", Label: sampleItem(1), Href: "/gallery"},
		{ID: id + "-2", Label: sampleItem(2), Href: "/gallery"},
	}}
}

func samplePick(id string, opts []Option) PickList {
	return PickList{ID: id, Label: kit.Msg(msg.GallerySampleLabel), Name: "choice", Options: opts, Results: len(opts),
		Filter: "/gallery", Choose: kit.Request{Route: "gallery", Path: "/gallery", Method: "GET", Target: "#main"}}
}

var _ = []ui.Example{
	ui.AddExample(Views.Menu, "actions", Menu{ID: "gallery-menu", Label: kit.Msg(msg.KitMoreActions), Items: []Item{
		{ID: "gallery-menu-link", Label: sampleItem(1), Href: "/gallery"},
		{ID: "gallery-menu-do", Label: sampleItem(2), Do: sampleGet},
		{Separator: true},
		{ID: "gallery-menu-blocked", Label: sampleItem(3), Href: "/gallery", Reason: kit.Msg(msg.GallerySampleReason)},
	}}),
	ui.AddExample(Views.Context, "omitted", Context{ID: "gallery-context", Label: kit.Msg(msg.KitMoreActions), Items: []Item{
		{ID: "gallery-context-link", Label: sampleItem(1), Href: "/gallery"},
		{Separator: true},
		{ID: "gallery-context-do", Label: sampleItem(2), Do: sampleGet},
	}, Omitted: []string{"git"}}),
	ui.AddExample(Views.Context, "none", Context{ID: "gallery-context-none", Label: kit.Msg(msg.KitMoreActions)}),
	ui.AddExample(Views.More, "file", More{ID: "gallery-more", Menu: "/sessions/s1/menus/file?ref=main.go", Name: "main.go"}),
	ui.AddExample(Views.ContextHost, "hidden", ContextHost{}),
	ui.AddExample(Views.Tabs, "first", sampleTabs("gallery-tabs", 0)),
	ui.AddExample(Views.Tabs, "second", sampleTabs("gallery-tabs-second", 1)),
	ui.AddExample(Views.PickList, "results", samplePick("gallery-pick", []Option{
		{Value: "deepseek-chat", Label: kit.Verbatim("DeepSeek Chat")},
		{Value: "deepseek-reasoner", Label: kit.Verbatim("DeepSeek Reasoner")},
	})),
	ui.AddExample(Views.PickList, "empty", samplePick("gallery-pick-empty", nil)),
}
