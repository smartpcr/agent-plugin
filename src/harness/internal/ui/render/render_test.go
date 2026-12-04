package render

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// corpusConfig renders the TC-11g corpus. Its bounds are small so the oversized
// case stays a small committed file; every other case is below them, and the
// test checks that the default Config renders those cases identically.
var corpusConfig = Config{MaxBytes: 2048, MaxCodeBytes: 512}

var en = ui.Req{Lang: "en"}

// corpus is every case of testdata/corpus: name and Markdown.
func corpus(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "corpus", "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus under testdata/corpus: %v", err)
	}
	cases := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		cases[strings.TrimSuffix(filepath.Base(f), ".md")] = string(b)
	}
	return cases
}

// TestHostileCorpusRendersInert is TC-11g: every committed corpus case renders to
// its golden, under the one trusted hx-disable root, with nothing below it that
// can act (DH-T-UICONV-7, DH-T-UICONV-8).
//
//dsh:test DH-T-UICONV-7, DH-T-UICONV-8, DH-T-UICONV-11
func TestHostileCorpusRendersInert(t *testing.T) {
	small, std := New(corpusConfig), New(DefaultConfig())
	for name, src := range corpus(t) {
		t.Run(name, func(t *testing.T) {
			got := small.Markdown(en, src).String()
			golden.Assert(t, "corpus/"+name, got)
			assertInert(t, got)
			if len(src) <= corpusConfig.MaxBytes {
				if def := std.Markdown(en, src).String(); def != got {
					t.Errorf("the corpus config changed a case below its bounds:\n corpus  %q\n default %q", got, def)
				}
			}
		})
	}
}

// The elements and attribute prefixes no output may carry below the root.
var (
	deadElements = []string{"script", "style", "svg", "math", "form", "input", "button", "textarea", "select",
		"iframe", "object", "embed", "img", "link", "base", "meta", "details"}
	deadAttrs = []string{"id", "name", "style", "srcdoc", "xlink:href", "formaction", "action"}
)

