package product

import "github.com/smartpcr/agent-plugin/src/harness/internal/ui"

// FailSignInFor makes the notice of the page with form token token fail with err.
func FailSignInFor(n *SignIns, token string, err error) {
	draw := n.render
	n.render = func(rq ui.Req, d signInData) (ui.SafeHTML, error) {
		if rq.FormToken == token {
			return ui.SafeHTML{}, err
		}
		return draw(rq, d)
	}
}
