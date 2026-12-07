package scenario

import (
	"strings"

	"golang.org/x/net/html"
)

// HTMLText is the text content of the HTML document doc as an HTML5 parser
// builds it: its text nodes in document order, concatenated. A scenario compares
// what a browser shows with an expected page through it and imports no parser
// (DH-D-UTIL-8).
func HTMLText(doc string) (string, error) {
	root, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for n := range root.Descendants() {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
	}
	return b.String(), nil
}
