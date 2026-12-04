package render

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/gohugoio/hugo-goldmark-extensions/passthrough"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// LinkRel is the rel every link carries (ui-conversation.md §6.2).
const LinkRel = "noopener noreferrer nofollow"

// schemes are the address schemes a link may carry; anything else is drawn as
// its text alone.
var schemes = map[string]bool{"http": true, "https": true, "mailto": true}

// languageName is what a code block's info string must be to become its
// language class; anything else draws the block with no class.
var languageName = regexp.MustCompile(`^[A-Za-z0-9_+#.-]{1,32}$`)

// The math delimiters passed through as source (Math: source, ui-conversation.md
// render.Config): typesetting arrives with DH-LIB-KATEX's gates.
var (
	inlineMath = []passthrough.Delimiters{{Open: "$", Close: "$"}, {Open: `\(`, Close: `\)`}}
	blockMath  = []passthrough.Delimiters{{Open: "$$", Close: "$$"}, {Open: `\[`, Close: `\]`}}
)

// newMarkdown is the goldmark pipeline: CommonMark with GFM tables, strike-through
// and bare links, math passthrough, raw HTML off (goldmark's default) and this
// package's node renderers in front of goldmark's.
func newMarkdown(cfg Config) goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(
			extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignNone)),
			extension.Strikethrough,
			extension.Linkify,
			passthrough.New(passthrough.Config{InlineDelimiters: inlineMath, BlockDelimiters: blockMath}),
		),
		goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(&nodes{cfg: cfg}, 1))),
	)
}

// nodes draws every node kind whose goldmark rendering would leave the gate's
// vocabulary or admit text unescaped.
type nodes struct{ cfg Config }

func (r *nodes) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, r.heading)
	reg.Register(ast.KindRawHTML, r.rawHTML)
	reg.Register(ast.KindHTMLBlock, r.htmlBlock)
	reg.Register(ast.KindImage, r.image)
	reg.Register(ast.KindLink, r.link)
	reg.Register(ast.KindAutoLink, r.autoLink)
	reg.Register(ast.KindCodeBlock, r.codeBlock)
	reg.Register(ast.KindFencedCodeBlock, r.codeBlock)
	reg.Register(passthrough.KindPassthroughInline, r.mathInline)
	reg.Register(passthrough.KindPassthroughBlock, r.mathBlock)
}

func escape(w util.BufWriter, b []byte) { _, _ = w.WriteString(html.EscapeString(string(b))) }

// errNodeKind is a renderer func handed a node of a kind it was not registered
// for. goldmark dispatches by kind, so it does not happen; if it did, the error
// reaches Markdown, which shows the source as escaped text.
var errNodeKind = errors.New("render: unexpected node kind")

func errUnexpectedNode(n ast.Node) error {
	return fmt.Errorf("%w: %s", errNodeKind, n.Kind())
}

// heading is <hN> with no attribute: an id from the text could name a region.
func (r *nodes) heading(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	h, ok := n.(*ast.Heading)
	if !ok {
		return ast.WalkStop, errUnexpectedNode(n)
	}
	level := h.Level
	if entering {
		_, _ = w.WriteString("<h" + string(rune('0'+level)) + ">")
	} else {
		_, _ = w.WriteString("</h" + string(rune('0'+level)) + ">\n")
	}
	return ast.WalkContinue, nil
}

// rawHTML is inline HTML in the source, shown as the text it is.
func (r *nodes) rawHTML(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		raw, ok := n.(*ast.RawHTML)
		if !ok {
			return ast.WalkStop, errUnexpectedNode(n)
		}
		escape(w, joined(raw.Segments, source))
	}
	return ast.WalkSkipChildren, nil
}

// htmlBlock is a block of HTML in the source, shown as text in a paragraph.
func (r *nodes) htmlBlock(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	b, ok := n.(*ast.HTMLBlock)
	if !ok {
		return ast.WalkStop, errUnexpectedNode(n)
	}
	text := joined(b.Lines(), source)
	if b.HasClosure() {
		text = append(text, b.ClosureLine.Value(source)...)
	}
	_, _ = w.WriteString("<p>")
	escape(w, bytes.TrimRight(text, "\r\n"))
	_, _ = w.WriteString("</p>\n")
	return ast.WalkSkipChildren, nil
}

// image is never fetched: its alt text stands in its place, and a remote
// image's ordinal marker follows it, naming the slot drawn after the message
// (internal/ui/remoteimage, DH-ADR-UICONV-5).
func (r *nodes) image(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString(`<span class="image-alt">`)
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString("</span>")
	if v, ok := n.AttributeString(ordinalAttr); ok {
		if i, ok := v.(int); ok {
			_, _ = w.WriteString(`<span class="image-ref">[` + strconv.Itoa(i) + `]</span>`)
		}
	}
	return ast.WalkContinue, nil
}

// ordinalAttr is the AST attribute holding a remote image's ordinal; it is
// set by Renderer.html and never written out as an attribute.
const ordinalAttr = "dsh-remote-ordinal"