// assertInert fails t unless out is one <div class="sanitized" hx-disable> whose
// content holds no hx-*, data-*, on*, id or style attribute, no element that can
// act and no javascript: or data: address.
func assertInert(t *testing.T, out string) {
	t.Helper()
	const root = `<div class="sanitized" hx-disable>`
	if !strings.HasPrefix(out, root) || !strings.HasSuffix(out, "</div>") {
		t.Fatalf("output is not wrapped in the trusted root: %q", out)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(out, root), "</div>")
	low := strings.ToLower(inner)
	for _, tag := range []string{"<script", "<svg", "<math", "<form", "<iframe", "<style", "<img"} {
		if strings.Contains(low, tag) {
			t.Errorf("output holds %s: %q", tag, inner)
		}
	}
	nodes, err := html.ParseFragment(strings.NewReader(out), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].Data != "div" {
		t.Fatalf("output has %d top-level nodes, want the one root", len(nodes))
	}
	var walk func(n *html.Node, depth int)
	walk = func(n *html.Node, depth int) {
		if n.Type == html.ElementNode && depth > 0 {
			for _, dead := range deadElements {
				if n.Data == dead {
					t.Errorf("output holds a <%s> element", dead)
				}
			}
			for _, a := range n.Attr {
				k, v := strings.ToLower(a.Key), strings.ToLower(strings.TrimSpace(a.Val))
				switch {
				case strings.HasPrefix(k, "hx-"), strings.HasPrefix(k, "data-"), strings.HasPrefix(k, "on"):
					t.Errorf("<%s> carries %s=%q", n.Data, a.Key, a.Val)
				case contains(deadAttrs, k):
					t.Errorf("<%s> carries %s=%q", n.Data, a.Key, a.Val)
				case strings.HasPrefix(v, "javascript:"), strings.HasPrefix(v, "data:"), strings.HasPrefix(v, "vbscript:"):
					t.Errorf("<%s> %s holds the address %q", n.Data, a.Key, a.Val)
				case k == "href" && !(strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "mailto:")):
					t.Errorf("<%s> links to %q", n.Data, a.Val)
				case k == "rel" && a.Val != LinkRel:
					t.Errorf("<%s> rel=%q, want %q", n.Data, a.Val, LinkRel)
				}
			}
			if n.Data == "a" && attr(n, "rel") != LinkRel {
				t.Errorf("a link lacks rel=%q", LinkRel)
			}
		}
		if n.Type == html.ElementNode && depth == 0 {
			if attr(n, "class") != "sanitized" || len(n.Attr) != 2 || !hasAttr(n, "hx-disable") {
				t.Errorf("the root is %v, want class=sanitized and hx-disable only", n.Attr)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
	}
	walk(nodes[0], 0)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

// TestOversizedInputIsBounded is TC-11g's bound: a 4 MiB body under the default
// Config loses everything from byte MaxBytes on, keeps a marker before it, and
// ends with the "truncated" notice exactly once. No timing is asserted.
//
//dsh:test DH-T-UICONV-11
func TestOversizedInputIsBounded(t *testing.T) {
	const size = 4 << 20
	if DefaultConfig().MaxBytes != 1_048_576 {
		t.Fatalf("MaxBytes default is %d", DefaultConfig().MaxBytes)
	}
	body := []byte(strings.Repeat("lorem ipsum dolor sit amet\n", size/27+1)[:size])
	put := func(at int, word string) { copy(body[at:], " "+word+" ") }
	put(1_000_000-1, "KEPTMARKER")
	put(1_048_577-1, "CUTMARKER")
	out := Markdown(en, string(body)).String()
	notice := `<p class="` + NoticeClass + `">` + html.EscapeString(en.T(msg.RenderTruncated)) + "</p>"
	switch {
	case !strings.Contains(out, "KEPTMARKER"):
		t.Error("the marker at offset 1,000,000 is missing")
	case strings.Contains(out, "CUTMARKER"):
		t.Error("the marker at offset 1,048,577 is present")
	case strings.Count(out, notice) != 1:
		t.Errorf("the truncated notice appears %d times", strings.Count(out, notice))
	case !strings.HasSuffix(out, notice+"\n</div>"):
		t.Errorf("the output does not end with the notice: ...%q", out[max(0, len(out)-200):])
	}
	if strings.Contains(Markdown(en, "short").String(), NoticeClass) {
		t.Error("a short text carries the truncated notice")
	}
}

// A long code block is cut at MaxCodeBytes with the notice, a cut on a multibyte
// rune keeps the rune whole, and the notice is drawn in the request's language.
//
//dsh:test DH-T-UICONV-11
func TestCodeBlockAndRuneBounds(t *testing.T) {
	r := New(Config{MaxBytes: 64, MaxCodeBytes: 8})
	out := r.Markdown(en, "```\n0123456789abcdef\n```\n").String()
	if !strings.Contains(out, "<code>01234567</code>") || strings.Count(out, NoticeClass) != 1 {
		t.Errorf("code block not cut at 8 bytes: %q", out)
	}
	zh := ui.Req{Lang: "zh"}
	out = r.Markdown(zh, strings.Repeat("a", 63)+"中文").String()
	if strings.ContainsRune(out, '\uFFFD') || strings.Contains(out, "中") {
		t.Errorf("the cut split a rune or kept text past the bound: %q", out)
	}
	if !strings.Contains(out, html.EscapeString(zh.T(msg.RenderTruncated))) {
		t.Errorf("the notice is not in Chinese: %q", out)
	}
	if got := New(Config{}).Config(); got != DefaultConfig() {
		t.Errorf("zero Config is %+v, want the defaults", got)
	}
}

// Code draws text as escaped code, never Markdown: markup and Markdown syntax
// stay literal, and text past MaxCodeBytes is cut with the notice once.
func TestCodeIsEscapedTextAndBounded(t *testing.T) {
	out := Code(en, "<b>*x*</b>").String()
	if !strings.Contains(out, "<pre><code>&lt;b&gt;*x*&lt;/b&gt;</code></pre>") || strings.Contains(out, NoticeClass) {
		t.Errorf("code not drawn as escaped text: %q", out)
	}
	if out := New(Config{MaxCodeBytes: 8}).Code(en, "0123456789").String(); !strings.Contains(out, "<code>01234567</code>") || strings.Count(out, NoticeClass) != 1 {
		t.Errorf("code not cut at 8 bytes: %q", out)
	}
}

// The gate itself drops what no renderer writes, so a renderer defect that let
// markup through would still be stopped (control 3 of DH-ADR-DOMPURIFY-1).
//
//dsh:test DH-T-UICONV-8
func TestPolicyDropsWhatNoRendererWrites(t *testing.T) {
	for in, want := range map[string]string{
		`<p id="main" style="x" hx-get="/a" data-k="v" onclick="f()" class="sanitized">t</p>`: `<p>t</p>`,
		`<script>alert(1)</script><style>p{}</style>ok`:                                       `ok`,
		`<a href="javascript:alert(1)" title="t">x</a>`:                                       `x`,
		`<a href="javascript:alert(1)" rel="` + LinkRel + `">x</a>`:                           `<a rel="` + LinkRel + `">x</a>`,
		`<a href="/sessions/s1">x</a>`:                                                        `x`,
		`<svg><circle/></svg><math><mi>x</mi></math><iframe src="https://e"></iframe>`:        `x`,
		`<form><input value="v"></form><img src="https://e/i.png" alt="a">`:                   ``,
		`<code class="language-go">c</code><code class="language-go x">d</code>`:              `<code class="language-go">c</code><code>d</code>`,
		`<a href="https://e.example/" rel="` + LinkRel + `" target="_blank">x</a>`:            `<a href="https://e.example/" rel="` + LinkRel + `" target="_blank">x</a>`,
	} {
		if got := policy().Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

// Remote images are listed in the order their markers number them: data and
// relative addresses are none, and an image in code is text.
func TestRemoteImagesMatchTheMarkers(t *testing.T) {
	src := "![a](https://x.example/a.png) ![b](data:image/png;base64,AA) ![c](/s/c.png)\n\n" +
		"```\n![d](https://x.example/d.png)\n```\n\n![e](http://y.example/e.gif)"
	got := RemoteImages(src)
	want := []string{"https://x.example/a.png", "http://y.example/e.gif"}
	if !slices.Equal(got, want) {
		t.Errorf("RemoteImages = %q, want %q", got, want)
	}
	h := Markdown(ui.Req{Lang: "en"}, src).String()
	if strings.Count(h, `class="image-ref"`) != 2 || !strings.Contains(h, `<span class="image-ref">[2]</span>`) || strings.Contains(h, "<img") {
		t.Errorf("markers:\n%s", h)
	}
}
