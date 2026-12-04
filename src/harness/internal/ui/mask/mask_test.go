package mask_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Key-shaped fixtures are built at run time, so no credential-shaped literal is
// committed for a secret scanner to flag.
func key(prefix string, n int) string { return prefix + strings.Repeat("a1B2", n/4+1)[:n] }

func TestFormatTableFindsEachShape(t *testing.T) {
	for _, c := range []struct{ format, value string }{
		{"anthropic", key("sk-ant-", 32)},
		{"openai", key("sk-", 40)},
		{"openai", key("sk-proj-", 40)},
		{"github-pat", key("github_pat_", 40)},
		{"github", key("ghp_", 36)},
		{"aws-access-key", "AKIA" + strings.Repeat("Z9", 8)},
		{"google", key("AIza", 35)},
		{"slack", key("xoxb-", 24)},
		{"jwt", key("eyJ", 12) + "." + key("eyJ", 12) + "." + key("", 12)},
		{"private-key", "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----"},
	} {
		text := "use " + c.value + ", thanks"
		got := mask.Masker{}.Spans(text)
		want := []mask.Span{{Start: 4, End: 4 + len(c.value), Format: c.format}}
		if !slices.Equal(got, want) {
			t.Errorf("%s: spans %+v, want %+v", c.format, got, want)
		}
		if m := (mask.Masker{}).Text(text); m != "use "+mask.Redacted+", thanks" {
			t.Errorf("%s: masked %q", c.format, m)
		}
	}
}

// A key-shaped run glued to a word is part of that word, not a credential;
// short look-alikes are not credentials either.
func TestWordEdgesAndShortRunsAreNotMasked(t *testing.T) {
	for _, text := range []string{
		"path/to/x" + key("sk-", 30),
		"task" + key("sk-", 30),
		"AKIA" + strings.Repeat("Z9", 8) + "Q",
		"sk-short",
		"ask-me-anything about AKIA",
		"an e-mail a@b.c and @src/main.go",
	} {
		if s := (mask.Masker{}).Spans(text); len(s) != 0 {
			t.Errorf("%q: spans %+v, want none", text, s)
		}
	}
}

// Known values (the store's released ones) are masked in the text the format
// table leaves, and never inside a span it already masked.
func TestKnownValuesAreMaskedToo(t *testing.T) {
	known := func(s string) string { return strings.ReplaceAll(s, "hunter2", mask.Redacted) }
	m := mask.New(known)
	text := "pw hunter2 and " + key("ghp_", 36)
	if got, want := m.Text(text), "pw "+mask.Redacted+" and "+mask.Redacted; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if got := m.Known("no secret"); got != "no secret" {
		t.Errorf("Known = %q", got)
	}
	if mask.Redacted != herr.Redacted {
		t.Errorf("Redacted %q is not the store's %q", mask.Redacted, herr.Redacted)
	}
}

// Budget (DH-D-UICHAT-5): masking is linear in the text, with or without
// credentials; compare the two runs with -bench.
func BenchmarkText(b *testing.B) {
	plain := strings.Repeat("a sentence of ordinary words, no secret at all. ", 1000)
	keyed := strings.Repeat("a sentence with "+key("sk-", 40)+" inside. ", 1000)
	for _, c := range []struct{ name, text string }{{"plain", plain}, {"credentials", keyed}} {
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(len(c.text)))
			for range b.N {
				_ = mask.Masker{}.Text(c.text)
			}
		})
	}
}
