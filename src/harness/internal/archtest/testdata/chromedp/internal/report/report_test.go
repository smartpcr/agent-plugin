package report_test

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// A seeded violation of rule 9 in an external test package.
func TestDriver(t *testing.T) { _ = chromedp.Driver }
