package builtin

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	speechcommand "github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	speechcore "github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	speechremote "github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

// Speech is the x family's speech items (DH-D-XCUA-4, C206): the speech registry
// x.speech with its routes, its operator-command and remote providers, and the
// composer's microphone control x.voice-input (DH-D-XCUA-5), inserted by
// bundles/x.speech.yml.
func Speech() []catalog.Item {
	return []catalog.Item{speechcore.Item(), speechcommand.Item(), speechremote.Item(), voiceinput.Item()}
}