// RemoteAddress is dest as an absolute http or https address with a host,
// and whether it is one: the images the host may fetch after a click.
func RemoteAddress(dest string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(dest))
	if err != nil || u.Host == "" || !(strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		return "", false
	}
	return u.String(), true
}

// link is an anchor only for an allowed absolute address; otherwise its text.
func (r *nodes) link(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	l, ok := n.(*ast.Link)
	if !ok {
		return ast.WalkStop, errUnexpectedNode(n)
	}
	href, ok := allowed(string(l.Destination))
	if !ok {
		return ast.WalkContinue, nil
	}
	if entering {
		openAnchor(w, href)
	} else {
		_, _ = w.WriteString("</a>")
	}
	return ast.WalkContinue, nil
}

// autoLink is a <scheme:...> or bare address under the same rule as link.
func (r *nodes) autoLink(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	l, ok := n.(*ast.AutoLink)
	if !ok {
		return ast.WalkStop, errUnexpectedNode(n)
	}
	dest, label := string(l.URL(source)), l.Label(source)
	switch {
	case l.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(dest), "mailto:"):
		dest = "mailto:" + dest
	case l.AutoLinkType == ast.AutoLinkURL && l.Protocol == nil && !strings.Contains(dest, ":"):
		dest = "http://" + dest
	}
	href, ok := allowed(dest)
	if ok {
		openAnchor(w, href)
	}
	escape(w, label)
	if ok {
		_, _ = w.WriteString("</a>")
	}
	return ast.WalkSkipChildren, nil
}

func openAnchor(w util.BufWriter, href string) {
	_, _ = w.WriteString(`<a href="` + html.EscapeString(href) + `" rel="` + LinkRel + `" target="_blank">`)
}

// allowed is dest as an anchor's address when it parses as an absolute http,
// https or mailto address.
func allowed(dest string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(dest))
	if err != nil || !schemes[strings.ToLower(u.Scheme)] {
		return "", false
	}
	if !strings.EqualFold(u.Scheme, "mailto") && u.Host == "" {
		return "", false
	}
	return u.String(), true
}

// isCode reports whether n is a code block, fenced or indented.
func isCode(n ast.Node) bool {
	return n.Kind() == ast.KindCodeBlock || n.Kind() == ast.KindFencedCodeBlock
}

// codeLen is the byte length of a code block's text.
func codeLen(n ast.Node) int {
	total := 0
	for _, s := range n.Lines().Sliced(0, n.Lines().Len()) {
		total += s.Len()
	}
	return total
}

// joined is the text of segs, one after another.
func joined(segs *text.Segments, source []byte) []byte {
	var b []byte
	for _, s := range segs.Sliced(0, segs.Len()) {
		b = append(b, s.Value(source)...)
	}
	return b
}

// codeBlock is the block's text escaped, cut at MaxCodeBytes, in <pre><code> with
// a language class when the info string is a plain name.
func (r *nodes) codeBlock(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	_, _ = w.WriteString("<pre><code")
	if f, ok := n.(*ast.FencedCodeBlock); ok {
		if lang := f.Language(source); languageName.Match(lang) {
			_, _ = w.WriteString(` class="language-` + string(lang) + `"`)
		}
	}
	_, _ = w.WriteString(">")
	body, _ := clip(joined(n.Lines(), source), r.cfg.MaxCodeBytes)
	escape(w, body)
	_, _ = w.WriteString("</code></pre>\n")
	return ast.WalkSkipChildren, nil
}

// mathInline is a formula's source, delimiters included, in a code style. A
// bare-$ pair that fails the pandoc guard is drawn as escaped prose instead.
func (r *nodes) mathInline(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		p, ok := n.(*passthrough.PassthroughInline)
		if !ok {
			return ast.WalkStop, errUnexpectedNode(n)
		}
		seg := p.Segment
		value := seg.Value(source)
		if !dollarMath(value, source, seg.Stop) {
			escape(w, value)
			return ast.WalkSkipChildren, nil
		}
		_, _ = w.WriteString(`<code class="math-inline">`)
		escape(w, value)
		_, _ = w.WriteString("</code>")
	}
	return ast.WalkSkipChildren, nil
}

// dollarMath applies pandoc's tex_math_dollars rule to a single-$ span: the
// opening $ is not followed by whitespace, the closing $ is not preceded by
// whitespace nor followed by a digit. Other delimiters always pass.
func dollarMath(value, source []byte, stop int) bool {
	if len(value) < 2 || value[0] != '$' || value[1] == '$' {
		return true
	}
	if len(value) < 3 || isSpace(value[1]) || isSpace(value[len(value)-2]) {
		return false
	}
	return stop >= len(source) || source[stop] < '0' || source[stop] > '9'
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

// mathBlock is a display formula's source, delimiters included, in a code block.
func (r *nodes) mathBlock(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	text := joined(n.Lines(), source)
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if p, ok := c.(*passthrough.PassthroughInline); ok {
			text = append(text, p.Segment.Value(source)...)
		}
	}
	_, _ = w.WriteString(`<pre class="math-display"><code>`)
	escape(w, text)
	_, _ = w.WriteString("</code></pre>\n")
	return ast.WalkSkipChildren, nil
}
