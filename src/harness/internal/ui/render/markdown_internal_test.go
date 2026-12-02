package render

import (
	"bufio"
	"bytes"
	"errors"
	"html"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// misdispatch registers (*nodes).heading for paragraphs, the one way a renderer
// func can be handed a node of a kind it does not draw.
type misdispatch struct{ n *nodes }

func (m misdispatch) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindParagraph, m.n.heading)
}

func misdispatching() *Renderer {
	cfg := DefaultConfig()
	n := &nodes{cfg: cfg}
	md := goldmark.New(goldmark.WithRendererOptions(renderer.WithNodeRenderers(
		util.Prioritized(n, 1),
		util.Prioritized(misdispatch{n: n}, 0),
	)))
	return &Renderer{cfg: cfg, md: md}
}

// A renderer func handed a node of another kind stops the walk with an error
// wrapping errNodeKind instead of panicking.
func TestRendererFuncRejectsWrongNode(t *testing.T) {
	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	status, err := (&nodes{cfg: DefaultConfig()}).heading(w, nil, ast.NewParagraph(), true)
	if status != ast.WalkStop {
		t.Errorf("status = %v, want WalkStop", status)
	}
	if !errors.Is(err, errNodeKind) {
		t.Fatalf("err = %v, want one wrapping errNodeKind", err)
	}
	_ = w.Flush()
	if b.Len() != 0 {
		t.Errorf("wrote %q before refusing the node", b.String())
	}
}

// html returns the renderer func's error and no output: the fallback is
// Markdown's, not html's.
func TestHTMLPropagatesRendererError(t *testing.T) {
	out, codeCut, err := misdispatching().html([]byte("hello"))
	if !errors.Is(err, errNodeKind) {
		t.Fatalf("err = %v, want one wrapping errNodeKind", err)
	}
	if out != nil || codeCut {
		t.Errorf("html = %q, codeCut %v; want nil, false", out, codeCut)
	}
}

// Markdown shows the source as escaped text when a renderer func refuses a node,
// with no truncation notice.
func TestMarkdownFallsBackToEscapedText(t *testing.T) {
	src := "hello <b>&</b>"
	got := misdispatching().Markdown(ui.Req{Lang: "en"}, src)
	want := ui.FromSanitizer(policy().SanitizeBytes([]byte("<pre>" + html.EscapeString(src) + "</pre>\n")))
	if got != want {
		t.Errorf("Markdown = %q, want %q", got.String(), want.String())
	}
	if bytes.Contains([]byte(got.String()), []byte(NoticeClass)) {
		t.Errorf("Markdown = %q carries the truncation notice", got.String())
	}
}
