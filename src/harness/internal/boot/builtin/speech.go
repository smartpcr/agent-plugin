package builtin

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	speechcommand "github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	speechcore "github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	speechremote "github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

// speechItems is x.speech (DH-D-XCUA-4), the speech registry with its routes,
// its operator-command and remote providers, and the composer's microphone
// control x.voice-input (DH-D-XCUA-5). Only the x.speech bundle inserts them; no
// shipped profile does. They move to X() in builtin.go once this branch holds
// main, whose X() it conflicts with (P-201, P-202).
func speechItems() []catalog.Item {
	return []catalog.Item{speechcore.Item(), speechcommand.Item(), speechremote.Item(), voiceinput.Item()}
}

func init() { extra = append(extra, speechItems()...) }
