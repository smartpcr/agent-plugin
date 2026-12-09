package voiceinput_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

func catalogue(selected string, state speech.State) speech.Catalog {
	return speech.Catalog{Selected: selected, Providers: []speech.Entry{{
		Info:     speech.Info{ID: "local", Location: speech.HostLocal, Languages: []string{"auto"}},
		Status:   speech.Status{State: state},
		Selected: selected == "local",
	}}}
}

// The control is the <dsh-voice> island, with its limits, the session's
// transcribe address, the composer form and the labels in the request's
// language, only while the selected provider is ready; otherwise it is a link
// to the speech settings. Its island loads the manifest's voice.js.
//
//dsh:test DH-T-XCUA-10
func TestControlFragments(t *testing.T) {
	ready := voiceinput.For("s1", catalogue("local", speech.StateReady), voiceinput.Config{})
	for _, lang := range []string{"en", "zh"} {
		h, err := voiceinput.HTML(ui.Req{Lang: lang}, ready)
		if err != nil {
			t.Fatal(err)
		}
		s := h.String()
		for _, want := range []string{`<dsh-voice data-island="" for="composer-form" action="/sessions/s1/speech"`, `max-bytes="4194304"`, `max-seconds="120"`, `label-insert=`, `label-discard=`} {
			if !strings.Contains(s, want) {
				t.Fatalf("%s: control lacks %s:\n%s", lang, want, s)
			}
		}
		golden.Assert(t, "control-"+lang, s)
	}
	for name, c := range map[string]speech.Catalog{
		"none selected":   catalogue("", speech.StateReady),
		"not ready":       catalogue("local", speech.StateUnavailable),
		"none registered": {Selected: "local"},
	} {
		h, err := voiceinput.HTML(ui.Req{Lang: "en"}, voiceinput.For("s1", c, voiceinput.Config{}))
		if err != nil {
			t.Fatal(err)
		}
		if s := h.String(); strings.Contains(s, "<dsh-voice") || !strings.Contains(s, `<a class="voice-setup" href="/speech">`) {
			t.Fatalf("%s: want the settings link alone:\n%s", name, s)
		}
	}
	is := voiceinput.Island()
	if is.Tag != voiceinput.Tag || is.Module.URL != assets.URL(assets.Voice) || is.Module.Integrity != assets.Integrity(assets.Voice) || len(is.Policy) != 0 {
		t.Fatalf("voice island %+v", is)
	}
}

// The island never sends: its module submits no form and clicks nothing, and
// inserts only into the revision it recorded over (C207).
func TestModuleNeverSends(t *testing.T) {
	b, err := fs.ReadFile(assets.Files(), assets.Voice)
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, banned := range []string{"submit", ".click(", "requestSubmit", "/prompt"} {
		if strings.Contains(js, banned) {
			t.Errorf("voice.js holds %q: the island must never send", banned)
		}
	}
	if !strings.Contains(js, "rev === form.dataset.rev") {
		t.Error("voice.js does not compare the transcript's revision with the draft's before inserting")
	}
}
