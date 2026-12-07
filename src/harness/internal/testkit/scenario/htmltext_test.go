package scenario

import "testing"

// HTMLText is a document's text nodes in order: markup is dropped, character
// references are decoded, and markup written as text stays text.
func TestHTMLTextIsTheTextNodesInOrder(t *testing.T) {
	got, err := HTMLText(`<p>a &amp; <em>b</em></p><pre>&lt;script&gt;c&lt;/script&gt;</pre>`)
	if want := "a & b<script>c</script>"; err != nil || got != want {
		t.Fatalf("HTMLText = %q, %v; want %q", got, err, want)
	}
}
