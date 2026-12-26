package msg_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Every typed key has a non-empty en and zh text, the two agree on their format
// verbs, and no catalogue entry is orphaned: a missing zh entry fails here
// (DH-T-UICORE; TC-08a; M3-C-12).
func TestEveryKeyHasBothLanguages(t *testing.T) {
	keys := msg.Keys()
	if len(keys) == 0 {
		t.Fatal("no typed keys")
	}
	seen := map[msg.Key]bool{}
	for _, k := range keys {
		if seen[k] {
			t.Errorf("key %q is declared twice", k)
		}
		seen[k] = true
	}
	for _, lang := range ui.Langs {
		table := msg.Table(lang)
		if table == nil {
			t.Fatalf("no %s catalogue", lang)
		}
		for _, k := range keys {
			if strings.TrimSpace(table[k]) == "" {
				t.Errorf("%s: key %q has no text", lang, k)
			}
		}
		for k := range table {
			if !seen[k] {
				t.Errorf("%s: entry %q is no typed key", lang, k)
			}
		}
	}
	en, zh := msg.Table("en"), msg.Table("zh")
	for _, k := range keys {
		if verbs(en[k]) != verbs(zh[k]) {
			t.Errorf("key %q: en %q and zh %q differ in format verbs", k, en[k], zh[k])
		}
	}
}

// verbs is the format verbs of s, in order.
func verbs(s string) string {
	var b strings.Builder
	for i := 0; i < len(s)-1; i++ {
		if s[i] == '%' {
			b.WriteString(s[i : i+2])
			i++
		}
	}
	return b.String()
}

// Each catalogue file names a built-in language, every built-in language has
// one, and each file holds each key once; encoding/json would keep a repeated
// key's last text silently.
func TestCatalogueFiles(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("catalogue", "*.json"))
	if err != nil || len(files) != len(msg.Builtin) {
		t.Fatalf("catalogue files %v (%v), want one per built-in language %v", files, err, msg.Builtin)
	}
	for _, f := range files {
		lang := strings.TrimSuffix(filepath.Base(f), ".json")
		if !slices.ContainsFunc(msg.Builtin, func(l msg.Language) bool { return l.Tag == lang }) {
			t.Errorf("%s: %q is not a built-in language", f, lang)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		if _, err := dec.Token(); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		names := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			name := tok.(string)
			if names[name] {
				t.Errorf("%s: key %q appears twice", f, name)
			}
			names[name] = true
			var text string
			if err := dec.Decode(&text); err != nil {
				t.Fatalf("%s: %s: %v", f, name, err)
			}
		}
	}
}

// The keys host/web and host/stream draw Problem details from, which those
// packages name without importing ui/msg (rule 6), are catalogue keys.
func TestHostKeysAreCatalogued(t *testing.T) {
	keys := msg.Keys()
	for pkg, hostKeys := range map[string][]ui.MsgKey{"host/web": web.MessageKeys(), "host/stream": stream.MessageKeys()} {
		for _, k := range hostKeys {
			if !slices.Contains(keys, k) {
				t.Errorf("%s draws %q, which the catalogue lacks", pkg, k)
			}
		}
	}
}

// T draws the request's language, falls back to English for an unknown one and
// to the key for one the catalogue lacks, and formats its arguments.
func TestT(t *testing.T) {
	en := msg.T(ui.Req{Lang: "en"}, msg.ConversationNotFound)
	if zh := msg.T(ui.Req{Lang: "zh"}, msg.ConversationNotFound); zh == en || zh != msg.Table("zh")[msg.ConversationNotFound] {
		t.Errorf("zh text %q", zh)
	}
	if got := msg.T(ui.Req{Lang: "ru"}, msg.ConversationNotFound); got != en {
		t.Errorf("unknown language: %q, want the English %q", got, en)
	}
	if got := msg.T(ui.Req{}, "no.such.key"); got != "no.such.key" {
		t.Errorf("missing key: %q", got)
	}
	if got := msg.T(ui.Req{Lang: "zh"}, msg.WorkspacesNotACount, "limit"); !strings.HasPrefix(got, "limit ") {
		t.Errorf("formatted: %q", got)
	}
}
