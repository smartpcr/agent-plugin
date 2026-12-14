package plugin

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
)

// Service runs a host's plugins (plugin.host, extensions.md §6.4): it owns each
// plugin's supervisor, gate and contributions.
type Service interface {
	// Plugins is the descriptor of every plugin it runs or holds, sorted by id.
	Plugins() []Descriptor
	// Run starts e's plugin for as long as owner is loaded: the returned effect
	// owns the process and everything the plugin added, and disposing it (or
	// unloading owner) removes them exactly once.
	Run(owner *cordis.Context, e Entry) (*cordis.EffectHandle, error)
	// Restart asks the plugin id for a fresh start with a fresh restart budget.
	Restart(ctx context.Context, id ID) error
	// Attach runs the plugin in r.Dir for r.Agent's session only, after one
	// owner consent (DH-D-EXT-7): nothing is copied or started without it, and
	// the attachment is never written to a config layer nor restored on resume.
	// It returns once the plugin runs; a start that fails is its error.
	Attach(ctx context.Context, r AttachRequest) (Descriptor, error)
	// Detach stops plugin id attached to agent's session; only that agent's own
	// attachment is found.
	Detach(ctx context.Context, agent agent.Ref, id ID) error
}

// AttachmentLister is implemented by a Service that attaches plugins: the
// plugins attached to agent's session, by id. Service.Plugins never holds them,
// so an attachment cannot pass for an installed plugin of the same id.
type AttachmentLister interface {
	Attachments(agent agent.Ref) []Descriptor
}

// Attachment is one plugin attached to one agent's session, as the host's
// inspection lists it apart from the installed plugins.
type Attachment struct {
	Agent agent.Ref `json:"agent"`
	Descriptor
}

// AttachmentInspector is implemented by a Service that attaches plugins: every
// session's attachments, by session then id, for the host's inspection.
type AttachmentInspector interface {
	EveryAttachment() []Attachment
}

// AttachRequest is one model-asked attach (DH-D-EXT-7).
type AttachRequest struct {
	// Agent is the asking agent: the plugin runs in its session's scope only.
	Agent agent.Ref
	// Dir is the plugin directory the model wrote.
	Dir string
	// Tool and Call name the tool call that asked, for the consent's audit pair.
	Tool, Call string
}

// Key is the service key of plugin.host.
var Key = cordis.NewServiceKey[Service]("plugin")
