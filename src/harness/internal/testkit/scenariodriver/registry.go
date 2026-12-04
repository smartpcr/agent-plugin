//go:build testhook && e2e

package scenariodriver

// The store verbs read logs dsh wrote; a record whose type this program does
// not declare cannot be read. These are the packages that declare durable event
// types on event.Default: the inventory of session/store/allevents plus
// llm/retry, and the delegate packages whose records a workflow run writes
// (ptc-log reads such a log). Linking them instead of the whole CLI keeps the
// driver off the UI.
import (
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/llm/retry"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
)
