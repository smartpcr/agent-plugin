package transcript_test

import (
	"errors"
	"html/template"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

var footView = ui.Register[int64]("transcript-test/foot",
	template.Must(ui.Template("transcript-test").Parse(`{{define "transcript-test/foot"}}<p class="foot">{{.}}</p>{{end}}`)))

// The footer (the answer-feedback control's place, DH-D-UICHAT-8) is drawn
// inside each assistant message's node and under no other node; a footer that
// fails draws nothing and is reported.
func TestFooterFollowsEachAssistantMessage(t *testing.T) {
	h := assemble(t, false)
	h.message(t, "the answer")
	var warns []string
	fail := false
	svc := transcript.New(transcript.Options{
		Query: func() (*query.Service, bool) { return h.q, true },
		Warn:  func(f string, a ...any) { warns = append(warns, f) },
		Footer: func(env ui.Req, sid string, seq int64) (ui.SafeHTML, error) {
			if fail {
				return ui.SafeHTML{}, errors.New("no feedback store")
			}
			return footView.HTML(env, seq)
		},
	})
	p, err := svc.Page(ctxBG, ui.Req{Lang: "en"}, "s1")
	if err != nil {
		t.Fatal(err)
	}
	page := p.Main.String()
	nodes := regexp.MustCompile(`(?s)<article [^>]*data-kind="([^"]+)" data-seq="(\d+)".*?</article>`).FindAllStringSubmatch(page, -1)
	assistants := 0
	for _, n := range nodes {
		has := strings.Contains(n[0], `<p class="foot">`+n[2]+`</p>`)
		if n[1] == transcript.KindAssistant {
			assistants++
		}
		if has != (n[1] == transcript.KindAssistant) {
			t.Errorf("%s node %s: footer drawn %v", n[1], n[2], has)
		}
	}
	if assistants == 0 || strings.Count(page, `class="foot"`) != assistants {
		t.Errorf("%d assistant nodes, %d footers:\n%s", assistants, strings.Count(page, `class="foot"`), page)
	}

	fail = true
	p, err = svc.Page(ctxBG, ui.Req{Lang: "en"}, "s1")
	if err != nil || strings.Contains(p.Main.String(), `class="foot"`) || len(warns) == 0 {
		t.Errorf("a failed footer: %v, warnings %q", err, warns)
	}
}
