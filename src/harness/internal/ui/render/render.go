// Package render is C76, the one sanitizer (DH-D-UICONV-2, DH-ADR-UICONV-4,
// architecture.md §3.4 rule 1): the only path from model or tool text to HTML.
//
// Markdown is parsed by goldmark with raw HTML off and math passed through as
// source; this package's node renderers write only the gate's vocabulary (raw
// HTML is shown as escaped text, an image as its alt text, a link only for an
// http, https or mailto address, a code block as escaped text with a language
// class); the result passes a bluemonday allow-list policy, and ui.FromSanitizer
// wraps it in the hx-disable container. Input is bounded by Config, and a cut
// adds the catalogue's "truncated" notice once, at the end.
//
// Only this package imports goldmark or bluemonday and only it calls
// ui.FromSanitizer (archtest rule 1).
package render

import (
	"bytes"
	"fmt"
	"html"
	"sync"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Config bounds what one render reads (ui-conversation.md §6.2, render.Config).
// A field that is zero or negative takes its default.
type Config struct {
	// MaxBytes is the most Markdown read from one text; the rest is cut.
	MaxBytes int
	// MaxCodeBytes is the most text drawn from one code block; the rest is cut.
	MaxCodeBytes int
}

// The defaults of Config; unmeasured starting points (ui-conversation.md).
const (
	DefaultMaxBytes     = 1 << 20
	DefaultMaxCodeBytes = 256 << 10
)

// DefaultConfig is Config with every default.
func DefaultConfig() Config {
	return Config{MaxBytes: DefaultMaxBytes, MaxCodeBytes: DefaultMaxCodeBytes}
}

// NoticeClass is the class of the paragraph that carries the "truncated" notice.
const NoticeClass = "render-truncated"

// Renderer turns Markdown into ui.SafeHTML under one Config. It is built once and
// safe for concurrent use.
type Renderer struct {
	cfg Config
	md  goldmark.Markdown
}

// New is a Renderer for cfg, with defaults for its unset fields.
func New(cfg Config) *Renderer {
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = DefaultMaxBytes
	}
	if cfg.MaxCodeBytes <= 0 {
		cfg.MaxCodeBytes = DefaultMaxCodeBytes
	}
	return &Renderer{cfg: cfg, md: newMarkdown(cfg)}
}

// Config is the renderer's Config, defaults filled in.
func (r *Renderer) Config() Config { return r.cfg }

var standard = sync.OnceValue(func() *Renderer { return New(DefaultConfig()) })

// Markdown renders src for req with DefaultConfig.
func Markdown(req ui.Req, src string) ui.SafeHTML { return standard().Markdown(req, src) }

// Markdown renders src for req: Markdown to HTML, the allow-list gate, then
// ui.FromSanitizer. It never fails: a text the parser or a renderer cannot draw
// is shown as escaped plain text.
func (r *Renderer) Markdown(req ui.Req, src string) ui.SafeHTML {
	in, cut := clip([]byte(src), r.cfg.MaxBytes)
	out, codeCut, err := r.html(in)
	if err != nil {
		out = []byte("<pre>" + html.EscapeString(string(in)) + "</pre>\n")
		codeCut = false
	}
	if cut || codeCut {
		out = append(out, `<p class="`+NoticeClass+`">`+html.EscapeString(req.T(msg.RenderTruncated))+"</p>\n"...)
	}
	return ui.FromSanitizer(policy().SanitizeBytes(out))
}

// Code renders text for req as code with DefaultConfig.
func Code(req ui.Req, text string) ui.SafeHTML { return standard().Code(req, text) }

// RemoteImages are the addresses of src's remote images with DefaultConfig.
func RemoteImages(src string) []string { return standard().RemoteImages(src) }

// RemoteImages are the addresses of the remote (http or https) images of src,
// in the order Markdown numbers their markers: the n-th address is image [n]
// (DH-ADR-UICONV-5). It reads what Markdown reads, src cut at MaxBytes, and
// code is not Markdown, so an image in a code block is none.
func (r *Renderer) RemoteImages(src string) (out []string) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	in, _ := clip([]byte(src), r.cfg.MaxBytes)
	doc := r.md.Parser().Parse(text.NewReader(in))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && isCode(n) {
			return ast.WalkSkipChildren, nil
		}
		if img, ok := n.(*ast.Image); ok && entering {
			if u, remote := RemoteAddress(string(img.Destination)); remote {
				out = append(out, u)
			}
		}
		return ast.WalkContinue, nil
	})
	return out
}

// Code renders text for req as one escaped code block, never as Markdown: tool
// arguments and output (ui-conversation.md §6.2). Text past MaxCodeBytes is cut
// and the "truncated" notice follows; the result passes the same gate.
func (r *Renderer) Code(req ui.Req, text string) ui.SafeHTML {
	in, cut := clip([]byte(text), r.cfg.MaxCodeBytes)
	out := []byte("<pre><code>" + html.EscapeString(string(in)) + "</code></pre>\n")
	if cut {
		out = append(out, `<p class="`+NoticeClass+`">`+html.EscapeString(req.T(msg.RenderTruncated))+"</p>\n"...)
	}
	return ui.FromSanitizer(policy().SanitizeBytes(out))
}

// html is goldmark's output for src, and whether a code block was cut.
func (r *Renderer) html(src []byte) (out []byte, codeCut bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			out, codeCut, err = nil, false, fmt.Errorf("render: %v", p)
		}
	}()
	doc := r.md.Parser().Parse(text.NewReader(src))
	ordinal := 0
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && isCode(n) {
			if codeLen(n) > r.cfg.MaxCodeBytes {
				codeCut = true
			}
			return ast.WalkSkipChildren, nil
		}
		if img, ok := n.(*ast.Image); ok && entering {
			if _, remote := RemoteAddress(string(img.Destination)); remote {
				ordinal++
				img.SetAttributeString(ordinalAttr, ordinal)
			}
		}
		return ast.WalkContinue, nil
	})
	var b bytes.Buffer
	if err := r.md.Renderer().Render(&b, src, doc); err != nil {
		return nil, false, err
	}
	return b.Bytes(), codeCut, nil
}

// clip is b cut to at most limit bytes on a rune boundary, and whether it was cut.
func clip(b []byte, limit int) ([]byte, bool) {
	if len(b) <= limit {
		return b, false
	}
	i := limit
	for i > 0 && !utf8.RuneStart(b[i]) {
		i--
	}
	return b[:i], true
}
