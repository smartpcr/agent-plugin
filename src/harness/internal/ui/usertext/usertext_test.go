package usertext

import (
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
)

// key is an OpenAI-shaped key built at run time, so no key-shaped literal is
// committed.
func key() string { return "sk-proj-" + strings.Repeat("Ab3x", 8) }

func TestPartsSplitsMentionsAttachmentsAndSecrets(t *testing.T) {
	text := "see @a.go and [plan](dsh-session:s2) and [n.txt](dsh-attachment:f:1) key " + key() + "."
	got := Parts(text, mask.Masker{})
	want := []Part{
		{Kind: KindText, Text: "see "},
		{Kind: KindFile, Text: "@a.go", Token: "@a.go"},
		{Kind: KindText, Text: " and "},
		{Kind: KindSession, Text: "plan", Token: "[plan](dsh-session:s2)"},
		{Kind: KindText, Text: " and "},
		{Kind: KindAttachment, Text: "n.txt", Token: "[n.txt](dsh-attachment:f:1)"},
		{Kind: KindText, Text: " key "},
		{Kind: KindSecret, Text: mask.Redacted, Format: "openai"},
		{Kind: KindText, Text: "."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parts:\n got %+v\nwant %+v", got, want)
	}
}

// A credential inside a chip's label or token is masked there too, so neither
// the label nor the data-chip attribute carries it.
func TestSecretInsideAChipIsMasked(t *testing.T) {
	k := key()
	for _, text := range []string{
		"[" + k + "](dsh-attachment:f:1)",
		"[x](dsh-session:" + k + ")",
		"@" + k,
	} {
		h := must(HTML(ui.Req{Lang: "en"}, text, mask.Masker{})).String()
		if strings.Contains(h, k) || !strings.Contains(h, mask.Redacted) {
			t.Errorf("%q drew the key:\n%s", text, h)
		}
	}
}

func TestKnownValuesAreMaskedInGaps(t *testing.T) {
	m := mask.New(func(s string) string { return strings.ReplaceAll(s, "hunter2", mask.Redacted) })
	got := Parts("pw hunter2 ok", m)
	if len(got) != 1 || got[0].Text != "pw "+mask.Redacted+" ok" {
		t.Errorf("Parts: %+v", got)
	}
}

// A released value spanning a mention and the text around it is masked whole:
// no part of it is drawn as text, chip label or chip token.
func TestKnownValueAcrossAChipIsMasked(t *testing.T) {
	secret := "hello @a.go"
	m := mask.New(func(s string) string { return strings.ReplaceAll(s, secret, mask.Redacted) })
	h := must(HTML(ui.Req{Lang: "en"}, "say "+secret+" now", m)).String()
	if strings.Contains(h, "hello") || strings.Contains(h, "a.go") || !strings.Contains(h, mask.Redacted) {
		t.Errorf("the released value is drawn:\n%s", h)
	}
}

// Text is escaped, never Markdown or markup.
func TestTextIsEscaped(t *testing.T) {
	h := must(HTML(ui.Req{Lang: "en"}, `**b** <script>x</script> "q"`, mask.Masker{})).String()
	if strings.Contains(h, "<script>") || strings.Contains(h, "<strong>") || !strings.Contains(h, "&lt;script&gt;") {
		t.Errorf("not escaped: %s", h)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
