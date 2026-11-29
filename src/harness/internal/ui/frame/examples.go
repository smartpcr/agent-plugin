package frame

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The frame's examples (DH-D-UIKIT-10), which the gallery shows and pins to its
// goldens. The confirm's request is a POST, as every confirm's is; its token is
// a placeholder no forgery check admits.
var _ = []ui.Example{
	ui.AddExample(Views.Dialog, "body", Dialog{ID: "gallery-dialog", Title: kit.Msg(msg.GallerySampleTitle),
		Body: kit.Msg(msg.GallerySampleBody), Back: "/gallery"}),
	ui.AddExample(Views.Confirm, "default", Confirm{ID: "gallery-confirm", Title: kit.Msg(msg.GallerySampleTitle),
		Body: kit.Msg(msg.GallerySampleBody), Label: kit.Msg(msg.GallerySampleAction), Back: "/gallery",
		Do: kit.Request{Route: "gallery", Path: "/gallery", Token: "example", Target: "#main"}}),
	ui.AddExample(Views.Confirm, "danger", Confirm{ID: "gallery-confirm-danger", Title: kit.Msg(msg.GallerySampleTitle),
		Body: kit.Msg(msg.GallerySampleBody), Label: kit.Msg(msg.GallerySampleAction), Danger: true, Back: "/gallery",
		Do: kit.Request{Route: "gallery", Path: "/gallery", Token: "example", Target: "#main"}}),
	ui.AddExample(Views.Tooltip, "text", Tooltip{ID: "gallery-tip", Text: kit.Msg(msg.GallerySampleHelp)}),
}
