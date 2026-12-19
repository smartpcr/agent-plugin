package translate_test

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
)

// A fence closes only on a line of its own character at least as long as the
// opening run, so a shorter inner fence line stays code and the code after it
// is never sent for translation.
func TestParagraphsCloseAFenceOnlyAtItsLength(t *testing.T) {
	for _, c := range []string{"`", "~"} {
		outer, inner := strings.Repeat(c, 4), strings.Repeat(c, 3)
		code := strings.Join([]string{outer, inner, "not prose", inner, outer}, "\n")
		text := strings.Join([]string{"Prose.", "", code, "", "After."}, "\n")
		want := []translate.Paragraph{
			{Text: "Prose."},
			{Text: code, Skip: true},
			{Text: "After."},
		}
		got := translate.Paragraphs(text)
		if len(got) != len(want) {
			t.Fatalf("fence %q: got %d paragraphs %+v, want %d", outer, len(got), got, len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("fence %q: paragraph %d = %+v, want %+v", outer, i, got[i], want[i])
			}
		}
	}
}
