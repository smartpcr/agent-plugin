package render

import (
	"regexp"
	"sync"

	"github.com/microcosm-cc/bluemonday"
)

// classNames are the only class values the gate admits: the ones this package's
// renderers write (ui-conversation.md §6.2, "Attributes").
var classNames = regexp.MustCompile(`^(language-[A-Za-z0-9_+#.-]{1,32}|math-inline|math-display|image-alt|image-ref|` + NoticeClass + `)$`)

// policy is the allow-list gate of ui-conversation.md §6.2, built once. It admits
// the text structure, links and the fixed classes, and nothing else: no id,
// name, style, hx-*, data-* or on* attribute, no script, style, form, iframe,
// object, svg, math or img element, and no address scheme but http, https and
// mailto. What it drops from this package's own output is a renderer defect.
var policy = sync.OnceValue(func() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements("p", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li", "blockquote",
		"pre", "code", "em", "strong", "del", "hr", "br", "sup", "span",
		"table", "thead", "tbody", "tr", "th", "td")
	p.AllowAttrs("class").Matching(classNames).OnElements("pre", "code", "span", "p")
	p.AllowAttrs("start").Matching(regexp.MustCompile(`^[0-9]{1,9}$`)).OnElements("ol")
	p.AllowAttrs("href").OnElements("a")
	p.AllowAttrs("rel").Matching(regexp.MustCompile(`^` + LinkRel + `$`)).OnElements("a")
	p.AllowAttrs("target").Matching(regexp.MustCompile(`^_blank$`)).OnElements("a")
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(false)
	return p
})
