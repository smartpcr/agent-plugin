//go:build e2e

// XMISC-4's answer check for Stage 10.3 (prefix wct). It has its own file because a file that
// imports the scenario helper may import no harness package but the launcher (DH-D-UTIL-8).
package e2e

import "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"

type wctAnswer struct {
	offers       []string
	step3, step4 bool
	want         []string // the row after its answer
}

// wctRead reads a model's answer as DH-E-XMISC-4 does.
func wctRead(answer string) wctAnswer {
	offers := scenario.Xmisc4Offers(answer)
	return wctAnswer{offers: offers, step3: len(offers) == 0, step4: scenario.Xmisc4Headless(offers)}
}
